package httpapi

import (
	"bufio"
	"context"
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
		"转发自", "original@example.org", `/static/style.css`, `/static/detail.js`,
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
	indexBytes, err := webFS.ReadFile("web/index.html")
	if err != nil {
		t.Fatal(err)
	}
	cssBytes, err := webFS.ReadFile("web/style.css")
	if err != nil {
		t.Fatal(err)
	}
	jsBytes, err := webFS.ReadFile("web/app.js")
	if err != nil {
		t.Fatal(err)
	}

	index := string(indexBytes)
	css := string(cssBytes)
	js := string(jsBytes)

	for _, want := range []string{
		`content="width=device-width, initial-scale=1"`,
		`role="tablist"`, `role="tabpanel"`, `aria-live="polite"`,
		`dataset.theme`, `/static/style.css`, `/static/app.js`,
	} {
		if !strings.Contains(index, want) {
			t.Errorf("index.html does not contain %q", want)
		}
	}
	if !strings.Contains(css, `@media (prefers-reduced-motion: reduce)`) || !strings.Contains(css, `html[data-theme="dark"]`) {
		t.Fatal("style.css missing dark theme or reduced-motion rules")
	}
	for _, want := range []string{`requestJSON`, `EventSource`, `document.hidden`, `setTimeout(async function poll()`} {
		if !strings.Contains(js, want) {
			t.Errorf("app.js does not contain %q", want)
		}
	}
	for _, unwanted := range []string{`maximum-scale=1`, `user-scalable=no`, `fonts.googleapis.com`} {
		if strings.Contains(index, unwanted) || strings.Contains(css, unwanted) {
			t.Errorf("frontend unexpectedly contains %q", unwanted)
		}
	}
}

func TestInjectHTMLSafetyCaseInsensitiveAndExternalImages(t *testing.T) {
	rawUpper := `<HTML><HEAD><TITLE>Hi</TITLE></HEAD><BODY><img src="https://tracker.test/pixel.png"></BODY></HTML>`
	blocked := injectHTMLSafety(rawUpper, false, false)
	if !strings.Contains(blocked, `default-src 'none'; img-src data:;`) {
		t.Fatalf("CSP meta missing on uppercase </HEAD>: %s", blocked)
	}

	allowed := injectHTMLSafety(rawUpper, true, true)
	if !strings.Contains(allowed, `default-src 'none'; img-src data: https: http:;`) {
		t.Fatalf("external image CSP missing: %s", allowed)
	}
	if !strings.Contains(allowed, `color-scheme: dark`) {
		t.Fatalf("dark mode styles missing: %s", allowed)
	}
}

func TestAddressAPIIncludesSecondPrecisionTTL(t *testing.T) {
	store := storage.NewMemoryStore(30 * time.Second)
	defer store.Close()
	handler := NewMux(store, "example.com", smtpclient.NewClient("example.com"))
	req := httptest.NewRequest(http.MethodPost, "/api/address?local=TestBox", nil)
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, req)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d", recorder.Code)
	}
	var response struct {
		Address    string `json:"address"`
		Local      string `json:"local"`
		TTL        int    `json:"ttl"`
		TTLSeconds int    `json:"ttlSeconds"`
	}
	if err := json.NewDecoder(recorder.Body).Decode(&response); err != nil {
		t.Fatal(err)
	}
	if response.Local != "testbox" || response.Address != "testbox@example.com" || response.TTL != 0 || response.TTLSeconds != 30 {
		t.Fatalf("address response = %+v", response)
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
	if strings.Contains(page, `<h1 class="detail-subject"><script>`) || strings.Contains(page, `<span id="from-value" class="meta-value"><img`) {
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

func TestHealthzConfigMessagesCRUDAndSend(t *testing.T) {
	store := storage.NewMemoryStore(time.Minute)
	defer store.Close()

	client := smtpclient.NewClient("example.com", smtpclient.WithLocalDeliver(func(local, from string, raw []byte) error {
		_, err := store.Save(local, storage.Message{
			Address: local + "@example.com",
			From:    from,
			Subject: "Loop",
			Text:    "Hello",
			Raw:     raw,
		})
		return err
	}))
	handler := NewMux(store, "example.com", client)

	// Healthz
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"ok"`) {
		t.Fatalf("healthz = %d %s", rec.Code, rec.Body.String())
	}

	// Empty list returns [] not null
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/messages/emptybox", nil))
	if strings.TrimSpace(rec.Body.String()) != "[]" {
		t.Fatalf("empty list = %q, want []", rec.Body.String())
	}

	// Send error sets application/json Content-Type before WriteHeader
	badReq := httptest.NewRequest(http.MethodPost, "/api/send", strings.NewReader(`{"from":""}`))
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, badReq)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.Contains(ct, "application/json") {
		t.Fatalf("error Content-Type = %q", ct)
	}

	// Send valid local loopback email
	okReq := httptest.NewRequest(http.MethodPost, "/api/send", strings.NewReader(`{"from":"sender","to":["recv@example.com"],"subject":"Test","body":"Hello"}`))
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, okReq)
	if rec.Code != http.StatusOK {
		t.Fatalf("send status = %d body=%s", rec.Code, rec.Body.String())
	}

	msgs := store.List("recv")
	if len(msgs) != 1 {
		t.Fatalf("expected 1 message in recv, got %d", len(msgs))
	}

	// Detail endpoint
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/messages/recv/"+msgs[0].ID+"?format=detail", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"textContent"`) {
		t.Fatalf("detail = %d %s", rec.Code, rec.Body.String())
	}

	// Delete message
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodDelete, "/api/messages/recv/"+msgs[0].ID, nil))
	if rec.Code != http.StatusOK || len(store.List("recv")) != 0 {
		t.Fatalf("delete failed: %d", rec.Code)
	}
}

func TestSSERealtimeEvents(t *testing.T) {
	store := storage.NewMemoryStore(time.Minute)
	defer store.Close()
	handler := NewMux(store, "example.com", smtpclient.NewClient("example.com"))
	srv := httptest.NewServer(handler)
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/api/events/livebox", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()

	reader := bufio.NewReader(resp.Body)
	firstLine, err := reader.ReadString('\n')
	if err != nil || !strings.Contains(firstLine, ": connected") {
		t.Fatalf("expected connected comment, got %q (err=%v)", firstLine, err)
	}

	_, _ = store.Save("livebox", storage.Message{Subject: "SSE Push"})

	var received strings.Builder
	for i := 0; i < 6; i++ {
		line, err := reader.ReadString('\n')
		if err != nil {
			t.Fatal(err)
		}
		received.WriteString(line)
		if strings.Contains(received.String(), `"SSE Push"`) {
			return
		}
	}
	t.Fatalf("did not receive SSE message event: %q", received.String())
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
