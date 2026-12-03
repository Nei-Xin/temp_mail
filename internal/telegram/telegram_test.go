package telegram

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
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
		Text:          "Code: 123456 & keep it private",
	})
	for _, want := range []string{"&lt;sender@example.net&gt;", "<b>验证码</b>", "<code>123456</code>", "&amp; keep it private", "转发自", "original@example.org"} {
		if !strings.Contains(text, want) {
			t.Errorf("formatted text does not contain %q: %q", want, text)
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

func TestFormatMessageTruncatesByUTF16(t *testing.T) {
	body := strings.Repeat("界&🚀", 2500)
	texts := formatMessages(storage.Message{}, body)
	for index, text := range texts {
		if got := utf16Len(text); got > maxMessageUTF16 {
			t.Fatalf("message %d UTF-16 count = %d, exceeds %d", index, got, maxMessageUTF16)
		}
	}
	joined := strings.Join(texts, "")
	if strings.Count(joined, "🚀") != 2500 || strings.Count(joined, "&amp;") != 2500 {
		t.Fatal("split messages should retain the complete body")
	}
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
