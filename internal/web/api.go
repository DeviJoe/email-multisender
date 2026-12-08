package web

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/DeviJoe/email-multisender/internal/content"
	"github.com/DeviJoe/email-multisender/internal/store"
	"github.com/google/uuid"
)

type apiHandler func(http.ResponseWriter, *http.Request, store.AccountAccess)

func (a *App) registerAPI(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/campaigns", a.api(false, a.apiCampaigns))
	mux.HandleFunc("POST /api/v1/campaigns", a.api(true, a.apiEnqueue))
	mux.HandleFunc("GET /api/v1/campaigns/{id}", a.api(false, a.apiCampaign))
	mux.HandleFunc("POST /api/v1/campaigns/{id}/queue-state", a.api(true, a.apiQueueState))
	mux.HandleFunc("GET /api/v1/groups", a.api(false, a.apiGroups))
}

func (a *App) api(write bool, next apiHandler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		unauthorized := func() {
			w.Header().Set("WWW-Authenticate", `Bearer realm="email-multisender"`)
			apiError(w, http.StatusUnauthorized, "Требуется действующий API-токен.")
		}
		scheme, token, _ := strings.Cut(r.Header.Get("Authorization"), " ")
		if !strings.EqualFold(scheme, "Bearer") || len(token) != 68 || !strings.HasPrefix(token, "ems_") {
			unauthorized()
			return
		}
		if _, err := hex.DecodeString(token[4:]); err != nil {
			unauthorized()
			return
		}
		hash := sha256.Sum256([]byte(token))
		user, err := a.Store.TokenAccess(r.Context(), hash[:])
		switch {
		case errors.Is(err, store.ErrNotFound):
			unauthorized()
		case err != nil:
			apiStoreError(w, err)
		case user.Disabled:
			unauthorized()
		case write && !user.CanWrite:
			apiError(w, http.StatusForbidden, "Роль позволяет только просмотр.")
		default:
			next(w, r, user)
		}
	}
}

func apiJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func apiError(w http.ResponseWriter, status int, message string) {
	apiJSON(w, status, map[string]string{"error": message})
}

func apiStoreError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, store.ErrNotFound):
		apiError(w, http.StatusNotFound, "Запись не найдена.")
	case errors.Is(err, store.ErrInvalidRecipients), errors.Is(err, store.ErrMissingGroup), errors.Is(err, store.ErrMissingImage), errors.Is(err, store.ErrMissingFont):
		apiError(w, http.StatusUnprocessableEntity, err.Error())
	default:
		slog.Error("api request", "error", err)
		apiError(w, http.StatusInternalServerError, "Внутренняя ошибка сервиса.")
	}
}

func decodeAPI(w http.ResponseWriter, r *http.Request, value any) bool {
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 2<<20))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(value); err != nil {
		apiError(w, http.StatusBadRequest, "Некорректный JSON.")
		return false
	}
	var extra any
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		apiError(w, http.StatusBadRequest, "Ожидается один JSON-объект.")
		return false
	}
	return true
}

type apiCampaignSummary struct {
	ID            int64          `json:"id"`
	Subject       string         `json:"subject"`
	Mode          string         `json:"mode"`
	CreatedAt     time.Time      `json:"created_at"`
	ScheduledAt   *time.Time     `json:"scheduled_at,omitempty"`
	QueueState    string         `json:"queue_state,omitempty"`
	SenderAddress string         `json:"sender_address,omitempty"`
	SenderName    string         `json:"sender_name,omitempty"`
	Gateway       string         `json:"gateway,omitempty"`
	Counts        map[string]int `json:"counts"`
}

