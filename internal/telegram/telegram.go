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

// Dispatcher asynchronously forwards incoming mail to one Telegram chat.
type Dispatcher struct {
	token   string
	chatID  string
	apiBase string
	client  *http.Client
	queue   chan storage.Message
	mu      sync.RWMutex
	closed  bool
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

// Notify queues a message without delaying SMTP delivery. If the queue is full
// or the dispatcher is already closed, only the notification is dropped.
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
		err := d.send(ctx, msg)
		cancel()
		if err != nil {
			log.Printf("telegram notification failed for message id=%s: %v", msg.ID, err)
		}
	}
}

func (d *Dispatcher) send(ctx context.Context, msg storage.Message) error {
	parsed, parseErr := mailutil.ParseMessage(msg.Raw)
	body := msg.Text
	if parsedBody := parsed.PlainText(); parsedBody != "" {
		// MIME parsing handles nested and HTML-only messages more reliably than
		// pre-extracted text alone.
		body = parsedBody
	}
	if body == "" {
		body = msg.Snippet
	}

	for _, text := range formatMessages(msg, body) {
		payload := struct {
			ChatID                string `json:"chat_id"`
			Text                  string `json:"text"`
			ParseMode             string `json:"parse_mode"`
			DisableWebPagePreview bool   `json:"disable_web_page_preview"`
		}{
			ChatID:                d.chatID,
			Text:                  text,
			ParseMode:             "HTML",
			DisableWebPagePreview: true,
		}
		if err := d.postJSON(ctx, "sendMessage", payload); err != nil {
			return err
		}
	}

	if parseErr != nil && len(msg.Raw) > 0 {
		log.Printf("telegram MIME parsing failed for message id=%s: %v", msg.ID, parseErr)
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
	return d.doAPIRequest(ctx, method, "application/json", body)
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
	caption := "📎 <b>" + html.EscapeString(mailutil.TruncateRunes(attachment.Filename, 900)) + "</b>"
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
	return d.doAPIRequest(ctx, method, writer.FormDataContentType(), body.Bytes())
}

type apiError struct {
	statusCode  int
	status      string
	description string
	retryAfter  time.Duration
}

func (e *apiError) Error() string {
	if e.description != "" {
		return fmt.Sprintf("Telegram API returned %s: %s", e.status, e.description)
	}
	return fmt.Sprintf("Telegram API returned %s", e.status)
}

func (e *apiError) retryable() bool {
	return e.statusCode == http.StatusTooManyRequests || e.statusCode >= http.StatusInternalServerError
}

func (d *Dispatcher) doAPIRequest(ctx context.Context, method, contentType string, bodyBytes []byte) error {
	url := strings.TrimRight(d.apiBase, "/") + "/bot" + d.token + "/" + method

	for attempt := 0; attempt <= maxRetryAttempts; attempt++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(bodyBytes))
		if err != nil {
			return d.redactError(err)
		}
		req.Header.Set("Content-Type", contentType)

		resp, err := d.client.Do(req)
		if err != nil {
			redacted := fmt.Errorf("request failed: %s", d.redactString(err.Error()))
			if attempt < maxRetryAttempts && ctx.Err() == nil {
				if waitErr := waitContext(ctx, backoffDuration(attempt, 0)); waitErr != nil {
					return redacted
				}
				continue
			}
			return redacted
		}

		apiErr := d.consumeResponse(resp)
		if apiErr == nil {
			return nil
		}

		var tgErr *apiError
		if errors.As(apiErr, &tgErr) && tgErr.retryable() && attempt < maxRetryAttempts {
			wait := backoffDuration(attempt, tgErr.retryAfter)
			if waitErr := waitContext(ctx, wait); waitErr != nil {
				return apiErr
			}
			continue
		}
		return apiErr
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
		statusCode:  resp.StatusCode,
		status:      resp.Status,
		description: d.redactString(parsed.Description),
		retryAfter:  time.Duration(parsed.Parameters.RetryAfter) * time.Second,
	}
}

func (d *Dispatcher) redactError(err error) error {
	if err == nil {
		return nil
	}
	return errors.New(d.redactString(err.Error()))
}

func (d *Dispatcher) redactString(s string) string {
	if d.token == "" {
		return s
	}
	return strings.ReplaceAll(s, d.token, "[REDACTED]")
}

func backoffDuration(attempt int, retryAfter time.Duration) time.Duration {
	if retryAfter > 0 {
		if retryAfter > maxRetryAfterWait {
			return maxRetryAfterWait
		}
		return retryAfter
	}
	return time.Duration(500<<attempt) * time.Millisecond
}

func waitContext(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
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
	address := mailutil.TruncateRunes(msg.Address, 200)
	from := mailutil.TruncateRunes(msg.From, 200)

	text := fmt.Sprintf(
		"📬 <b>新邮件到达</b>\n\n"+
			"📥 <b>收件人</b>\n<code>%s</code>\n\n"+
			"👤 <b>发件人</b>\n%s\n\n"+
			"📝 <b>主题</b>\n%s",
		html.EscapeString(address),
		html.EscapeString(from),
		html.EscapeString(subject),
	)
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
	firstPrefix := "\n\n📄 <b>正文</b>\n<blockquote>"
	continuationPrefix := "📄 <b>正文（续）</b>\n<blockquote>"
	result := make([]string, 0, 2)
	remaining := body
	for remaining != "" {
		prefix := continuationPrefix
		base := ""
		if len(result) == 0 {
			prefix = firstPrefix
			base = text
		}
		budget := maxMessageUTF16 - utf16Len(base+prefix+suffix)
		chunk, rest := takeEscapedChunk(remaining, budget)
		result = append(result, base+prefix+html.EscapeString(chunk)+suffix)
		remaining = rest
	}
	return result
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

// takeEscapedChunk limits the escaped HTML payload by UTF-16 code units because
// Telegram counts 4096 characters in UTF-16 and entities such as '&amp;' expand.
func takeEscapedChunk(text string, budget int) (string, string) {
	runes := []rune(text)
	used := 0
	end := 0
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
