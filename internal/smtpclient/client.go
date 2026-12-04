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

type Message struct {
	From, ReplyTo, InReplyTo, References, Subject, Body, HTML string
	To                                                        []string
}

type RelayConfig struct {
	Host, Port, Username, Password string
	UseTLS, InsecureSkipVerify     bool
}

type LocalDeliverFunc func(local, from string, raw []byte) error
type Option func(*Client)

func WithRelay(cfg RelayConfig) Option            { return func(c *Client) { c.relay = cfg } }
func WithLocalDeliver(fn LocalDeliverFunc) Option { return func(c *Client) { c.localDeliver = fn } }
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

type Client struct {
	domain       string
	relay        RelayConfig
	localDeliver LocalDeliverFunc
	dialTimeout  time.Duration
	ioTimeout    time.Duration
	lookupMX     func(string) ([]*net.MX, error)
}

func NewClient(domain string, opts ...Option) *Client {
	c := &Client{domain: strings.TrimSpace(domain), dialTimeout: defaultDialTimeout, ioTimeout: defaultIOTimeout, lookupMX: net.LookupMX}
	for _, opt := range opts {
		if opt != nil {
			opt(c)
		}
	}
	return c
}

func (c *Client) RelayEnabled() bool { return strings.TrimSpace(c.relay.Host) != "" }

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

	toEnv, toHeaders := make([]string, 0, len(msg.To)), make([]string, 0, len(msg.To))
	for _, rawTo := range msg.To {
		addr, hdr, err := parseEmailAddress(rawTo)
		if err != nil {
			return fmt.Errorf("无效的收件人地址 (%s): %w", rawTo, err)
		}
		toEnv, toHeaders = append(toEnv, addr), append(toHeaders, hdr)
	}

	var replyToHdr string
	if strings.TrimSpace(msg.ReplyTo) != "" {
		if _, replyToHdr, err = parseEmailAddress(msg.ReplyTo); err != nil {
			return fmt.Errorf("无效的回复地址 (%s): %w", msg.ReplyTo, err)
		}
	}

	rawMsg, err := c.buildMessage(builtMessageInput{
		fromHeader: fromHeader, toHeaders: toHeaders, replyToHeader: replyToHdr,
		inReplyTo: mailutil.SanitizeHeaderValue(msg.InReplyTo), references: mailutil.SanitizeHeaderValue(msg.References),
		subject: mailutil.SanitizeHeaderValue(msg.Subject), body: msg.Body, html: msg.HTML,
	})
	if err != nil {
		return fmt.Errorf("构建邮件失败: %w", err)
	}

	var localRcpts, extRcpts []string
	for _, rcpt := range toEnv {
		dom := extractDomain(rcpt)
		if dom == "" {
			return fmt.Errorf("无效的收件人地址: %s", rcpt)
		}
		if c.localDeliver != nil && c.domain != "" && strings.EqualFold(dom, c.domain) {
			localRcpts = append(localRcpts, rcpt)
		} else {
			extRcpts = append(extRcpts, rcpt)
		}
	}

	var errs []string
	for _, rcpt := range localRcpts {
		local, _, _ := strings.Cut(rcpt, "@")
		if err := c.localDeliver(local, fromAddr, rawMsg); err != nil {
			errs = append(errs, fmt.Sprintf("本地投递到 %s 失败: %v", rcpt, err))
		}
	}
	if len(extRcpts) > 0 {
		if c.RelayEnabled() {
			if err := c.sendViaRelay(fromAddr, extRcpts, rawMsg); err != nil {
				errs = append(errs, formatDeliveryError("中继", err))
			}
		} else {
			byDom := make(map[string][]string)
			for _, rcpt := range extRcpts {
				dom := strings.ToLower(extractDomain(rcpt))
				byDom[dom] = append(byDom[dom], rcpt)
			}
			for dom, rcpts := range byDom {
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

func parseEmailAddress(raw string) (string, string, error) {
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
	return parsed.Address, (&stdmail.Address{Name: name, Address: parsed.Address}).String(), nil
}

type builtMessageInput struct {
	fromHeader, replyToHeader, inReplyTo, references, subject, body, html string
	toHeaders                                                             []string
}

func (c *Client) buildMessage(in builtMessageInput) ([]byte, error) {
	var sb strings.Builder
	domain := c.heloDomain()
	fmt.Fprintf(&sb, "From: %s\r\nTo: %s\r\n", in.fromHeader, strings.Join(in.toHeaders, ", "))
	for _, h := range [][2]string{{"Reply-To", in.replyToHeader}, {"In-Reply-To", in.inReplyTo}, {"References", in.references}} {
		if h[1] != "" {
			fmt.Fprintf(&sb, "%s: %s\r\n", h[0], h[1])
		}
	}
	subj := in.subject
	for _, r := range subj {
		if r > 127 {
			subj = mime.BEncoding.Encode("UTF-8", subj)
			break
		}
	}
	fmt.Fprintf(&sb, "Subject: %s\r\nDate: %s\r\nMessage-ID: <%s@%s>\r\nMIME-Version: 1.0\r\n",
		subj, time.Now().Format(time.RFC1123Z), uuid.NewString(), domain)

	hasText, hasHTML := strings.TrimSpace(in.body) != "", strings.TrimSpace(in.html) != ""
	if hasText && hasHTML {
		var bodyBuf bytes.Buffer
		mw := multipart.NewWriter(&bodyBuf)
		fmt.Fprintf(&sb, "Content-Type: multipart/alternative; boundary=\"%s\"\r\n\r\n", mw.Boundary())
		for _, p := range [][2]string{{"text/plain; charset=UTF-8", in.body}, {"text/html; charset=UTF-8", in.html}} {
			hdr := textproto.MIMEHeader{"Content-Type": {p[0]}, "Content-Transfer-Encoding": {"quoted-printable"}}
			part, err := mw.CreatePart(hdr)
			if err != nil {
				return nil, err
			}
			enc, err := encodeQP(p[1])
			if err != nil {
				return nil, err
			}
			if _, err := part.Write(enc); err != nil {
				return nil, err
			}
		}
		if err := mw.Close(); err != nil {
			return nil, err
		}
		sb.Write(bodyBuf.Bytes())
		return []byte(sb.String()), nil
	}

	ct, content := "text/plain; charset=UTF-8", in.body
	if hasHTML {
		ct, content = "text/html; charset=UTF-8", in.html
	}
	enc, err := encodeQP(content)
	if err != nil {
		return nil, err
	}
	fmt.Fprintf(&sb, "Content-Type: %s\r\nContent-Transfer-Encoding: quoted-printable\r\n\r\n", ct)
	sb.Write(enc)
	return []byte(sb.String()), nil
}

func encodeQP(s string) ([]byte, error) {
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

func (c *Client) heloDomain() string {
	if d := mailutil.SanitizeHeaderValue(c.domain); d != "" {
		return d
	}
	return "localhost"
}

var errSTARTTLSFailed = errors.New("starttls handshake failed")

func (c *Client) sendViaRelay(from string, to []string, raw []byte) error {
	host, port := strings.TrimSpace(c.relay.Host), strings.TrimSpace(c.relay.Port)
	if port == "" {
		if c.relay.UseTLS {
			port = "465"
		} else {
			port = "587"
		}
	}
	var auth smtp.Auth
	if c.relay.Username != "" {
		auth = smtp.PlainAuth("", c.relay.Username, c.relay.Password, host)
	}
	tlsCfg := &tls.Config{ServerName: host, MinVersion: tls.VersionTLS12, InsecureSkipVerify: c.relay.InsecureSkipVerify}
	return c.dialAndDeliver(host, port, from, to, raw, c.relay.UseTLS, auth, tlsCfg, "连接中继服务器失败")
}

func (c *Client) sendToDomain(domain, from string, to []string, raw []byte) error {
	mxRecords, err := c.lookupMX(domain)
	if err != nil || len(mxRecords) == 0 {
		return c.sendToHost(domain, "25", from, to, raw)
	}
	sorted := append([]*net.MX(nil), mxRecords...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Pref < sorted[j].Pref })
	var lastErr error
	for _, mx := range sorted {
		if host := strings.TrimSuffix(strings.TrimSpace(mx.Host), "."); host != "" {
			if err := c.sendToHost(host, "25", from, to, raw); err == nil {
				return nil
			} else {
				lastErr = err
			}
		}
	}
	if lastErr == nil {
		return fmt.Errorf("未找到可用 MX 主机")
	}
	return lastErr
}

func (c *Client) sendToHost(host, port, from string, to []string, raw []byte) error {
	tlsCfg := &tls.Config{ServerName: host, MinVersion: tls.VersionTLS12}
	return c.dialAndDeliver(host, port, from, to, raw, false, nil, tlsCfg, "连接失败")
}

func (c *Client) dialAndDeliver(host, port, from string, to []string, raw []byte, implicitTLS bool, auth smtp.Auth, tlsCfg *tls.Config, errPrefix string) error {
	addr := net.JoinHostPort(host, port)
	dialPlain := func() (net.Conn, error) { return (&net.Dialer{Timeout: c.dialTimeout}).Dial("tcp", addr) }
	if implicitTLS {
		conn, err := (&tls.Dialer{NetDialer: &net.Dialer{Timeout: c.dialTimeout}, Config: tlsCfg}).Dial("tcp", addr)
		if err != nil {
			return fmt.Errorf("%s (%s): %w", errPrefix, addr, err)
		}
		return c.deliverOnConn(conn, host, from, to, raw, false, auth, tlsCfg)
	}
	conn, err := dialPlain()
	if err != nil {
		return fmt.Errorf("%s %s: %w", errPrefix, addr, err)
	}
	err = c.deliverOnConn(conn, host, from, to, raw, true, auth, tlsCfg)
	if errors.Is(err, errSTARTTLSFailed) && auth == nil {
		if plain, dialErr := dialPlain(); dialErr != nil {
			return fmt.Errorf("明文重连失败 %s: %w", addr, dialErr)
		} else {
			return c.deliverOnConn(plain, host, from, to, raw, false, nil, tlsCfg)
		}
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
	for _, rcpt := range to {
		if err := client.Rcpt(rcpt); err != nil {
			return fmt.Errorf("RCPT TO (%s) 被拒绝: %w", rcpt, err)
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
	_, dom, ok := strings.Cut(email, "@")
	if !ok {
		return ""
	}
	return strings.TrimSpace(dom)
}

func formatDeliveryError(target string, err error) string {
	msg, lower := err.Error(), strings.ToLower(err.Error())
	switch {
	case strings.Contains(lower, "timeout"):
		return fmt.Sprintf("%s 连接超时: %s", target, msg)
	case strings.Contains(lower, "认证失败") || strings.Contains(lower, "535"):
		return fmt.Sprintf("%s 认证失败: %s", target, msg)
	case strings.Contains(lower, "550") || strings.Contains(lower, "554") || strings.Contains(lower, "blocked") || strings.Contains(lower, "spamhaus") || strings.Contains(lower, "not authorized"):
		return fmt.Sprintf("%s 拒收了邮件: %s", target, msg)
	default:
		return fmt.Sprintf("%s 投递失败: %s", target, msg)
	}
}
