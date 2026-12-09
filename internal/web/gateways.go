package web

import (
	"context"
	"net/http"
	"slices"
	"strings"

	"github.com/DeviJoe/email-multisender/internal/store"
)

// GatewayConfig contains only the connection settings shown in the portal.
type GatewayConfig struct {
	Endpoint, Encryption, Configuration string
	Addresses                           []string
	TrackingEnabled                     bool
}

type gatewayOption struct {
	ID, Addresses string
}

type gatewayDetails struct {
	GatewayConfig
	ID, Protocol string
	Default      bool
}

func gatewayName(id string) string {
	switch id {
	case store.GatewayDevijoe:
		return "devijoe-cloud"
	case store.GatewayKotz1k:
		return "kotz1k-cloud"
	}
	return id
}

func (a *App) gatewayConfig(id string) GatewayConfig {
	switch id {
	case store.GatewayDevijoe:
		return a.Postbox
	case store.GatewayKotz1k:
		return a.SMTP
	}
	return GatewayConfig{}
}

func (a *App) gatewayAddresses(id string) []string {
	config := a.gatewayConfig(id)
	if config.Endpoint == "" {
		return nil
	}
	return config.Addresses
}

func (a *App) gatewayOptions(selected string) []gatewayOption {
	options := []gatewayOption{{ID: store.GatewayDevijoe, Addresses: strings.Join(a.Postbox.Addresses, ",")}}
	if a.SMTP.Endpoint != "" || selected == store.GatewayKotz1k {
		options = append(options, gatewayOption{ID: store.GatewayKotz1k, Addresses: strings.Join(a.gatewayAddresses(store.GatewayKotz1k), ",")})
	}
	return options
}

func (a *App) allSenderAddresses() []string {
	addresses := slices.Clone(a.Postbox.Addresses)
	for _, address := range a.gatewayAddresses(store.GatewayKotz1k) {
		if !slices.Contains(addresses, address) {
			addresses = append(addresses, address)
		}
	}
	return addresses
}

func (a *App) defaultGateway(ctx context.Context, owner int64) (string, error) {
	gateway, err := a.Store.DefaultGateway(ctx, owner)
	if err != nil {
		return "", err
	}
	if len(a.gatewayAddresses(gateway)) == 0 {
		gateway = store.GatewayDevijoe
	}
	return gateway, nil
}

func (a *App) gateways(w http.ResponseWriter, r *http.Request, user session) {
	gateway, err := a.defaultGateway(r.Context(), user.ID)
	if err != nil {
		a.lookupError(w, r, err)
		return
	}
	data := page{
		Page: "gateways", Title: "Шлюзы отправки", User: user,
		GatewayDetails: []gatewayDetails{
			{GatewayConfig: a.Postbox, ID: store.GatewayDevijoe, Protocol: "API Postbox", Default: gateway == store.GatewayDevijoe},
			{GatewayConfig: a.SMTP, ID: store.GatewayKotz1k, Protocol: "SMTP Postbox", Default: gateway == store.GatewayKotz1k},
		},
	}
	if r.URL.Query().Get("saved") == "1" {
		data.Notice = "Шлюз по умолчанию обновлён."
	}
	a.render(w, http.StatusOK, data)
}

func (a *App) saveDefaultGateway(w http.ResponseWriter, r *http.Request, user session) {
	gateway := r.PostForm.Get("gateway")
	if len(a.gatewayAddresses(gateway)) == 0 {
		http.Error(w, "Выберите настроенный шлюз с доступным адресом отправителя.", http.StatusBadRequest)
		return
	}
	if err := a.Store.SetDefaultGateway(r.Context(), user.ID, gateway); err != nil {
		a.lookupError(w, r, err)
		return
	}
	http.Redirect(w, r, "/gateways?saved=1", http.StatusSeeOther)
}
