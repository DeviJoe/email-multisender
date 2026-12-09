package store

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

const (
	GatewayDevijoe = "devijoe"
	GatewayKotz1k  = "kotz1k"
)

type Campaign struct {
	ID            int64
	SenderAddress string
	SenderName    string
	Gateway       string
	Mode          string
	Subject       string
	HTML          string
	Text          string
	CreatedAt     time.Time
	ScheduledAt   time.Time
	QueueState    string
	Newsletter    bool
	TestMessage   bool
	Archived      bool
}

type CampaignInput struct {
	Campaign
	RequestID                uuid.UUID
	To, Bcc                  []string
	Groups, BccGroups        []int64
	Images                   []uuid.UUID
	PublicFonts              []uuid.UUID
	SourceFormat, SourceBody string
	SourceTemplate           *TemplateSource
}

func (s Store) Enqueue(ctx context.Context, owner int64, input CampaignInput) (int64, error) {
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	var id int64
	var scheduledAt *time.Time
	if !input.ScheduledAt.IsZero() {
		scheduledAt = &input.ScheduledAt
	}
	if input.Gateway == "" {
		input.Gateway = GatewayDevijoe
	}
	if input.SourceFormat == "" {
		input.SourceFormat = "html"
	}
	err = tx.QueryRow(ctx, `
		INSERT INTO campaigns (owner_id, request_id, sender_address, sender_name, mode, subject, html_body, text_body,
			scheduled_at, newsletter, test_message, source_format, source_body, source_template, gateway)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, coalesce($9, now()), $10, $11, $12, nullif($13, ''), $14, $15)
		ON CONFLICT (owner_id, request_id) DO NOTHING RETURNING id`,
		owner, input.RequestID, input.SenderAddress, input.SenderName, input.Mode, input.Subject, input.HTML, input.Text,
		scheduledAt, input.Newsletter, input.TestMessage, input.SourceFormat, input.SourceBody, input.SourceTemplate, input.Gateway).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		err = tx.QueryRow(ctx, "SELECT id FROM campaigns WHERE owner_id = $1 AND request_id = $2", owner, input.RequestID).Scan(&id)
		return id, err
	}
	if err != nil {
		return 0, err
	}

	// Re-evaluate the preview in the launch transaction, serialized with opt-outs and claims.
	if err := lockSchedule(ctx, tx); err != nil {
		return 0, err
	}
	recipients, err := resolveAudience(ctx, tx, owner, input)
	if err != nil {
		return 0, err
	}

	if len(input.Images) > 0 {
		result, err := tx.Exec(ctx, `
			INSERT INTO campaign_images (campaign_id, image_id)
			SELECT $1, id FROM images WHERE owner_id = $2 AND id = ANY($3) FOR KEY SHARE`, id, owner, input.Images)
		if err != nil {
			return 0, err
		}
		if result.RowsAffected() != int64(len(input.Images)) {
			return 0, ErrMissingImage
		}
	}

	if len(input.PublicFonts) > 0 {
		result, err := tx.Exec(ctx, "UPDATE editor_fonts SET published = true WHERE owner_id = $1 AND id = ANY($2)",
			owner, input.PublicFonts)
		if err != nil {
			return 0, err
		}
		if result.RowsAffected() != int64(len(input.PublicFonts)) {
			return 0, ErrMissingFont
		}
	}

	readyAt := input.ScheduledAt
	if readyAt.IsZero() {
		readyAt = time.Now()
	}
	_, err = tx.CopyFrom(ctx, pgx.Identifier{"deliveries"},
		[]string{"campaign_id", "address", "blind_copy", "status", "exclusion_reason", "ready_at"},
		pgx.CopyFromSlice(len(recipients), func(index int) ([]any, error) {
			recipient := recipients[index]
			status := "queued"
			if recipient.Exclusion != "" {
				status = "excluded"
			}
			return []any{id, recipient.Address, recipient.BlindCopy, status, recipient.Exclusion, readyAt}, nil
		}))
	if err != nil {
		return 0, err
	}
	return id, tx.Commit(ctx)
}

type Counts struct {
	Total, Pending, Waiting, Sent, Delayed, Delivered, Bounced, Failed, Unknown int
	Excluded, Cancelled, Unsubscribed, Complaints, HardBounces                  int
}

type CampaignSummary struct {
	Campaign
	Counts
	Resend           bool
	SourceCampaignID int64
}

