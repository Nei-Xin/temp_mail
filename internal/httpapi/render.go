package httpapi

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"html"
	"net/url"
	"regexp"
	"strings"

	"temp_mail/internal/mailutil"
	"temp_mail/internal/storage"
)

var (
	headCloseRe      = regexp.MustCompile(`(?i)</head>`)
	bodyOpenRe       = regexp.MustCompile(`(?i)<body\b`)
	cspMetaRe        = regexp.MustCompile(`(?is)<meta\b[^>]*http-equiv\s*=\s*["']?content-security-policy["']?[^>]*>`)
	baseTagRe        = regexp.MustCompile(`(?is)<base\b[^>]*>`)
	externalImgRefRe = regexp.MustCompile(`(?i)(?:src|background|poster)\s*=\s*["']?\s*(?:https?:|//)|url\s*\(\s*["']?\s*(?:https?:|//)`)
)

// AttachmentMeta describes a downloadable email attachment in API responses.
type AttachmentMeta struct {
	Index       int    `json:"index"`
	Filename    string `json:"filename"`
	ContentType string `json:"contentType"`
	Size        int    `json:"size"`
	SizeText    string `json:"sizeText"`
	Inline      bool   `json:"inline"`
	URL         string `json:"url"`
}

// MessageDetail contains parsed bodies, sanitized HTML variants, and attachments.
type MessageDetail struct {
	storage.Message
	To                string           `json:"to"`
	ReplyTo           string           `json:"replyTo,omitempty"`
	MessageID         string           `json:"messageId,omitempty"`
	HTML              string           `json:"html,omitempty"`
	HTMLDark          string           `json:"htmlDark,omitempty"`
	HTMLExternal      string           `json:"htmlExternal,omitempty"`
	HTMLExternalDark  string           `json:"htmlExternalDark,omitempty"`
	HasExternalImages bool             `json:"hasExternalImages"`
	TextContent       string           `json:"textContent"`
	Attachments       []AttachmentMeta `json:"attachments"`
	RawURL            string           `json:"rawUrl"`
	ViewURL           string           `json:"viewUrl"`
}

type htmlVariantsPayload struct {
	Light        string `json:"light,omitempty"`
	Dark         string `json:"dark,omitempty"`
	External     string `json:"external,omitempty"`
	ExternalDark string `json:"externalDark,omitempty"`
}

func buildMessageDetail(msg storage.Message, local, _ string) MessageDetail {
	parsed, _ := mailutil.ParseMessage(msg.Raw)
	headers := parsed.Headers
	if headers == nil {
		headers = map[string]string{}
	}

	textContent := parsed.Text
	if textContent == "" {
		textContent = msg.Text
	}
	plainForCode := parsed.PlainText()
	if plainForCode == "" {
		plainForCode = textContent
	}

	subject := msg.Subject
	if subject == "" {
		subject = headers["Subject"]
	}
	if msg.VerificationCode == "" {
		msg.VerificationCode = mailutil.FindVerificationCode(subject, plainForCode)
	}

	to := headers["To"]
	if to == "" {
		to = msg.Address
	}

	escapedLocal := url.PathEscape(local)
	escapedID := url.PathEscape(msg.ID)
	rawURL := fmt.Sprintf("/api/messages/%s/%s?format=raw", escapedLocal, escapedID)
	viewURL := fmt.Sprintf("/view/%s/%s", escapedLocal, escapedID)

	attachments := make([]AttachmentMeta, 0, len(parsed.Attachments))
	for i, att := range parsed.Attachments {
		attachments = append(attachments, AttachmentMeta{
			Index:       i,
			Filename:    att.Filename,
			ContentType: att.ContentType,
			Size:        len(att.Data),
			SizeText:    formatFileSize(len(att.Data)),
			Inline:      att.Inline,
			URL:         fmt.Sprintf("/api/messages/%s/%s/attachments/%d", escapedLocal, escapedID, i),
		})
	}

	detail := MessageDetail{
		Message:     msg,
		To:          to,
		ReplyTo:     headers["Reply-To"],
		MessageID:   headers["Message-Id"],
		TextContent: textContent,
		Attachments: attachments,
		RawURL:      rawURL,
		ViewURL:     viewURL,
	}

	if parsed.HTML != "" {
		htmlWithCID := embedCIDImages(parsed.HTML, parsed.Attachments)
		detail.HasExternalImages = externalImgRefRe.MatchString(htmlWithCID)
		detail.HTML = injectHTMLSafety(htmlWithCID, false, false)
		detail.HTMLDark = injectHTMLSafety(htmlWithCID, false, true)
		if detail.HasExternalImages {
			detail.HTMLExternal = injectHTMLSafety(htmlWithCID, true, false)
			detail.HTMLExternalDark = injectHTMLSafety(htmlWithCID, true, true)
		}
		detail.HasHTML = true
	}

	return detail
}

