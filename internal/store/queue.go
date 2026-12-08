package store

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

type Job struct {
	Campaign
	DeliveryID    int64
	CorrelationID uuid.UUID
	Address       string
	BlindCopy     bool
	OwnerID       int64
	Attempts      int
}

// Claim reserves the next due recipient and advances the shared rate limit in one transaction.
func (s Store) Claim(ctx context.Context, mode string, interval, pause time.Duration, batchSize int) (Job, bool, error) {
	var job Job
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return job, false, err
	}
	defer tx.Rollback(ctx)

	var ready bool
	var batchCount int
	if err := tx.QueryRow(ctx, "SELECT next_send_at <= clock_timestamp(), batch_count FROM send_schedule FOR UPDATE").
		Scan(&ready, &batchCount); err != nil {
		return job, false, err
	}
	if _, err := tx.Exec(ctx, `
		UPDATE deliveries SET status = 'unknown', detail = 'Отправка прервана. Ожидается подтверждение от Cloud Postbox.', updated_at = now()
		WHERE status = 'sending' AND updated_at < now() - interval '3 minutes'`); err != nil {
		return job, false, err
	}
	if !ready {
		return job, false, tx.Commit(ctx)
	}

	err = tx.QueryRow(ctx, `
		WITH next AS (
			SELECT d.id FROM deliveries d JOIN campaigns c ON c.id = d.campaign_id
			WHERE d.status IN ('queued', 'retry') AND d.ready_at <= now() AND c.mode = $1 AND c.queue_state = 'active'
				AND (d.batch_number <= c.dispatch_batch OR c.last_dispatch_at IS NULL
					OR c.last_dispatch_at + $2::bigint * interval '1 millisecond' <= statement_timestamp())
			ORDER BY d.ready_at, d.id LIMIT 1 FOR UPDATE OF d SKIP LOCKED
		), claimed AS (
			UPDATE deliveries d SET status = 'sending', attempts = attempts + 1, updated_at = now(), detail = ''
			FROM next WHERE d.id = next.id RETURNING d.*
		), dispatch AS (
			UPDATE campaigns c SET dispatch_batch = d.batch_number, last_dispatch_at = clock_timestamp()
			FROM claimed d WHERE c.id = d.campaign_id AND d.attempts = 1 AND d.batch_number >= c.dispatch_batch
		)
		SELECT c.id, c.sender_address, c.sender_name, c.gateway, c.subject, c.html_body, c.text_body, c.newsletter, c.owner_id,
			d.id, d.correlation_id, d.address, d.blind_copy, d.attempts
		FROM claimed d JOIN campaigns c ON c.id = d.campaign_id`, mode, pause.Milliseconds()).
		Scan(&job.ID, &job.SenderAddress, &job.SenderName, &job.Gateway, &job.Subject, &job.HTML, &job.Text, &job.Newsletter, &job.OwnerID,
			&job.DeliveryID, &job.CorrelationID, &job.Address, &job.BlindCopy, &job.Attempts)
	if errors.Is(err, pgx.ErrNoRows) {
		return job, false, tx.Commit(ctx)
	}
	if err != nil {
		return job, false, err
	}
	batchCount++
	wait := interval
	if batchCount >= batchSize {
		batchCount = 0
		wait = max(interval, pause)
	}
	if _, err := tx.Exec(ctx, "UPDATE send_schedule SET batch_count = $1, next_send_at = clock_timestamp() + $2::bigint * interval '1 millisecond'",
		batchCount, wait.Milliseconds()); err != nil {
		return job, false, err
	}
	return job, true, tx.Commit(ctx)
}

type Outcome struct {
	Status, ProviderID, Detail string
	RetryAfter                 time.Duration
}

func (s Store) Finish(ctx context.Context, id int64, result Outcome) error {
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := lockSchedule(ctx, tx); err != nil {
		return err
	}
	if result.RetryAfter > 0 {
		// Pause the whole sender briefly on throttling, even if other jobs are due.
		if _, err := tx.Exec(ctx, `
			UPDATE send_schedule SET next_send_at = greatest(next_send_at, now() + $1::bigint * interval '1 millisecond')`,
			min(result.RetryAfter, time.Minute).Milliseconds()); err != nil {
			return err
		}
	}
	_, err = tx.Exec(ctx, `
		UPDATE deliveries d SET
			status = CASE WHEN $2 = 'retry' AND c.queue_state = 'cancelled' THEN 'cancelled'
				WHEN $2 = 'retry' AND block.reason IS NOT NULL THEN 'excluded' ELSE $2 END,
			exclusion_reason = CASE WHEN $2 = 'retry' AND c.queue_state <> 'cancelled' THEN coalesce(block.reason, '') ELSE '' END,
			provider_id = nullif($3, ''), detail = $4, updated_at = now(),
			ready_at = now() + $5::bigint * interval '1 millisecond'
		FROM campaigns c
		LEFT JOIN recipient_suppressions block ON block.owner_id = c.owner_id
			AND block.address = (SELECT address FROM deliveries WHERE id = $1)
		WHERE d.id = $1 AND d.campaign_id = c.id AND d.status = 'sending' `, id, result.Status, result.ProviderID, result.Detail, result.RetryAfter.Milliseconds())
	if err != nil {
		return err
	}
	return tx.Commit(ctx)
}