func summarizeCampaign(item store.CampaignSummary) apiCampaignSummary {
	result := apiCampaignSummary{
		ID: item.ID, Subject: item.Subject, Mode: item.Mode, CreatedAt: item.CreatedAt,
		QueueState: item.QueueState, SenderAddress: item.SenderAddress, SenderName: item.SenderName, Gateway: item.Gateway,
		Counts: map[string]int{
			"total": item.Total, "pending": item.Pending, "sent": item.Sent, "delivered": item.Delivered,
			"bounced": item.Bounced, "failed": item.Failed, "delayed": item.Delayed, "unknown": item.Unknown,
			"excluded": item.Excluded, "cancelled": item.Cancelled, "unsubscribed": item.Unsubscribed,
			"complaints": item.Complaints, "hard_bounces": item.HardBounces,
		},
	}
	if !item.ScheduledAt.IsZero() {
		result.ScheduledAt = &item.ScheduledAt
	}
	return result
}

func apiList[T, U any](w http.ResponseWriter, items []T, id func(T) int64, convert func(T) U) {
	var next int64
	if len(items) > store.PageSize {
		items = items[:store.PageSize]
		next = id(items[len(items)-1])
	}
	result := make([]U, 0, len(items))
	for _, item := range items {
		result = append(result, convert(item))
	}
	apiJSON(w, http.StatusOK, map[string]any{"items": result, "next_before": next})
}

func apiCursor(w http.ResponseWriter, r *http.Request) (store.IDPage, bool) {
	before := r.URL.Query().Get("before")
	if before == "" {
		return store.IDPage{}, true
	}
	id, ok := positiveID(before)
	if !ok {
		apiError(w, http.StatusBadRequest, "Некорректный курсор.")
	}
	return store.IDPage{Cursor: id}, ok
}

func (a *App) apiCampaigns(w http.ResponseWriter, r *http.Request, user store.AccountAccess) {
	page, ok := apiCursor(w, r)
	if !ok {
		return
	}
	items, err := a.Store.Campaigns(r.Context(), user.ID, page, r.URL.Query().Get("archived") == "true")
	if err != nil {
		apiStoreError(w, err)
		return
	}
	apiList(w, items, func(item store.CampaignSummary) int64 { return item.ID }, summarizeCampaign)
}

func (a *App) apiCampaign(w http.ResponseWriter, r *http.Request, user store.AccountAccess) {
	id, ok := positiveID(r.PathValue("id"))
	if !ok {
		apiStoreError(w, store.ErrNotFound)
		return
	}
	item, err := a.Store.Campaign(r.Context(), user.ID, id)
	if err != nil {
		apiStoreError(w, err)
		return
	}
	apiJSON(w, http.StatusOK, summarizeCampaign(item))
}

func (a *App) apiGroups(w http.ResponseWriter, r *http.Request, user store.AccountAccess) {
	page, ok := apiCursor(w, r)
	if !ok {
		return
	}
	items, err := a.Store.Groups(r.Context(), user.ID, page)
	if err != nil {
		apiStoreError(w, err)
		return
	}
	apiList(w, items, func(item store.Group) int64 { return item.ID }, func(item store.Group) map[string]any {
		return map[string]any{"id": item.ID, "name": item.Name, "count": item.Count}
	})
}

type apiCampaignInput struct {
	SenderName    string    `json:"sender_name"`
	SenderAddress string    `json:"sender_address"`
	Gateway       string    `json:"gateway"`
	Subject       string    `json:"subject"`
	Format        string    `json:"format"`
	Body          string    `json:"body"`
	To            []string  `json:"to"`
	Bcc           []string  `json:"bcc"`
	Groups        []int64   `json:"groups"`
	BccGroups     []int64   `json:"bcc_groups"`
	Newsletter    *bool     `json:"newsletter"`
	ScheduledAt   time.Time `json:"scheduled_at"`
}

