package httpapi

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"mime"
	"net/http"
	stdmail "net/mail"
	"regexp"
	"strconv"
	"strings"

	"temp_mail/internal/mailutil"
	"temp_mail/internal/smtpclient"
	"temp_mail/internal/storage"
)

func NewMux(store storage.Store, domain string, smtpClient *smtpclient.Client) http.Handler {
	mux := http.NewServeMux()

	// Static files
	mux.Handle("/static/", http.StripPrefix("/static/", http.FileServer(http.Dir("static"))))

	// API
	mux.HandleFunc("/api/address", func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodPost:
			local := r.URL.Query().Get("local")
			local = sanitizeLocal(local)
			created := store.CreateAddress(local)
			writeJSON(w, map[string]interface{}{
				"address":    fmt.Sprintf("%s@%s", created, domain),
				"local":      created,
				"ttl":        int(store.TTL().Minutes()),
				"ttlSeconds": int(store.TTL().Seconds()),
			})
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	})

	mux.HandleFunc("/api/messages/", func(w http.ResponseWriter, r *http.Request) {
		// /api/messages/{local} or /api/messages/{local}/{id}
		path := strings.TrimPrefix(r.URL.Path, "/api/messages/")
		parts := strings.Split(path, "/")
		if parts[0] == "" {
			http.NotFound(w, r)
			return
		}
		local := sanitizeLocal(parts[0])
		if len(parts) == 1 {
			msgs := store.List(local)
			writeJSON(w, msgs)
			return
		}
		id := parts[1]
		msg, ok := store.Get(local, id)
		if !ok {
			http.NotFound(w, r)
			return
		}
		if len(parts) == 4 && parts[2] == "attachments" {
			index, err := strconv.Atoi(parts[3])
			if err != nil {
				http.NotFound(w, r)
				return
			}
			parsed, err := mailutil.ParseMessage(msg.Raw)
			if err != nil || index < 0 || index >= len(parsed.Attachments) {
				http.NotFound(w, r)
				return
			}
			attachment := parsed.Attachments[index]
			w.Header().Set("Content-Type", attachment.ContentType)
			w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": attachment.Filename}))
			w.Header().Set("Content-Length", strconv.Itoa(len(attachment.Data)))
			w.Header().Set("X-Content-Type-Options", "nosniff")
			_, _ = w.Write(attachment.Data)
			return
		}
		if len(parts) > 2 {
			http.NotFound(w, r)
			return
		}
		switch r.URL.Query().Get("format") {
		case "raw":
			w.Header().Set("Content-Type", "message/rfc822")
			_, _ = w.Write(msg.Raw)
		default:
			writeJSON(w, msg)
		}
	})

	// 发送邮件API
	mux.HandleFunc("/api/send", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}

		// 解析请求体
		var req struct {
			From    string   `json:"from"`    // 发件人本地部分（如 "test"），将拼接域名
			To      []string `json:"to"`      // 收件人列表（完整邮箱地址）
			Subject string   `json:"subject"` // 邮件主题
			Body    string   `json:"body"`    // 邮件正文
			HTML    string   `json:"html"`    // HTML正文（可选）
		}

		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			writeJSON(w, map[string]interface{}{
				"error": "无效的请求格式",
			})
			return
		}

		// 验证必填字段
		if req.From == "" {
			w.WriteHeader(http.StatusBadRequest)
			writeJSON(w, map[string]interface{}{
				"error": "发件人不能为空（请输入您创建的邮箱名称）",
			})
			return
		}

		if len(req.To) == 0 {
			w.WriteHeader(http.StatusBadRequest)
			writeJSON(w, map[string]interface{}{
				"error": "收件人不能为空",
			})
			return
		}

		if req.Subject == "" {
			w.WriteHeader(http.StatusBadRequest)
			writeJSON(w, map[string]interface{}{
				"error": "主题不能为空",
			})
			return
		}

		if req.Body == "" && req.HTML == "" {
			w.WriteHeader(http.StatusBadRequest)
			writeJSON(w, map[string]interface{}{
				"error": "邮件内容不能为空",
			})
			return
		}

		// 验证发件人邮箱是否存在
		fromLocal := sanitizeLocal(req.From)
		if fromLocal == "" {
			w.WriteHeader(http.StatusBadRequest)
			writeJSON(w, map[string]interface{}{
				"error": "发件人不能为空",
			})
			return
		}

		// 如果地址不存在，自动创建
		if !store.AddressExists(fromLocal) {
			store.CreateAddress(fromLocal)
			log.Printf("自动创建发件邮箱: %s@%s", fromLocal, domain)
		}

		// 构造完整的发件人地址
		fromAddr := fmt.Sprintf("%s@%s", fromLocal, domain)

		// 发送邮件
		msg := smtpclient.Message{
			From:    fromAddr,
			To:      req.To,
			Subject: req.Subject,
			Body:    req.Body,
			HTML:    req.HTML,
		}

		if err := smtpClient.Send(msg); err != nil {
			log.Printf("发送邮件失败 (from=%s): %v", fromAddr, err)
			w.WriteHeader(http.StatusInternalServerError)
			writeJSON(w, map[string]interface{}{
				"error": fmt.Sprintf("发送失败: %v", err),
			})
			return
		}

		log.Printf("邮件已发送: from=%s, to=%v, subject=%s", fromAddr, req.To, req.Subject)
		writeJSON(w, map[string]interface{}{
			"success": true,
			"message": "邮件已发送",
			"from":    fromAddr,
		})
	})

	// UI
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(indexHTML))
	})

	// Message detail page
	mux.HandleFunc("/view/", func(w http.ResponseWriter, r *http.Request) {
		// /view/{local}/{id}
		path := strings.TrimPrefix(r.URL.Path, "/view/")
		parts := strings.Split(path, "/")
		if len(parts) < 2 {
			http.NotFound(w, r)
			return
		}
		local := sanitizeLocal(parts[0])
		id := parts[1]

		msg, ok := store.Get(local, id)
		if !ok {
			http.NotFound(w, r)
			return
		}

		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(renderMessageDetailPage(msg, local, domain)))
	})

	return mux
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(v); err != nil {
		log.Printf("writeJSON: %v", err)
	}
}

func sanitizeLocal(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	s = strings.Trim(s, "@ ")
	if i := strings.IndexByte(s, '@'); i > 0 {
		s = s[:i]
	}
	if i := strings.IndexByte(s, '+'); i > 0 {
		s = s[:i]
	}
	if s == "" {
		return s
	}
	// allow [a-z0-9-.]
	b := strings.Builder{}
	for _, ch := range s {
		if (ch >= 'a' && ch <= 'z') || (ch >= '0' && ch <= '9') || ch == '-' || ch == '.' || ch == '_' {
			b.WriteRune(ch)
		}
	}
	return b.String()
}

