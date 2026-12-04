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

type AttachmentMeta struct {
	Index       int    `json:"index"`
	Filename    string `json:"filename"`
	ContentType string `json:"contentType"`
	Size        int    `json:"size"`
	SizeText    string `json:"sizeText"`
	Inline      bool   `json:"inline"`
	URL         string `json:"url"`
}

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

	escLocal, escID := url.PathEscape(local), url.PathEscape(msg.ID)
	attachments := make([]AttachmentMeta, 0, len(parsed.Attachments))
	for i, att := range parsed.Attachments {
		attachments = append(attachments, AttachmentMeta{
			Index: i, Filename: att.Filename, ContentType: att.ContentType,
			Size: len(att.Data), SizeText: formatFileSize(len(att.Data)), Inline: att.Inline,
			URL: fmt.Sprintf("/api/messages/%s/%s/attachments/%d", escLocal, escID, i),
		})
	}

	detail := MessageDetail{
		Message: msg, To: to, ReplyTo: headers["Reply-To"], MessageID: headers["Message-Id"],
		TextContent: textContent, Attachments: attachments,
		RawURL:  fmt.Sprintf("/api/messages/%s/%s?format=raw", escLocal, escID),
		ViewURL: fmt.Sprintf("/view/%s/%s", escLocal, escID),
	}
	if parsed.HTML != "" {
		htmlCID := embedCIDImages(parsed.HTML, parsed.Attachments)
		detail.HasExternalImages = externalImgRefRe.MatchString(htmlCID)
		detail.HTML = injectHTMLSafety(htmlCID, false, false)
		detail.HTMLDark = injectHTMLSafety(htmlCID, false, true)
		if detail.HasExternalImages {
			detail.HTMLExternal = injectHTMLSafety(htmlCID, true, false)
			detail.HTMLExternalDark = injectHTMLSafety(htmlCID, true, true)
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
	subject, from := detail.Subject, detail.From
	if subject == "" {
		subject = "(无主题)"
	}
	if from == "" {
		from = "(未知发件人)"
	}
	to := detail.To
	if to == "" {
		to = detail.Address
	}
	forwardedFrom := ""
	if detail.ForwardedFrom != "" {
		forwardedFrom = `<span class="meta-label">转发自</span><span id="forwarded-from-value" class="meta-value">` + html.EscapeString(detail.ForwardedFrom) + `</span>`
	}

	activeView := "raw"
	if detail.TextContent != "" {
		activeView = "text"
	}
	if detail.HTML != "" {
		activeView = "html"
	}

	var tabs, views strings.Builder
	addTab := func(name, label string) {
		sel, cls, ti := activeView == name, "", "-1"
		if sel {
			cls, ti = " active", "0"
		}
		fmt.Fprintf(&tabs, `<button type="button" id="tab-%s" role="tab" aria-selected="%t" aria-controls="view-%s" tabindex="%s" class="view-tab%s" data-view="%s">%s</button>`,
			name, sel, name, ti, cls, name, label)
	}
	activeCls := func(name string) string {
		if activeView == name {
			return " active"
		}
		return ""
	}

	var variants htmlVariantsPayload
	if detail.HTML != "" {
		addTab("html", "HTML 正文")
		variants = htmlVariantsPayload{Light: detail.HTML, Dark: detail.HTMLDark, External: detail.HTMLExternal, ExternalDark: detail.HTMLExternalDark}
		fmt.Fprintf(&views, `<section id="view-html" role="tabpanel" aria-labelledby="tab-html" aria-hidden="%t" class="message-view%s"><iframe id="html-frame" title="HTML 邮件正文" srcdoc="%s" sandbox=""></iframe></section>`,
			activeView != "html", activeCls("html"), escapeHTMLAttr(detail.HTML))
	}
	if detail.TextContent != "" {
		addTab("text", "纯文本")
		fmt.Fprintf(&views, `<section id="view-text" role="tabpanel" aria-labelledby="tab-text" aria-hidden="%t" class="message-view%s"><pre id="plain-content" class="text-content">%s</pre></section>`,
			activeView != "text", activeCls("text"), html.EscapeString(detail.TextContent))
	}
	addTab("raw", "原始邮件")
	fmt.Fprintf(&views, `<section id="view-raw" role="tabpanel" aria-labelledby="tab-raw" aria-hidden="%t" class="message-view%s"><pre id="raw-content" class="text-content raw-content" data-url="%s">切换到此标签后加载原始邮件…</pre></section>`,
		activeView != "raw", activeCls("raw"), escapeHTMLAttr(detail.RawURL))

	verification := ""
	if detail.VerificationCode != "" {
		verification = fmt.Sprintf(`<button type="button" class="code-chip" data-copy-target="verification-code"><span class="code-chip-label">验证码</span><strong id="verification-code">%s</strong><span class="code-chip-hint">点击复制</span></button>`, html.EscapeString(detail.VerificationCode))
	}
	attachmentsHTML := ""
	if len(detail.Attachments) > 0 {
		var items strings.Builder
		for _, att := range detail.Attachments {
			kind := "附件"
			if strings.HasPrefix(att.ContentType, "image/") {
				kind = "图片"
			}
			fmt.Fprintf(&items, `<a class="attachment-item" href="%s" download><span class="attachment-icon" aria-hidden="true">📎</span><span class="attachment-info"><strong>%s</strong><small>%s · %s</small></span><span class="attachment-download">↓</span></a>`,
				escapeHTMLAttr(att.URL), html.EscapeString(att.Filename), kind, html.EscapeString(att.SizeText))
		}
		attachmentsHTML = `<section class="attachments-box"><div class="attachment-list">` + items.String() + `</div></section>`
	}

	extBar, htmlToggle := "", ""
	if detail.HasExternalImages {
		extBar = `<div id="external-image-bar" class="external-image-bar"><span>已拦截外部图片，以保护发件追踪隐私</span><button type="button" id="toggle-external-images" class="btn btn-sm btn-secondary">加载外部图片</button></div>`
	}
	if detail.HTML != "" {
		htmlToggle = `<button type="button" id="toggle-html-mode" class="btn btn-sm btn-ghost" title="切换邮件正文画布亮/暗模式">暗色护眼</button>`
	}

	var variantsBuf bytes.Buffer
	enc := json.NewEncoder(&variantsBuf)
	enc.SetEscapeHTML(true)
	_ = enc.Encode(variants)

	return strings.NewReplacer(
		"{{TITLE}}", html.EscapeString(subject), "{{LOCAL}}", escapeHTMLAttr(url.QueryEscape(local)),
		"{{SUBJECT}}", html.EscapeString(subject), "{{FROM}}", html.EscapeString(from),
		"{{TO}}", html.EscapeString(to), "{{FORWARDED_FROM}}", forwardedFrom,
		"{{TIME}}", detail.CreatedAt.Format("2006-01-02 15:04:05"), "{{VERIFICATION}}", verification,
		"{{ATTACHMENTS}}", attachmentsHTML, "{{EXTERNAL_IMAGE_BAR}}", extBar,
		"{{HTML_MODE_TOGGLE}}", htmlToggle, "{{TABS}}", tabs.String(), "{{VIEWS}}", views.String(),
		"{{RAW_URL}}", escapeHTMLAttr(detail.RawURL), "{{HTML_VARIANTS_JSON}}", strings.TrimSpace(variantsBuf.String()),
	).Replace(string(tplBytes))
}

func embedCIDImages(htmlContent string, attachments []mailutil.Attachment) string {
	for _, att := range attachments {
		if att.ContentID == "" || !strings.HasPrefix(att.ContentType, "image/") || len(att.Data) > 5<<20 {
			continue
		}
		dataURI := "data:" + att.ContentType + ";base64," + base64.StdEncoding.EncodeToString(att.Data)
		htmlContent = regexp.MustCompile(`(?i)cid:`+regexp.QuoteMeta(att.ContentID)).ReplaceAllLiteralString(htmlContent, dataURI)
	}
	return htmlContent
}

func injectHTMLSafety(htmlContent string, allowExternalImages, darkMode bool) string {
	cleaned := baseTagRe.ReplaceAllString(cspMetaRe.ReplaceAllString(htmlContent, ""), "")
	imgSrc, hideCSS := "data:", `img[src^="http://"],img[src^="https://"],img[src^="//"]{display:none!important}`
	if allowExternalImages {
		imgSrc, hideCSS = "data: https: http:", ""
	}
	cspMeta := fmt.Sprintf(`<meta http-equiv="Content-Security-Policy" content="default-src 'none'; img-src %s; style-src 'unsafe-inline'; font-src data:">`, imgSrc)
	modeCSS := `:root{color-scheme: light}html,body{background:#fff;color:#2c2c30}a{color:#5b7aa6}`
	if darkMode {
		modeCSS = `:root{color-scheme: dark}html,body{background:#1b1d21!important;color:#e4e6eb!important}body,div,section,article,main,header,footer,table,tr,td,th,p,span,li,h1,h2,h3,h4,h5,h6{background:transparent!important;color:#e4e6eb!important;border-color:rgba(255,255,255,.09)!important}a{color:#89a8d0!important}pre,code{background:rgba(255,255,255,.055)!important;color:#e4e6eb!important;border-radius:6px;padding:2px 6px}img{border-radius:4px}table{border-collapse:collapse}`
	}
	baseCSS := `html,body{margin:0;padding:18px 20px;font-family:-apple-system,BlinkMacSystemFont,"Segoe UI",Roboto,"PingFang SC","Microsoft YaHei",sans-serif;line-height:1.65;overflow-wrap:anywhere}img{max-width:100%;height:auto}table{max-width:100%}pre,code{font-family:ui-monospace,SFMono-Regular,Menlo,Monaco,Consolas,monospace;max-width:100%;overflow-x:auto}`
	inj := cspMeta + "\n<style>\n" + modeCSS + baseCSS + hideCSS + "\n</style>\n"
	if loc := headCloseRe.FindStringIndex(cleaned); loc != nil {
		return cleaned[:loc[0]] + inj + cleaned[loc[0]:]
	}
	if loc := bodyOpenRe.FindStringIndex(cleaned); loc != nil {
		return cleaned[:loc[0]] + inj + cleaned[loc[0]:]
	}
	return inj + cleaned
}

func formatFileSize(size int) string {
	const u = 1024
	if size < u {
		return fmt.Sprintf("%d B", size)
	}
	if size < u*u {
		return fmt.Sprintf("%.1f KB", float64(size)/u)
	}
	return fmt.Sprintf("%.1f MB", float64(size)/(u*u))
}

func escapeHTMLAttr(s string) string {
	return strings.NewReplacer("\n", "&#10;", "\r", "&#13;").Replace(html.EscapeString(s))
}
