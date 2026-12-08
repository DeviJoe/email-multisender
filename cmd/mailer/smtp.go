package main

import (
	"errors"
	"fmt"
	"os"
	"regexp"
	"strconv"

	"github.com/DeviJoe/email-multisender/internal/content"
	"github.com/DeviJoe/email-multisender/internal/outbound"
)

var smtpHostname = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9.-]{0,252}$`)

type smtpConnection struct {
	Host, Configuration string
	Port                int
	Addresses           []string
}

func configuredSMTPConnection() (smtpConnection, error) {
	addresses, err := content.Addresses(os.Getenv("SMTP_SENDER_ADDRESSES"))
	if err != nil {
		return smtpConnection{}, fmt.Errorf("SMTP_SENDER_ADDRESSES: %w", err)
	}
	host := os.Getenv("SMTP_HOST")
	if host == "" {
		return smtpConnection{Addresses: addresses}, nil
	}
	if !smtpHostname.MatchString(host) {
		return smtpConnection{}, errors.New("SMTP_HOST должен содержать имя хоста без схемы и порта")
	}
	port, err := strconv.Atoi(env("SMTP_PORT", "587"))
	if err != nil || port < 1 || port > 65535 {
		return smtpConnection{}, errors.New("SMTP_PORT должен быть от 1 до 65535")
	}
	configuration := os.Getenv("SMTP_POSTBOX_CONFIGURATION")
	if !content.ValidHeader(configuration, 128) {
		return smtpConnection{}, errors.New("SMTP_POSTBOX_CONFIGURATION должен занимать одну строку до 128 символов")
	}
	return smtpConnection{Host: host, Port: port, Addresses: addresses, Configuration: configuration}, nil
}

func configuredSMTP(baseURL string) (*outbound.SMTPSender, error) {
	connection, err := configuredSMTPConnection()
	if err != nil || connection.Host == "" {
		return nil, err
	}
	user, password := os.Getenv("SMTP_USER"), os.Getenv("SMTP_PASS")
	if user == "" || password == "" {
		return nil, errors.New("для SMTP_HOST задайте SMTP_USER и SMTP_PASS")
	}
	return &outbound.SMTPSender{
		Host: connection.Host, Port: connection.Port, User: user, Password: password, Addresses: connection.Addresses,
		Configuration: connection.Configuration, PublicBaseURL: baseURL,
	}, nil
}