const countColumns = `COALESCE(sum(d.amount), 0),
	COALESCE(sum(d.amount) FILTER (WHERE d.status IN ('queued', 'sending', 'retry')), 0),
	COALESCE(sum(d.amount) FILTER (WHERE d.status IN ('queued', 'retry')), 0),
	COALESCE(sum(d.amount) FILTER (WHERE d.status IN ('accepted', 'delayed', 'delivered', 'bounced')), 0),
	COALESCE(sum(d.amount) FILTER (WHERE d.status = 'delayed'), 0),
	COALESCE(sum(d.amount) FILTER (WHERE d.status = 'delivered'), 0),
	COALESCE(sum(d.amount) FILTER (WHERE d.status = 'bounced'), 0),
	COALESCE(sum(d.amount) FILTER (WHERE d.status = 'failed'), 0),
	COALESCE(sum(d.amount) FILTER (WHERE d.status = 'unknown'), 0),
	COALESCE(sum(d.amount) FILTER (WHERE d.status = 'excluded'), 0),
	COALESCE(sum(d.amount) FILTER (WHERE d.status = 'cancelled'), 0),
	COALESCE(sum(d.amount) FILTER (WHERE d.exclusion_reason = 'unsubscribed'), 0),
	COALESCE(sum(d.amount) FILTER (WHERE d.exclusion_reason = 'complaint'), 0),
	COALESCE(sum(d.amount) FILTER (WHERE d.exclusion_reason = 'hard_bounce'), 0)`

func (c *Counts) scan() []any {
	return []any{&c.Total, &c.Pending, &c.Waiting, &c.Sent, &c.Delayed, &c.Delivered, &c.Bounced, &c.Failed, &c.Unknown,
		&c.Excluded, &c.Cancelled, &c.Unsubscribed, &c.Complaints, &c.HardBounces}
}

func (s Store) Campaigns(ctx context.Context, owner int64, page IDPage, archived bool) ([]CampaignSummary, error) {
	return s.historyRuns(ctx, owner, page, archived, 0)
}

func (s Store) historyRuns(ctx context.Context, owner int64, page IDPage, archived bool, relatedTo int64) ([]CampaignSummary, error) {
	cursor, boundary, order := page.Descending()
	rows, err := s.DB.Query(ctx, `
		SELECT `+campaignListColumns+`
		FROM (
			SELECT id, subject, mode, created_at, test_message FROM campaigns WHERE owner_id = $1
				AND (archived_at IS NOT NULL) = $4 AND id`+boundary+`$2
				AND ($5::bigint = 0 OR (id <> $5 AND (subject, sender_address) = (
					SELECT subject, sender_address FROM campaigns WHERE id = $5 AND owner_id = $1
						AND (archived_at IS NOT NULL) = $4)))
			ORDER BY id`+order+`LIMIT $3
		) c `+campaignListJoins+` ORDER BY c.id`+order, owner, cursor, PageSize+1, archived, relatedTo)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (CampaignSummary, error) {
		var item CampaignSummary
		err := row.Scan(item.listFields()...)
		return item, err
	})
}

const campaignListColumns = `c.id, c.subject, c.mode, c.created_at, c.test_message,
	r.campaign_id IS NOT NULL, coalesce(r.source_campaign_id, 0), stats.*`

const campaignListJoins = `LEFT JOIN campaign_resends r ON r.campaign_id = c.id
	CROSS JOIN LATERAL (SELECT ` + countColumns + ` FROM campaign_delivery_counts d WHERE d.campaign_id = c.id) stats`

func (c *CampaignSummary) listFields() []any {
	return append([]any{&c.ID, &c.Subject, &c.Mode, &c.CreatedAt, &c.TestMessage, &c.Resend, &c.SourceCampaignID}, c.Counts.scan()...)
}

func (s Store) Campaign(ctx context.Context, owner, id int64) (CampaignSummary, error) {
	var item CampaignSummary
	err := s.DB.QueryRow(ctx, `
		SELECT c.id, c.sender_address, c.sender_name, c.gateway, c.mode, c.subject, c.created_at,
			c.scheduled_at, c.queue_state, c.newsletter, c.test_message, c.archived_at IS NOT NULL,
			r.campaign_id IS NOT NULL, coalesce(r.source_campaign_id, 0), stats.*
		FROM campaigns c
		LEFT JOIN campaign_resends r ON r.campaign_id = c.id
		CROSS JOIN LATERAL (SELECT `+countColumns+` FROM campaign_delivery_counts d WHERE d.campaign_id = c.id) stats
		WHERE c.owner_id = $1 AND c.id = $2`, owner, id).
		Scan(append([]any{&item.ID, &item.SenderAddress, &item.SenderName, &item.Gateway, &item.Mode, &item.Subject, &item.CreatedAt,
			&item.ScheduledAt, &item.QueueState, &item.Newsletter, &item.TestMessage, &item.Archived,
			&item.Resend, &item.SourceCampaignID},
			item.Counts.scan()...)...)
	return item, err
}

type Delivery struct {
	ID, CampaignID             int64
	Subject, Address           string
	CorrectedFrom, CorrectedTo string
	ResentIn                   int64
	Resent                     bool
	Status, Detail             string
	Exclusion, QueueState      string
	BlindCopy                  bool
	Attempts                   int
	ReadyAt, UpdatedAt         time.Time
}

