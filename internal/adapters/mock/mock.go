// Package mock is a fake messaging platform for trying the UI and for tests.
// It replies to every message you send and drops in a random message now and
// then.
package mock

import (
	"context"
	"fmt"
	"math/rand/v2"
	"sync"
	"time"

	"github.com/AbrarZaved/SocioTerm/internal/core"
)

// Adapter is an in-memory platform with a few canned conversations.
type Adapter struct {
	// ReplyDelay is how long a contact takes to answer. Default 1.5s.
	ReplyDelay time.Duration
	// ChatterEvery is the interval of unprompted incoming messages.
	// Zero uses the default of 25s; negative disables them.
	ChatterEvery time.Duration

	mu     sync.Mutex
	chats  []*chat
	nextID int
	emit   func(core.Event)
	ctx    context.Context
}

type chat struct {
	id      string
	kind    core.ChatKind
	title   string
	contact string
	msgs    []core.Message
	unread  int
	replies []string
}

// New returns a mock adapter seeded with sample chats.
func New() *Adapter {
	a := &Adapter{}
	now := time.Now()
	seed := []struct {
		id, title, contact string
		history            []string // alternating: contact, you, contact...
		replies            []string
	}{
		{"alice", "Alice", "Alice",
			[]string{"Hey! Are we still on for tomorrow?", "Yes, 10am at the cafe", "Perfect, see you there ☕"},
			[]string{"Sounds good!", "Haha true", "Let me check and get back to you", "👍"}},
		{"devteam", "Dev Team", "Rahim",
			[]string{"Deploy is green ✅", "Nice, thanks", "Can someone review PR 42?"},
			[]string{"On it", "Merged.", "CI is flaky again 😩", "Standup in 5"}},
		{"mom", "Mom", "Mom",
			[]string{"Did you eat?", "Yes mom", "Call me tonight"},
			[]string{"Ok dear", "Don't forget your jacket", "❤️"}},
	}
	for i, s := range seed {
		c := &chat{id: s.id, kind: core.KindPerson, title: s.title, contact: s.contact, replies: s.replies}
		if s.contact != s.title {
			c.kind = core.KindGroup
		}
		base := now.Add(-time.Duration(len(seed)-i) * time.Hour)
		for j, text := range s.history {
			out := j%2 == 1
			sender := s.contact
			if out {
				sender = "You"
			}
			c.msgs = append(c.msgs, a.newMsg(c, sender, text, out, base.Add(time.Duration(j)*time.Minute)))
		}
		a.chats = append(a.chats, c)
	}
	return a
}

func (a *Adapter) Platform() core.Platform { return core.Mock }

func (a *Adapter) newMsg(c *chat, sender, text string, out bool, t time.Time) core.Message {
	a.nextID++
	return core.Message{
		ID:       fmt.Sprint(a.nextID),
		Chat:     core.ChatRef{Platform: core.Mock, ID: c.id},
		ChatKind: c.kind,
		Sender:   sender,
		Text:     text,
		Time:     t,
		Outgoing: out,
	}
}

func (a *Adapter) Start(ctx context.Context, emit func(core.Event)) error {
	a.mu.Lock()
	a.emit, a.ctx = emit, ctx
	every := a.ChatterEvery
	a.mu.Unlock()
	if every == 0 {
		every = 25 * time.Second
	}
	if every > 0 {
		go func() {
			t := time.NewTicker(every)
			defer t.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-t.C:
					a.mu.Lock()
					c := a.chats[rand.IntN(len(a.chats))]
					a.mu.Unlock()
					a.receive(c)
				}
			}
		}()
	}
	return nil
}

func (a *Adapter) find(id string) (*chat, error) {
	for _, c := range a.chats {
		if c.id == id {
			return c, nil
		}
	}
	return nil, fmt.Errorf("mock: unknown chat %q", id)
}

// receive makes the chat's contact send a random reply.
func (a *Adapter) receive(c *chat) {
	a.mu.Lock()
	m := a.newMsg(c, c.contact, c.replies[rand.IntN(len(c.replies))], false, time.Now())
	c.msgs = append(c.msgs, m)
	c.unread++
	emit := a.emit
	a.mu.Unlock()
	if emit != nil {
		emit(core.MessageEvent{Message: m})
	}
}

func (a *Adapter) Chats(ctx context.Context, limit int) ([]core.Chat, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	var out []core.Chat
	for _, c := range a.chats {
		ch := core.Chat{Ref: core.ChatRef{Platform: core.Mock, ID: c.id}, Kind: c.kind, Title: c.title, Unread: c.unread}
		if n := len(c.msgs); n > 0 {
			ch.LastText, ch.LastTime = c.msgs[n-1].Text, c.msgs[n-1].Time
		}
		out = append(out, ch)
	}
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (a *Adapter) History(ctx context.Context, chatID string, limit int) ([]core.Message, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	c, err := a.find(chatID)
	if err != nil {
		return nil, err
	}
	c.unread = 0
	msgs := c.msgs
	if limit > 0 && len(msgs) > limit {
		msgs = msgs[len(msgs)-limit:]
	}
	return append([]core.Message(nil), msgs...), nil
}

func (a *Adapter) Send(ctx context.Context, chatID, text string) (core.Message, error) {
	a.mu.Lock()
	c, err := a.find(chatID)
	if err != nil {
		a.mu.Unlock()
		return core.Message{}, err
	}
	m := a.newMsg(c, "You", text, true, time.Now())
	c.msgs = append(c.msgs, m)
	delay, actx := a.ReplyDelay, a.ctx
	a.mu.Unlock()

	if delay == 0 {
		delay = 1500 * time.Millisecond
	}
	if actx == nil {
		actx = ctx
	}
	go func() {
		select {
		case <-time.After(delay):
			a.receive(c)
		case <-actx.Done():
		}
	}()
	return m, nil
}
