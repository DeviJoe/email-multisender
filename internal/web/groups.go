package web

import (
	"errors"
	"github.com/DeviJoe/email-multisender/internal/store"
	"net/http"
	"net/url"
	"strings"

	"github.com/DeviJoe/email-multisender/internal/content"
	"github.com/jackc/pgx/v5/pgconn"
)

func (a *App) groups(w http.ResponseWriter, r *http.Request, user session) {
	data := page{Page: "groups", Title: "Группы получателей", User: user}
	if value := r.PathValue("id"); value != "" {
		id, ok := positiveID(value)
		if !ok {
			http.NotFound(w, r)
			return
		}
		group, err := a.Store.Group(r.Context(), user.ID, id)
		if err != nil {
			a.lookupError(w, r, err)
			return
		}
		data.Group = group
		data.GroupAddresses = strings.Join(group.Addresses, "\n")
	}
	a.showGroups(w, r, http.StatusOK, data)
}

func (a *App) showGroups(w http.ResponseWriter, r *http.Request, code int, data page) {
	cursor := pageCursor(r)
	groups, err := a.Store.Groups(r.Context(), data.User.ID, cursor)
	if err != nil {
		a.internalError(w, err)
		return
	}
	data.Groups = listPage(groups, cursor, &data.pagination, r.URL.Path, url.Values{}, func(item store.Group) int64 { return item.ID })
	a.render(w, code, data)
}

func (a *App) saveGroup(w http.ResponseWriter, r *http.Request, user session) {
	data := page{Page: "groups", Title: "Группы получателей", User: user, GroupAddresses: r.PostForm.Get("addresses")}
	if value := r.PathValue("id"); value != "" {
		id, ok := positiveID(value)
		if !ok {
			http.NotFound(w, r)
			return
		}
		data.Group.ID = id
	}
	data.Group.Name = strings.TrimSpace(r.PostForm.Get("name"))
	invalid := func(message string) {
		data.Error = message
		a.showGroups(w, r, http.StatusUnprocessableEntity, data)
	}
	if data.Group.Name == "" || !content.ValidHeader(data.Group.Name, 100) {
		invalid("Введите название группы длиной до 100 символов.")
		return
	}
	addresses, err := content.Addresses(data.GroupAddresses)
	if err != nil {
		invalid(err.Error())
		return
	}
	var dbError *pgconn.PgError
	switch err = a.Store.SaveGroup(r.Context(), user.ID, data.Group.ID, data.Group.Name, addresses); {
	case errors.As(err, &dbError) && dbError.Code == "23505":
		invalid("У вас уже есть группа с таким названием.")
	case err != nil:
		a.lookupError(w, r, err)
	default:
		http.Redirect(w, r, "/groups", http.StatusSeeOther)
	}
}

func (a *App) deleteGroup(w http.ResponseWriter, r *http.Request, user session) {
	id, ok := positiveID(r.PathValue("id"))
	if !ok {
		http.NotFound(w, r)
		return
	}
	if err := a.Store.DeleteGroup(r.Context(), user.ID, id); err != nil {
		a.lookupError(w, r, err)
		return
	}
	http.Redirect(w, r, "/groups", http.StatusSeeOther)
}
