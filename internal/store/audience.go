package store

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

const (
	Unsubscribed = "unsubscribed"
	Complaint    = "complaint"
	HardBounce   = "hard_bounce"
)

type Recipient struct {
	Address   string
	BlindCopy bool
	Exclusion string
}

type Audience struct {
	Total, eligible, Unsubscribed, Complaints, HardBounces int
}

func (a Audience) Eligible() int { return a.eligible }

type audienceReader interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
}

func (s Store) Audience(ctx context.Context, owner int64, input CampaignInput) (Audience, error) {
	recipients, err := resolveAudience(ctx, s.DB, owner, input)
	if err != nil {
		return Audience{}, err
	}
	result := Audience{Total: len(recipients)}
	for _, recipient := range recipients {
		switch recipient.Exclusion {
		case Unsubscribed:
			result.Unsubscribed++
		case Complaint:
			result.Complaints++
		case HardBounce:
			result.HardBounces++
		default:
			result.eligible++
		}
	}
	return result, nil
}

func resolveAudience(ctx context.Context, reader audienceReader, owner int64, input CampaignInput) ([]Recipient, error) {
	recipients := make(map[string]bool)
	for _, address := range input.To {
		recipients[address] = false
	}
	groupModes := make(map[int64]bool, len(input.Groups)+len(input.BccGroups))
	for _, id := range input.Groups {
		groupModes[id] = false
	}
	for _, id := range input.BccGroups {
		groupModes[id] = true
	}
	if len(groupModes) > 0 {
		ids := slices.Collect(maps.Keys(groupModes))
		rows, err := reader.Query(ctx, "SELECT id, addresses FROM mailing_groups WHERE owner_id = $1 AND id = ANY($2)", owner, ids)
		if err != nil {
			return nil, err
		}
		type groupRecipients struct {
			ID        int64
			Addresses []string
		}
		groups, err := pgx.CollectRows(rows, pgx.RowToStructByPos[groupRecipients])
		if err != nil {
			return nil, err
		}
		if len(groups) != len(groupModes) {
			return nil, ErrMissingGroup
		}
		for _, group := range groups {
			for _, address := range group.Addresses {
				recipients[address] = recipients[address] || groupModes[group.ID]
			}
			if len(recipients) > 10000 {
				return nil, ErrInvalidRecipients
			}
		}
	}
	for _, address := range input.Bcc {
		recipients[address] = true
	}
	if len(recipients) == 0 || len(recipients) > 10000 {
		return nil, ErrInvalidRecipients
	}
	addresses := make([]string, 0, len(recipients))
	for address := range recipients {
		addresses = append(addresses, address)
	}
	rows, err := reader.Query(ctx, `
		SELECT input.address, coalesce(block.reason, '')
		FROM unnest($2::text[]) AS input(address)
		LEFT JOIN recipient_suppressions block ON block.owner_id = $1 AND block.address = input.address
		ORDER BY input.address`, owner, addresses)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (Recipient, error) {
		var recipient Recipient
		err := row.Scan(&recipient.Address, &recipient.Exclusion)
		recipient.BlindCopy = recipients[recipient.Address]
		return recipient, err
	})
}

func (s Store) HasUnsubscribe(ctx context.Context, token uuid.UUID) (bool, error) {
	var exists bool
	err := s.DB.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM deliveries d JOIN campaigns c ON c.id = d.campaign_id
			WHERE d.correlation_id = $1 AND c.newsletter
			UNION ALL
			SELECT 1 FROM deleted_delivery_refs WHERE correlation_id = $1 AND newsletter
		)`, token).Scan(&exists)
	return exists, err
}

func (s Store) Unsubscribe(ctx context.Context, token uuid.UUID) error {
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := lockSchedule(ctx, tx); err != nil {
		return err
	}
	var owner int64
	var address string
	err = tx.QueryRow(ctx, `
		SELECT c.owner_id, d.address FROM deliveries d JOIN campaigns c ON c.id = d.campaign_id
		WHERE d.correlation_id = $1 AND c.newsletter
		UNION ALL
		SELECT owner_id, address FROM deleted_delivery_refs WHERE correlation_id = $1 AND newsletter`,
		token).Scan(&owner, &address)
	if err != nil {
		return err
	}
	if err := suppress(ctx, tx, owner, address, Unsubscribed); err != nil {
		return err
	}
	if err := recordActivity(ctx, tx, []Event{{Kind: "unsubscribe", CorrelationID: token, At: time.Now()}}); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func suppress(ctx context.Context, tx pgx.Tx, owner int64, address, reason string) error {
	var effectiveReason string
	err := tx.QueryRow(ctx, `
		INSERT INTO recipient_suppressions (owner_id, address, reason) VALUES ($1, $2, $3)
		ON CONFLICT (owner_id, address) DO UPDATE SET reason = CASE
			WHEN recipient_suppressions.reason = 'unsubscribed' THEN 'unsubscribed'
			WHEN excluded.reason = 'unsubscribed' THEN 'unsubscribed'
			WHEN recipient_suppressions.reason = 'complaint' THEN 'complaint'
			ELSE excluded.reason END
		RETURNING reason`, owner, address, reason).Scan(&effectiveReason)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `
		UPDATE deliveries d SET status = 'excluded', exclusion_reason = $3, detail = '', updated_at = now()
		FROM campaigns c
		WHERE c.id = d.campaign_id AND c.owner_id = $1 AND d.address = $2 AND d.status IN ('queued', 'retry')`,
		owner, address, effectiveReason)
	return err
}

func suppressFromEvent(ctx context.Context, tx pgx.Tx, event Event) error {
	var owner int64
	var address string
	err := tx.QueryRow(ctx, `
		SELECT c.owner_id, d.address FROM deliveries d JOIN campaigns c ON c.id = d.campaign_id
		WHERE c.mode = 'postbox' AND (($1 <> '' AND d.provider_id = $1) OR (d.correlation_id = $2 AND d.provider_id IS NULL))
			AND d.status IN ('sending', 'unknown', 'accepted', 'delayed', 'delivered', 'bounced', 'failed')
			AND ($3 = '' OR d.address = $3)
			AND ($4 <> 'unsubscribed' OR c.newsletter)
		UNION ALL
		SELECT owner_id, address FROM deleted_delivery_refs
		WHERE (($1 <> '' AND provider_id = $1) OR (correlation_id = $2 AND provider_id IS NULL))
			AND ($3 = '' OR address = $3) AND ($4 <> 'unsubscribed' OR newsletter)`,
		event.ProviderID, event.CorrelationID, strings.ToLower(event.Address), event.Suppression).Scan(&owner, &address)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	return suppress(ctx, tx, owner, address, event.Suppression)
}
