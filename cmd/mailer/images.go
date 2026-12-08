package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/DeviJoe/email-multisender/internal/content"
	"github.com/DeviJoe/email-multisender/internal/store"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/google/uuid"
)

func configuredImageStorage() (store.ImageStorage, error) {
	config := store.ImageStorage{Backend: env("IMAGE_STORAGE", store.ImagePostgres)}
	switch config.Backend {
	case store.ImagePostgres, store.ImageFilesystem, store.ImageS3:
	default:
		return config, errors.New("IMAGE_STORAGE должен быть postgres, filesystem или s3")
	}

	dir := os.Getenv("IMAGE_FILES_DIR")
	if dir == "" && config.Backend == store.ImageFilesystem {
		dir = "/var/lib/mailer/images"
	}
	if dir != "" {
		if !filepath.IsAbs(dir) {
			return config, errors.New("IMAGE_FILES_DIR должен быть абсолютным путём")
		}
		if err := os.MkdirAll(dir, 0750); err != nil {
			return config, err
		}
		config.Filesystem = filesystemImages{directory: dir}
	}

	bucket, key, secret := os.Getenv("IMAGE_S3_BUCKET"), os.Getenv("IMAGE_S3_ACCESS_KEY_ID"), os.Getenv("IMAGE_S3_SECRET_ACCESS_KEY")
	if config.Backend == store.ImageS3 || bucket != "" || key != "" || secret != "" {
		if bucket == "" || key == "" || secret == "" || strings.ContainsAny(bucket, "/\\") {
			return config, errors.New("укажите IMAGE_S3_BUCKET, IMAGE_S3_ACCESS_KEY_ID и IMAGE_S3_SECRET_ACCESS_KEY")
		}
		endpoint, err := imageOrigin(env("IMAGE_S3_ENDPOINT", "https://storage.yandexcloud.net"), true)
		if err != nil {
			return config, errors.New("некорректный IMAGE_S3_ENDPOINT")
		}
		client := s3.New(s3.Options{
			Region: env("IMAGE_S3_REGION", "ru-central1"), BaseEndpoint: aws.String(endpoint.String()), UsePathStyle: true,
			RequestChecksumCalculation: aws.RequestChecksumCalculationWhenRequired,
			ResponseChecksumValidation: aws.ResponseChecksumValidationWhenRequired,
			Credentials: aws.CredentialsProviderFunc(func(context.Context) (aws.Credentials, error) {
				return aws.Credentials{AccessKeyID: key, SecretAccessKey: secret}, nil
			}),
			HTTPClient: &http.Client{Timeout: 8 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			}},
		})
		config.S3 = s3Images{client: client, bucket: bucket}
	}

	if value := os.Getenv("IMAGE_CDN_BASE_URL"); value != "" {
		cdn, err := imageOrigin(value, false)
		if err != nil || config.S3 == nil {
			return config, errors.New("для IMAGE_CDN_BASE_URL укажите HTTPS-адрес CDN и настройки S3")
		}
		config.CDN = cdn
	}
	return config, nil
}

func imageOrigin(value string, allowHTTP bool) (*url.URL, error) {
	parsed, err := url.Parse(value)
	if err != nil || parsed.Hostname() == "" || parsed.User != nil || parsed.RawQuery != "" ||
		parsed.ForceQuery || parsed.Fragment != "" || (parsed.Scheme != "https" && !(allowHTTP && parsed.Scheme == "http")) {
		return nil, errors.New("ожидается URL сервера изображений")
	}
	return parsed, nil
}

type filesystemImages struct{ directory string }

func (s filesystemImages) Put(ctx context.Context, id uuid.UUID, _ string, data []byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	f, err := os.CreateTemp(s.directory, ".image-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, writeErr := f.Write(data)
	if writeErr == nil {
		writeErr = f.Sync()
	}
	if err := errors.Join(writeErr, f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), filepath.Join(s.directory, id.String()))
}

func (s filesystemImages) Get(ctx context.Context, id uuid.UUID) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	f, err := os.OpenInRoot(s.directory, id.String())
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return readImageBlob(f)
}

func (s filesystemImages) Delete(ctx context.Context, id uuid.UUID) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	err := os.Remove(filepath.Join(s.directory, id.String()))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

type s3Images struct {
	client *s3.Client
	bucket string
}

func (s s3Images) Put(ctx context.Context, id uuid.UUID, mediaType string, data []byte) error {
	_, err := s.client.PutObject(ctx, &s3.PutObjectInput{
		Bucket: aws.String(s.bucket), Key: aws.String(store.ImageObjectKey(id)),
		Body: bytes.NewReader(data), ContentType: aws.String(mediaType),
	})
	return err
}

func (s s3Images) Get(ctx context.Context, id uuid.UUID) ([]byte, error) {
	result, err := s.client.GetObject(ctx, &s3.GetObjectInput{Bucket: aws.String(s.bucket), Key: aws.String(store.ImageObjectKey(id))})
	if err != nil {
		return nil, err
	}
	defer result.Body.Close()
	return readImageBlob(result.Body)
}

func (s s3Images) Delete(ctx context.Context, id uuid.UUID) error {
	_, err := s.client.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: aws.String(s.bucket), Key: aws.String(store.ImageObjectKey(id))})
	return err
}

func readImageBlob(r io.Reader) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(r, content.MaxImageBytes+1))
	if err == nil && len(data) > content.MaxImageBytes {
		return nil, errors.New("хранимое изображение превышает 3 МиБ")
	}
	return data, err
}

func cleanupImages(ctx context.Context, s store.Store) {
	for ctx.Err() == nil {
		work, cancel := context.WithTimeout(ctx, 10*time.Second)
		found, err := s.CleanupImageBlob(work)
		cancel()
		if err != nil && ctx.Err() == nil {
			slog.Error("image cleanup", "error", err)
		}
		if found && err == nil {
			continue
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(5 * time.Second):
		}
	}
}
