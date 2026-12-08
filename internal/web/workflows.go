package web

import (
	"encoding/json"
	"errors"
	"fmt"
	"github.com/DeviJoe/email-multisender/internal/content"
	"net/http"
	"net/url"
	"time"

	"github.com/DeviJoe/email-multisender/internal/store"
	"github.com/google/uuid"
)

func (a *App) audiencePreview(w http.ResponseWriter, r *http.Request, user session) {
	groups, bccGroups, err := selectedGroups(r.PostForm)
	if err != nil {
		http.Error(w, err.Error(), http.StatusUnprocessableEntity)
		return
	}
	input, err := parseAudience(r.PostForm.Get("to"), r.PostForm.Get("bcc"), groups, bccGroups)
	if err != nil {
		http.Error(w, err.Error(), http.StatusUnprocessableEntity)
		return
	}
	audience, err := a.Store.Audience(r.Context(), user.ID, input)
	switch {
	case errors.Is(err, store.ErrInvalidRecipients), errors.Is(err, store.ErrMissingGroup):
		http.Error(w, err.Error(), http.StatusUnprocessableEntity)
		return
	case err != nil:
		a.internalError(w, err)
		return
	}
	label := ""
	batches := 0
	size := max(1, a.BatchSize)
	if audience.Eligible() > 0 {
		intervals := audience.Eligible() - 1
		pauses := intervals / size
		batches = pauses + 1
		// The worker checks for new jobs every 250ms.
		round := func(d time.Duration) time.Duration {
			const tick = 250 * time.Millisecond
			return (d + tick - 1) / tick * tick
		}
		duration := time.Duration(intervals-pauses)*round(a.SendInterval) +
			time.Duration(pauses)*round(max(a.SendInterval, a.BatchPause))
		minutes := int((duration + time.Minute - 1) / time.Minute)
		switch {
		case minutes <= 1:
			label = "до 1 мин"
		case minutes < 60:
			label = fmt.Sprintf("≈ %d мин", minutes)
		default:
			label = fmt.Sprintf("≈ %d ч %d мин", minutes/60, minutes%60)
		}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(struct {
		Total, Eligible, Unsubscribed, Complaints, HardBounces int
		Batches, BatchSize                                     int
		Duration                                               string
	}{audience.Total, audience.Eligible(), audience.Unsubscribed, audience.Complaints, audience.HardBounces, batches, size, label})
}

func (a *App) setQueueState(w http.ResponseWriter, r *http.Request, user session) {
	id, ok := positiveID(r.PathValue("id"))
	if !ok {
		http.NotFound(w, r)
		return
	}
	next := r.PostForm.Get("state")
	switch next {
	case "paused", "active", "cancelled":
	default:
		http.Error(w, "Неизвестное действие.", http.StatusBadRequest)
		return
	}
	if err := a.Store.SetQueueState(r.Context(), user.ID, id, next); err != nil {
		a.lookupError(w, r, err)
		return
	}
	http.Redirect(w, r, fmt.Sprintf("/campaigns/%d", id), http.StatusSeeOther)
}

func (a *App) savedMessages(w http.ResponseWriter, r *http.Request, user session) {
	kind := r.URL.Query().Get("kind")
	if kind != "draft" && kind != "template" {
		kind = ""
	}
	cursor := pageCursor(r)
	items, err := a.Store.SavedMessages(r.Context(), user.ID, cursor, kind)
	if err != nil {
		a.internalError(w, err)
		return
	}
	data := page{Page: "saved", Title: "Черновики и шаблоны", User: user, SavedKind: kind}
	params := url.Values{}
	if kind != "" {
		params.Set("kind", kind)
	}
	data.SavedMessages = listPage(items, cursor, &data.pagination, "/saved", params, func(item store.SavedMessage) int64 { return item.ID })
	a.render(w, http.StatusOK, data)
}

func (a *App) openSavedMessage(w http.ResponseWriter, r *http.Request, user session) {
	id, ok := positiveID(r.PathValue("id"))
	if !ok {
		http.NotFound(w, r)
		return
	}
	item, err := a.Store.SavedMessage(r.Context(), user.ID, id)
	if err != nil {
		a.lookupError(w, r, err)
		return
	}
	data := page{User: user, Draft: draft{MessageDraft: item.Content}}
	if item.Kind == "draft" {
		data.Draft.DraftID = id
	} else if r.URL.Query().Get("use") == "" {
		data.Draft.TemplateID = id
	}
	if r.URL.Query().Get("saved") != "" {
		data.Notice = "Письмо сохранено."
	}
	a.showComposer(w, r, http.StatusOK, data)
}

func (a *App) saveMessage(w http.ResponseWriter, r *http.Request, user session, input draft, intent string) {
	id, kind := input.DraftID, "draft"
	editable := input.MessageDraft
	if intent == "save_template" {
		id, kind = input.TemplateID, "template"
		editable.To, editable.Bcc, editable.Schedule = "", "", ""
		editable.Groups, editable.BccGroups = nil, nil
	}
	title := fmt.Sprintf("%.200s", editable.Subject)
	if title == "" {
		title = "Без темы"
	}
	images := content.ImageReferences(editable.Body, editable.Variables)
	if len(images) > 50 {
		a.showComposer(w, r, http.StatusUnprocessableEntity, page{User: user, Draft: input, Error: "В черновике или шаблоне может быть до 50 ссылок на изображения."})
		return
	}
	saved, err := a.Store.SaveMessage(r.Context(), user.ID, store.SavedMessage{ID: id, Kind: kind, Title: title, Content: editable}, images)
	if errors.Is(err, store.ErrMissingImage) {
		a.showComposer(w, r, http.StatusUnprocessableEntity, page{User: user, Draft: input, Error: err.Error()})
		return
	}
	if err != nil {
		a.lookupError(w, r, err)
		return
	}
	if kind == "template" {
		// Keep the current recipients and schedule in the editor when saving a reusable template.
		input.TemplateID = saved
		a.showComposer(w, r, http.StatusOK, page{User: user, Draft: input, Notice: "Шаблон сохранён."})
		return
	}
	http.Redirect(w, r, fmt.Sprintf("/saved/%d?saved=1", saved), http.StatusSeeOther)
}

func (a *App) deleteSavedMessage(w http.ResponseWriter, r *http.Request, user session) {
	id, ok := positiveID(r.PathValue("id"))
	if !ok {
		http.NotFound(w, r)
		return
	}
	if err := a.Store.DeleteMessage(r.Context(), user.ID, id); err != nil {
		a.lookupError(w, r, err)
		return
	}
	http.Redirect(w, r, "/saved", http.StatusSeeOther)
}

func (a *App) copyCampaign(w http.ResponseWriter, r *http.Request, user session) {
	id, ok := positiveID(r.PathValue("id"))
	if !ok {
		http.NotFound(w, r)
		return
	}
	input, err := a.Store.CopyCampaign(r.Context(), user.ID, id)
	if err != nil {
		a.lookupError(w, r, err)
		return
	}
	a.showComposer(w, r, http.StatusOK, page{User: user, Draft: draft{MessageDraft: input, HistoryID: id}})
}

func (a *App) changeHistory(w http.ResponseWriter, r *http.Request, user session) {
	id, ok := positiveID(r.PathValue("id"))
	if !ok {
		http.NotFound(w, r)
		return
	}
	action := r.PostForm.Get("action")
	switch action {
	case "archive", "restore", "delete":
	default:
		http.Error(w, "Неизвестное действие.", http.StatusBadRequest)
		return
	}
	err := a.Store.ChangeCampaignHistory(r.Context(), user.ID, id, action)
	switch {
	case errors.Is(err, store.ErrCampaignPending):
		http.Error(w, err.Error(), http.StatusConflict)
	case err != nil:
		a.lookupError(w, r, err)
	case action == "archive" || (action == "delete" && r.PostForm.Get("archive") == "1"):
		http.Redirect(w, r, "/campaigns?archive=1", http.StatusSeeOther)
	default:
		http.Redirect(w, r, "/campaigns", http.StatusSeeOther)
	}
}

func (a *App) unsubscribe(w http.ResponseWriter, r *http.Request) {
	token, err := uuid.Parse(r.PathValue("token"))
	if err != nil || token == uuid.Nil {
		http.NotFound(w, r)
		return
	}
	if r.Method == http.MethodGet {
		exists, err := a.Store.HasUnsubscribe(r.Context(), token)
		if err != nil {
			a.internalError(w, err)
		} else if !exists {
			http.NotFound(w, r)
		} else {
			a.render(w, http.StatusOK, page{Page: "unsubscribe", Title: "Отписка от рассылки"})
		}
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	if err := r.ParseMultipartForm(4096); err != nil && !errors.Is(err, http.ErrNotMultipart) {
		http.Error(w, "Некорректный запрос.", http.StatusBadRequest)
		return
	}
	if r.PostForm.Get("List-Unsubscribe") != "One-Click" {
		http.Error(w, "Некорректный запрос.", http.StatusBadRequest)
		return
	}
	if err := a.Store.Unsubscribe(r.Context(), token); err != nil {
		a.lookupError(w, r, err)
		return
	}
	a.render(w, http.StatusOK, page{Page: "unsubscribe_done", Title: "Вы отписались"})
}
