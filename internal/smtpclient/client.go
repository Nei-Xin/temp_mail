package smtpclient

import (
	"bytes"
	"crypto/tls"
	"errors"
	"fmt"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net"
	stdmail "net/mail"
	"net/smtp"
	"net/textproto"
	"sort"
	"strings"
	"time"

	"temp_mail/internal/mailutil"

	"github.com/google/uuid"
)

const (
	defaultDialTimeout = 10 * time.Second
	defaultIOTimeout   = 30 * time.Second
)

// Message represents an outbound email message.
type Message struct {
	From       string
	To         []string
	ReplyTo    string
	InReplyTo  string
	References string
	Subject    string
	Body       string
	HTML       string
}

// RelayConfig configures an upstream SMTP relay server for outbound delivery.
type RelayConfig struct {
	Host               string
	Port               string
	Username           string
	Password           string
	UseTLS             bool
	InsecureSkipVerify bool
}

// LocalDeliverFunc handles messages addressed to the local domain directly.
type LocalDeliverFunc func(local, from string, raw []byte) error

// Option configures a Client instance.
type Option func(*Client)

// WithRelay enables outbound delivery through an authenticated/TLS SMTP relay.
func WithRelay(cfg RelayConfig) Option {
	return func(c *Client) {
		c.relay = cfg
	}
}

// WithLocalDeliver enables direct local delivery for recipients matching the local domain.
func WithLocalDeliver(fn LocalDeliverFunc) Option {
	return func(c *Client) {
		c.localDeliver = fn
	}
}

// WithTimeouts overrides dial and I/O timeouts.
func WithTimeouts(dial, io time.Duration) Option {
	return func(c *Client) {
		if dial > 0 {
			c.dialTimeout = dial
		}
		if io > 0 {
			c.ioTimeout = io
		}
	}
}

// Client sends outbound email either directly via MX, through a relay, or locally.
type Client struct {
	domain       string
	relay        RelayConfig
	localDeliver LocalDeliverFunc
	dialTimeout  time.Duration
	ioTimeout    time.Duration
	lookupMX     func(name string) ([]*net.MX, error)
}

// NewClient constructs an outbound SMTP client for domain.
func NewClient(domain string, opts ...Option) *Client {
	c := &Client{
		domain:      strings.TrimSpace(domain),
		dialTimeout: defaultDialTimeout,
		ioTimeout:   defaultIOTimeout,
		lookupMX:    net.LookupMX,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(c)
		}
	}
	return c
}

// RelayEnabled reports whether an upstream SMTP relay is configured.
func (c *Client) RelayEnabled() bool {
	return strings.TrimSpace(c.relay.Host) != ""
}

