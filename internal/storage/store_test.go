package storage

import (
	"encoding/json"
	"testing"
	"time"
)

func TestMemoryStore_SaveListGet(t *testing.T) {
	ms := NewMemoryStore(500 * time.Millisecond)
	defer ms.Close()

	addr := ms.CreateAddress("test")
	saved, err := ms.Save(addr, Message{From: "a@b", Subject: "hello", Snippet: "world"})
	if err != nil {
		t.Fatal(err)
	}
	if saved.ID == "" {
		t.Fatal("no id")
	}

	list := ms.List(addr)
	if len(list) != 1 {
		t.Fatalf("want 1, got %d", len(list))
	}

	got, ok := ms.Get(addr, saved.ID)
	if !ok {
		t.Fatal("not found")
	}
	if got.Subject != "hello" {
		t.Fatalf("bad subject: %s", got.Subject)
	}
}

func TestMemoryStore_TTL(t *testing.T) {
	ms := NewMemoryStore(80 * time.Millisecond)
	defer ms.Close()
	addr := ms.CreateAddress("ttl")
	saved, _ := ms.Save(addr, Message{Subject: "x"})
	time.Sleep(120 * time.Millisecond)

	// Strict expiry filtering even before PurgeExpired runs.
	if len(ms.List(addr)) != 0 {
		t.Fatal("expected expired in List")
	}
	if _, ok := ms.Get(addr, saved.ID); ok {
		t.Fatal("expected expired in Get")
	}
	ms.PurgeExpired()
}

func TestMemoryStore_ListNeverNil(t *testing.T) {
	ms := NewMemoryStore(time.Minute)
	defer ms.Close()
	list := ms.List("nonexistent")
	data, err := json.Marshal(list)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "[]" {
		t.Fatalf("got %s, want []", data)
	}
}

func TestMemoryStore_EvictionLimits(t *testing.T) {
	ms := NewMemoryStoreWithLimits(time.Minute, 2, 2048)
	defer ms.Close()

	m1, err := ms.Save("a", Message{Subject: "first"})
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(2 * time.Millisecond)
	m2, err := ms.Save("a", Message{Subject: "second"})
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(2 * time.Millisecond)
	m3, err := ms.Save("b", Message{Subject: "third"})
	if err != nil {
		t.Fatal(err)
	}

	if _, ok := ms.Get("a", m1.ID); ok {
		t.Fatal("expected oldest message m1 to be evicted")
	}
	if _, ok := ms.Get("a", m2.ID); !ok {
		t.Fatal("expected m2 to remain")
	}
	if _, ok := ms.Get("b", m3.ID); !ok {
		t.Fatal("expected m3 to remain")
	}

	if _, err := ms.Save("b", Message{Raw: make([]byte, 4096)}); err == nil {
		t.Fatal("expected oversized message to return error")
	}
}

func TestMemoryStore_DeleteClearAndSubscribe(t *testing.T) {
	ms := NewMemoryStore(time.Minute)
	defer ms.Close()

	ch, unsub := ms.Subscribe("inbox")
	defer unsub()

	saved, err := ms.Save("inbox", Message{Subject: "hi"})
	if err != nil {
		t.Fatal(err)
	}

	ev1 := <-ch
	if ev1.Type != "message" || ev1.Message == nil || ev1.Message.ID != saved.ID {
		t.Fatalf("unexpected event 1: %+v", ev1)
	}

	if !ms.Delete("inbox", saved.ID) {
		t.Fatal("expected delete true")
	}
	ev2 := <-ch
	if ev2.Type != "delete" || ev2.ID != saved.ID {
		t.Fatalf("unexpected event 2: %+v", ev2)
	}

	_, _ = ms.Save("inbox", Message{Subject: "one"})
	<-ch
	_, _ = ms.Save("inbox", Message{Subject: "two"})
	<-ch

	if cleared := ms.Clear("inbox"); cleared != 2 {
		t.Fatalf("cleared = %d, want 2", cleared)
	}
	ev3 := <-ch
	if ev3.Type != "clear" {
		t.Fatalf("unexpected event 3: %+v", ev3)
	}

	// Idempotent Close
	ms.Close()
	ms.Close()
}
