package storage

import (
	"encoding/binary"
	"fmt"
	"sort"
	"strconv"
	"sync"
	"time"

	"github.com/google/uuid"
)

const (
	DefaultMaxMessages = 5000
	DefaultMaxBytes    = 256 * 1024 * 1024
)

type Message struct {
	ID               string    `json:"id"`
	Address          string    `json:"address"`
	From             string    `json:"from"`
	ForwardedFrom    string    `json:"forwardedFrom,omitempty"`
	Subject          string    `json:"subject"`
	Snippet          string    `json:"snippet"`
	VerificationCode string    `json:"verificationCode,omitempty"`
	HasHTML          bool      `json:"hasHtml"`
	AttachmentCount  int       `json:"attachmentCount"`
	CreatedAt        time.Time `json:"createdAt"`
	ExpiresAt        time.Time `json:"expiresAt"`
	Text             string    `json:"-"`
	Raw              []byte    `json:"-"`
}

// Event describes real-time mailbox mutations pushed over SSE.
type Event struct {
	Type    string   `json:"type"`
	Message *Message `json:"message,omitempty"`
	ID      string   `json:"id,omitempty"`
}

type Store interface {
	CreateAddress(local string) string
	AddressExists(local string) bool
	Save(addr string, msg Message) (Message, error)
	List(addr string) []Message
	Get(addr, id string) (Message, bool)
	Delete(addr, id string) bool
	Clear(addr string) int
	Subscribe(addr string) (<-chan Event, func())
	PurgeExpired()
	TTL() time.Duration
	Close()
}

type MemoryStore struct {
	mu             sync.RWMutex
	ttl            time.Duration
	maxMessages    int
	maxBytes       int64
	totalMessages  int
	totalBytes     int64
	messages       map[string]map[string]Message
	addrLastActive map[string]time.Time
	subs           map[string]map[chan Event]struct{}
	closed         bool
	stopCh         chan struct{}
	closeOnce      sync.Once
}

func NewMemoryStore(ttl time.Duration) *MemoryStore {
	return NewMemoryStoreWithLimits(ttl, DefaultMaxMessages, DefaultMaxBytes)
}

func NewMemoryStoreWithLimits(ttl time.Duration, maxMessages int, maxBytes int64) *MemoryStore {
	ms := &MemoryStore{
		ttl: ttl, maxMessages: maxMessages, maxBytes: maxBytes,
		messages: make(map[string]map[string]Message), addrLastActive: make(map[string]time.Time),
		subs: make(map[string]map[chan Event]struct{}), stopCh: make(chan struct{}),
	}
	go ms.gcLoop()
	return ms
}

func uuidToBase36() string {
	id := uuid.New()
	s := strconv.FormatUint(binary.BigEndian.Uint64(id[:8]), 36)
	if len(s) >= 8 {
		return s[:8]
	}
	return stringsRepeatZero(8-len(s)) + s
}

func stringsRepeatZero(n int) string {
	const zeros = "00000000"
	return zeros[:n]
}

func estimateBytes(m Message) int64 {
	return int64(len(m.Raw) + len(m.Text) + len(m.Subject) + len(m.From) + len(m.Snippet) + 512)
}

func (m *MemoryStore) CreateAddress(local string) string {
	if local == "" {
		local = uuidToBase36()
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.messages[local]; !ok {
		m.messages[local] = make(map[string]Message)
	}
	m.addrLastActive[local] = time.Now()
	return local
}

func (m *MemoryStore) AddressExists(local string) bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	_, ok := m.messages[local]
	return ok
}

func (m *MemoryStore) Save(addr string, msg Message) (Message, error) {
	msgBytes := estimateBytes(msg)
	if m.maxBytes > 0 && msgBytes > m.maxBytes {
		return Message{}, fmt.Errorf("message size (%d bytes) exceeds store limit (%d bytes)", msgBytes, m.maxBytes)
	}
	m.mu.Lock()
	defer m.mu.Unlock()

	now := time.Now()
	if msg.ID == "" {
		msg.ID = uuid.NewString()
	}
	msg.CreatedAt, msg.ExpiresAt = now, now.Add(m.ttl)

	if prev, ok := m.messages[addr][msg.ID]; ok {
		m.removeLocked(addr, msg.ID, prev)
	}
	if m.overLimitLocked(msgBytes) {
		m.purgeExpiredLocked(now)
	}
	for m.overLimitLocked(msgBytes) && m.evictOldestLocked() {
	}

	if _, ok := m.messages[addr]; !ok {
		m.messages[addr] = make(map[string]Message)
	}
	m.messages[addr][msg.ID] = msg
	m.addrLastActive[addr] = now
	m.totalMessages++
	m.totalBytes += msgBytes

	msgCopy := msg
	m.publishLocked(addr, Event{Type: "message", Message: &msgCopy})
	return msg, nil
}

