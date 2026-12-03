package main

import (
	"context"
	"crypto/tls"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"temp_mail/internal/httpapi"
	"temp_mail/internal/smtpclient"
	"temp_mail/internal/smtpserver"
	"temp_mail/internal/storage"
	"temp_mail/internal/telegram"
)

func main() {
	httpAddr := getenv("HTTP_ADDR", ":8080")
	smtpAddr := getenv("SMTP_ADDR", ":2525")
	domain := getenv("DOMAIN", "tmp.local")

	ttlStr := getenv("MESSAGE_TTL", "30m")
	ttl, err := time.ParseDuration(ttlStr)
	if err != nil || ttl <= 0 {
		log.Fatalf("invalid MESSAGE_TTL (%q): must be a positive duration", ttlStr)
	}

	maxMessages := getenvInt("MAX_MESSAGES", storage.DefaultMaxMessages)
	maxStoreMB := getenvInt("MAX_STORE_MB", 256)
	var maxBytes int64
	if maxStoreMB > 0 {
		maxBytes = int64(maxStoreMB) * 1024 * 1024
	}
	store := storage.NewMemoryStoreWithLimits(ttl, maxMessages, maxBytes)

	var tgNotifier *telegram.Dispatcher
	tgToken := os.Getenv("TG_BOT_TOKEN")
	tgChatID := os.Getenv("TG_CHAT_ID")
	if (tgToken == "") != (tgChatID == "") {
		log.Fatal("TG_BOT_TOKEN and TG_CHAT_ID must be configured together")
	}
	if tgToken != "" {
		tgNotifier = telegram.NewDispatcher(tgToken, tgChatID)
		log.Printf("Telegram forwarding enabled for chat %s", tgChatID)
	}

	var smtpSrv *smtpserver.Server
	if tgNotifier != nil {
		smtpSrv = smtpserver.NewServer(store, domain, tgNotifier)
	} else {
		smtpSrv = smtpserver.NewServer(store, domain)
	}

	tlsCert := os.Getenv("SMTP_TLS_CERT")
	tlsKey := os.Getenv("SMTP_TLS_KEY")
	if (tlsCert == "") != (tlsKey == "") {
		log.Fatal("SMTP_TLS_CERT and SMTP_TLS_KEY must be configured together")
	}
	if tlsCert != "" {
		cert, err := tls.LoadX509KeyPair(tlsCert, tlsKey)
		if err != nil {
			log.Fatalf("load SMTP TLS keypair: %v", err)
		}
		smtpSrv.SetTLSConfig(&tls.Config{
			Certificates: []tls.Certificate{cert},
			MinVersion:   tls.VersionTLS12,
		})
		log.Printf("SMTP STARTTLS enabled")
	}

	clientOpts := []smtpclient.Option{
		smtpclient.WithLocalDeliver(smtpSrv.DeliverLocal),
	}
	if relayHost := strings.TrimSpace(os.Getenv("RELAY_HOST")); relayHost != "" {
		relayCfg := smtpclient.RelayConfig{
			Host:               relayHost,
			Port:               os.Getenv("RELAY_PORT"),
			Username:           os.Getenv("RELAY_USER"),
			Password:           os.Getenv("RELAY_PASS"),
			UseTLS:             getenvBool("RELAY_TLS"),
			InsecureSkipVerify: getenvBool("RELAY_INSECURE_SKIP_VERIFY"),
		}
		clientOpts = append(clientOpts, smtpclient.WithRelay(relayCfg))
		log.Printf("Outbound SMTP relay enabled: %s", relayHost)
	} else {
		log.Printf("Outbound SMTP client enabled (direct MX + local loopback) for domain: %s", domain)
	}

	smtpClient := smtpclient.NewClient(domain, clientOpts...)

	mux := httpapi.NewMux(store, domain, smtpClient)
	httpSrv := &http.Server{
		Addr:              httpAddr,
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      0, // Keep 0 so long-lived SSE streams are not terminated.
		IdleTimeout:       120 * time.Second,
	}

	go func() {
		log.Printf("HTTP listening on %s", httpAddr)
		if err := httpSrv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatalf("http server: %v", err)
		}
	}()

	go func() {
		log.Printf("SMTP listening on %s for domain %s", smtpAddr, domain)
		if err := smtpSrv.ListenAndServe(smtpAddr); err != nil {
			log.Fatalf("smtp server: %v", err)
		}
	}()

	stop := make(chan os.Signal, 1)
	signal.Notify(stop, os.Interrupt, syscall.SIGTERM)
	<-stop
	log.Printf("Shutting down...")

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = httpSrv.Shutdown(ctx)
	_ = smtpSrv.Shutdown()
	if tgNotifier != nil {
		tgNotifier.Close()
	}
	store.Close()
}

func getenv(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func getenvInt(k string, def int) int {
	v := strings.TrimSpace(os.Getenv(k))
	if v == "" {
		return def
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		log.Fatalf("invalid %s (%q): %v", k, v, err)
	}
	return n
}

func getenvBool(k string) bool {
	v := strings.ToLower(strings.TrimSpace(os.Getenv(k)))
	return v == "1" || v == "true" || v == "yes"
}
