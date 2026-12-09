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

	t.Run("blind copy group and group deletion", func(t *testing.T) {
		if err := s.SaveGroup(ctx, account.ID, 0, "Скрытые получатели", []string{"e@example.invalid", "h@example.invalid"}); err != nil {
			t.Fatal(err)
		}
		group, err := s.Groups(ctx, account.ID, IDPage{})
		if err != nil || len(group) < 1 {
			t.Fatalf("group setup: %+v, %v", group, err)
		}
		groupID := group[0].ID
		groupInput := CampaignInput{
			Campaign:  Campaign{SenderAddress: "mail@example.invalid", Subject: "Оповещение", Mode: "test"},
			RequestID: uuid.New(),
			To:        []string{"a@example.com", "d@example.invalid", "e@example.invalid", "f@example.invalid", "g@example.invalid"},
			BccGroups: []int64{groupID},
		}
		id, err := s.Enqueue(ctx, account.ID, groupInput)
		if err != nil {
			t.Fatal(err)
		}
		deliveries, err := s.DeliveryReport(ctx, account.ID, id, false)
		if err != nil || len(deliveries) != 6 {
			t.Fatalf("group audience: %+v, %v", deliveries, err)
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
		if _, err := s.Audience(ctx, account.ID, groupInput); !errors.Is(err, ErrMissingGroup) {
			t.Fatalf("deleted group still expands: %v", err)
		}
		if deliveries, err := s.DeliveryReport(ctx, account.ID, id, false); err != nil || len(deliveries) != 6 || !deliveries[2].BlindCopy {
			t.Fatalf("deleting a group changed the queued recipients: %+v, %v", deliveries, err)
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

	t.Run("correcting a failed recipient", func(t *testing.T) {
		id, err := s.Enqueue(ctx, account.ID, CampaignInput{
			Campaign:  Campaign{SenderAddress: "mail@example.invalid", Subject: "Повторная отправка", Mode: "test", Newsletter: true},
			RequestID: uuid.New(), To: []string{"existing@example.invalid"}, Bcc: []string{"mistake@example.invalid"},
		})
		if err != nil {
			t.Fatal(err)
		}
		var original int64
		var correlation uuid.UUID
		err = s.DB.QueryRow(ctx, `
			UPDATE deliveries SET status = 'bounced', detail = 'Mailbox not found'
			WHERE campaign_id = $1 AND blind_copy RETURNING id, correlation_id`, id).
			Scan(&original, &correlation)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.DB.Exec(ctx, "UPDATE deliveries SET status = 'delivered' WHERE campaign_id = $1 AND NOT blind_copy", id); err != nil {
			t.Fatal(err)
		}
		if _, err := s.DB.Exec(ctx, "INSERT INTO recipient_suppressions (owner_id, address, reason) VALUES ($1, $2, $3)",
			account.ID, "blocked@example.invalid", Unsubscribed); err != nil {
			t.Fatal(err)
		}
		for _, invalid := range []struct {
			owner   int64
			address string
			want    error
		}{
			{account.ID + 1, "fixed@example.invalid", ErrNotFound},
			{account.ID, "existing@example.invalid", ErrDuplicateRecipient},
			{account.ID, "blocked@example.invalid", ErrSuppressedRecipient},
		} {
			if _, err := s.CorrectDelivery(ctx, invalid.owner, id, original, invalid.address); !errors.Is(err, invalid.want) {
				t.Fatalf("correction for %s: got %v, want %v", invalid.address, err, invalid.want)
			}
		}
		if err := s.SetQueueState(ctx, account.ID, id, "paused"); err != nil {
			t.Fatal(err)
		}
		if err := s.ChangeCampaignHistory(ctx, account.ID, id, "archive"); err != nil {
			t.Fatal(err)
		}
		corrected, err := s.CorrectDelivery(ctx, account.ID, id, original, "fixed@example.invalid")
		if err != nil || !corrected.Paused || !corrected.Restored || corrected.ID == original {
			t.Fatalf("corrected delivery: %+v, %v", corrected, err)
		}
		repeated, err := s.CorrectDelivery(ctx, account.ID, id, original, "fixed@example.invalid")
		if err != nil || repeated.ID != corrected.ID {
			t.Fatalf("repeated request created a new delivery: %+v, %v", repeated, err)
		}
		if _, err := s.CorrectDelivery(ctx, account.ID, id, original, "another@example.invalid"); !errors.Is(err, ErrAlreadyCorrected) {
			t.Fatalf("double correction: %v", err)
		}
		row, err := s.Campaign(ctx, account.ID, id)
		if err != nil || row.Archived || row.QueueState != "paused" || row.Pending != 1 || row.Bounced != 1 {
			t.Fatalf("campaign after correction: %+v, %v", row, err)
		}
		report, err := s.DeliveryReport(ctx, account.ID, id, false)
		if err != nil || len(report) != 3 || report[1].Status != "bounced" || report[1].Detail != "Mailbox not found" ||
			report[1].CorrectedTo != "fixed@example.invalid" || report[2].CorrectedFrom != "mistake@example.invalid" ||
			!report[2].BlindCopy || report[2].Attempts != 0 {
			t.Fatalf("delivery history: %+v, %v", report, err)
		}
		draft, err := s.CopyCampaign(ctx, account.ID, id)
		if err != nil || draft.Bcc != "fixed@example.invalid" || draft.To != "existing@example.invalid" {
			t.Fatalf("copy used an obsolete address: %+v, %v", draft, err)
		}
		if available, err := s.HasUnsubscribe(ctx, correlation); err != nil || !available {
			t.Fatalf("original unsubscribe link is unavailable: %t, %v", available, err)
		}
		if err := s.SetQueueState(ctx, account.ID, id, "cancelled"); err != nil {
			t.Fatal(err)
		}
		if err := s.ChangeCampaignHistory(ctx, account.ID, id, "delete"); err != nil {
			t.Fatalf("could not delete a campaign with corrections: %v", err)
		}
	})

	t.Run("resending selected recipients after policy rejection", func(t *testing.T) {
		image := Image{ID: uuid.New(), Name: "banner.png", MediaType: "image/png", Bytes: []byte("fixture")}
		if err := s.SaveImage(ctx, account.ID, image); err != nil {
			t.Fatal(err)
		}
		source, err := s.Enqueue(ctx, account.ID, CampaignInput{
			Campaign: Campaign{SenderAddress: "mail@example.invalid", Subject: "Исходное письмо", HTML: "<p>Привет</p>",
				Mode: "postbox", Gateway: GatewayKotz1k, Newsletter: true},
			RequestID: uuid.New(), Images: []uuid.UUID{image.ID}, Bcc: []string{"policy@example.invalid"},
			To: []string{"plain@example.invalid", "missing@example.invalid", "optout@example.invalid", "sent@example.invalid"},
		})
		if err != nil {
			t.Fatal(err)
		}
		_, err = s.DB.Exec(ctx, `
			UPDATE deliveries SET status = CASE split_part(address, '@', 1)
			    WHEN 'plain' THEN 'failed' WHEN 'sent' THEN 'delivered' ELSE 'bounced' END,
			  detail = CASE split_part(address, '@', 1)
			    WHEN 'policy' THEN 'spam message rejected. Please visit https://help.mail.ru/notspam-support/id?c=qa'
			    WHEN 'missing' THEN '5.1.1 user unknown' ELSE '' END WHERE campaign_id = $1`, source)
		if err != nil {
			t.Fatal(err)
		}
		_, err = s.DB.Exec(ctx, `
			INSERT INTO recipient_suppressions (owner_id, address, reason, created_at)
			SELECT $1, address, CASE WHEN address LIKE 'optout@%' THEN 'unsubscribed' ELSE 'hard_bounce' END, updated_at
			FROM deliveries WHERE campaign_id = $2 AND status = 'bounced'`, account.ID, source)
		if err != nil {
			t.Fatal(err)
		}
		deliveries, err := s.DeliveryReport(ctx, account.ID, source, false)
		if err != nil {
			t.Fatal(err)
		}
		var ids []int64
		var policyID int64
		for _, delivery := range deliveries {
			ids = append(ids, delivery.ID)
			if delivery.Address == "policy@example.invalid" {
				policyID = delivery.ID
			}
		}
		requestID := uuid.New()
		if _, err := s.ResendDeliveries(ctx, account.ID+1, source, ids, uuid.New()); !errors.Is(err, ErrNotFound) {
			t.Fatalf("resend by different account: %v", err)
		}
		result, err := s.ResendDeliveries(ctx, account.ID, source, ids, requestID)
		if err != nil || result.Queued != 2 || result.Skipped() != 3 || result.HardBounces != 1 || result.Unsubscribed != 1 || result.CampaignID == source {
			t.Fatalf("resend outcome: %+v, %v", result, err)
		}
		for _, key := range []uuid.UUID{requestID, uuid.New()} {
			replay, err := s.ResendDeliveries(ctx, account.ID, source, ids, key)
			if err != nil || (key == requestID && replay.CampaignID != result.CampaignID) || (key != requestID && replay.CampaignID != 0) {
				t.Fatalf("duplicate resend: %+v, %v", replay, err)
			}
		}
		retried, err := s.DeliveryReport(ctx, account.ID, result.CampaignID, false)
		if err != nil || len(retried) != 2 || retried[0].Address != "plain@example.invalid" ||
			retried[1].Address != "policy@example.invalid" || !retried[1].BlindCopy || retried[1].Status != "queued" {
			t.Fatalf("queued replacements: %+v, %v", retried, err)
		}
		meta, err := s.Campaign(ctx, account.ID, result.CampaignID)
		if err != nil || !meta.Resend || meta.SourceCampaignID != source || !meta.Newsletter || meta.Gateway != GatewayKotz1k {
			t.Fatalf("resend metadata: %+v, %v", meta, err)
		}
		if images, err := s.CampaignImages(ctx, result.CampaignID); err != nil || len(images) != 1 || images[0].ID != image.ID {
			t.Fatalf("resend images: %+v, %v", images, err)
		}
		if _, err := s.CorrectDelivery(ctx, account.ID, source, policyID, "corrected@example.invalid"); !errors.Is(err, ErrAlreadyResent) {
			t.Fatalf("resent source could be corrected again: %v", err)
		}
	})

	t.Run("statistics deduplicate notifications and count unique reactions", func(t *testing.T) {
		campaign, err := s.Enqueue(ctx, account.ID, CampaignInput{
			Campaign:  Campaign{SenderAddress: "mail@example.invalid", Subject: "QA statistics", Mode: "postbox", Newsletter: true},
			RequestID: uuid.New(), To: []string{"stats@example.invalid"},
		})
		if err != nil {
			t.Fatal(err)
		}
		var correlation uuid.UUID
		err = s.DB.QueryRow(ctx, `UPDATE deliveries SET status='delivered', attempts=1, provider_id='stats-message'
			WHERE campaign_id=$1 RETURNING correlation_id`, campaign).Scan(&correlation)
		if err != nil {
			t.Fatal(err)
		}
		at := time.Now().UTC()
		events := []Event{
			{ProviderID: "stats-message", Key: "open-1", Kind: "open", At: at, Device: "proxy"},
			{ProviderID: "stats-message", Key: "open-2", Kind: "open", At: at, Device: "mobile"},
			{ProviderID: "stats-message", Key: "click-1", Kind: "click", At: at, Link: "https://example.invalid/a"},
			{ProviderID: "stats-message", Key: "optout-1", Kind: "unsubscribe", Suppression: Unsubscribed, At: at},
		}
		for i, sequence := range []string{"1", "2"} {
			if err := s.RecordEvents(ctx, "statistics-test", "shard-0", Checkpoint{Sequence: sequence}, events); err != nil {
				t.Fatalf("record notification set %d: %v", i, err)
			}
		}
		if err := s.Unsubscribe(ctx, correlation); err != nil {
			t.Fatal(err)
		}
		filter := StatisticsFilter{Owner: account.ID, Campaign: campaign, From: at.Add(-time.Hour), Until: at.Add(time.Hour)}
		summary, err := s.StatisticsSummary(ctx, filter)
		if err != nil || summary.Delivered != 1 || summary.Reactions != (Reactions{Opened: 1, OpenEvents: 2, Clicked: 1, ClickEvents: 1, LinkedClicks: 1, OptOuts: 1}) {
			t.Fatalf("summary: %+v, %v", summary, err)
		}
		links, err := s.StatisticsLinks(ctx, account.ID, campaign, 0)
		if err != nil || len(links) != 1 || links[0].People != 1 || links[0].Clicks != 1 {
			t.Fatalf("links: %+v, %v", links, err)
		}
		filter.Owner++
		foreign, err := s.StatisticsSummary(ctx, filter)
		if err != nil || foreign.Campaigns != 0 || foreign.OpenEvents != 0 {
			t.Fatalf("foreign summary: %+v, %v", foreign, err)
		}
		replay := []Event{{ProviderID: "stats-message", Key: "historical-bounce", Kind: "bounced", Status: "bounced", At: at.Add(-time.Hour)}}
		for range 2 {
			if err := s.ReplayActivity(ctx, replay); err != nil {
				t.Fatal(err)
			}
		}
		restored, err := s.StatisticsEvents(ctx, account.ID, campaign, "bounced", IDPage{})
		if err != nil || len(restored) != 1 {
			t.Fatalf("restored events: %+v, %v", restored, err)
		}
		current, err := s.Campaign(ctx, account.ID, campaign)
		if err != nil || current.Delivered != 1 || current.Bounced != 0 {
			t.Fatalf("replay changed delivery counts: %+v, %v", current.Counts, err)
		}
		point, err := s.Checkpoint(ctx, "statistics-test", "shard-0")
		if err != nil || point.Sequence != "2" {
			t.Fatalf("replay changed checkpoint: %+v, %v", point, err)
		}
	})

	t.Run("history groups before pagination and respects archive and sender", func(t *testing.T) {
		const subject = "Повторяющийся выпуск"
		add := func(sender string, testMessage, archived bool) int64 {
			t.Helper()
			var id int64
			err := s.DB.QueryRow(ctx, `INSERT INTO campaigns (owner_id, request_id, sender_address, sender_name, mode,
				subject, html_body, text_body, test_message, archived_at)
				VALUES ($1, gen_random_uuid(), $2, '', 'postbox', $3, '', '', $4, CASE WHEN $5 THEN now() END) RETURNING id`,
				account.ID, sender, subject, testMessage, archived).Scan(&id)
			if err != nil {
				t.Fatal(err)
			}
			return id
		}
		const sender = "history@example.invalid"
		original := add(sender, false, false)
		archived := add(sender, false, true)
		otherSender := add("other@example.invalid", false, false)
		var latest int64
		for range PageSize + 2 {
			latest = add(sender, true, false)
		}
		groups, err := s.HistoryGroups(ctx, account.ID, IDPage{}, false)
		if err != nil || len(groups) < 2 || groups[0].ID != original || groups[0].LatestID != latest ||
			groups[0].Related != PageSize+2 || groups[1].ID != otherSender {
			t.Fatalf("grouped history: %+v, %v", groups, err)
		}
		next, err := s.HistoryGroups(ctx, account.ID, IDPage{Cursor: latest}, false)
		if err != nil || len(next) == 0 || next[0].ID != otherSender {
			t.Fatalf("next history groups: %+v, %v", next, err)
		}
		runs, err := s.HistoryRelated(ctx, account.ID, IDPage{}, false, original)
		if err != nil || len(runs) != PageSize+1 || runs[0].ID != latest {
			t.Fatalf("related history: %+v, %v", runs, err)
		}
		nextRuns, err := s.HistoryRelated(ctx, account.ID, IDPage{Cursor: runs[PageSize-1].ID}, false, original)
		if err != nil || len(nextRuns) != 2 || nextRuns[1].ID <= otherSender {
			t.Fatalf("next related runs: %+v, %v", nextRuns, err)
		}
		archive, err := s.HistoryGroups(ctx, account.ID, IDPage{}, true)
		if err != nil || len(archive) == 0 || archive[0].ID != archived || archive[0].Related != 0 {
			t.Fatalf("grouped archive: %+v, %v", archive, err)
		}
		foreign, err := s.HistoryRelated(ctx, account.ID+1, IDPage{}, false, original)
		if err != nil || len(foreign) != 0 {
			t.Fatalf("foreign history: %+v, %v", foreign, err)
		}
	})
}
