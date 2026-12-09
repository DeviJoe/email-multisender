package web

import (
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/DeviJoe/email-multisender/internal/store"
)

var statisticsKinds = []statisticKind{
	{"accepted", "Принято Postbox", "#3567c5"},
	{"delivered", "Доставлено", "#0b8775"},
	{"delayed", "Задержано", "#ad6819"},
	{"bounced", "Возвраты", "#c2554e"},
	{"failed", "Ошибки рендеринга", "#8657b0"},
	{"open", "Открытия", "#3265c1"},
	{"click", "Переходы", "#098475"},
	{"unsubscribe", "Отписки", "#ad6819"},
	{"complaint", "Жалобы", "#c2554e"},
}

var statisticsDevices = map[string]string{
	"mobile": "Телефон", "tablet": "Планшет", "desktop": "Компьютер",
	"proxy": "Прокси или сканер", "unknown": "Не определено",
}

type statisticKind struct{ Key, Label, Color string }

func statisticsLabel(key string) string {
	for _, kind := range statisticsKinds {
		if kind.Key == key {
			return kind.Label
		}
	}
	return key
}

func statisticsDevice(key string) string {
	if label := statisticsDevices[key]; label != "" {
		return label
	}
	return "Не определено"
}

func statisticsRate(number, base int) string {
	if base == 0 {
		return "—"
	}
	return strings.ReplaceAll(fmt.Sprintf("%.1f%%", 100*float64(number)/float64(base)), ".", ",")
}

type statisticsMetric struct {
	Label, Note string
	Value       int
}

type statisticsPlot struct {
	Title  string
	Series []statisticKind
	Days   []statisticsPlotDay
}

type statisticsPlotDay struct {
	Date   string
	Counts []int
}

type statisticsPage struct {
	Summary                store.StatisticsSummary
	Campaign               store.CampaignSummary
	Campaigns              []store.CampaignStatistics
	Links                  []store.StatisticsLink
	Events                 []store.StatisticsEvent
	Devices                []store.StatisticsBreakdown
	Metrics, Statuses      []statisticsMetric
	Plots                  []statisticsPlot
	Kinds                  []statisticKind
	From, To, Gateway, Tab string
	Kind, Path, Export     string
}

func (a *App) registerStatistics(mux *http.ServeMux) {
	mux.HandleFunc("GET /statistics", a.authenticated(a.statistics))
	mux.HandleFunc("GET /statistics/{id}", a.authenticated(a.statistics))
	mux.HandleFunc("GET /statistics/{id}/events.csv", a.authenticated(a.statisticsCSV))
}

func (a *App) statisticsFilter(r *http.Request, user session, id int64) (store.StatisticsFilter, url.Values, string) {
	now := time.Now().In(a.Location)
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, a.Location)
	from, to := today.AddDate(0, 0, -29), today
	query := r.URL.Query()
	if query.Has("from") || query.Has("to") {
		first, firstErr := time.ParseInLocation(time.DateOnly, query.Get("from"), a.Location)
		last, lastErr := time.ParseInLocation(time.DateOnly, query.Get("to"), a.Location)
		if firstErr != nil || lastErr != nil || first.After(last) || last.After(first.AddDate(0, 0, 89)) || last.After(today) {
			return store.StatisticsFilter{}, nil, "Выберите прошедший период до 90 дней включительно."
		}
		from, to = first, last
	}
	filter := store.StatisticsFilter{Owner: user.ID, Campaign: id, From: from, Until: to.AddDate(0, 0, 1)}
	params := url.Values{"from": {from.Format(time.DateOnly)}, "to": {to.Format(time.DateOnly)}}
	if gateway := query.Get("gateway"); id == 0 && (gateway == store.GatewayDevijoe || gateway == store.GatewayKotz1k) {
		filter.Gateway = gateway
		params.Set("gateway", gateway)
	}
	return filter, params, ""
}

func (a *App) statisticsCampaign(w http.ResponseWriter, r *http.Request, user session, id int64) (store.CampaignSummary, bool) {
	campaign, err := a.Store.Campaign(r.Context(), user.ID, id)
	if err != nil {
		a.lookupError(w, r, err)
		return store.CampaignSummary{}, false
	}
	if campaign.Mode != "postbox" || campaign.TestMessage {
		http.NotFound(w, r)
		return store.CampaignSummary{}, false
	}
	return campaign, true
}

