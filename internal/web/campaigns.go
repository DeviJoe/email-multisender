package web

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/DeviJoe/email-multisender/internal/content"
	"github.com/DeviJoe/email-multisender/internal/store"
	"github.com/google/uuid"
)

func (a *App) compose(w http.ResponseWriter, r *http.Request, user session) {
	if !user.CanWrite {
		http.Redirect(w, r, "/campaigns", http.StatusSeeOther)
		return
	}
	gateway, err := a.defaultGateway(r.Context(), user.ID)
	if err != nil {
		a.lookupError(w, r, err)
		return
	}
	a.showComposer(w, r, http.StatusOK, page{User: user, Draft: draft{MessageDraft: store.MessageDraft{
		Gateway: gateway, SenderName: "VRN CTF", Format: "markdown", Newsletter: true, VisualEditor: true,
	}}})
}

func (a *App) showComposer(w http.ResponseWriter, r *http.Request, code int, data page) {
	var err error
	data.GroupPicker, err = a.loadGroups(r, data.User, store.IDPage{})
	if err != nil {
		a.internalError(w, err)
		return
	}
	data.SenderPicker, err = a.loadSenders(r, data.User, store.IDPage{})
	if err != nil {
		a.internalError(w, err)
		return
	}
	groups, err := a.Store.SelectedGroups(r.Context(), data.User.ID, slices.Concat(data.Draft.Groups, data.Draft.BccGroups))
	if err != nil {
		a.internalError(w, err)
		return
	}
	for _, group := range groups {
		data.SelectedGroups = append(data.SelectedGroups, selectedGroup{Group: group, BlindCopy: slices.Contains(data.Draft.BccGroups, group.ID)})
	}
	if data.Draft.Gateway == "" {
		data.Draft.Gateway = store.GatewayDevijoe
	}
	addresses := a.gatewayAddresses(data.Draft.Gateway)
	data.Gateways = a.gatewayOptions(data.Draft.Gateway)
	if data.Draft.SenderProfileID != 0 {
		profile, err := a.Store.SenderProfile(r.Context(), data.User.ID, data.Draft.SenderProfileID)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			a.internalError(w, err)
			return
		}
		if err == nil && slices.Contains(addresses, profile.Address) {
			data.SelectedSender = profile
		}
	}
	data.Page, data.Title = "compose", "Новая рассылка"
	if data.Draft.HistoryID != 0 {
		data.Title = "Рассылка из истории"
	}
	if data.Draft.RequestID == "" {
		data.Draft.RequestID = uuid.NewString()
	}
	if data.Draft.TestRequestID == "" {
		data.Draft.TestRequestID = uuid.NewString()
	}
	if len(addresses) > 0 && !slices.Contains(addresses, data.Draft.SenderAddress) {
		data.Draft.SenderAddress = addresses[0]
	}
	a.render(w, code, data)
}

type selectedGroup struct {
	store.Group
	BlindCopy bool
}

func selectedGroups(form url.Values) (groups, bccGroups []int64, err error) {
	values := form["groups"]
	if len(values) > 100 {
		return nil, nil, errors.New("Можно указать до 100 групп.")
	}
	seen := make(map[int64]bool, len(values))
	for _, value := range values {
		id, ok := positiveID(value)
		if !ok {
			return groups, bccGroups, store.ErrMissingGroup
		}
		if !seen[id] {
			seen[id] = true
			switch form.Get("group_role_" + strconv.FormatInt(id, 10)) {
			case "", "to":
				groups = append(groups, id)
			case "bcc":
				bccGroups = append(bccGroups, id)
			default:
				return groups, bccGroups, errors.New("Выберите «Кому» или «Скрытая копия» для группы.")
			}
		}
	}
	return groups, bccGroups, nil
}

func parseAudience(to, bcc string, groups, bccGroups []int64) (store.CampaignInput, error) {
	visible, err := content.Addresses(to)
	if err != nil {
		return store.CampaignInput{}, fmt.Errorf("Поле «Кому» — %w", err)
	}
	hidden, err := content.Addresses(bcc)
	if err != nil {
		return store.CampaignInput{}, fmt.Errorf("Поле «Скрытая копия» — %w", err)
	}
	return store.CampaignInput{To: visible, Bcc: hidden, Groups: groups, BccGroups: bccGroups}, nil
}

