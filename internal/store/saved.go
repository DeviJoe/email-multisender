package store

import (
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// MessageDraft contains the editable fields. Sent campaigns retain their own snapshot.
type MessageDraft struct {
	SenderAddress, SenderName, Subject, To, Bcc, Format, Body string
	Gateway                                                   string
	SenderProfileID                                           int64
	Groups, BccGroups                                         []int64
	Newsletter                                                bool
	Schedule                                                  string
	Templated                                                 bool
	VisualEditor                                              bool
	Variables                                                 string
}

type SavedMessage struct {
	ID        int64
	Kind      string
	Title     string
	UpdatedAt time.Time
	Content   MessageDraft
}

func (s Store) SavedMessages(ctx context.Context, owner int64, page IDPage, kind string) ([]SavedMessage, error) {
	cursor, boundary, order := page.Descending()
	rows, err := s.DB.Query(ctx, `
		SELECT id, kind, title, updated_at FROM saved_messages
		WHERE owner_id = $1 AND id`+boundary+`$2 AND ($4 = '' OR kind = $4)
		ORDER BY id`+order+`LIMIT $3`, owner, cursor, PageSize+1, kind)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (SavedMessage, error) {
		var item SavedMessage
		err := row.Scan(&item.ID, &item.Kind, &item.Title, &item.UpdatedAt)
		return item, err
	})
}

func (s Store) SavedMessage(ctx context.Context, owner, id int64) (SavedMessage, error) {
	var item SavedMessage
	err := s.DB.QueryRow(ctx, `
		SELECT id, kind, title, updated_at, content FROM saved_messages WHERE owner_id = $1 AND id = $2`,
		owner, id).Scan(&item.ID, &item.Kind, &item.Title, &item.UpdatedAt, &item.Content)
	return item, err
}

func (s Store) SaveMessage(ctx context.Context, owner int64, item SavedMessage, images []uuid.UUID) (int64, error) {
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	var id int64
	if item.ID == 0 {
		err = tx.QueryRow(ctx, `
			INSERT INTO saved_messages (owner_id, kind, title, content) VALUES ($1, $2, $3, $4) RETURNING id`,
			owner, item.Kind, item.Title, item.Content).Scan(&id)
	} else {
		err = tx.QueryRow(ctx, `
			UPDATE saved_messages SET title = $4, content = $5, updated_at = now()
			WHERE owner_id = $1 AND id = $2 AND kind = $3 RETURNING id`,
			owner, item.ID, item.Kind, item.Title, item.Content).Scan(&id)
	}
	if err != nil {
		return 0, err
	}
	if len(images) != 0 {
		// Lock images before editing links so concurrent image deletion takes the same locks in the same order.
		rows, err := tx.Query(ctx, "SELECT id FROM images WHERE owner_id = $1 AND id = ANY($2) ORDER BY id FOR KEY SHARE", owner, images)
		if err != nil {
			return 0, err
		}
		available, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
		if err != nil {
			return 0, err
		}
		if len(available) != len(images) {
			return 0, ErrMissingImage
		}
	}
	if _, err := tx.Exec(ctx, "DELETE FROM saved_message_images WHERE message_id = $1", id); err != nil {
		return 0, err
	}
	if len(images) != 0 {
		_, err := tx.Exec(ctx, `
			INSERT INTO saved_message_images (message_id, image_id)
			SELECT $1, unnest($2::uuid[])`, id, images)
		if err != nil {
			return 0, err
		}
	}
	return id, tx.Commit(ctx)
}

func (s Store) DeleteMessage(ctx context.Context, owner, id int64) error {
	result, err := s.DB.Exec(ctx, "DELETE FROM saved_messages WHERE owner_id = $1 AND id = $2", owner, id)
	if err == nil && result.RowsAffected() == 0 {
		return ErrNotFound
	}
	return err
}
