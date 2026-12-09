package outbound

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/mail"
	"strings"
	"testing"
	"time"

	"github.com/DeviJoe/email-multisender/internal/content"
	"github.com/DeviJoe/email-multisender/internal/store"
	"github.com/google/uuid"
)

func TestPostboxRawBlindCopy(t *testing.T) {
	id := uuid.New()
	image := store.Image{ID: uuid.New(), MediaType: "image/png", Bytes: []byte("inline-image-data")}
	job := store.Job{
		Campaign: store.Campaign{
			SenderAddress: "mail@vrnctf.ru", SenderName: "Команда VRN",
			Subject: strings.Repeat("Привет 🚀 ", 19), Text: "Письмо 🎉",
			HTML: `<p>Письмо 🎉</p><img src="/images/` + image.ID.String() + `" alt="Вложение">`,
		},
		CorrelationID: id, Address: "hidden@example.com", BlindCopy: true,
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v2/email/outbound-emails" || !strings.Contains(r.Header.Get("Authorization"), "/ru-central1/ses/aws4_request") {
			t.Error("expected a signed Postbox request")
		}
		var payload sendRequest
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if len(payload.Destination.To) != 0 || len(payload.Destination.Bcc) != 1 || payload.Destination.Bcc[0] != job.Address {
			t.Errorf("unexpected destination: %+v", payload.Destination)
		}
		if payload.ConfigurationSetName != "vrn" || len(payload.EmailTags) != 1 ||
			payload.EmailTags[0] != (tag{Name: deliveryTag, Value: id.String()}) {
			t.Errorf("unexpected event configuration: %q %+v", payload.ConfigurationSetName, payload.EmailTags)
		}
		if err := verifyMIME(payload.Content.Raw.Data, job, image); err != nil {
			t.Error(err)
		}
		_, _ = io.WriteString(w, `{"MessageId":"received"}`)
	}))
	defer server.Close()
	sender := Postbox{Client: NewClient("local-key", "local-secret"), Endpoint: server.URL + "/v2/email/outbound-emails", Configuration: "vrn"}
	outcome := sender.Send(t.Context(), job, []store.Image{image})
	if outcome.Status != "accepted" || outcome.ProviderID != "received" {
		t.Fatalf("unexpected result: %+v", outcome)
	}
}

func verifyMIME(raw []byte, job store.Job, image store.Image) error {
	msg, err := mail.ReadMessage(bytes.NewReader(raw))
	if err != nil {
		return err
	}
	if msg.Header.Get("To") != "undisclosed-recipients:;" || bytes.Contains(raw, []byte(job.Address)) {
		return errors.New("hidden recipient appeared in MIME")
	}
	from, err := msg.Header.AddressList("From")
	if err != nil || len(from) != 1 || from[0].Name != job.SenderName || from[0].Address != job.SenderAddress {
		return errors.New("invalid From header")
	}
	var decoder mime.WordDecoder
	subject, err := decoder.DecodeHeader(msg.Header.Get("Subject"))
	if err != nil || subject != job.Subject {
		return errors.New("subject did not round-trip")
	}
	kind, parameters, err := mime.ParseMediaType(msg.Header.Get("Content-Type"))
	if err != nil || kind != "multipart/alternative" {
		return errors.New("missing multipart/alternative")
	}
	alternative := multipart.NewReader(msg.Body, parameters["boundary"])
	plain, err := alternative.NextPart()
	if err != nil {
		return err
	}
	text, err := io.ReadAll(base64.NewDecoder(base64.StdEncoding, plain))
	if err != nil || string(text) != job.Text {
		return errors.New("plain text did not round-trip")
	}
	part, err := alternative.NextPart()
	if err != nil {
		return err
	}
	kind, parameters, err = mime.ParseMediaType(part.Header.Get("Content-Type"))
	if err != nil || kind != "multipart/related" {
		return errors.New("missing multipart/related")
	}
	related := multipart.NewReader(part, parameters["boundary"])
	html, err := related.NextPart()
	if err != nil {
		return err
	}
	body, err := io.ReadAll(base64.NewDecoder(base64.StdEncoding, html))
	if err != nil || !bytes.Contains(body, []byte("cid:"+content.ContentID(image.ID))) {
		return errors.New("HTML is missing its inline content reference")
	}
	picture, err := related.NextPart()
	if err != nil {
		return err
	}
	data, err := io.ReadAll(base64.NewDecoder(base64.StdEncoding, picture))
	if err != nil || !bytes.Equal(data, image.Bytes) || picture.Header.Get("Content-ID") != "<"+content.ContentID(image.ID)+">" {
		return errors.New("inline image did not round-trip")
	}
	return nil
}

