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
	httpAddr, smtpAddr, domain := getenv("HTTP_ADDR", ":8080"), getenv("SMTP_ADDR", ":2525"), getenv("DOMAIN", "tmp.local")
	ttlStr := getenv("MESSAGE_TTL", "30m")
	ttl, err := time.ParseDuration(ttlStr)
	if err != nil || ttl <= 0 {
		log.Fatalf("invalid MESSAGE_TTL (%q): must be a positive duration", ttlStr)
	}

	maxMessages := envInt("MAX_MESSAGES", storage.DefaultMaxMessages)
	maxBytes := int64(envInt("MAX_STORE_MB", 256)) << 20
	if maxBytes < 0 {
		maxBytes = 0
	}
	store := storage.NewMemoryStoreWithLimits(ttl, maxMessages, maxBytes)

	var smtpSrv *smtpserver.Server
	var tgNotifier *telegram.Dispatcher
	if tgToken, tgChat := envPair("TG_BOT_TOKEN", "TG_CHAT_ID"); tgToken != "" {
		tgNotifier = telegram.NewDispatcher(tgToken, tgChat)
		log.Printf("Telegram forwarding enabled for chat %s", tgChat)
		smtpSrv = smtpserver.NewServer(store, domain, tgNotifier)
	} else {
		smtpSrv = smtpserver.NewServer(store, domain)
	}

	if certFile, keyFile := envPair("SMTP_TLS_CERT", "SMTP_TLS_KEY"); certFile != "" {
		cert, err := tls.LoadX509KeyPair(certFile, keyFile)
		if err != nil {
			log.Fatalf("load SMTP TLS keypair: %v", err)
		}
		smtpSrv.SetTLSConfig(&tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12})
		log.Printf("SMTP STARTTLS enabled")
	}

	clientOpts := []smtpclient.Option{smtpclient.WithLocalDeliver(smtpSrv.DeliverLocal)}
	if relayHost := strings.TrimSpace(os.Getenv("RELAY_HOST")); relayHost != "" {
		clientOpts = append(clientOpts, smtpclient.WithRelay(smtpclient.RelayConfig{
			Host:               relayHost,
			Port:               os.Getenv("RELAY_PORT"),
			Username:           os.Getenv("RELAY_USER"),
			Password:           os.Getenv("RELAY_PASS"),
			UseTLS:             envBool("RELAY_TLS"),
			InsecureSkipVerify: envBool("RELAY_INSECURE_SKIP_VERIFY"),
		}))
		log.Printf("Outbound SMTP relay enabled: %s", relayHost)
	} else {
		log.Printf("Outbound SMTP client enabled (direct MX + local loopback) for domain: %s", domain)
	}

	httpSrv := &http.Server{
		Addr:              httpAddr,
		Handler:           httpapi.NewMux(store, domain, smtpclient.NewClient(domain, clientOpts...)),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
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

func envPair(a, b string) (string, string) {
	va, vb := os.Getenv(a), os.Getenv(b)
	if (va == "") != (vb == "") {
		log.Fatalf("%s and %s must be configured together", a, b)
	}
	return va, vb
}

func envInt(k string, def int) int {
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

func envBool(k string) bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(k))) {
	case "1", "true", "yes":
		return true
	}
	return false
}
