package web

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/DeviJoe/email-multisender/internal/content"
	"github.com/DeviJoe/email-multisender/internal/store"
	"github.com/jackc/pgx/v5/pgconn"
	"golang.org/x/crypto/bcrypt"
)

var roleNamePattern = regexp.MustCompile(`^[a-z][a-z0-9-]{1,39}$`)

func (a *App) registerAdmin(mux *http.ServeMux) {
	mux.HandleFunc("GET /admin", a.administrator(a.adminHome))
	mux.HandleFunc("GET /admin/{section}", a.administrator(a.adminView))
	mux.HandleFunc("POST /admin/users", a.administrator(a.adminSaveUser))
	mux.HandleFunc("POST /admin/users/{id}", a.administrator(a.adminSaveUser))
	mux.HandleFunc("POST /admin/roles", a.administrator(a.adminSaveRole))
	mux.HandleFunc("POST /admin/tokens", a.administrator(a.adminIssueToken))
	mux.HandleFunc("POST /admin/tokens/{id}/revoke", a.administrator(a.adminRevokeToken))
	mux.HandleFunc("POST /admin/auth/{provider}", a.administrator(a.saveAuthSettings))
	mux.HandleFunc("POST /admin/monitoring/swagger", a.administrator(a.saveSwagger))
	mux.HandleFunc("GET /admin/metrics", a.administrator(a.adminMetrics))
	a.registerSwagger(mux)
}

type adminPage struct {
	Section    string
	Users      []store.AccountAccess
	Roles      []store.AccountRole
	Tokens     []store.APIToken
	Token      string
	TokenOwner string
	OIDC       providerForm
	LDAP       providerForm
	CanEncrypt bool
	Swagger    bool
	Metrics    bool
}

func (a *App) administrator(next signedHandler) http.HandlerFunc {
	return a.authenticated(func(w http.ResponseWriter, r *http.Request, user session) {
		if !user.Admin {
			http.Error(w, "Админ-панель доступна администраторам.", http.StatusForbidden)
			return
		}
		next(w, r, user)
	})
}

func (a *App) adminHome(w http.ResponseWriter, r *http.Request, _ session) {
	http.Redirect(w, r, "/admin/users", http.StatusSeeOther)
}

func (a *App) adminView(w http.ResponseWriter, r *http.Request, user session) {
	a.showAdmin(w, r, user, r.PathValue("section"), "", "", http.StatusOK)
}

func (a *App) showAdmin(w http.ResponseWriter, r *http.Request, user session, section, rawToken, problem string, status int) {
	data := page{Page: "admin", User: user, Error: problem, Admin: adminPage{
		Section: section, Token: rawToken, TokenOwner: r.URL.Query().Get("owner"),
		CanEncrypt: a.SettingsCipher != nil, Swagger: a.SwaggerEnabled, Metrics: a.MetricsEnabled,
	}}
	if r.URL.Query().Get("saved") == "1" {
		data.Notice = "Изменения сохранены."
	}
	var err error
	switch section {
	case "users":
		data.Title = "Пользователи"
		cursor := pageCursor(r)
		var entries []store.AccountAccess
		entries, err = a.Store.Users(r.Context(), cursor)
		if err == nil {
			data.Admin.Users = listPage(entries, cursor, &data.pagination, "/admin/users", url.Values{}, func(item store.AccountAccess) int64 { return item.ID })
			data.Admin.Roles, err = a.Store.Roles(r.Context())
		}
	case "roles":
		data.Title = "Роли"
		data.Admin.Roles, err = a.Store.Roles(r.Context())
	case "tokens":
		data.Title = "API-токены"
		cursor := pageCursor(r)
		var entries []store.APIToken
		entries, err = a.Store.APITokens(r.Context(), cursor)
		if err == nil {
			data.Admin.Tokens = listPage(entries, cursor, &data.pagination, "/admin/tokens", url.Values{}, func(item store.APIToken) int64 { return item.ID })
		}
	case "auth":
		data.Title = "Внешний вход"
		data.Admin.Roles, err = a.Store.Roles(r.Context())
		if err == nil {
			data.Admin.OIDC, err = a.providerForm(r.Context(), "oidc")
		}
		if err == nil {
			data.Admin.LDAP, err = a.providerForm(r.Context(), "ldap")
		}
	case "monitoring":
		data.Title = "Метрики и документация"
		data.Admin.Swagger, err = a.swaggerAvailable(r)
	default:
		http.NotFound(w, r)
		return
	}
	if err != nil {
		a.internalError(w, err)
		return
	}
	a.render(w, status, data)
}

