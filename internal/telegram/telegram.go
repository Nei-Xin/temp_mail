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
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"temp_mail/internal/mailutil"
	"temp_mail/internal/storage"
)

const (
	defaultAPIBase      = "https://api.telegram.org"
	maxMessageUTF16     = 4096
	maxPreviewUTF16     = 3600
	expandableMinUTF16  = 240
	expandableMinLines  = 5
	longURLThreshold    = 60
	maxInlineLinks      = 40
	maxInlineURLLen     = 2048
	maxHTMLPayloadBytes = 24 << 10
	maxRetryAttempts    = 2
	maxRetryAfterWait   = 15 * time.Second
)

var (
	urlTokenRe    = regexp.MustCompile("https?://[^\\s<>\"\\x60]+")
	htmlCharsetRe = regexp.MustCompile(`(?i)<meta[^>]+charset\s*=`)
	multiBlankRe  = regexp.MustCompile(`\n{3,}`)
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
	hasHTML := strings.TrimSpace(parsed.HTML) != ""
	text, truncated := formatSingleMessage(msg, body, hasHTML)
	payload, err := json.Marshal(map[string]any{
		"chat_id": d.chatID, "text": text, "parse_mode": "HTML", "disable_web_page_preview": true,
	})
	if err != nil {
		return err
	}
	if err := d.doAPIRequest(ctx, "sendMessage", "application/json", payload); err != nil {
		return err
	}
	if truncated {
		bodyAtt := buildFullBodyAttachment(body, parsed.HTML, hasHTML)
		if err := d.postFile(ctx, "sendDocument", "document", bodyAtt, "📄 <b>完整邮件正文</b>"); err != nil {
			log.Printf("telegram full-body attachment failed for message id=%s: %v", msg.ID, err)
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

func buildFullBodyAttachment(body, rawHTML string, hasHTML bool) mailutil.Attachment {
	if !hasHTML {
		return mailutil.Attachment{Filename: "email.txt", ContentType: "text/plain; charset=utf-8", Data: []byte(body)}
	}
	content := rawHTML
	if !htmlCharsetRe.MatchString(content) {
		content = "<!doctype html><meta charset=\"utf-8\">\n" + content
	}
	return mailutil.Attachment{Filename: "email.html", ContentType: "text/html; charset=utf-8", Data: []byte(content)}
}

func (d *Dispatcher) sendAttachment(ctx context.Context, att mailutil.Attachment) error {
	if (att.ContentType == "image/jpeg" || att.ContentType == "image/png") && len(att.Data) <= 10<<20 {
		if err := d.postFile(ctx, "sendPhoto", "photo", att, ""); err == nil {
			return nil
		}
	}
	return d.postFile(ctx, "sendDocument", "document", att, "")
}

func (d *Dispatcher) postFile(ctx context.Context, method, field string, att mailutil.Attachment, caption string) error {
	if caption == "" {
		caption = "📎 <b>" + html.EscapeString(mailutil.TruncateRunes(att.Filename, 900)) + "</b>"
	}
	var body bytes.Buffer
	w := multipart.NewWriter(&body)
	_ = w.WriteField("chat_id", d.chatID)
	_ = w.WriteField("caption", caption)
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
	endpoint := strings.TrimRight(d.apiBase, "/") + "/bot" + d.token + "/" + method
	for attempt := 0; attempt <= maxRetryAttempts; attempt++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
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
	text, _ := formatSingleMessage(msg, body, false)
	return text
}

func formatSingleMessage(msg storage.Message, body string, hasHTML bool) (string, bool) {
	subject := mailutil.TruncateRunes(msg.Subject, 200)
	if subject == "" {
		subject = "(无主题)"
	}
	header := "✉️ <b>" + html.EscapeString(subject) + "</b>"
	code := msg.VerificationCode
	if code == "" {
		code = mailutil.FindVerificationCode(subject, body)
	}
	if code != "" {
		header += "\n🔑 <b>验证码</b>  <code>" + html.EscapeString(code) + "</code>"
	}
	header += fmt.Sprintf("\n\n<b>发件人</b>  %s\n<b>收件人</b>  <code>%s</code>",
		html.EscapeString(mailutil.TruncateRunes(msg.From, 200)),
		html.EscapeString(mailutil.TruncateRunes(msg.Address, 200)))
	if msg.ForwardedFrom != "" {
		header += "\n<b>转发自</b>  <code>" + html.EscapeString(mailutil.TruncateRunes(msg.ForwardedFrom, 200)) + "</code>"
	}

	normalized := normalizeBody(body)
	if normalized == "" {
		return header, false
	}

	footer := "\n\n📎 <i>完整全文已附在下方（email.txt）</i>"
	if hasHTML {
		footer = "\n\n📎 <i>完整排版已附在下方（email.html）</i>"
	}
	lead := "\n\n"
	headerVis := visibleUTF16Len(header + lead)
	footerVis := visibleUTF16Len(footer)
	budget := max(min(maxPreviewUTF16, maxMessageUTF16-headerVis-footerVis-8), 64)
	htmlBudget := max(maxHTMLPayloadBytes-len(header)-len(lead)-len(footer)-64, 1024)

	previewHTML, truncated := formatBodyPreview(normalized, budget, htmlBudget)
	out := header + lead + previewHTML
	if truncated {
		out += footer
	}
	return out, truncated
}

func normalizeBody(body string) string {
	s := strings.ReplaceAll(strings.ReplaceAll(body, "\r\n", "\n"), "\r", "\n")
	s = strings.Map(func(r rune) rune {
		switch r {
		case '\u00ad', '\u034f', '\u200b', '\u200c', '\u200d', '\ufeff':
			return -1
		case '\u00a0':
			return ' '
		default:
			return r
		}
	}, s)
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		lines[i] = strings.TrimRight(l, " \t")
	}
	return strings.TrimSpace(multiBlankRe.ReplaceAllString(strings.Join(lines, "\n"), "\n\n"))
}

type pieceKind uint8

const (
	pieceChar pieceKind = iota
	pieceNewline
	pieceSpace
	pieceLink
)

type bodyPiece struct {
	html string
	vis  int
	kind pieceKind
}

func formatBodyPreview(body string, visBudget, htmlBudget int) (string, bool) {
	pieces, totalVis, totalBytes, lineCount := tokenizeBody(body)
	if totalVis <= visBudget && totalBytes <= htmlBudget {
		openTag := "<blockquote>"
		if totalVis > expandableMinUTF16 || lineCount >= expandableMinLines {
			openTag = "<blockquote expandable>"
		}
		var sb strings.Builder
		sb.Grow(totalBytes + len(openTag) + len("</blockquote>"))
		sb.WriteString(openTag)
		for _, p := range pieces {
			sb.WriteString(p.html)
		}
		sb.WriteString("</blockquote>")
		return sb.String(), false
	}

	limitVis := max(visBudget-1, 1) // reserve 1 UTF-16 unit for ellipsis
	paraCut, lineCut, spaceCut, exactCut := -1, -1, -1, 0
	vis, bytesUsed := 0, 0
	for i, p := range pieces {
		if i > 0 {
			if p.kind == pieceNewline {
				if pieces[i-1].kind == pieceNewline && vis >= limitVis*40/100 {
					paraCut = i - 1
				} else if vis >= limitVis*50/100 {
					lineCut = i
				}
			} else if p.kind == pieceSpace && vis >= limitVis*65/100 {
				spaceCut = i
			}
		}
		if vis+p.vis > limitVis || bytesUsed+len(p.html) > htmlBudget {
			break
		}
		vis += p.vis
		bytesUsed += len(p.html)
		exactCut = i + 1
	}

	cut := exactCut
	switch {
	case paraCut > 0:
		cut = paraCut
	case lineCut > 0:
		cut = lineCut
	case spaceCut > 0:
		cut = spaceCut
	}
	for cut > 0 && (pieces[cut-1].kind == pieceNewline || pieces[cut-1].kind == pieceSpace) {
		cut--
	}

	var sb strings.Builder
	sb.WriteString("<blockquote expandable>")
	for _, p := range pieces[:cut] {
		sb.WriteString(p.html)
	}
	sb.WriteString("…</blockquote>")
	return sb.String(), true
}

func tokenizeBody(body string) (pieces []bodyPiece, totalVis, totalBytes, lineCount int) {
	appendPlain := func(s string) {
		for _, r := range s {
			kind := pieceChar
			if r == '\n' {
				kind = pieceNewline
				lineCount++
			} else if r == ' ' || r == '\t' {
				kind = pieceSpace
			}
			esc := html.EscapeString(string(r))
			v := runeUTF16(r)
			pieces = append(pieces, bodyPiece{html: esc, vis: v, kind: kind})
			totalVis += v
			totalBytes += len(esc)
		}
	}

	last, links := 0, 0
	for _, loc := range urlTokenRe.FindAllStringIndex(body, -1) {
		if loc[0] > last {
			appendPlain(body[last:loc[0]])
		}
		cleaned, trail := trimURLPunctuation(body[loc[0]:loc[1]])
		if utf8.RuneCountInString(cleaned) > longURLThreshold {
			label := shortURLLabel(cleaned)
			hStr := html.EscapeString(label)
			if links < maxInlineLinks && len(cleaned) <= maxInlineURLLen {
				links++
				hStr = `<a href="` + html.EscapeString(cleaned) + `">` + hStr + `</a>`
			}
			v := utf16Len(label)
			pieces = append(pieces, bodyPiece{html: hStr, vis: v, kind: pieceLink})
			totalVis += v
			totalBytes += len(hStr)
		} else {
			appendPlain(cleaned)
		}
		appendPlain(trail)
		last = loc[1]
	}
	if last < len(body) {
		appendPlain(body[last:])
	}
	return pieces, totalVis, totalBytes, lineCount
}

func trimURLPunctuation(raw string) (string, string) {
	cut := len(raw)
	for cut > 0 {
		b := raw[cut-1]
		if strings.IndexByte(".,;:!?]}'\"", b) >= 0 || (b == ')' && strings.Count(raw[:cut], "(") < strings.Count(raw[:cut], ")")) {
			cut--
			continue
		}
		break
	}
	return raw[:cut], raw[cut:]
}

func shortURLLabel(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil || u.Host == "" {
		return mailutil.TruncateRunes(rawURL, 36)
	}
	label := u.Host
	if p := strings.Trim(u.Path, "/"); p != "" {
		seg, _, hasMore := strings.Cut(p, "/")
		if utf8.RuneCountInString(seg) <= 16 {
			label += "/" + seg
			if hasMore || u.RawQuery != "" {
				label += "/…"
			}
		} else {
			label += "/…"
		}
	} else if u.RawQuery != "" {
		label += "/…"
	}
	return mailutil.TruncateRunes(label, 42)
}

func visibleUTF16Len(htmlStr string) int {
	n, inTag := 0, false
	var text strings.Builder
	for i := 0; i < len(htmlStr); i++ {
		switch htmlStr[i] {
		case '<':
			if text.Len() > 0 {
				n += utf16Len(html.UnescapeString(text.String()))
				text.Reset()
			}
			inTag = true
		case '>':
			inTag = false
		default:
			if !inTag {
				text.WriteByte(htmlStr[i])
			}
		}
	}
	if text.Len() > 0 {
		n += utf16Len(html.UnescapeString(text.String()))
	}
	return n
}

func runeUTF16(r rune) int {
	if r > 0xFFFF {
		return 2
	}
	return 1
}

func utf16Len(s string) int {
	n := 0
	for _, r := range s {
		n += runeUTF16(r)
	}
	return n
}
