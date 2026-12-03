package notify

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/AbrarZaved/SocioTerm/internal/core"
)

func msg(p core.Platform, chat, sender, text string) core.Message {
	return core.Message{Chat: core.ChatRef{Platform: p, ID: chat}, Sender: sender, Text: text}
}

func TestSummarizeOneMessage(t *testing.T) {
	title, body := Summarize([]Item{{"Alice", msg(core.Telegram, "1", "Alice", "hi\nthere")}})
	if title != "Alice · Telegram" || body != "hi there" {
		t.Errorf("got %q / %q", title, body)
	}
}

func TestSummarizeGroup(t *testing.T) {
	title, body := Summarize([]Item{
		{"Dev Team", msg(core.WhatsApp, "g", "Rahim", "deploy?")},
		{"Dev Team", msg(core.WhatsApp, "g", "Mina", "done ✅")},
	})
	if !strings.HasSuffix(title, "(2 new)") || body != "Mina: done ✅" {
		t.Errorf("got %q / %q", title, body)
	}
}

func TestSummarizeManyChats(t *testing.T) {
	var batch []Item
	for _, n := range []string{"A", "B", "C", "D", "E", "F"} {
		batch = append(batch, Item{n, msg(core.Messenger, n, n, "x")})
	}
	batch = append(batch, Item{"A", msg(core.Messenger, "A", "A", "y")})
	title, body := Summarize(batch)
	if title != "7 new messages in 6 chats" || body != "A, B, C, D and 2 more" {
		t.Errorf("got %q / %q", title, body)
	}
}

func TestSummarizeLongText(t *testing.T) {
	_, body := Summarize([]Item{{"Bob", msg(core.Telegram, "1", "Bob", strings.Repeat("é", 500))}})
	if n := len([]rune(body)); n != 200 {
		t.Errorf("body has %d runes, want 200", n)
	}
}

func TestRunBatches(t *testing.T) {
	var mu sync.Mutex
	var shown []string
	n := New(func(title, body string) error {
		mu.Lock()
		shown = append(shown, title)
		mu.Unlock()
		return nil
	}, 50*time.Millisecond)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go n.Run(ctx)

	for i := 0; i < 30; i++ {
		n.Add("Alice", msg(core.Telegram, "1", "Alice", "spam"))
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		mu.Lock()
		got := append([]string(nil), shown...)
		mu.Unlock()
		if len(got) > 0 {
			if len(got) != 1 || !strings.Contains(got[0], "(30 new)") {
				t.Fatalf("want one notification for the burst, got %v", got)
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("no notification shown")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestToastSafe(t *testing.T) {
	party, joy, man, woman, zwj := string(rune(0x1F389)), string(rune(0x1F602)), string(rune(0x1F468)), string(rune(0x1F469)), string(rune(0x200D))
	check := string(rune(0x2705))
	cases := map[string]string{
		"party " + party + " time":    "party time",
		"done " + check:               "done " + check,
		joy + joy:                     "[emoji]",
		"family " + man + zwj + woman: "family",
		"":                            "",
	}
	for in, want := range cases {
		if got := toastSafe(in); got != want {
			t.Errorf("toastSafe(%q) = %q, want %q", in, got, want)
		}
	}
}
