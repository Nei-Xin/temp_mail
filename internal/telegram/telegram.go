package telegram

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"html"
	"log"
	"mime/multipart"
	"net/http"
	"strings"
	"sync"
	"time"

	"temp_mail/internal/mailutil"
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
		client:  &http.Client{Timeout: 60 * time.Second},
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
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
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
		ParseMode             string `json:"parse_mode"`
		DisableWebPagePreview bool   `json:"disable_web_page_preview"`
	}{
		ChatID:                d.chatID,
		Text:                  formatMessage(msg),
		ParseMode:             "HTML",
		DisableWebPagePreview: true,
	}

	if err := d.postJSON(ctx, "sendMessage", payload); err != nil {
		return err
	}

	parsed, err := mailutil.ParseMessage(msg.Raw)
	if err != nil && len(msg.Raw) > 0 {
		log.Printf("telegram attachment parsing failed for message id=%s: %v", msg.ID, err)
		return nil
	}
	for index, attachment := range parsed.Attachments {
		if err := d.sendAttachment(ctx, attachment); err != nil {
			log.Printf("telegram attachment failed for message id=%s attachment=%d filename=%q: %v", msg.ID, index, attachment.Filename, err)
		}
	}
	return nil
}

func (d *Dispatcher) postJSON(ctx context.Context, method string, payload any) error {
	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	url := strings.TrimRight(d.apiBase, "/") + "/bot" + d.token + "/" + method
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

func (d *Dispatcher) sendAttachment(ctx context.Context, attachment mailutil.Attachment) error {
	isPhoto := (attachment.ContentType == "image/jpeg" || attachment.ContentType == "image/png") && len(attachment.Data) <= 10*1024*1024
	if isPhoto {
		if err := d.postFile(ctx, "sendPhoto", "photo", attachment); err == nil {
			return nil
		}
	}
	return d.postFile(ctx, "sendDocument", "document", attachment)
}

func (d *Dispatcher) postFile(ctx context.Context, method, field string, attachment mailutil.Attachment) error {
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	if err := writer.WriteField("chat_id", d.chatID); err != nil {
		return err
	}
	caption := "📎 <b>" + html.EscapeString(truncateRunes(attachment.Filename, 900)) + "</b>"
	if err := writer.WriteField("caption", caption); err != nil {
		return err
	}
	if err := writer.WriteField("parse_mode", "HTML"); err != nil {
		return err
	}
	part, err := writer.CreateFormFile(field, attachment.Filename)
	if err != nil {
		return err
	}
	if _, err := part.Write(attachment.Data); err != nil {
		return err
	}
	if err := writer.Close(); err != nil {
		return err
	}

	url := strings.TrimRight(d.apiBase, "/") + "/bot" + d.token + "/" + method
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, &body)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", writer.FormDataContentType())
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
	subject := truncateRunes(msg.Subject, 300)
	if subject == "" {
		subject = "(无主题)"
	}
	body := msg.Text
	if body == "" {
		body = msg.Snippet
	}
	body = truncateRunes(body, 2800)
	address := truncateRunes(msg.Address, 300)
	from := truncateRunes(msg.From, 300)

	text := fmt.Sprintf(
		"📬 <b>新邮件到达</b>\n\n"+
			"📥 <b>收件人</b>\n<code>%s</code>\n\n"+
			"👤 <b>发件人</b>\n%s\n\n"+
			"📝 <b>主题</b>\n%s",
		html.EscapeString(address),
		html.EscapeString(from),
		html.EscapeString(subject),
	)
	if code := mailutil.FindVerificationCode(subject, body); code != "" {
		text += "\n\n🔐 <b>验证码</b>\n<code>" + html.EscapeString(code) + "</code>"
	}
	if body != "" {
		text += "\n\n📄 <b>正文预览</b>\n<blockquote>" + html.EscapeString(body) + "</blockquote>"
	}
	return text
}

func truncateRunes(s string, max int) string {
	runes := []rune(s)
	if len(runes) <= max {
		return s
	}
	return string(runes[:max-3]) + "..."
}
