package content

import (
	"strings"
	"testing"
)

const emlPNG = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+jNPEAAAAASUVORK5CYII="

func TestImportEMLHTMLAndRelatedImages(t *testing.T) {
	source := "Subject: =?UTF-8?B?0KLQtdGB0YI=?=\r\n" +
		"To: old@example.net\r\n" +
		"Content-Type: multipart/mixed; boundary=mixed\r\n\r\n" +
		"--mixed\r\nContent-Type: multipart/alternative; boundary=alt\r\n\r\n" +
		"--alt\r\nContent-Type: text/plain\r\n\r\nPlain fallback\r\n" +
		"--alt\r\nContent-Type: multipart/related; boundary=related; start=\"<html@example.net>\"\r\n\r\n" +
		"--related\r\nContent-Type: image/png; name=logo.png\r\nContent-ID: <logo@example.net>\r\n" +
		"Content-Transfer-Encoding: base64\r\n\r\n" + emlPNG + "\r\n" +
		"--related\r\nContent-Type: text/html; charset=UTF-8\r\nContent-ID: <html@example.net>\r\n" +
		"Content-Transfer-Encoding: quoted-printable\r\n\r\n" +
		"<style>td{padding:9px}</style><table><tr><td>Original layout</td></tr></table>\r\n" +
		"<img src=3D\"cid:logo%40example.net\"><img src=3D\"cid:logo@example.net\">\r\n" +
		"<img src=3D\"cid:missing@example.net\"><script>window.untrusted()</script>\r\n" +
		"--related--\r\n--alt--\r\n" +
		"--mixed\r\nContent-Type: text/html; name=attachment.html\r\nContent-Disposition: attachment\r\n\r\n" +
		"<b>Attached HTML</b>\r\n--mixed--\r\n"
	imported, err := ImportEML(strings.NewReader(source))
	if err != nil {
		t.Fatal(err)
	}
	if imported.Subject != "Тест" || len(imported.Images) != 1 || imported.Attachments != 1 || imported.SkippedImages != 1 {
		t.Fatalf("unexpected import result: %+v", imported)
	}
	image := imported.Images[0]
	if image.MediaType != "image/png" || image.Name != "logo.png" ||
		strings.Count(imported.HTML, "/images/"+image.ID.String()) != 2 {
		t.Fatalf("inline image not correctly referenced: %s", imported.HTML)
	}
	for _, want := range []string{"<table", "padding: 9px", "Original layout"} {
		if !strings.Contains(imported.HTML, want) {
			t.Errorf("missing %q in %s", want, imported.HTML)
		}
	}
	for _, unwanted := range []string{"old@example.net", "Plain fallback", "Attached HTML", "<script", "cid:"} {
		if strings.Contains(imported.HTML, unwanted) {
			t.Errorf("unexpected %q in %s", unwanted, imported.HTML)
		}
	}
}

func TestImportEMLPlainTextCharsetAndInvalidMIME(t *testing.T) {
	source := "Subject: greeting\nContent-Type: text/plain; charset=windows-1251\n" +
		"Content-Transfer-Encoding: quoted-printable\n\n=CF=F0=E8=E2=E5=F2\n<a>&\n"
	imported, err := ImportEML(strings.NewReader(source))
	if err != nil || !strings.Contains(imported.HTML, "Привет<br") || !strings.Contains(imported.HTML, "&lt;a&gt;&amp;") {
		t.Fatalf("plain email was not decoded and escaped: %s (%v)", imported.HTML, err)
	}

	for _, invalid := range []string{"not an email", "Subject: bad\nContent-Type: multipart/mixed\n\nbody",
		"Subject: bad\nContent-Type: text/html\n\n<script>alert(1)</script>"} {
		if _, err := ImportEML(strings.NewReader(invalid)); err == nil {
			t.Errorf("accepted invalid email %q", invalid)
		}
	}
}
