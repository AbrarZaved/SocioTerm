// Package core holds the platform-neutral message model shared by every
// adapter and by the terminal UI.
package core

import (
	"context"
	"errors"
	"time"
)

// Platform identifies a messaging service.
type Platform string

const (
	Telegram  Platform = "telegram"
	WhatsApp  Platform = "whatsapp"
	Messenger Platform = "messenger"
	Mock      Platform = "mock"
)

// Name is the platform's display name.
func (p Platform) Name() string {
	switch p {
	case Telegram:
		return "Telegram"
	case WhatsApp:
		return "WhatsApp"
	case Messenger:
		return "Messenger"
	case Mock:
		return "Demo"
	}
	return string(p)
}

// Short is the two-letter tag shown next to chats in the UI.
func (p Platform) Short() string {
	switch p {
	case Telegram:
		return "TG"
	case WhatsApp:
		return "WA"
	case Messenger:
		return "FB"
	case Mock:
		return "MK"
	}
	if len(p) >= 2 {
		return string(p[:2])
	}
	return string(p)
}

// ChatRef uniquely identifies a conversation across all platforms.
// It is comparable and can be used as a map key.
type ChatRef struct {
	Platform Platform
	ID       string // platform-specific, opaque to everything but the adapter
}

// ChatKind says what sort of conversation a chat is.
type ChatKind int

const (
	KindUnknown ChatKind = iota
	KindPerson           // one-to-one
	KindGroup            // several people who can all write
	KindChannel          // broadcast: only admins write
)

// Chat is one conversation in the chat list.
type Chat struct {
	Ref      ChatRef
	Kind     ChatKind
	Title    string
	LastText string
	LastTime time.Time
	Unread   int
}

// Message is a single text message.
type Message struct {
	ID       string // unique within its chat
	Chat     ChatRef
	ChatKind ChatKind // set on live messages so the UI can decide on notifications
	Sender   string
	Text     string
	Time     time.Time
	Outgoing bool
}

// Event is pushed from adapters to the UI.
type Event interface{ isEvent() }

// MessageEvent reports a new message, incoming or sent from another device.
type MessageEvent struct{ Message Message }

// StatusEvent reports a change in an adapter's connection.
type StatusEvent struct {
	Platform  Platform
	Connected bool
	Text      string
	Err       error
}

// ChatsChangedEvent asks the UI to reload a platform's chat list, e.g. after
// a history sync brought in many chats at once.
type ChatsChangedEvent struct{ Platform Platform }

func (MessageEvent) isEvent()      {}
func (StatusEvent) isEvent()       {}
func (ChatsChangedEvent) isEvent() {}

// ErrNotLoggedIn is returned by Start when the adapter has no saved session.
var ErrNotLoggedIn = errors.New("not logged in")

// Adapter connects one messaging platform to SocioTerm.
type Adapter interface {
	Platform() Platform

	// Start connects and returns once the adapter can serve Chats, History
	// and Send. It keeps calling emit with new events until ctx is cancelled.
	Start(ctx context.Context, emit func(Event)) error

	// Chats returns the most recent conversations, newest first.
	Chats(ctx context.Context, limit int) ([]Chat, error)

	// History returns the latest messages of a chat, oldest first.
	History(ctx context.Context, chatID string, limit int) ([]Message, error)

	// Send sends a text message and returns it as stored by the platform.
	Send(ctx context.Context, chatID, text string) (Message, error)
}