func (a *App) enqueue(w http.ResponseWriter, r *http.Request, user session) {
	form := r.PostForm
	groups, bccGroups, groupErr := selectedGroups(form)
	draftID, _ := positiveID(form.Get("draft_id"))
	templateID, _ := positiveID(form.Get("template_id"))
	historyID, _ := positiveID(form.Get("history_id"))
	input := draft{
		RequestID: form.Get("request_id"), TestRequestID: form.Get("test_request_id"), TestAddress: form.Get("test_address"),
		DraftID: draftID, TemplateID: templateID, HistoryID: historyID,
		MessageDraft: store.MessageDraft{
			SenderName: strings.TrimSpace(form.Get("sender_name")), SenderAddress: form.Get("sender_address"),
			Gateway: form.Get("gateway"),
			Subject: strings.TrimSpace(form.Get("subject")), To: form.Get("to"), Bcc: form.Get("bcc"),
			Format: form.Get("format"), Body: form.Get("body"), Groups: groups, BccGroups: bccGroups,
			Newsletter: form.Get("newsletter") == "on", Schedule: form.Get("schedule"),
			Templated: form.Get("templated") == "on", Variables: form.Get("variables"),
			VisualEditor: form.Get("visual_editor") == "on",
		},
	}
	invalid := func(message string) {
		a.showComposer(w, r, http.StatusUnprocessableEntity, page{User: user, Draft: input, Error: message})
	}
	intent := form.Get("intent")
	switch intent {
	case "", "test", "save_draft", "save_template":
	default:
		http.Error(w, "Неизвестное действие.", http.StatusBadRequest)
		return
	}
	if groupErr != nil && intent != "test" && intent != "save_template" {
		invalid(groupErr.Error())
		return
	}
	if input.Gateway == "" {
		input.Gateway = store.GatewayDevijoe
	}
	addresses := a.gatewayAddresses(input.Gateway)
	if len(addresses) == 0 {
		invalid("Для выбранного шлюза не настроен разрешённый адрес отправителя.")
		return
	}
	if value := form.Get("sender_profile"); value != "" {
		id, ok := positiveID(value)
		if !ok {
			invalid("Выберите отправителя из списка.")
			return
		}
		profile, err := a.Store.SenderProfile(r.Context(), user.ID, id)
		if errors.Is(err, store.ErrNotFound) || (err == nil && !slices.Contains(addresses, profile.Address)) {
			invalid("Этот отправитель недоступен. Выберите другого отправителя.")
			return
		}
		if err != nil {
			a.internalError(w, err)
			return
		}
		input.SenderProfileID, input.SenderName, input.SenderAddress = profile.ID, profile.Name, profile.Address
	}
	if input.SenderAddress == "" {
		input.SenderAddress = addresses[0]
	}
	if !slices.Contains(addresses, input.SenderAddress) {
		invalid("Выберите адрес отправителя для этого шлюза.")
		return
	}
	if !content.ValidHeader(input.SenderName, 100) {
		invalid("Имя отправителя должно занимать одну строку и содержать до 100 символов.")
		return
	}
	if len(input.Body) > content.MaxBody || !utf8.ValidString(input.Body) || strings.ContainsRune(input.Body, 0) {
		invalid("Текст письма должен быть в UTF-8 и не больше 256 КиБ.")
		return
	}
	if input.Format != "html" && input.Format != "markdown" {
		invalid("Выберите Markdown или HTML.")
		return
	}
	if len(input.Variables) > content.MaxVariables {
		invalid("Переменные должны занимать до 32 КиБ.")
		return
	}
	saving := intent == "save_draft" || intent == "save_template"
	subject, source := input.Subject, input.Body
	if input.Templated {
		var err error
		subject, source, err = content.Expand(input.Format, input.Subject, input.Body, input.Variables, saving)
		if err != nil {
			invalid(err.Error())
			return
		}
	} else if !content.ValidHeader(subject, 200) {
		invalid("Тема должна занимать одну строку и содержать до 200 символов.")
		return
	}
	if saving {
		a.saveMessage(w, r, user, input, intent)
		return
	}
	subject = strings.TrimSpace(subject)
	if subject == "" || !content.ValidHeader(subject, 200) {
		invalid("Введите тему в одну строку длиной до 200 символов после подстановки переменных.")
		return
	}
	body, err := content.Render(input.Format, source)
	if err != nil {
		invalid(err.Error())
		return
	}
	if body.Text == "" && !body.HasImage {
		invalid("Добавьте текст или изображение.")
		return
	}

	var campaignInput store.CampaignInput
	var scheduledAt time.Time
	isTest := intent == "test"
	newsletter := input.Newsletter
	var key string
	if isTest {
		testAddress, err := content.Addresses(input.TestAddress)
		if err != nil || len(testAddress) != 1 {
			invalid("Укажите один адрес для тестового письма.")
			return
		}
		campaignInput.To = testAddress
		key = input.TestRequestID
		if a.PublicBaseURL == "" && a.Mode == "postbox" {
			newsletter = false
		}
	} else {
		campaignInput, err = parseAudience(input.To, input.Bcc, input.Groups, input.BccGroups)
		if err != nil {
			invalid(err.Error())
			return
		}
		if input.Schedule != "" {
			scheduledAt, err = time.ParseInLocation("2006-01-02T15:04", input.Schedule, a.Location)
			if err != nil || scheduledAt.Before(time.Now()) {
				invalid("Укажите время отправки в будущем.")
				return
			}
		}
		key = input.RequestID
	}
	if newsletter && a.Mode == "postbox" && a.PublicBaseURL == "" {
		invalid("Для отписки в письмах укажите публичный HTTPS-адрес портала в PUBLIC_BASE_URL.")
		return
	}
	campaignInput.RequestID, err = uuid.Parse(key)
	if err != nil || campaignInput.RequestID == uuid.Nil {
		if isTest {
			input.TestRequestID = ""
		} else {
			input.RequestID = ""
		}
		invalid("Обновлён ключ рассылки. Повторите отправку формы.")
		return
	}
	campaignInput.Campaign = store.Campaign{
		SenderAddress: input.SenderAddress, SenderName: input.SenderName, Gateway: input.Gateway, Mode: a.Mode,
		Subject: subject, HTML: body.HTML, Text: body.Text, Newsletter: newsletter,
		TestMessage: isTest, ScheduledAt: scheduledAt,
	}
	campaignInput.Images = body.Images
	if err := a.setCampaignFonts(r.Context(), &campaignInput, user.ID); err != nil {
		if errors.Is(err, store.ErrMissingFont) {
			invalid(err.Error())
		} else {
			a.internalError(w, err)
		}
		return
	}
	campaignInput.SourceFormat, campaignInput.SourceBody = input.Format, input.Body
	if input.Templated {
		campaignInput.SourceTemplate = &store.TemplateSource{Subject: input.Subject, Variables: input.Variables}
	}
	id, err := a.Store.Enqueue(r.Context(), user.ID, campaignInput)
	switch {
	case errors.Is(err, store.ErrInvalidRecipients), errors.Is(err, store.ErrMissingGroup), errors.Is(err, store.ErrMissingImage), errors.Is(err, store.ErrMissingFont):
		invalid(err.Error())
	case err != nil:
		a.internalError(w, err)
	case isTest:
		input.TestRequestID = ""
		a.showComposer(w, r, http.StatusOK, page{User: user, Draft: input, TestCampaignID: id})
	default:
		http.Redirect(w, r, fmt.Sprintf("/campaigns/%d", id), http.StatusSeeOther)
	}
}

