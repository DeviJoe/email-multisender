package web

import (
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/DeviJoe/email-multisender/internal/store"
	"github.com/google/uuid"
)

func (a *App) resendDeliveries(w http.ResponseWriter, r *http.Request, user session) {
	campaign, ok := positiveID(r.PathValue("id"))
	if !ok {
		http.NotFound(w, r)
		return
	}
	rawIDs := r.PostForm["delivery_id"]
	requestID, err := uuid.Parse(r.PostForm.Get("request_id"))
	if len(rawIDs) == 0 || len(rawIDs) > store.MaxResendRecipients || err != nil || requestID == uuid.Nil {
		http.Error(w, "Выберите получателей и повторите действие.", http.StatusUnprocessableEntity)
		return
	}
	ids := make([]int64, 0, len(rawIDs))
	for _, rawID := range rawIDs {
		id, ok := positiveID(rawID)
		if !ok {
			http.Error(w, "Недопустимый получатель.", http.StatusUnprocessableEntity)
			return
		}
		ids = append(ids, id)
	}
	slices.Sort(ids)
	ids = slices.Compact(ids)
	result, err := a.Store.ResendDeliveries(r.Context(), user.ID, campaign, ids, requestID, r.PostForm.Get("confirm_policy") == "1")
	if err != nil {
		a.lookupError(w, r, err)
		return
	}
	var location string
	if result.CampaignID != 0 {
		query := url.Values{
			"resent":       {strconv.Itoa(result.Queued)},
			"skipped":      {strconv.Itoa(result.Skipped())},
			"unsubscribed": {strconv.Itoa(result.Unsubscribed)},
			"complaints":   {strconv.Itoa(result.Complaints)},
			"hard_bounces": {strconv.Itoa(result.HardBounces)},
			"unconfirmed":  {strconv.Itoa(result.UnconfirmedPolicy)},
		}
		location = fmt.Sprintf("/campaigns/%d?%s", result.CampaignID, query.Encode())
	}
	apiJSON(w, http.StatusOK, map[string]string{
		"location": location,
		"message":  resendFeedback(result),
	})
}

func resendFeedback(result store.ResendResult) string {
	message := fmt.Sprintf("Поставлено в очередь — %d.", result.Queued)
	if skipped := result.Skipped(); skipped > 0 {
		message += fmt.Sprintf(" Пропущено — %d.", skipped)
	}
	var reasons []string
	for _, reason := range []struct {
		name  string
		count int
	}{
		{"отписки", result.Unsubscribed}, {"жалобы", result.Complaints},
		{"постоянные ошибки доставки", result.HardBounces}, {"снятие блокировки не подтверждено", result.UnconfirmedPolicy},
		{"недоступные или уже обработанные строки", result.Unavailable},
	} {
		if reason.count > 0 {
			reasons = append(reasons, fmt.Sprintf("%s — %d", reason.name, reason.count))
		}
	}
	if len(reasons) > 0 {
		message += " Причины пропуска — " + strings.Join(reasons, ", ") + "."
	}
	return message
}
