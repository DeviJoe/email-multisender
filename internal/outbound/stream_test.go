package outbound

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/DeviJoe/email-multisender/internal/store"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestEngagementNotification(t *testing.T) {
	const data = `{"eventId":"visit-4","eventType":"Click","mail":{"messageId":"postbox-1","timestamp":"2026-12-09T10:00:00Z","headers":[{"name":"X-Multisender-Delivery-ID","value":"960339ef-8706-44d0-a55e-aa56429092c4"}]},"click":{"timestamp":"2026-12-09T10:20:00Z","url":"https://example.org/program?from=mail","userAgent":"Mozilla/5.0 (iPhone)","ipAddress":"192.0.2.3"}}`
	events, err := parseEvent([]byte(data))
	if err != nil || len(events) != 1 {
		t.Fatalf("parse click: %+v, %v", events, err)
	}
	event := events[0]
	if event.Kind != "click" || event.Key != "visit-4" || event.Status != "" || event.Suppression != "" ||
		event.Device != "mobile" || event.Link != "https://example.org/program?from=mail" ||
		event.At.Minute() != 20 || event.CorrelationID.String() != "960339ef-8706-44d0-a55e-aa56429092c4" {
		t.Fatalf("unexpected click event: %+v", event)
	}
}

func TestReadersAcquireIndependentStreamLocks(t *testing.T) {
	dsn := os.Getenv("MAILER_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set MAILER_TEST_DATABASE_URL to verify stream reader locks")
	}
	db, err := pgxpool.New(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	described := make(chan string, 3)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var input struct{ StreamName string }
		if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		described <- input.StreamName
		_, _ = w.Write([]byte(`{"StreamDescription":{"Shards":[]}}`))
	}))
	defer server.Close()

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	var readers sync.WaitGroup
	defer func() {
		cancel()
		readers.Wait()
	}()
	start := func(name string) {
		stream := Stream{Client: NewClient("test", "test"), Store: store.Store{DB: db}, Endpoint: server.URL, Name: name}
		readers.Go(func() {
			if err := stream.consumeAsLeader(ctx); err != nil && ctx.Err() == nil {
				t.Error(err)
			}
		})
	}
	first, second := uuid.NewString(), uuid.NewString()
	start(first)
	start(first)
	start(second)
	seen := map[string]bool{}
	for range 2 {
		select {
		case name := <-described:
			if seen[name] {
				t.Fatalf("two readers acquired the same stream lock for %s", name)
			}
			seen[name] = true
		case <-ctx.Done():
			t.Fatalf("expected both streams to be read concurrently, saw %d", len(seen))
		}
	}
}
