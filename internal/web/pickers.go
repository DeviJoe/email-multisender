package web

import (
	"encoding/json"
	"net/http"
	"net/url"

	"github.com/DeviJoe/email-multisender/internal/store"
)

type picker[T any] struct {
	Items []T
	pagination
}

func (a *App) loadGroups(r *http.Request, user session, cursor store.IDPage) (picker[store.Group], error) {
	var result picker[store.Group]
	items, err := a.Store.Groups(r.Context(), user.ID, cursor)
	if err != nil {
		return result, err
	}
	result.Items = listPage(items, cursor, &result.pagination, "/pickers/groups", url.Values{}, func(item store.Group) int64 { return item.ID })
	return result, nil
}

func (a *App) loadSenders(r *http.Request, user session, cursor store.IDPage) (picker[store.SenderProfile], error) {
	var result picker[store.SenderProfile]
	items, err := a.Store.SenderProfiles(r.Context(), user.ID, cursor, a.allSenderAddresses())
	if err != nil {
		return result, err
	}
	result.Items = listPage(items, cursor, &result.pagination, "/pickers/senders", url.Values{}, func(item store.SenderProfile) int64 { return item.ID })
	return result, nil
}

func (a *App) pickList(w http.ResponseWriter, r *http.Request, user session) {
	var result any
	var err error
	switch r.PathValue("kind") {
	case "groups":
		result, err = a.loadGroups(r, user, pageCursor(r))
	case "senders":
		result, err = a.loadSenders(r, user, pageCursor(r))
	case "images":
		var images picker[store.Image]
		cursor := pageCursor(r)
		images.Items, err = a.Store.Images(r.Context(), user.ID, cursor)
		images.Items = listPage(images.Items, cursor, &images.pagination, "/pickers/images", url.Values{}, func(item store.Image) int64 { return item.LibraryID })
		result = images
	default:
		http.NotFound(w, r)
		return
	}
	if err != nil {
		a.internalError(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(result)
}
