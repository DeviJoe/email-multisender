package store

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
)

var (
	ErrCannotCorrectDelivery = errors.New("можно исправить адрес только у неудавшейся доставки действующей рассылки")
	ErrAlreadyCorrected      = errors.New("адрес этой доставки уже исправлен")
	ErrAlreadyResent         = errors.New("это письмо уже поставлено на переотправку")
	ErrDuplicateRecipient    = errors.New("этот адрес уже есть в рассылке")
	ErrSuppressedRecipient   = errors.New("этот адрес исключён из рассылок из-за отписки, жалобы или постоянной ошибки доставки")
)

func canCorrectStatus(status string) bool { return status == "failed" || status == "bounced" }

func (d Delivery) CanCorrect() bool {
	return d.QueueState != "cancelled" && d.CanResend()
}

type DeliveryCorrection struct {
	ID               int64
	Paused, Restored bool
}

// CorrectDelivery adds a new delivery while keeping the original provider and unsubscribe IDs.
func (s Store) CorrectDelivery(ctx context.Context, owner, campaign, original int64, address string) (DeliveryCorrection, error) {
	var correction DeliveryCorrection
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return correction, err
	}
	defer tx.Rollback(ctx)
	if err := lockSchedule(ctx, tx); err != nil {
		return correction, err
	}

	var status, queueState, replacementAddress string
	var blind, suppressed, resent bool
	err = tx.QueryRow(ctx, `
		SELECT d.status, d.blind_copy, c.queue_state, c.archived_at IS NOT NULL,
			coalesce(replacement.id, 0), coalesce(replacement.address, ''),
			EXISTS (SELECT 1 FROM recipient_suppressions WHERE owner_id = c.owner_id AND address = $4),
			EXISTS (SELECT 1 FROM delivery_resends WHERE delivery_id = d.id)
		FROM deliveries d JOIN campaigns c ON c.id = d.campaign_id
		LEFT JOIN delivery_corrections link ON link.original_id = d.id
		LEFT JOIN deliveries replacement ON replacement.id = link.replacement_id
		WHERE c.owner_id = $1 AND c.id = $2 AND d.id = $3`, owner, campaign, original, address).
		Scan(&status, &blind, &queueState, &correction.Restored, &correction.ID, &replacementAddress, &suppressed, &resent)
	if err != nil {
		return DeliveryCorrection{}, err
	}
	correction.Paused = queueState == "paused"
	switch {
	case correction.ID != 0 && replacementAddress == address:
		correction.Restored = false
		return correction, nil
	case correction.ID != 0:
		return DeliveryCorrection{}, ErrAlreadyCorrected
	case resent:
		return DeliveryCorrection{}, ErrAlreadyResent
	case queueState == "cancelled" || !canCorrectStatus(status):
		return DeliveryCorrection{}, ErrCannotCorrectDelivery
	case suppressed:
		return DeliveryCorrection{}, ErrSuppressedRecipient
	}

	err = tx.QueryRow(ctx, `
		INSERT INTO deliveries (campaign_id, address, blind_copy) VALUES ($1, $2, $3)
		ON CONFLICT (campaign_id, address) DO NOTHING RETURNING id`, campaign, address, blind).Scan(&correction.ID)
	if errors.Is(err, pgx.ErrNoRows) {
		return DeliveryCorrection{}, ErrDuplicateRecipient
	}
	if err != nil {
		return DeliveryCorrection{}, err
	}
	if _, err := tx.Exec(ctx, "INSERT INTO delivery_corrections VALUES ($1, $2)", original, correction.ID); err != nil {
		return DeliveryCorrection{}, err
	}
	if correction.Restored {
		if _, err := tx.Exec(ctx, "UPDATE campaigns SET archived_at = NULL WHERE id = $1", campaign); err != nil {
			return DeliveryCorrection{}, err
		}
	}
	return correction, tx.Commit(ctx)
}
