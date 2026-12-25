// Package notify lets a request wait for new data without polling for it.
package notify

import "sync"

// Hub announces additions per key. The zero value is ready to use, and Notify
// costs a lock and nothing else while no one waits.
type Hub struct {
	mu      sync.Mutex
	waiting map[string]chan struct{}
}

// Changed is closed by the next Notify of key. Take it before reading the data,
// so an addition made between the read and the wait is not missed.
func (h *Hub) Changed(key string) <-chan struct{} {
	h.mu.Lock()
	defer h.mu.Unlock()
	ch := h.waiting[key]
	if ch == nil {
		if h.waiting == nil {
			h.waiting = make(map[string]chan struct{})
		}
		ch = make(chan struct{})
		h.waiting[key] = ch
	}
	return ch
}

// Notify wakes everyone waiting on key.
func (h *Hub) Notify(key string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if ch := h.waiting[key]; ch != nil {
		close(ch)
		delete(h.waiting, key)
	}
}