func (a *App) history(w http.ResponseWriter, r *http.Request, user session) {
	query := r.URL.Query()
	archived := query.Get("archive") == "1"
	cursor := pageCursor(r)
	if cursor.Cursor == 0 {
		cursor.Cursor, _ = positiveID(query.Get("before"))
	}
	title, params := "История рассылок", url.Values{}
	if archived {
		title = "Архив рассылок"
		params.Set("archive", "1")
	}
	data := page{Page: "history", Title: title, User: user, Archived: archived}
	if related := query.Get("related"); related != "" {
		id, ok := positiveID(related)
		if !ok {
			http.NotFound(w, r)
			return
		}
		campaign, err := a.Store.Campaign(r.Context(), user.ID, id)
		if err != nil {
			a.lookupError(w, r, err)
			return
		}
		if campaign.Archived != archived {
			http.NotFound(w, r)
			return
		}
		runs, err := a.Store.HistoryRelated(r.Context(), user.ID, cursor, archived, id)
		if err != nil {
			a.internalError(w, err)
			return
		}
		params.Set("related", related)
		data.Campaign = campaign
		data.Campaigns = listPage(runs, cursor, &data.pagination, "/campaigns", params, func(item store.CampaignSummary) int64 { return item.ID })
	} else {
		groups, err := a.Store.HistoryGroups(r.Context(), user.ID, cursor, archived)
		if err != nil {
			a.internalError(w, err)
			return
		}
		data.HistoryGroups = listPage(groups, cursor, &data.pagination, "/campaigns", params, func(item store.HistoryGroup) int64 { return item.LatestID })
	}
	a.render(w, http.StatusOK, data)
}

