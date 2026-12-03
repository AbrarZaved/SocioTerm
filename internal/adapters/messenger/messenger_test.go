package messenger

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"go.mau.fi/mautrix-meta/pkg/messagix/table"
	"go.mau.fi/whatsmeow/proto/waCommon"
	"go.mau.fi/whatsmeow/proto/waConsumerApplication"
	"google.golang.org/protobuf/proto"

	"github.com/AbrarZaved/SocioTerm/internal/core"
	"github.com/AbrarZaved/SocioTerm/internal/msgstore"
)

func TestParseCookies(t *testing.T) {
	want := map[string]string{"c_user": "1000123", "xs": "12%3Aabc", "datr": "d4tr"}
	inputs := map[string]string{
		"header":        "datr=d4tr; c_user=1000123; xs=12%3Aabc",
		"header prefix": "Cookie: datr=d4tr; c_user=1000123; xs=12%3Aabc;",
		"with BOM":      string(rune(0xFEFF)) + "c_user=1000123; xs=12%3Aabc; datr=d4tr",
		"json object":   `{"c_user": "1000123", "xs": "12%3Aabc", "datr": "d4tr"}`,
		"json array":    `[{"name":"c_user","value":"1000123"},{"name":"xs","value":"12%3Aabc"},{"name":"datr","value":"d4tr"}]`,
	}
	for name, in := range inputs {
		got, err := ParseCookies("  " + in + "\n")
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s: got %v, want %v", name, got, want)
		}
	}

	extra, err := ParseCookies("c_user=1; xs=2; datr=3; fr=4; sb=5")
	if err != nil || extra["fr"] != "4" || len(extra) != 5 {
		t.Errorf("extra cookies should be kept: %v, %v", extra, err)
	}
}

func TestParseCookiesMissing(t *testing.T) {
	_, err := ParseCookies("c_user=1; xs=")
	if err == nil || !strings.Contains(err.Error(), "datr, xs") {
		t.Errorf("want missing datr, xs; got %v", err)
	}
	if _, err := ParseCookies("{not json"); err == nil {
		t.Error("bad JSON should fail")
	}
	if got := MissingCookies(map[string]string{"xs": "1"}); !reflect.DeepEqual(got, []string{"c_user", "datr"}) {
		t.Errorf("MissingCookies = %v", got)
	}
}

