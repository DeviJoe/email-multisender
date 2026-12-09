package store

import (
	"context"
	"errors"
	"regexp"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

const MaxResendRecipients = 10000

var policyStatus = regexp.MustCompile(`^5\.7\.[0-9]+(\s|$)`)

func IsDeliveryPolicyRejection(detail string) bool {
	detail = strings.ToLower(strings.TrimSpace(detail))
	return policyStatus.MatchString(detail) ||
		(strings.Contains(detail, "spam message rejected.") && strings.Contains(detail, "help.mail.ru/notspam-support/"))
}

func (d Delivery) CanResend() bool {
	return !d.Resent && d.CorrectedTo == "" && canCorrectStatus(d.Status)
}

func (d Delivery) PolicyRejection() bool {
	return d.Status == "bounced" && IsDeliveryPolicyRejection(d.Detail)
}

type ResendResult struct {
	CampaignID                     int64
	Queued, Unavailable            int
	Unsubscribed, Complaints       int
	HardBounces, UnconfirmedPolicy int
}

func (r ResendResult) Skipped() int {
	return r.Unavailable + r.Unsubscribed + r.Complaints + r.HardBounces + r.UnconfirmedPolicy
}

type resendRecipient struct {
	ID                                   int64
	Address, Status, Detail, Suppression string
	Used, SameBounceEvent                bool
}

func (s Store) ResendDeliveries(ctx context.Context, owner, campaign int64, ids []int64, requestID uuid.UUID, confirmPolicy bool) (ResendResult, error) {
	var result ResendResult
	if len(ids) == 0 || len(ids) > MaxResendRecipients {
		return result, ErrInvalidRecipients
	}
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return result, err
	}
	defer tx.Rollback(ctx)
	// Serialize the operation with delivery claims, corrections, opt-outs and provider events.
	if err := lockSchedule(ctx, tx); err != nil {
		return result, err
	}

	err = tx.QueryRow(ctx, `
		SELECT c.id, (SELECT count(*) FROM deliveries WHERE campaign_id = c.id)
		FROM campaigns c JOIN campaign_resends r ON r.campaign_id = c.id
		WHERE c.owner_id = $1 AND c.request_id = $2 AND r.source_campaign_id = $3`, owner, requestID, campaign).
		Scan(&result.CampaignID, &result.Queued)
	if err == nil {
		result.Unavailable = max(0, len(ids)-result.Queued)
		return result, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return result, err
	}
	if err := tx.QueryRow(ctx, "SELECT id FROM campaigns WHERE id = $1 AND owner_id = $2", campaign, owner).Scan(&campaign); err != nil {
		return result, err
	}

	rows, err := tx.Query(ctx, `
		SELECT d.id, d.address, d.status, d.detail, coalesce(block.reason, ''),
			(correction.original_id IS NOT NULL OR resend.delivery_id IS NOT NULL),
			coalesce(block.created_at = d.updated_at, false)
		FROM deliveries d
		LEFT JOIN recipient_suppressions block ON block.owner_id = $1 AND block.address = d.address
		LEFT JOIN delivery_corrections correction ON correction.original_id = d.id
		LEFT JOIN delivery_resends resend ON resend.delivery_id = d.id
		WHERE d.campaign_id = $2 AND d.id = ANY($3)
		ORDER BY d.id`, owner, campaign, ids)
	if err != nil {
		return result, err
	}
	recipients, err := pgx.CollectRows(rows, pgx.RowToStructByPos[resendRecipient])
	if err != nil {
		return result, err
	}
	result.Unavailable = len(ids) - len(recipients)

	eligible := make([]int64, 0, len(recipients))
	legacyPolicy := make([]resendRecipient, 0)
	addresses := make([]string, 0)
	for _, recipient := range recipients {
		policy := recipient.Status == "bounced" && IsDeliveryPolicyRejection(recipient.Detail)
		switch {
		case recipient.Used || !canCorrectStatus(recipient.Status):
			result.Unavailable++
		case recipient.Suppression == Unsubscribed:
			result.Unsubscribed++
		case recipient.Suppression == Complaint:
			result.Complaints++
		case recipient.Suppression == HardBounce && (!policy || !recipient.SameBounceEvent):
			result.HardBounces++
		case policy && !confirmPolicy:
			result.UnconfirmedPolicy++
		case recipient.Suppression == HardBounce:
			legacyPolicy = append(legacyPolicy, recipient)
			addresses = append(addresses, recipient.Address)
		default:
			eligible = append(eligible, recipient.ID)
		}
	}
	if len(legacyPolicy) > 0 {
		protected, err := addressesWithOtherBounces(ctx, tx, owner, addresses)
		if err != nil {
			return result, err
		}
		var repaired []string
		for _, recipient := range legacyPolicy {
			if protected[recipient.Address] {
				result.HardBounces++
				continue
			}
			repaired = append(repaired, recipient.Address)
			eligible = append(eligible, recipient.ID)
		}
		// Older workers recorded policy rejections as hard bounces. Remove only
		// entries tied to this exact event, with no evidence of another bounce.
		if len(repaired) > 0 {
			if _, err := tx.Exec(ctx, "DELETE FROM recipient_suppressions WHERE owner_id = $1 AND reason = 'hard_bounce' AND address = ANY($2)", owner, repaired); err != nil {
				return result, err
			}
		}
	}
	if len(eligible) == 0 {
		return result, nil
	}

	err = tx.QueryRow(ctx, `
		INSERT INTO campaigns (owner_id, request_id, sender_address, sender_name, mode, subject, html_body, text_body,
			newsletter, test_message, source_format, source_body, source_template, gateway)
		SELECT owner_id, $2, sender_address, sender_name, mode, subject, html_body, text_body,
			newsletter, test_message, source_format, source_body, source_template, gateway
		FROM campaigns WHERE id = $1 RETURNING id`, campaign, requestID).Scan(&result.CampaignID)
	if err != nil {
		return ResendResult{}, err
	}
	if _, err := tx.Exec(ctx, "INSERT INTO campaign_resends (campaign_id, source_campaign_id) VALUES ($1, $2)", result.CampaignID, campaign); err != nil {
		return ResendResult{}, err
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO campaign_images (campaign_id, image_id)
		SELECT $1, i.id FROM campaign_images ci JOIN images i ON i.id = ci.image_id
		WHERE ci.campaign_id = $2 FOR KEY SHARE OF i`, result.CampaignID, campaign); err != nil {
		return ResendResult{}, err
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO deliveries (campaign_id, address, blind_copy)
		SELECT $1, address, blind_copy FROM deliveries WHERE id = ANY($2) ORDER BY id`, result.CampaignID, eligible); err != nil {
		return ResendResult{}, err
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO delivery_resends (delivery_id, campaign_id)
		SELECT id, $1 FROM unnest($2::bigint[]) AS selected(id)`, result.CampaignID, eligible); err != nil {
		return ResendResult{}, err
	}
	result.Queued = len(eligible)
	return result, tx.Commit(ctx)
}

func addressesWithOtherBounces(ctx context.Context, tx pgx.Tx, owner int64, addresses []string) (map[string]bool, error) {
	rows, err := tx.Query(ctx, `
		SELECT d.address, d.detail
		FROM deliveries d JOIN campaigns c ON c.id = d.campaign_id
		WHERE c.owner_id = $1 AND c.mode = 'postbox' AND d.address = ANY($2) AND d.status = 'bounced'
		UNION ALL SELECT address, '' FROM deleted_delivery_refs WHERE owner_id = $1 AND address = ANY($2)`, owner, addresses)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	protected := make(map[string]bool)
	for rows.Next() {
		var address, detail string
		if err := rows.Scan(&address, &detail); err != nil {
			return nil, err
		}
		if !IsDeliveryPolicyRejection(detail) {
			protected[address] = true
		}
	}
	return protected, rows.Err()
}