func (a *App) statistics(w http.ResponseWriter, r *http.Request, user session) {
	var id int64
	ctx := r.Context()
	data := page{Page: "statistics", Title: "Статистика", User: user}
	view := statisticsPage{Path: "/statistics"}
	if raw := r.PathValue("id"); raw != "" {
		var ok bool
		id, ok = positiveID(raw)
		if !ok {
			http.NotFound(w, r)
			return
		}
		view.Campaign, ok = a.statisticsCampaign(w, r, user, id)
		if !ok {
			return
		}
		view.Path = fmt.Sprintf("/statistics/%d", id)
	}
	filter, params, problem := a.statisticsFilter(r, user, id)
	if problem != "" {
		now := time.Now().In(a.Location)
		view.From, view.To = now.AddDate(0, 0, -29).Format(time.DateOnly), now.Format(time.DateOnly)
		data.Error, data.Statistics = problem, view
		a.render(w, http.StatusUnprocessableEntity, data)
		return
	}
	view.From, view.To, view.Gateway = params.Get("from"), params.Get("to"), filter.Gateway
	var err error
	view.Summary, err = a.Store.StatisticsSummary(ctx, filter)
	if err != nil {
		a.internalError(w, err)
		return
	}
	reactions := view.Summary.Reactions
	view.Kinds = append(view.Kinds, statisticsKinds[:5]...)
	for i, count := range []int{reactions.OpenEvents, reactions.ClickEvents, reactions.OptOuts, reactions.Spam} {
		if count > 0 {
			view.Kinds = append(view.Kinds, statisticsKinds[i+5])
		}
	}
	view.Tab = "events"
	if id != 0 && reactions.LinkedClicks > 0 && r.URL.Query().Get("tab") == "links" {
		view.Tab = "links"
		params.Set("tab", "links")
	} else if id != 0 {
		for _, kind := range view.Kinds {
			if kind.Key == r.URL.Query().Get("kind") {
				view.Kind = kind.Key
				params.Set("kind", view.Kind)
				break
			}
		}
	}
	view.Metrics, view.Statuses = statisticsMetrics(view.Summary)
	days, err := a.Store.StatisticsTimeline(ctx, filter, a.Location.String())
	if err != nil {
		a.internalError(w, err)
		return
	}
	for _, plot := range []statisticsPlot{
		buildStatisticsPlot("Доставка по дням", filter, statisticsKinds[:5], days),
		buildStatisticsPlot("Реакции по дням", filter, statisticsKinds[5:], days),
	} {
		if len(plot.Series) > 0 {
			view.Plots = append(view.Plots, plot)
		}
	}
	cursor := pageCursor(r)
	switch {
	case id == 0:
		view.Campaigns, err = a.Store.StatisticsCampaigns(ctx, filter, cursor)
		if err == nil {
			view.Campaigns = listPage(view.Campaigns, cursor, &data.pagination, view.Path, params, func(item store.CampaignStatistics) int64 { return item.ID })
		}
	case view.Tab == "links":
		var number int
		number, _ = strconv.Atoi(r.URL.Query().Get("link_page"))
		number = min(max(number, 1), 1_000_000)
		view.Links, err = a.Store.StatisticsLinks(ctx, user.ID, id, (number-1)*store.PageSize)
		if err == nil {
			if number > 1 {
				data.pagination.First = view.Path + "?" + params.Encode()
				params.Set("link_page", strconv.Itoa(number-1))
				data.pagination.Previous = view.Path + "?" + params.Encode()
			}
			if len(view.Links) > store.PageSize {
				view.Links = view.Links[:store.PageSize]
				params.Set("link_page", strconv.Itoa(number+1))
				data.pagination.Next = view.Path + "?" + params.Encode()
			}
		}
	default:
		view.Events, err = a.Store.StatisticsEvents(ctx, user.ID, id, view.Kind, cursor)
		if err == nil {
			view.Events = listPage(view.Events, cursor, &data.pagination, view.Path, params, func(item store.StatisticsEvent) int64 { return item.ID })
		}
		if len(view.Events) > 0 {
			view.Export = view.Path + "/events.csv?" + url.Values{"kind": {view.Kind}}.Encode()
		}
	}
	if err == nil && id != 0 && (reactions.OpenEvents > 0 || reactions.ClickEvents > 0) {
		view.Devices, err = a.Store.StatisticsDevices(ctx, filter)
	}
	if err != nil {
		a.internalError(w, err)
		return
	}
	data.Statistics = view
	a.render(w, http.StatusOK, data)
}

