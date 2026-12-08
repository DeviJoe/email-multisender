package store

import (
	"context"
	"crypto/sha256"
	"errors"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

const MaxFonts = 30

var ErrFontLimit = errors.New("можно загрузить до 30 шрифтов")
var ErrMissingFont = errors.New("один из шрифтов недоступен")

type EditorFont struct {
	ID   uuid.UUID `json:"id"`
	Name string    `json:"name"`
}

func (s Store) Fonts(ctx context.Context, owner int64) ([]EditorFont, error) {
	rows, err := s.DB.Query(ctx, "SELECT id, name FROM editor_fonts WHERE owner_id = $1 ORDER BY lower(name), id", owner)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByName[EditorFont])
}

func (s Store) SaveFont(ctx context.Context, owner int64, name, mediaType string, data []byte) (EditorFont, error) {
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return EditorFont{}, err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, "SELECT id FROM accounts WHERE id = $1 FOR UPDATE", owner); err != nil {
		return EditorFont{}, err
	}
	digest := sha256.Sum256(data)
	var font EditorFont
	err = tx.QueryRow(ctx, "SELECT id, name FROM editor_fonts WHERE owner_id = $1 AND digest = $2", owner, digest[:]).Scan(&font.ID, &font.Name)
	if err == nil {
		return font, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return font, err
	}
	font = EditorFont{uuid.New(), name}
	result, err := tx.Exec(ctx, `
		INSERT INTO editor_fonts (id, owner_id, name, media_type, bytes, digest)
		SELECT $1, $2, $3, $4, $5, $6
		WHERE (SELECT count(*) FROM editor_fonts WHERE owner_id = $2) < $7`, font.ID, owner, name, mediaType, data, digest[:], MaxFonts)
	if err != nil {
		return font, err
	}
	if result.RowsAffected() == 0 {
		return font, ErrFontLimit
	}
	return font, tx.Commit(ctx)
}

func (s Store) Font(ctx context.Context, owner int64, id uuid.UUID) (string, []byte, error) {
	var mediaType string
	var data []byte
	err := s.DB.QueryRow(ctx, `SELECT media_type, bytes FROM editor_fonts
		WHERE id = $1 AND (owner_id = $2 OR ($2 = 0 AND published))`, id, owner).Scan(&mediaType, &data)
	return mediaType, data, err
}

func (s Store) CheckFonts(ctx context.Context, owner int64, fonts []uuid.UUID) error {
	return checkFonts(ctx, s.DB, owner, fonts)
}

func checkFonts(ctx context.Context, db interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, owner int64, fonts []uuid.UUID) error {
	if len(fonts) == 0 {
		return nil
	}
	if len(fonts) > MaxFonts {
		return ErrMissingFont
	}
	var count int
	if err := db.QueryRow(ctx, "SELECT count(*) FROM editor_fonts WHERE owner_id = $1 AND id = ANY($2)", owner, fonts).Scan(&count); err != nil {
		return err
	}
	if count != len(fonts) {
		return ErrMissingFont
	}
	return nil
}
