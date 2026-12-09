package web

import (
	"bytes"
	"context"
	"crypto/cipher"
	"embed"
	"errors"
	"html/template"
	"io/fs"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/DeviJoe/email-multisender/internal/store"
	"github.com/redis/go-redis/v9"
)

//go:embed templates/*.html static/*
var files embed.FS

type App struct {
	Store          store.Store
	Redis          *redis.Client
	Postbox, SMTP  GatewayConfig
	Mode           string
	SecureCookie   bool
	Location       *time.Location
	PublicBaseURL  string
	BatchSize      int
	SendInterval   time.Duration
	BatchPause     time.Duration
	SettingsCipher cipher.AEAD
	SwaggerEnabled bool
	MetricsEnabled bool

	templates *template.Template
	metrics   *appMetrics
}

type draft struct {
	store.MessageDraft
	RequestID, TestRequestID, TestAddress string
	DraftID, TemplateID                   int64
	HistoryID                             int64
}

type page struct {
	Page, Title, Error, Login, Mode string
	SenderAddresses                 []string
	Gateways                        []gatewayOption
	GatewayDetails                  []gatewayDetails
	SavedMessages                   []store.SavedMessage
	Notice                          string
	ResendRequestID                 string
	TestCampaignID                  int64
	Zone                            string
	TrackingEnabled                 bool
	User                            session
	Admin                           adminPage
	Tokens                          tokenPage
	Statistics                      statisticsPage
	OIDCEnabled, LDAPEnabled        bool
	Draft                           draft
	SenderProfiles                  []store.SenderProfile
	SenderProfile                   store.SenderProfile
	Groups                          []store.Group
	Group                           store.Group
	GroupAddresses                  string
	Campaign                        store.CampaignSummary
	Campaigns                       []store.CampaignSummary
	HistoryGroups                   []store.HistoryGroup
	Deliveries                      []store.Delivery
	Status, Search, SavedKind       string
	Archived                        bool
	Images                          []store.Image
	pagination
	GroupPicker    picker[store.Group]
	SenderPicker   picker[store.SenderProfile]
	SelectedGroups []selectedGroup
	SelectedSender store.SenderProfile
}

var labels = map[string]string{
	"queued": "В очереди", "sending": "Отправляется", "retry": "Повтор запланирован",
	"accepted": "Принято Postbox", "delayed": "Доставка задержана",
	"delivered": "Доставлено", "bounced": "Не доставлено", "failed": "Не отправлено", "unknown": "Не подтверждено",
	"excluded": "Исключено", "cancelled": "Отменено",
}

var exclusionLabels = map[string]string{
	store.Unsubscribed: "Отписка", store.Complaint: "Жалоба", store.HardBounce: "Постоянная ошибка доставки",
}

func deliveryLabel(status, state string) string {
	if state == "paused" && (status == "queued" || status == "retry") {
		return "Приостановлено"
	}
	return labels[status]
}