func (m *MemoryStore) overLimitLocked(addBytes int64) bool {
	return (m.maxMessages > 0 && m.totalMessages+1 > m.maxMessages) ||
		(m.maxBytes > 0 && m.totalBytes+addBytes > m.maxBytes)
}

func (m *MemoryStore) removeLocked(addr, id string, msg Message) {
	delete(m.messages[addr], id)
	if m.totalMessages > 0 {
		m.totalMessages--
	}
	m.totalBytes = max(0, m.totalBytes-estimateBytes(msg))
}

func (m *MemoryStore) evictOldestLocked() bool {
	var oldAddr, oldID string
	var oldMsg Message
	found := false
	for addr, msgs := range m.messages {
		for id, msg := range msgs {
			if !found || msg.CreatedAt.Before(oldMsg.CreatedAt) {
				oldAddr, oldID, oldMsg, found = addr, id, msg, true
			}
		}
	}
	if !found {
		return false
	}
	m.removeLocked(oldAddr, oldID, oldMsg)
	return true
}

func (m *MemoryStore) List(addr string) []Message {
	m.mu.RLock()
	defer m.mu.RUnlock()
	now, msgs := time.Now(), m.messages[addr]
	out := make([]Message, 0, len(msgs))
	for _, msg := range msgs {
		if !now.After(msg.ExpiresAt) {
			out = append(out, msg)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].ID < out[j].ID
		}
		return out[i].CreatedAt.After(out[j].CreatedAt)
	})
	return out
}

func (m *MemoryStore) Get(addr, id string) (Message, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	msg, ok := m.messages[addr][id]
	if !ok || time.Now().After(msg.ExpiresAt) {
		return Message{}, false
	}
	return msg, true
}

func (m *MemoryStore) Delete(addr, id string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	msg, ok := m.messages[addr][id]
	if !ok {
		return false
	}
	m.removeLocked(addr, id, msg)
	m.publishLocked(addr, Event{Type: "delete", ID: id})
	return true
}

func (m *MemoryStore) Clear(addr string) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	msgs := m.messages[addr]
	if len(msgs) == 0 {
		return 0
	}
	deleted := len(msgs)
	for id, msg := range msgs {
		m.removeLocked(addr, id, msg)
	}
	m.addrLastActive[addr] = time.Now()
	m.publishLocked(addr, Event{Type: "clear"})
	return deleted
}

func (m *MemoryStore) Subscribe(addr string) (<-chan Event, func()) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		ch := make(chan Event)
		close(ch)
		return ch, func() {}
	}
	ch := make(chan Event, 32)
	if _, ok := m.subs[addr]; !ok {
		m.subs[addr] = make(map[chan Event]struct{})
	}
	m.subs[addr][ch] = struct{}{}
	m.addrLastActive[addr] = time.Now()

	var once sync.Once
	return ch, func() {
		once.Do(func() {
			m.mu.Lock()
			defer m.mu.Unlock()
			delete(m.subs[addr], ch)
			if len(m.subs[addr]) == 0 {
				delete(m.subs, addr)
			}
		})
	}
}

func (m *MemoryStore) publishLocked(addr string, ev Event) {
	if m.closed {
		return
	}
	for ch := range m.subs[addr] {
		select {
		case ch <- ev:
		default:
		}
	}
}

func (m *MemoryStore) PurgeExpired() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.purgeExpiredLocked(time.Now())
}

func (m *MemoryStore) purgeExpiredLocked(now time.Time) {
	for addr, msgs := range m.messages {
		for id, msg := range msgs {
			if now.After(msg.ExpiresAt) {
				m.removeLocked(addr, id, msg)
			}
		}
		if len(msgs) == 0 && len(m.subs[addr]) == 0 {
			if last, ok := m.addrLastActive[addr]; !ok || now.Sub(last) > m.ttl {
				delete(m.messages, addr)
				delete(m.addrLastActive, addr)
			}
		}
	}
}

func (m *MemoryStore) TTL() time.Duration { return m.ttl }

func (m *MemoryStore) gcLoop() {
	interval := min(max(m.ttl/2, 5*time.Second), time.Minute)
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			m.PurgeExpired()
		case <-m.stopCh:
			return
		}
	}
}

func (m *MemoryStore) Close() {
	m.closeOnce.Do(func() {
		close(m.stopCh)
		m.mu.Lock()
		m.closed = true
		for addr, subs := range m.subs {
			for ch := range subs {
				close(ch)
			}
			delete(m.subs, addr)
		}
		m.mu.Unlock()
	})
}