func renderMessageDetailPage(msg storage.Message, local, domain string) string {
	detail := buildMessageDetail(msg, local, domain)

	tplBytes, err := webFS.ReadFile("web/detail.html")
	if err != nil {
		return "<!doctype html><meta charset=\"utf-8\"><title>Error</title><p>Template unavailable</p>"
	}

	subject := detail.Subject
	if subject == "" {
		subject = "(无主题)"
	}
	from := detail.From
	if from == "" {
		from = "(未知发件人)"
	}
	to := detail.To
	if to == "" {
		to = detail.Address
	}

	forwardedFrom := ""
	if detail.ForwardedFrom != "" {
		forwardedFrom = `<span class="meta-label">转发自</span><span id="forwarded-from-value" class="meta-value">` + escapeHTML(detail.ForwardedFrom) + `</span>`
	}

	activeView := "raw"
	if detail.TextContent != "" {
		activeView = "text"
	}
	if detail.HTML != "" {
		activeView = "html"
	}

	var tabs strings.Builder
	var views strings.Builder
	addTab := func(name, label string) {
		selected := activeView == name
		activeClass := ""
		tabIndex := "-1"
		if selected {
			activeClass = " active"
			tabIndex = "0"
		}
		fmt.Fprintf(
			&tabs,
			`<button type="button" id="tab-%s" role="tab" aria-selected="%t" aria-controls="view-%s" tabindex="%s" class="view-tab%s" data-view="%s">%s</button>`,
			name, selected, name, tabIndex, activeClass, name, label,
		)
	}

	variants := htmlVariantsPayload{}
	if detail.HTML != "" {
		addTab("html", "HTML 正文")
		activeClass := ""
		if activeView == "html" {
			activeClass = " active"
		}
		variants = htmlVariantsPayload{
			Light:        detail.HTML,
			Dark:         detail.HTMLDark,
			External:     detail.HTMLExternal,
			ExternalDark: detail.HTMLExternalDark,
		}
		fmt.Fprintf(
			&views,
			`<section id="view-html" role="tabpanel" aria-labelledby="tab-html" aria-hidden="%t" class="message-view%s"><iframe id="html-frame" title="HTML 邮件正文" srcdoc="%s" sandbox=""></iframe></section>`,
			activeView != "html", activeClass, escapeHTMLAttr(detail.HTML),
		)
	}

	if detail.TextContent != "" {
		addTab("text", "纯文本")
		activeClass := ""
		if activeView == "text" {
			activeClass = " active"
		}
		fmt.Fprintf(
			&views,
			`<section id="view-text" role="tabpanel" aria-labelledby="tab-text" aria-hidden="%t" class="message-view%s"><pre id="plain-content" class="text-content">%s</pre></section>`,
			activeView != "text", activeClass, escapeHTML(detail.TextContent),
		)
	}

	addTab("raw", "原始邮件")
	rawClass := ""
	if activeView == "raw" {
		rawClass = " active"
	}
	fmt.Fprintf(
		&views,
		`<section id="view-raw" role="tabpanel" aria-labelledby="tab-raw" aria-hidden="%t" class="message-view%s"><pre id="raw-content" class="text-content raw-content" data-url="%s">切换到此标签后加载原始邮件…</pre></section>`,
		activeView != "raw", rawClass, escapeHTMLAttr(detail.RawURL),
	)

	verification := ""
	if detail.VerificationCode != "" {
		verification = fmt.Sprintf(
			`<button type="button" class="code-chip" data-copy-target="verification-code"><span class="code-chip-label">验证码</span><strong id="verification-code">%s</strong><span class="code-chip-hint">点击复制</span></button>`,
			escapeHTML(detail.VerificationCode),
		)
	}

	attachmentsHTML := ""
	if len(detail.Attachments) > 0 {
		var items strings.Builder
		for _, att := range detail.Attachments {
			kind := "附件"
			if strings.HasPrefix(att.ContentType, "image/") {
				kind = "图片"
			}
			fmt.Fprintf(
				&items,
				`<a class="attachment-item" href="%s" download><span class="attachment-icon" aria-hidden="true"><svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="m21.44 11.05-9.19 9.19a6 6 0 0 1-8.49-8.49l8.57-8.57A4 4 0 1 1 18 8.84l-8.59 8.57a2 2 0 0 1-2.83-2.83l8.49-8.48"/></svg></span><span class="attachment-info"><strong>%s</strong><small>%s · %s</small></span><span class="attachment-download">下载</span></a>`,
				escapeHTMLAttr(att.URL), escapeHTML(att.Filename), kind, escapeHTML(att.SizeText),
			)
		}
		attachmentsHTML = fmt.Sprintf(
			`<section class="attachments-box"><div class="attachments-title"><strong>附件</strong><span>%d 个</span></div><div class="attachment-list">%s</div></section>`,
			len(detail.Attachments), items.String(),
		)
	}

	externalImageBar := ""
	if detail.HasExternalImages {
		externalImageBar = `<div id="external-image-bar" class="external-image-bar"><span>已拦截外部图片，以保护发件追踪隐私</span><button type="button" id="toggle-external-images" class="btn btn-sm btn-secondary">加载外部图片</button></div>`
	}

	htmlModeToggle := ""
	if detail.HTML != "" {
		htmlModeToggle = `<button type="button" id="toggle-html-mode" class="btn btn-sm btn-ghost" title="切换邮件正文画布亮/暗模式">暗色护眼</button>`
	}

	var variantsBuf bytes.Buffer
	enc := json.NewEncoder(&variantsBuf)
	enc.SetEscapeHTML(true)
	_ = enc.Encode(variants)

	return strings.NewReplacer(
		"{{TITLE}}", escapeHTML(subject),
		"{{LOCAL}}", escapeHTMLAttr(url.QueryEscape(local)),
		"{{SUBJECT}}", escapeHTML(subject),
		"{{FROM}}", escapeHTML(from),
		"{{TO}}", escapeHTML(to),
		"{{FORWARDED_FROM}}", forwardedFrom,
		"{{TIME}}", detail.CreatedAt.Format("2006-01-02 15:04:05"),
		"{{VERIFICATION}}", verification,
		"{{ATTACHMENTS}}", attachmentsHTML,
		"{{EXTERNAL_IMAGE_BAR}}", externalImageBar,
		"{{HTML_MODE_TOGGLE}}", htmlModeToggle,
		"{{TABS}}", tabs.String(),
		"{{VIEWS}}", views.String(),
		"{{RAW_URL}}", escapeHTMLAttr(detail.RawURL),
		"{{HTML_VARIANTS_JSON}}", strings.TrimSpace(variantsBuf.String()),
	).Replace(string(tplBytes))
}

