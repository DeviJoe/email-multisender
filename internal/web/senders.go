package web

import (
	"errors"
	"github.com/DeviJoe/email-multisender/internal/store"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/DeviJoe/email-multisender/internal/content"
)

func (a *App) senderAllowed(address string) bool {
	return slices.Contains(a.allSenderAddresses(), address)
}

func (a *App) senders(w http.ResponseWriter, r *http.Request, user session) {
	data := page{Page: "senders", Title: "Отправители", User: user}
	if value := r.PathValue("id"); value != "" {
		id, ok := positiveID(value)
		if !ok {
			http.NotFound(w, r)
			return
		}
		profile, err := a.Store.SenderProfile(r.Context(), user.ID, id)
		if err != nil {
			a.lookupError(w, r, err)
			return
		}
		data.SenderProfile = profile
	}
	a.showSenders(w, r, http.StatusOK, data)
}

func (a *App) showSenders(w http.ResponseWriter, r *http.Request, code int, data page) {
	cursor := pageCursor(r)
	profiles, err := a.Store.SenderProfiles(r.Context(), data.User.ID, cursor, nil)
	if err != nil {
		a.internalError(w, err)
		return
	}
	data.SenderProfiles = listPage(profiles, cursor, &data.pagination, r.URL.Path, url.Values{}, func(item store.SenderProfile) int64 { return item.ID })
	a.render(w, code, data)
}

func (a *App) saveSender(w http.ResponseWriter, r *http.Request, user session) {
	data := page{Page: "senders", Title: "Отправители", User: user}
	if value := r.PathValue("id"); value != "" {
		id, ok := positiveID(value)
		if !ok {
			http.NotFound(w, r)
			return
		}
		data.SenderProfile.ID = id
	}
	data.SenderProfile.Name = strings.TrimSpace(r.PostForm.Get("name"))
	data.SenderProfile.Address = r.PostForm.Get("address")
	invalid := func(message string) {
		data.Error = message
		a.showSenders(w, r, http.StatusUnprocessableEntity, data)
	}
	if data.SenderProfile.Name == "" || !content.ValidHeader(data.SenderProfile.Name, 100) {
		invalid("Введите имя отправителя длиной до 100 символов в одной строке.")
		return
	}
	if !a.senderAllowed(data.SenderProfile.Address) {
		invalid("Выберите разрешённый адрес отправителя.")
		return
	}

	err := a.Store.SaveSenderProfile(r.Context(), user.ID, data.SenderProfile)
	var dbError *pgconn.PgError
	switch {
	case errors.As(err, &dbError) && dbError.Code == "23505":
		invalid("Отправитель с таким именем и адресом уже сохранён.")
	case err != nil:
		a.lookupError(w, r, err)
	default:
		http.Redirect(w, r, "/senders", http.StatusSeeOther)
	}
}

func (a *App) deleteSender(w http.ResponseWriter, r *http.Request, user session) {
	id, ok := positiveID(r.PathValue("id"))
	if !ok {
		http.NotFound(w, r)
		return
	}
	if err := a.Store.DeleteSenderProfile(r.Context(), user.ID, id); err != nil {
		a.lookupError(w, r, err)
		return
	}
	http.Redirect(w, r, "/senders", http.StatusSeeOther)
}
