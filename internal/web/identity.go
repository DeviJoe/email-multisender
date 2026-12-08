package web

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/DeviJoe/email-multisender/internal/content"
	"github.com/DeviJoe/email-multisender/internal/store"
	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/go-ldap/ldap/v3"
	"golang.org/x/oauth2"
)

const oidcCookieName = "ems_oidc_state"

var ldapAttributeName = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9-]{0,62}$`)
var usernameChar = regexp.MustCompile(`[^a-z0-9._-]`)

type externalRole struct {
	Group string `json:"group"`
	Role  string `json:"role"`
}

type providerSettings struct {
	URL, ClientID, Claim                 string
	BaseDN, BindDN, LoginAttr, GroupAttr string
	Roles                                []externalRole
}

type providerForm struct {
	providerSettings
	Enabled, HasSecret bool
	RoleJSON           string
}

func (a *App) providerForm(ctx context.Context, kind string) (providerForm, error) {
	saved, err := a.Store.AuthProvider(ctx, kind)
	if err != nil {
		return providerForm{}, err
	}
	form := providerForm{Enabled: saved.Enabled, HasSecret: len(saved.Secret) != 0}
	if len(saved.Config) > 0 {
		if err := json.Unmarshal(saved.Config, &form.providerSettings); err != nil {
			return providerForm{}, err
		}
	}
	roles := form.Roles
	if roles == nil {
		roles = []externalRole{}
	}
	formatted, err := json.MarshalIndent(roles, "", "  ")
	form.RoleJSON = string(formatted)
	return form, err
}

func (a *App) saveAuthSettings(w http.ResponseWriter, r *http.Request, user session) {
	kind := r.PathValue("provider")
	if kind != "oidc" && kind != "ldap" {
		http.NotFound(w, r)
		return
	}
	fail := func(message string) { a.showAdmin(w, r, user, "auth", "", message, http.StatusUnprocessableEntity) }
	enabled := r.PostForm.Get("enabled") == "on"
	settings := providerSettings{
		URL: strings.TrimSpace(r.PostForm.Get("url")), ClientID: strings.TrimSpace(r.PostForm.Get("client_id")),
		Claim: strings.TrimSpace(r.PostForm.Get("claim")), BaseDN: strings.TrimSpace(r.PostForm.Get("base_dn")),
		BindDN: strings.TrimSpace(r.PostForm.Get("bind_dn")), LoginAttr: strings.TrimSpace(r.PostForm.Get("login_attr")),
		GroupAttr: strings.TrimSpace(r.PostForm.Get("group_attr")),
	}
	secret := r.PostForm.Get("secret")
	if src := strings.TrimSpace(r.PostForm.Get("roles")); src != "" {
		if err := json.Unmarshal([]byte(src), &settings.Roles); err != nil || len(settings.Roles) > 100 {
			fail("Правила должны быть JSON-массивом из не более 100 пар group и role.")
			return
		}
	}
	roles, err := a.Store.Roles(r.Context())
	if err != nil {
		a.internalError(w, err)
		return
	}
	validRoles := make(map[string]bool, len(roles))
	for _, role := range roles {
		validRoles[role.Name] = true
	}
	groups := make(map[string]bool, len(settings.Roles))
	for _, mapping := range settings.Roles {
		if strings.TrimSpace(mapping.Group) == "" || groups[mapping.Group] || !validRoles[mapping.Role] {
			fail("Укажите уникальные группы и существующие идентификаторы ролей.")
			return
		}
		groups[mapping.Group] = true
	}
	saved, err := a.Store.AuthProvider(r.Context(), kind)
	if err != nil {
		a.internalError(w, err)
		return
	}
	if len(secret) > 4096 || (secret != "" && a.SettingsCipher == nil) {
		fail("Для сохранения секрета длиной до 4096 байт настройте ADMIN_SETTINGS_KEY.")
		return
	}
	if enabled {
		u, err := url.Parse(settings.URL)
		if err != nil || u.Hostname() == "" || u.User != nil || u.Fragment != "" || u.RawQuery != "" ||
			len(settings.Roles) == 0 {
			fail("Укажите адрес провайдера и хотя бы одно правило сопоставления ролей.")
			return
		}
		if (secret != "" || len(saved.Secret) != 0) && a.SettingsCipher == nil {
			fail("Для использования сохранённого секрета настройте ADMIN_SETTINGS_KEY.")
			return
		}
		if kind == "oidc" {
			if u.Scheme != "https" || settings.ClientID == "" || settings.Claim == "" || a.PublicBaseURL == "" {
				fail("Для OIDC нужны HTTPS-адрес провайдера, Client ID, имя claim и PUBLIC_BASE_URL.")
				return
			}
		} else if (u.Scheme != "ldaps" && u.Scheme != "ldap") || u.Path != "" ||
			settings.BaseDN == "" || !ldapAttributeName.MatchString(settings.LoginAttr) ||
			!ldapAttributeName.MatchString(settings.GroupAttr) ||
			(settings.BindDN != "" && secret == "" && len(saved.Secret) == 0) {
			fail("Укажите LDAP или LDAPS без пути, Base DN, атрибуты и пароль Bind DN, если он задан.")
			return
		}
	}
	var encrypted []byte
	if secret != "" {
		nonce := make([]byte, a.SettingsCipher.NonceSize())
		rand.Read(nonce)
		encrypted = a.SettingsCipher.Seal(nonce, nonce, []byte(secret), []byte(kind))
	}
	config, err := json.Marshal(settings)
	if err != nil {
		a.internalError(w, err)
		return
	}
	a.adminResult(w, r, user, "auth", a.Store.SaveAuthProvider(r.Context(), kind, store.AuthProvider{
		Enabled: enabled, Config: config, Secret: encrypted,
	}))
}

func (a *App) externalSettings(ctx context.Context, kind string) (store.AuthProvider, providerSettings, string, error) {
	saved, err := a.Store.AuthProvider(ctx, kind)
	var settings providerSettings
	if err != nil || !saved.Enabled {
		return saved, settings, "", err
	}
	if err := json.Unmarshal(saved.Config, &settings); err != nil {
		return saved, settings, "", err
	}
	if len(saved.Secret) == 0 {
		return saved, settings, "", nil
	}
	if a.SettingsCipher == nil || len(saved.Secret) < a.SettingsCipher.NonceSize() {
		return saved, settings, "", errors.New("no valid encryption key for external authentication")
	}
	size := a.SettingsCipher.NonceSize()
	secret, err := a.SettingsCipher.Open(nil, saved.Secret[:size], saved.Secret[size:], []byte(kind))
	defer clear(secret)
	return saved, settings, string(secret), err
}

func externalRoleFor(settings providerSettings, groups []string) string {
	for _, mapping := range settings.Roles {
		for _, group := range groups {
			if mapping.Group == group {
				return mapping.Role
			}
		}
	}
	return ""
}

func (a *App) finishExternalLogin(w http.ResponseWriter, r *http.Request, kind, subject, name string,
	saved store.AuthProvider, settings providerSettings, groups []string,
) {
	role := externalRoleFor(settings, groups)
	if role == "" {
		if err := a.Store.RejectExternalRole(r.Context(), kind, subject, saved.Revision); err != nil {
			a.internalError(w, err)
			return
		}
		a.externalDenied(w)
		return
	}
	hash := sha256.Sum256([]byte(subject))
	name = usernameChar.ReplaceAllString(strings.ToLower(name), "-")
	if len(name) > 26 {
		name = name[:26]
	}
	username := kind + "-" + name + "-" + hex.EncodeToString(hash[:10])
	account, err := a.Store.SignInExternal(r.Context(), kind, subject, username, role, saved.Revision)
	if err != nil {
		a.externalDenied(w)
		return
	}
	a.startSession(w, r, account)
}

func (a *App) externalDenied(w http.ResponseWriter) {
	a.render(w, http.StatusUnauthorized, page{Page: "login", Title: "Вход", Error: "Внешний вход не выполнен. Проверьте учётные данные и назначение роли."})
}

type oidcState struct {
	Verifier, Nonce string
	Revision        int64
}

type httpsTransport struct{ transport http.RoundTripper }

func (t httpsTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Scheme != "https" {
		return nil, errors.New("OIDC endpoints require HTTPS")
	}
	return t.transport.RoundTrip(r)
}

var oidcHTTPClient = &http.Client{Transport: httpsTransport{http.DefaultTransport}, Timeout: 8 * time.Second}

func (a *App) oidcCookie(w http.ResponseWriter, value string, maxAge int) {
	http.SetCookie(w, &http.Cookie{Name: oidcCookieName, Value: value, Path: "/auth/oidc/", HttpOnly: true,
		Secure: a.SecureCookie, SameSite: http.SameSiteLaxMode, MaxAge: maxAge})
}

func (a *App) oidcConfig(r *http.Request) (store.AuthProvider, providerSettings, *oidc.Provider, oauth2.Config, error) {
	saved, settings, secret, err := a.externalSettings(r.Context(), "oidc")
	if err != nil || !saved.Enabled {
		return saved, settings, nil, oauth2.Config{}, errors.New("OIDC is unavailable")
	}
	provider, err := oidc.NewProvider(oidc.ClientContext(r.Context(), oidcHTTPClient), settings.URL)
	if err != nil {
		return saved, settings, nil, oauth2.Config{}, err
	}
	endpoints := provider.Endpoint()
	if !strings.HasPrefix(endpoints.AuthURL, "https://") || !strings.HasPrefix(endpoints.TokenURL, "https://") {
		return saved, settings, nil, oauth2.Config{}, errors.New("OIDC endpoints require HTTPS")
	}
	config := oauth2.Config{ClientID: settings.ClientID, ClientSecret: secret, Endpoint: endpoints, Scopes: []string{oidc.ScopeOpenID, "profile"},
		RedirectURL: a.PublicBaseURL + "/auth/oidc/callback"}
	return saved, settings, provider, config, nil
}

func (a *App) oidcStart(w http.ResponseWriter, r *http.Request) {
	saved, _, _, config, err := a.oidcConfig(r)
	if err != nil {
		a.externalDenied(w)
		return
	}
	state := hex.EncodeToString(randBytes())
	flow := oidcState{Verifier: oauth2.GenerateVerifier(), Nonce: hex.EncodeToString(randBytes()), Revision: saved.Revision}
	encoded, err := json.Marshal(flow)
	if err == nil {
		err = a.Redis.Set(r.Context(), "oidc:"+state, encoded, 5*time.Minute).Err()
	}
	if err != nil {
		a.internalError(w, err)
		return
	}
	a.oidcCookie(w, state, 300)
	http.Redirect(w, r, config.AuthCodeURL(state, oidc.Nonce(flow.Nonce), oauth2.S256ChallengeOption(flow.Verifier)), http.StatusSeeOther)
}

func (a *App) oidcCallback(w http.ResponseWriter, r *http.Request) {
	state, code := r.URL.Query().Get("state"), r.URL.Query().Get("code")
	cookie, err := r.Cookie(oidcCookieName)
	a.oidcCookie(w, "", -1)
	if err != nil || len(state) != 64 || code == "" || subtle.ConstantTimeCompare([]byte(cookie.Value), []byte(state)) != 1 {
		a.externalDenied(w)
		return
	}
	raw, err := a.Redis.GetDel(r.Context(), "oidc:"+state).Bytes()
	var flow oidcState
	if err != nil || json.Unmarshal(raw, &flow) != nil {
		a.externalDenied(w)
		return
	}
	saved, settings, provider, config, err := a.oidcConfig(r)
	if err != nil || saved.Revision != flow.Revision {
		a.externalDenied(w)
		return
	}
	result, err := config.Exchange(oidc.ClientContext(r.Context(), oidcHTTPClient), code, oauth2.VerifierOption(flow.Verifier))
	if err != nil {
		a.externalDenied(w)
		return
	}
	rawToken, _ := result.Extra("id_token").(string)
	verified, err := provider.Verifier(&oidc.Config{ClientID: config.ClientID}).Verify(r.Context(), rawToken)
	if err != nil || verified.Nonce != flow.Nonce || verified.Subject == "" {
		a.externalDenied(w)
		return
	}
	var identity struct {
		Name string `json:"preferred_username"`
	}
	var claims map[string]any
	if verified.Claims(&identity) != nil || verified.Claims(&claims) != nil {
		a.externalDenied(w)
		return
	}
	var value any = claims
	for _, part := range strings.Split(settings.Claim, ".") {
		partMap, ok := value.(map[string]any)
		if !ok {
			value = nil
			break
		}
		value = partMap[part]
	}
	var groups []string
	switch entries := value.(type) {
	case []any:
		for _, entry := range entries {
			if group, ok := entry.(string); ok {
				groups = append(groups, group)
			}
		}
	case string:
		groups = []string{entries}
	}
	a.finishExternalLogin(w, r, "oidc", verified.Issuer+"\n"+verified.Subject, identity.Name, saved, settings, groups)
}

func (a *App) ldapLogin(w http.ResponseWriter, r *http.Request, username, password string) {
	saved, settings, secret, err := a.externalSettings(r.Context(), "ldap")
	if err != nil || !saved.Enabled || !content.ValidUsername(username) || password == "" {
		a.externalDenied(w)
		return
	}
	u, err := url.Parse(settings.URL)
	if err != nil || (u.Scheme != "ldap" && u.Scheme != "ldaps") || !ldapAttributeName.MatchString(settings.LoginAttr) {
		a.externalDenied(w)
		return
	}
	tlsConfig := &tls.Config{ServerName: u.Hostname(), MinVersion: tls.VersionTLS12}
	conn, err := ldap.DialURL(settings.URL, ldap.DialWithDialer(&net.Dialer{Timeout: 4 * time.Second}), ldap.DialWithTLSConfig(tlsConfig))
	if err != nil {
		a.externalDenied(w)
		return
	}
	defer conn.Close()
	stop := context.AfterFunc(r.Context(), func() { conn.Close() })
	defer stop()
	conn.SetTimeout(5 * time.Second)
	if u.Scheme == "ldap" && conn.StartTLS(tlsConfig) != nil {
		a.externalDenied(w)
		return
	}
	if settings.BindDN != "" && conn.Bind(settings.BindDN, secret) != nil {
		a.externalDenied(w)
		return
	}
	filter := fmt.Sprintf("(%s=%s)", settings.LoginAttr, ldap.EscapeFilter(username))
	result, err := conn.Search(ldap.NewSearchRequest(settings.BaseDN, ldap.ScopeWholeSubtree, ldap.NeverDerefAliases,
		2, 5, false, filter, []string{settings.GroupAttr, "entryUUID"}, nil))
	if err != nil || len(result.Entries) != 1 || result.Entries[0].DN == "" || conn.Bind(result.Entries[0].DN, password) != nil {
		a.externalDenied(w)
		return
	}
	entry := result.Entries[0]
	subject := entry.GetAttributeValue("entryUUID")
	if subject == "" {
		subject = entry.DN
	}
	a.finishExternalLogin(w, r, "ldap", settings.URL+"\n"+settings.BaseDN+"\n"+subject, username, saved, settings, entry.GetAttributeValues(settings.GroupAttr))
}
