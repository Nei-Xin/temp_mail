package mailutil

import (
	"bytes"
	"encoding/base64"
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
	emailAddress   = regexp.MustCompile("(?i)[a-z0-9.!#$%&'*+/=?^_`{|}~-]+@[a-z0-9](?:[a-z0-9.-]*[a-z0-9])?")
)

type Attachment struct {
	Filename    string
	ContentType string
	ContentID   string
	Inline      bool
	Data        []byte
}

type ParsedMessage struct {
	HTML        string
	Text        string
	Headers     map[string]string
	Attachments []Attachment
}

// ForwardedFrom returns the original recipient mailbox recorded by common
// forwarding services. The current delivery address is excluded so ordinary
// direct mail is not labelled as forwarded.
func ForwardedFrom(raw []byte, currentAddress string) string {
	msg, err := stdmail.ReadMessage(bytes.NewReader(raw))
	if err != nil {
		return ""
	}
	current := comparableAddress(currentAddress)
	for _, header := range []string{"X-Forwarded-For", "X-Original-To", "Original-Recipient", "X-Envelope-To", "Envelope-To", "Delivered-To"} {
		for _, value := range msg.Header[textproto.CanonicalMIMEHeaderKey(header)] {
			for _, candidate := range emailAddress.FindAllString(value, -1) {
				candidate = strings.ToLower(strings.Trim(candidate, " <>\t\r\n"))
				if candidate != "" && comparableAddress(candidate) != current {
					return candidate
				}
			}
		}
	}
	return ""
}

func comparableAddress(address string) string {
	address = strings.ToLower(strings.TrimSpace(address))
	parts := strings.SplitN(address, "@", 2)
	if len(parts) == 2 {
		if plus := strings.IndexByte(parts[0], '+'); plus >= 0 {
			parts[0] = parts[0][:plus]
		}
		return parts[0] + "@" + parts[1]
	}
	return address
}

func ParseMessage(raw []byte) (ParsedMessage, error) {
	result := ParsedMessage{Headers: make(map[string]string)}
	msg, err := stdmail.ReadMessage(bytes.NewReader(raw))
	if err != nil {
		return result, err
	}
	decoder := new(mime.WordDecoder)
	for key := range msg.Header {
		value := msg.Header.Get(key)
		if decoded, decodeErr := decoder.DecodeHeader(value); decodeErr == nil {
			value = decoded
		}
		result.Headers[key] = value
	}
	if err := walkMIME(textproto.MIMEHeader(msg.Header), msg.Body, &result, decoder); err != nil {
		return result, err
	}
	return result, nil
}

// PlainText returns the most useful readable body in a parsed message.
// HTML-only transactional emails are common, so HTML is converted when no
// text/plain MIME part is available.
func (m ParsedMessage) PlainText() string {
	if text := cleanText(m.Text); text != "" {
		return text
	}
	if m.HTML == "" {
		return ""
	}
	htmlBody := nonContentHTML.ReplaceAllString(m.HTML, "")
	htmlBody = lineBreakHTML.ReplaceAllString(htmlBody, "\n")
	htmlBody = anyHTMLTag.ReplaceAllString(htmlBody, "")
	return cleanText(html.UnescapeString(htmlBody))
}

func cleanText(text string) string {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	text = strings.ReplaceAll(text, "\r", "\n")
	lines := strings.Split(text, "\n")
	cleaned := make([]string, 0, len(lines))
	lastBlank := true
	for _, line := range lines {
		line = strings.Join(strings.Fields(line), " ")
		if line == "" {
			if !lastBlank {
				cleaned = append(cleaned, "")
			}
			lastBlank = true
			continue
		}
		cleaned = append(cleaned, line)
		lastBlank = false
	}
	for len(cleaned) > 0 && cleaned[len(cleaned)-1] == "" {
		cleaned = cleaned[:len(cleaned)-1]
	}
	return strings.Join(cleaned, "\n")
}

func walkMIME(header textproto.MIMEHeader, body io.Reader, result *ParsedMessage, decoder *mime.WordDecoder) error {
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
		reader := multipart.NewReader(body, boundary)
		for {
			part, partErr := reader.NextPart()
			if partErr == io.EOF {
				return nil
			}
			if partErr != nil {
				return partErr
			}
			if err := walkMIME(part.Header, part, result, decoder); err != nil {
				_ = part.Close()
				return err
			}
			_ = part.Close()
		}
	}

	decodedBody := decodeTransfer(body, header.Get("Content-Transfer-Encoding"))
	data, err := io.ReadAll(decodedBody)
	if err != nil {
		return err
	}

	disposition, dispositionParams, _ := mime.ParseMediaType(header.Get("Content-Disposition"))
	filename := dispositionParams["filename"]
	if filename == "" {
		filename = params["name"]
	}
	if decoded, decodeErr := decoder.DecodeHeader(filename); decodeErr == nil {
		filename = decoded
	}
	contentID := strings.Trim(strings.TrimSpace(header.Get("Content-ID")), "<>")
	isAttachment := filename != "" || strings.EqualFold(disposition, "attachment") || strings.EqualFold(disposition, "inline") || contentID != ""

	if !isAttachment && mediaType == "text/plain" && result.Text == "" {
		result.Text = string(data)
		return nil
	}
	if !isAttachment && mediaType == "text/html" && result.HTML == "" {
		result.HTML = string(data)
		return nil
	}
	if isAttachment {
		if filename == "" {
			filename = fallbackFilename(mediaType, len(result.Attachments)+1)
		}
		result.Attachments = append(result.Attachments, Attachment{
			Filename:    filename,
			ContentType: mediaType,
			ContentID:   contentID,
			Inline:      strings.EqualFold(disposition, "inline") || contentID != "",
			Data:        data,
		})
	}
	return nil
}

func decodeTransfer(body io.Reader, encoding string) io.Reader {
	switch strings.ToLower(strings.TrimSpace(encoding)) {
	case "base64":
		return base64.NewDecoder(base64.StdEncoding, body)
	case "quoted-printable":
		return quotedprintable.NewReader(body)
	default:
		return body
	}
}

func fallbackFilename(contentType string, index int) string {
	extension := ".bin"
	if extensions, err := mime.ExtensionsByType(contentType); err == nil && len(extensions) > 0 {
		extension = extensions[0]
	}
	return fmt.Sprintf("attachment-%d%s", index, extension)
}
