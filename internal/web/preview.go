package web

import (
	"errors"
	"io"
	"net/http"
	"net/url"

	"github.com/DeviJoe/email-multisender/internal/content"
	"github.com/DeviJoe/email-multisender/internal/store"
)

const previewPolicy = "default-src 'none'; img-src 'self' https: http:; font-src 'self'; style-src 'unsafe-inline'; base-uri 'none'; form-action 'none'"
const previewStart = `<!doctype html><html lang="ru"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><meta http-equiv="Content-Security-Policy" content="` + previewPolicy + `"><style>body{margin:0;padding:24px;overflow-wrap:anywhere;color:#1b222a;background:white;font:16px/1.5 system-ui,sans-serif}img{max-width:100%;height:auto}pre{white-space:pre-wrap}a{color:#984022}</style></head><body>`
const previewUnsubscribe = `<p><u>Отписаться от рассылки</u></p>`

func writePreview(w http.ResponseWriter, html string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Security-Policy", previewPolicy+"; frame-ancestors 'self'; sandbox allow-same-origin")
	_, _ = io.WriteString(w, previewStart+html+"</body></html>")
}

func (a *App) preview(w http.ResponseWriter, r *http.Request, user session) {
	format, subject, source := r.PostForm.Get("format"), r.PostForm.Get("subject"), r.PostForm.Get("body")
	if r.PostForm.Get("templated") == "on" {
		var err error
		subject, source, err = content.Expand(format, subject, source, r.PostForm.Get("variables"), false)
		if err != nil {
			http.Error(w, err.Error(), http.StatusUnprocessableEntity)
			return
		}
		w.Header().Set("X-Preview-Subject", url.QueryEscape(subject))
	}
	body, err := content.Render(format, source)
	if err != nil {
		http.Error(w, err.Error(), http.StatusUnprocessableEntity)
		return
	}
	if r.PostForm.Get("newsletter") == "on" {
		body.HTML += previewUnsubscribe
	}
	a.previewWithFonts(w, r, user, body.HTML)
}

func (a *App) historyPreview(w http.ResponseWriter, r *http.Request, user session) {
	id, ok := positiveID(r.PathValue("id"))
	if !ok {
		http.NotFound(w, r)
		return
	}
	html, newsletter, err := a.Store.CampaignPreview(r.Context(), user.ID, id)
	if err != nil {
		a.lookupError(w, r, err)
		return
	}
	if newsletter {
		html += previewUnsubscribe
	}
	a.previewWithFonts(w, r, user, html)
}

func (a *App) previewWithFonts(w http.ResponseWriter, r *http.Request, user session, html string) {
	fonts, err := content.FontReferences(html)
	if err == nil {
		err = a.Store.CheckFonts(r.Context(), user.ID, fonts)
	}
	switch {
	case errors.Is(err, store.ErrMissingFont):
		http.Error(w, err.Error(), http.StatusUnprocessableEntity)
	case err != nil:
		a.internalError(w, err)
	default:
		writePreview(w, html+content.FontStyle(fonts, ""))
	}
}
