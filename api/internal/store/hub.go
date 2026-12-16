package store

import "sync"

// Hub rozesílá změny jobů odběratelům SSE. Žije jen v procesu API —
// všechny změny jobů (i ty od workeru) jdou přes tenhle proces, takže
// sdílená sběrnice mimo něj není potřeba.
type Hub struct {
	mu   sync.Mutex
	subs map[string]map[chan Job]struct{}
}

func NewHub() *Hub { return &Hub{subs: map[string]map[chan Job]struct{}{}} }

// Subscribe vrátí kanál se změnami jobu a funkci pro odhlášení.
// Kanál je bufferovaný; pomalý odběratel mezikrok prostě neuvidí.
func (h *Hub) Subscribe(jobID string) (<-chan Job, func()) {
	ch := make(chan Job, 16)
	h.mu.Lock()
	if h.subs[jobID] == nil {
		h.subs[jobID] = map[chan Job]struct{}{}
	}
	h.subs[jobID][ch] = struct{}{}
	h.mu.Unlock()

	var once sync.Once
	return ch, func() {
		once.Do(func() {
			h.mu.Lock()
			delete(h.subs[jobID], ch)
			if len(h.subs[jobID]) == 0 {
				delete(h.subs, jobID)
			}
			h.mu.Unlock()
		})
	}
}

// Publish pošle stav jobu všem jeho odběratelům.
func (h *Hub) Publish(j Job) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for ch := range h.subs[j.ID] {
		select {
		case ch <- j:
		default:
		}
	}
}
