package tui

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/AbrarZaved/SocioTerm/internal/adapters/mock"
	"github.com/AbrarZaved/SocioTerm/internal/core"
)

// drive runs a command and feeds the resulting messages back into the model,
// like the Bubble Tea runtime would (event waits are skipped).
func drive(t *testing.T, m Model, cmd tea.Cmd) Model {
	t.Helper()
	queue := []tea.Cmd{cmd}
	for len(queue) > 0 {
		c := queue[0]
		queue = queue[1:]
		if c == nil {
			continue
		}
		// Commands that block (waiting for hub events, cursor blink ticks)
		// are dropped after a short wait.
		done := make(chan tea.Msg, 1)
		go func() { done <- c() }()
		var msg tea.Msg
		select {
		case msg = <-done:
		case <-time.After(300 * time.Millisecond):
			continue
		}
		switch msg := msg.(type) {
		case tea.BatchMsg:
			queue = append(queue, msg...)
			continue
		case eventMsg, hubClosedMsg, nil:
			continue
		}
		next, more := m.Update(msg)
		m = next.(Model)
		queue = append(queue, more)
	}
	return m
}

func update(t *testing.T, m Model, msg tea.Msg) Model {
	t.Helper()
	next, cmd := m.Update(msg)
	return drive(t, next.(Model), cmd)
}

func key(s string) tea.KeyPressMsg {
	switch s {
	case "enter":
		return tea.KeyPressMsg{Code: tea.KeyEnter}
	case "down":
		return tea.KeyPressMsg{Code: tea.KeyDown}
	case "esc":
		return tea.KeyPressMsg{Code: tea.KeyEscape}
	case "right":
		return tea.KeyPressMsg{Code: tea.KeyRight}
	}
	r := []rune(s)[0]
	return tea.KeyPressMsg{Code: r, Text: s}
}

func screen(m Model) string { return ansi.Strip(m.render()) }