func TestPostboxDoesNotRetryUnconfirmedRequest(t *testing.T) {
	job := store.Job{Campaign: store.Campaign{SenderAddress: "mail@vrnctf.ru", Subject: "Test", HTML: "<p>Message</p>"}, Address: "recipient@example.com", Attempts: 1}
	for _, tc := range []struct {
		name, status string
		httpCode     int
		wantWait     time.Duration
	}{
		{"rate limit", "retry", http.StatusTooManyRequests, time.Minute},
		{"rejected", "failed", http.StatusBadRequest, 0},
		{"server error", "unknown", http.StatusBadGateway, 0},
		{"client timeout", "unknown", http.StatusRequestTimeout, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tc.httpCode)
				_, _ = io.WriteString(w, `{"Code":"example"}`)
			}))
			defer server.Close()
			sender := Postbox{Client: NewClient("local-key", "local-secret"), Endpoint: server.URL}
			outcome := sender.Send(context.Background(), job, nil)
			if outcome.Status != tc.status || outcome.RetryAfter != tc.wantWait {
				t.Fatalf("unexpected result: %+v", outcome)
			}
		})
	}
}

func TestPostboxNewsletterRequestsOneClickAndIncludesBodyLink(t *testing.T) {
	token := uuid.New()
	link := "https://portal.example.org/unsubscribe/" + token.String()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request sendRequest
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if request.ListManagementOptions == nil || request.ListManagementOptions.ContactListName != "email-multisender-42" {
			t.Errorf("missing account-scoped list options: %+v", request.ListManagementOptions)
		}
		if len(request.Destination.To) != 1 || request.Destination.To[0] != "reader@example.net" {
			t.Errorf("expected a single recipient: %+v", request.Destination)
		}
		for _, line := range bytes.Split(request.Content.Raw.Data, []byte("\r\n")) {
			if len(line) > 76 && bytes.Contains(line, []byte(link)) {
				t.Error("unsubscribe link must be inside the encoded MIME body")
			}
		}
		raw, err := mail.ReadMessage(bytes.NewReader(request.Content.Raw.Data))
		if err != nil {
			t.Error(err)
			return
		}
		_, params, err := mime.ParseMediaType(raw.Header.Get("Content-Type"))
		if err != nil {
			t.Error(err)
			return
		}
		parts := multipart.NewReader(raw.Body, params["boundary"])
		for _, media := range []string{"text/plain", "text/html"} {
			part, err := parts.NextPart()
			if err != nil {
				t.Error(err)
				return
			}
			content, err := io.ReadAll(base64.NewDecoder(base64.StdEncoding, part))
			if err != nil || !bytes.Contains(content, []byte(link)) {
				t.Errorf("%s is missing the unsubscribe link: %q, %v", media, content, err)
			}
		}
		_, _ = io.WriteString(w, `{"MessageId":"newsletter-message"}`)
	}))
	defer server.Close()
	sender := Postbox{Client: NewClient("local-key", "local-secret"), Endpoint: server.URL, PublicBaseURL: "https://portal.example.org"}
	job := store.Job{
		Campaign: store.Campaign{SenderAddress: "mail@vrnctf.ru", Subject: "Новости", Text: "Письмо", HTML: "<p>Письмо</p>", Newsletter: true},
		OwnerID:  42, CorrelationID: token, Address: "reader@example.net",
	}
	if outcome := sender.Send(t.Context(), job, nil); outcome.Status != "accepted" {
		t.Fatalf("unexpected outcome: %+v", outcome)
	}
}

func TestPostboxSuppressionEvents(t *testing.T) {
	for _, test := range []struct {
		event, details, status, suppression string
	}{
		{"Complaint", `"complaint":{"complainedRecipients":[{"emailAddress":"Reader@example.net"}]}`, "", store.Complaint},
		{"Subscription", `"subscription":{"source":"UnsubscribeHeader"}`, "", store.Unsubscribed},
		{"Bounce", `"bounce":{"bounceType":"Permanent","bouncedRecipients":[{"emailAddress":"reader@example.net","status":"5.1.1"}]}`, "bounced", store.HardBounce},
		{"Bounce", `"bounce":{"bounceType":"Permanent","bouncedRecipients":[{"emailAddress":"reader@example.net","status":"5.7.1"}]}`, "bounced", ""},
		{"DeliveryDelay", `"deliveryDelay":{"delayedRecipients":[{"emailAddress":"reader@example.net","status":"4.2.2"}]}`, "delayed", ""},
	} {
		t.Run(test.event, func(t *testing.T) {
			payload := `{"eventType":"` + test.event + `","mail":{"messageId":"abc","timestamp":"2026-01-01T12:00:00Z"},` + test.details + `}`
			events, err := parseEvent([]byte(payload))
			if err != nil || len(events) != 1 || events[0].Status != test.status || events[0].Suppression != test.suppression {
				t.Fatalf("unexpected events: %+v, %v", events, err)
			}
		})
	}
}
