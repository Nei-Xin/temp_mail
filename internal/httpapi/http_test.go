package httpapi

import (
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"temp_mail/internal/smtpclient"
	"temp_mail/internal/storage"
)

func TestRenderMessageDetailPage(t *testing.T) {
	raw := []byte("From: Sender <sender@example.net>\r\n" +
		"To: inbox@example.com\r\n" +
		"Subject: Your verification code\r\n" +
		"Content-Type: multipart/alternative; boundary=boundary\r\n\r\n" +
		"--boundary\r\nContent-Type: text/plain\r\n\r\nYour verification code is 123456\r\n" +
		"--boundary\r\nContent-Type: text/html\r\n\r\n<html><body><script>alert(1)</script><p>Code: 123456</p></body></html>\r\n" +
		"--boundary--\r\n")
	page := renderMessageDetailPage(storage.Message{
		ID:            "message-id",
		Address:       "inbox@example.com",
		From:          "Sender <sender@example.net>",
		ForwardedFrom: "original@example.org",
		Subject:       "Your verification code",
		Text:          "Your verification code is 123456",
		CreatedAt:     time.Date(2026, 7, 14, 11, 20, 0, 0, time.UTC),
		Raw:           raw,
	}, "inbox", "example.com")

	for _, want := range []string{
		"HTML 正文", "纯文本", "原始邮件", "复制发件人", "返回收件箱",
		`id="verification-code">123456`, `sandbox=""`, "default-src &#39;none&#39;",
		`data-url="/api/messages/inbox/message-id?format=raw"`,
		`role="tab"`, `aria-selected="true"`, `role="tabpanel"`,
		"转发自", "original@example.org",
	} {
		if !strings.Contains(page, want) {
			t.Errorf("rendered page does not contain %q", want)
		}
	}
	if strings.Contains(page, `sandbox="allow-same-origin"`) {
		t.Fatal("HTML email iframe must not use allow-same-origin")
	}
}

func TestIndexPageFrontendAccessibilityAndResilience(t *testing.T) {
	for _, want := range []string{
		`content="width=device-width, initial-scale=1"`,
		`@media (prefers-reduced-motion: reduce)`,
		`role="tablist"`, `role="tabpanel"`, `aria-live="polite"`,
		`async function requestJSON`, `document.hidden`, `setTimeout(async function poll()`,
		`item.href = '/view/'`, `type="email" multiple required`,
	} {
		if !strings.Contains(indexHTML, want) {
			t.Errorf("index page does not contain %q", want)
		}
	}
	for _, unwanted := range []string{
		`maximum-scale=1`, `user-scalable=no`, `event.target.classList.add`,
		`pollInterval = setInterval`, `input, textarea { text-transform: lowercase`,
	} {
		if strings.Contains(indexHTML, unwanted) {
			t.Errorf("index page still contains %q", unwanted)
		}
	}
}

func TestAddressAPIIncludesSecondPrecisionTTL(t *testing.T) {
	store := storage.NewMemoryStore(30 * time.Second)
	defer store.Close()
	handler := NewMux(store, "example.com", smtpclient.NewClient("example.com"))
	req := httptest.NewRequest(http.MethodPost, "/api/address?local=inbox", nil)
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, req)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d", recorder.Code)
	}
	var response struct {
		TTL        int `json:"ttl"`
		TTLSeconds int `json:"ttlSeconds"`
	}
	if err := json.NewDecoder(recorder.Body).Decode(&response); err != nil {
		t.Fatal(err)
	}
	if response.TTL != 0 || response.TTLSeconds != 30 {
		t.Fatalf("TTL response = %+v", response)
	}
}

func TestRenderMessageDetailPageEscapesHeaders(t *testing.T) {
	page := renderMessageDetailPage(storage.Message{
		ID:      "message-id",
		Address: "inbox@example.com",
		From:    `<img src=x onerror=alert(1)>`,
		Subject: `<script>alert(1)</script>`,
		Text:    "plain body",
	}, "inbox", "example.com")
	if strings.Contains(page, `<h1 class="subject"><script>`) || strings.Contains(page, `<span id="from-value" class="meta-value"><img`) {
		t.Fatal("message headers were not HTML escaped")
	}
}

func TestRenderMessageDetailPageShowsAttachmentAndCIDImage(t *testing.T) {
	imageData := []byte("png-data")
	raw := messageWithAttachment("image/png", "logo.png", "inline; filename=logo.png", "<logo>", imageData, `<p>Logo <img src="cid:logo"></p>`)
	page := renderMessageDetailPage(storage.Message{
		ID:      "message-id",
		Address: "inbox@example.com",
		Subject: "Inline image",
		Raw:     raw,
	}, "inbox", "example.com")
	for _, want := range []string{"logo.png", "图片 · 8 B", "data:image/png;base64," + base64.StdEncoding.EncodeToString(imageData), "/attachments/0"} {
		if !strings.Contains(page, want) {
			t.Errorf("rendered page does not contain %q", want)
		}
	}
}

func TestAttachmentDownload(t *testing.T) {
	store := storage.NewMemoryStore(time.Minute)
	defer store.Close()
	local := store.CreateAddress("inbox")
	fileData := []byte("document-data")
	saved, err := store.Save(local, storage.Message{
		Raw: messageWithAttachment("application/pdf", "report.pdf", "attachment; filename=report.pdf", "", fileData, "<p>Report</p>"),
	})
	if err != nil {
		t.Fatal(err)
	}
	handler := NewMux(store, "example.com", smtpclient.NewClient("example.com"))
	req := httptest.NewRequest(http.MethodGet, "/api/messages/inbox/"+saved.ID+"/attachments/0", nil)
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, req)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d", recorder.Code)
	}
	body, _ := io.ReadAll(recorder.Result().Body)
	if string(body) != string(fileData) {
		t.Fatalf("body = %q", body)
	}
	if disposition := recorder.Header().Get("Content-Disposition"); !strings.Contains(disposition, "report.pdf") {
		t.Fatalf("Content-Disposition = %q", disposition)
	}
}

func messageWithAttachment(contentType, filename, disposition, contentID string, data []byte, htmlBody string) []byte {
	return []byte("MIME-Version: 1.0\r\nContent-Type: multipart/related; boundary=x\r\n\r\n" +
		"--x\r\nContent-Type: text/html; charset=utf-8\r\n\r\n" + htmlBody + "\r\n" +
		"--x\r\nContent-Type: " + contentType + "; name=" + filename + "\r\n" +
		"Content-Disposition: " + disposition + "\r\n" +
		"Content-ID: " + contentID + "\r\n" +
		"Content-Transfer-Encoding: base64\r\n\r\n" + base64.StdEncoding.EncodeToString(data) + "\r\n" +
		"--x--\r\n")
}