func buildStatisticsPlot(title string, filter store.StatisticsFilter, series []statisticKind, events []store.StatisticsDay) statisticsPlot {
	plot := statisticsPlot{Title: title}
	counts := make(map[string]map[string]int)
	observed := make(map[string]bool)
	for _, event := range events {
		if counts[event.Date] == nil {
			counts[event.Date] = make(map[string]int)
		}
		counts[event.Date][event.Kind] = event.Count
		observed[event.Kind] = true
	}
	for _, kind := range series {
		if observed[kind.Key] {
			plot.Series = append(plot.Series, kind)
		}
	}
	if len(plot.Series) == 0 {
		return plot
	}
	for day := filter.From; day.Before(filter.Until); day = day.AddDate(0, 0, 1) {
		row := statisticsPlotDay{Date: day.Format("02.01"), Counts: make([]int, len(plot.Series))}
		for i, kind := range plot.Series {
			row.Counts[i] = counts[day.Format(time.DateOnly)][kind.Key]
		}
		plot.Days = append(plot.Days, row)
	}
	return plot
}

func statisticsMetrics(s store.StatisticsSummary) ([]statisticsMetric, []statisticsMetric) {
	metrics := []statisticsMetric{
		{"Принято Postbox", fmt.Sprintf("из %d адресатов", s.Total), s.Sent},
		{"Доставлено", statisticsRate(s.Delivered, s.Sent) + " от принятых", s.Delivered},
		{"Возвраты", statisticsRate(s.Bounced, s.Sent) + " от принятых", s.Bounced},
	}
	for _, metric := range []statisticsMetric{
		{"Уникальные открытия", fmt.Sprintf("%s от доставленных · всего %d", statisticsRate(s.Opened, s.Delivered), s.OpenEvents), s.Opened},
		{"Уникальные переходы", fmt.Sprintf("CTR %s · всего %d", statisticsRate(s.Clicked, s.Delivered), s.ClickEvents), s.Clicked},
		{"Отписки", statisticsRate(s.OptOuts, s.Delivered) + " от доставленных", s.OptOuts},
		{"Жалобы на спам", statisticsRate(s.Spam, s.Delivered) + " от доставленных", s.Spam},
	} {
		if metric.Value > 0 {
			metrics = append(metrics, metric)
		}
	}
	statuses := []statisticsMetric{
		{Label: "В работе", Value: s.Pending}, {Label: "Принято, ждём доставку", Value: s.Sent - s.Delivered - s.Delayed - s.Bounced},
		{Label: "Задержано", Value: s.Delayed}, {Label: "Не отправлено", Value: s.Failed},
		{Label: "Не подтверждено", Value: s.Unknown}, {Label: "Отменено", Value: s.Cancelled},
		{Label: "Исключено до отправки", Value: s.Excluded},
		{Label: "Исключено по отписке", Value: s.Unsubscribed},
		{Label: "Исключено по жалобе", Value: s.Complaints},
		{Label: "Исключено по постоянной ошибке", Value: s.HardBounces},
	}
	return metrics, statuses
}

func (a *App) statisticsCSV(w http.ResponseWriter, r *http.Request, user session) {
	id, ok := positiveID(r.PathValue("id"))
	if !ok {
		http.NotFound(w, r)
		return
	}
	if _, ok := a.statisticsCampaign(w, r, user, id); !ok {
		return
	}
	kind := r.URL.Query().Get("kind")
	if kind != "" && statisticsLabel(kind) == kind {
		http.Error(w, "Неизвестный тип события.", http.StatusBadRequest)
		return
	}
	writer := downloadCSV(w, fmt.Sprintf("campaign-%d-events.csv", id))
	_ = writer.Write([]string{"Время", "Событие", "Адрес", "Ссылка", "Устройство", "Подробности"})
	err := a.Store.ExportStatisticsEvents(r.Context(), user.ID, id, kind, func(event store.StatisticsEvent) error {
		device := ""
		if event.Device != "" {
			device = statisticsDevice(event.Device)
		}
		return writer.Write([]string{
			event.At.In(a.Location).Format(time.RFC3339), statisticsLabel(event.Kind),
			csvText(event.Address), csvText(event.Link), device, csvText(event.Detail),
		})
	})
	writer.Flush()
	if err != nil || writer.Error() != nil {
		slog.Error("statistics csv", "campaign", id, "query_error", err, "write_error", writer.Error())
	}
}