func embedCIDImages(htmlContent string, attachments []mailutil.Attachment) string {
	for _, attachment := range attachments {
		if attachment.ContentID == "" || !strings.HasPrefix(attachment.ContentType, "image/") || len(attachment.Data) > 5*1024*1024 {
			continue
		}
		dataURI := "data:" + attachment.ContentType + ";base64," + base64.StdEncoding.EncodeToString(attachment.Data)
		pattern := regexp.MustCompile(`(?i)cid:` + regexp.QuoteMeta(attachment.ContentID))
		htmlContent = pattern.ReplaceAllLiteralString(htmlContent, dataURI)
	}
	return htmlContent
}

// injectHTMLSafety injects an unbypassable Content-Security-Policy meta tag and
// readable presentation styles into email HTML using case-insensitive tag lookup.
func injectHTMLSafety(htmlContent string, allowExternalImages, darkMode bool) string {
	cleaned := cspMetaRe.ReplaceAllString(htmlContent, "")
	cleaned = baseTagRe.ReplaceAllString(cleaned, "")

	imgSrc := "data:"
	hideExternalCSS := `img[src^="http://"], img[src^="https://"], img[src^="//"] { display: none !important; }`
	if allowExternalImages {
		imgSrc = "data: https: http:"
		hideExternalCSS = ""
	}

	cspMeta := fmt.Sprintf(
		`<meta http-equiv="Content-Security-Policy" content="default-src 'none'; img-src %s; style-src 'unsafe-inline'; font-src data:">`,
		imgSrc,
	)

	var themeCSS string
	if darkMode {
		themeCSS = `<style>
:root { color-scheme: dark; }
html, body {
  background-color: #0f1115 !important;
  color: #e4e4e7 !important;
  margin: 0;
  padding: 20px 24px;
  font-family: -apple-system, BlinkMacSystemFont, "Segoe UI", Roboto, "PingFang SC", "Microsoft YaHei", sans-serif;
  line-height: 1.65;
  overflow-wrap: anywhere;
}
body, div, section, article, main, header, footer, table, tr, td, th, p, span, li, h1, h2, h3, h4, h5, h6 {
  background-color: transparent !important;
  color: #e4e4e7 !important;
  border-color: rgba(255, 255, 255, 0.14) !important;
}
a { color: #818cf8 !important; text-decoration: underline; }
pre, code {
  background: rgba(255, 255, 255, 0.06) !important;
  color: #e4e4e7 !important;
  border-radius: 6px;
  padding: 2px 6px;
  font-family: ui-monospace, SFMono-Regular, Menlo, Monaco, Consolas, monospace;
}
img { max-width: 100%; height: auto; border-radius: 4px; }
table { max-width: 100%; border-collapse: collapse; }
` + hideExternalCSS + `
</style>`
	} else {
		themeCSS = `<style>
:root { color-scheme: light; }
html, body {
  background-color: #ffffff;
  color: #0f172a;
  margin: 0;
  padding: 20px 24px;
  font-family: -apple-system, BlinkMacSystemFont, "Segoe UI", Roboto, "PingFang SC", "Microsoft YaHei", sans-serif;
  line-height: 1.65;
  overflow-wrap: anywhere;
}
a { color: #4f46e5; }
img { max-width: 100%; height: auto; }
table { max-width: 100%; }
pre, code {
  font-family: ui-monospace, SFMono-Regular, Menlo, Monaco, Consolas, monospace;
  max-width: 100%;
  overflow-x: auto;
}
` + hideExternalCSS + `
</style>`
	}

	injection := cspMeta + "\n" + themeCSS + "\n"

	if loc := headCloseRe.FindStringIndex(cleaned); loc != nil {
		return cleaned[:loc[0]] + injection + cleaned[loc[0]:]
	}
	if loc := bodyOpenRe.FindStringIndex(cleaned); loc != nil {
		return cleaned[:loc[0]] + injection + cleaned[loc[0]:]
	}
	return injection + cleaned
}

func formatFileSize(size int) string {
	const unit = 1024
	if size < unit {
		return fmt.Sprintf("%d B", size)
	}
	if size < unit*unit {
		return fmt.Sprintf("%.1f KB", float64(size)/unit)
	}
	return fmt.Sprintf("%.1f MB", float64(size)/(unit*unit))
}

func escapeHTML(s string) string {
	return html.EscapeString(s)
}

func escapeHTMLAttr(s string) string {
	s = html.EscapeString(s)
	s = strings.ReplaceAll(s, "\n", "&#10;")
	s = strings.ReplaceAll(s, "\r", "&#13;")
	return s
}
