package mailutil

import (
	"bytes"
	"encoding/base64"
	"errors"
	"fmt"
	"html"
	"io"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	stdmail "net/mail"
	"net/textproto"
	"regexp"
	"strings"
)

var (
	nonContentHTML = regexp.MustCompile(`(?is)<(?:script|style)\b[^>]*>.*?</(?:script|style)\s*>`)
	lineBreakHTML  = regexp.MustCompile(`(?i)</?(?:br|p|div|li|tr|h[1-6]|blockquote)\b[^>]*>`)
	anyHTMLTag     = regexp.MustCompile(`(?s)<[^>]*>`)
	emailAddrRe    = regexp.MustCompile("(?i)[a-z0-9.!#$%&'*+/=?^_`{|}~-]+@[a-z0-9](?:[a-z0-9.-]*[a-z0-9])?")
)

type Attachment struct {
	Filename, ContentType, ContentID string
	Inline                           bool
	Data                             []byte
}

type ParsedMessage struct {
	HTML, Text  string
	Headers     map[string]string
	Attachments []Attachment
}

// ForwardedFrom returns the original recipient mailbox recorded by common forwarding headers.
func ForwardedFrom(raw []byte, currentAddress string) string {
	msg, err := stdmail.ReadMessage(bytes.NewReader(raw))
	if err != nil {
		return ""
	}
	current := comparableAddress(currentAddress)
	for _, h := range []string{"X-Forwarded-For", "X-Original-To", "Original-Recipient", "X-Envelope-To", "Envelope-To", "Delivered-To"} {
		for _, v := range msg.Header[textproto.CanonicalMIMEHeaderKey(h)] {
			for _, cand := range emailAddrRe.FindAllString(v, -1) {
				cand = strings.ToLower(strings.Trim(cand, " <>\t\r\n"))
				if cand != "" && comparableAddress(cand) != current {
					return cand
				}
			}
		}
	}
	return ""
}

func comparableAddress(addr string) string {
	addr = strings.ToLower(strings.TrimSpace(addr))
	if local, dom, ok := strings.Cut(addr, "@"); ok {
		local, _, _ = strings.Cut(local, "+")
		return local + "@" + dom
	}
	return addr
}

func ParseMessage(raw []byte) (ParsedMessage, error) {
	result := ParsedMessage{Headers: make(map[string]string)}
	if len(raw) == 0 {
		return result, nil
	}
	msg, err := stdmail.ReadMessage(bytes.NewReader(raw))
	if err != nil {
		return result, err
	}
	decoder := NewWordDecoder()
	for k := range msg.Header {
		v := msg.Header.Get(k)
		if dec, err := decoder.DecodeHeader(v); err == nil {
			v = dec
		}
		result.Headers[k] = v
	}
	return result, walkMIME(textproto.MIMEHeader(msg.Header), msg.Body, &result, decoder)
}

// PlainText returns the best readable plain-text body, falling back to stripped HTML.
func (m ParsedMessage) PlainText() string {
	if text := cleanText(m.Text); text != "" {
		return text
	}
	if m.HTML == "" {
		return ""
	}
	s := nonContentHTML.ReplaceAllString(m.HTML, "")
	s = lineBreakHTML.ReplaceAllString(s, "\n")
	return cleanText(html.UnescapeString(anyHTMLTag.ReplaceAllString(s, "")))
}

func cleanText(text string) string {
	lines := strings.Split(strings.ReplaceAll(strings.ReplaceAll(text, "\r\n", "\n"), "\r", "\n"), "\n")
	out, lastBlank := make([]string, 0, len(lines)), true
	for _, line := range lines {
		if line = strings.Join(strings.Fields(line), " "); line == "" {
			if !lastBlank {
				out = append(out, "")
			}
			lastBlank = true
			continue
		}
		out, lastBlank = append(out, line), false
	}
	for len(out) > 0 && out[len(out)-1] == "" {
		out = out[:len(out)-1]
	}
	return strings.Join(out, "\n")
}