func (a *App) adminResult(w http.ResponseWriter, r *http.Request, user session, section string, err error) {
	if err == nil {
		http.Redirect(w, r, "/admin/"+section+"?saved=1", http.StatusSeeOther)
		return
	}
	var dbErr *pgconn.PgError
	switch {
	case errors.Is(err, store.ErrLastAdmin):
		a.showAdmin(w, r, user, section, "", err.Error(), http.StatusConflict)
	case errors.Is(err, store.ErrNotFound):
		a.showAdmin(w, r, user, section, "", "Указанная запись недоступна.", http.StatusNotFound)
	case errors.As(err, &dbErr) && dbErr.Code == "23505":
		a.showAdmin(w, r, user, section, "", "Запись с таким именем уже существует.", http.StatusConflict)
	case errors.As(err, &dbErr) && dbErr.Code == "23503":
		a.showAdmin(w, r, user, section, "", "Роль назначена пользователю или больше недоступна.", http.StatusConflict)
	default:
		a.internalError(w, err)
	}
}

func (a *App) adminSaveUser(w http.ResponseWriter, r *http.Request, user session) {
	role := r.PostForm.Get("role")
	password := r.PostForm.Get("password")
	idValue := r.PathValue("id")
	invalid := func(message string) {
		a.showAdmin(w, r, user, "users", "", message, http.StatusUnprocessableEntity)
	}
	var hash []byte
	if password != "" || idValue == "" {
		if len(password) < 12 || len(password) > 72 {
			invalid("Пароль должен содержать от 12 до 72 байт UTF-8.")
			return
		}
		var err error
		hash, err = bcrypt.GenerateFromPassword([]byte(password), 12)
		if err != nil {
			a.internalError(w, err)
			return
		}
	}
	if idValue == "" {
		username := strings.ToLower(strings.TrimSpace(r.PostForm.Get("username")))
		if !content.ValidUsername(username) {
			invalid("Используйте от 3 до 63 латинских букв, цифр, точек, дефисов или подчёркиваний.")
			return
		}
		a.adminResult(w, r, user, "users", a.Store.CreateManagedUser(r.Context(), username, string(hash), role))
		return
	}
	id, ok := positiveID(idValue)
	if !ok {
		http.NotFound(w, r)
		return
	}
	a.adminResult(w, r, user, "users", a.Store.UpdateManagedUser(r.Context(), id, role, string(hash), r.PostForm.Get("disabled") == "on"))
}

func (a *App) adminSaveRole(w http.ResponseWriter, r *http.Request, user session) {
	role := store.AccountRole{
		Name: strings.TrimSpace(r.PostForm.Get("name")), Label: strings.TrimSpace(r.PostForm.Get("label")),
		CanWrite: r.PostForm.Get("can_write") == "on",
	}
	if !roleNamePattern.MatchString(role.Name) {
		a.showAdmin(w, r, user, "roles", "", "Укажите идентификатор роли из 2–40 строчных латинских букв, цифр или дефисов.", http.StatusUnprocessableEntity)
		return
	}
	if r.PostForm.Get("action") == "delete" {
		a.adminResult(w, r, user, "roles", a.Store.DeleteRole(r.Context(), role.Name))
		return
	}
	if role.Label == "" || !content.ValidHeader(role.Label, 80) {
		a.showAdmin(w, r, user, "roles", "", "Укажите название роли длиной до 80 символов.", http.StatusUnprocessableEntity)
		return
	}
	a.adminResult(w, r, user, "roles", a.Store.SaveRole(r.Context(), role))
}

func (a *App) adminIssueToken(w http.ResponseWriter, r *http.Request, user session) {
	name := strings.TrimSpace(r.PostForm.Get("name"))
	days, err := strconv.Atoi(r.PostForm.Get("days"))
	if name == "" || !content.ValidHeader(name, 100) || err != nil || days < 1 || days > 365 {
		a.showAdmin(w, r, user, "tokens", "", "Укажите имя токена и срок от 1 до 365 дней.", http.StatusUnprocessableEntity)
		return
	}
	var owner int64
	if err := a.Store.DB.QueryRow(r.Context(), "SELECT id FROM accounts WHERE username = $1 AND NOT disabled", strings.TrimSpace(r.PostForm.Get("owner"))).Scan(&owner); err != nil {
		a.adminResult(w, r, user, "tokens", err)
		return
	}
	token := "ems_" + hex.EncodeToString(randBytes())
	hash := sha256.Sum256([]byte(token))
	if err := a.Store.AddAPIToken(r.Context(), owner, name, token[:12], hash[:], time.Now().Add(time.Duration(days)*24*time.Hour)); err != nil {
		a.adminResult(w, r, user, "tokens", err)
		return
	}
	a.showAdmin(w, r, user, "tokens", token, "", http.StatusOK)
}

func (a *App) adminRevokeToken(w http.ResponseWriter, r *http.Request, user session) {
	id, ok := positiveID(r.PathValue("id"))
	if !ok {
		http.NotFound(w, r)
		return
	}
	a.adminResult(w, r, user, "tokens", a.Store.RevokeAPIToken(r.Context(), id))
}