func (a *App) Handler() http.Handler {
	a.templates = template.Must(template.New("base.html").
		Funcs(template.FuncMap{
			"status":           func(value string) string { return labels[value] },
			"when":             func(t time.Time) string { return t.In(a.Location).Format("02.01.2006 15:04") },
			"senderAllowed":    a.senderAllowed,
			"gatewayName":      gatewayName,
			"deliveryStatus":   deliveryLabel,
			"exclusion":        func(value string) string { return exclusionLabels[value] },
			"statisticsLabel":  statisticsLabel,
			"statisticsDevice": statisticsDevice,
			"statisticsRate":   statisticsRate,
		}).ParseFS(files, "templates/*.html"))

	assets, err := fs.Sub(files, "static")
	if err != nil {
		panic(err)
	}
	mux := http.NewServeMux()
	static := http.StripPrefix("/static/", http.FileServerFS(assets))
	mux.Handle("GET /static/", static)
	mux.HandleFunc("GET /static/emoji-data.json", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "public, max-age=86400")
		static.ServeHTTP(w, r)
	})
	mux.HandleFunc("GET /healthz", a.health)
	mux.HandleFunc("GET /login", a.login)
	mux.HandleFunc("POST /login", a.login)
	mux.HandleFunc("GET /auth/oidc/start", a.oidcStart)
	mux.HandleFunc("GET /auth/oidc/callback", a.oidcCallback)
	mux.HandleFunc("POST /logout", a.authenticated(a.logout))
	mux.HandleFunc("GET /{$}", a.authenticated(a.compose))
	mux.HandleFunc("POST /campaigns", a.authenticated(a.enqueue))
	mux.HandleFunc("GET /campaigns", a.authenticated(a.history))
	mux.HandleFunc("GET /campaigns/{id}", a.authenticated(a.campaign))
	mux.HandleFunc("GET /campaigns/{id}/copy", a.authenticated(a.copyCampaign))
	mux.HandleFunc("GET /campaigns/{id}/edit", a.authenticated(a.copyCampaign))
	mux.HandleFunc("POST /campaigns/{id}/history", a.authenticated(a.changeHistory))
	mux.HandleFunc("POST /campaigns/{id}/queue-state", a.authenticated(a.setQueueState))
	mux.HandleFunc("POST /campaigns/{id}/deliveries/{delivery}/correct", a.authenticated(a.correctDelivery))
	mux.HandleFunc("POST /campaigns/{id}/resend", a.authenticated(a.resendDeliveries))
	mux.HandleFunc("GET /campaigns/{id}/report.csv", a.authenticated(a.campaignReport))
	mux.HandleFunc("POST /audience-preview", a.authenticated(a.audiencePreview))
	mux.HandleFunc("GET /saved", a.authenticated(a.savedMessages))
	mux.HandleFunc("GET /saved/{id}", a.authenticated(a.openSavedMessage))
	mux.HandleFunc("POST /saved/{id}/delete", a.authenticated(a.deleteSavedMessage))
	mux.HandleFunc("GET /unsubscribe/{token}", a.unsubscribe)
	mux.HandleFunc("POST /unsubscribe/{token}", a.unsubscribe)
	mux.HandleFunc("GET /campaigns/{id}/preview", a.authenticated(a.historyPreview))
	mux.HandleFunc("POST /preview", a.authenticated(a.preview))
	mux.HandleFunc("POST /editor/convert", a.authenticated(a.convertEditor))
	mux.HandleFunc("POST /editor/import-eml", a.authenticated(a.importEML))
	mux.HandleFunc("GET /fonts", a.authenticated(a.fonts))
	mux.HandleFunc("POST /fonts", a.authenticated(a.uploadFont))
	mux.HandleFunc("GET /fonts/file/{id}", a.requireSession(func(w http.ResponseWriter, r *http.Request, user session) {
		a.serveFont(w, r, user.ID)
	}, true))
	mux.HandleFunc("GET /fonts/public/{id}", func(w http.ResponseWriter, r *http.Request) {
		a.serveFont(w, r, 0)
	})
	mux.HandleFunc("GET /images", a.authenticated(a.images))
	mux.HandleFunc("POST /images", a.authenticated(a.uploadImage))
	mux.HandleFunc("POST /images/{id}/delete", a.authenticated(a.deleteImage))
	mux.HandleFunc("GET /internal/image-auth", a.requireSession(a.imageAuthorization, true))
	mux.HandleFunc("GET /pickers/{kind}", a.authenticated(a.pickList))
	mux.HandleFunc("GET /images/{id}", a.authenticated(a.image))
	mux.HandleFunc("GET /groups", a.authenticated(a.groups))
	mux.HandleFunc("GET /groups/{id}", a.authenticated(a.groups))
	mux.HandleFunc("GET /groups/{id}/export.csv", a.authenticated(a.exportGroup))
	mux.HandleFunc("POST /groups/import-csv", a.authenticated(a.importCSV))
	mux.HandleFunc("POST /groups", a.authenticated(a.saveGroup))
	mux.HandleFunc("POST /groups/{id}", a.authenticated(a.saveGroup))
	mux.HandleFunc("POST /groups/{id}/delete", a.authenticated(a.deleteGroup))
	mux.HandleFunc("GET /senders", a.authenticated(a.senders))
	mux.HandleFunc("GET /senders/export.csv", a.authenticated(a.exportSenders))
	mux.HandleFunc("GET /gateways", a.authenticated(a.gateways))
	mux.HandleFunc("POST /gateways/default", a.authenticated(a.saveDefaultGateway))
	mux.HandleFunc("GET /senders/{id}", a.authenticated(a.senders))
	mux.HandleFunc("POST /senders", a.authenticated(a.saveSender))
	mux.HandleFunc("POST /senders/{id}", a.authenticated(a.saveSender))
	mux.HandleFunc("POST /senders/{id}/delete", a.authenticated(a.deleteSender))
	mux.HandleFunc("GET /queue", a.authenticated(a.queue))
	a.registerAdmin(mux)
	a.registerTokens(mux, "/tokens", false)
	a.registerTokens(mux, "/admin/tokens", true)
	a.registerAPI(mux)
	a.registerMCP(mux)
	a.registerStatistics(mux)
	if a.MetricsEnabled {
		a.metrics = newAppMetrics(a)
	}

	origin := http.NewCrossOriginProtection()
	// The RFC 8058 POST is authenticated by the unguessable recipient token.
	origin.AddInsecureBypassPattern("POST /unsubscribe/{token}")
	protected := origin.Handler(mux)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data: https: http:; object-src 'none'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'")
		if a.SecureCookie {
			w.Header().Set("Strict-Transport-Security", "max-age=31536000")
		}
		ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
		defer cancel()
		request := r.WithContext(ctx)
		if a.metrics != nil {
			a.metrics.observe(protected, w, request)
		} else {
			protected.ServeHTTP(w, request)
		}
	})
}

func (a *App) health(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	if a.Store.DB.Ping(ctx) != nil || a.Redis.Ping(ctx).Err() != nil {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *App) render(w http.ResponseWriter, code int, data page) {
	if data.Page == "login" && a.Store.DB != nil {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		oidc, _ := a.Store.AuthProvider(ctx, "oidc")
		ldap, _ := a.Store.AuthProvider(ctx, "ldap")
		data.OIDCEnabled, data.LDAPEnabled = oidc.Enabled, ldap.Enabled
	}
	data.SenderAddresses = a.allSenderAddresses()
	data.Mode = a.Mode
	gateway := a.gatewayConfig(data.Campaign.Gateway)
	data.TrackingEnabled = a.Mode == "postbox" && gateway.Endpoint != "" && gateway.TrackingEnabled
	data.Zone = a.Location.String()
	var result bytes.Buffer
	if err := a.templates.ExecuteTemplate(&result, "base.html", data); err != nil {
		a.internalError(w, err)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(code)
	_, _ = result.WriteTo(w)
}

func (a *App) internalError(w http.ResponseWriter, err error) {
	slog.Error("web request", "error", err)
	http.Error(w, "Не удалось выполнить запрос. Попробуйте ещё раз.", http.StatusInternalServerError)
}

func (a *App) lookupError(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, store.ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	a.internalError(w, err)
}

func positiveID(value string) (int64, bool) {
	id, err := strconv.ParseInt(value, 10, 64)
	return id, err == nil && id > 0
}