func renderMessageDetailPage(msg storage.Message, local, domain string) string {
	parsed, parseErr := mailutil.ParseMessage(msg.Raw)
	htmlContent, textContent, headers := parsed.HTML, parsed.Text, parsed.Headers
	if parseErr != nil {
		htmlContent, textContent, headers = parseEmailContent(msg.Raw)
	}
	if textContent == "" {
		textContent = msg.Text
	}
	subject := msg.Subject
	if subject == "" {
		subject = "(无主题)"
	}
	from := msg.From
	if from == "" {
		from = headers["From"]
	}
	to := headers["To"]
	if to == "" {
		to = msg.Address
	}
	forwardedFrom := ""
	if msg.ForwardedFrom != "" {
		forwardedFrom = `<span class="meta-label">转发自</span><span id="forwarded-from-value" class="meta-value">` + escapeHTML(msg.ForwardedFrom) + `</span>`
	}

	activeView := "raw"
	if textContent != "" {
		activeView = "text"
	}
	if htmlContent != "" {
		activeView = "html"
	}

	var tabs strings.Builder
	var views strings.Builder
	addTab := func(name, label string) {
		active := ""
		if activeView == name {
			active = " active"
		}
		selected := active != ""
		tabIndex := "-1"
		if selected {
			tabIndex = "0"
		}
		fmt.Fprintf(&tabs, `<button type="button" id="tab-%s" role="tab" aria-selected="%t" aria-controls="view-%s" tabindex="%s" class="view-tab%s" data-view="%s" onclick="switchView('%s')">%s</button>`, name, selected, name, tabIndex, active, name, name, label)
	}
	if htmlContent != "" {
		addTab("html", "HTML 正文")
		htmlContent = embedCIDImages(htmlContent, parsed.Attachments)
		styledHTML := injectDarkThemeStyles(htmlContent)
		active := ""
		if activeView == "html" {
			active = " active"
		}
		fmt.Fprintf(&views, `<section id="view-html" role="tabpanel" aria-labelledby="tab-html" aria-hidden="%t" class="message-view%s"><iframe id="html-frame" title="HTML 邮件正文" srcdoc="%s" sandbox=""></iframe></section>`, active == "", active, escapeHTMLAttr(styledHTML))
	}
	if textContent != "" {
		addTab("text", "纯文本")
		active := ""
		if activeView == "text" {
			active = " active"
		}
		fmt.Fprintf(&views, `<section id="view-text" role="tabpanel" aria-labelledby="tab-text" aria-hidden="%t" class="message-view%s"><pre id="plain-content" class="text-content">%s</pre></section>`, active == "", active, escapeHTML(textContent))
	}
	addTab("raw", "原始邮件")
	rawActive := ""
	if activeView == "raw" {
		rawActive = " active"
	}
	rawURL := fmt.Sprintf("/api/messages/%s/%s?format=raw", local, msg.ID)
	fmt.Fprintf(&views, `<section id="view-raw" role="tabpanel" aria-labelledby="tab-raw" aria-hidden="%t" class="message-view%s"><pre id="raw-content" class="text-content raw-content" data-url="%s">切换到此标签后加载原始邮件…</pre></section>`, rawActive == "", rawActive, escapeHTMLAttr(rawURL))

	verification := ""
	if code := mailutil.FindVerificationCode(subject, textContent); code != "" {
		verification = fmt.Sprintf(`<button type="button" class="code-chip" onclick="copyElement('verification-code')"><span>验证码</span><strong id="verification-code">%s</strong><small>点击复制</small></button>`, escapeHTML(code))
	}

	attachmentsHTML := ""
	if len(parsed.Attachments) > 0 {
		var attachmentItems strings.Builder
		for index, attachment := range parsed.Attachments {
			kind := "附件"
			if strings.HasPrefix(attachment.ContentType, "image/") {
				kind = "图片"
			}
			url := fmt.Sprintf("/api/messages/%s/%s/attachments/%d", local, msg.ID, index)
			fmt.Fprintf(&attachmentItems, `<a class="attachment-item" href="%s" download><span class="attachment-icon">📎</span><span class="attachment-info"><strong>%s</strong><small>%s · %s</small></span><span class="attachment-download">下载</span></a>`, escapeHTMLAttr(url), escapeHTML(attachment.Filename), kind, formatFileSize(len(attachment.Data)))
		}
		attachmentsHTML = fmt.Sprintf(`<section class="attachments"><div class="attachments-title"><strong>附件</strong><span>%d 个</span></div><div class="attachment-list">%s</div></section>`, len(parsed.Attachments), attachmentItems.String())
	}

	return strings.NewReplacer(
		"{{TITLE}}", escapeHTML(subject),
		"{{LOCAL}}", escapeHTMLAttr(local),
		"{{SUBJECT}}", escapeHTML(subject),
		"{{FROM}}", escapeHTML(from),
		"{{TO}}", escapeHTML(to),
		"{{FORWARDED_FROM}}", forwardedFrom,
		"{{TIME}}", msg.CreatedAt.Format("2006-01-02 15:04:05"),
		"{{VERIFICATION}}", verification,
		"{{ATTACHMENTS}}", attachmentsHTML,
		"{{TABS}}", tabs.String(),
		"{{VIEWS}}", views.String(),
		"{{RAW_URL}}", escapeHTMLAttr(rawURL),
	).Replace(messageDetailTemplate)
}

func embedCIDImages(htmlContent string, attachments []mailutil.Attachment) string {
	for _, attachment := range attachments {
		if attachment.ContentID == "" || !strings.HasPrefix(attachment.ContentType, "image/") || len(attachment.Data) > 5*1024*1024 {
			continue
		}
		dataURI := "data:" + attachment.ContentType + ";base64," + base64.StdEncoding.EncodeToString(attachment.Data)
		pattern := regexp.MustCompile(`(?i)cid:` + regexp.QuoteMeta(attachment.ContentID))
		htmlContent = pattern.ReplaceAllString(htmlContent, dataURI)
	}
	return htmlContent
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

func parseEmailContent(raw []byte) (htmlContent, textContent string, headers map[string]string) {
	headers = make(map[string]string)

	if len(raw) == 0 {
		return "", "", headers
	}

	// Parse email using net/mail
	m, err := stdmail.ReadMessage(bytes.NewReader(raw))
	if err != nil {
		textContent = string(raw)
		return "", textContent, headers
	}

	// Extract and decode headers using mime.WordDecoder
	dec := new(mime.WordDecoder)
	for k := range m.Header {
		rawValue := m.Header.Get(k)
		// Decode MIME encoded-words (=?charset?encoding?text?=)
		if decoded, err := dec.DecodeHeader(rawValue); err == nil {
			headers[k] = decoded
		} else {
			headers[k] = rawValue
		}
	}

	// Read body
	body, err := io.ReadAll(m.Body)
	if err != nil {
		return "", "", headers
	}

	// Check Content-Transfer-Encoding and decode body
	contentTransferEncoding := strings.ToLower(m.Header.Get("Content-Transfer-Encoding"))
	decodedBody := body

	switch contentTransferEncoding {
	case "base64":
		if decoded, err := base64.StdEncoding.DecodeString(string(body)); err == nil {
			decodedBody = decoded
		}
	case "quoted-printable":
		// Quoted-printable decoding
		decodedBody = decodeQuotedPrintable(body)
	}

	bodyStr := string(decodedBody)

	// Check if it's multipart
	contentType := m.Header.Get("Content-Type")
	if strings.Contains(contentType, "multipart") {
		// Simple multipart parsing with encoding support
		htmlContent, textContent = parseMultipart(bodyStr, contentType)
	} else if strings.Contains(contentType, "text/html") {
		htmlContent = bodyStr
	} else {
		textContent = bodyStr
	}

	return htmlContent, textContent, headers
}

func parseMultipart(body, contentType string) (html, text string) {
	// Extract boundary
	boundary := ""
	if idx := strings.Index(contentType, "boundary="); idx >= 0 {
		boundary = contentType[idx+9:]
		boundary = strings.Trim(boundary, `"`)
		if idx2 := strings.IndexAny(boundary, "; \t\r\n"); idx2 >= 0 {
			boundary = boundary[:idx2]
		}
	}

	if boundary == "" {
		return "", body
	}

	parts := strings.Split(body, "--"+boundary)
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if part == "" || part == "--" {
			continue
		}

		// Split headers and body
		splitIdx := strings.Index(part, "\r\n\r\n")
		if splitIdx < 0 {
			splitIdx = strings.Index(part, "\n\n")
			if splitIdx < 0 {
				continue
			}
			splitIdx += 2
		} else {
			splitIdx += 4
		}

		headers := part[:splitIdx]
		content := part[splitIdx:]

		// Decode content based on Content-Transfer-Encoding
		if strings.Contains(headers, "base64") {
			content = strings.ReplaceAll(content, "\r\n", "")
			content = strings.ReplaceAll(content, "\n", "")
			if decoded, err := base64.StdEncoding.DecodeString(content); err == nil {
				content = string(decoded)
			}
		} else if strings.Contains(headers, "quoted-printable") {
			content = string(decodeQuotedPrintable([]byte(content)))
		}

		if strings.Contains(headers, "text/html") {
			html = content
		} else if strings.Contains(headers, "text/plain") && text == "" {
			text = content
		}
	}

	return html, text
}

