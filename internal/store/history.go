package store

import (
	"context"
	"errors"
)

var ErrCampaignPending = errors.New("сначала дождитесь отправки или отмените оставшиеся письма")

type TemplateSource struct {
	Subject, Variables string
}

func (s Store) CampaignPreview(ctx context.Context, owner, id int64) (string, bool, error) {
	var html string
	var newsletter bool
	err := s.DB.QueryRow(ctx, `SELECT html_body, newsletter FROM campaigns WHERE owner_id=$1 AND id=$2`,
		owner, id).Scan(&html, &newsletter)
	return html, newsletter, err
}

func (s Store) ChangeCampaignHistory(ctx context.Context, owner, id int64, action string) error {
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := lockSchedule(ctx, tx); err != nil {
		return err
	}
	var pending bool
	err = tx.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM deliveries WHERE campaign_id = c.id AND status IN ('queued', 'retry', 'sending')
		) FROM campaigns c WHERE owner_id = $1 AND id = $2`, owner, id).Scan(&pending)
	if err != nil {
		return err
	}
	if pending {
		return ErrCampaignPending
	}
	switch action {
	case "archive":
		_, err = tx.Exec(ctx, "UPDATE campaigns SET archived_at = now() WHERE id = $1", id)
	case "restore":
		_, err = tx.Exec(ctx, "UPDATE campaigns SET archived_at = NULL WHERE id = $1", id)
	case "delete":
		_, err = tx.Exec(ctx, `
			INSERT INTO deleted_delivery_refs (correlation_id, owner_id, address, newsletter, provider_id)
			SELECT d.correlation_id, c.owner_id, d.address, c.newsletter, d.provider_id
			FROM deliveries d JOIN campaigns c ON c.id = d.campaign_id
			WHERE c.id = $1 AND c.mode = 'postbox' AND d.attempts > 0
				AND d.status IN ('unknown', 'accepted', 'delayed', 'delivered', 'bounced', 'failed')`, id)
		if err == nil {
			_, err = tx.Exec(ctx, "DELETE FROM campaigns WHERE id = $1", id)
		}
	default:
		return errors.New("неизвестное действие с рассылкой")
	}
	if err != nil {
		return err
	}
	return tx.Commit(ctx)
}
