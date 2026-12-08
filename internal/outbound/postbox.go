package outbound

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/aws/signer/v4"
	"github.com/DeviJoe/email-multisender/internal/store"
)

const PostboxEndpoint = "https://postbox.cloud.yandex.net/v2/email/outbound-emails"
const StreamEndpoint = "https://yds.serverless.yandexcloud.net/"
const deliveryTag = "vrn-delivery-id"

type Client struct {
	Credentials aws.Credentials
	HTTP        *http.Client
	signer      *v4.Signer
}

func NewClient(key, secret string) *Client {
	return &Client{
		Credentials: aws.Credentials{AccessKeyID: key, SecretAccessKey: secret},
		HTTP: &http.Client{Timeout: 25 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}},
		signer: v4.NewSigner(),
	}
}

type apiError struct {
	Status int
	Code   string
}

func (e *apiError) Error() string {
	return fmt.Sprintf("HTTP %d %s", e.Status, e.Code)
}

func (c *Client) call(ctx context.Context, endpoint, service, contentType, target string, input, output any) error {
	body, err := json.Marshal(input)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", contentType)
	if target != "" {
		req.Header.Set("X-Amz-Target", target)
	}
	digest := sha256.Sum256(body)
	req.Header.Set("X-Amz-Content-Sha256", hex.EncodeToString(digest[:]))
	if err := c.signer.SignHTTP(ctx, c.Credentials, req, hex.EncodeToString(digest[:]), service, "ru-central1", time.Now()); err != nil {
		return err
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	decoder := json.NewDecoder(io.LimitReader(resp.Body, 16<<20))
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return decoder.Decode(output)
	}
	var payload struct {
		Code string
		Type string `json:"__type"`
	}
	_ = decoder.Decode(&payload)
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 16<<10))
	code := payload.Code
	if code == "" {
		code = payload.Type
		if _, suffix, ok := strings.Cut(code, "#"); ok {
			code = suffix
		}
	}
	return &apiError{Status: resp.StatusCode, Code: code}
}

type Postbox struct {
	Client        *Client
	Endpoint      string
	Configuration string
	PublicBaseURL string
}

type destination struct {
	To  []string `json:"ToAddresses,omitempty"`
	Bcc []string `json:"BccAddresses,omitempty"`
}

type tag struct {
	Name, Value string
}

type listManagementOptions struct {
	ContactListName string
}

type sendRequest struct {
	ConfigurationSetName  string `json:",omitempty"`
	FromEmailAddress      string
	Destination           destination
	Content               struct{ Raw struct{ Data []byte } }
	EmailTags             []tag
	ListManagementOptions *listManagementOptions `json:",omitempty"`
}

func (p Postbox) Send(ctx context.Context, job store.Job, images []store.Image) store.Outcome {
	if !addUnsubscribeLink(&job, p.PublicBaseURL) {
		return store.Outcome{Status: "failed", Detail: "Для ссылки отписки укажите PUBLIC_BASE_URL."}
	}
	raw, err := message(job, images, time.Now(), nil)
	if err != nil {
		return store.Outcome{Status: "failed", Detail: "Не удалось сформировать MIME-письмо."}
	}
	input := sendRequest{
		ConfigurationSetName: p.Configuration,
		FromEmailAddress:     job.SenderAddress,
		EmailTags:            []tag{{Name: deliveryTag, Value: job.CorrelationID.String()}},
	}
	if job.Newsletter {
		// Postbox generates the DKIM-signed RFC 8058 headers for the single-recipient message.
		input.ListManagementOptions = &listManagementOptions{ContactListName: "email-multisender-" + strconv.FormatInt(job.OwnerID, 10)}
	}
	input.Content.Raw.Data = raw
	if job.BlindCopy {
		input.Destination.Bcc = []string{job.Address}
	} else {
		input.Destination.To = []string{job.Address}
	}

	var response struct{ MessageID string }
	err = p.Client.call(ctx, p.Endpoint, "ses", "application/json", "", input, &response)
	if err == nil && response.MessageID != "" {
		return store.Outcome{Status: "accepted", ProviderID: response.MessageID}
	}
	var rejected *apiError
	if errors.As(err, &rejected) {
		if rejected.Status == http.StatusTooManyRequests {
			detail := "Cloud Postbox ограничил частоту или квоту отправки."
			return retryDelivery(job, detail)
		}
		if rejected.Status >= 400 && rejected.Status < 500 && rejected.Status != http.StatusRequestTimeout {
			return store.Outcome{Status: "failed", Detail: "Cloud Postbox отклонил запрос (" + rejected.Error() + ")."}
		}
	}
	// A timeout or server error can arrive after Postbox has accepted the message.
	return store.Outcome{Status: "unknown", Detail: "Cloud Postbox не подтвердил приём. Ожидается событие доставки."}
}