// decodeQuotedPrintable decodes quoted-printable encoded text
func decodeQuotedPrintable(data []byte) []byte {
	var result bytes.Buffer
	i := 0
	for i < len(data) {
		if data[i] == '=' {
			if i+2 < len(data) {
				// Soft line break
				if data[i+1] == '\r' && data[i+2] == '\n' {
					i += 3
					continue
				}
				if data[i+1] == '\n' {
					i += 2
					continue
				}
				// Hex encoding
				if i+2 < len(data) {
					hex := string(data[i+1 : i+3])
					var b byte
					if _, err := fmt.Sscanf(hex, "%02X", &b); err == nil {
						result.WriteByte(b)
						i += 3
						continue
					}
				}
			}
			// Invalid encoding, keep the =
			result.WriteByte(data[i])
			i++
		} else {
			result.WriteByte(data[i])
			i++
		}
	}
	return result.Bytes()
}

func escapeHTML(s string) string {
	s = strings.ReplaceAll(s, "&", "&amp;")
	s = strings.ReplaceAll(s, "<", "&lt;")
	s = strings.ReplaceAll(s, ">", "&gt;")
	s = strings.ReplaceAll(s, "\"", "&quot;")
	s = strings.ReplaceAll(s, "'", "&#39;")
	return s
}

func escapeHTMLAttr(s string) string {
	s = escapeHTML(s)
	s = strings.ReplaceAll(s, "\n", "&#10;")
	s = strings.ReplaceAll(s, "\r", "&#13;")
	return s
}

// injectDarkThemeStyles 为HTML邮件内容注入暗色主题样式
func injectDarkThemeStyles(htmlContent string) string {
	darkThemeCSS := `<meta http-equiv="Content-Security-Policy" content="default-src 'none'; img-src data:; style-src 'unsafe-inline'; font-src data:">
	<style>
		body {
			background-color: rgba(5, 20, 5, 0.95) !important;
			color: #c0d0c0 !important;
			font-family: 'JetBrains Mono', 'Courier New', monospace !important;
			padding: 1.5rem !important;
			line-height: 1.6 !important;
		}
		* {
			color: #c0d0c0 !important;
			border-color: rgba(57, 255, 20, 0.3) !important;
		}
		a {
			color: #39ff14 !important;
			text-decoration: underline !important;
		}
		a:hover {
			color: #5fff5f !important;
		}
		table {
			border-collapse: collapse !important;
			background: rgba(0, 30, 0, 0.3) !important;
		}
		th, td {
			border: 1px solid rgba(57, 255, 20, 0.2) !important;
			padding: 0.5rem !important;
		}
		th {
			background: rgba(57, 255, 20, 0.1) !important;
			color: #39ff14 !important;
			font-weight: bold !important;
		}
		pre, code {
			background: rgba(0, 40, 0, 0.5) !important;
			border: 1px solid rgba(57, 255, 20, 0.2) !important;
			padding: 0.5rem !important;
			border-radius: 3px !important;
			color: #39ff14 !important;
		}
		img {
			filter: brightness(0.9) contrast(1.1) !important;
			border: 1px solid rgba(57, 255, 20, 0.2) !important;
		}
		img[src^="http://"], img[src^="https://"], img[src^="//"] {
			display: none !important;
		}
	</style>`

	// 尝试在 </head> 或 <body> 标签前插入样式
	if strings.Contains(strings.ToLower(htmlContent), "</head>") {
		htmlContent = strings.Replace(htmlContent, "</head>", darkThemeCSS+"</head>", 1)
	} else if strings.Contains(strings.ToLower(htmlContent), "<body") {
		htmlContent = strings.Replace(htmlContent, "<body", darkThemeCSS+"<body", 1)
	} else {
		// 如果没有标准HTML结构，直接在开头插入
		htmlContent = darkThemeCSS + htmlContent
	}

	return htmlContent
}

