package store

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// ReplayActivity imports historical notifications into reports without touching delivery state or stream checkpoints.
func (s Store) ReplayActivity(ctx context.Context, events []Event) error {
	if len(events) == 0 {
		return nil
	}
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := recordActivity(ctx, tx, events); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func recordActivity(ctx context.Context, tx pgx.Tx, events []Event) error {
	var batch pgx.Batch
	for _, event := range events {
		if event.Kind == "" || event.At.IsZero() {
			continue
		}
		key := event.Key
		if event.Kind == "unsubscribe" || event.Kind == "complaint" {
			key = "first"
		}
		if key == "" {
			continue
		}
		batch.Queue(`
			INSERT INTO delivery_activity (delivery_id, campaign_id, kind, event_key, occurred_at, detail, link, device)
			SELECT d.id, c.id, $4, $5, $6, $7, $8, $9
			FROM deliveries d JOIN campaigns c ON c.id = d.campaign_id
			WHERE (($1 <> '' AND d.provider_id = $1)
			    OR (d.correlation_id = $2 AND ($1 = '' OR d.provider_id IS NULL)))
			  AND ($3 = '' OR d.address = $3)
			  AND c.mode = 'postbox' AND NOT c.test_message AND d.attempts > 0
			  AND ($4 <> 'unsubscribe' OR c.newsletter)
			ON CONFLICT (delivery_id, kind, event_key) DO UPDATE SET occurred_at = excluded.occurred_at
			WHERE excluded.occurred_at < delivery_activity.occurred_at`,
			event.ProviderID, event.CorrelationID, event.Address, event.Kind, key, event.At, event.Detail, event.Link, event.Device)
	}
	if batch.Len() == 0 {
		return nil
	}
	return tx.SendBatch(ctx, &batch).Close()
}

type StatisticsFilter struct {
	Owner, Campaign int64
	From, Until     time.Time
	Gateway         string
}

type Reactions struct {
	Opened, OpenEvents, Clicked, ClickEvents, LinkedClicks, OptOuts, Spam int
}

func (r *Reactions) scan() []any {
	return []any{&r.Opened, &r.OpenEvents, &r.Clicked, &r.ClickEvents, &r.LinkedClicks, &r.OptOuts, &r.Spam}
}

type StatisticsSummary struct {
	Campaigns int
	Counts
	Reactions
}

type CampaignStatistics struct {
	ID                       int64
	Subject, Sender, Gateway string
	CreatedAt                time.Time
	Counts
	Reactions
}

const statisticsCohort = `SELECT id, subject, sender_address, gateway, created_at FROM campaigns
	WHERE owner_id = $1 AND mode = 'postbox' AND NOT test_message
	AND ($2::bigint = 0 OR id = $2)
	AND ($2::bigint <> 0 OR (created_at >= $3 AND created_at < $4))
	AND ($5 = '' OR gateway = $5)`

func (filter StatisticsFilter) args() []any {
	return []any{filter.Owner, filter.Campaign, filter.From, filter.Until, filter.Gateway}
}

const reactionKinds = `kind IN ('open', 'click', 'unsubscribe', 'complaint')`
const reactionColumns = `
	count(DISTINCT delivery_id) FILTER (WHERE kind = 'open'), count(*) FILTER (WHERE kind = 'open'),
	count(DISTINCT delivery_id) FILTER (WHERE kind = 'click'), count(*) FILTER (WHERE kind = 'click'),
	count(*) FILTER (WHERE kind = 'click' AND link <> ''),
	count(*) FILTER (WHERE kind = 'unsubscribe'), count(*) FILTER (WHERE kind = 'complaint')`

func (s Store) StatisticsSummary(ctx context.Context, filter StatisticsFilter) (StatisticsSummary, error) {
	var totals StatisticsSummary
	err := s.DB.QueryRow(ctx, `
		WITH cohort AS (`+statisticsCohort+`)
		SELECT (SELECT count(*) FROM cohort), totals.*, reactions.*
		FROM (SELECT `+countColumns+` FROM campaign_delivery_counts d JOIN cohort c ON c.id = d.campaign_id) totals
		CROSS JOIN (SELECT `+reactionColumns+` FROM delivery_activity e JOIN cohort c ON c.id = e.campaign_id
			WHERE `+reactionKinds+`) reactions`, filter.args()...).
		Scan(append(append([]any{&totals.Campaigns}, totals.Counts.scan()...), totals.Reactions.scan()...)...)
	return totals, err
}

func (s Store) StatisticsCampaigns(ctx context.Context, filter StatisticsFilter, page IDPage) ([]CampaignStatistics, error) {
	cursor, boundary, order := page.Descending()
	rows, err := s.DB.Query(ctx, `
		SELECT c.*, totals.*, reactions.*
		FROM (`+statisticsCohort+` AND id`+boundary+`$6 ORDER BY id`+order+` LIMIT $7) c
		CROSS JOIN LATERAL (SELECT `+countColumns+` FROM campaign_delivery_counts d WHERE d.campaign_id = c.id) totals
		CROSS JOIN LATERAL (SELECT `+reactionColumns+` FROM delivery_activity e WHERE e.campaign_id = c.id
			AND `+reactionKinds+`) reactions
		ORDER BY c.id`+order, append(filter.args(), cursor, PageSize+1)...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (CampaignStatistics, error) {
		var item CampaignStatistics
		err := row.Scan(append(append([]any{&item.ID, &item.Subject, &item.Sender, &item.Gateway, &item.CreatedAt},
			item.Counts.scan()...), item.Reactions.scan()...)...)
		return item, err
	})
}

type StatisticsDay struct {
	Date, Kind string
	Count      int
}

func (s Store) StatisticsTimeline(ctx context.Context, filter StatisticsFilter, zone string) ([]StatisticsDay, error) {
	rows, err := s.DB.Query(ctx, `
		WITH cohort AS (`+statisticsCohort+`)
		SELECT (e.occurred_at AT TIME ZONE $6)::date::text, e.kind, count(*)
		FROM cohort c JOIN delivery_activity e ON e.campaign_id = c.id
		WHERE e.occurred_at >= $3 AND e.occurred_at < $4
		GROUP BY 1, 2 ORDER BY 1, 2`, append(filter.args(), zone)...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[StatisticsDay])
}

type StatisticsBreakdown struct {
	Name    string
	Opened  int
	Clicked int
}

func (s Store) StatisticsDevices(ctx context.Context, filter StatisticsFilter) ([]StatisticsBreakdown, error) {
	rows, err := s.DB.Query(ctx, `
		WITH cohort AS (`+statisticsCohort+`)
		SELECT e.device, count(*) FILTER (WHERE e.kind = 'open'), count(*) FILTER (WHERE e.kind = 'click')
		FROM cohort c JOIN delivery_activity e ON e.campaign_id = c.id
		WHERE e.kind IN ('open', 'click') GROUP BY 1 ORDER BY 2 DESC, 3 DESC, 1`, filter.args()...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[StatisticsBreakdown])
}

type StatisticsLink struct {
	URL    string
	People int
	Clicks int
}

func (s Store) StatisticsLinks(ctx context.Context, owner, campaign int64, offset int) ([]StatisticsLink, error) {
	rows, err := s.DB.Query(ctx, `
		SELECT e.link, count(DISTINCT e.delivery_id) AS people, count(*) AS clicks
		FROM delivery_activity e JOIN campaigns c ON c.id = e.campaign_id
		WHERE c.owner_id = $1 AND c.id = $2 AND e.kind = 'click' AND e.link <> ''
		GROUP BY e.link ORDER BY clicks DESC, e.link LIMIT $3 OFFSET $4`, owner, campaign, PageSize+1, offset)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[StatisticsLink])
}

