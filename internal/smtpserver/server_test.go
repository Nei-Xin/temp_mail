package smtpserver

import (
	"strings"
	"testing"
	"time"

	"temp_mail/internal/storage"
)

type recordingNotifier struct {
	messages []storage.Message
}

func (n *recordingNotifier) Notify(msg storage.Message) {
	n.messages = append(n.messages, msg)
}

func TestDataNotifiesAfterSaving(t *testing.T) {
	store := storage.NewMemoryStore(time.Minute)
	defer store.Close()
	notifier := &recordingNotifier{}
	s := &session{
		store:     store,
		domain:    "example.com",
		from:      "sender@example.net",
		rcptLocal: store.CreateAddress("inbox"),
		notifier:  notifier,
	}
	raw := "From: Sender <sender@example.net>\r\nX-Forwarded-For: original@example.org\r\nSubject: Hello\r\nContent-Type: text/plain; charset=UTF-8\r\n\r\nMessage body"
	if err := s.Data(strings.NewReader(raw)); err != nil {
		t.Fatal(err)
	}
	if len(notifier.messages) != 1 {
		t.Fatalf("notifications = %d, want 1", len(notifier.messages))
	}
	got := notifier.messages[0]
	if got.ID == "" || got.Address != "inbox@example.com" || got.Text != "Message body" {
		t.Fatalf("unexpected notification: %+v", got)
	}
	if got.ForwardedFrom != "original@example.org" {
		t.Fatalf("ForwardedFrom = %q", got.ForwardedFrom)
	}
	if len(store.List("inbox")) != 1 {
		t.Fatal("message was not saved")
	}
}
