package web

import (
	"net/http"
	"net/url"
	"slices"
	"strconv"

	"github.com/DeviJoe/email-multisender/internal/store"
)

type pagination struct {
	Previous, Next, First string
}

func pageCursor(r *http.Request) store.IDPage {
	query := r.URL.Query()
	id, _ := positiveID(query.Get("cursor"))
	return store.IDPage{Cursor: id, Previous: id > 0 && query.Get("direction") == "previous"}
}

func listPage[T any](items []T, cursor store.IDPage, nav *pagination, path string, params url.Values, key func(T) int64) []T {
	return cursorPage(items, cursor, nav, path, params, func(item T, values url.Values) {
		values.Set("cursor", strconv.FormatInt(key(item), 10))
	})
}

func cursorPage[T any](items []T, cursor store.IDPage, nav *pagination, path string, params url.Values, boundary func(T, url.Values)) []T {
	link := func() string {
		if len(params) == 0 {
			return path
		}
		return path + "?" + params.Encode()
	}
	first := link()
	later := len(items) > store.PageSize
	if later {
		items = items[:store.PageSize]
	}
	earlier := cursor.Cursor > 0
	if cursor.Previous {
		slices.Reverse(items)
		earlier, later = later, earlier
	}
	if cursor.Cursor > 0 {
		nav.First = first
	}
	if len(items) > 0 {
		if earlier {
			params.Set("direction", "previous")
			boundary(items[0], params)
			nav.Previous = link()
		}
		if later {
			params.Del("direction")
			boundary(items[len(items)-1], params)
			nav.Next = link()
		}
	}
	return items
}
