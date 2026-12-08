package store

import (
	"context"

	"github.com/jackc/pgx/v5"
)

type SenderProfile struct {
	ID      int64
	Name    string
	Address string
}

func (s Store) SenderProfiles(ctx context.Context, owner int64, page IDPage, allowed []string) ([]SenderProfile, error) {
	cursor, boundary, order := page.Descending()
	rows, err := s.DB.Query(ctx, `
		SELECT id, name, address FROM sender_profiles
		WHERE owner_id = $1 AND id`+boundary+`$2 AND ($4::text[] IS NULL OR address = ANY($4))
		ORDER BY id`+order+`LIMIT $3`, owner, cursor, PageSize+1, allowed)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByName[SenderProfile])
}

func (s Store) SenderProfile(ctx context.Context, owner, id int64) (SenderProfile, error) {
	var profile SenderProfile
	err := s.DB.QueryRow(ctx, "SELECT id, name, address FROM sender_profiles WHERE owner_id = $1 AND id = $2", owner, id).
		Scan(&profile.ID, &profile.Name, &profile.Address)
	return profile, err
}

func (s Store) AllSenderProfiles(ctx context.Context, owner int64) ([]SenderProfile, error) {
	rows, err := s.DB.Query(ctx, "SELECT id, name, address FROM sender_profiles WHERE owner_id = $1 ORDER BY name, address, id", owner)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByName[SenderProfile])
}

func (s Store) SaveSenderProfile(ctx context.Context, owner int64, profile SenderProfile) error {
	if profile.ID == 0 {
		_, err := s.DB.Exec(ctx, "INSERT INTO sender_profiles (owner_id, name, address) VALUES ($1, $2, $3)",
			owner, profile.Name, profile.Address)
		return err
	}
	result, err := s.DB.Exec(ctx, "UPDATE sender_profiles SET name = $3, address = $4 WHERE owner_id = $1 AND id = $2",
		owner, profile.ID, profile.Name, profile.Address)
	if err == nil && result.RowsAffected() == 0 {
		return ErrNotFound
	}
	return err
}

func (s Store) DeleteSenderProfile(ctx context.Context, owner, id int64) error {
	result, err := s.DB.Exec(ctx, "DELETE FROM sender_profiles WHERE owner_id = $1 AND id = $2", owner, id)
	if err == nil && result.RowsAffected() == 0 {
		return ErrNotFound
	}
	return err
}