type Event struct {
	ProviderID, Status, Address, Detail, Suppression string
	CorrelationID                                    uuid.UUID
	At                                               time.Time
}

type Checkpoint struct {
	Sequence string
	Finished bool
}

func (s Store) Checkpoint(ctx context.Context, stream, shard string) (Checkpoint, error) {
	var point Checkpoint
	err := s.DB.QueryRow(ctx, "SELECT sequence, finished FROM stream_checkpoints WHERE stream = $1 AND shard = $2", stream, shard).
		Scan(&point.Sequence, &point.Finished)
	if errors.Is(err, pgx.ErrNoRows) {
		err = nil
	}
	return point, err
}

func (s Store) RecordEvents(ctx context.Context, stream, shard string, point Checkpoint, events []Event) error {
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if len(events) > 0 {
		if err := lockSchedule(ctx, tx); err != nil {
			return err
		}
	}
	for _, e := range events {
		if e.Suppression != "" {
			if err := suppressFromEvent(ctx, tx, e); err != nil {
				return err
			}
		}
		if e.Status == "" {
			continue
		}
		_, err := tx.Exec(ctx, `
			UPDATE deliveries SET status = $1, detail = $2, updated_at = now(),
				provider_id = coalesce(provider_id, $3),
				provider_event_at = greatest(provider_event_at, $4)
			WHERE (($3 <> '' AND provider_id = $3) OR (correlation_id = $5 AND provider_id IS NULL))
				AND ($6 = '' OR address = $6)
				AND CASE $1
					WHEN 'accepted' THEN status IN ('sending', 'unknown', 'accepted')
					WHEN 'delayed' THEN status IN ('sending', 'unknown', 'accepted', 'delayed')
						AND (provider_event_at IS NULL OR provider_event_at <= $4)
					WHEN 'delivered' THEN status IN ('sending', 'unknown', 'accepted', 'delayed')
					WHEN 'bounced' THEN status IN ('sending', 'unknown', 'accepted', 'delayed', 'delivered')
					WHEN 'failed' THEN status IN ('sending', 'unknown', 'accepted', 'delayed')
					ELSE false END`, e.Status, e.Detail, e.ProviderID, e.At, e.CorrelationID, e.Address)
		if err != nil {
			return err
		}
	}
	_, err = tx.Exec(ctx, `
		INSERT INTO stream_checkpoints (stream, shard, sequence, finished) VALUES ($1, $2, $3, $4)
		ON CONFLICT (stream, shard) DO UPDATE SET sequence = excluded.sequence, finished = excluded.finished`,
		stream, shard, point.Sequence, point.Finished)
	if err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (s Store) Release(ctx context.Context, id int64) error {
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := lockSchedule(ctx, tx); err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `
		UPDATE deliveries d SET
			status = CASE WHEN c.queue_state = 'cancelled' THEN 'cancelled'
				WHEN block.reason IS NOT NULL THEN 'excluded' ELSE 'queued' END,
			exclusion_reason = CASE WHEN c.queue_state <> 'cancelled' THEN coalesce(block.reason, '') ELSE '' END,
			attempts = attempts - 1, updated_at = now()
		FROM campaigns c
		LEFT JOIN recipient_suppressions block ON block.owner_id = c.owner_id
			AND block.address = (SELECT address FROM deliveries WHERE id = $1)
		WHERE c.id = d.campaign_id AND d.id = $1 AND d.status = 'sending'`, id)
	if err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func lockSchedule(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, "SELECT id FROM send_schedule FOR UPDATE")
	return err
}

func (s Store) SetQueueState(ctx context.Context, owner, campaign int64, next string) error {
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := lockSchedule(ctx, tx); err != nil {
		return err
	}
	var previous string
	if err := tx.QueryRow(ctx, "SELECT queue_state FROM campaigns WHERE owner_id = $1 AND id = $2",
		owner, campaign).Scan(&previous); err != nil {
		return err
	}
	if previous == "cancelled" {
		return tx.Commit(ctx)
	}
	if _, err := tx.Exec(ctx, "UPDATE campaigns SET queue_state = $3 WHERE owner_id = $1 AND id = $2",
		owner, campaign, next); err != nil {
		return err
	}
	if next == "cancelled" {
		if _, err := tx.Exec(ctx, `
			UPDATE deliveries SET status = 'cancelled', detail = '', updated_at = now()
			WHERE campaign_id = $1 AND status IN ('queued', 'retry')`, campaign); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}
