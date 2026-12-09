package web

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/DeviJoe/email-multisender/internal/content"
	"github.com/DeviJoe/email-multisender/internal/store"
	"github.com/redis/go-redis/v9"
	"golang.org/x/crypto/bcrypt"
)

const cookieName = "vrn_mail_session"
const sessionTTL = 12 * time.Hour

// A valid dummy hash makes failed logins take comparable work for unknown users.
const dummyHash = "$2a$12$4az18udKfQhvEJs2vXBltOcQG60P7AG5C4Uaq7LIRu8K.hq1GbtX6"

type session struct {
	ID       int64
	Username string
	CSRF     string
	Epoch    int64
	CanWrite bool `json:"-"`
	Admin    bool `json:"-"`
}

type signedHandler func(http.ResponseWriter, *http.Request, session)

func sessionKey(token string) string {
	sum := sha256.Sum256([]byte(token))
	return "session:" + hex.EncodeToString(sum[:])
}

func sessionCookie(r *http.Request) string {
	if cookie, err := r.Cookie(cookieName); err == nil && len(cookie.Value) == 64 {
		return cookie.Value
	}
	return ""
}

func (a *App) authenticated(next signedHandler) http.HandlerFunc {
	return a.requireSession(next, false)
}

func (a *App) requireSession(next signedHandler, unauthorized bool) http.HandlerFunc {
	noSession := func(w http.ResponseWriter, r *http.Request) {
		if unauthorized {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		http.Redirect(w, r, "/login", http.StatusSeeOther)
	}
	return func(w http.ResponseWriter, r *http.Request) {
		token := sessionCookie(r)
		if token == "" {
			noSession(w, r)
			return
		}
		raw, err := a.Redis.Get(r.Context(), sessionKey(token)).Bytes()
		if errors.Is(err, redis.Nil) {
			noSession(w, r)
			return
		}
		var user session
		if err == nil {
			err = json.Unmarshal(raw, &user)
		}
		if err != nil {
			a.internalError(w, err)
			return
		}
		access, err := a.Store.Access(r.Context(), user.ID)
		if errors.Is(err, store.ErrNotFound) || (err == nil && (access.Disabled || user.Epoch != access.SessionEpoch)) {
			_ = a.Redis.Del(r.Context(), sessionKey(token)).Err()
			a.setCookie(w, "", -1)
			noSession(w, r)
			return
		}
		if err != nil {
			a.internalError(w, err)
			return
		}
		user.Username, user.CanWrite, user.Admin = access.Username, access.CanWrite, access.Admin()
		if r.Method == http.MethodPost {
			switch r.Pattern {
			case "POST /logout", "POST /preview", "POST /editor/convert", "POST /audience-preview", "POST /tokens", "POST /tokens/{id}/revoke":
			default:
				if !user.CanWrite {
					http.Error(w, "Недостаточно прав для изменения данных.", http.StatusForbidden)
					return
				}
			}
			limit := int64(4 << 20)
			if r.Pattern == "POST /editor/import-eml" {
				limit = content.MaxEMLBytes + 1<<20
			}
			r.Body = http.MaxBytesReader(w, r.Body, limit)
			csrf := r.Header.Get("X-CSRF-Token")
			if !strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/") {
				if err := r.ParseForm(); err != nil {
					http.Error(w, "Не удалось прочитать форму.", http.StatusBadRequest)
					return
				}
				if csrf == "" {
					csrf = r.PostForm.Get("csrf")
				}
			}
			if subtle.ConstantTimeCompare([]byte(user.CSRF), []byte(csrf)) != 1 {
				http.Error(w, "Обновите страницу перед повторной отправкой формы.", http.StatusForbidden)
				return
			}
		}
		next(w, r, user)
	}
}

var loginLimit = redis.NewScript(`
	local attempts = redis.call('INCR', KEYS[1])
	if attempts == 1 then redis.call('EXPIRE', KEYS[1], ARGV[1]) end
	return attempts
`)

