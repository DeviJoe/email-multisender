package outbound

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"html"
	"mime"
	"mime/multipart"
	"net/mail"
	"net/textproto"
	"strings"
	"time"

	"github.com/DeviJoe/email-multisender/internal/content"
	"github.com/DeviJoe/email-multisender/internal/store"
	"github.com/google/uuid"
)

func message(job store.Job, images []store.Image, now time.Time, headers textproto.MIMEHeader) ([]byte, error) {
	var buffer bytes.Buffer
	alternative := multipart.NewWriter(&buffer)
	from := (&mail.Address{Name: job.SenderName, Address: job.SenderAddress}).String()
	to := (&mail.Address{Address: job.Address}).String()
	if job.BlindCopy {
		to = "undisclosed-recipients:;"
	}
	subject := mime.BEncoding.Encode("UTF-8", job.Subject)
	if strings.HasPrefix(subject, "=?UTF-8?b?") {
		subject = strings.ReplaceAll(subject, "?= =?", "?=\r\n =?")
	}
	for name, values := range headers {
		for _, value := range values {
			fmt.Fprintf(&buffer, "%s: %s\r\n", name, value)
		}
	}
	fmt.Fprintf(&buffer, "From: %s\r\nTo: %s\r\nSubject: %s\r\nDate: %s\r\nMIME-Version: 1.0\r\nContent-Type: %s\r\n\r\n",
		from, to, subject, now.Format(time.RFC1123Z), multipartType("multipart/alternative", alternative))

	if err := writePart(alternative, "text/plain; charset=UTF-8", "", []byte(job.Text)); err != nil {
		return nil, err
	}
	htmlBody := job.HTML
	var inline []store.Image
	if strings.Contains(htmlBody, "/images/") {
		available := make(map[uuid.UUID]string, len(images))
		for _, image := range images {
			if image.PublicURL != "" {
				available[image.ID] = image.PublicURL
			} else {
				available[image.ID] = "cid:" + content.ContentID(image.ID)
				inline = append(inline, image)
			}
		}
		var err error
		htmlBody, err = content.RewriteImageSources(htmlBody, available)
		if err != nil {
			return nil, err
		}
	}
	if strings.HasPrefix(htmlBody, "<style>@font-face{") {
		head, body, found := strings.Cut(htmlBody, "</style>")
		if found {
			htmlBody = `<!doctype html><html><head><meta charset="utf-8">` + head + "</style></head><body>" + body + "</body></html>"
		}
	}
	if len(inline) == 0 {
		if err := writePart(alternative, "text/html; charset=UTF-8", "", []byte(htmlBody)); err != nil {
			return nil, err
		}
	} else {
		var relatedBody bytes.Buffer
		related := multipart.NewWriter(&relatedBody)
		if err := writePart(related, "text/html; charset=UTF-8", "", []byte(htmlBody)); err != nil {
			return nil, err
		}
		for _, image := range inline {
			if err := writePart(related, image.MediaType, content.ContentID(image.ID), image.Bytes); err != nil {
				return nil, err
			}
		}
		if err := related.Close(); err != nil {
			return nil, err
		}
		part, err := alternative.CreatePart(textproto.MIMEHeader{"Content-Type": {multipartType("multipart/related", related)}})
		if err != nil {
			return nil, err
		}
		if _, err := relatedBody.WriteTo(part); err != nil {
			return nil, err
		}
	}
	if err := alternative.Close(); err != nil {
		return nil, err
	}
	return buffer.Bytes(), nil
}

func multipartType(value string, writer *multipart.Writer) string {
	parameters := map[string]string{"boundary": writer.Boundary()}
	if value == "multipart/related" {
		parameters["type"] = "text/html"
	}
	return mime.FormatMediaType(value, parameters)
}

func writePart(writer *multipart.Writer, mediaType, cid string, data []byte) error {
	headers := textproto.MIMEHeader{"Content-Type": {mediaType}, "Content-Transfer-Encoding": {"base64"}}
	if cid != "" {
		headers.Set("Content-ID", "<"+cid+">")
		headers.Set("Content-Disposition", "inline")
	}
	part, err := writer.CreatePart(headers)
	if err != nil {
		return err
	}
	var encoded [78]byte
	for len(data) > 0 {
		// 57 input bytes make a 76-character MIME Base64 line.
		size := min(len(data), 57)
		length := base64.StdEncoding.EncodedLen(size)
		base64.StdEncoding.Encode(encoded[:length], data[:size])
		copy(encoded[length:], "\r\n")
		if _, err := part.Write(encoded[:length+2]); err != nil {
			return err
		}
		data = data[size:]
	}
	return nil
}

func addUnsubscribeLink(job *store.Job, baseURL string) bool {
	if !job.Newsletter {
		return true
	}
	if baseURL == "" {
		return false
	}
	link := baseURL + "/unsubscribe/" + job.CorrelationID.String()
	job.HTML += `<p><a href="` + html.EscapeString(link) + `">Отписаться от рассылки</a></p>`
	job.Text += "\n\nОтписаться от рассылки: " + link
	return true
}
