package store

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

var ErrImageInUse = errors.New("изображение используется в письме, черновике или шаблоне")

type Image struct {
	ID        uuid.UUID
	LibraryID int64
	Name      string
	MediaType string
	Bytes     []byte
	PublicURL string
	Size      int
	CreatedAt time.Time
	InUse     bool
	backend   string
}

func (s Store) SaveImage(ctx context.Context, owner int64, image Image) error {
	return s.SaveImages(ctx, owner, []Image{image})
}

func (s Store) SaveImages(ctx context.Context, owner int64, images []Image) error {
	if len(images) == 0 {
		return nil
	}
	if backend := s.ImagesConfig.Backend; backend != "" && backend != ImagePostgres {
		return s.saveExternalImages(ctx, owner, images, backend)
	}
	_, err := s.DB.CopyFrom(ctx, pgx.Identifier{"images"}, []string{"id", "owner_id", "name", "media_type", "bytes"},
		pgx.CopyFromSlice(len(images), func(index int) ([]any, error) {
			image := images[index]
			return []any{image.ID, owner, image.Name, image.MediaType, image.Bytes}, nil
		}))
	return err
}

func (s Store) Images(ctx context.Context, owner int64, page IDPage) ([]Image, error) {
	cursor, boundary, order := page.Descending()
	rows, err := s.DB.Query(ctx, `
		SELECT i.id, i.library_id, coalesce(nullif(i.name, ''), 'Изображение'), i.media_type,
			coalesce(i.byte_size, octet_length(i.bytes)), i.created_at,
			EXISTS (SELECT 1 FROM campaign_images WHERE image_id = i.id)
			OR EXISTS (SELECT 1 FROM saved_message_images WHERE image_id = i.id)
		FROM images i WHERE owner_id = $1 AND library_id`+boundary+`$2 ORDER BY library_id`+order+`LIMIT $3`,
		owner, cursor, PageSize+1)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (Image, error) {
		var image Image
		err := row.Scan(&image.ID, &image.LibraryID, &image.Name, &image.MediaType, &image.Size, &image.CreatedAt, &image.InUse)
		return image, err
	})
}

func (s Store) OwnsImage(ctx context.Context, owner int64, id uuid.UUID) (bool, error) {
	var exists bool
	err := s.DB.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM images WHERE id = $1 AND owner_id = $2)", id, owner).Scan(&exists)
	return exists, err
}

func (s Store) Image(ctx context.Context, owner int64, id uuid.UUID) (Image, error) {
	image := Image{ID: id}
	err := s.DB.QueryRow(ctx, `SELECT media_type, bytes, created_at, storage_backend, coalesce(byte_size, octet_length(bytes))
		FROM images WHERE id = $1 AND owner_id = $2`, id, owner).
		Scan(&image.MediaType, &image.Bytes, &image.CreatedAt, &image.backend, &image.Size)
	if err != nil {
		return image, err
	}
	err = s.loadImageBytes(ctx, &image)
	return image, err
}

func (s Store) CampaignImages(ctx context.Context, campaign int64) ([]Image, error) {
	rows, err := s.DB.Query(ctx, `
		SELECT i.id, i.media_type, i.bytes, i.storage_backend, coalesce(i.byte_size, octet_length(i.bytes)) FROM images i
		JOIN campaign_images ci ON ci.image_id = i.id WHERE ci.campaign_id = $1 ORDER BY i.id`, campaign)
	if err != nil {
		return nil, err
	}
	images, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Image, error) {
		var image Image
		err := row.Scan(&image.ID, &image.MediaType, &image.Bytes, &image.backend, &image.Size)
		return image, err
	})
	if err != nil {
		return nil, err
	}
	for i := range images {
		image := &images[i]
		if cdn := s.ImagesConfig.CDN; image.backend == ImageS3 && cdn != nil {
			image.PublicURL = cdn.JoinPath(ImageObjectKey(image.ID)).String()
		} else if err := s.loadImageBytes(ctx, image); err != nil {
			return nil, err
		}
	}
	return images, nil
}

func (s Store) DeleteImage(ctx context.Context, owner int64, id uuid.UUID, confirmInUse bool) error {
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	// A new draft or campaign must lock the same image before it can reference it.
	var backend string
	if err := tx.QueryRow(ctx, "SELECT storage_backend FROM images WHERE id = $1 AND owner_id = $2 FOR UPDATE", id, owner).Scan(&backend); err != nil {
		return err
	}
	if confirmInUse {
		if _, err := tx.Exec(ctx, "DELETE FROM campaign_images WHERE image_id = $1", id); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "DELETE FROM saved_message_images WHERE image_id = $1", id); err != nil {
			return err
		}
	} else {
		var inUse bool
		err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM campaign_images WHERE image_id = $1)
			OR EXISTS (SELECT 1 FROM saved_message_images WHERE image_id = $1)`, id).Scan(&inUse)
		if err != nil {
			return err
		}
		if inUse {
			return ErrImageInUse
		}
	}
	if _, err := tx.Exec(ctx, "DELETE FROM images WHERE id = $1", id); err != nil {
		return err
	}
	if backend != ImagePostgres {
		if _, err := tx.Exec(ctx, "INSERT INTO image_blob_cleanup (image_id, storage_backend) VALUES ($1, $2)", id, backend); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}
