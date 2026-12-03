package core_test

import (
	"context"
	"testing"
	"time"

	"github.com/AbrarZaved/SocioTerm/internal/adapters/mock"
	"github.com/AbrarZaved/SocioTerm/internal/core"
)

func next(t *testing.T, h *core.Hub) core.Event {
	t.Helper()
	select {
	case e := <-h.Events():
		return e
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for event")
		return nil
	}
}

func TestHubWithMock(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	m := mock.New()
	m.ReplyDelay = 10 * time.Millisecond
	m.ChatterEvery = -1
	h := core.NewHub(m)

	if _, err := h.Chats(ctx, core.Mock, 10); err == nil {
		t.Fatal("Chats before Start should fail")
	}

	h.Start(ctx)
	// connecting… then online
	for {
		e := next(t, h)
		if s, ok := e.(core.StatusEvent); ok && s.Connected {
			break
		}
	}

	chats, err := h.Chats(ctx, core.Mock, 10)
	if err != nil || len(chats) != 3 {
		t.Fatalf("Chats = %d, %v; want 3 chats", len(chats), err)
	}
	ref := chats[0].Ref

	hist, err := h.History(ctx, ref, 2)
	if err != nil || len(hist) != 2 {
		t.Fatalf("History = %d, %v; want 2", len(hist), err)
	}
	if !hist[0].Time.Before(hist[1].Time) {
		t.Error("history should be oldest first")
	}

	sent, err := h.Send(ctx, ref, "hello")
	if err != nil || !sent.Outgoing || sent.Text != "hello" {
		t.Fatalf("Send = %+v, %v", sent, err)
	}

	e := next(t, h)
	me, ok := e.(core.MessageEvent)
	if !ok || me.Message.Outgoing || me.Message.Chat != ref {
		t.Fatalf("want an incoming reply in %v, got %#v", ref, e)
	}

	if _, err := h.Send(ctx, core.ChatRef{Platform: core.Telegram, ID: "x"}, "hi"); err == nil {
		t.Error("Send to a platform without adapter should fail")
	}
}
