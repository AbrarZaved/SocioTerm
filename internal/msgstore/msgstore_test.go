package msgstore

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/AbrarZaved/SocioTerm/internal/core"
)

func TestStore(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "msgs.db")
	s, err := Open(path, core.WhatsApp)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { s.Close() }()

	chat := core.ChatRef{Platform: core.WhatsApp, ID: "8801@s.whatsapp.net"}
	t0 := time.Unix(1_700_000_000, 0)
	msg := func(id, text string, at time.Time, out bool) core.Message {
		return core.Message{ID: id, Chat: chat, Sender: "Ana", Text: text, Time: at, Outgoing: out}
	}

	if err := s.SetChat(ctx, chat.ID, "Ana", 2); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		m      core.Message
		unread bool
		isNew  bool
	}{
		{msg("a", "first", t0, false), false, true},
		{msg("c", "third", t0.Add(2*time.Minute), false), true, true},
		{msg("b", "second (late arrival)", t0.Add(time.Minute), true), false, true},
		{msg("a", "first", t0, false), true, false}, // duplicate
	} {
		got, err := s.AddMessage(ctx, c.m, c.unread)
		if err != nil || got != c.isNew {
			t.Fatalf("AddMessage(%s) = %v, %v; want %v", c.m.ID, got, err, c.isNew)
		}
	}

	// An empty name and negative unread keep the stored values.
	if err := s.SetChat(ctx, chat.ID, "", -1); err != nil {
		t.Fatal(err)
	}
	chats, err := s.Chats(ctx, 10)
	if err != nil || len(chats) != 1 {
		t.Fatalf("Chats = %v, %v", chats, err)
	}
	c := chats[0]
	if c.Name != "Ana" || c.Unread != 3 || c.LastText != "third" || !c.LastTime.Equal(t0.Add(2*time.Minute)) {
		t.Errorf("chat row = %+v", c)
	}

	msgs, err := s.Messages(ctx, chat.ID, 10)
	if err != nil || len(msgs) != 3 {
		t.Fatalf("Messages = %d, %v", len(msgs), err)
	}
	if msgs[0].ID != "a" || msgs[1].ID != "b" || msgs[2].ID != "c" || !msgs[1].Outgoing {
		t.Errorf("order/flags wrong: %+v", msgs)
	}
	if msgs[0].Chat.Platform != core.WhatsApp {
		t.Errorf("platform = %q", msgs[0].Chat.Platform)
	}
	if last2, _ := s.Messages(ctx, chat.ID, 2); len(last2) != 2 || last2[0].ID != "b" {
		t.Errorf("limit should keep the newest: %+v", last2)
	}
	if n := s.Count(ctx, chat.ID); n != 3 {
		t.Errorf("Count = %d", n)
	}

	if err := s.MarkRead(ctx, chat.ID); err != nil {
		t.Fatal(err)
	}
	if chats, _ := s.Chats(ctx, 10); chats[0].Unread != 0 {
		t.Error("MarkRead did not clear unread")
	}

	// Chats with no activity are hidden; a preview makes them visible.
	_ = s.SetChat(ctx, "g1", "Empty group", 0)
	if chats, _ := s.Chats(ctx, 10); len(chats) != 1 {
		t.Errorf("empty chat listed: %+v", chats)
	}
	_ = s.SetPreview(ctx, "g1", "hello group", t0.Add(time.Hour))
	_ = s.SetPreview(ctx, "g1", "older preview is ignored", t0)
	chats, _ = s.Chats(ctx, 10)
	if len(chats) != 2 || chats[0].ID != "g1" || chats[0].LastText != "hello group" {
		t.Errorf("preview not applied: %+v", chats)
	}

	// Kinds persist, and reopening runs the migrations again safely.
	_ = s.SetKind(ctx, "g1", "e2ee")
	s.Close()
	s, err = Open(path, core.WhatsApp)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	if k := s.Kind(ctx, "g1"); k != "e2ee" {
		t.Errorf("Kind = %q", k)
	}
	if name := s.ChatName(ctx, "g1"); name != "Empty group" {
		t.Errorf("SetKind must not clear the name, got %q", name)
	}
}