// Send validates, constructs, and delivers msg.
func (c *Client) Send(msg Message) error {
	fromAddr, fromHeader, err := parseEmailAddress(msg.From)
	if err != nil {
		return fmt.Errorf("发件人地址无效: %w", err)
	}
	if len(msg.To) == 0 {
		return fmt.Errorf("收件人不能为空")
	}
	if strings.TrimSpace(msg.Body) == "" && strings.TrimSpace(msg.HTML) == "" {
		return fmt.Errorf("邮件正文不能为空")
	}

	var toEnvelope []string
	var toHeaders []string
	for _, rawTo := range msg.To {
		addr, headerVal, err := parseEmailAddress(rawTo)
		if err != nil {
			return fmt.Errorf("无效的收件人地址 (%s): %w", rawTo, err)
		}
		toEnvelope = append(toEnvelope, addr)
		toHeaders = append(toHeaders, headerVal)
	}

	var replyToHeader string
	if strings.TrimSpace(msg.ReplyTo) != "" {
		_, headerVal, err := parseEmailAddress(msg.ReplyTo)
		if err != nil {
			return fmt.Errorf("无效的回复地址 (%s): %w", msg.ReplyTo, err)
		}
		replyToHeader = headerVal
	}

	rawMsg, err := c.buildMessage(builtMessageInput{
		fromHeader:    fromHeader,
		toHeaders:     toHeaders,
		replyToHeader: replyToHeader,
		inReplyTo:     mailutil.SanitizeHeaderValue(msg.InReplyTo),
		references:    mailutil.SanitizeHeaderValue(msg.References),
		subject:       mailutil.SanitizeHeaderValue(msg.Subject),
		body:          msg.Body,
		html:          msg.HTML,
	})
	if err != nil {
		return fmt.Errorf("构建邮件失败: %w", err)
	}

	var localRecipients []string
	var externalRecipients []string
	for _, rcpt := range toEnvelope {
		dom := extractDomain(rcpt)
		if dom == "" {
			return fmt.Errorf("无效的收件人地址: %s", rcpt)
		}
		if c.localDeliver != nil && c.domain != "" && strings.EqualFold(dom, c.domain) {
			localRecipients = append(localRecipients, rcpt)
			continue
		}
		externalRecipients = append(externalRecipients, rcpt)
	}

	var errs []string
	for _, rcpt := range localRecipients {
		local := strings.SplitN(rcpt, "@", 2)[0]
		if err := c.localDeliver(local, fromAddr, rawMsg); err != nil {
			errs = append(errs, fmt.Sprintf("本地投递到 %s 失败: %v", rcpt, err))
		}
	}

	if len(externalRecipients) > 0 {
		if c.RelayEnabled() {
			if err := c.sendViaRelay(fromAddr, externalRecipients, rawMsg); err != nil {
				errs = append(errs, formatDeliveryError("中继", err))
			}
		} else {
			recipientsByDomain := make(map[string][]string)
			for _, rcpt := range externalRecipients {
				dom := strings.ToLower(extractDomain(rcpt))
				recipientsByDomain[dom] = append(recipientsByDomain[dom], rcpt)
			}
			for dom, rcpts := range recipientsByDomain {
				if err := c.sendToDomain(dom, fromAddr, rcpts, rawMsg); err != nil {
					errs = append(errs, formatDeliveryError(dom, err))
				}
			}
		}
	}

	if len(errs) > 0 {
		return errors.New(strings.Join(errs, "; "))
	}
	return nil
}

func parseEmailAddress(raw string) (envelope string, header string, err error) {
	if mailutil.HasCRLF(raw) {
		return "", "", fmt.Errorf("地址包含非法换行符")
	}
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", "", fmt.Errorf("地址为空")
	}
	parsed, err := stdmail.ParseAddress(trimmed)
	if err != nil {
		return "", "", err
	}
	if mailutil.HasCRLF(parsed.Address) || extractDomain(parsed.Address) == "" {
		return "", "", fmt.Errorf("地址格式不完整")
	}
	name := mailutil.SanitizeHeaderValue(parsed.Name)
	if name == "" {
		return parsed.Address, parsed.Address, nil
	}
	formatted := (&stdmail.Address{Name: name, Address: parsed.Address}).String()
	return parsed.Address, formatted, nil
}

type builtMessageInput struct {
	fromHeader    string
	toHeaders     []string
	replyToHeader string
	inReplyTo     string
	references    string
	subject       string
	body          string
	html          string
}

func (c *Client) buildMessage(in builtMessageInput) ([]byte, error) {
	var sb strings.Builder
	domain := c.heloDomain()

	sb.WriteString("From: " + in.fromHeader + "\r\n")
	sb.WriteString("To: " + strings.Join(in.toHeaders, ", ") + "\r\n")
	if in.replyToHeader != "" {
		sb.WriteString("Reply-To: " + in.replyToHeader + "\r\n")
	}
	if in.inReplyTo != "" {
		sb.WriteString("In-Reply-To: " + in.inReplyTo + "\r\n")
	}
	if in.references != "" {
		sb.WriteString("References: " + in.references + "\r\n")
	}
	sb.WriteString("Subject: " + encodeHeaderWord(in.subject) + "\r\n")
	sb.WriteString("Date: " + time.Now().Format(time.RFC1123Z) + "\r\n")
	sb.WriteString(fmt.Sprintf("Message-ID: <%s@%s>\r\n", uuid.NewString(), domain))
	sb.WriteString("MIME-Version: 1.0\r\n")

	hasText := strings.TrimSpace(in.body) != ""
	hasHTML := strings.TrimSpace(in.html) != ""

	switch {
	case hasText && hasHTML:
		var bodyBuf bytes.Buffer
		mw := multipart.NewWriter(&bodyBuf)
		fmt.Fprintf(&sb, "Content-Type: multipart/alternative; boundary=\"%s\"\r\n\r\n", mw.Boundary())

		if err := writeMultipartQPPart(mw, "text/plain; charset=UTF-8", in.body); err != nil {
			return nil, err
		}
		if err := writeMultipartQPPart(mw, "text/html; charset=UTF-8", in.html); err != nil {
			return nil, err
		}
		if err := mw.Close(); err != nil {
			return nil, err
		}
		sb.Write(bodyBuf.Bytes())
	case hasHTML:
		sb.WriteString("Content-Type: text/html; charset=UTF-8\r\n")
		sb.WriteString("Content-Transfer-Encoding: quoted-printable\r\n\r\n")
		encoded, err := encodeQuotedPrintable(in.html)
		if err != nil {
			return nil, err
		}
		sb.Write(encoded)
	default:
		sb.WriteString("Content-Type: text/plain; charset=UTF-8\r\n")
		sb.WriteString("Content-Transfer-Encoding: quoted-printable\r\n\r\n")
		encoded, err := encodeQuotedPrintable(in.body)
		if err != nil {
			return nil, err
		}
		sb.Write(encoded)
	}

	return []byte(sb.String()), nil
}

