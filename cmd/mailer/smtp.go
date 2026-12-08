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

func smtpAddresses() ([]string, error) {
	addresses, err := content.Addresses(os.Getenv("SMTP_SENDER_ADDRESSES"))
	if err != nil {
		return nil, fmt.Errorf("SMTP_SENDER_ADDRESSES: %w", err)
	}
	return addresses, nil
}

func configuredSMTP(baseURL string) (*outbound.SMTPSender, error) {
	host := os.Getenv("SMTP_HOST")
	if host == "" {
		return nil, nil
	}
	if !smtpHostname.MatchString(host) {
		return nil, errors.New("SMTP_HOST должен содержать имя хоста без схемы и порта")
	}
	port, err := strconv.Atoi(env("SMTP_PORT", "587"))
	if err != nil || port < 1 || port > 65535 {
		return nil, errors.New("SMTP_PORT должен быть от 1 до 65535")
	}
	user, password := os.Getenv("SMTP_USER"), os.Getenv("SMTP_PASS")
	if user == "" || password == "" {
		return nil, errors.New("для SMTP_HOST задайте SMTP_USER и SMTP_PASS")
	}
	addresses, err := smtpAddresses()
	if err != nil {
		return nil, err
	}
	configuration := os.Getenv("SMTP_POSTBOX_CONFIGURATION")
	if !content.ValidHeader(configuration, 128) {
		return nil, errors.New("SMTP_POSTBOX_CONFIGURATION должен занимать одну строку до 128 символов")
	}
	return &outbound.SMTPSender{
		Host: host, Port: port, User: user, Password: password, Addresses: addresses,
		Configuration: configuration, PublicBaseURL: baseURL,
	}, nil
}
