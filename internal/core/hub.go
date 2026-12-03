package core

import (
	"context"
	"fmt"
	"sync"
)

// Hub runs a set of adapters and merges their events into one stream.
type Hub struct {
	adapters map[Platform]Adapter
	order    []Platform
	events   chan Event

	mu    sync.RWMutex
	ready map[Platform]bool
	ctx   context.Context
}

// NewHub creates a hub for the given adapters. Each platform may appear once.
func NewHub(adapters ...Adapter) *Hub {
	h := &Hub{
		adapters: make(map[Platform]Adapter),
		events:   make(chan Event, 256),
		ready:    make(map[Platform]bool),
	}
	for _, a := range adapters {
		p := a.Platform()
		if _, dup := h.adapters[p]; dup {
			continue
		}
		h.adapters[p] = a
		h.order = append(h.order, p)
	}
	return h
}

// Platforms lists the platforms the hub manages, in the order given.
func (h *Hub) Platforms() []Platform { return append([]Platform(nil), h.order...) }

// Events is the merged event stream of all adapters.
func (h *Hub) Events() <-chan Event { return h.events }

// Start connects every adapter in the background. Progress and failures are
// reported as StatusEvents, so Start itself never blocks.
func (h *Hub) Start(ctx context.Context) {
	h.mu.Lock()
	h.ctx = ctx
	h.mu.Unlock()

	for _, p := range h.order {
		a := h.adapters[p]
		h.emit(StatusEvent{Platform: p, Text: "connecting…"})
		go func() {
			if err := a.Start(ctx, h.emit); err != nil {
				if ctx.Err() == nil {
					h.emit(StatusEvent{Platform: p, Text: "error", Err: err})
				}
				return
			}
			h.mu.Lock()
			h.ready[p] = true
			h.mu.Unlock()
			h.emit(StatusEvent{Platform: p, Connected: true, Text: "online"})
		}()
	}
}

func (h *Hub) emit(e Event) {
	h.mu.RLock()
	ctx := h.ctx
	h.mu.RUnlock()
	if ctx == nil {
		ctx = context.Background()
	}
	if s, ok := e.(StatusEvent); ok && !s.Connected && s.Err != nil {
		h.mu.Lock()
		h.ready[s.Platform] = false
		h.mu.Unlock()
	}
	select {
	case h.events <- e:
	case <-ctx.Done():
	}
}

func (h *Hub) adapter(p Platform) (Adapter, error) {
	a, ok := h.adapters[p]
	if !ok {
		return nil, fmt.Errorf("no adapter for %s", p)
	}
	h.mu.RLock()
	defer h.mu.RUnlock()
	if !h.ready[p] {
		return nil, fmt.Errorf("%s is not connected", p)
	}
	return a, nil
}

// Chats returns the chats of one platform.
func (h *Hub) Chats(ctx context.Context, p Platform, limit int) ([]Chat, error) {
	a, err := h.adapter(p)
	if err != nil {
		return nil, err
	}
	return a.Chats(ctx, limit)
}

// History returns the latest messages of a chat, oldest first.
func (h *Hub) History(ctx context.Context, ref ChatRef, limit int) ([]Message, error) {
	a, err := h.adapter(ref.Platform)
	if err != nil {
		return nil, err
	}
	return a.History(ctx, ref.ID, limit)
}

// Send sends a text message to a chat.
func (h *Hub) Send(ctx context.Context, ref ChatRef, text string) (Message, error) {
	a, err := h.adapter(ref.Platform)
	if err != nil {
		return Message{}, err
	}
	return a.Send(ctx, ref.ID, text)
}
