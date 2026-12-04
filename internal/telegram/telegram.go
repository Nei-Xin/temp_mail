package telegram

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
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
	defaultAPIBase    = "https://api.telegram.org"
	maxMessageUTF16   = 4096
	maxRetryAttempts  = 2
	maxRetryAfterWait = 15 * time.Second
)

type Dispatcher struct {
	token, chatID, apiBase string
	client                 *http.Client
	queue                  chan storage.Message
	mu                     sync.RWMutex
	closed                 bool
	wg                     sync.WaitGroup
	once                   sync.Once
}

func NewDispatcher(token, chatID string) *Dispatcher {
	d := &Dispatcher{
		token: token, chatID: chatID, apiBase: defaultAPIBase,
		client: &http.Client{Timeout: 60 * time.Second}, queue: make(chan storage.Message, 100),
	}
	d.wg.Add(1)
	go d.run()
	return d
}

func (d *Dispatcher) Notify(msg storage.Message) {
	d.mu.RLock()
	defer d.mu.RUnlock()
	if d.closed {
		return
	}
	select {
	case d.queue <- msg:
	default:
		log.Printf("telegram notification queue full; dropped message id=%s", msg.ID)
	}
}

func (d *Dispatcher) Close() {
	d.once.Do(func() {
		d.mu.Lock()
		d.closed = true
		close(d.queue)
		d.mu.Unlock()
		d.wg.Wait()
	})
}

func (d *Dispatcher) run() {
	defer d.wg.Done()
	for msg := range d.queue {
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		if err := d.send(ctx, msg); err != nil {
			log.Printf("telegram notification failed for message id=%s: %v", msg.ID, err)
		}
		cancel()
	}
}

func (d *Dispatcher) send(ctx context.Context, msg storage.Message) error {
	parsed, parseErr := mailutil.ParseMessage(msg.Raw)
	body := parsed.PlainText()
	if body == "" {
		body = msg.Text
	}
	if body == "" {
		body = msg.Snippet
	}
	for _, text := range formatMessages(msg, body) {
		payload, err := json.Marshal(map[string]any{
			"chat_id": d.chatID, "text": text, "parse_mode": "HTML", "disable_web_page_preview": true,
		})
		if err != nil {
			return err
		}
		if err := d.doAPIRequest(ctx, "sendMessage", "application/json", payload); err != nil {
			return err
		}
	}
	if parseErr != nil && len(msg.Raw) > 0 {
		log.Printf("telegram MIME parsing failed for message id=%s: %v", msg.ID, parseErr)
		return nil
	}
	for i, att := range parsed.Attachments {
		if err := d.sendAttachment(ctx, att); err != nil {
			log.Printf("telegram attachment failed for message id=%s attachment=%d filename=%q: %v", msg.ID, i, att.Filename, err)
		}
	}
	return nil
}

func (d *Dispatcher) sendAttachment(ctx context.Context, att mailutil.Attachment) error {
	if (att.ContentType == "image/jpeg" || att.ContentType == "image/png") && len(att.Data) <= 10<<20 {
		if err := d.postFile(ctx, "sendPhoto", "photo", att); err == nil {
			return nil
		}
	}
	return d.postFile(ctx, "sendDocument", "document", att)
}

func (d *Dispatcher) postFile(ctx context.Context, method, field string, att mailutil.Attachment) error {
	var body bytes.Buffer
	w := multipart.NewWriter(&body)
	_ = w.WriteField("chat_id", d.chatID)
	_ = w.WriteField("caption", "📎 <b>"+html.EscapeString(mailutil.TruncateRunes(att.Filename, 900))+"</b>")
	_ = w.WriteField("parse_mode", "HTML")
	part, err := w.CreateFormFile(field, att.Filename)
	if err != nil {
		return err
	}
	if _, err := part.Write(att.Data); err != nil {
		return err
	}
	if err := w.Close(); err != nil {
		return err
	}
	return d.doAPIRequest(ctx, method, w.FormDataContentType(), body.Bytes())
}

type apiError struct {
	code        int
	status, msg string
	retryAfter  time.Duration
}

func (e *apiError) Error() string {
	if e.msg != "" {
		return fmt.Sprintf("Telegram API returned %s: %s", e.status, e.msg)
	}
	return fmt.Sprintf("Telegram API returned %s", e.status)
}

