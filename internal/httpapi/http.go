package httpapi

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"time"

	"temp_mail/internal/mailutil"
	"temp_mail/internal/smtpclient"
	"temp_mail/internal/storage"
)

const (
	maxSendBodyBytes = 2 << 20
	maxSendRecipients = 10
)

func NewMux(store storage.Store, domain string, smtpClient *smtpclient.Client) http.Handler {
	mux := http.NewServeMux()

	subFS, err := fs.Sub(webFS, "web")
	if err != nil {
		log.Fatalf("embed web fs: %v", err)
	}
	staticHandler := http.StripPrefix("/static/", http.FileServer(http.FS(subFS)))

	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})

	mux.HandleFunc("GET /api/config", func(w http.ResponseWriter, r *http.Request) {
		relayEnabled := false
		if smtpClient != nil {
			relayEnabled = smtpClient.RelayEnabled()
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"domain":       domain,
			"ttl":          int(store.TTL().Minutes()),
			"ttlSeconds":   int(store.TTL().Seconds()),
			"relayEnabled": relayEnabled,
		})
	})

	mux.HandleFunc("POST /api/address", func(w http.ResponseWriter, r *http.Request) {
		rawLocal := r.URL.Query().Get("local")
		if rawLocal == "" && r.ContentLength != 0 {
			var body struct {
				Local string `json:"local"`
			}
			_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&body)
			rawLocal = body.Local
		}
		local := mailutil.NormalizeLocal(rawLocal)
		created := store.CreateAddress(local)
		writeJSON(w, http.StatusOK, map[string]any{
			"address":    fmt.Sprintf("%s@%s", created, domain),
			"local":      created,
			"domain":     domain,
			"ttl":        int(store.TTL().Minutes()),
			"ttlSeconds": int(store.TTL().Seconds()),
		})
	})

	mux.HandleFunc("GET /api/messages/{local}", func(w http.ResponseWriter, r *http.Request) {
		local := mailutil.NormalizeLocal(r.PathValue("local"))
		if local == "" {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "无效的邮箱地址"})
			return
		}
		writeJSON(w, http.StatusOK, store.List(local))
	})

	mux.HandleFunc("DELETE /api/messages/{local}", func(w http.ResponseWriter, r *http.Request) {
		local := mailutil.NormalizeLocal(r.PathValue("local"))
		if local == "" {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "无效的邮箱地址"})
			return
		}
		deleted := store.Clear(local)
		writeJSON(w, http.StatusOK, map[string]int{"deleted": deleted})
	})

	mux.HandleFunc("GET /api/messages/{local}/{id}", func(w http.ResponseWriter, r *http.Request) {
		local := mailutil.NormalizeLocal(r.PathValue("local"))
		id := r.PathValue("id")
		if local == "" || id == "" {
			http.NotFound(w, r)
			return
		}
		msg, ok := store.Get(local, id)
		if !ok {
			http.NotFound(w, r)
			return
		}
		switch r.URL.Query().Get("format") {
		case "raw":
			w.Header().Set("Content-Type", "message/rfc822; charset=utf-8")
			if r.URL.Query().Get("download") == "1" {
				w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": "message-" + id + ".eml"}))
			}
			_, _ = w.Write(msg.Raw)
		case "detail":
			writeJSON(w, http.StatusOK, buildMessageDetail(msg, local, domain))
		default:
			writeJSON(w, http.StatusOK, msg)
		}
	})

	mux.HandleFunc("DELETE /api/messages/{local}/{id}", func(w http.ResponseWriter, r *http.Request) {
		local := mailutil.NormalizeLocal(r.PathValue("local"))
		id := r.PathValue("id")
		if local == "" || id == "" {
			http.NotFound(w, r)
			return
		}
		if !store.Delete(local, id) {
			http.NotFound(w, r)
			return
		}
		writeJSON(w, http.StatusOK, map[string]bool{"deleted": true})
	})

	mux.HandleFunc("GET /api/messages/{local}/{id}/attachments/{index}", func(w http.ResponseWriter, r *http.Request) {
		local := mailutil.NormalizeLocal(r.PathValue("local"))
		id := r.PathValue("id")
		index, err := strconv.Atoi(r.PathValue("index"))
		if local == "" || id == "" || err != nil {
			http.NotFound(w, r)
			return
		}
		msg, ok := store.Get(local, id)
		if !ok {
			http.NotFound(w, r)
			return
		}
		parsed, err := mailutil.ParseMessage(msg.Raw)
		if err != nil || index < 0 || index >= len(parsed.Attachments) {
			http.NotFound(w, r)
			return
		}
		attachment := parsed.Attachments[index]
		filename := attachment.Filename
		if filename == "" {
			filename = "attachment.bin"
		}
		w.Header().Set("Content-Type", attachment.ContentType)
		w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": filename}))
		w.Header().Set("Content-Length", strconv.Itoa(len(attachment.Data)))
		w.Header().Set("X-Content-Type-Options", "nosniff")
		_, _ = w.Write(attachment.Data)
	})

	mux.HandleFunc("GET /api/events/{local}", func(w http.ResponseWriter, r *http.Request) {
		local := mailutil.NormalizeLocal(r.PathValue("local"))
		if local == "" {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "无效的邮箱地址"})
			return
		}
		flusher, ok := w.(http.Flusher)
		if !ok {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "streaming unsupported"})
			return
		}

		store.CreateAddress(local)
		ch, unsub := store.Subscribe(local)
		defer unsub()

		w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache, no-transform")
		w.Header().Set("Connection", "keep-alive")
		w.Header().Set("X-Accel-Buffering", "no")
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprint(w, ": connected\n\n")
		flusher.Flush()

		heartbeat := time.NewTicker(25 * time.Second)
		defer heartbeat.Stop()

		for {
			select {
			case <-r.Context().Done():
				return
			case <-heartbeat.C:
				if _, err := fmt.Fprint(w, ": keepalive\n\n"); err != nil {
					return
				}
				flusher.Flush()
			case ev, open := <-ch:
				if !open {
					return
				}
				payload, err := json.Marshal(ev)
				if err != nil {
					continue
				}
				if _, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", ev.Type, payload); err != nil {
					return
				}
				flusher.Flush()
			}
		}
	})

	mux.HandleFunc("POST /api/send", func(w http.ResponseWriter, r *http.Request) {
		r.Body = http.MaxBytesReader(w, r.Body, maxSendBodyBytes)

		var req struct {
			From       string   `json:"from"`
			To         []string `json:"to"`
			ReplyTo    string   `json:"replyTo"`
			InReplyTo  string   `json:"inReplyTo"`
			References string   `json:"references"`
			Subject    string   `json:"subject"`
			Body       string   `json:"body"`
			HTML       string   `json:"html"`
		}

		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			var maxErr *http.MaxBytesError
			if errors.As(err, &maxErr) {
				writeJSON(w, http.StatusRequestEntityTooLarge, map[string]string{"error": "邮件请求体过大（上限 2MB）"})
				return
			}
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "无效的请求格式"})
			return
		}

		fromLocal := mailutil.NormalizeLocal(req.From)
		if fromLocal == "" {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "发件人不能为空"})
			return
		}

		recipients := make([]string, 0, len(req.To))
		for _, to := range req.To {
			if trimmed := strings.TrimSpace(to); trimmed != "" {
				recipients = append(recipients, trimmed)
			}
		}
		if len(recipients) == 0 {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "收件人不能为空"})
			return
		}
		if len(recipients) > maxSendRecipients {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": fmt.Sprintf("单次收件人数量不能超过 %d 个", maxSendRecipients)})
			return
		}
		if strings.TrimSpace(req.Subject) == "" {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "主题不能为空"})
			return
		}
		if strings.TrimSpace(req.Body) == "" && strings.TrimSpace(req.HTML) == "" {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "邮件内容不能为空"})
			return
		}
		if smtpClient == nil {
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "发件服务未就绪"})
			return
		}

		if !store.AddressExists(fromLocal) {
			store.CreateAddress(fromLocal)
			log.Printf("自动创建发件邮箱: %s@%s", fromLocal, domain)
		}

		fromAddr := fmt.Sprintf("%s@%s", fromLocal, domain)
		msg := smtpclient.Message{
			From:       fromAddr,
			To:         recipients,
			ReplyTo:    req.ReplyTo,
			InReplyTo:  req.InReplyTo,
			References: req.References,
			Subject:    req.Subject,
			Body:       req.Body,
			HTML:       req.HTML,
		}

		if err := smtpClient.Send(msg); err != nil {
			log.Printf("发送邮件失败 (from=%s): %v", fromAddr, err)
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}

		log.Printf("邮件已发送: from=%s, to=%v, subject=%s", fromAddr, recipients, mailutil.SanitizeHeaderValue(req.Subject))
		writeJSON(w, http.StatusOK, map[string]any{
			"success": true,
			"message": "邮件已发送",
			"from":    fromAddr,
		})
	})

	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		data, err := webFS.ReadFile("web/index.html")
		if err != nil {
			http.Error(w, "UI unavailable", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write(data)
	})

	mux.HandleFunc("GET /view/{local}/{id}", func(w http.ResponseWriter, r *http.Request) {
		local := mailutil.NormalizeLocal(r.PathValue("local"))
		id := r.PathValue("id")
		if local == "" || id == "" {
			http.NotFound(w, r)
			return
		}
		msg, ok := store.Get(local, id)
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(renderMessageDetailPage(msg, local, domain)))
	})

	mux.HandleFunc("GET /static/{path...}", func(w http.ResponseWriter, r *http.Request) {
		rel := r.PathValue("path")
		if rel == "" || strings.HasSuffix(rel, "/") || strings.HasSuffix(rel, ".html") {
			http.NotFound(w, r)
			return
		}
		staticHandler.ServeHTTP(w, r)
	})

	return withSecurityHeaders(mux)
}

func withSecurityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "no-referrer")
		next.ServeHTTP(w, r)
	})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(v); err != nil {
		log.Printf("writeJSON: %v", err)
	}
}