func (m ParsedMessage) hasContent() bool {
	return m.Text != "" || m.HTML != "" || len(m.Attachments) > 0
}

func walkMIME(header textproto.MIMEHeader, body io.Reader, res *ParsedMessage, dec *mime.WordDecoder) error {
	mediaType, params, err := mime.ParseMediaType(header.Get("Content-Type"))
	if err != nil || mediaType == "" {
		mediaType = "text/plain"
	}
	mediaType = strings.ToLower(mediaType)
	if strings.HasPrefix(mediaType, "multipart/") {
		boundary := params["boundary"]
		if boundary == "" {
			return fmt.Errorf("multipart message has no boundary")
		}
		mr := multipart.NewReader(body, boundary)
		for {
			part, pErr := mr.NextPart()
			if pErr == io.EOF {
				return nil
			}
			if pErr != nil {
				if res.hasContent() {
					return nil
				}
				return pErr
			}
			err := walkMIME(part.Header, part, res, dec)
			_ = part.Close()
			if err != nil {
				if res.hasContent() {
					return nil
				}
				return err
			}
		}
	}

	data, err := readDecodedTransfer(body, header.Get("Content-Transfer-Encoding"))
	if err != nil {
		if res.hasContent() && errors.Is(err, io.ErrUnexpectedEOF) {
			return nil
		}
		return err
	}

	disp, dispParams, _ := mime.ParseMediaType(header.Get("Content-Disposition"))
	filename := dispParams["filename"]
	if filename == "" {
		filename = params["name"]
	}
	if d, err := dec.DecodeHeader(filename); err == nil {
		filename = d
	}
	cid := strings.Trim(strings.TrimSpace(header.Get("Content-ID")), "<>")
	isText := mediaType == "text/plain" || mediaType == "text/html"
	if !strings.EqualFold(disp, "attachment") && filename == "" && cid == "" && isText {
		if r, err := DecodeCharset(params["charset"], bytes.NewReader(data)); err == nil {
			if decoded, err := io.ReadAll(r); err == nil {
				data = decoded
			}
		}
		if mediaType == "text/plain" && res.Text == "" {
			res.Text = string(data)
		} else if mediaType == "text/html" && res.HTML == "" {
			res.HTML = string(data)
		}
		return nil
	}

	if filename == "" {
		ext := ".bin"
		if exts, err := mime.ExtensionsByType(mediaType); err == nil && len(exts) > 0 {
			ext = exts[0]
		}
		filename = fmt.Sprintf("attachment-%d%s", len(res.Attachments)+1, ext)
	}
	res.Attachments = append(res.Attachments, Attachment{
		Filename: filename, ContentType: mediaType, ContentID: cid,
		Inline: strings.EqualFold(disp, "inline") || cid != "", Data: data,
	})
	return nil
}

func readDecodedTransfer(body io.Reader, encoding string) ([]byte, error) {
	switch strings.ToLower(strings.TrimSpace(encoding)) {
	case "base64":
		raw, err := io.ReadAll(body)
		if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) {
			return nil, err
		}
		s := strings.Map(func(r rune) rune {
			if r == ' ' || r == '\t' || r == '\r' || r == '\n' {
				return -1
			}
			return r
		}, string(raw))
		if s == "" {
			return nil, nil
		}
		if d, err := base64.StdEncoding.DecodeString(s); err == nil {
			return d, nil
		}
		if d, err := base64.RawStdEncoding.DecodeString(strings.TrimRight(s, "=")); err == nil {
			return d, nil
		}
		return nil, base64.CorruptInputError(0)
	case "quoted-printable":
		data, err := io.ReadAll(quotedprintable.NewReader(body))
		if errors.Is(err, io.ErrUnexpectedEOF) && len(data) > 0 {
			return data, nil
		}
		return data, err
	default:
		return io.ReadAll(body)
	}
}
