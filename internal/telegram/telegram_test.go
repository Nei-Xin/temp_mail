package telegram

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"temp_mail/internal/storage"
)

func TestSendMessage(t *testing.T) {
	var got struct {
		ChatID string `json:"chat_id"`
		Text   string `json:"text"`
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
	if got.ChatID != "-100123" {
		t.Fatalf("chat_id = %q", got.ChatID)
	}
	for _, want := range []string{"box@example.com", "sender@example.net", "验证码", "123456"} {
		if !strings.Contains(got.Text, want) {
			t.Errorf("text does not contain %q: %q", want, got.Text)
		}
	}
}

func TestFormatMessageTruncatesByRune(t *testing.T) {
	text := formatMessage(storage.Message{Text: strings.Repeat("邮", 5000)})
	if got := len([]rune(text)); got != maxMessageRunes {
		t.Fatalf("message rune count = %d, want %d", got, maxMessageRunes)
	}
	if !strings.HasSuffix(text, "...") {
		t.Fatal("truncated message should end with ellipsis")
	}
}
