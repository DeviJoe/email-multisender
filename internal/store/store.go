package store

import (
	"context"
	"embed"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

//go:embed *.sql
var migrations embed.FS

var ErrNotFound = pgx.ErrNoRows
var ErrInvalidRecipients = errors.New("в рассылке должно быть от 1 до 10 000 получателей")
var ErrMissingImage = errors.New("одно из изображений недоступно")
var ErrMissingGroup = errors.New("одна из выбранных групп недоступна")

type Store struct {
	DB           *pgxpool.Pool
	ImagesConfig ImageStorage
}

func (s Store) Migrate(ctx context.Context) error {
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(811295607)"); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, "CREATE TABLE IF NOT EXISTS schema_migrations (name text PRIMARY KEY)"); err != nil {
		return err
	}
	files, err := migrations.ReadDir(".")
	if err != nil {
		return err
	}
	for _, file := range files {
		result, err := tx.Exec(ctx, "INSERT INTO schema_migrations VALUES ($1) ON CONFLICT DO NOTHING", file.Name())
		if err != nil {
			return err
		}
		if result.RowsAffected() == 0 {
			continue
		}
		sql, err := migrations.ReadFile(file.Name())
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, string(sql)); err != nil {
			return fmt.Errorf("%s: %w", file.Name(), err)
		}
	}
	return tx.Commit(ctx)
}

type Account struct {
	ID           int64
	Username     string
	PasswordHash string
}

func (s Store) Account(ctx context.Context, username string) (Account, error) {
	var account Account
	err := s.DB.QueryRow(ctx, "SELECT id, username, password_hash FROM accounts WHERE username = $1 AND auth_provider = 'local' AND NOT disabled", username).
		Scan(&account.ID, &account.Username, &account.PasswordHash)
	return account, err
}

func (s Store) CreateAccount(ctx context.Context, username, hash string) error {
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(811295609)"); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO accounts (username, password_hash, role_name)
		VALUES ($1, $2, CASE WHEN EXISTS (SELECT 1 FROM accounts WHERE auth_provider = 'local'
			AND role_name = 'admin' AND NOT disabled) THEN 'operator' ELSE 'admin' END)`, username, hash); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (s Store) DefaultGateway(ctx context.Context, owner int64) (string, error) {
	var gateway string
	err := s.DB.QueryRow(ctx, "SELECT default_gateway FROM accounts WHERE id = $1", owner).Scan(&gateway)
	return gateway, err
}

func (s Store) SetDefaultGateway(ctx context.Context, owner int64, gateway string) error {
	result, err := s.DB.Exec(ctx, "UPDATE accounts SET default_gateway = $2 WHERE id = $1", owner, gateway)
	if err == nil && result.RowsAffected() == 0 {
		return ErrNotFound
	}
	return err
}

type Group struct {
	ID        int64
	Name      string
	Addresses []string
	Count     int
}

func (s Store) Groups(ctx context.Context, owner int64, page IDPage) ([]Group, error) {
	cursor, boundary, order := page.Descending()
	rows, err := s.DB.Query(ctx, `
		SELECT id, name, cardinality(addresses) FROM mailing_groups
		WHERE owner_id = $1 AND id`+boundary+`$2 ORDER BY id`+order+`LIMIT $3`, owner, cursor, PageSize+1)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (Group, error) {
		var group Group
		err := row.Scan(&group.ID, &group.Name, &group.Count)
		return group, err
	})
}

func (s Store) SelectedGroups(ctx context.Context, owner int64, ids []int64) ([]Group, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	rows, err := s.DB.Query(ctx, `
		SELECT id, name, cardinality(addresses) AS count FROM mailing_groups
		WHERE owner_id = $1 AND id = ANY($2) ORDER BY name, id`, owner, ids)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByNameLax[Group])
}

func (s Store) Group(ctx context.Context, owner, id int64) (Group, error) {
	var group Group
	err := s.DB.QueryRow(ctx, "SELECT id, name, addresses FROM mailing_groups WHERE owner_id = $1 AND id = $2", owner, id).
		Scan(&group.ID, &group.Name, &group.Addresses)
	return group, err
}

func (s Store) SaveGroup(ctx context.Context, owner, id int64, name string, addresses []string) error {
	if id == 0 {
		_, err := s.DB.Exec(ctx, "INSERT INTO mailing_groups (owner_id, name, addresses) VALUES ($1, $2, $3)", owner, name, addresses)
		return err
	}
	result, err := s.DB.Exec(ctx, "UPDATE mailing_groups SET name = $3, addresses = $4 WHERE owner_id = $1 AND id = $2", owner, id, name, addresses)
	if err == nil && result.RowsAffected() == 0 {
		return ErrNotFound
	}
	return err
}

func (s Store) DeleteGroup(ctx context.Context, owner, id int64) error {
	result, err := s.DB.Exec(ctx, "DELETE FROM mailing_groups WHERE owner_id = $1 AND id = $2", owner, id)
	if err == nil && result.RowsAffected() == 0 {
		return ErrNotFound
	}
	return err
}
