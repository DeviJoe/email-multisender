package outbound

import (
	"bufio"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/DeviJoe/email-multisender/internal/store"
)

func TestSMTPSubmission(t *testing.T) {
	certSource := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	certSource.Close()
	roots := x509.NewCertPool()
	roots.AddCert(certSource.Certificate())

	for _, test := range []struct {
		name, reply, status string
	}{
		{name: "accepted", reply: "250 queued", status: "accepted"},
		{name: "temporary rejection", reply: "451 try again", status: "retry"},
		{name: "lost reply after DATA", status: "unknown"},
	} {
		t.Run(test.name, func(t *testing.T) {
			listener, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer listener.Close()
			id := uuid.New()
			done := make(chan error, 1)
			go func() {
				done <- mockPostbox(listener, certSource.TLS.Certificates[0], id, test.reply)
			}()
			addr := listener.Addr().(*net.TCPAddr)
			sender := SMTPSender{
				Host: addr.IP.String(), Port: addr.Port, User: "test-key", Password: "test-password",
				Addresses: []string{"kotz1k@example.invalid"}, Configuration: "test-stream",
				PublicBaseURL: "https://multisender.example.invalid",
			}
			job := store.Job{
				Campaign: store.Campaign{SenderAddress: "kotz1k@example.invalid", Subject: "Тест", HTML: "<p>Message</p>", Newsletter: true},
				Address:  "hidden@example.invalid", BlindCopy: true, CorrelationID: id, OwnerID: 7,
			}
			out := sender.send(t.Context(), job, nil, &tls.Config{RootCAs: roots, ServerName: sender.Host, MinVersion: tls.VersionTLS12})
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			if out.Status != test.status {
				t.Fatalf("outcome: %+v", out)
			}
		})
	}
}

func mockPostbox(listener net.Listener, cert tls.Certificate, deliveryID uuid.UUID, reply string) error {
	conn, err := listener.Accept()
	if err != nil {
		return err
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	session := textproto.NewConn(conn)
	if err := session.PrintfLine("220 Local SMTP test"); err != nil {
		return err
	}
	expect := func(prefix, response string) error {
		line, err := session.ReadLine()
		if err != nil {
			return err
		}
		if !strings.HasPrefix(line, prefix) {
			return fmt.Errorf("expected %q, got %q", prefix, line)
		}
		return session.PrintfLine("%s", response)
	}
	if err := expect("EHLO ", "250-local\r\n250 STARTTLS"); err != nil {
		return err
	}
	if err := expect("STARTTLS", "220 Ready"); err != nil {
		return err
	}
	session = textproto.NewConn(tls.Server(conn, &tls.Config{Certificates: []tls.Certificate{cert}}))
	for _, step := range [][2]string{
		{"EHLO ", "250-local\r\n250 AUTH PLAIN"},
		{"AUTH PLAIN AHRlc3Qta2V5AHRlc3QtcGFzc3dvcmQ=", "235 OK"},
		{"MAIL FROM:<kotz1k@example.invalid>", "250 OK"},
		{"RCPT TO:<hidden@example.invalid>", "250 OK"},
		{"DATA", "354 End with a dot"},
	} {
		if err := expect(step[0], step[1]); err != nil {
			return err
		}
	}
	raw, err := session.ReadDotBytes()
	if err != nil {
		return err
	}
	reader := textproto.NewReader(bufio.NewReader(strings.NewReader(string(raw))))
	headers, err := reader.ReadMIMEHeader()
	if err != nil {
		return err
	}
	for name, value := range map[string]string{
		smtpDeliveryHeader: deliveryID.String(), "To": "undisclosed-recipients:;",
		"X-SES-Configuration-Set": "test-stream", "X-SES-LIST-MANAGEMENT-OPTIONS": "contactListName=email-multisender-7",
	} {
		if headers.Get(name) != value {
			return fmt.Errorf("invalid %s header: %q", name, headers.Get(name))
		}
	}
	if strings.Contains(string(raw), "hidden@example.invalid") {
		return fmt.Errorf("blind copy recipient appeared in MIME")
	}
	if reply == "" {
		return nil
	}
	if err := session.PrintfLine("%s", reply); err != nil {
		return err
	}
	if strings.HasPrefix(reply, "250 ") {
		return expect("QUIT", "221 bye")
	}
	return nil
}

func TestSMTPEventCorrelation(t *testing.T) {
	id := uuid.New()
	payload := fmt.Sprintf(`{"eventType":"Send","mail":{"messageId":"smtp-message","timestamp":"2026-12-01T10:00:00Z","headers":[{"name":"x-multisender-delivery-id","value":"%s"}]}}`, id)
	events, err := parseEvent([]byte(payload))
	if err != nil || len(events) != 1 || events[0].CorrelationID != id || events[0].ProviderID != "smtp-message" {
		t.Fatalf("events=%+v error=%v", events, err)
	}
}