func (a *App) login(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		if token := sessionCookie(r); token != "" {
			exists, err := a.Redis.Exists(r.Context(), sessionKey(token)).Result()
			if err == nil && exists == 1 {
				http.Redirect(w, r, "/", http.StatusSeeOther)
				return
			}
		}
		a.render(w, http.StatusOK, page{Page: "login", Title: "Вход"})
		return
	}

	// Only nginx publishes a port and it overwrites this header.
	ip := r.Header.Get("X-Real-IP")
	if net.ParseIP(ip) == nil {
		ip, _, _ = net.SplitHostPort(r.RemoteAddr)
	}
	attempts, err := loginLimit.Run(r.Context(), a.Redis, []string{"login:" + ip}, 600).Int()
	if err != nil {
		a.internalError(w, err)
		return
	}
	if attempts > 20 {
		w.Header().Set("Retry-After", "600")
		a.render(w, http.StatusTooManyRequests, page{Page: "login", Title: "Вход", Error: "Слишком много попыток. Попробуйте через 10 минут."})
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 8<<10)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Не удалось прочитать форму.", http.StatusBadRequest)
		return
	}
	username := strings.ToLower(strings.TrimSpace(r.PostForm.Get("username")))
	password := r.PostForm.Get("password")
	if r.PostForm.Get("provider") == "ldap" {
		a.ldapLogin(w, r, username, password)
		return
	}
	var account store.Account
	if content.ValidUsername(username) && len(password) <= 72 {
		account, err = a.Store.Account(r.Context(), username)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			a.internalError(w, err)
			return
		}
	}
	hash := dummyHash
	if account.ID != 0 {
		hash = account.PasswordHash
	}
	if len(password) > 72 {
		password = ""
	}
	matching := bcrypt.CompareHashAndPassword([]byte(hash), []byte(password)) == nil
	if !matching || account.ID == 0 {
		a.render(w, http.StatusUnauthorized, page{Page: "login", Title: "Вход", Error: "Неверный логин или пароль.", Login: username})
		return
	}

	access, err := a.Store.Access(r.Context(), account.ID)
	if err != nil {
		a.internalError(w, err)
		return
	}
	a.startSession(w, r, access)
}

func (a *App) startSession(w http.ResponseWriter, r *http.Request, account store.AccountAccess) {
	if account.Disabled {
		a.render(w, http.StatusUnauthorized, page{Page: "login", Title: "Вход", Error: "Вход для этой учётной записи недоступен."})
		return
	}
	token := hex.EncodeToString(randBytes())
	user := session{ID: account.ID, Username: account.Username, CSRF: hex.EncodeToString(randBytes()), Epoch: account.SessionEpoch}
	raw, err := json.Marshal(user)
	if err == nil {
		err = a.Redis.Set(r.Context(), sessionKey(token), raw, sessionTTL).Err()
	}
	if err != nil {
		a.internalError(w, err)
		return
	}
	if previous := sessionCookie(r); previous != "" {
		_ = a.Redis.Del(r.Context(), sessionKey(previous)).Err()
	}
	a.setCookie(w, token, int(sessionTTL.Seconds()))
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func randBytes() []byte {
	token := make([]byte, 32)
	rand.Read(token)
	return token
}

func (a *App) setCookie(w http.ResponseWriter, value string, maxAge int) {
	http.SetCookie(w, &http.Cookie{
		Name: cookieName, Value: value, Path: "/", HttpOnly: true, Secure: a.SecureCookie,
		SameSite: http.SameSiteLaxMode, MaxAge: maxAge,
	})
}

func (a *App) logout(w http.ResponseWriter, r *http.Request, _ session) {
	if err := a.Redis.Del(r.Context(), sessionKey(sessionCookie(r))).Err(); err != nil {
		a.internalError(w, err)
		return
	}
	a.setCookie(w, "", -1)
	http.Redirect(w, r, "/login", http.StatusSeeOther)
}