func TestUIFlow(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	mk := mock.New()
	mk.ChatterEvery = -1
	mk.ReplyDelay = time.Hour // no auto reply during the test
	hub := core.NewHub(mk)
	hub.Start(ctx)

	m := New(ctx, hub)
	m.events = nil // the test reads hub events itself
	var notified []string
	m.notify = func(title string, x core.Message) { notified = append(notified, title+"|"+x.Text) }
	m = update(t, m, tea.WindowSizeMsg{Width: 100, Height: 24})

	// Wait for the mock to come online, as the runtime would.
	for {
		e := <-hub.Events()
		m = update(t, m, eventMsg{e})
		if s, ok := e.(core.StatusEvent); ok && s.Connected {
			break
		}
	}

	out := screen(m)
	for _, want := range []string{"All", "People", "Groups", "Channels", "Alice", "Dev Team", "Mom", "MK ● online", "Welcome to SocioTerm"} {
		if !strings.Contains(out, want) {
			t.Fatalf("screen missing %q:\n%s", want, out)
		}
	}
	for i, line := range strings.Split(out, "\n") {
		if w := ansi.StringWidth(line); w != 100 {
			t.Fatalf("line %d is %d wide, want 100: %q", i, w, line)
		}
	}

	// Open the second chat and check its history shows.
	m = update(t, m, key("down"))
	m = update(t, m, key("enter"))
	if m.focus != focusInput || m.open == (core.ChatRef{}) {
		t.Fatalf("chat not opened: focus=%v open=%v", m.focus, m.open)
	}
	title := m.chats[m.index(m.open)].Title
	out = screen(m)
	if !strings.Contains(out, "MK "+title) {
		t.Fatalf("header missing %q:\n%s", title, out)
	}

	// Type and send a message.
	for _, r := range "hello there" {
		m = update(t, m, tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	m = update(t, m, key("enter"))
	out = screen(m)
	if !strings.Contains(out, "You: hello there") {
		t.Fatalf("sent message not shown:\n%s", out)
	}
	if m.input.Value() != "" {
		t.Errorf("input not cleared: %q", m.input.Value())
	}
	if m.chats[0].Ref != m.open {
		t.Error("chat with newest message should move to top")
	}

	// An incoming message in another chat raises its unread count.
	other := m.chats[1].Ref
	m = update(t, m, eventMsg{core.MessageEvent{Message: core.Message{
		ID: "x1", Chat: other, ChatKind: core.KindPerson, Sender: "Someone", Text: "ping", Time: time.Now(),
	}}})
	if c := m.chats[m.index(other)]; c.Unread != 1 {
		t.Errorf("unread = %d, want 1", c.Unread)
	}
	// The same message again (e.g. echoed by the server) is ignored.
	m = update(t, m, eventMsg{core.MessageEvent{Message: core.Message{
		ID: "x1", Chat: other, ChatKind: core.KindPerson, Sender: "Someone", Text: "ping", Time: time.Now(),
	}}})
	if c := m.chats[m.index(other)]; c.Unread != 1 {
		t.Errorf("duplicate counted: unread = %d", c.Unread)
	}
	otherTitle := m.chats[m.index(other)].Title
	if len(notified) != 1 || notified[0] != otherTitle+"|ping" {
		t.Errorf("want one notification for the other chat, got %v", notified)
	}

	// Messages in the open chat don't notify while the window is in front,
	// but do once it's in the background.
	in := func(id string) tea.Msg {
		return eventMsg{core.MessageEvent{Message: core.Message{
			ID: id, Chat: m.open, ChatKind: core.KindPerson, Sender: title, Text: "here", Time: time.Now(),
		}}}
	}
	m = update(t, m, in("x2"))
	if len(notified) != 1 {
		t.Errorf("open chat notified while focused: %v", notified)
	}
	m = update(t, m, tea.BlurMsg{})
	m = update(t, m, in("x3"))
	if len(notified) != 2 {
		t.Errorf("open chat not notified in the background: %v", notified)
	}
	m = update(t, m, tea.FocusMsg{})

	// Group and channel messages update the list but don't notify.
	for i, k := range []core.ChatKind{core.KindGroup, core.KindChannel} {
		m = update(t, m, eventMsg{core.MessageEvent{Message: core.Message{
			ID: fmt.Sprint("g", i), Chat: other, ChatKind: k, Sender: "Someone", Text: "busy", Time: time.Now(),
		}}})
	}
	if len(notified) != 2 {
		t.Errorf("group or channel message notified: %v", notified)
	}

	// Esc returns to the list.
	m = update(t, m, key("esc"))
	if m.focus != focusChats {
		t.Error("esc should focus the chat list")
	}

	// The tabs filter by chat type: the demo has two people and a group.
	titles := func() []string {
		var out []string
		for _, c := range m.visible() {
			out = append(out, c.Title)
		}
		sort.Strings(out)
		return out
	}
	m = update(t, m, key("2"))
	if got := titles(); fmt.Sprint(got) != "[Alice Mom]" {
		t.Errorf("People tab = %v", got)
	}
	m = update(t, m, key("right"))
	if got := titles(); fmt.Sprint(got) != "[Dev Team]" {
		t.Errorf("Groups tab = %v", got)
	}
	if m.sel != m.visible()[0].Ref {
		t.Error("selection should move into the new tab")
	}
	if out := screen(m); !strings.Contains(out, "Dev Team") || strings.Contains(out, "MK Alice") {
		t.Errorf("Groups tab shows the wrong chats:\n%s", out)
	}
	m = update(t, m, key("right"))
	if out := screen(m); !strings.Contains(out, "(no chats here)") {
		t.Errorf("empty Channels tab:\n%s", out)
	}
	m = update(t, m, key("right")) // wraps to All
	if m.cat != catAll || len(m.visible()) != 3 {
		t.Errorf("want All with 3 chats, got tab %d with %d", m.cat, len(m.visible()))
	}

	// "a" cycles the app filter through the connected apps and back.
	m = update(t, m, key("a"))
	if m.app != core.Mock || len(m.visible()) != 3 {
		t.Errorf("app filter = %q", m.app)
	}
	m = update(t, m, key("a"))
	if m.app != "" {
		t.Errorf("app filter should cycle back to all, got %q", m.app)
	}
	for i, line := range strings.Split(screen(m), "\n") {
		if w := ansi.StringWidth(line); w != 100 {
			t.Fatalf("line %d is %d wide, want 100: %q", i, w, line)
		}
	}
}
