package core

import "sync"

const WildcardSession = "*"

// EventBus fans out CanonicalEvents to any attached Surface (Feishu, Web, TUI).
type EventBus struct {
	mu     sync.RWMutex
	nextID uint64
	subs   map[string]map[uint64]chan CanonicalEvent
}

func NewEventBus() *EventBus {
	return &EventBus{
		subs: make(map[string]map[uint64]chan CanonicalEvent),
	}
}

// Subscribe attaches a buffered listener to a specific sessionID or WildcardSession ("*").
// The returned cancel function closes and removes the subscription safely.
func (b *EventBus) Subscribe(sessionID string, bufferSize int) (<-chan CanonicalEvent, func()) {
	if bufferSize <= 0 {
		bufferSize = 64
	}
	ch := make(chan CanonicalEvent, bufferSize)

	b.mu.Lock()
	b.nextID++
	id := b.nextID
	if b.subs[sessionID] == nil {
		b.subs[sessionID] = make(map[uint64]chan CanonicalEvent)
	}
	b.subs[sessionID][id] = ch
	b.mu.Unlock()

	var once sync.Once
	cancel := func() {
		once.Do(func() {
			b.mu.Lock()
			if m, ok := b.subs[sessionID]; ok {
				if sub, exists := m[id]; exists {
					delete(m, id)
					close(sub)
				}
				if len(m) == 0 {
					delete(b.subs, sessionID)
				}
			}
			b.mu.Unlock()
		})
	}
	return ch, cancel
}

// Publish delivers an event non-blockingly to session subscribers and wildcard subscribers.
func (b *EventBus) Publish(ev CanonicalEvent) {
	b.mu.RLock()
	defer b.mu.RUnlock()

	deliver := func(key string) {
		for _, ch := range b.subs[key] {
			select {
			case ch <- ev:
			default:
				// Slow consumer drops live push; clients can always catch up via EventLog replay.
			}
		}
	}

	deliver(ev.SessionID)
	if ev.SessionID != WildcardSession {
		deliver(WildcardSession)
	}
}
