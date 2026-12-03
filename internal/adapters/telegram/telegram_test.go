package telegram

import (
	"testing"

	"github.com/gotd/td/tg"

	"github.com/AbrarZaved/SocioTerm/internal/core"
)

func TestConvertAndRemember(t *testing.T) {
	a := New(Config{})
	a.remember(
		[]tg.UserClass{
			&tg.User{ID: 1, AccessHash: 11, FirstName: "Ada", LastName: "Lovelace"},
			&tg.User{ID: 2, AccessHash: 22, Username: "bob"},
			&tg.User{ID: 3, Self: true, FirstName: "Me"},
		},
		[]tg.ChatClass{
			&tg.Chat{ID: 5, Title: "Family"},
			&tg.Channel{ID: 7, AccessHash: 77, Title: "News", Broadcast: true},
		},
	)

	// A "min" user must not overwrite the real access hash.
	a.remember([]tg.UserClass{&tg.User{ID: 1, Min: true, AccessHash: 999, FirstName: "Ada", LastName: "Lovelace"}}, nil)
	p, err := a.peer("u1")
	if err != nil || p.(*tg.InputPeerUser).AccessHash != 11 {
		t.Fatalf("peer u1 = %#v, %v", p, err)
	}

	cases := []struct {
		name string
		msg  tg.MessageClass
		want core.Message
	}{
		{"private incoming", &tg.Message{ID: 10, PeerID: &tg.PeerUser{UserID: 1}, Message: "hi", Date: 100},
			core.Message{ID: "10", Chat: core.ChatRef{Platform: core.Telegram, ID: "u1"}, ChatKind: core.KindPerson, Sender: "Ada Lovelace", Text: "hi"}},
		{"group member", &tg.Message{ID: 11, PeerID: &tg.PeerChat{ChatID: 5}, FromID: &tg.PeerUser{UserID: 2}, Message: "yo"},
			core.Message{ID: "11", Chat: core.ChatRef{Platform: core.Telegram, ID: "c5"}, ChatKind: core.KindGroup, Sender: "@bob", Text: "yo"}},
		{"outgoing photo", &tg.Message{ID: 12, Out: true, PeerID: &tg.PeerChannel{ChannelID: 7}, Media: &tg.MessageMediaPhoto{}},
			core.Message{ID: "12", Chat: core.ChatRef{Platform: core.Telegram, ID: "ch7"}, ChatKind: core.KindChannel, Sender: "You", Text: "[photo]", Outgoing: true}},
	}
	for _, c := range cases {
		got, ok := a.convert(c.msg)
		if !ok {
			t.Errorf("%s: not converted", c.name)
			continue
		}
		got.Time = c.want.Time
		if got != c.want {
			t.Errorf("%s:\n got %+v\nwant %+v", c.name, got, c.want)
		}
	}

	if _, ok := a.convert(&tg.MessageService{ID: 1, PeerID: &tg.PeerUser{UserID: 1}}); ok {
		t.Error("service messages should be skipped")
	}
	if got := a.name("u3"); got != "Saved Messages" {
		t.Errorf("self chat name = %q", got)
	}
}

func TestSentMessageID(t *testing.T) {
	if id, _ := sentMessageID(&tg.UpdateShortSentMessage{ID: 42, Date: 1}); id != 42 {
		t.Errorf("short sent: %d", id)
	}
	up := &tg.Updates{Updates: []tg.UpdateClass{
		&tg.UpdateMessageID{ID: 7, RandomID: 1},
		&tg.UpdateNewChannelMessage{Message: &tg.Message{ID: 7, Date: 5}},
	}}
	if id, date := sentMessageID(up); id != 7 || date != 5 {
		t.Errorf("updates: %d %d", id, date)
	}
}

func TestStartNeedsSession(t *testing.T) {
	a := New(Config{APIID: 1, APIHash: "x", SessionPath: t.TempDir() + "/none.session"})
	if err := a.Start(t.Context(), func(core.Event) {}); err == nil {
		t.Fatal("Start without session should fail")
	}
}
