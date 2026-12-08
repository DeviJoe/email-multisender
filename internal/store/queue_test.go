package store

import (
	"errors"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

// This test uses an isolated schema and needs a local PostgreSQL connection.
func TestCampaignQueueAndDeliveryEvents(t *testing.T) {
	dsn := os.Getenv("MAILER_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set MAILER_TEST_DATABASE_URL to verify PostgreSQL queue transitions")
	}
	ctx := t.Context()
	base, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer base.Close()
	schema := "verify_" + uuid.New().String()[:8]
	if _, err := base.Exec(ctx, "CREATE SCHEMA "+schema); err != nil {
		t.Fatal(err)
	}
	defer base.Exec(ctx, "DROP SCHEMA "+schema+" CASCADE")

	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	s := Store{DB: pool}
	if err := s.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateAccount(ctx, "verify", "hash"); err != nil {
		t.Fatal(err)
	}
	account, err := s.Account(ctx, "verify")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SaveGroup(ctx, account.ID, 0, "Участники", []string{"a@example.com", "b@example.com"}); err != nil {
		t.Fatal(err)
	}
	groups, err := s.Groups(ctx, account.ID, IDPage{})
	if err != nil || len(groups) != 1 {
		t.Fatalf("groups: %+v, %v", groups, err)
	}
	input := CampaignInput{
		Campaign:  Campaign{SenderAddress: "mail@vrnctf.ru", Subject: "Привет 🎉", HTML: "<p>Тест</p>", Text: "Тест", Mode: "postbox", Newsletter: true},
		RequestID: uuid.New(), To: []string{"b@example.com"}, Bcc: []string{"a@example.com"}, Groups: []int64{groups[0].ID},
	}
	campaign, err := s.Enqueue(ctx, account.ID, input)
	if err != nil {
		t.Fatal(err)
	}
	duplicate, err := s.Enqueue(ctx, account.ID, input)
	if err != nil || campaign != duplicate {
		t.Fatalf("duplicate campaign: %d / %d, %v", campaign, duplicate, err)
	}
	if _, claimed, err := s.Claim(ctx, "test", time.Second, time.Second, 1); err != nil || claimed {
		t.Fatalf("test worker claimed a real campaign: %t, %v", claimed, err)
	}
	first, claimed, err := s.Claim(ctx, "postbox", time.Second, 20*time.Second, 1)
	if err != nil || !claimed || first.Address != "a@example.com" || !first.BlindCopy || first.CorrelationID == uuid.Nil || first.Gateway != GatewayDevijoe {
		t.Fatalf("unexpected first delivery: %+v, %t, %v", first, claimed, err)
	}
	if _, claimed, err := s.Claim(ctx, "postbox", time.Second, 20*time.Second, 1); err != nil || claimed {
		t.Fatalf("a job bypassed the batch pause: %t, %v", claimed, err)
	}
	if err := s.Finish(ctx, first.DeliveryID, Outcome{Status: "unknown"}); err != nil {
		t.Fatal(err)
	}
	at := time.Now().UTC()
	events := []Event{
		{CorrelationID: first.CorrelationID, ProviderID: "postbox-message", Status: "delivered", Address: first.Address, At: at},
		{ProviderID: "postbox-message", Status: "delayed", Address: first.Address, At: at.Add(-time.Minute)},
		{ProviderID: "postbox-message", Status: "accepted", At: at.Add(-2 * time.Minute)},
	}
	if err := s.RecordEvents(ctx, "test-stream", "shard-0", Checkpoint{Sequence: "2"}, events); err != nil {
		t.Fatal(err)
	}
	point, err := s.Checkpoint(ctx, "test-stream", "shard-0")
	if err != nil || point.Sequence != "2" {
		t.Fatalf("checkpoint: %+v, %v", point, err)
	}
	pending, err := s.Deliveries(ctx, account.ID, 0, DeliveryPage{}, "", "")
	if err != nil || len(pending) != 1 || pending[0].Address != "b@example.com" {
		t.Fatalf("pending deliveries: %+v, %v", pending, err)
	}
	rows, err := s.Deliveries(ctx, account.ID, campaign, DeliveryPage{}, "delivered", "a@")
	if err != nil || len(rows) != 1 || !rows[0].BlindCopy {
		t.Fatalf("filtered deliveries: %+v, %v", rows, err)
	}
	item, err := s.Campaign(ctx, account.ID, campaign)
	if err != nil || item.Delivered != 1 || item.Pending != 1 || item.Total != 2 || item.Unknown != 0 {
		t.Fatalf("campaign totals: %+v, %v", item.Counts, err)
	}
	if err := s.ChangeCampaignHistory(ctx, account.ID, campaign, "delete"); !errors.Is(err, ErrCampaignPending) {
		t.Fatalf("deleting an active campaign: %v", err)
	}

	complaint := Event{ProviderID: "postbox-message", Address: first.Address, Suppression: Complaint, At: at}
	input.Groups = nil
	input.Bcc = nil
	input.To = []string{"a@example.com", "b@example.com", "c@example.com"}
	input.RequestID = uuid.New()
	input.ScheduledAt = time.Now().Add(time.Hour)
	input.Gateway = GatewayKotz1k
	input.Newsletter = true
	input.SourceFormat, input.SourceBody = "markdown", "**Письмо**"
	future, err := s.Enqueue(ctx, account.ID, input)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.RecordEvents(ctx, "test-stream", "shard-0", Checkpoint{Sequence: "3"}, []Event{complaint}); err != nil {
		t.Fatal(err)
	}
	var token uuid.UUID
	if err := s.DB.QueryRow(ctx, "SELECT correlation_id FROM deliveries WHERE campaign_id = $1 AND address = 'b@example.com'", future).Scan(&token); err != nil {
		t.Fatal(err)
	}
	if err := s.Unsubscribe(ctx, token); err != nil {
		t.Fatal(err)
	}
	if err := s.Unsubscribe(ctx, token); err != nil {
		t.Fatal(err)
	}
	audience, err := s.Audience(ctx, account.ID, input)
	if err != nil || audience.Eligible() != 1 || audience.Complaints != 1 || audience.Unsubscribed != 1 {
		t.Fatalf("unexpected preview: %+v, %v", audience, err)
	}
	preview, err := s.CopyCampaign(ctx, account.ID, future)
	if err != nil || preview.Gateway != GatewayKotz1k || preview.Format != "markdown" || preview.Body != "**Письмо**" || !preview.Newsletter {
		t.Fatalf("unexpected copy: %+v, %v", preview, err)
	}
	excluded, err := s.DeliveryReport(ctx, account.ID, future, true)
	if err != nil || len(excluded) != 2 || excluded[0].Exclusion != Complaint || excluded[1].Exclusion != Unsubscribed {
		t.Fatalf("unexpected errors report: %+v, %v", excluded, err)
	}
	if _, err := s.DB.Exec(ctx, "UPDATE send_schedule SET next_send_at = now()"); err != nil {
		t.Fatal(err)
	}
	if _, claimed, err := s.Claim(ctx, "postbox", time.Second, time.Second, 1); err != nil || claimed {
		t.Fatalf("future campaign sent early: %t, %v", claimed, err)
	}

	input.RequestID, input.ScheduledAt = uuid.New(), time.Time{}
	now, err := s.Enqueue(ctx, account.ID, input)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetQueueState(ctx, account.ID, now, "paused"); err != nil {
		t.Fatal(err)
	}
	if _, claimed, err := s.Claim(ctx, "postbox", time.Second, time.Second, 1); err != nil || claimed {
		t.Fatalf("paused campaign claimed a recipient: %t, %v", claimed, err)
	}
	if err := s.SetQueueState(ctx, account.ID, now, "active"); err != nil {
		t.Fatal(err)
	}
	inFlight, claimed, err := s.Claim(ctx, "postbox", time.Second, time.Second, 1)
	if err != nil || !claimed || inFlight.Address != "c@example.com" || inFlight.Gateway != GatewayKotz1k {
		t.Fatalf("unexpected recipient on resume: %+v, %t, %v", inFlight, claimed, err)
	}
	if err := s.SetQueueState(ctx, account.ID, now, "cancelled"); err != nil {
		t.Fatal(err)
	}
	if err := s.Finish(ctx, inFlight.DeliveryID, Outcome{Status: "retry", RetryAfter: time.Minute}); err != nil {
		t.Fatal(err)
	}
	item, err = s.Campaign(ctx, account.ID, now)
	if err != nil || item.Cancelled != 1 || item.Pending != 0 || item.Excluded != 2 {
		t.Fatalf("cancelled campaign requeued a retry: %+v, %v", item.Counts, err)
	}

	if err := s.ChangeCampaignHistory(ctx, account.ID, campaign, "archive"); err != nil {
		t.Fatal(err)
	}
	archive, err := s.Campaigns(ctx, account.ID, IDPage{}, true)
	if err != nil || len(archive) != 1 || archive[0].ID != campaign || archive[0].Delivered != 1 {
		t.Fatalf("archive: %+v, %v", archive, err)
	}
	if err := s.ChangeCampaignHistory(ctx, account.ID, campaign, "delete"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Campaign(ctx, account.ID, campaign); !errors.Is(err, ErrNotFound) {
		t.Fatalf("deleted campaign is still visible: %v", err)
	}
	exists, err := s.HasUnsubscribe(ctx, first.CorrelationID)
	if err != nil || !exists {
		t.Fatalf("existing unsubscribe link was lost: %t, %v", exists, err)
	}
	event := Event{ProviderID: "postbox-message", Address: first.Address, Suppression: Unsubscribed, At: at}
	if err := s.RecordEvents(ctx, "test-stream", "shard-0", Checkpoint{Sequence: "4"}, []Event{event}); err != nil {
		t.Fatal(err)
	}
	audience, err = s.Audience(ctx, account.ID, input)
	if err != nil || audience.Unsubscribed != 2 {
		t.Fatalf("deleted campaign no longer suppresses its recipients: %+v, %v", audience, err)
	}
	if err := s.Unsubscribe(ctx, first.CorrelationID); err != nil {
		t.Fatal(err)
	}

	t.Run("campaign batches and required pause", func(t *testing.T) {
		if err := s.SaveGroup(ctx, account.ID, 0, "Скрытые получатели", []string{"e@example.invalid", "h@example.invalid"}); err != nil {
			t.Fatal(err)
		}
		group, err := s.Groups(ctx, account.ID, IDPage{})
		if err != nil || len(group) < 1 {
			t.Fatalf("group setup: %+v, %v", group, err)
		}
		groupID := group[0].ID
		batchInput := CampaignInput{
			Campaign:  Campaign{SenderAddress: "mail@example.invalid", Subject: "Партии", Mode: "test"},
			RequestID: uuid.New(), BatchSize: 2,
			To:        []string{"a@example.com", "d@example.invalid", "e@example.invalid", "f@example.invalid", "g@example.invalid"},
			BccGroups: []int64{groupID},
		}
		id, err := s.Enqueue(ctx, account.ID, batchInput)
		if err != nil {
			t.Fatal(err)
		}
		deliveries, err := s.DeliveryReport(ctx, account.ID, id, false)
		if err != nil || len(deliveries) != 6 {
			t.Fatalf("batch audience: %+v, %v", deliveries, err)
		}
		for i, batch := range []int{0, 1, 1, 2, 2, 3} {
			if deliveries[i].BatchNumber != batch {
				t.Fatalf("delivery %s: batch %d, want %d", deliveries[i].Address, deliveries[i].BatchNumber, batch)
			}
		}
		if !deliveries[2].BlindCopy {
			t.Fatal("duplicate visible recipient lost blind copy status")
		}
		if err := s.DeleteGroup(ctx, account.ID+1, groupID); !errors.Is(err, ErrNotFound) {
			t.Fatalf("group deletion by another account: %v", err)
		}
		if err := s.DeleteGroup(ctx, account.ID, groupID); err != nil {
			t.Fatal(err)
		}
		if _, err := s.Audience(ctx, account.ID, batchInput); !errors.Is(err, ErrMissingGroup) {
			t.Fatalf("deleted group still expands: %v", err)
		}
		if _, err := s.DB.Exec(ctx, "UPDATE send_schedule SET next_send_at = now(), batch_count = 0"); err != nil {
			t.Fatal(err)
		}
		for _, delivery := range deliveries[1:3] {
			job, claimed, err := s.Claim(ctx, "test", 0, time.Minute, MaxBatchSize)
			if err != nil || !claimed || job.DeliveryID != delivery.ID {
				t.Fatalf("first batch: %d, %t, %v", job.DeliveryID, claimed, err)
			}
		}
		if _, claimed, err := s.Claim(ctx, "test", 0, time.Minute, MaxBatchSize); err != nil || claimed {
			t.Fatalf("second batch skipped the pause: %t, %v", claimed, err)
		}
		if _, err := s.DB.Exec(ctx, "UPDATE campaigns SET last_dispatch_at = now() - interval '2 minutes' WHERE id = $1", id); err != nil {
			t.Fatal(err)
		}
		if job, claimed, err := s.Claim(ctx, "test", 0, time.Minute, MaxBatchSize); err != nil || !claimed || job.DeliveryID != deliveries[3].ID {
			t.Fatalf("second batch did not resume: %d, %t, %v", job.DeliveryID, claimed, err)
		}
	})

	t.Run("deleting an image used by a campaign and draft", func(t *testing.T) {
		image := Image{ID: uuid.New(), Name: "banner.png", MediaType: "image/png", Bytes: []byte("fixture")}
		if err := s.SaveImage(ctx, account.ID, image); err != nil {
			t.Fatal(err)
		}
		imageIDs := []uuid.UUID{image.ID}
		message, err := s.SaveMessage(ctx, account.ID, SavedMessage{Kind: "draft", Title: "Баннер"}, imageIDs)
		if err != nil {
			t.Fatal(err)
		}
		id, err := s.Enqueue(ctx, account.ID, CampaignInput{
			Campaign:  Campaign{SenderAddress: "mail@example.invalid", Subject: "Баннер", Mode: "test"},
			RequestID: uuid.New(), To: []string{"recipient@example.invalid"}, Images: imageIDs,
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := s.DeleteImage(ctx, account.ID, image.ID, false); !errors.Is(err, ErrImageInUse) {
			t.Fatalf("unconfirmed deletion: %v", err)
		}
		if err := s.DeleteImage(ctx, account.ID+1, image.ID, true); !errors.Is(err, ErrNotFound) {
			t.Fatalf("deletion by another account: %v", err)
		}
		if err := s.DeleteImage(ctx, account.ID, image.ID, true); err != nil {
			t.Fatal(err)
		}
		if _, err := s.Image(ctx, account.ID, image.ID); !errors.Is(err, ErrNotFound) {
			t.Fatalf("deleted image is accessible: %v", err)
		}
		if _, err := s.SavedMessage(ctx, account.ID, message); err != nil {
			t.Fatalf("draft was deleted: %v", err)
		}
		if images, err := s.CampaignImages(ctx, id); err != nil || len(images) != 0 {
			t.Fatalf("queued campaign still embeds deleted image: %+v, %v", images, err)
		}
	})
}
