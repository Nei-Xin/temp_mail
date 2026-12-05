package telegram

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"temp_mail/internal/storage"
)

func TestSendMessage(t *testing.T) {
	var got struct {
		ChatID    string `json:"chat_id"`
		Text      string `json:"text"`
		ParseMode string `json:"parse_mode"`
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/bottest-token/sendMessage" {
			t.Errorf("unexpected path: %s", r.URL.Path)
		}
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
			t.Errorf("decode request: %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()

	d := NewDispatcher("test-token", "-100123")
	d.apiBase = srv.URL
	d.client = srv.Client()
	err := d.send(context.Background(), storage.Message{
		Address: "box@example.com",
		From:    "sender@example.net",
		Subject: "验证码",
		Text:    "123456",
	})
	d.Close()
	if err != nil {
		t.Fatal(err)
	}
	if got.ChatID != "-100123" || got.ParseMode != "HTML" {
		t.Fatalf("unexpected payload: %+v", got)
	}
	for _, want := range []string{"box@example.com", "sender@example.net", "验证码", "123456"} {
		if !strings.Contains(got.Text, want) {
			t.Errorf("text does not contain %q: %q", want, got.Text)
		}
	}
}

func TestSendIncludesHTMLOnlyBody(t *testing.T) {
	var texts []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload struct {
			Text string `json:"text"`
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Fatal(err)
		}
		texts = append(texts, payload.Text)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()

	raw := []byte("From: noreply@notice.owlproxy.com\r\nTo: opp@zzii.de\r\nSubject: OwlProxy\r\nMIME-Version: 1.0\r\nContent-Type: text/html; charset=utf-8\r\n\r\n<html><body><h1>OwlProxy</h1><p>Your verification code is <b>654321</b>.</p></body></html>")
	d := NewDispatcher("test-token", "-100123")
	d.apiBase = srv.URL
	d.client = srv.Client()
	err := d.send(context.Background(), storage.Message{
		Address: "opp@zzii.de",
		From:    "noreply@notice.owlproxy.com",
		Subject: "OwlProxy",
		Raw:     raw,
	})
	d.Close()
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(texts, "")
	for _, want := range []string{"opp@zzii.de", "noreply@notice.owlproxy.com", "OwlProxy", "Your verification code is 654321."} {
		if !strings.Contains(joined, want) {
			t.Errorf("forwarded text does not contain %q: %q", want, joined)
		}
	}
}

func TestFormatMessageEscapesHTMLAndHighlightsCode(t *testing.T) {
	text := formatMessage(storage.Message{
		Address:       "box@example.com",
		From:          "<sender@example.net>",
		ForwardedFrom: "original@example.org",
		Subject:       "Your verification code",
		Text:          "Code:\u200b 123456\u200c & keep it private\u034f\n\n\n\nNext\ufeff\u00a0line",
	})
	if !strings.HasPrefix(text, "✉️ <b>Your verification code</b>") {
		t.Fatalf("expected subject hero prefix, got:\n%s", text)
	}
	for _, want := range []string{"&lt;sender@example.net&gt;", "<b>验证码</b>", "<code>123456</code>", "&amp; keep it private", "转发自", "original@example.org", "Next line"} {
		if !strings.Contains(text, want) {
			t.Errorf("formatted text does not contain %q: %q", want, text)
		}
	}
	if strings.Index(text, "<b>验证码</b>") > strings.Index(text, "<b>发件人</b>") {
		t.Errorf("expected verification code above sender metadata:\n%s", text)
	}
	for _, unwanted := range []string{"新邮件到达", "📄 <b>正文</b>", "\u200b", "\u200c", "\u034f", "\ufeff", "\n\n\n"} {
		if strings.Contains(text, unwanted) {
			t.Errorf("unexpected artifact %q in:\n%s", unwanted, text)
		}
	}
}

func TestSendForwardsPhotoAndDocument(t *testing.T) {
	var methods []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		methods = append(methods, r.URL.Path)
		if r.URL.Path != "/bottest-token/sendMessage" {
			if err := r.ParseMultipartForm(2 << 20); err != nil {
				t.Errorf("parse multipart form: %v", err)
			}
			if r.FormValue("chat_id") != "-100123" {
				t.Errorf("chat_id = %q", r.FormValue("chat_id"))
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()

	image := base64.StdEncoding.EncodeToString([]byte("png-data"))
	document := base64.StdEncoding.EncodeToString([]byte("pdf-data"))
	raw := []byte(fmt.Sprintf("MIME-Version: 1.0\r\nContent-Type: multipart/mixed; boundary=x\r\n\r\n"+
		"--x\r\nContent-Type: text/plain\r\n\r\nBody\r\n"+
		"--x\r\nContent-Type: image/png; name=photo.png\r\nContent-Disposition: attachment; filename=photo.png\r\nContent-Transfer-Encoding: base64\r\n\r\n%s\r\n"+
		"--x\r\nContent-Type: application/pdf; name=file.pdf\r\nContent-Disposition: attachment; filename=file.pdf\r\nContent-Transfer-Encoding: base64\r\n\r\n%s\r\n--x--\r\n", image, document))

	d := NewDispatcher("test-token", "-100123")
	d.apiBase = srv.URL
	d.client = srv.Client()
	err := d.send(context.Background(), storage.Message{Raw: raw})
	d.Close()
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"/bottest-token/sendMessage", "/bottest-token/sendPhoto", "/bottest-token/sendDocument"}
	if strings.Join(methods, ",") != strings.Join(want, ",") {
		t.Fatalf("methods = %v, want %v", methods, want)
	}
}

func TestFormatMessageCollapsesLongURLs(t *testing.T) {
	awsTrack := "https://email.awscloud.com/dc/MTEyLVRaTS03NjYAAAGI4S090K9Eo4Pq48FWvYYbEitPP3AmcuRNRYmQc7gUzJ9ifxaENzkGoj-EK4?a=1&b=2"
	parenURL := "https://example.com/path/very-long-segment-123456789012345678901234567890"
	text := formatMessage(storage.Message{
		Address: "me@zzii.de",
		From:    "AWS <no-reply@aws.com>",
		Subject: "AWS Newsletter",
		Text:    "AWS on X: https://x.com/awscloud\nMy Account: " + awsTrack + "\nDocs: (" + parenURL + ").",
	})
	wantLink := `<a href="https://email.awscloud.com/dc/MTEyLVRaTS03NjYAAAGI4S090K9Eo4Pq48FWvYYbEitPP3AmcuRNRYmQc7gUzJ9ifxaENzkGoj-EK4?a=1&amp;b=2">email.awscloud.com/dc/…</a>`
	if !strings.Contains(text, wantLink) {
		t.Fatalf("collapsed link not found, got:\n%s", text)
	}
	if !strings.Contains(text, "AWS on X: https://x.com/awscloud") {
		t.Fatalf("short URL should stay intact, got:\n%s", text)
	}
	wantParen := `<a href="` + parenURL + `">example.com/path/…</a>).`
	if !strings.Contains(text, wantParen) {
		t.Fatalf("trailing punctuation should stay outside anchor, got:\n%s", text)
	}
}

func TestFormatMessageExpandableAndGracefulTruncation(t *testing.T) {
	short, truncShort := formatSingleMessage(storage.Message{}, "Hello concise mail.", false)
	if truncShort || !strings.Contains(short, "<blockquote>Hello concise mail.</blockquote>") {
		t.Fatalf("short body unexpected: trunc=%v\n%s", truncShort, short)
	}

	medium, truncMed := formatSingleMessage(storage.Message{}, strings.Repeat("Medium paragraph line with details.\n", 60), false)
	if truncMed || !strings.Contains(medium, "<blockquote expandable>") {
		t.Fatalf("medium body should use expandable quote without truncation: trunc=%v\n%s", truncMed, medium)
	}

	longURL := "https://email.awscloud.com/dc/MTEyLVRaTS03NjYAAAGI4S090" + strings.Repeat("AbCdEf0123", 25)
	var paras []string
	for i := 0; i < 60; i++ {
		paras = append(paras, fmt.Sprintf("Paragraph %02d summary line.\nMore details for item %02d here: %s", i, i, longURL))
	}
	longBody := strings.Join(paras, "\n\n")
	longMsg, truncLong := formatSingleMessage(storage.Message{Subject: "AWS Digest"}, longBody, true)
	if !truncLong {
		t.Fatal("expected long body to be truncated")
	}
	if !strings.Contains(longMsg, "<blockquote expandable>") || !strings.Contains(longMsg, "…</blockquote>") {
		t.Fatalf("expected expandable truncated blockquote, got:\n%s", longMsg)
	}
	if !strings.Contains(longMsg, "email.html") {
		t.Fatalf("expected email.html hint, got:\n%s", longMsg)
	}
	if strings.Count(longMsg, "<a href=") != strings.Count(longMsg, "</a>") {
		t.Fatalf("unbalanced anchor tags in truncated output:\n%s", longMsg)
	}
	if got := visibleUTF16Len(longMsg); got > maxMessageUTF16 {
		t.Fatalf("visible UTF-16 length = %d, exceeds %d", got, maxMessageUTF16)
	}

	stressBody := strings.Repeat("界&🚀", 2500)
	stressMsg, truncStress := formatSingleMessage(storage.Message{}, stressBody, false)
	if !truncStress {
		t.Fatal("expected dense stress body to be truncated")
	}
	if vis := visibleUTF16Len(stressMsg); vis > maxMessageUTF16 {
		t.Fatalf("stress visible UTF-16 = %d > %d", vis, maxMessageUTF16)
	}
	if len(stressMsg) > maxHTMLPayloadBytes {
		t.Fatalf("stress raw bytes = %d > %d", len(stressMsg), maxHTMLPayloadBytes)
	}
}

func TestSendLongEmailSendsFullBodyAttachment(t *testing.T) {
	runCase := func(t *testing.T, msg storage.Message, wantFilename, wantSubstr string) []byte {
		t.Helper()
		var methods []string
		var gotFilename string
		var gotFileData []byte
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			methods = append(methods, r.URL.Path)
			if r.URL.Path == "/bottest-token/sendDocument" {
				if err := r.ParseMultipartForm(4 << 20); err != nil {
					t.Fatalf("parse multipart: %v", err)
				}
				f, hdr, err := r.FormFile("document")
				if err != nil {
					t.Fatalf("form file: %v", err)
				}
				defer f.Close()
				gotFilename = hdr.Filename
				gotFileData, err = io.ReadAll(f)
				if err != nil {
					t.Fatalf("read file: %v", err)
				}
			}
			_, _ = w.Write([]byte(`{"ok":true}`))
		}))
		defer srv.Close()

		d := NewDispatcher("test-token", "-100123")
		d.apiBase = srv.URL
		d.client = srv.Client()
		err := d.send(context.Background(), msg)
		d.Close()
		if err != nil {
			t.Fatal(err)
		}
		if strings.Join(methods, ",") != "/bottest-token/sendMessage,/bottest-token/sendDocument" {
			t.Fatalf("methods = %v, want sendMessage + sendDocument", methods)
		}
		if gotFilename != wantFilename {
			t.Fatalf("attachment filename = %q, want %q", gotFilename, wantFilename)
		}
		if !strings.Contains(string(gotFileData), wantSubstr) {
			t.Fatalf("uploaded document missing %q", wantSubstr)
		}
		return gotFileData
	}

	t.Run("HTML email uploads email.html", func(t *testing.T) {
		longText := strings.Repeat("Long email paragraph line for preview cutoff testing.\n", 80)
		htmlBody := "<html><body><h1>Full Newsletter</h1><p>" + strings.Repeat("Details ", 400) + "UNIQUE_END_MARKER</p></body></html>"
		raw := []byte("From: news@example.com\r\nTo: box@example.com\r\nSubject: Digest\r\nMIME-Version: 1.0\r\nContent-Type: multipart/alternative; boundary=alt\r\n\r\n" +
			"--alt\r\nContent-Type: text/plain; charset=utf-8\r\n\r\n" + longText + "\r\n" +
			"--alt\r\nContent-Type: text/html; charset=utf-8\r\n\r\n" + htmlBody + "\r\n--alt--\r\n")
		data := runCase(t, storage.Message{Raw: raw}, "email.html", "UNIQUE_END_MARKER")
		if !strings.HasPrefix(string(data), "<!doctype html><meta charset=\"utf-8\">\n") {
			t.Fatalf("expected utf-8 meta prefix in email.html, got prefix %q", string(data[:min(len(data), 64)]))
		}
	})

	t.Run("Plain text email uploads email.txt", func(t *testing.T) {
		longBody := strings.Repeat("Plain line content 0123456789.\n", 140) + "PLAIN_END_MARKER"
		data := runCase(t, storage.Message{Subject: "Plain Digest", Text: longBody}, "email.txt", "PLAIN_END_MARKER")
		if string(data) != longBody {
			t.Fatalf("email.txt content mismatch: len=%d want=%d", len(data), len(longBody))
		}
	})
}

func TestNotifyAndCloseConcurrent(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()

	d := NewDispatcher("tok", "1")
	d.apiBase = srv.URL
	d.client = srv.Client()

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for j := 0; j < 20; j++ {
				d.Notify(storage.Message{ID: fmt.Sprintf("%d-%d", id, j), Subject: "hi"})
			}
		}(i)
	}
	d.Close()
	d.Close()
	wg.Wait()
}

func TestSendRetriesOn429AndParsesError(t *testing.T) {
	var attempts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := attempts.Add(1)
		if n == 1 {
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"ok":false,"description":"Too Many Requests","parameters":{"retry_after":0}}`))
			return
		}
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()

	d := NewDispatcher("secret-token", "123")
	d.apiBase = srv.URL
	d.client = srv.Client()
	defer d.Close()

	if err := d.send(context.Background(), storage.Message{Subject: "Retry", Text: "ok"}); err != nil {
		t.Fatalf("expected retry to succeed, got %v", err)
	}
	if attempts.Load() != 2 {
		t.Fatalf("attempts = %d, want 2", attempts.Load())
	}
}
