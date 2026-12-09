package store

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

const (
	ImagePostgres   = "postgres"
	ImageFilesystem = "filesystem"
	ImageS3         = "s3"
)

type ImageBlobStore interface {
	Put(ctx context.Context, id uuid.UUID, mediaType string, data []byte) error
	Get(ctx context.Context, id uuid.UUID) ([]byte, error)
	Delete(ctx context.Context, id uuid.UUID) error
}

type ImageStorage struct {
	Backend    string
	Filesystem ImageBlobStore
	S3         ImageBlobStore
	CDN        *url.URL
}

func (s ImageStorage) HasExternalBackend() bool {
	return s.Filesystem != nil || s.S3 != nil
}

func (s ImageStorage) blobs(backend string) (ImageBlobStore, error) {
	switch backend {
	case ImageFilesystem:
		if s.Filesystem != nil {
			return s.Filesystem, nil
		}
	case ImageS3:
		if s.S3 != nil {
			return s.S3, nil
		}
	}
	return nil, fmt.Errorf("хранилище изображений %q не настроено", backend)
}

func ImageObjectKey(id uuid.UUID) string {
	return "images/" + id.String()
}

func (s Store) saveExternalImages(ctx context.Context, owner int64, images []Image, backend string) error {
	blobs, err := s.ImagesConfig.blobs(backend)
	if err != nil {
		return err
	}
	ids := make([]uuid.UUID, len(images))
	for i, image := range images {
		ids[i] = image.ID
	}
	// Reserve cleanup before writing objects. Failed uploads or database commits leave cleanup records.
	if _, err := s.DB.Exec(ctx, `INSERT INTO image_blob_cleanup (image_id, storage_backend, ready_at)
		SELECT id, $2, now() + interval '10 minutes' FROM unnest($1::uuid[]) AS uploads(id)`, ids, backend); err != nil {
		return err
	}
	for _, image := range images {
		if err := blobs.Put(ctx, image.ID, image.MediaType, image.Bytes); err != nil {
			return err
		}
	}

	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	// A publish operation must still own its reservation.
	result, err := tx.Exec(ctx, "DELETE FROM image_blob_cleanup WHERE image_id = ANY($1)", ids)
	if err != nil {
		return err
	}
	if result.RowsAffected() != int64(len(images)) {
		return errors.New("срок сохранения изображений истёк")
	}
	_, err = tx.CopyFrom(ctx, pgx.Identifier{"images"}, []string{"id", "owner_id", "name", "media_type", "storage_backend", "byte_size"},
		pgx.CopyFromSlice(len(images), func(index int) ([]any, error) {
			image := images[index]
			return []any{image.ID, owner, image.Name, image.MediaType, backend, len(image.Bytes)}, nil
		}))
	if err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (s Store) loadImageBytes(ctx context.Context, image *Image) error {
	if image.backend == ImagePostgres {
		return nil
	}
	blobs, err := s.ImagesConfig.blobs(image.backend)
	if err != nil {
		return err
	}
	image.Bytes, err = blobs.Get(ctx, image.ID)
	if err == nil && len(image.Bytes) != image.Size {
		return errors.New("размер файла изображения отличается от сохранённого")
	}
	return err
}

// CleanupImageBlob deletes one due object. The row lock prevents concurrent workers from claiming it.
func (s Store) CleanupImageBlob(ctx context.Context) (bool, error) {
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	var id uuid.UUID
	var backend string
	err = tx.QueryRow(ctx, `SELECT image_id, storage_backend FROM image_blob_cleanup
		WHERE ready_at <= now() ORDER BY ready_at, image_id LIMIT 1 FOR UPDATE SKIP LOCKED`).Scan(&id, &backend)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	blobs, deleteErr := s.ImagesConfig.blobs(backend)
	if deleteErr == nil {
		remote, cancel := context.WithTimeout(ctx, 5*time.Second)
		deleteErr = blobs.Delete(remote, id)
		cancel()
	}
	if deleteErr == nil {
		_, err = tx.Exec(ctx, "DELETE FROM image_blob_cleanup WHERE image_id = $1", id)
	} else {
		_, err = tx.Exec(ctx, "UPDATE image_blob_cleanup SET ready_at = now() + interval '1 minute' WHERE image_id = $1", id)
	}
	if err != nil {
		return true, errors.Join(err, deleteErr)
	}
	return true, errors.Join(tx.Commit(ctx), deleteErr)
}