func writeMultipartQPPart(mw *multipart.Writer, contentType, content string) error {
	hdr := make(textproto.MIMEHeader)
	hdr.Set("Content-Type", contentType)
	hdr.Set("Content-Transfer-Encoding", "quoted-printable")
	part, err := mw.CreatePart(hdr)
	if err != nil {
		return err
	}
	encoded, err := encodeQuotedPrintable(content)
	if err != nil {
		return err
	}
	_, err = part.Write(encoded)
	return err
}

func encodeQuotedPrintable(s string) ([]byte, error) {
	var buf bytes.Buffer
	qp := quotedprintable.NewWriter(&buf)
	if _, err := qp.Write([]byte(s)); err != nil {
		return nil, err
	}
	if err := qp.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func encodeHeaderWord(v string) string {
	for _, r := range v {
		if r > 127 {
			return mime.BEncoding.Encode("UTF-8", v)
		}
	}
	return v
}

func (c *Client) heloDomain() string {
	d := mailutil.SanitizeHeaderValue(c.domain)
	if d == "" {
		return "localhost"
	}
	return d
}

var errSTARTTLSFailed = errors.New("starttls handshake failed")

func (c *Client) sendViaRelay(from string, to []string, raw []byte) error {
	host := strings.TrimSpace(c.relay.Host)
	port := strings.TrimSpace(c.relay.Port)
	if port == "" {
		if c.relay.UseTLS {
			port = "465"
		} else {
			port = "587"
		}
	}
	addr := net.JoinHostPort(host, port)

	var auth smtp.Auth
	if c.relay.Username != "" {
		auth = smtp.PlainAuth("", c.relay.Username, c.relay.Password, host)
	}

	tlsCfg := &tls.Config{
		ServerName:         host,
		MinVersion:         tls.VersionTLS12,
		InsecureSkipVerify: c.relay.InsecureSkipVerify,
	}

	if c.relay.UseTLS {
		dialer := &tls.Dialer{
			NetDialer: &net.Dialer{Timeout: c.dialTimeout},
			Config:    tlsCfg,
		}
		conn, err := dialer.Dial("tcp", addr)
		if err != nil {
			return fmt.Errorf("连接中继服务器失败 (%s): %w", addr, err)
		}
		return c.deliverOnConn(conn, host, from, to, raw, false, auth, tlsCfg)
	}

	conn, err := (&net.Dialer{Timeout: c.dialTimeout}).Dial("tcp", addr)
	if err != nil {
		return fmt.Errorf("连接中继服务器失败 (%s): %w", addr, err)
	}
	err = c.deliverOnConn(conn, host, from, to, raw, true, auth, tlsCfg)
	// When relay has no auth configured and opportunistic STARTTLS failed, retry over plaintext on a fresh socket.
	if errors.Is(err, errSTARTTLSFailed) && auth == nil {
		plainConn, dialErr := (&net.Dialer{Timeout: c.dialTimeout}).Dial("tcp", addr)
		if dialErr != nil {
			return fmt.Errorf("连接中继服务器失败 (%s): %w", addr, dialErr)
		}
		return c.deliverOnConn(plainConn, host, from, to, raw, false, nil, tlsCfg)
	}
	return err
}

func (c *Client) sendToDomain(domain, from string, to []string, raw []byte) error {
	mxRecords, err := c.lookupMX(domain)
	if err != nil || len(mxRecords) == 0 {
		return c.sendToHost(domain, "25", from, to, raw)
	}

	sorted := append([]*net.MX(nil), mxRecords...)
	sort.Slice(sorted, func(i, j int) bool {
		return sorted[i].Pref < sorted[j].Pref
	})

	var lastErr error
	for _, mx := range sorted {
		host := strings.TrimSuffix(strings.TrimSpace(mx.Host), ".")
		if host == "" {
			continue
		}
		if err := c.sendToHost(host, "25", from, to, raw); err == nil {
			return nil
		} else {
			lastErr = err
		}
	}
	if lastErr == nil {
		return fmt.Errorf("未找到可用 MX 主机")
	}
	return lastErr
}

func (c *Client) sendToHost(host, port, from string, to []string, raw []byte) error {
	addr := net.JoinHostPort(host, port)
	tlsCfg := &tls.Config{
		ServerName: host,
		MinVersion: tls.VersionTLS12,
	}

	conn, err := (&net.Dialer{Timeout: c.dialTimeout}).Dial("tcp", addr)
	if err != nil {
		return fmt.Errorf("连接失败 %s: %w", addr, err)
	}
	err = c.deliverOnConn(conn, host, from, to, raw, true, nil, tlsCfg)
	if errors.Is(err, errSTARTTLSFailed) {
		plainConn, dialErr := (&net.Dialer{Timeout: c.dialTimeout}).Dial("tcp", addr)
		if dialErr != nil {
			return fmt.Errorf("明文重连失败 %s: %w", addr, dialErr)
		}
		return c.deliverOnConn(plainConn, host, from, to, raw, false, nil, tlsCfg)
	}
	return err
}

func (c *Client) deliverOnConn(conn net.Conn, host, from string, to []string, raw []byte, trySTARTTLS bool, auth smtp.Auth, tlsCfg *tls.Config) error {
	_ = conn.SetDeadline(time.Now().Add(c.ioTimeout))
	client, err := smtp.NewClient(conn, host)
	if err != nil {
		_ = conn.Close()
		return fmt.Errorf("SMTP 握手失败 (%s): %w", host, err)
	}
	defer client.Close()

	if err := client.Hello(c.heloDomain()); err != nil {
		return fmt.Errorf("HELO 失败 (%s): %w", host, err)
	}

	if trySTARTTLS {
		if ok, _ := client.Extension("STARTTLS"); ok {
			if err := client.StartTLS(tlsCfg); err != nil {
				return fmt.Errorf("%w: %v", errSTARTTLSFailed, err)
			}
		}
	}

	if auth != nil {
		if err := client.Auth(auth); err != nil {
			return fmt.Errorf("SMTP 认证失败: %w", err)
		}
	}

	if err := client.Mail(from); err != nil {
		return fmt.Errorf("MAIL FROM 被拒绝: %w", err)
	}
	for _, recipient := range to {
		if err := client.Rcpt(recipient); err != nil {
			return fmt.Errorf("RCPT TO (%s) 被拒绝: %w", recipient, err)
		}
	}

	w, err := client.Data()
	if err != nil {
		return fmt.Errorf("DATA 命令失败: %w", err)
	}
	if _, err := w.Write(raw); err != nil {
		_ = w.Close()
		return fmt.Errorf("写入邮件正文失败: %w", err)
	}
	if err := w.Close(); err != nil {
		return fmt.Errorf("提交邮件失败: %w", err)
	}
	return client.Quit()
}

func extractDomain(email string) string {
	parts := strings.Split(email, "@")
	if len(parts) != 2 {
		return ""
	}
	return strings.TrimSpace(parts[1])
}

func formatDeliveryError(target string, err error) string {
	msg := err.Error()
	lower := strings.ToLower(msg)
	switch {
	case strings.Contains(lower, "timeout") || strings.Contains(lower, "i/o timeout"):
		return fmt.Sprintf("%s 连接超时: %s", target, msg)
	case strings.Contains(lower, "认证失败") || strings.Contains(lower, "535"):
		return fmt.Sprintf("%s 认证失败: %s", target, msg)
	case strings.Contains(lower, "550") || strings.Contains(lower, "554") || strings.Contains(lower, "blocked") || strings.Contains(lower, "spamhaus") || strings.Contains(lower, "not authorized"):
		return fmt.Sprintf("%s 拒收了邮件: %s", target, msg)
	default:
		return fmt.Sprintf("%s 投递失败: %s", target, msg)
	}
}
