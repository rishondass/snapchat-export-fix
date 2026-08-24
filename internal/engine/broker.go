package engine

import (
	"encoding/json"
	"sync"
)

// Event is one server-sent-events payload.
type Event struct {
	Type  string          `json:"type"` // progress|unit|warning|state|done
	JobID int64           `json:"jobId"`
	Data  json.RawMessage `json:"data,omitempty"`
}

// Broker fans events out to SSE subscribers. Slow subscribers drop events
// rather than blocking the pipeline (SSE clients resync from REST anyway).
type Broker struct {
	mu   sync.Mutex
	subs map[chan Event]struct{}
}

func NewBroker() *Broker {
	return &Broker{subs: make(map[chan Event]struct{})}
}

// Subscribe returns a channel of events and an unsubscribe func.
func (b *Broker) Subscribe() (<-chan Event, func()) {
	ch := make(chan Event, 256)
	b.mu.Lock()
	b.subs[ch] = struct{}{}
	b.mu.Unlock()
	return ch, func() {
		b.mu.Lock()
		delete(b.subs, ch)
		b.mu.Unlock()
	}
}

// Publish sends an event to all subscribers, marshaling data to JSON.
func (b *Broker) Publish(typ string, jobID int64, data any) {
	var raw json.RawMessage
	if data != nil {
		if bts, err := json.Marshal(data); err == nil {
			raw = bts
		}
	}
	ev := Event{Type: typ, JobID: jobID, Data: raw}
	b.mu.Lock()
	defer b.mu.Unlock()
	for ch := range b.subs {
		select {
		case ch <- ev:
		default: // drop for slow consumers
		}
	}
}
