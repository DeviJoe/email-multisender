package web

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/DeviJoe/email-multisender/internal/content"
	"github.com/DeviJoe/email-multisender/internal/store"
)

func (a *App) correctDelivery(w http.ResponseWriter, r *http.Request, user session) {
	campaign, campaignOK := positiveID(r.PathValue("id"))
	original, deliveryOK := positiveID(r.PathValue("delivery"))
	if !campaignOK || !deliveryOK {
		http.NotFound(w, r)
		return
	}
	address := strings.TrimSpace(r.PostForm.Get("address"))
	parsed, err := content.Addresses(address)
	if err != nil || len(parsed) != 1 || !strings.EqualFold(address, parsed[0]) {
		http.Error(w, "Введите один корректный адрес получателя.", http.StatusUnprocessableEntity)
		return
	}
	correction, err := a.Store.CorrectDelivery(r.Context(), user.ID, campaign, original, parsed[0])
	switch {
	case errors.Is(err, store.ErrCannotCorrectDelivery), errors.Is(err, store.ErrAlreadyCorrected), errors.Is(err, store.ErrAlreadyResent),
		errors.Is(err, store.ErrDuplicateRecipient), errors.Is(err, store.ErrSuppressedRecipient):
		http.Error(w, err.Error(), http.StatusConflict)
		return
	case err != nil:
		a.lookupError(w, r, err)
		return
	}
	query := url.Values{"correction": {"queued"}, "cursor": {strconv.FormatInt(correction.ID-1, 10)}}
	if correction.Paused {
		query.Set("correction", "paused")
	}
	if correction.Restored {
		query.Set("restored", "1")
	}
	location := fmt.Sprintf("/campaigns/%d?%s#delivery-%d", campaign, query.Encode(), correction.ID)
	apiJSON(w, http.StatusOK, map[string]string{"location": location})
}
