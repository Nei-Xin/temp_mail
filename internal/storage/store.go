package storage

import (
	"fmt"
	"math/big"
	"sort"
	"strings"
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
	// Text contains the decoded plain-text body for internal integrations.
	Text string `json:"-"`
	// Raw MIME for full fetch.
	Raw []byte `json:"-"`
}

// Event describes real-time mailbox mutations pushed over SSE.
type Event struct {
	Type    string   `json:"type"` // "message", "delete", "clear"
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
	messages       map[string]map[string]Message // addr -> id -> message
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
		ttl:            ttl,
		maxMessages:    maxMessages,
		maxBytes:       maxBytes,
		messages:       make(map[string]map[string]Message),
		addrLastActive: make(map[string]time.Time),
		subs:           make(map[string]map[chan Event]struct{}),
		stopCh:         make(chan struct{}),
	}
	go ms.gcLoop()
	return ms
}

// uuidToBase36 converts a UUID to a base36 (lowercase) string with 8 characters.
func uuidToBase36() string {
	id := uuid.New()

	var num big.Int
	num.SetBytes(id[:])

	const base36Chars = "0123456789abcdefghijklmnopqrstuvwxyz"
	base := big.NewInt(36)

	if num.Sign() == 0 {
		return "00000000"
	}

	var digits []byte
	temp := new(big.Int).Set(&num)
	zero := big.NewInt(0)
	mod := new(big.Int)

	for temp.Cmp(zero) > 0 {
		temp.DivMod(temp, base, mod)
		digits = append(digits, base36Chars[mod.Int64()])
	}

	var encoded strings.Builder
	for i := len(digits) - 1; i >= 0; i-- {
		encoded.WriteByte(digits[i])
	}

	result := encoded.String()
	if len(result) > 8 {
		return result[:8]
	}
	for len(result) < 8 {
		result = "0" + result
	}
	return result
}

func estimateMessageBytes(msg Message) int64 {
	return int64(len(msg.Raw) + len(msg.Text) + len(msg.Subject) + len(msg.From) + len(msg.Snippet) + 512)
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
	_, exists := m.messages[local]
	return exists
}

func (m *MemoryStore) Save(addr string, msg Message) (Message, error) {
	msgBytes := estimateMessageBytes(msg)
	if m.maxBytes > 0 && msgBytes > m.maxBytes {
		return Message{}, fmt.Errorf("message size (%d bytes) exceeds store limit (%d bytes)", msgBytes, m.maxBytes)
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	now := time.Now()
	if msg.ID == "" {
		msg.ID = uuid.NewString()
	}
	msg.CreatedAt = now
	msg.ExpiresAt = now.Add(m.ttl)

	if msgs, ok := m.messages[addr]; ok {
		if prev, exists := msgs[msg.ID]; exists {
			m.removeMessageLocked(addr, msg.ID, prev)
		}
	}

	if m.overLimitLocked(1, msgBytes) {
		m.purgeExpiredLocked(now)
	}
	for m.overLimitLocked(1, msgBytes) {
		if !m.evictOldestLocked() {
			break
		}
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

func (m *MemoryStore) overLimitLocked(addCount int, addBytes int64) bool {
	if m.maxMessages > 0 && m.totalMessages+addCount > m.maxMessages {
		return true
	}
	if m.maxBytes > 0 && m.totalBytes+addBytes > m.maxBytes {
		return true
	}
	return false
}

func (m *MemoryStore) removeMessageLocked(addr, id string, msg Message) {
	if msgs, ok := m.messages[addr]; ok {
		delete(msgs, id)
	}
	if m.totalMessages > 0 {
		m.totalMessages--
	}
	m.totalBytes -= estimateMessageBytes(msg)
	if m.totalBytes < 0 {
		m.totalBytes = 0
	}
}

func (m *MemoryStore) evictOldestLocked() bool {
	var oldestAddr string
	var oldestID string
	var oldestMsg Message
	found := false

	for addr, msgs := range m.messages {
		for id, msg := range msgs {
			if !found || msg.CreatedAt.Before(oldestMsg.CreatedAt) {
				oldestAddr = addr
				oldestID = id
				oldestMsg = msg
				found = true
			}
		}
	}
	if !found {
		return false
	}
	m.removeMessageLocked(oldestAddr, oldestID, oldestMsg)
	return true
}

func (m *MemoryStore) List(addr string) []Message {
	m.mu.RLock()
	defer m.mu.RUnlock()
	now := time.Now()
	msgs := m.messages[addr]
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
	msgs, ok := m.messages[addr]
	if !ok {
		return Message{}, false
	}
	msg, ok := msgs[id]
	if !ok || time.Now().After(msg.ExpiresAt) {
		return Message{}, false
	}
	return msg, true
}

func (m *MemoryStore) Delete(addr, id string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	msgs, ok := m.messages[addr]
	if !ok {
		return false
	}
	msg, ok := msgs[id]
	if !ok {
		return false
	}
	m.removeMessageLocked(addr, id, msg)
	m.publishLocked(addr, Event{Type: "delete", ID: id})
	return true
}

func (m *MemoryStore) Clear(addr string) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	msgs, ok := m.messages[addr]
	if !ok || len(msgs) == 0 {
		return 0
	}
	deleted := len(msgs)
	for id, msg := range msgs {
		m.removeMessageLocked(addr, id, msg)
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
	unsub := func() {
		once.Do(func() {
			m.mu.Lock()
			defer m.mu.Unlock()
			if subs, ok := m.subs[addr]; ok {
				delete(subs, ch)
				if len(subs) == 0 {
					delete(m.subs, addr)
				}
			}
		})
	}
	return ch, unsub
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
				m.removeMessageLocked(addr, id, msg)
			}
		}
		if len(msgs) == 0 {
			// Keep recently active empty mailboxes until they have been idle for a full TTL.
			if len(m.subs[addr]) > 0 {
				continue
			}
			lastActive, ok := m.addrLastActive[addr]
			if !ok || now.Sub(lastActive) > m.ttl {
				delete(m.messages, addr)
				delete(m.addrLastActive, addr)
			}
		}
	}
}

func (m *MemoryStore) TTL() time.Duration { return m.ttl }

func (m *MemoryStore) gcLoop() {
	interval := m.ttl / 2
	if interval < 5*time.Second {
		interval = 5 * time.Second
	}
	if interval > time.Minute {
		interval = time.Minute
	}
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
