// Package notify shows desktop notifications for new messages.
//
// Messages that arrive close together are shown as one notification, so
// catching up after being offline, or a busy group, doesn't flood the screen.
package notify

import (
	"context"
	"fmt"
	"runtime"
	"strings"
	"time"
	"unicode"

	"github.com/gen2brain/beeep"

	"github.com/AbrarZaved/SocioTerm/internal/core"
)

// Item is one incoming message and the title of the chat it belongs to.
type Item struct {
	ChatTitle string
	Message   core.Message
}

// Notifier collects incoming messages and shows them in batches.
type Notifier struct {
	show   func(title, body string) error
	window time.Duration
	in     chan Item
}

// New makes a notifier that calls show at most once per window.
func New(show func(title, body string) error, window time.Duration) *Notifier {
	return &Notifier{show: show, window: window, in: make(chan Item, 512)}
}

// Desktop makes a notifier that uses the system's notifications
// (Windows toasts, macOS Notification Center, freedesktop on Linux).
func Desktop() *Notifier {
	beeep.AppName = "SocioTerm"
	return New(func(title, body string) error {
		if runtime.GOOS == "windows" {
			title, body = toastSafe(title), toastSafe(body)
		}
		return beeep.Notify(title, body, "")
	}, 1500*time.Millisecond)
}

// toastSafe drops characters outside the Basic Multilingual Plane (most
// emoji). go-ole sizes the string it hands to Windows by runes instead of
// UTF-16 units, so each such character cuts the end off the notification
// XML and Windows rejects it.
func toastSafe(s string) string {
	out := strings.Map(func(r rune) rune {
		if r > 0xFFFF || r == 0x200D {
			return -1
		}
		return r
	}, s)
	out = strings.Join(strings.FieldsFunc(out, unicode.IsSpace), " ")
	if out == "" && s != "" {
		return "[emoji]"
	}
	return out
}

// Add queues a message. It never blocks; if the queue is full the
// message is still shown in the app, just without a notification.
func (n *Notifier) Add(chatTitle string, m core.Message) {
	select {
	case n.in <- Item{ChatTitle: chatTitle, Message: m}:
	default:
	}
}

// Run shows notifications until ctx ends.
func (n *Notifier) Run(ctx context.Context) {
	for {
		var batch []Item
		select {
		case <-ctx.Done():
			return
		case it := <-n.in:
			batch = append(batch, it)
		}
		timer := time.NewTimer(n.window)
	collect:
		for {
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case it := <-n.in:
				batch = append(batch, it)
			case <-timer.C:
				break collect
			}
		}
		title, body := Summarize(batch)
		_ = n.show(title, body)
	}
}

// Summarize turns a batch of messages into one notification.
func Summarize(batch []Item) (title, body string) {
	if len(batch) == 0 {
		return "", ""
	}
	type chat struct {
		title string
		count int
		last  Item
	}
	var order []core.ChatRef
	chats := map[core.ChatRef]*chat{}
	for _, it := range batch {
		ref := it.Message.Chat
		c, ok := chats[ref]
		if !ok {
			c = &chat{title: chatName(it)}
			chats[ref] = c
			order = append(order, ref)
		}
		c.count++
		c.last = it
	}

	if len(order) == 1 {
		c := chats[order[0]]
		title = fmt.Sprintf("%s · %s", c.title, c.last.Message.Chat.Platform.Name())
		if c.count > 1 {
			title += fmt.Sprintf(" (%d new)", c.count)
		}
		return title, line(c.last)
	}

	names := make([]string, 0, len(order))
	for _, ref := range order {
		names = append(names, chats[ref].title)
	}
	const shown = 4
	body = strings.Join(names[:min(len(names), shown)], ", ")
	if len(names) > shown {
		body += fmt.Sprintf(" and %d more", len(names)-shown)
	}
	return fmt.Sprintf("%d new messages in %d chats", len(batch), len(order)), body
}

func chatName(it Item) string {
	if t := strings.TrimSpace(it.ChatTitle); t != "" {
		return t
	}
	if it.Message.Sender != "" {
		return it.Message.Sender
	}
	return "New message"
}

// line is the message text, with the sender in front for group chats.
func line(it Item) string {
	text := strings.Join(strings.Fields(it.Message.Text), " ")
	if r := []rune(text); len(r) > 200 {
		text = string(r[:199]) + "…"
	}
	s := it.Message.Sender
	if s != "" && s != chatName(it) && !strings.HasPrefix(chatName(it), s) {
		return s + ": " + text
	}
	return text
}
