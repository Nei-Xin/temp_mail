package httpapi

import (
	"embed"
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

//go:embed web/*
var webFS embed.FS

const (
	maxSendBodyBytes  = 2 << 20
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
		writeJSON(w, http.StatusOK, map[string]any{
			"domain": domain, "ttl": int(store.TTL().Minutes()),
			"ttlSeconds": int(store.TTL().Seconds()), "relayEnabled": smtpClient != nil && smtpClient.RelayEnabled(),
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
		created := store.CreateAddress(mailutil.NormalizeLocal(rawLocal))
		writeJSON(w, http.StatusOK, map[string]any{
			"address": created + "@" + domain, "local": created, "domain": domain,
			"ttl": int(store.TTL().Minutes()), "ttlSeconds": int(store.TTL().Seconds()),
		})
	})

	mux.HandleFunc("GET /api/messages/{local}", func(w http.ResponseWriter, r *http.Request) {
		if local := mailutil.NormalizeLocal(r.PathValue("local")); local == "" {
			writeErr(w, http.StatusBadRequest, "无效的邮箱地址")
		} else {
			writeJSON(w, http.StatusOK, store.List(local))
		}
	})
	mux.HandleFunc("DELETE /api/messages/{local}", func(w http.ResponseWriter, r *http.Request) {
		if local := mailutil.NormalizeLocal(r.PathValue("local")); local == "" {
			writeErr(w, http.StatusBadRequest, "无效的邮箱地址")
		} else {
			writeJSON(w, http.StatusOK, map[string]int{"deleted": store.Clear(local)})
		}
	})

	mux.HandleFunc("GET /api/messages/{local}/{id}", func(w http.ResponseWriter, r *http.Request) {
		msg, local, ok := lookupMsg(w, r, store)
		if !ok {
			return
		}
		switch r.URL.Query().Get("format") {
		case "raw":
			w.Header().Set("Content-Type", "message/rfc822; charset=utf-8")
			if r.URL.Query().Get("download") == "1" {
				w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": "message-" + msg.ID + ".eml"}))
			}
			_, _ = w.Write(msg.Raw)
		case "detail":
			writeJSON(w, http.StatusOK, buildMessageDetail(msg, local, domain))
		default:
			writeJSON(w, http.StatusOK, msg)
		}
	})
	mux.HandleFunc("DELETE /api/messages/{local}/{id}", func(w http.ResponseWriter, r *http.Request) {
		local, id := mailutil.NormalizeLocal(r.PathValue("local")), r.PathValue("id")
		if local == "" || id == "" || !store.Delete(local, id) {
			http.NotFound(w, r)
			return
		}
		writeJSON(w, http.StatusOK, map[string]bool{"deleted": true})
	})
	mux.HandleFunc("GET /api/messages/{local}/{id}/attachments/{index}", func(w http.ResponseWriter, r *http.Request) {
		msg, _, ok := lookupMsg(w, r, store)
		if !ok {
			return
		}
		idx, err := strconv.Atoi(r.PathValue("index"))
		parsed, pErr := mailutil.ParseMessage(msg.Raw)
		if err != nil || pErr != nil || idx < 0 || idx >= len(parsed.Attachments) {
			http.NotFound(w, r)
			return
		}
		att := parsed.Attachments[idx]
		name := att.Filename
		if name == "" {
			name = "attachment.bin"
		}
		w.Header().Set("Content-Type", att.ContentType)
		w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": name}))
		w.Header().Set("Content-Length", strconv.Itoa(len(att.Data)))
		_, _ = w.Write(att.Data)
	})

	mux.HandleFunc("GET /api/events/{local}", func(w http.ResponseWriter, r *http.Request) {
		local := mailutil.NormalizeLocal(r.PathValue("local"))
		if local == "" {
			writeErr(w, http.StatusBadRequest, "无效的邮箱地址")
			return
		}
		flusher, ok := w.(http.Flusher)
		if !ok {
			writeErr(w, http.StatusInternalServerError, "streaming unsupported")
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

		hb := time.NewTicker(25 * time.Second)
		defer hb.Stop()
		for {
			select {
			case <-r.Context().Done():
				return
			case <-hb.C:
				if _, err := fmt.Fprint(w, ": keepalive\n\n"); err != nil {
					return
				}
				flusher.Flush()
			case ev, open := <-ch:
				if !open {
					return
				}
				if payload, err := json.Marshal(ev); err == nil {
					if _, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", ev.Type, payload); err != nil {
						return
					}
					flusher.Flush()
				}
			}
		}
	})

	mux.HandleFunc("POST /api/send", func(w http.ResponseWriter, r *http.Request) {
		r.Body = http.MaxBytesReader(w, r.Body, maxSendBodyBytes)
		var req struct {
			From, ReplyTo, InReplyTo, References, Subject, Body, HTML string
			To                                                        []string
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			var maxErr *http.MaxBytesError
			if errors.As(err, &maxErr) {
				writeErr(w, http.StatusRequestEntityTooLarge, "邮件请求体过大（上限 2MB）")
				return
			}
			writeErr(w, http.StatusBadRequest, "无效的请求格式")
			return
		}
		fromLocal := mailutil.NormalizeLocal(req.From)
		if fromLocal == "" {
			writeErr(w, http.StatusBadRequest, "发件人不能为空")
			return
		}
		var rcpts []string
		for _, to := range req.To {
			if t := strings.TrimSpace(to); t != "" {
				rcpts = append(rcpts, t)
			}
		}
		switch {
		case len(rcpts) == 0:
			writeErr(w, http.StatusBadRequest, "收件人不能为空")
		case len(rcpts) > maxSendRecipients:
			writeErr(w, http.StatusBadRequest, fmt.Sprintf("单次收件人数量不能超过 %d 个", maxSendRecipients))
		case strings.TrimSpace(req.Subject) == "":
			writeErr(w, http.StatusBadRequest, "主题不能为空")
		case strings.TrimSpace(req.Body) == "" && strings.TrimSpace(req.HTML) == "":
			writeErr(w, http.StatusBadRequest, "邮件内容不能为空")
		case smtpClient == nil:
			writeErr(w, http.StatusServiceUnavailable, "发件服务未就绪")
		default:
			if !store.AddressExists(fromLocal) {
				store.CreateAddress(fromLocal)
			}
			fromAddr := fromLocal + "@" + domain
			err := smtpClient.Send(smtpclient.Message{
				From: fromAddr, To: rcpts, ReplyTo: req.ReplyTo,
				InReplyTo: req.InReplyTo, References: req.References,
				Subject: req.Subject, Body: req.Body, HTML: req.HTML,
			})
			if err != nil {
				log.Printf("发送邮件失败 (from=%s): %v", fromAddr, err)
				writeErr(w, http.StatusInternalServerError, err.Error())
				return
			}
			log.Printf("邮件已发送: from=%s, to=%v, subject=%s", fromAddr, rcpts, mailutil.SanitizeHeaderValue(req.Subject))
			writeJSON(w, http.StatusOK, map[string]any{"success": true, "message": "邮件已发送", "from": fromAddr})
		}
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
		if msg, local, ok := lookupMsg(w, r, store); ok {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte(renderMessageDetailPage(msg, local, domain)))
		}
	})
	mux.HandleFunc("GET /static/{path...}", func(w http.ResponseWriter, r *http.Request) {
		rel := r.PathValue("path")
		if rel == "" || strings.HasSuffix(rel, "/") || strings.HasSuffix(rel, ".html") {
			http.NotFound(w, r)
			return
		}
		staticHandler.ServeHTTP(w, r)
	})

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "no-referrer")
		mux.ServeHTTP(w, r)
	})
}

func lookupMsg(w http.ResponseWriter, r *http.Request, store storage.Store) (storage.Message, string, bool) {
	local, id := mailutil.NormalizeLocal(r.PathValue("local")), r.PathValue("id")
	if local == "" || id == "" {
		http.NotFound(w, r)
		return storage.Message{}, "", false
	}
	msg, ok := store.Get(local, id)
	if !ok {
		http.NotFound(w, r)
		return storage.Message{}, "", false
	}
	return msg, local, true
}

func writeErr(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(v); err != nil {
		log.Printf("writeJSON: %v", err)
	}
}
