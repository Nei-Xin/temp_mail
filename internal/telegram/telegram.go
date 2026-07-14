package telegram

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"

	"temp_mail/internal/storage"
)

const (
	defaultAPIBase  = "https://api.telegram.org"
	maxMessageRunes = 4096
)

// Dispatcher asynchronously forwards incoming mail to one Telegram chat.
type Dispatcher struct {
	token   string
	chatID  string
	apiBase string
	client  *http.Client
	queue   chan storage.Message
	wg      sync.WaitGroup
	once    sync.Once
}

func NewDispatcher(token, chatID string) *Dispatcher {
	d := &Dispatcher{
		token:   token,
		chatID:  chatID,
		apiBase: defaultAPIBase,
		client:  &http.Client{Timeout: 10 * time.Second},
		queue:   make(chan storage.Message, 100),
	}
	d.wg.Add(1)
	go d.run()
	return d
}

// Notify queues a message without delaying SMTP delivery. If the queue is full,
// the email remains stored and only its Telegram notification is dropped.
func (d *Dispatcher) Notify(msg storage.Message) {
	select {
	case d.queue <- msg:
	default:
		log.Printf("telegram notification queue full; dropped message id=%s", msg.ID)
	}
}

func (d *Dispatcher) Close() {
	d.once.Do(func() {
		close(d.queue)
		d.wg.Wait()
	})
}

func (d *Dispatcher) run() {
	defer d.wg.Done()
	for msg := range d.queue {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		err := d.send(ctx, msg)
		cancel()
		if err != nil {
			log.Printf("telegram notification failed for message id=%s: %v", msg.ID, err)
		}
	}
}

func (d *Dispatcher) send(ctx context.Context, msg storage.Message) error {
	payload := struct {
		ChatID                string `json:"chat_id"`
		Text                  string `json:"text"`
		DisableWebPagePreview bool   `json:"disable_web_page_preview"`
	}{
		ChatID:                d.chatID,
		Text:                  formatMessage(msg),
		DisableWebPagePreview: true,
	}

	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	url := strings.TrimRight(d.apiBase, "/") + "/bot" + d.token + "/sendMessage"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := d.client.Do(req)
	if err != nil {
		return fmt.Errorf("request failed: %s", strings.ReplaceAll(err.Error(), d.token, "[REDACTED]"))
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("Telegram API returned %s", resp.Status)
	}
	return nil
}

func formatMessage(msg storage.Message) string {
	subject := msg.Subject
	if subject == "" {
		subject = "(无主题)"
	}
	body := msg.Text
	if body == "" {
		body = msg.Snippet
	}
	text := fmt.Sprintf("📬 收到新邮件\n收件人：%s\n发件人：%s\n主题：%s", msg.Address, msg.From, subject)
	if body != "" {
		text += "\n\n" + body
	}
	return truncateRunes(text, maxMessageRunes)
}

func truncateRunes(s string, max int) string {
	runes := []rune(s)
	if len(runes) <= max {
		return s
	}
	return string(runes[:max-3]) + "..."
}
