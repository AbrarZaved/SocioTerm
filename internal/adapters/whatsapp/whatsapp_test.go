package whatsapp

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"go.mau.fi/whatsmeow/proto/waE2E"
	"google.golang.org/protobuf/proto"

	"github.com/AbrarZaved/SocioTerm/internal/core"
)

func TestStore(t *testing.T) {
	ctx := t.Context()
	s, err := OpenStore(filepath.Join(t.TempDir(), "msgs.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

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
	if last2, _ := s.Messages(ctx, chat.ID, 2); len(last2) != 2 || last2[0].ID != "b" {
		t.Errorf("limit should keep the newest: %+v", last2)
	}

	if err := s.MarkRead(ctx, chat.ID); err != nil {
		t.Fatal(err)
	}
	if chats, _ := s.Chats(ctx, 10); chats[0].Unread != 0 {
		t.Error("MarkRead did not clear unread")
	}

	// Chats with no messages yet are hidden.
	_ = s.SetChat(ctx, "empty@g.us", "Empty group", 0)
	if chats, _ := s.Chats(ctx, 10); len(chats) != 1 {
		t.Errorf("empty chat listed: %+v", chats)
	}
}

func TestMessageText(t *testing.T) {
	cases := []struct {
		m    *waE2E.Message
		want string
	}{
		{nil, ""},
		{&waE2E.Message{Conversation: proto.String("hi")}, "hi"},
		{&waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{Text: proto.String("link https://x")}}, "link https://x"},
		{&waE2E.Message{ImageMessage: &waE2E.ImageMessage{Caption: proto.String("beach")}}, "[photo] beach"},
		{&waE2E.Message{ImageMessage: &waE2E.ImageMessage{}}, "[photo]"},
		{&waE2E.Message{AudioMessage: &waE2E.AudioMessage{PTT: proto.Bool(true)}}, "[voice message]"},
		{&waE2E.Message{DocumentMessage: &waE2E.DocumentMessage{FileName: proto.String("cv.pdf")}}, "[file] cv.pdf"},
		{&waE2E.Message{ReactionMessage: &waE2E.ReactionMessage{Text: proto.String("👍")}}, ""},
	}
	for _, c := range cases {
		if got := messageText(c.m); got != c.want {
			t.Errorf("messageText(%v) = %q, want %q", c.m, got, c.want)
		}
	}
}

func TestDigitsOnly(t *testing.T) {
	if got := digitsOnly("+880 1712-345678"); got != "8801712345678" {
		t.Errorf("digitsOnly = %q", got)
	}
}

// The whatsmeow device store must work on the pure-Go SQLite driver, and
// Logout must be able to delete the files afterwards (Windows file locks).
func TestSessionLifecycleWithoutLogin(t *testing.T) {
	dir := t.TempDir()
	cfg := Config{
		SessionPath:  filepath.Join(dir, "whatsapp.session"),
		MessagesPath: filepath.Join(dir, "whatsapp-messages.db"),
	}

	c, dev, err := openDevice(t.Context(), cfg)
	if err != nil {
		t.Fatalf("openDevice: %v", err)
	}
	if dev.ID != nil {
		t.Fatal("fresh store should have no linked device")
	}
	c.Close()
	if _, err := os.Stat(cfg.SessionPath); err != nil {
		t.Fatalf("session file should exist after opening the store: %v", err)
	}
	if cfg.HasSession() {
		t.Fatal("a store without a linked device must not count as a session")
	}

	err = New(cfg).Start(t.Context(), func(core.Event) {})
	if !errors.Is(err, core.ErrNotLoggedIn) {
		t.Fatalf("Start on unlinked store = %v, want ErrNotLoggedIn", err)
	}

	if err := Logout(t.Context(), cfg); err != nil {
		t.Fatalf("Logout: %v", err)
	}
	if _, err := os.Stat(cfg.SessionPath); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("session file still there: %v", err)
	}
}
