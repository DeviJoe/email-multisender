package outbound

import (
	"context"
	"log/slog"
	"strconv"
	"time"

	"github.com/DeviJoe/email-multisender/internal/store"
)

type Sender interface {
	Send(context.Context, store.Job, []store.Image) store.Outcome
}

type TestSender struct{}

func (TestSender) Send(_ context.Context, job store.Job, _ []store.Image) store.Outcome {
	return store.Outcome{Status: "accepted", ProviderID: "test-" + strconv.FormatInt(job.DeliveryID, 10),
		Detail: "Тестовый режим. Письмо не отправлялось."}
}

type Worker struct {
	Store           store.Store
	Sender          Sender
	Mode            string
	Interval, Pause time.Duration
	BatchSize       int
}

func (w Worker) Run(ctx context.Context) {
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := w.sendNext(ctx); err != nil && ctx.Err() == nil {
				slog.Error("send worker", "error", err)
				select {
				case <-ctx.Done():
					return
				case <-time.After(3 * time.Second):
				}
			}
		}
	}
}

func (w Worker) sendNext(ctx context.Context) error {
	dbCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	job, claimed, err := w.Store.Claim(dbCtx, w.Mode, w.Interval, w.Pause, w.BatchSize)
	if err != nil || !claimed {
		cancel()
		return err
	}
	images, err := w.Store.CampaignImages(dbCtx, job.ID)
	cancel()
	if err != nil {
		// The provider was never called, so a safe requeue is possible.
		update, stop := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer stop()
		if saveErr := w.Store.Release(update, job.DeliveryID); saveErr != nil {
			slog.Error("requeue unsent delivery", "id", job.DeliveryID, "error", saveErr)
		}
		return err
	}

	result := w.Sender.Send(ctx, job, images)
	update, stop := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer stop()
	return w.Store.Finish(update, job.DeliveryID, result)
}

// Gateways routes each campaign using its saved selection. An unavailable route is never replaced with another one.
type Gateways map[string]Sender

func (g Gateways) Send(ctx context.Context, job store.Job, images []store.Image) store.Outcome {
	sender := g[job.Gateway]
	if sender == nil {
		return store.Outcome{Status: "failed", Detail: "Выбранный шлюз отправки недоступен."}
	}
	return sender.Send(ctx, job, images)
}

func retryDelivery(job store.Job, detail string) store.Outcome {
	if job.Attempts >= 9 {
		return store.Outcome{Status: "failed", Detail: detail + " Попытки исчерпаны.", RetryAfter: time.Minute}
	}
	wait := min(time.Minute*time.Duration(1<<(2*max(job.Attempts-1, 0))), 6*time.Hour)
	return store.Outcome{Status: "retry", Detail: detail, RetryAfter: wait}
}