func (d *Dispatcher) redact(s string) string {
	if d.token == "" {
		return s
	}
	return strings.ReplaceAll(s, d.token, "[REDACTED]")
}

func (d *Dispatcher) doAPIRequest(ctx context.Context, method, contentType string, body []byte) error {
	url := strings.TrimRight(d.apiBase, "/") + "/bot" + d.token + "/" + method
	for attempt := 0; attempt <= maxRetryAttempts; attempt++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
		if err != nil {
			return errors.New(d.redact(err.Error()))
		}
		req.Header.Set("Content-Type", contentType)
		resp, err := d.client.Do(req)
		var retryWait time.Duration
		if err != nil {
			err = fmt.Errorf("request failed: %s", d.redact(err.Error()))
			retryWait = time.Duration(500<<attempt) * time.Millisecond
		} else {
			err = d.consumeResponse(resp)
			if err == nil {
				return nil
			}
			var tgErr *apiError
			if errors.As(err, &tgErr) && (tgErr.code == http.StatusTooManyRequests || tgErr.code >= 500) {
				retryWait = min(max(tgErr.retryAfter, time.Duration(500<<attempt)*time.Millisecond), maxRetryAfterWait)
			}
		}
		if retryWait == 0 || attempt == maxRetryAttempts {
			return err
		}
		timer := time.NewTimer(retryWait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return err
		case <-timer.C:
		}
	}
	return nil
}

func (d *Dispatcher) consumeResponse(resp *http.Response) error {
	defer resp.Body.Close()
	snippet, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	_, _ = io.Copy(io.Discard, resp.Body)
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return nil
	}
	var parsed struct {
		Description string `json:"description"`
		Parameters  struct {
			RetryAfter int `json:"retry_after"`
		} `json:"parameters"`
	}
	_ = json.Unmarshal(snippet, &parsed)
	return &apiError{
		code: resp.StatusCode, status: resp.Status, msg: d.redact(parsed.Description),
		retryAfter: time.Duration(parsed.Parameters.RetryAfter) * time.Second,
	}
}

func formatMessage(msg storage.Message) string {
	body := msg.Text
	if body == "" {
		body = msg.Snippet
	}
	return formatMessages(msg, body)[0]
}

func formatMessages(msg storage.Message, body string) []string {
	subject := mailutil.TruncateRunes(msg.Subject, 200)
	if subject == "" {
		subject = "(无主题)"
	}
	text := fmt.Sprintf("📬 <b>新邮件到达</b>\n\n📥 <b>收件人</b>\n<code>%s</code>\n\n👤 <b>发件人</b>\n%s\n\n📝 <b>主题</b>\n%s",
		html.EscapeString(mailutil.TruncateRunes(msg.Address, 200)),
		html.EscapeString(mailutil.TruncateRunes(msg.From, 200)),
		html.EscapeString(subject))
	if msg.ForwardedFrom != "" {
		text += "\n\n↪️ <b>转发自</b>\n<code>" + html.EscapeString(mailutil.TruncateRunes(msg.ForwardedFrom, 200)) + "</code>"
	}
	code := msg.VerificationCode
	if code == "" {
		code = mailutil.FindVerificationCode(subject, body)
	}
	if code != "" {
		text += "\n\n🔐 <b>验证码</b>\n<code>" + html.EscapeString(code) + "</code>"
	}
	if strings.TrimSpace(body) == "" {
		return []string{text}
	}

	const suffix = "</blockquote>"
	var out []string
	for remaining := body; remaining != ""; {
		prefix, base := "📄 <b>正文（续）</b>\n<blockquote>", ""
		if len(out) == 0 {
			prefix, base = "\n\n📄 <b>正文</b>\n<blockquote>", text
		}
		chunk, rest := takeEscapedChunk(remaining, maxMessageUTF16-utf16Len(base+prefix+suffix))
		out = append(out, base+prefix+html.EscapeString(chunk)+suffix)
		remaining = rest
	}
	return out
}

func utf16Len(s string) int {
	n := 0
	for _, r := range s {
		if r > 0xFFFF {
			n += 2
		} else {
			n++
		}
	}
	return n
}

func takeEscapedChunk(text string, budget int) (string, string) {
	runes, used, end := []rune(text), 0, 0
	for end < len(runes) {
		cost := utf16Len(html.EscapeString(string(runes[end])))
		if end > 0 && used+cost > budget {
			break
		}
		used += cost
		end++
	}
	return string(runes[:end]), string(runes[end:])
}