func TestSessionLifecycle(t *testing.T) {
	dir := t.TempDir()
	cfg := Config{
		CookiesPath:  filepath.Join(dir, "messenger.session"),
		E2EEPath:     filepath.Join(dir, "messenger-e2ee.session"),
		MessagesPath: filepath.Join(dir, "messages.db"),
	}
	if cfg.HasSession() {
		t.Fatal("no session expected before saving")
	}
	c := map[string]string{"c_user": "1", "xs": "2", "datr": "3"}
	if err := saveCookies(cfg.CookiesPath, c); err != nil {
		t.Fatal(err)
	}
	if !cfg.HasSession() {
		t.Fatal("session expected after saving")
	}
	got, err := loadCookies(cfg.CookiesPath)
	if err != nil || !reflect.DeepEqual(got, c) {
		t.Fatalf("loadCookies = %v, %v", got, err)
	}
	if fi, err := os.Stat(cfg.CookiesPath); err == nil && fi.Size() == 0 {
		t.Fatal("cookie file is empty")
	}

	// The library's cookie jar must carry the values through unchanged.
	if back := fromMeta(toMeta(c)); back["c_user"] != "1" || back["xs"] != "2" || back["datr"] != "3" {
		t.Fatalf("toMeta/fromMeta lost cookies: %v", back)
	}

	if err := os.WriteFile(cfg.E2EEPath, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Logout(cfg); err != nil {
		t.Fatal(err)
	}
	if cfg.HasSession() {
		t.Fatal("session should be gone after logout")
	}
	if _, err := os.Stat(cfg.E2EEPath); !os.IsNotExist(err) {
		t.Fatal("e2ee keys should be deleted on logout")
	}
	if err := Logout(cfg); err != nil {
		t.Fatalf("second logout: %v", err)
	}
}

func TestIncompleteSavedSession(t *testing.T) {
	path := filepath.Join(t.TempDir(), "messenger.session")
	if err := os.WriteFile(path, []byte(`{"cookies":{"c_user":"1"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if (Config{CookiesPath: path}).HasSession() {
		t.Fatal("incomplete cookies must not count as a session")
	}
}

func TestKindOf(t *testing.T) {
	cases := map[table.ThreadType]string{
		table.ONE_TO_ONE:                   "",
		table.GROUP_THREAD:                 kindGroup,
		table.ENCRYPTED_OVER_WA_ONE_TO_ONE: kindE2EE,
		table.ENCRYPTED_OVER_WA_GROUP:      kindE2EEGroup,
	}
	for in, want := range cases {
		if got := kindOf(in); got != want {
			t.Errorf("kindOf(%v) = %q, want %q", in, got, want)
		}
	}
}

func TestBlobLabel(t *testing.T) {
	cases := []struct {
		t    table.AttachmentType
		file string
		want string
	}{
		{table.AttachmentTypeImage, "", "[photo]"},
		{table.AttachmentTypeVideo, "", "[video]"},
		{table.AttachmentTypeAudio, "", "[voice message]"},
		{table.AttachmentTypeFile, "notes.pdf", "[file] notes.pdf"},
		{table.AttachmentTypeFile, "", "[file]"},
		{table.AttachmentTypeNone, "", "[attachment]"},
	}
	for _, c := range cases {
		if got := blobLabel(c.t, c.file); got != c.want {
			t.Errorf("blobLabel(%v, %q) = %q, want %q", c.t, c.file, got, c.want)
		}
	}
}

func TestConsumerText(t *testing.T) {
	wrap := func(c *waConsumerApplication.ConsumerApplication_Content) *waConsumerApplication.ConsumerApplication {
		return &waConsumerApplication.ConsumerApplication{
			Payload: &waConsumerApplication.ConsumerApplication_Payload{
				Payload: &waConsumerApplication.ConsumerApplication_Payload_Content{Content: c},
			},
		}
	}
	text := wrap(&waConsumerApplication.ConsumerApplication_Content{
		Content: &waConsumerApplication.ConsumerApplication_Content_MessageText{
			MessageText: &waCommon.MessageText{Text: proto.String("hi there")},
		},
	})
	if got := consumerText(text); got != "hi there" {
		t.Errorf("text = %q", got)
	}
	photo := wrap(&waConsumerApplication.ConsumerApplication_Content{
		Content: &waConsumerApplication.ConsumerApplication_Content_ImageMessage{
			ImageMessage: &waConsumerApplication.ConsumerApplication_ImageMessage{
				Caption: &waCommon.MessageText{Text: proto.String("sunset")},
			},
		},
	})
	if got := consumerText(photo); got != "[photo] sunset" {
		t.Errorf("photo = %q", got)
	}
	if got := consumerText(&waConsumerApplication.ConsumerApplication{}); got != "" {
		t.Errorf("empty = %q", got)
	}
}

// TestHandleTable feeds a sync table like the one Facebook sends on login
// and checks what ends up in the store and the chat list.
func TestHandleTable(t *testing.T) {
	ctx := context.Background()
	store, err := msgstore.Open(filepath.Join(t.TempDir(), "m.db"), core.Messenger)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	var events []core.Event
	a := New(Config{})
	a.store = store
	a.selfID = 1
	a.emit = func(e core.Event) { events = append(events, e) }
	a.started.Store(true)

	tbl := &table.LSTable{
		LSDeleteThenInsertContact: []*table.LSDeleteThenInsertContact{{Id: 2, Name: "Bob"}},
		LSDeleteThenInsertThread: []*table.LSDeleteThenInsertThread{
			{ThreadKey: 2, ThreadType: table.ONE_TO_ONE, Snippet: "see you", LastActivityTimestampMs: 2000, LastReadWatermarkTimestampMs: 1000},
			{ThreadKey: 77, ThreadType: table.GROUP_THREAD, ThreadName: "Climbing", LastActivityTimestampMs: 1500, LastReadWatermarkTimestampMs: 1500},
			{ThreadKey: 3, ThreadType: table.ENCRYPTED_OVER_WA_ONE_TO_ONE, LastActivityTimestampMs: 1200},
		},
		LSUpsertMessage: []*table.LSUpsertMessage{
			{ThreadKey: 2, MessageId: "m1", SenderId: 2, Text: "hello", TimestampMs: 1000},
			{ThreadKey: 2, MessageId: "m2", SenderId: 1, Text: "", TimestampMs: 1500},
			{ThreadKey: 2, MessageId: "m3", SenderId: 2, Text: "gone", TimestampMs: 1600, IsUnsent: true},
		},
		LSInsertBlobAttachment: []*table.LSInsertBlobAttachment{
			{MessageId: "m2", AttachmentType: table.AttachmentTypeImage},
		},
	}
	a.handleTable(ctx, tbl, false)
	if len(events) != 0 {
		t.Fatalf("the initial load must not emit events, got %v", events)
	}

	msgs, err := store.Messages(ctx, "2", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs) != 2 {
		t.Fatalf("want 2 messages (unsent one dropped), got %+v", msgs)
	}
	if msgs[0].Sender != "Bob" || msgs[0].Text != "hello" || msgs[0].Outgoing {
		t.Errorf("first message = %+v", msgs[0])
	}
	if msgs[1].Sender != "You" || msgs[1].Text != "[photo]" || !msgs[1].Outgoing {
		t.Errorf("second message = %+v", msgs[1])
	}

	chats, err := a.Chats(ctx, 10)
	if err != nil {
		t.Fatal(err)
	}
	titles := map[string]string{}
	for _, c := range chats {
		titles[c.Ref.ID] = c.Title
	}
	if titles["2"] != "Bob" || titles["77"] != "Climbing" || titles["3"] != "Facebook user 🔒" {
		t.Errorf("titles = %v", titles)
	}
	if chats[0].Ref.ID != "2" {
		t.Errorf("newest chat should come first: %+v", chats)
	}

	// A live message raises the unread count and reaches the UI.
	a.handleTable(ctx, &table.LSTable{
		LSInsertMessage: []*table.LSInsertMessage{{ThreadKey: 77, MessageId: "m9", SenderId: 2, Text: "rope?", TimestampMs: 3000}},
	}, true)
	if len(events) != 1 {
		t.Fatalf("want one event, got %v", events)
	}
	if ev, ok := events[0].(core.MessageEvent); !ok || ev.Message.Text != "rope?" || ev.Message.Chat.ID != "77" {
		t.Errorf("event = %+v", events[0])
	}
	chats, _ = a.Chats(ctx, 10)
	if chats[0].Ref.ID != "77" || chats[0].Unread != 1 {
		t.Errorf("live message should move the chat up with 1 unread: %+v", chats[0])
	}
}
