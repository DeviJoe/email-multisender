package web

import (
	_ "embed"
	"errors"
	"io/fs"
	"net/http"

	"github.com/DeviJoe/email-multisender/internal/store"
	swaggerfiles "github.com/swaggo/files/v2"
)

//go:embed openapi.json
var openAPISpec []byte

func (a *App) swaggerAvailable(r *http.Request) (bool, error) {
	var enabled bool
	err := a.Store.DB.QueryRow(r.Context(), "SELECT enabled FROM app_settings WHERE name = 'swagger'").Scan(&enabled)
	if errors.Is(err, store.ErrNotFound) {
		return a.SwaggerEnabled, nil
	}
	return enabled, err
}

func (a *App) saveSwagger(w http.ResponseWriter, r *http.Request, user session) {
	_, err := a.Store.DB.Exec(r.Context(), `
		INSERT INTO app_settings(name, enabled) VALUES ('swagger', $1)
		ON CONFLICT (name) DO UPDATE SET enabled = EXCLUDED.enabled`, r.PostForm.Get("enabled") == "on")
	a.adminResult(w, r, user, "monitoring", err)
}

func (a *App) registerSwagger(mux *http.ServeMux) {
	mux.HandleFunc("GET /admin/swagger/{$}", a.administrator(a.swaggerPage))
	mux.HandleFunc("GET /admin/swagger/openapi.json", a.administrator(a.swaggerPage))
	mux.HandleFunc("GET /admin/swagger/assets/{asset}", a.administrator(a.swaggerPage))
}

func (a *App) swaggerPage(w http.ResponseWriter, r *http.Request, _ session) {
	enabled, err := a.swaggerAvailable(r)
	if err != nil {
		a.internalError(w, err)
		return
	}
	if !enabled {
		http.NotFound(w, r)
		return
	}
	switch asset := r.PathValue("asset"); asset {
	case "swagger-ui.css", "swagger-ui-bundle.js":
		var data []byte
		data, err = fs.ReadFile(swaggerfiles.FS, asset)
		if err != nil {
			a.internalError(w, err)
			return
		}
		contentType := "text/css; charset=utf-8"
		if asset == "swagger-ui-bundle.js" {
			contentType = "text/javascript; charset=utf-8"
		}
		w.Header().Set("Content-Type", contentType)
		_, _ = w.Write(data)
	case "":
		if r.URL.Path == "/admin/swagger/openapi.json" {
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			_, _ = w.Write(openAPISpec)
			break
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(`<!doctype html>
<html lang="ru"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">
<title>Swagger · Email Multisender</title>
<link rel="icon" href="/static/favicon.png">
<link rel="stylesheet" href="/admin/swagger/assets/swagger-ui.css">
<script src="/admin/swagger/assets/swagger-ui-bundle.js" defer></script>
<script src="/static/swagger.js" defer></script></head>
<body><p><a href="/admin/monitoring">Метрики и документация</a></p><main id="swagger-ui"></main></body></html>`))
	default:
		http.NotFound(w, r)
	}
}
