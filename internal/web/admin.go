package web

import (
	"errors"
	"net/http"
	"net/url"
	"strings"

	"github.com/DeviJoe/email-multisender/internal/content"
	"github.com/DeviJoe/email-multisender/internal/store"
	"github.com/jackc/pgx/v5/pgconn"
	"golang.org/x/crypto/bcrypt"
)

func (a *App) registerAdmin(mux *http.ServeMux) {
	mux.HandleFunc("GET /admin", a.administrator(a.adminHome))
	mux.HandleFunc("GET /admin/{section}", a.administrator(a.adminView))
	mux.HandleFunc("POST /admin/users", a.administrator(a.adminSaveUser))
	mux.HandleFunc("POST /admin/users/{id}", a.administrator(a.adminSaveUser))
	mux.HandleFunc("POST /admin/auth/{provider}", a.administrator(a.saveAuthSettings))
	mux.HandleFunc("POST /admin/monitoring/swagger", a.administrator(a.saveSwagger))
	mux.HandleFunc("GET /admin/metrics", a.administrator(a.adminMetrics))
	a.registerSwagger(mux)
}

type adminPage struct {
	Section    string
	Users      []store.AccountAccess
	Roles      []store.AccountRole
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
	a.showAdmin(w, r, user, r.PathValue("section"), "", http.StatusOK)
}

func (a *App) showAdmin(w http.ResponseWriter, r *http.Request, user session, section, problem string, status int) {
	data := page{Page: "admin", User: user, Error: problem, Admin: adminPage{
		Section:    section,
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
		a.showAdmin(w, r, user, section, err.Error(), http.StatusConflict)
	case errors.Is(err, store.ErrNotFound):
		a.showAdmin(w, r, user, section, "Указанная запись недоступна.", http.StatusNotFound)
	case errors.As(err, &dbErr) && dbErr.Code == "23505":
		a.showAdmin(w, r, user, section, "Запись с таким именем уже существует.", http.StatusConflict)
	case errors.As(err, &dbErr) && dbErr.Code == "23503":
		a.showAdmin(w, r, user, section, "Выберите одну из доступных ролей.", http.StatusConflict)
	default:
		a.internalError(w, err)
	}
}

func (a *App) adminSaveUser(w http.ResponseWriter, r *http.Request, user session) {
	role := r.PostForm.Get("role")
	password := r.PostForm.Get("password")
	idValue := r.PathValue("id")
	invalid := func(message string) {
		a.showAdmin(w, r, user, "users", message, http.StatusUnprocessableEntity)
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
