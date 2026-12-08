package web

import (
	"slices"
	"strings"

	"github.com/DeviJoe/email-multisender/internal/store"
)

type gatewayOption struct {
	ID, Addresses string
}

func gatewayName(id string) string {
	if id == store.GatewayDevijoe {
		return "devijoe-cloud"
	}
	return id
}

func (a *App) gatewayAddresses(id string) []string {
	switch id {
	case store.GatewayDevijoe:
		return a.SenderAddresses
	case store.GatewayKotz1k:
		if a.SMTPEnabled {
			return a.SMTPSenderAddresses
		}
	}
	return nil
}

func (a *App) gatewayOptions(selected string) []gatewayOption {
	options := []gatewayOption{{ID: store.GatewayDevijoe, Addresses: strings.Join(a.SenderAddresses, ",")}}
	if a.SMTPEnabled || selected == store.GatewayKotz1k {
		options = append(options, gatewayOption{ID: store.GatewayKotz1k, Addresses: strings.Join(a.gatewayAddresses(store.GatewayKotz1k), ",")})
	}
	return options
}

func (a *App) allSenderAddresses() []string {
	addresses := slices.Clone(a.SenderAddresses)
	for _, address := range a.gatewayAddresses(store.GatewayKotz1k) {
		if !slices.Contains(addresses, address) {
			addresses = append(addresses, address)
		}
	}
	return addresses
}
