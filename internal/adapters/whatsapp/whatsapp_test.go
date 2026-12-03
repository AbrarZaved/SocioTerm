package whatsapp

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"go.mau.fi/whatsmeow/proto/waE2E"
	"google.golang.org/protobuf/proto"

	"github.com/AbrarZaved/SocioTerm/internal/core"
)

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
