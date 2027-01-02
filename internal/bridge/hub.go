package bridge

import (
	"encoding/json"
	"sync"
)

// Event is one bridge event with a monotonic revision.
type Event struct {
	Revision uint64          `json:"revision"`
	Type     string          `json:"type"`
	Data     json.RawMessage `json:"data"`
}

// EventHub is an in-process fan-out for bridge events with a bounded replay
// buffer. Clients reconnect with ?since=<revision> to replay recent events.
type EventHub struct {
	mu   sync.Mutex
	rev  uint64
	buf  []Event
	max  int
	subs map[chan Event]struct{}
}

// NewEventHub creates a hub retaining at most max events for replay.
func NewEventHub(max int) *EventHub {
	if max <= 0 {
		max = 128
	}
	return &EventHub{max: max, subs: map[chan Event]struct{}{}}
}

// Publish records an event, assigns its revision, and fans it out to current
// subscribers. Slow subscribers drop events rather than blocking the hub.
func (h *EventHub) Publish(eventType string, data any) Event {
	raw, err := json.Marshal(data)
	if err != nil {
		raw = json.RawMessage(`null`)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.rev++
	ev := Event{Revision: h.rev, Type: eventType, Data: raw}
	h.buf = append(h.buf, ev)
	if len(h.buf) > h.max {
		h.buf = h.buf[len(h.buf)-h.max:]
	}
	for ch := range h.subs {
		select {
		case ch <- ev:
		default:
		}
	}
	return ev
}

// Subscribe registers a new subscriber. It returns the buffered events strictly
// after since, a channel of live events, and a cancel func the caller must call
// when it stops reading.
func (h *EventHub) Subscribe(since uint64) (replay []Event, ch <-chan Event, cancel func()) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, ev := range h.buf {
		if ev.Revision > since {
			replay = append(replay, ev)
		}
	}
	c := make(chan Event, 32)
	h.subs[c] = struct{}{}
	var once sync.Once
	cancel = func() {
		once.Do(func() {
			h.mu.Lock()
			defer h.mu.Unlock()
			delete(h.subs, c)
			close(c)
		})
	}
	return replay, c, cancel
}

// Revision returns the latest published revision.
func (h *EventHub) Revision() uint64 {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.rev
}

// Count returns the number of buffered events.
func (h *EventHub) Count() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.buf)
}