func (a *App) campaign(w http.ResponseWriter, r *http.Request, user session) {
	id, ok := positiveID(r.PathValue("id"))
	if !ok {
		http.NotFound(w, r)
		return
	}
	item, err := a.Store.Campaign(r.Context(), user.ID, id)
	if err != nil {
		a.lookupError(w, r, err)
		return
	}
	data := page{Page: "campaign", Title: item.Subject, User: user, Campaign: item}
	switch r.URL.Query().Get("correction") {
	case "queued":
		data.Notice = "Адрес исправлен. Письмо поставлено в очередь."
	case "paused":
		data.Notice = "Адрес исправлен. Письмо ждёт возобновления рассылки."
	}
	if data.Notice != "" && r.URL.Query().Get("restored") == "1" {
		data.Notice += " Рассылка восстановлена из архива."
	}
	if item.Resend && r.URL.Query().Has("resent") {
		query := r.URL.Query()
		count := func(key string) int {
			value, _ := strconv.Atoi(query.Get(key))
			return min(max(0, value), store.MaxResendRecipients)
		}
		result := store.ResendResult{
			Queued: count("resent"), Unsubscribed: count("unsubscribed"), Complaints: count("complaints"),
			HardBounces: count("hard_bounces"),
		}
		result.Unavailable = max(0, count("skipped")-result.Skipped())
		data.Notice = resendFeedback(result)
	}
	if user.CanWrite {
		data.ResendRequestID = uuid.NewString()
	}
	a.showDeliveries(w, r, data, id)
}

func (a *App) queue(w http.ResponseWriter, r *http.Request, user session) {
	a.showDeliveries(w, r, page{Page: "queue", Title: "Очередь отправки", User: user}, 0)
}

func (a *App) showDeliveries(w http.ResponseWriter, r *http.Request, data page, id int64) {
	query := r.URL.Query()
	data.Status = query.Get("status")
	if _, ok := labels[data.Status]; !ok || (id == 0 && data.Status != "queued" && data.Status != "sending" && data.Status != "retry") {
		data.Status = ""
	}
	data.Search = fmt.Sprintf("%.254s", strings.TrimSpace(query.Get("address")))
	cursor := store.DeliveryPage{IDPage: pageCursor(r)}
	if cursor.Cursor == 0 {
		cursor.Cursor, _ = positiveID(query.Get("after"))
	}
	if cursor.Cursor > 0 && id == 0 {
		var err error
		cursor.Ready, err = time.Parse(time.RFC3339Nano, query.Get("after_ready"))
		if err != nil {
			cursor = store.DeliveryPage{}
		}
	}
	deliveries, err := a.Store.Deliveries(r.Context(), data.User.ID, id, cursor, data.Status, strings.ToLower(data.Search))
	if err != nil {
		a.internalError(w, err)
		return
	}
	params := url.Values{}
	if data.Status != "" {
		params.Set("status", data.Status)
	}
	if data.Search != "" {
		params.Set("address", data.Search)
	}
	data.Deliveries = cursorPage(deliveries, cursor.IDPage, &data.pagination, r.URL.Path, params, func(item store.Delivery, values url.Values) {
		values.Set("cursor", strconv.FormatInt(item.ID, 10))
		if id == 0 {
			values.Set("after_ready", item.ReadyAt.Format(time.RFC3339Nano))
		}
	})
	a.render(w, http.StatusOK, data)
}