const indexHTML = `<!doctype html>
<html lang="zh-CN">
<head>
  <meta charset="utf-8" />
  <meta name="viewport" content="width=device-width, initial-scale=1" />
  <title>AlienMail | Interstellar Uplink</title>
  <link rel="icon" type="image/svg+xml" href="/static/favicon.svg">
  <link rel="preconnect" href="https://fonts.googleapis.com">
  <link rel="preconnect" href="https://fonts.gstatic.com" crossorigin>
  <link href="https://fonts.googleapis.com/css2?family=JetBrains+Mono:wght@400;600&family=Share+Tech+Mono&family=Orbitron:wght@500;700;900&display=swap" rel="stylesheet">
  <style>
    :root {
      /* 异形飞船配色：生物荧光绿 + 深空黑 */
      --alien-green: #39ff14;
      --alien-dim: rgba(57, 255, 20, 0.2);
      --alien-dark: #051005;
      --hud-border: rgba(57, 255, 20, 0.4);
      --text-main: #e0f0e0;
      --text-muted: #608060;
      --warning: #ff3333;
      --card-bg: rgba(5, 15, 5, 0.85);
    }

    /* 滚动条样式 */
    ::-webkit-scrollbar { width: 4px; height: 4px; }
    ::-webkit-scrollbar-track { background: transparent; }
    ::-webkit-scrollbar-thumb { background: var(--alien-dim); border-radius: 0; }
    ::-webkit-scrollbar-thumb:hover { background: var(--alien-green); }

    * { margin: 0; padding: 0; box-sizing: border-box; }
    .sr-only {
      position: absolute; width: 1px; height: 1px; padding: 0; margin: -1px;
      overflow: hidden; clip: rect(0, 0, 0, 0); white-space: nowrap; border: 0;
    }
    
    body {
      font-family: 'Share Tech Mono', monospace; /* 科技感字体 */
      background-color: #000;
      
      /* 飞船舷窗效果：深空背景 */
      background-image: 
        radial-gradient(circle at center, #0a1a0a 0%, #000 100%);
      
      height: 100vh; 
      overflow: hidden; /* 初始锁定，营造仪表盘感 */
      
      padding: 1rem;
      color: var(--text-main);
      display: flex;
      flex-direction: column;
      transition: height 0.3s ease;
    }
    
    /* 混合滚动模式 */
    body.scroll-mode {
      height: auto;
      min-height: 100vh;
      overflow-y: auto;
    }

    /* 星空粒子动画 */
    body::before {
      content: "";
      position: fixed;
      top: 0; left: 0; width: 100%; height: 100%;
      background-image: 
        radial-gradient(2px 2px at 20px 30px, #fff, rgba(0,0,0,0)),
        radial-gradient(2px 2px at 40px 70px, #fff, rgba(0,0,0,0)),
        radial-gradient(2px 2px at 50px 160px, #fff, rgba(0,0,0,0)),
        radial-gradient(2px 2px at 90px 40px, #fff, rgba(0,0,0,0)),
        radial-gradient(2px 2px at 130px 80px, #fff, rgba(0,0,0,0));
      background-size: 200px 200px;
      animation: warpSpeed 20s linear infinite;
      opacity: 0.4;
      pointer-events: none;
      z-index: -1;
    }
    
    /* 扫描线效果 */
    body::after {
      content: " ";
      display: block;
      position: fixed;
      top: 0; left: 0; bottom: 0; right: 0;
      background: linear-gradient(rgba(18, 16, 16, 0) 50%, rgba(0, 255, 0, 0.05) 50%);
      background-size: 100% 4px;
      z-index: 2;
      pointer-events: none;
    }

    @keyframes warpSpeed {
      from { transform: translateY(0); }
      to { transform: translateY(200px); }
    }

    .container {
      max-width: 800px;
      width: 100%;
      margin: 0 auto;
      height: 100%;
      display: flex;
      flex-direction: column;
      gap: 1.5rem;
      position: relative;
      z-index: 3;
    }
    
    .container.scroll-mode { height: auto; }

    .header {
      text-align: center;
      flex-shrink: 0;
      text-transform: uppercase;
    }
    .header h1 {
      font-family: 'Orbitron', sans-serif;
      font-size: 2rem;
      font-weight: 900;
      color: var(--alien-green);
      text-shadow: 0 0 15px var(--alien-green);
      letter-spacing: 2px;
      margin-bottom: 0.5rem;
    }
    .header p {
      color: var(--text-muted);
      font-size: 0.8rem;
      letter-spacing: 4px;
    }
    
    /* 异形飞船风格卡片 */
    .card {
      background: var(--card-bg);
      /* 全息玻璃质感 */
      backdrop-filter: blur(10px);
      border: 1px solid var(--hud-border);
      box-shadow: 0 0 20px rgba(57, 255, 20, 0.05), inset 0 0 30px rgba(57, 255, 20, 0.02);
      clip-path: polygon(
        0 0, 
        100% 0, 
        100% calc(100% - 20px), 
        calc(100% - 20px) 100%, 
        0 100%
      ); /* 切角设计 */
      position: relative;
    }
    
    /* 装饰性角落 */
    .card::before {
      content: '';
      position: absolute;
      bottom: 0; right: 0;
      width: 20px; height: 20px;
      border-bottom: 2px solid var(--alien-green);
      border-right: 2px solid var(--alien-green);
      clip-path: polygon(0 100%, 100% 0, 100% 100%);
    }

    .control-card {
      flex-shrink: 0;
      padding: 1.5rem;
    }

    .content-card {
      flex: 1; 
      min-height: 0;
      max-height: 500px;
      display: flex;
      flex-direction: column;
      padding: 0;
      transition: all 0.3s ease;
    }
    
    .content-card.auto-height {
      flex: none;
      height: auto;
      min-height: 500px;
      max-height: none;
      overflow: visible;
    }

    .card-header-strip {
      padding: 1rem 1.5rem;
      border-bottom: 1px solid var(--hud-border);
      background: rgba(57, 255, 20, 0.05);
      flex-shrink: 0;
    }
    
    /* 输入框：终端风格 */
    .create-section { display: flex; gap: 1rem; margin-bottom: 1.2rem; }
    .input-wrapper { flex: 1; position: relative; }
    
    input, textarea {
      width: 100%; padding: 0.8rem 1rem; font-size: 1rem;
      background: rgba(0, 20, 0, 0.6); 
      border: 1px solid var(--text-muted);
      color: var(--alien-green); 
      font-family: 'JetBrains Mono', monospace;
      transition: all 0.3s ease;
    }
    #local { text-transform: lowercase; }
    input:focus, textarea:focus {
      outline: none; border-color: var(--alien-green);
      box-shadow: 0 0 15px var(--alien-dim);
      background: rgba(0, 30, 0, 0.8);
    }
    input::placeholder, textarea::placeholder { color: rgba(57, 255, 20, 0.3); text-transform: none; }
    
    /* 按钮：全息按钮 */
    .btn {
      padding: 0.8rem 1.5rem; font-size: 0.9rem; font-weight: 700;
      border: 1px solid var(--alien-green);
      background: rgba(57, 255, 20, 0.1);
      color: var(--alien-green);
      cursor: pointer; transition: all 0.2s;
      font-family: 'Orbitron', sans-serif; 
      text-transform: uppercase; letter-spacing: 1px;
      clip-path: polygon(10px 0, 100% 0, 100% calc(100% - 10px), calc(100% - 10px) 100%, 0 100%, 0 10px);
    }
    .btn:hover {
      background: var(--alien-green);
      color: black;
      box-shadow: 0 0 20px var(--alien-green);
    }
    .btn:focus-visible, .tab:focus-visible, .message-item:focus-visible {
      outline: 2px solid #fff;
      outline-offset: 3px;
    }
    
    .address-display {
      background: rgba(0, 20, 0, 0.4); padding: 0.8rem 1rem;
      border: 1px dashed var(--text-muted);
      display: flex; align-items: center; justify-content: space-between; gap: 1rem;
    }
    .address-info { display: flex; flex-direction: column; overflow: hidden; }
    .address-label { font-size: 0.6rem; color: var(--text-muted); letter-spacing: 1px; margin-bottom: 0.2rem; }
    .address-value { font-size: 1.1rem; font-weight: 600; color: var(--alien-green); font-family: 'JetBrains Mono', monospace; text-shadow: 0 0 5px var(--alien-green); }
    
    .btn-copy {
      font-size: 0.7rem; padding: 0.5rem 1rem;
    }

    .tabs { display: flex; gap: 2px; }
    .tab {
      padding: 0.6rem 1.5rem; background: rgba(0,0,0,0.3); border: 1px solid transparent; border-bottom: none;
      color: var(--text-muted); font-weight: 600; font-size: 0.9rem;
      cursor: pointer; transition: all 0.3s; font-family: 'Orbitron', sans-serif;
    }
    .tab:hover { color: var(--alien-green); }
    .tab.active { 
      color: var(--alien-green); 
      background: rgba(57, 255, 20, 0.05);
      border-color: var(--hud-border);
      border-bottom: 1px solid var(--card-bg); /* Merge with content */
      margin-bottom: -1px; z-index: 10;
      box-shadow: 0 -5px 10px rgba(57, 255, 20, 0.05);
    }
    
    .tab-content { 
      display: none; 
      flex: 1; flex-direction: column; 
      overflow: hidden;
    }
    .tab-content.active { display: flex; }
    
    /* 收件箱：内部滚动 */
    .scroll-area-internal {
      flex: 1;
      overflow-y: auto; 
      padding: 1.5rem;
    }
    
    /* 发送页：自然高度 */
    .scroll-area-natural {
      height: auto;
      padding: 1.5rem;
    }

    .messages-container { display: flex; flex-direction: column; gap: 0.5rem; }
    
    .message-item {
      background: rgba(0, 20, 0, 0.3); padding: 1rem;
      border-left: 2px solid var(--text-muted);
      transition: all 0.2s ease; cursor: pointer;
      display: block; color: inherit; text-decoration: none;
    }
    .message-item:hover { 
      background: rgba(57, 255, 20, 0.05); 
      border-left-color: var(--alien-green);
      box-shadow: inset 5px 0 10px rgba(57, 255, 20, 0.05);
    }
    
    .message-header { display: flex; justify-content: space-between; align-items: baseline; margin-bottom: 0.4rem; }
    .message-from { font-weight: 700; color: #fff; font-size: 0.95rem; letter-spacing: 0.5px; }
    .forwarded-badge { display: inline-block; margin-top: 0.35rem; padding: 0.15rem 0.45rem; border: 1px solid var(--alien-dim); border-radius: 999px; color: var(--alien-green); font-size: 0.68rem; }
    .message-time { font-size: 0.7rem; color: var(--text-muted); }
    .message-subject { color: var(--alien-green); font-size: 0.9rem; }
    
    .compose-form { display: flex; flex-direction: column; gap: 1.2rem; }
    .compose-editor { min-height: 350px; resize: vertical; border-left: 3px solid var(--alien-dim); }
    
    .empty-state { text-align: center; margin-top: 4rem; color: var(--text-muted); }
    .empty-state-icon { font-size: 3rem; margin-bottom: 1rem; opacity: 0.3; animation: float 3s ease-in-out infinite; }
    @keyframes float { 0% { transform: translateY(0px); } 50% { transform: translateY(-10px); } 100% { transform: translateY(0px); } }

    .toast {
      position: fixed; bottom: 2rem; right: 2rem; 
      background: #000; border: 1px solid var(--alien-green);
      color: var(--alien-green); padding: 1rem 2rem;
      box-shadow: 0 0 30px rgba(57, 255, 20, 0.2);
      transform: translateY(100px); opacity: 0; transition: all 0.3s;
      z-index: 1000; font-family: 'JetBrains Mono', monospace;
      text-transform: uppercase;
    }
    .toast.error { border-color: var(--warning); color: var(--warning); box-shadow: 0 0 30px rgba(255, 51, 51, 0.2); }
    .toast.show { transform: translateY(0); opacity: 1; }

    .badge { background: var(--alien-green); color: black; padding: 2px 6px; font-weight: bold; border-radius: 2px; font-size: 0.7rem; }
    
    /* 呼吸灯动画 */
    .loading { 
      display: inline-block; width: 14px; height: 14px; 
      border: 2px solid var(--alien-green); border-radius: 50%; 
      animation: pulse 1s infinite;
    }
    @keyframes pulse { 0% { transform: scale(0.8); opacity: 0.5; } 100% { transform: scale(1.2); opacity: 0; } }

    #ttl-info { margin-top: 1rem; color: var(--warning); font-size: 0.8rem; display: none; text-align: center; border: 1px solid var(--warning); padding: 0.5rem; background: rgba(255, 51, 51, 0.05); }

    /* 移动端/小屏适配 */
    @media (max-height: 700px), (max-width: 600px) {
      body { height: auto; overflow-y: auto; }
      .container { height: auto; padding: 0.5rem; gap: 1rem; }
      .content-card { max-height: 400px; min-height: 300px; }
      .address-display { flex-direction: column; align-items: stretch; gap: 0.5rem; }
      .address-value { font-size: 0.85rem; word-break: break-all; }
      .btn-copy { width: 100%; }
      .create-section { flex-direction: column; }
      .input-wrapper { min-width: 100%; }
      .compose-actions { flex-direction: column; }
      .compose-actions .btn { width: 100%; }
    }

    @media (prefers-reduced-motion: reduce) {
      *, *::before, *::after {
        scroll-behavior: auto !important;
        animation-duration: 0.01ms !important;
        animation-iteration-count: 1 !important;
        transition-duration: 0.01ms !important;
      }
    }
  </style>
  <script>
    let currentLocal = '';
    let pollTimer = null;
    let pollFailures = 0;
    let messagesLoading = false;
    let lastMessageIds = [];

    async function requestJSON(url, options = {}) {
      const response = await fetch(url, options);
      let payload;
      try {
        payload = await response.json();
      } catch (_) {
        payload = null;
      }
      if (!response.ok) {
        throw new Error(payload && payload.error ? payload.error : '请求失败（HTTP ' + response.status + '）');
      }
      return payload;
    }

    function formatTTL(seconds) {
      if (seconds < 60) return seconds + ' 秒';
      if (seconds % 3600 === 0) return (seconds / 3600) + ' 小时';
      return Math.ceil(seconds / 60) + ' 分钟';
    }

    function applyAddress(address) {
      currentLocal = address.local;
      document.getElementById('addr').textContent = address.address;
      document.getElementById('copy-section').style.display = 'block';
      document.getElementById('ttl-info').style.display = 'block';
      const ttlSeconds = address.ttlSeconds ?? ((address.ttl ?? 30) * 60);
      document.getElementById('ttl-value').textContent = formatTTL(ttlSeconds);
      document.getElementById('send-from').value = address.address;
    }
    
    async function createAddr() {
      const input = document.getElementById('local');
      const desired = input.value.trim();
      
      // UI Feedback
      const btn = document.querySelector('.create-section .btn');
      const originalBtnText = btn.textContent;
      btn.disabled = true;
      btn.innerHTML = '<span class="loading"></span>';
      
      try {
        const address = await requestJSON('/api/address?local=' + encodeURIComponent(desired), {method: 'POST'});
        applyAddress(address);
        await loadMsgs();
        startPolling();
        showToast('邮箱已创建');
      } catch (e) { 
        console.error('Create address error:', e);
        showToast(e.message || '创建邮箱失败', 'error');
      } 
      finally { btn.disabled = false; btn.textContent = originalBtnText; }
    }
    
    async function loadMsgs() {
      if (!currentLocal || messagesLoading) return;
      messagesLoading = true;
      try {
        const msgs = await requestJSON('/api/messages/' + encodeURIComponent(currentLocal)) || [];
        if (!Array.isArray(msgs)) throw new Error('邮件列表格式无效');
        pollFailures = 0;
        document.getElementById('inbox-badge').textContent = msgs.length;
        if (msgs.length === 0) {
          document.getElementById('messages-container').innerHTML = '<div class="empty-state"><div class="empty-state-icon">👾</div><h3>暂无邮件</h3><p>新邮件到达后会自动显示在这里。</p></div>';
          lastMessageIds = [];
          return;
        }
        const currentIds = msgs.map(m => m.id);
        if (currentIds.length !== lastMessageIds.length || currentIds.some((id, i) => id !== lastMessageIds[i])) {
          renderMessages(msgs);
          lastMessageIds = currentIds;
        } else { updateTimers(msgs); }
      } catch (e) {
        pollFailures = Math.min(pollFailures + 1, 4);
        console.error(e);
        if (pollFailures === 1) showToast('收件箱刷新失败，将自动重试', 'error');
      } finally {
        messagesLoading = false;
      }
    }
    
    function renderMessages(msgs) {
      const container = document.getElementById('messages-container');
      container.innerHTML = '';
      for (const m of msgs) {
        const item = document.createElement('a');
        item.className = 'message-item';
        item.setAttribute('data-msg-id', m.id);
        item.href = '/view/' + encodeURIComponent(currentLocal) + '/' + encodeURIComponent(m.id);
        const remaining = formatRemaining(m.expiresAt);
        item.innerHTML =
          '<div class="message-header">' +
            '<div class="message-from">' + escapeHtml(m.from || 'UNKNOWN ENTITY') + '</div>' +
            '<div class="message-time">' + new Date(m.createdAt).toLocaleTimeString() + '</div>' +
          '</div>' +
          (m.forwardedFrom ? '<div class="forwarded-badge">转发自 ' + escapeHtml(m.forwardedFrom) + '</div>' : '') +
          '<div class="message-subject">' + escapeHtml(m.subject || 'ENCRYPTED') + '</div>' +
          '<div class="message-snippet">' + escapeHtml(m.snippet || '') + '</div>' + 
          '<div style="margin-top:0.5rem;font-size:0.65rem;color:#ff7777;text-align:right;" class="expiry-timer" data-expires="'+escapeHtml(m.expiresAt)+'">' + remaining + '</div>';
        container.appendChild(item);
      }
    }

    function formatRemaining(expiresAt) {
      const seconds = Math.max(0, Math.ceil((new Date(expiresAt) - new Date()) / 1000));
      if (seconds === 0) return '即将销毁';
      if (seconds < 60) return seconds + ' 秒后销毁';
      return Math.ceil(seconds / 60) + ' 分钟后销毁';
    }

    function updateTimers(msgs) {
        msgs.forEach(m => {
            const el = document.querySelector('[data-msg-id="' + m.id + '"] .expiry-timer');
            if (el) {
                el.textContent = formatRemaining(m.expiresAt);
            }
        });
    }
    
    async function copyText(value) {
      try {
        await navigator.clipboard.writeText(value);
      } catch (_) {
        const area = document.createElement('textarea');
        area.value = value;
        area.setAttribute('readonly', '');
        area.style.position = 'fixed';
        area.style.opacity = '0';
        document.body.appendChild(area);
        area.select();
        const copied = document.execCommand('copy');
        area.remove();
        if (!copied) throw new Error('copy failed');
      }
    }

    async function copyAddress() {
      const addr = document.getElementById('addr').textContent;
      try {
        await copyText(addr);
        showToast('邮箱地址已复制');
      } catch (_) {
        showToast('复制失败，请手动选择地址', 'error');
      }
    }

    function handleTabKey(event) {
      if (!['ArrowLeft', 'ArrowRight', 'Home', 'End'].includes(event.key)) return;
      event.preventDefault();
      const tabs = Array.from(document.querySelectorAll('.tab'));
      const current = tabs.indexOf(document.activeElement);
      let next = current;
      if (event.key === 'Home') next = 0;
      if (event.key === 'End') next = tabs.length - 1;
      if (event.key === 'ArrowLeft') next = (current - 1 + tabs.length) % tabs.length;
      if (event.key === 'ArrowRight') next = (current + 1) % tabs.length;
      const tab = tabs[next];
      switchTab(tab.dataset.tab);
      tab.focus();
    }
    
    function switchTab(tabName) {
      document.querySelectorAll('.tab').forEach(tab => {
        const active = tab.dataset.tab === tabName;
        tab.classList.toggle('active', active);
        tab.setAttribute('aria-selected', String(active));
        tab.tabIndex = active ? 0 : -1;
      });
      document.querySelectorAll('.tab-content').forEach(c => c.classList.toggle('active', c.id === tabName + '-tab'));
      
      const body = document.body;
      const container = document.querySelector('.container');
      const contentCard = document.querySelector('.content-card');

      if (tabName === 'inbox') {
        body.classList.remove('scroll-mode');
        container.classList.remove('scroll-mode');
        contentCard.classList.remove('auto-height');
      } else {
        body.classList.add('scroll-mode');
        container.classList.add('scroll-mode');
        contentCard.classList.add('auto-height');
        if (!currentLocal) showToast('! ERROR: NO UPLINK DETECTED !', 'error');
      }
    }
    
    async function sendEmail(event) {
      if (event) event.preventDefault();
      if (!currentLocal) { showToast('请先创建邮箱', 'error'); return; }
      const recipients = document.getElementById('send-to').value.split(/[;,]/).map(value => value.trim()).filter(Boolean);
      const subject = document.getElementById('send-subject').value.trim();
      const body = document.getElementById('send-body').value.trim();
      if (!recipients.length || !subject || !body) { showToast('请完整填写收件人、主题和正文', 'error'); return; }
      const btn = document.getElementById('send-btn');
      const originalText = btn.textContent;
      btn.disabled = true;
      btn.textContent = '正在发送…';
      try {
        const json = await requestJSON('/api/send', {
          method: 'POST',
          headers: {'Content-Type': 'application/json'},
          body: JSON.stringify({ from: currentLocal, to: recipients, subject, body }),
        });
        if (json && json.success) {
          showToast('邮件发送成功');
          document.getElementById('send-body').value = '';
          document.getElementById('send-subject').value = '';
        } else { throw new Error('邮件发送失败'); }
      } catch (e) { showToast(e.message || '邮件发送失败', 'error'); }
      finally { btn.disabled = false; btn.textContent = originalText; }
    }
    
    function startPolling() {
      if (pollTimer) clearTimeout(pollTimer);
      const delay = Math.min(4000 * Math.pow(2, pollFailures), 60000);
      pollTimer = setTimeout(async function poll() {
        if (!document.hidden) await loadMsgs();
        startPolling();
      }, delay);
    }
    
    function showToast(msg, type='success') {
      const t = document.getElementById('toast');
      t.textContent = msg;
      t.className = 'toast show ' + type;
      setTimeout(() => t.classList.remove('show'), 3000);
    }
    
    function escapeHtml(text) {
      const div = document.createElement('div'); div.innerText = text; return div.innerHTML;
    }

    document.addEventListener('DOMContentLoaded', () => {
        const params = new URLSearchParams(window.location.search);
        if (params.get('mailbox')) {
            const mailbox = params.get('mailbox');
            document.getElementById('local').value = mailbox;
            // Try to determine domain - call API to get full address
            requestJSON('/api/address?local=' + encodeURIComponent(mailbox), {method: 'POST'})
                .then(address => {
                    applyAddress(address);
                    loadMsgs();
                    startPolling();
                })
                .catch(() => {
                    // Fallback if API fails
                    showToast('CONNECTION ERROR', 'error');
                });
        }
        document.addEventListener('visibilitychange', () => {
          if (!document.hidden && currentLocal) {
            loadMsgs();
            startPolling();
          }
        });
    });
  </script>
</head>
<body>
  <div class="container">
    <div class="header">
      <h1>ALIEN MAIL</h1>
      <p>安全 / 匿名 / 临时</p>
    </div>
    
    <div class="card control-card">
      <div class="create-section">
        <div class="input-wrapper">
          <label class="sr-only" for="local">邮箱别名</label>
          <input id="local" type="text" placeholder="输入邮箱别名，留空则随机生成" autocomplete="off" onkeyup="if(event.key === 'Enter') createAddr()" />
        </div>
        <button type="button" class="btn" onclick="createAddr()">创建邮箱</button>
      </div>
      
      <div class="address-display">
        <div class="address-info">
            <div class="address-label">当前邮箱</div>
            <div id="addr" class="address-value empty">尚未创建邮箱</div>
        </div>
        <button type="button" id="copy-section" class="btn btn-copy" onclick="copyAddress()" style="display:none;">复制地址</button>
      </div>
      
      <div id="ttl-info">
         ⚠️ 邮件将在 <strong id="ttl-value">30 分钟</strong>后自动销毁
      </div>
    </div>

    <div class="card content-card">
      <div class="card-header-strip">
        <div class="tabs" role="tablist" aria-label="邮箱功能" onkeydown="handleTabKey(event)">
          <button type="button" id="inbox-tab-button" class="tab active" role="tab" aria-selected="true" aria-controls="inbox-tab" tabindex="0" data-tab="inbox" onclick="switchTab('inbox')">
            📥 收件箱 <span id="inbox-badge" class="badge" aria-live="polite" style="margin-left:0.4rem;">0</span>
          </button>
          <button type="button" id="compose-tab-button" class="tab" role="tab" aria-selected="false" aria-controls="compose-tab" tabindex="-1" data-tab="compose" onclick="switchTab('compose')">
            📤 写邮件
          </button>
        </div>
      </div>
      
      <div id="inbox-tab" class="tab-content active" role="tabpanel" aria-labelledby="inbox-tab-button">
        <div class="scroll-area-internal">
          <div id="messages-container" class="messages-container" aria-live="polite">
            <div class="empty-state">
              <div class="empty-state-icon">👾</div>
              <h3>邮箱已就绪</h3>
              <p>正在等待新邮件…</p>
            </div>
          </div>
        </div>
      </div>
      
      <div id="compose-tab" class="tab-content" role="tabpanel" aria-labelledby="compose-tab-button">
        <div class="scroll-area-natural">
          <form class="compose-form" onsubmit="sendEmail(event)">
            <div>
              <label for="send-from" style="font-size:0.7rem;color:var(--alien-green);font-weight:700;margin-bottom:0.3rem;display:block;">发件人</label>
              <input id="send-from" type="text" readonly style="cursor:not-allowed;border-style:dashed;" placeholder="请先创建邮箱" />
            </div>
            <div>
              <label for="send-to" style="font-size:0.7rem;color:var(--alien-green);font-weight:700;margin-bottom:0.3rem;display:block;">收件人</label>
              <input id="send-to" type="email" multiple required placeholder="name@example.com，多个地址用逗号分隔" />
            </div>
            <div>
              <label for="send-subject" style="font-size:0.7rem;color:var(--alien-green);font-weight:700;margin-bottom:0.3rem;display:block;">主题</label>
              <input id="send-subject" type="text" required placeholder="邮件主题" />
            </div>
            <div style="flex:1; display:flex; flex-direction:column;">
              <label for="send-body" style="font-size:0.7rem;color:var(--alien-green);font-weight:700;margin-bottom:0.3rem;display:block;">正文</label>
              <textarea id="send-body" class="compose-editor" required placeholder="输入邮件正文"></textarea>
            </div>
            <div class="compose-actions" style="display:flex; gap:1rem;">
              <button type="submit" id="send-btn" class="btn" style="flex:2">发送邮件</button>
              <button type="button" class="btn" onclick="document.getElementById('send-body').value=''" style="flex:1;border-color:var(--text-muted);color:var(--text-muted);">清空正文</button>
            </div>
          </form>
        </div>
      </div>
    </div>
  </div>
  <div id="toast" class="toast" role="status" aria-live="polite"></div>
</body>
</html>`