type StatisticsEvent struct {
	ID                          int64
	At                          time.Time
	Kind, Address, Detail, Link string
	Device                      string
}

func scanStatisticsEvent(row pgx.CollectableRow) (StatisticsEvent, error) {
	return pgx.RowToStructByPos[StatisticsEvent](row)
}

const activitySelect = `
	SELECT e.id, e.occurred_at, e.kind, d.address, e.detail, e.link, e.device
	FROM delivery_activity e JOIN campaigns c ON c.id = e.campaign_id
	JOIN deliveries d ON d.id = e.delivery_id
	WHERE c.owner_id = $1 AND c.id = $2 AND ($3 = '' OR e.kind = $3)`

func (s Store) StatisticsEvents(ctx context.Context, owner, campaign int64, kind string, page IDPage) ([]StatisticsEvent, error) {
	cursor, boundary, order := page.Descending()
	rows, err := s.DB.Query(ctx, activitySelect+` AND e.id`+boundary+`$4 ORDER BY e.id`+order+` LIMIT $5`,
		owner, campaign, kind, cursor, PageSize+1)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, scanStatisticsEvent)
}

func (s Store) ExportStatisticsEvents(ctx context.Context, owner, campaign int64, kind string, write func(StatisticsEvent) error) error {
	rows, err := s.DB.Query(ctx, activitySelect+` ORDER BY e.id DESC`, owner, campaign, kind)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		event, err := scanStatisticsEvent(rows)
		if err != nil {
			return err
		}
		if err := write(event); err != nil {
			return fmt.Errorf("write statistics event: %w", err)
		}
	}
	return rows.Err()
}
