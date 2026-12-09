package web

import (
	"context"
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
	return a.bearer(store.TokenAPI, func(w http.ResponseWriter, r *http.Request, user store.AccountAccess) {
		if write && !user.CanWrite {
			apiError(w, http.StatusForbidden, "Роль позволяет только просмотр.")
			return
		}
		next(w, r, user)
	})
}

func (a *App) bearer(kind store.TokenKind, next apiHandler) http.HandlerFunc {
	prefix := tokenPrefix(kind)
	return func(w http.ResponseWriter, r *http.Request) {
		unauthorized := func() {
			w.Header().Set("WWW-Authenticate", `Bearer realm="email-multisender"`)
			message := "Требуется действующий API-токен."
			if kind == store.TokenMCP {
				message = "Требуется действующий MCP-токен."
			}
			apiError(w, http.StatusUnauthorized, message)
		}
		scheme, token, _ := strings.Cut(r.Header.Get("Authorization"), " ")
		if !strings.EqualFold(scheme, "Bearer") || len(token) != len(prefix)+64 || !strings.HasPrefix(token, prefix) {
			unauthorized()
			return
		}
		if _, err := hex.DecodeString(token[len(prefix):]); err != nil {
			unauthorized()
			return
		}
		hash := sha256.Sum256([]byte(token))
		user, err := a.Store.TokenAccess(r.Context(), kind, hash[:])
		switch {
		case errors.Is(err, store.ErrNotFound):
			unauthorized()
		case err != nil:
			apiStoreError(w, err)
		case user.Disabled:
			unauthorized()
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

type apiInputError string

func (e apiInputError) Error() string { return string(e) }

func apiStoreError(w http.ResponseWriter, err error) {
	status, message := apiErrorDetails(err)
	apiError(w, status, message)
}

func apiErrorDetails(err error) (int, string) {
	var invalid apiInputError
	switch {
	case errors.Is(err, store.ErrNotFound):
		return http.StatusNotFound, "Запись не найдена."
	case errors.As(err, &invalid), errors.Is(err, store.ErrInvalidRecipients), errors.Is(err, store.ErrMissingGroup), errors.Is(err, store.ErrMissingImage), errors.Is(err, store.ErrMissingFont):
		return http.StatusUnprocessableEntity, err.Error()
	default:
		slog.Error("api request", "error", err)
		return http.StatusInternalServerError, "Внутренняя ошибка сервиса."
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

type apiPage[T any] struct {
	Items      []T   `json:"items"`
	NextBefore int64 `json:"next_before"`
}

func summarizeList[T, U any](items []T, id func(T) int64, convert func(T) U) apiPage[U] {
	var next int64
	if len(items) > store.PageSize {
		items = items[:store.PageSize]
		next = id(items[len(items)-1])
	}
	result := make([]U, 0, len(items))
	for _, item := range items {
		result = append(result, convert(item))
	}
	return apiPage[U]{Items: result, NextBefore: next}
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
	apiJSON(w, http.StatusOK, summarizeCampaigns(items))
}

func summarizeCampaigns(items []store.CampaignSummary) apiPage[apiCampaignSummary] {
	return summarizeList(items, func(item store.CampaignSummary) int64 { return item.ID }, summarizeCampaign)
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
	apiJSON(w, http.StatusOK, summarizeGroups(items))
}

type apiGroupSummary struct {
	ID    int64  `json:"id"`
	Name  string `json:"name"`
	Count int    `json:"count"`
}

func summarizeGroups(items []store.Group) apiPage[apiGroupSummary] {
	return summarizeList(items, func(item store.Group) int64 { return item.ID }, func(item store.Group) apiGroupSummary {
		return apiGroupSummary{ID: item.ID, Name: item.Name, Count: item.Count}
	})
}

type apiCampaignInput struct {
	SenderName    string    `json:"sender_name,omitempty"`
	SenderAddress string    `json:"sender_address,omitempty" jsonschema:"Адрес отправителя из выбранного шлюза. По умолчанию первый разрешённый адрес."`
	Gateway       string    `json:"gateway,omitempty" jsonschema:"Идентификатор шлюза. По умолчанию шлюз из настроек владельца токена."`
	Subject       string    `json:"subject"`
	Format        string    `json:"format" jsonschema:"Формат письма: markdown или html."`
	Body          string    `json:"body"`
	To            []string  `json:"to,omitempty" jsonschema:"Адреса получателей."`
	Bcc           []string  `json:"bcc,omitempty" jsonschema:"Адреса скрытых получателей."`
	Groups        []int64   `json:"groups,omitempty" jsonschema:"Идентификаторы групп получателей."`
	BccGroups     []int64   `json:"bcc_groups,omitempty" jsonschema:"Идентификаторы групп скрытых получателей."`
	Newsletter    *bool     `json:"newsletter,omitempty" jsonschema:"Добавлять отписку. Значение по умолчанию true."`
	ScheduledAt   time.Time `json:"scheduled_at,omitempty" jsonschema:"Время отправки в RFC 3339. По умолчанию сразу."`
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
	id, err := a.enqueueFromAPI(r.Context(), user.ID, requestID, value)
	if err != nil {
		apiStoreError(w, err)
		return
	}
	w.Header().Set("Location", fmt.Sprintf("/api/v1/campaigns/%d", id))
	apiJSON(w, http.StatusAccepted, map[string]int64{"id": id})
}

func (a *App) enqueueFromAPI(ctx context.Context, owner int64, requestID uuid.UUID, value apiCampaignInput) (int64, error) {
	if value.Gateway == "" {
		var err error
		value.Gateway, err = a.defaultGateway(ctx, owner)
		if err != nil {
			return 0, err
		}
	}
	addresses := a.gatewayAddresses(value.Gateway)
	if value.SenderAddress == "" && len(addresses) > 0 {
		value.SenderAddress = addresses[0]
	}
	if !slices.Contains(addresses, value.SenderAddress) {
		return 0, apiInputError("Укажите разрешённый адрес выбранного шлюза.")
	}
	value.Subject, value.SenderName = strings.TrimSpace(value.Subject), strings.TrimSpace(value.SenderName)
	if value.Subject == "" || !content.ValidHeader(value.Subject, 200) || !content.ValidHeader(value.SenderName, 100) {
		return 0, apiInputError("Укажите тему до 200 символов и имя отправителя до 100 символов в одну строку.")
	}
	body, err := content.Render(value.Format, value.Body)
	if err != nil {
		return 0, apiInputError(err.Error())
	}
	if body.Text == "" && !body.HasImage {
		return 0, apiInputError("Добавьте текст или изображение.")
	}
	input, err := parseAudience(strings.Join(value.To, "\n"), strings.Join(value.Bcc, "\n"), value.Groups, value.BccGroups)
	if err != nil {
		return 0, apiInputError(err.Error())
	}
	if len(value.Groups)+len(value.BccGroups) > 10000 {
		return 0, apiInputError("Слишком много групп.")
	}
	newsletter := value.Newsletter == nil || *value.Newsletter
	if newsletter && a.Mode == "postbox" && a.PublicBaseURL == "" {
		return 0, apiInputError("Для отписки требуется публичный HTTPS-адрес портала.")
	}
	if !value.ScheduledAt.IsZero() && (value.ScheduledAt.Year() < 2000 || value.ScheduledAt.Year() > 9999) {
		return 0, apiInputError("Укажите корректную дату отправки.")
	}
	input.RequestID = requestID
	input.Campaign = store.Campaign{
		SenderAddress: value.SenderAddress, SenderName: value.SenderName, Gateway: value.Gateway, Mode: a.Mode,
		Subject: value.Subject, HTML: body.HTML, Text: body.Text, Newsletter: newsletter, ScheduledAt: value.ScheduledAt,
	}
	input.Images = body.Images
	if err := a.setCampaignFonts(ctx, &input, owner); err != nil {
		return 0, err
	}
	input.SourceFormat, input.SourceBody = value.Format, value.Body
	return a.Store.Enqueue(ctx, owner, input)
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
	if err := a.changeQueueState(r.Context(), user.ID, id, value.State); err != nil {
		apiStoreError(w, err)
		return
	}
	w.Header().Set("Location", "/api/v1/campaigns/"+strconv.FormatInt(id, 10))
	w.WriteHeader(http.StatusNoContent)
}

func (a *App) changeQueueState(ctx context.Context, owner, id int64, state string) error {
	switch state {
	case "active", "paused", "cancelled":
		return a.Store.SetQueueState(ctx, owner, id, state)
	default:
		return apiInputError("Неизвестный статус очереди.")
	}
}
