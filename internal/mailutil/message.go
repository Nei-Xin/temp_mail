package mailutil

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	stdmail "net/mail"
	"net/textproto"
	"strings"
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
