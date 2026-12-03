package smtpserver

import (
	"net"
	"net/smtp"
	"strings"
	"sync"
	"testing"
	"time"

	"temp_mail/internal/storage"
)

type recordingNotifier struct {
	mu       sync.Mutex
	messages []storage.Message
}

func (n *recordingNotifier) Notify(msg storage.Message) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.messages = append(n.messages, msg)
}

func TestDataNotifiesAfterSaving(t *testing.T) {
	store := storage.NewMemoryStore(time.Minute)
	defer store.Close()
	notifier := &recordingNotifier{}
	s := &session{
		store:      store,
		domain:     "example.com",
		from:       "sender@example.net",
		rcptLocals: []string{store.CreateAddress("inbox")},
		notifier:   notifier,
	}
	raw := "From: Sender <sender@example.net>\r\nX-Forwarded-For: original@example.org\r\nSubject: Hello\r\nContent-Type: text/plain; charset=UTF-8\r\n\r\nYour verification code is 482901"
	if err := s.Data(strings.NewReader(raw)); err != nil {
		t.Fatal(err)
	}
	if len(notifier.messages) != 1 {
		t.Fatalf("notifications = %d, want 1", len(notifier.messages))
	}
	got := notifier.messages[0]
	if got.ID == "" || got.Address != "inbox@example.com" || got.VerificationCode != "482901" {
		t.Fatalf("unexpected notification: %+v", got)
	}
	if got.ForwardedFrom != "original@example.org" {
		t.Fatalf("ForwardedFrom = %q", got.ForwardedFrom)
	}
	if len(store.List("inbox")) != 1 {
		t.Fatal("message was not saved")
	}
}

func TestSMTPServerEndToEndMultiRcptResetAndShutdown(t *testing.T) {
	store := storage.NewMemoryStore(time.Minute)
	defer store.Close()
	notifier := &recordingNotifier{}
	srv := NewServer(store, "example.com", notifier)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	serveErr := make(chan error, 1)
	go func() {
		serveErr <- srv.Serve(ln)
	}()

	addr := ln.Addr().String()
	client, err := smtp.Dial(addr)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()

	// Transaction 1: Mixed case + plus addressing + multiple recipients
	if err := client.Hello("tester"); err != nil {
		t.Fatal(err)
	}
	if err := client.Mail("sender@remote.net"); err != nil {
		t.Fatal(err)
	}
	if err := client.Rcpt("Alice+promo@EXAMPLE.COM"); err != nil {
		t.Fatal(err)
	}
	if err := client.Rcpt("BOB@example.com"); err != nil {
		t.Fatal(err)
	}
	if err := client.Rcpt("bad@otherdomain.net"); err == nil {
		t.Fatal("expected foreign domain to be rejected")
	}

	w, err := client.Data()
	if err != nil {
		t.Fatal(err)
	}
	_, _ = w.Write([]byte("Subject: Multi\r\nContent-Type: text/plain\r\n\r\nFirst mail"))
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}

	if got := store.List("alice"); len(got) != 1 || got[0].Subject != "Multi" {
		t.Fatalf("alice messages = %+v", got)
	}
	if got := store.List("bob"); len(got) != 1 || got[0].Subject != "Multi" {
		t.Fatalf("bob messages = %+v", got)
	}

	// Transaction 2 after Reset: only carol should receive it
	if err := client.Reset(); err != nil {
		t.Fatal(err)
	}
	if err := client.Mail("sender2@remote.net"); err != nil {
		t.Fatal(err)
	}
	if err := client.Rcpt("carol@example.com"); err != nil {
		t.Fatal(err)
	}
	w2, err := client.Data()
	if err != nil {
		t.Fatal(err)
	}
	_, _ = w2.Write([]byte("Subject: Second\r\n\r\nOnly carol"))
	if err := w2.Close(); err != nil {
		t.Fatal(err)
	}
	_ = client.Quit()

	if len(store.List("alice")) != 1 || len(store.List("bob")) != 1 {
		t.Fatal("alice/bob should not receive second mail after Reset")
	}
	if got := store.List("carol"); len(got) != 1 || got[0].Subject != "Second" {
		t.Fatalf("carol messages = %+v", got)
	}

	if err := srv.Shutdown(); err != nil {
		t.Fatalf("Shutdown error: %v", err)
	}
	if err := <-serveErr; err != nil {
		t.Fatalf("Serve returned non-nil after Shutdown: %v", err)
	}
}