const legacyMessageDetailTemplate = `<!doctype html>
<html lang="zh-CN">
<head>
  <meta charset="utf-8" />
  <meta name="viewport" content="width=device-width, initial-scale=1" />
  <title>%s - DECODED MESSAGE</title>
  <link rel="icon" type="image/svg+xml" href="/static/favicon.svg">
  <link rel="preconnect" href="https://fonts.googleapis.com">
  <link rel="preconnect" href="https://fonts.gstatic.com" crossorigin>
  <link href="https://fonts.googleapis.com/css2?family=JetBrains+Mono:wght@400;600&family=Share+Tech+Mono&display=swap" rel="stylesheet">
  <style>
    :root {
      --alien-green: #39ff14;
      --bg-dark: #020502;
      --card-bg: rgba(5, 20, 5, 0.9);
      --text-main: #e0f0e0;
      --border-color: rgba(57, 255, 20, 0.3);
    }
    
    ::-webkit-scrollbar { width: 4px; }
    ::-webkit-scrollbar-track { background: transparent; }
    ::-webkit-scrollbar-thumb { background: var(--border-color); }

    * { margin: 0; padding: 0; box-sizing: border-box; }
    
    body {
      font-family: 'Share Tech Mono', monospace;
      background-color: #000;
      background-image: radial-gradient(circle at 50%% 30%%, #0f2010 0%%, #000 100%%);
      height: 100vh;
      overflow: hidden; 
      padding: 1.5rem;
      color: var(--text-main);
      display: flex;
      flex-direction: column;
    }
    
    .scanline {
      position: fixed; top: 0; left: 0; width: 100%%; height: 100%%;
      background: linear-gradient(to bottom, transparent 50%%, rgba(0, 255, 0, 0.02) 50%%);
      background-size: 100%% 4px; pointer-events: none; z-index: 999;
    }

    .container {
      max-width: 900px;
      width: 100%%;
      margin: 0 auto;
      height: 100%%;
      display: flex;
      flex-direction: column;
      animation: fadeIn 0.3s ease-out;
    }
    @keyframes fadeIn { from { opacity: 0; transform: scale(0.98); } to { opacity: 1; transform: scale(1); } }
    
    .top-bar {
      display: flex; justify-content: space-between; align-items: center;
      margin-bottom: 1rem;
      flex-shrink: 0;
    }

    .back-btn {
      color: var(--alien-green); text-decoration: none; font-weight: bold;
      font-size: 1rem; text-transform: uppercase; letter-spacing: 2px;
      display: flex; align-items: center; gap: 0.5rem;
      text-shadow: 0 0 5px var(--alien-green);
    }
    .back-btn:hover { text-decoration: underline; }
    
    .card {
      background: var(--card-bg);
      border: 1px solid var(--border-color);
      flex: 1;
      display: flex;
      flex-direction: column;
      overflow: hidden;
      box-shadow: 0 0 30px rgba(0, 50, 0, 0.5);
      clip-path: polygon(0 0, 100%% 0, 100%% calc(100%% - 20px), calc(100%% - 20px) 100%%, 0 100%%);
    }
    
    .email-header {
      padding: 1.5rem;
      border-bottom: 1px solid var(--border-color);
      background: rgba(0, 50, 0, 0.2);
      flex-shrink: 0;
    }
    
    .subject {
      font-size: 1.4rem; font-weight: 700; color: white; margin-bottom: 0.8rem; letter-spacing: 1px;
    }
    
    .meta-row {
      font-family: 'JetBrains Mono', monospace; font-size: 0.85rem;
      color: #80a080; margin-bottom: 0.3rem; display: flex; gap: 1rem;
    }
    .meta-label { color: var(--alien-green); min-width: 60px; }
    
    .email-content-wrapper {
      flex: 1;
      position: relative;
      background: rgba(5, 20, 5, 0.9);
      overflow: hidden;
      border-top: 1px solid rgba(57, 255, 20, 0.1);
    }
    
    #html-frame {
      width: 100%%; height: 100%%; border: none;
      background: rgba(5, 20, 5, 0.95);
    }
    
    .text-content {
      padding: 2rem; font-family: 'JetBrains Mono', monospace;
      color: #c0d0c0; overflow-y: auto; height: 100%%; white-space: pre-wrap;
      line-height: 1.6;
    }
    
    .no-content {
      padding: 3rem;
      text-align: center;
      color: var(--text-muted);
      font-style: italic;
    }
    
    .action-bar {
      padding: 1rem; background: rgba(0, 20, 0, 0.6);
      border-top: 1px solid var(--border-color);
      display: flex; gap: 1rem; justify-content: flex-end;
      flex-shrink: 0;
    }
    
    .btn {
      padding: 0.6rem 1.2rem; border: 1px solid var(--alien-green); 
      text-decoration: none; font-size: 0.8rem; font-weight: bold; 
      color: var(--alien-green); text-transform: uppercase;
      transition: 0.3s; background: rgba(0, 50, 0, 0.2);
    }
    .btn:hover { background: var(--alien-green); color: black; box-shadow: 0 0 15px var(--alien-green); }
    .btn-outline { border-style: dashed; }

  </style>
</head>
<body>
  <div class="scanline"></div>
  <div class="container">
    <div class="top-bar">
      <a href="/?mailbox=%s" class="back-btn">← RETURN TO BRIDGE</a>
      <div style="font-size:0.7rem; color:#446644;">SECURE CHANNEL ESTABLISHED</div>
    </div>
    
    <div class="card">
      <div class="email-header">
        <div class="subject">%s</div>
        <div class="meta-row"><span class="meta-label">FROM:</span> <span>%s</span></div>
        <div class="meta-row"><span class="meta-label">TIME:</span> <span>%s</span></div>
      </div>
      
      <div class="email-content-wrapper">
        %s
      </div>
      
      <div class="action-bar">
        <a href="/api/messages/%s/%s?format=raw" download="message.eml" class="btn btn-outline">DOWNLOAD RAW</a>
        <a href="/?mailbox=%s" class="btn">CLOSE VIEWER</a>
      </div>
    </div>
  </div>
</body>
</html>`

