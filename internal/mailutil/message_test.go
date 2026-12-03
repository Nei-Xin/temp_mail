package mailutil

import (
	"bytes"
	"encoding/base64"
	"strings"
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

func TestParseMessageInlineBodyNotTreatedAsAttachment(t *testing.T) {
	raw := []byte("MIME-Version: 1.0\r\n" +
		"Content-Type: multipart/alternative; boundary=b1\r\n\r\n" +
		"--b1\r\nContent-Type: text/plain; charset=utf-8\r\nContent-Disposition: inline\r\n\r\nInline plain body\r\n" +
		"--b1\r\nContent-Type: text/html; charset=utf-8\r\nContent-Disposition: inline\r\n\r\n<p>Inline HTML body</p>\r\n" +
		"--b1--\r\n")

	parsed, err := ParseMessage(raw)
	if err != nil {
		t.Fatal(err)
	}
	if parsed.Text != "Inline plain body" {
		t.Fatalf("Text = %q", parsed.Text)
	}
	if parsed.HTML != "<p>Inline HTML body</p>" {
		t.Fatalf("HTML = %q", parsed.HTML)
	}
	if len(parsed.Attachments) != 0 {
		t.Fatalf("expected 0 attachments, got %d", len(parsed.Attachments))
	}
}

func TestParseMessageBase64WhitespaceAndUnpadded(t *testing.T) {
	unpadded := strings.TrimRight(base64.StdEncoding.EncodeToString([]byte("Hello unpadded base64")), "=")
	spaced := unpadded[:6] + "  \t" + unpadded[6:]
	raw := []byte("Content-Type: text/plain; charset=utf-8\r\nContent-Transfer-Encoding: base64\r\n\r\n" + spaced)

	parsed, err := ParseMessage(raw)
	if err != nil {
		t.Fatal(err)
	}
	if parsed.Text != "Hello unpadded base64" {
		t.Fatalf("Text = %q", parsed.Text)
	}
}

func TestParseMessageMalformedTrailingBoundary(t *testing.T) {
	raw := []byte("MIME-Version: 1.0\r\nContent-Type: multipart/alternative; boundary=xyz\r\n\r\n" +
		"--xyz\r\nContent-Type: text/plain\r\n\r\nKept body\r\n--xyz")
	parsed, err := ParseMessage(raw)
	if err != nil {
		t.Fatalf("expected graceful fallback, got err=%v", err)
	}
	if parsed.Text != "Kept body" {
		t.Fatalf("Text = %q", parsed.Text)
	}
}

func TestParseMessageSingleByteCharsets(t *testing.T) {
	// ISO-8859-1 "Café" -> 0x43 0x61 0x66 0xe9
	rawLatin1 := append([]byte("Content-Type: text/plain; charset=iso-8859-1\r\n\r\n"), 0x43, 0x61, 0x66, 0xe9)
	parsed, err := ParseMessage(rawLatin1)
	if err != nil {
		t.Fatal(err)
	}
	if parsed.Text != "Café" {
		t.Fatalf("latin1 Text = %q, want Café", parsed.Text)
	}

	// Windows-1252 "€10" -> 0x80 '1' '0'
	rawWin := append([]byte("Content-Type: text/plain; charset=windows-1252\r\n\r\n"), 0x80, '1', '0')
	parsed2, err := ParseMessage(rawWin)
	if err != nil {
		t.Fatal(err)
	}
	if parsed2.Text != "€10" {
		t.Fatalf("win1252 Text = %q, want €10", parsed2.Text)
	}
}

func TestParseMessageGBKAndBig5Charsets(t *testing.T) {
	// GBK bytes for "中文验证码"
	gbkBody := []byte{0xd6, 0xd0, 0xce, 0xc4, 0xd1, 0xe9, 0xd6, 0xa4, 0xc2, 0xeb}
	// RFC 2047 GBK subject: =?GBK?B?...?= for "测试" (0xb2, 0xe2, 0xca, 0xd4)
	gbkSubj := base64.StdEncoding.EncodeToString([]byte{0xb2, 0xe2, 0xca, 0xd4})
	rawGBK := append([]byte("Subject: =?GBK?B?"+gbkSubj+"?=\r\nContent-Type: text/plain; charset=gbk\r\n\r\n"), gbkBody...)

	parsed, err := ParseMessage(rawGBK)
	if err != nil {
		t.Fatal(err)
	}
	if parsed.Headers["Subject"] != "测试" {
		t.Fatalf("GBK Subject = %q, want 测试", parsed.Headers["Subject"])
	}
	if parsed.Text != "中文验证码" {
		t.Fatalf("GBK Text = %q, want 中文验证码", parsed.Text)
	}

	// Big5 bytes for "中文" (0xa4, 0xa4, 0xa4, 0xe5)
	rawBig5 := append([]byte("Content-Type: text/plain; charset=big5\r\n\r\n"), 0xa4, 0xa4, 0xa4, 0xe5)
	parsedBig5, err := ParseMessage(rawBig5)
	if err != nil {
		t.Fatal(err)
	}
	if parsedBig5.Text != "中文" {
		t.Fatalf("Big5 Text = %q, want 中文", parsedBig5.Text)
	}
}
