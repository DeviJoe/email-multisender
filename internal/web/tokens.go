package web

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/DeviJoe/email-multisender/internal/content"
	"github.com/DeviJoe/email-multisender/internal/store"
)

type tokenPage struct {
	Path                      string
	All                       bool
	ReadOnly                  bool
	Owner, Name, Days, Issued string
	Kind                      store.TokenKind
	MCPEndpoint               string
	Entries                   []store.APIToken
}

func (p tokenPage) ownerID(user session) int64 {
	if p.All {
		return 0
	}
	return user.ID
}

func (a *App) registerTokens(mux *http.ServeMux, path string, all bool) {
	protect := a.authenticated
	if all {
		protect = a.administrator
	}
	view := tokenPage{Path: path, All: all, Kind: store.TokenAPI}
	mux.HandleFunc("GET "+path, protect(func(w http.ResponseWriter, r *http.Request, user session) {
		form := view
		if all {
			form.Owner = r.URL.Query().Get("owner")
		}
		a.showTokens(w, r, user, form, "", http.StatusOK)
	}))
	mux.HandleFunc("POST "+path, protect(func(w http.ResponseWriter, r *http.Request, user session) {
		a.issueToken(w, r, user, view)
	}))
	mux.HandleFunc("POST "+path+"/{id}/revoke", protect(func(w http.ResponseWriter, r *http.Request, user session) {
		a.revokeToken(w, r, user, view)
	}))
}

func (a *App) showTokens(w http.ResponseWriter, r *http.Request, user session, view tokenPage, problem string, status int) {
	view.MCPEndpoint = a.mcpOrigin(r) + mcpPath
	data := page{Page: "tokens", Title: "API-токены", User: user, Error: problem}
	if view.All {
		data.Page = "admin"
		data.Admin.Section = "tokens"
	}
	if r.URL.Query().Get("revoked") == "1" && status == http.StatusOK && view.Issued == "" {
		data.Notice = "Токен отозван."
	}
	cursor := pageCursor(r)
	entries, err := a.Store.APITokens(r.Context(), view.ownerID(user), cursor)
	if err != nil {
		a.internalError(w, err)
		return
	}
	view.Entries = listPage(entries, cursor, &data.pagination, view.Path, url.Values{}, func(item store.APIToken) int64 { return item.ID })
	data.Tokens = view
	a.render(w, status, data)
}

func (a *App) issueToken(w http.ResponseWriter, r *http.Request, user session, view tokenPage) {
	view.Name = strings.TrimSpace(r.PostForm.Get("name"))
	view.Days = r.PostForm.Get("days")
	view.ReadOnly = r.PostForm.Get("read_only") == "on"
	if kind := r.PostForm.Get("kind"); kind != "" {
		view.Kind = store.TokenKind(kind)
	}
	if view.Kind != store.TokenAPI && view.Kind != store.TokenMCP {
		a.showTokens(w, r, user, view, "Выберите тип токена API или MCP.", http.StatusUnprocessableEntity)
		return
	}
	if view.All {
		view.Owner = strings.TrimSpace(r.PostForm.Get("owner"))
	}
	days, err := strconv.Atoi(view.Days)
	if view.Name == "" || !content.ValidHeader(view.Name, 100) || err != nil || days < 1 || days > 365 {
		a.showTokens(w, r, user, view, "Укажите название токена и срок от 1 до 365 дней.", http.StatusUnprocessableEntity)
		return
	}
	ownerID := user.ID
	if view.All {
		ownerID, err = a.Store.APITokenOwnerID(r.Context(), view.Owner)
		if errors.Is(err, store.ErrNotFound) {
			a.showTokens(w, r, user, view, "Учётная запись с таким логином не найдена.", http.StatusNotFound)
			return
		}
		if err != nil {
			a.internalError(w, err)
			return
		}
	}
	prefix := tokenPrefix(view.Kind)
	token := prefix + hex.EncodeToString(randBytes())
	hash := sha256.Sum256([]byte(token))
	err = a.Store.AddAPIToken(r.Context(), ownerID, store.APIToken{
		Kind: view.Kind, Name: view.Name, Prefix: token[:len(prefix)+8], ReadOnly: view.ReadOnly,
		ExpiresAt: time.Now().Add(time.Duration(days) * 24 * time.Hour),
	}, hash[:])
	if errors.Is(err, store.ErrNotFound) {
		a.showTokens(w, r, user, view, "Учётная запись недоступна.", http.StatusNotFound)
		return
	}
	if err != nil {
		a.internalError(w, err)
		return
	}
	view.Issued, view.Name, view.Days = token, "", ""
	a.showTokens(w, r, user, view, "", http.StatusOK)
}

func tokenPrefix(kind store.TokenKind) string {
	if kind == store.TokenMCP {
		return "ems_mcp_"
	}
	return "ems_"
}

func (a *App) revokeToken(w http.ResponseWriter, r *http.Request, user session, view tokenPage) {
	id, ok := positiveID(r.PathValue("id"))
	if !ok {
		http.NotFound(w, r)
		return
	}
	err := a.Store.RevokeAPIToken(r.Context(), view.ownerID(user), id)
	if errors.Is(err, store.ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		a.internalError(w, err)
		return
	}
	http.Redirect(w, r, view.Path+"?revoked=1", http.StatusSeeOther)
}
