package main

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/DeviJoe/email-multisender/internal/store"
	"github.com/google/uuid"
)

func TestImageBlobStorage(t *testing.T) {
	id := uuid.New()
	data := []byte("image payload")
	var remote []byte
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/mailer-test/"+store.ImageObjectKey(id) ||
			!strings.HasPrefix(r.Header.Get("Authorization"), "AWS4-HMAC-SHA256 ") {
			t.Error("expected signed request for the image object")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		switch r.Method {
		case http.MethodPut:
			if r.Header.Get("Content-Type") != "image/png" {
				t.Error("image media type was not preserved")
			}
			var err error
			remote, err = io.ReadAll(r.Body)
			if err != nil {
				t.Error(err)
			}
		case http.MethodGet:
			_, _ = w.Write(remote)
		case http.MethodDelete:
			remote = nil
			w.WriteHeader(http.StatusNoContent)
		}
	}))
	defer server.Close()
	t.Setenv("IMAGE_FILES_DIR", t.TempDir())
	t.Setenv("IMAGE_STORAGE", "s3")
	t.Setenv("IMAGE_S3_ENDPOINT", server.URL)
	t.Setenv("IMAGE_S3_BUCKET", "mailer-test")
	t.Setenv("IMAGE_S3_ACCESS_KEY_ID", "image-test")
	t.Setenv("IMAGE_S3_SECRET_ACCESS_KEY", "image-test-secret")
	t.Setenv("IMAGE_CDN_BASE_URL", "https://images.example.org")
	config, err := configuredImageStorage()
	if err != nil {
		t.Fatal(err)
	}
	for name, backend := range map[string]store.ImageBlobStore{"s3": config.S3, "filesystem": config.Filesystem} {
		t.Run(name, func(t *testing.T) {
			if err := backend.Put(t.Context(), id, "image/png", data); err != nil {
				t.Fatal(err)
			}
			actual, err := backend.Get(t.Context(), id)
			if err != nil || !bytes.Equal(actual, data) {
				t.Fatalf("read stored image: %q, %v", actual, err)
			}
			if err := backend.Delete(t.Context(), id); err != nil {
				t.Fatal(err)
			}
			if actual, err := backend.Get(t.Context(), id); err == nil && len(actual) != 0 {
				t.Fatal("image remained readable after deletion")
			}
		})
	}
}