const messageDetailTemplate = `<!doctype html>
<html lang="zh-CN">
<head>
  <meta charset="utf-8">
  <meta name="viewport" content="width=device-width, initial-scale=1">
  <title>{{TITLE}} - 邮件详情</title>
  <link rel="icon" type="image/svg+xml" href="/static/favicon.svg">
  <style>
    :root {
      --green: #39ff14;
      --green-soft: rgba(57, 255, 20, .14);
      --green-border: rgba(57, 255, 20, .28);
      --bg: #010401;
      --panel: rgba(5, 18, 8, .94);
      --panel-strong: #071108;
      --text: #edf7ed;
      --muted: #88a58a;
      --danger: #ffcf4a;
    }
    * { box-sizing: border-box; }
    html, body { margin: 0; min-height: 100%; }
    body {
      min-height: 100vh;
      padding: 24px;
      color: var(--text);
      background:
        radial-gradient(circle at 50% -10%, rgba(57, 255, 20, .12), transparent 38%),
        linear-gradient(180deg, #030803, var(--bg));
      font-family: "SFMono-Regular", Consolas, "Liberation Mono", monospace;
    }
    button, a { font: inherit; }
    .shell { width: min(1040px, 100%); margin: 0 auto; }
    .topbar {
      display: flex;
      align-items: center;
      justify-content: space-between;
      gap: 16px;
      margin-bottom: 14px;
    }
    .back-link, .status { color: var(--green); text-decoration: none; }
    .back-link { font-weight: 700; letter-spacing: .04em; }
    .status { color: var(--muted); font-size: 12px; }
    .reader {
      min-height: calc(100vh - 86px);
      display: grid;
      grid-template-rows: auto auto minmax(420px, 1fr) auto;
      overflow: hidden;
      background: var(--panel);
      border: 1px solid var(--green-border);
      border-radius: 14px;
      box-shadow: 0 24px 80px rgba(0, 0, 0, .45), inset 0 1px rgba(255,255,255,.03);
    }
    .mail-header { padding: 24px 26px 20px; background: linear-gradient(135deg, var(--green-soft), transparent 58%); }
    .subject { margin: 0 0 18px; font: 700 clamp(20px, 3vw, 30px)/1.3 system-ui, sans-serif; overflow-wrap: anywhere; }
    .meta-grid { display: grid; grid-template-columns: 72px minmax(0, 1fr); gap: 8px 14px; font-size: 13px; }
    .meta-label { color: var(--green); text-transform: uppercase; letter-spacing: .08em; }
    .meta-value { color: #c7d7c8; overflow-wrap: anywhere; }
    .header-tools { display: flex; align-items: stretch; flex-wrap: wrap; gap: 10px; margin-top: 18px; }
    .tool-btn, .code-chip {
      border: 1px solid var(--green-border);
      border-radius: 9px;
      background: rgba(0, 0, 0, .24);
      color: var(--green);
      cursor: pointer;
    }
    .tool-btn { padding: 9px 12px; }
    .tool-btn:hover, .code-chip:hover { background: var(--green-soft); border-color: var(--green); }
    .tool-btn:focus-visible, .code-chip:focus-visible, .view-tab:focus-visible, .action-link:focus-visible, .attachment-item:focus-visible, .back-link:focus-visible {
      outline: 2px solid #fff;
      outline-offset: 3px;
    }
    .code-chip { display: grid; grid-template-columns: auto auto auto; align-items: center; gap: 12px; padding: 7px 12px; }
    .code-chip span, .code-chip small { color: var(--muted); font-size: 11px; }
    .code-chip strong { color: var(--danger); font-size: 20px; letter-spacing: .18em; }
    .attachments { margin-top: 18px; padding-top: 14px; border-top: 1px solid var(--green-border); }
    .attachments-title { display: flex; align-items: center; gap: 8px; margin-bottom: 9px; font-size: 12px; }
    .attachments-title span { color: var(--muted); }
    .attachment-list { display: grid; grid-template-columns: repeat(auto-fit, minmax(240px, 1fr)); gap: 8px; }
    .attachment-item {
      display: grid; grid-template-columns: auto minmax(0, 1fr) auto; align-items: center; gap: 10px;
      padding: 10px 12px; border: 1px solid var(--green-border); border-radius: 8px;
      color: var(--text); background: rgba(0,0,0,.2); text-decoration: none;
    }
    .attachment-item:hover { border-color: var(--green); background: var(--green-soft); }
    .attachment-icon { font-size: 18px; }
    .attachment-info { display: grid; gap: 3px; min-width: 0; }
    .attachment-info strong { overflow: hidden; text-overflow: ellipsis; white-space: nowrap; font-size: 12px; }
    .attachment-info small { color: var(--muted); }
    .attachment-download { color: var(--green); font-size: 11px; }
    .view-tabs {
      display: flex;
      gap: 4px;
      padding: 9px 12px;
      overflow-x: auto;
      background: rgba(0, 0, 0, .28);
      border-top: 1px solid var(--green-border);
      border-bottom: 1px solid var(--green-border);
    }
    .view-tab {
      flex: 0 0 auto;
      padding: 9px 14px;
      border: 0;
      border-radius: 7px;
      color: var(--muted);
      background: transparent;
      cursor: pointer;
    }
    .view-tab:hover { color: var(--text); }
    .view-tab.active { color: #031003; background: var(--green); font-weight: 700; }
    .content { position: relative; min-height: 420px; background: var(--panel-strong); }
    .message-view { display: none; position: absolute; inset: 0; }
    .message-view.active { display: block; }
    #html-frame { width: 100%; height: 100%; border: 0; background: #071108; }
    .text-content {
      width: 100%; height: 100%; margin: 0; padding: 24px 28px; overflow: auto;
      color: #d7e4d8; background: transparent; white-space: pre-wrap; overflow-wrap: anywhere;
      font: 14px/1.75 "SFMono-Regular", Consolas, monospace;
    }
    .raw-content { color: #a9bdaa; font-size: 12px; }
    .actions {
      display: flex; justify-content: space-between; align-items: center; flex-wrap: wrap; gap: 10px;
      padding: 12px 16px; border-top: 1px solid var(--green-border); background: rgba(0,0,0,.25);
    }
    .action-group { display: flex; flex-wrap: wrap; gap: 8px; }
    .action-link {
      display: inline-flex; align-items: center; justify-content: center; padding: 10px 14px;
      border: 1px solid var(--green-border); border-radius: 8px; color: var(--green); text-decoration: none;
    }
    .action-link.primary { color: #031003; background: var(--green); border-color: var(--green); font-weight: 700; }
    .toast {
      position: fixed; left: 50%; bottom: 24px; z-index: 20; transform: translate(-50%, 20px);
      padding: 10px 16px; border: 1px solid var(--green); border-radius: 8px;
      color: var(--green); background: #071108; opacity: 0; pointer-events: none; transition: .2s;
    }
    .toast.show { opacity: 1; transform: translate(-50%, 0); }
    @media (max-width: 640px) {
      body { padding: 0; }
      .topbar { padding: 12px 14px; margin: 0; }
      .status { display: none; }
      .reader { min-height: calc(100vh - 48px); border-width: 1px 0 0; border-radius: 0; grid-template-rows: auto auto minmax(360px, 1fr) auto; }
      .mail-header { padding: 18px 16px 14px; }
      .subject { margin-bottom: 14px; }
      .meta-grid { grid-template-columns: 58px minmax(0, 1fr); font-size: 12px; }
      .header-tools { margin-top: 14px; }
      .code-chip { width: 100%; grid-template-columns: auto 1fr auto; }
      .content { min-height: 360px; }
      .text-content { padding: 18px 16px; font-size: 13px; }
      .actions { position: sticky; bottom: 0; }
      .actions > span { display: none; }
      .action-group { width: 100%; }
      .action-link { flex: 1; }
    }
    @media (prefers-reduced-motion: reduce) {
      *, *::before, *::after { transition-duration: 0.01ms !important; }
    }
  </style>
</head>
<body>
  <main class="shell">
    <nav class="topbar">
      <a class="back-link" href="/?mailbox={{LOCAL}}">← 返回收件箱</a>
      <span class="status">SECURE MAIL VIEWER</span>
    </nav>

    <article class="reader">
      <header class="mail-header">
        <h1 class="subject">{{SUBJECT}}</h1>
        <div class="meta-grid">
          <span class="meta-label">发件人</span><span id="from-value" class="meta-value">{{FROM}}</span>
          <span class="meta-label">收件人</span><span id="to-value" class="meta-value">{{TO}}</span>
          {{FORWARDED_FROM}}
          <span class="meta-label">时间</span><time class="meta-value">{{TIME}}</time>
        </div>
        <div class="header-tools">
          {{VERIFICATION}}
          <button type="button" class="tool-btn" onclick="copyElement('from-value')">复制发件人</button>
          <button type="button" class="tool-btn" onclick="copyElement('to-value')">复制收件人</button>
        </div>
        {{ATTACHMENTS}}
      </header>

      <div class="view-tabs" role="tablist">{{TABS}}</div>
      <div class="content">{{VIEWS}}</div>

      <footer class="actions">
        <span>外部图片已阻止，以保护隐私</span>
        <div class="action-group">
          <a class="action-link" href="{{RAW_URL}}" download="message.eml">下载 EML</a>
          <a class="action-link primary" href="/?mailbox={{LOCAL}}">返回收件箱</a>
        </div>
      </footer>
    </article>
  </main>
  <div id="toast" class="toast" role="status"></div>
  <script>
    let rawLoaded = false;

    async function switchView(name) {
      document.querySelectorAll('.view-tab').forEach(function(tab) {
        const active = tab.dataset.view === name;
        tab.classList.toggle('active', active);
        tab.setAttribute('aria-selected', String(active));
        tab.tabIndex = active ? 0 : -1;
      });
      document.querySelectorAll('.message-view').forEach(function(view) {
        const active = view.id === 'view-' + name;
        view.classList.toggle('active', active);
        view.setAttribute('aria-hidden', String(!active));
      });
      if (name === 'raw' && !rawLoaded) {
        const target = document.getElementById('raw-content');
        target.textContent = '正在加载原始邮件…';
        try {
          const response = await fetch(target.dataset.url);
          if (!response.ok) throw new Error('HTTP ' + response.status);
          target.textContent = await response.text();
          rawLoaded = true;
        } catch (error) {
          target.textContent = '原始邮件加载失败：' + error.message;
        }
      }
    }

    async function copyElement(id) {
      const element = document.getElementById(id);
      if (!element) return;
      const value = element.textContent.trim();
      try {
        await navigator.clipboard.writeText(value);
        showToast('已复制：' + value);
      } catch (_) {
        const area = document.createElement('textarea');
        area.value = value;
        document.body.appendChild(area);
        area.select();
        document.execCommand('copy');
        area.remove();
        showToast('已复制：' + value);
      }
    }

    function showToast(message) {
      const toast = document.getElementById('toast');
      toast.textContent = message;
      toast.classList.add('show');
      setTimeout(function() { toast.classList.remove('show'); }, 1800);
    }

    document.querySelector('.view-tabs')?.addEventListener('keydown', function(event) {
      if (!['ArrowLeft', 'ArrowRight', 'Home', 'End'].includes(event.key)) return;
      event.preventDefault();
      const tabs = Array.from(document.querySelectorAll('.view-tab'));
      const current = tabs.indexOf(document.activeElement);
      let next = current;
      if (event.key === 'Home') next = 0;
      if (event.key === 'End') next = tabs.length - 1;
      if (event.key === 'ArrowLeft') next = (current - 1 + tabs.length) % tabs.length;
      if (event.key === 'ArrowRight') next = (current + 1) % tabs.length;
      switchView(tabs[next].dataset.view);
      tabs[next].focus();
    });

    if (document.querySelector('.view-tab.active')?.dataset.view === 'raw') {
      switchView('raw');
    }
  </script>
</body>
</html>`
