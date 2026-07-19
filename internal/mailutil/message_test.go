package mailutil

import (
	"bytes"
	"encoding/base64"
	"testing"
)

func TestParsedMessagePlainTextFallsBackToHTML(t *testing.T) {
	parsed := ParsedMessage{HTML: `<html><style>.hidden{display:none}</style><body><h1>OwlProxy</h1><p>Your code is <b>123456</b>&nbsp;&amp; valid.</p><script>ignore()</script></body></html>`}
	want := "OwlProxy\n\nYour code is 123456 & valid."
	if got := parsed.PlainText(); got != want {
		t.Fatalf("PlainText() = %q, want %q", got, want)
	}
}

func TestForwardedFrom(t *testing.T) {
	tests := []struct {
		name    string
		headers string
		want    string
	}{
		{name: "direct delivery", headers: "To: inbox@example.com\r\nDelivered-To: inbox@example.com\r\n"},
		{name: "direct plus delivery", headers: "Delivered-To: inbox+news@example.com\r\n"},
		{name: "gmail forwarding", headers: "X-Forwarded-To: inbox@example.com\r\nX-Forwarded-For: original@gmail.com inbox@example.com\r\n", want: "original@gmail.com"},
		{name: "original recipient", headers: "Original-Recipient: rfc822; alias@example.net\r\n", want: "alias@example.net"},
		{name: "delivered-to chain", headers: "Delivered-To: inbox@example.com\r\nDelivered-To: alias@example.net\r\n", want: "alias@example.net"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			raw := []byte(tt.headers + "Subject: test\r\n\r\nbody")
			if got := ForwardedFrom(raw, "inbox@example.com"); got != tt.want {
				t.Fatalf("ForwardedFrom() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestParseMessageWithNestedAttachments(t *testing.T) {
	imageData := []byte{0x89, 0x50, 0x4e, 0x47}
	documentData := []byte("attachment contents")
	raw := []byte("From: sender@example.com\r\n" +
		"To: inbox@example.com\r\n" +
		"Subject: Attachments\r\n" +
		"MIME-Version: 1.0\r\n" +
		"Content-Type: multipart/mixed; boundary=outer\r\n\r\n" +
		"--outer\r\nContent-Type: multipart/alternative; boundary=inner\r\n\r\n" +
		"--inner\r\nContent-Type: text/plain; charset=utf-8\r\n\r\nPlain body\r\n" +
		"--inner\r\nContent-Type: text/html; charset=utf-8\r\n\r\n<p>HTML <img src=\"cid:logo\"></p>\r\n" +
		"--inner--\r\n" +
		"--outer\r\nContent-Type: image/png; name=logo.png\r\nContent-Disposition: inline; filename=logo.png\r\nContent-ID: <logo>\r\nContent-Transfer-Encoding: base64\r\n\r\n" + base64.StdEncoding.EncodeToString(imageData) + "\r\n" +
		"--outer\r\nContent-Type: application/pdf; name=report.pdf\r\nContent-Disposition: attachment; filename=report.pdf\r\nContent-Transfer-Encoding: base64\r\n\r\n" + base64.StdEncoding.EncodeToString(documentData) + "\r\n" +
		"--outer--\r\n")

	parsed, err := ParseMessage(raw)
	if err != nil {
		t.Fatal(err)
	}
	if parsed.Text != "Plain body" || parsed.HTML == "" {
		t.Fatalf("unexpected bodies: text=%q html=%q", parsed.Text, parsed.HTML)
	}
	if len(parsed.Attachments) != 2 {
		t.Fatalf("attachments = %d, want 2", len(parsed.Attachments))
	}
	if parsed.Attachments[0].ContentID != "logo" || !parsed.Attachments[0].Inline || !bytes.Equal(parsed.Attachments[0].Data, imageData) {
		t.Fatalf("unexpected inline image: %+v", parsed.Attachments[0])
	}
	if parsed.Attachments[1].Filename != "report.pdf" || !bytes.Equal(parsed.Attachments[1].Data, documentData) {
		t.Fatalf("unexpected document: %+v", parsed.Attachments[1])
	}
}