func (a *App) apiEnqueue(w http.ResponseWriter, r *http.Request, user store.AccountAccess) {
	requestID, err := uuid.Parse(r.Header.Get("Idempotency-Key"))
	if err != nil || requestID == uuid.Nil {
		apiError(w, http.StatusBadRequest, "Заголовок Idempotency-Key должен содержать UUID.")
		return
	}
	var value apiCampaignInput
	if !decodeAPI(w, r, &value) {
		return
	}
	invalid := func(message string) { apiError(w, http.StatusUnprocessableEntity, message) }
	if value.Gateway == "" {
		value.Gateway, err = a.defaultGateway(r, session{ID: user.ID})
		if err != nil {
			apiStoreError(w, err)
			return
		}
	}
	addresses := a.gatewayAddresses(value.Gateway)
	if value.SenderAddress == "" && len(addresses) > 0 {
		value.SenderAddress = addresses[0]
	}
	if !slices.Contains(addresses, value.SenderAddress) {
		invalid("Укажите разрешённый адрес выбранного шлюза.")
		return
	}
	value.Subject, value.SenderName = strings.TrimSpace(value.Subject), strings.TrimSpace(value.SenderName)
	if value.Subject == "" || !content.ValidHeader(value.Subject, 200) || !content.ValidHeader(value.SenderName, 100) {
		invalid("Укажите тему до 200 символов и имя отправителя до 100 символов в одну строку.")
		return
	}
	body, err := content.Render(value.Format, value.Body)
	if err != nil {
		invalid(err.Error())
		return
	}
	if body.Text == "" && !body.HasImage {
		invalid("Добавьте текст или изображение.")
		return
	}
	input, err := parseAudience(strings.Join(value.To, "\n"), strings.Join(value.Bcc, "\n"), value.Groups, value.BccGroups)
	if err != nil {
		invalid(err.Error())
		return
	}
	if len(value.Groups)+len(value.BccGroups) > 10000 {
		invalid("Слишком много групп.")
		return
	}
	newsletter := value.Newsletter == nil || *value.Newsletter
	if newsletter && a.Mode == "postbox" && a.PublicBaseURL == "" {
		invalid("Для отписки требуется публичный HTTPS-адрес портала.")
		return
	}
	if !value.ScheduledAt.IsZero() && (value.ScheduledAt.Year() < 2000 || value.ScheduledAt.Year() > 9999) {
		invalid("Укажите корректную дату отправки.")
		return
	}
	input.RequestID = requestID
	input.Campaign = store.Campaign{
		SenderAddress: value.SenderAddress, SenderName: value.SenderName, Gateway: value.Gateway, Mode: a.Mode,
		Subject: value.Subject, HTML: body.HTML, Text: body.Text, Newsletter: newsletter, ScheduledAt: value.ScheduledAt,
	}
	input.Images = body.Images
	if err := a.setCampaignFonts(r, &input, user.ID); err != nil {
		apiStoreError(w, err)
		return
	}
	input.SourceFormat, input.SourceBody = value.Format, value.Body
	id, err := a.Store.Enqueue(r.Context(), user.ID, input)
	if err != nil {
		apiStoreError(w, err)
		return
	}
	w.Header().Set("Location", fmt.Sprintf("/api/v1/campaigns/%d", id))
	apiJSON(w, http.StatusAccepted, map[string]int64{"id": id})
}

func (a *App) apiQueueState(w http.ResponseWriter, r *http.Request, user store.AccountAccess) {
	id, ok := positiveID(r.PathValue("id"))
	if !ok {
		apiStoreError(w, store.ErrNotFound)
		return
	}
	var value struct {
		State string `json:"state"`
	}
	if !decodeAPI(w, r, &value) {
		return
	}
	switch value.State {
	case "active", "paused", "cancelled":
	default:
		apiError(w, http.StatusUnprocessableEntity, "Неизвестный статус очереди.")
		return
	}
	if err := a.Store.SetQueueState(r.Context(), user.ID, id, value.State); err != nil {
		apiStoreError(w, err)
		return
	}
	w.Header().Set("Location", "/api/v1/campaigns/"+strconv.FormatInt(id, 10))
	w.WriteHeader(http.StatusNoContent)
}
