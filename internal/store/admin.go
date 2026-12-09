package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

var ErrLastAdmin = errors.New("должен остаться хотя бы один активный локальный администратор")

type AccountAccess struct {
	ID              int64
	Username        string
	Role            string
	AuthProvider    string
	CanWrite        bool
	Disabled        bool
	AccountDisabled bool
	SessionEpoch    int64
}

func (a AccountAccess) Admin() bool { return a.Role == "admin" }

const accessIdentityColumns = `a.id, a.username, a.role_name, a.auth_provider, `
const accessStateColumns = `,
	a.disabled OR (a.auth_provider <> 'local' AND NOT coalesce(p.enabled AND p.revision = a.external_revision, false)),
	a.disabled, a.session_epoch`
const accessColumns = accessIdentityColumns + "r.can_write" + accessStateColumns
const accessRelations = `accounts a JOIN account_roles r ON r.name = a.role_name
	LEFT JOIN auth_providers p ON p.provider = a.auth_provider`

func scanAccess(row pgx.Row) (AccountAccess, error) {
	var user AccountAccess
	err := row.Scan(&user.ID, &user.Username, &user.Role, &user.AuthProvider, &user.CanWrite, &user.Disabled, &user.AccountDisabled, &user.SessionEpoch)
	return user, err
}

func (s Store) Access(ctx context.Context, id int64) (AccountAccess, error) {
	return scanAccess(s.DB.QueryRow(ctx, "SELECT "+accessColumns+" FROM "+accessRelations+" WHERE a.id = $1", id))
}

func (s Store) Users(ctx context.Context, page IDPage) ([]AccountAccess, error) {
	cursor, boundary, order := page.Descending()
	rows, err := s.DB.Query(ctx, "SELECT "+accessColumns+" FROM "+accessRelations+
		" WHERE a.id"+boundary+"$1 ORDER BY a.id"+order+" LIMIT $2", cursor, PageSize+1)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (AccountAccess, error) {
		return scanAccess(row)
	})
}

func (s Store) CreateManagedUser(ctx context.Context, username, passwordHash, role string) error {
	_, err := s.DB.Exec(ctx, "INSERT INTO accounts (username, password_hash, role_name) VALUES ($1, $2, $3)", username, passwordHash, role)
	return err
}

func (s Store) UpdateManagedUser(ctx context.Context, id int64, role, passwordHash string, disabled bool) error {
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(811295609)"); err != nil {
		return err
	}
	var oldRole, provider string
	if err := tx.QueryRow(ctx, "SELECT role_name, auth_provider FROM accounts WHERE id = $1 FOR UPDATE", id).Scan(&oldRole, &provider); err != nil {
		return err
	}
	if provider != "local" {
		role, passwordHash = oldRole, ""
	}
	if _, err := tx.Exec(ctx, `UPDATE accounts SET role_name = $2, disabled = $3,
		password_hash = coalesce(nullif($4, ''), password_hash),
		session_epoch = session_epoch + CASE WHEN $4 <> '' OR disabled <> $3 THEN 1 ELSE 0 END
		WHERE id = $1`, id, role, disabled, passwordHash); err != nil {
		return err
	}
	var safe bool
	if err := tx.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM accounts WHERE role_name = 'admin' AND NOT disabled AND auth_provider = 'local')").Scan(&safe); err != nil {
		return err
	}
	if !safe {
		return ErrLastAdmin
	}
	return tx.Commit(ctx)
}

type AccountRole struct {
	Name, Label string
	CanWrite    bool
}

func (s Store) Roles(ctx context.Context) ([]AccountRole, error) {
	rows, err := s.DB.Query(ctx, "SELECT name, label, can_write FROM account_roles ORDER BY can_write, (name = 'admin')")
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (AccountRole, error) {
		var role AccountRole
		err := row.Scan(&role.Name, &role.Label, &role.CanWrite)
		return role, err
	})
}

type TokenKind string

const (
	TokenAPI TokenKind = "api"
	TokenMCP TokenKind = "mcp"
)

type APIToken struct {
	ID, OwnerID            int64
	Username, Name, Prefix string
	Kind                   TokenKind
	ReadOnly               bool
	CreatedAt, ExpiresAt   time.Time
	RevokedAt              *time.Time
}

// APITokens lists a user's tokens. Administrators may pass ownerID 0 to list all tokens.
func (s Store) APITokens(ctx context.Context, ownerID int64, page IDPage) ([]APIToken, error) {
	cursor, boundary, order := page.Descending()
	rows, err := s.DB.Query(ctx, `SELECT t.id, t.owner_id, a.username, t.name, t.prefix, t.kind, t.read_only, t.created_at, t.expires_at, t.revoked_at
		FROM api_tokens t JOIN accounts a ON a.id = t.owner_id
		WHERE ($3::bigint = 0 OR t.owner_id = $3) AND t.id`+boundary+`$1 ORDER BY t.id`+order+` LIMIT $2`, cursor, PageSize+1, ownerID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (APIToken, error) {
		var token APIToken
		err := row.Scan(&token.ID, &token.OwnerID, &token.Username, &token.Name, &token.Prefix, &token.Kind, &token.ReadOnly, &token.CreatedAt, &token.ExpiresAt, &token.RevokedAt)
		return token, err
	})
}

func (s Store) APITokenOwnerID(ctx context.Context, username string) (int64, error) {
	var id int64
	err := s.DB.QueryRow(ctx, "SELECT id FROM accounts WHERE username = $1", username).Scan(&id)
	return id, err
}

func (s Store) AddAPIToken(ctx context.Context, owner int64, token APIToken, hash []byte) error {
	tag, err := s.DB.Exec(ctx, `INSERT INTO api_tokens (owner_id, kind, name, prefix, token_hash, expires_at, read_only)
		SELECT id, $2, $3, $4, $5, $6, $7 FROM accounts WHERE id = $1`, owner, token.Kind, token.Name, token.Prefix, hash, token.ExpiresAt, token.ReadOnly)
	if err == nil && tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return err
}

// RevokeAPIToken limits revocation to ownerID unless an administrator passes 0.
func (s Store) RevokeAPIToken(ctx context.Context, ownerID, id int64) error {
	tag, err := s.DB.Exec(ctx, `UPDATE api_tokens SET revoked_at = coalesce(revoked_at, now())
		WHERE id = $1 AND ($2::bigint = 0 OR owner_id = $2)`, id, ownerID)
	if err == nil && tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return err
}

func (s Store) TokenAccess(ctx context.Context, kind TokenKind, hash []byte) (AccountAccess, error) {
	const tokenAccessColumns = accessIdentityColumns + "(r.can_write AND NOT t.read_only)" + accessStateColumns
	return scanAccess(s.DB.QueryRow(ctx, "SELECT "+tokenAccessColumns+" FROM "+accessRelations+
		` JOIN api_tokens t ON t.owner_id = a.id WHERE t.token_hash = $1 AND t.kind = $2 AND t.revoked_at IS NULL AND t.expires_at > now()
		AND (a.auth_provider = 'local' OR a.external_verified_at > now() - interval '12 hours')`, hash, kind))
}