type DeliveryPage struct {
	IDPage
	Ready time.Time
}

const deliveryColumns = `d.id, c.id, c.subject, d.address, d.status, d.detail, d.exclusion_reason,
	c.queue_state, d.blind_copy, d.attempts, d.ready_at, d.updated_at,
	coalesce(original.address, ''), coalesce(replacement.address, ''),
	resend.delivery_id IS NOT NULL, coalesce(resend.campaign_id, 0)`

const deliveryRelations = `deliveries d JOIN campaigns c ON c.id = d.campaign_id
	LEFT JOIN delivery_corrections outgoing_link ON outgoing_link.original_id = d.id
	LEFT JOIN deliveries replacement ON replacement.id = outgoing_link.replacement_id
	LEFT JOIN delivery_corrections incoming_link ON incoming_link.replacement_id = d.id
	LEFT JOIN deliveries original ON original.id = incoming_link.original_id
	LEFT JOIN delivery_resends resend ON resend.delivery_id = d.id`

func (s Store) Deliveries(ctx context.Context, owner, campaign int64, page DeliveryPage, status, address string) ([]Delivery, error) {
	order, boundary := " ASC ", " > "
	if page.Previous {
		order, boundary = " DESC ", " < "
	}
	base := `SELECT ` + deliveryColumns + ` FROM ` + deliveryRelations + `
		WHERE c.owner_id = $1 AND ($2 = '' OR d.status = $2) AND ($3 = '' OR strpos(d.address, $3) > 0)`
	args := []any{owner, status, address, PageSize + 1}
	if campaign > 0 {
		base += ` AND d.campaign_id = $5 AND d.id` + boundary + `$6 ORDER BY d.id` + order
		args = append(args, campaign, page.Cursor)
	} else {
		base += ` AND d.status IN ('queued', 'retry', 'sending')`
		if page.Cursor > 0 {
			base += ` AND (d.ready_at, d.id)` + boundary + `($5, $6)`
			args = append(args, page.Ready, page.Cursor)
		}
		base += ` ORDER BY d.ready_at` + order + `, d.id` + order
	}
	rows, err := s.DB.Query(ctx, base+` LIMIT $4`, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, scanDelivery)
}

func scanDelivery(row pgx.CollectableRow) (Delivery, error) {
	var d Delivery
	err := row.Scan(&d.ID, &d.CampaignID, &d.Subject, &d.Address, &d.Status, &d.Detail, &d.Exclusion, &d.QueueState,
		&d.BlindCopy, &d.Attempts, &d.ReadyAt, &d.UpdatedAt, &d.CorrectedFrom, &d.CorrectedTo,
		&d.Resent, &d.ResentIn)
	return d, err
}

func (s Store) DeliveryReport(ctx context.Context, owner, id int64, errorsOnly bool) ([]Delivery, error) {
	rows, err := s.DB.Query(ctx, `
		SELECT `+deliveryColumns+`
		FROM `+deliveryRelations+`
		WHERE c.owner_id = $1 AND c.id = $2
			AND (NOT $3 OR d.status IN ('failed', 'bounced', 'unknown', 'excluded'))
		ORDER BY d.id`, owner, id, errorsOnly)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, scanDelivery)
}

func (s Store) CopyCampaign(ctx context.Context, owner, id int64) (MessageDraft, error) {
	var draft MessageDraft
	var source *TemplateSource
	// A single statement reads the original source and its saved audience consistently.
	var to, bcc []string
	err := s.DB.QueryRow(ctx, `
		SELECT sender_address, sender_name, gateway, subject, source_format, coalesce(source_body, html_body), newsletter,
			source_template, audience.*
		FROM campaigns c
		CROSS JOIN LATERAL (
			SELECT coalesce(array_agg(address ORDER BY id) FILTER (WHERE NOT blind_copy), '{}'),
				coalesce(array_agg(address ORDER BY id) FILTER (WHERE blind_copy), '{}')
			FROM deliveries d WHERE d.campaign_id = c.id
				AND NOT EXISTS (SELECT 1 FROM delivery_corrections WHERE original_id = d.id)
		) audience WHERE owner_id = $1 AND id = $2`, owner, id).
		Scan(&draft.SenderAddress, &draft.SenderName, &draft.Gateway, &draft.Subject, &draft.Format, &draft.Body, &draft.Newsletter,
			&source, &to, &bcc)
	if err != nil {
		return draft, err
	}
	if source != nil {
		draft.Subject, draft.Variables, draft.Templated = source.Subject, source.Variables, true
	}
	draft.To = strings.Join(to, "\n")
	draft.Bcc = strings.Join(bcc, "\n")
	return draft, err
}
