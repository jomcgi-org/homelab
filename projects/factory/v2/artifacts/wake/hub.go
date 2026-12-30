package wake

import "sync"

// TurnTopic is the topic of a turn: its commit, the manifest of each resident
// wake, each later request to a resident actor, and its revoke.
func TurnTopic(turnID string) string { return "turn:" + turnID }

// ReviewTopic is the topic of a review pool: each slot or queue place that ends.
func ReviewTopic(poolKey string) string { return "review:" + poolKey }

// Hub wakes the waiters of a topic in this process. A wake holds no data: the
// waiter reads its state again. The zero value is ready for use.
type Hub struct {
	mu     sync.Mutex
	topics map[string]map[chan struct{}]struct{}
}

// Subscribe returns a channel that gets a value after each wake of topic. Wakes
// that the waiter did not take yet count as one. Subscribe before the first read
// of the state, or a wake between the two is lost.
func (h *Hub) Subscribe(topic string) (wakes <-chan struct{}, stop func()) {
	ch := make(chan struct{}, 1)
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.topics == nil {
		h.topics = map[string]map[chan struct{}]struct{}{}
	}
	if h.topics[topic] == nil {
		h.topics[topic] = map[chan struct{}]struct{}{}
	}
	h.topics[topic][ch] = struct{}{}
	return ch, func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		delete(h.topics[topic], ch)
		if len(h.topics[topic]) == 0 {
			delete(h.topics, topic)
		}
	}
}

// Publish wakes each waiter of topic. It never blocks.
func (h *Hub) Publish(topic string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	wakeAll(h.topics[topic])
}

// PublishAll wakes each waiter of each topic. It is for a time in which wakes
// can be lost.
func (h *Hub) PublishAll() {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, waiters := range h.topics {
		wakeAll(waiters)
	}
}

func wakeAll(waiters map[chan struct{}]struct{}) {
	for ch := range waiters {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}
