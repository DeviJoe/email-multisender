package store

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/jackc/pgx/v5"
)

type AuthProvider struct {
	Enabled  bool
	Config   json.RawMessage
	Secret   []byte
	Revision int64
}

func (s Store) AuthProvider(ctx context.Context, name string) (AuthProvider, error) {
	var provider AuthProvider
	err := s.DB.QueryRow(ctx, "SELECT enabled, config, secret, revision FROM auth_providers WHERE provider = $1", name).
		Scan(&provider.Enabled, &provider.Config, &provider.Secret, &provider.Revision)
	if errors.Is(err, pgx.ErrNoRows) {
		err = nil
	}
	return provider, err
}

func (s Store) SaveAuthProvider(ctx context.Context, name string, p AuthProvider) error {
	_, err := s.DB.Exec(ctx, `INSERT INTO auth_providers (provider, enabled, config, secret) VALUES ($1, $2, $3, $4)
		ON CONFLICT (provider) DO UPDATE SET enabled = EXCLUDED.enabled, config = EXCLUDED.config,
		secret = coalesce(EXCLUDED.secret, auth_providers.secret), revision = auth_providers.revision + 1`,
		name, p.Enabled, p.Config, p.Secret)
	return err
}

func (s Store) SignInExternal(ctx context.Context, provider, subject, username, role string, revision int64) (AccountAccess, error) {
	var id int64
	err := s.DB.QueryRow(ctx, `INSERT INTO accounts (username, password_hash, role_name, auth_provider, external_subject, external_revision, external_verified_at)
		SELECT $3, '', $4, provider, $2, revision, now() FROM auth_providers
		WHERE provider = $1 AND enabled AND revision = $5
		ON CONFLICT (auth_provider, external_subject) WHERE external_subject IS NOT NULL
		DO UPDATE SET role_name = EXCLUDED.role_name, external_revision = EXCLUDED.external_revision,
			external_verified_at = EXCLUDED.external_verified_at
		RETURNING id`, provider, subject, username, role, revision).Scan(&id)
	if err != nil {
		return AccountAccess{}, err
	}
	return s.Access(ctx, id)
}

func (s Store) RejectExternalRole(ctx context.Context, provider, subject string, revision int64) error {
	_, err := s.DB.Exec(ctx, `UPDATE accounts SET external_revision = NULL, external_verified_at = NULL,
		session_epoch = session_epoch + 1 WHERE auth_provider = $1 AND external_subject = $2 AND external_revision = $3`,
		provider, subject, revision)
	return err
}
