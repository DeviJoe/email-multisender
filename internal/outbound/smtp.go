package outbound

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/smtp"
	"net/textproto"
	"slices"
	"strconv"
	"time"

	"github.com/DeviJoe/email-multisender/internal/store"
)

const (
	SMTPSPort          = 465
	smtpDeliveryHeader = "X-Multisender-Delivery-ID"
)

type SMTPSender struct {
	Host, User, Password         string
	Port                         int
	Addresses                    []string
	Configuration, PublicBaseURL string
}

func (s SMTPSender) Send(ctx context.Context, job store.Job, images []store.Image) store.Outcome {
	tlsConfig := &tls.Config{ServerName: s.Host, MinVersion: tls.VersionTLS12}
	return s.send(ctx, job, images, tlsConfig)
}

func (s SMTPSender) send(ctx context.Context, job store.Job, images []store.Image, tlsConfig *tls.Config) store.Outcome {
	if !slices.Contains(s.Addresses, job.SenderAddress) {
		return store.Outcome{Status: "failed", Detail: "Адрес отправителя не разрешён для шлюза SMTP."}
	}
	if !addUnsubscribeLink(&job, s.PublicBaseURL) {
		return store.Outcome{Status: "failed", Detail: "Для ссылки отписки укажите PUBLIC_BASE_URL."}
	}
	headers := textproto.MIMEHeader{}
	headers.Set(smtpDeliveryHeader, job.CorrelationID.String())
	if s.Configuration != "" {
		headers.Set("X-SES-Configuration-Set", s.Configuration)
	}
	if job.Newsletter {
		headers.Set("X-SES-LIST-MANAGEMENT-OPTIONS", "contactListName=email-multisender-"+strconv.FormatInt(job.OwnerID, 10))
	}
	raw, err := message(job, images, time.Now(), headers)
	if err != nil {
		return store.Outcome{Status: "failed", Detail: "Не удалось сформировать MIME-письмо."}
	}

	ctx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	address := net.JoinHostPort(s.Host, strconv.Itoa(s.Port))
	conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", address)
	if err != nil {
		return smtpFailure(job, "подключение", err, false)
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()

	var connection net.Conn = conn
	if s.Port == SMTPSPort {
		connection = tls.Client(conn, tlsConfig)
	}
	client, err := smtp.NewClient(connection, s.Host)
	if err != nil {
		return smtpFailure(job, "подключение", err, false)
	}
	defer client.Close()
	if s.Port != SMTPSPort {
		// Require TLS even if the server advertises cleartext authentication.
		if err := client.StartTLS(tlsConfig); err != nil {
			return smtpFailure(job, "STARTTLS", err, false)
		}
	}
	if err := client.Auth(smtp.PlainAuth("", s.User, s.Password, s.Host)); err != nil {
		return smtpFailure(job, "авторизация", err, false)
	}
	if err := client.Mail(job.SenderAddress); err != nil {
		return smtpFailure(job, "отправитель", err, false)
	}
	if err := client.Rcpt(job.Address); err != nil {
		return smtpFailure(job, "получатель", err, false)
	}
	body, err := client.Data()
	if err != nil {
		return smtpFailure(job, "DATA", err, false)
	}
	if _, err := body.Write(raw); err != nil {
		// Closing the connection without a DATA terminator cannot deliver the message.
		return smtpFailure(job, "передача письма", err, false)
	}
	if err := body.Close(); err != nil {
		return smtpFailure(job, "приём письма", err, true)
	}
	// The message has already been accepted. Do not retry if QUIT fails.
	_ = client.Quit()
	return store.Outcome{Status: "accepted"}
}

func smtpFailure(job store.Job, stage string, err error, mayBeAccepted bool) store.Outcome {
	var reply *textproto.Error
	if errors.As(err, &reply) {
		detail := fmt.Sprintf("Postbox SMTP (%s): ответ %d.", stage, reply.Code)
		switch {
		case reply.Code >= 500 && reply.Code < 600:
			return store.Outcome{Status: "failed", Detail: detail}
		case reply.Code >= 400 && reply.Code < 500:
			return retryDelivery(job, detail)
		}
	}
	if mayBeAccepted {
		return store.Outcome{Status: "unknown", Detail: "Postbox SMTP не подтвердил приём письма."}
	}
	return retryDelivery(job, "Ошибка Postbox SMTP ("+stage+").")
}
