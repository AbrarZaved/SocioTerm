// Package whatsapp connects SocioTerm to a personal WhatsApp account as a
// linked device, the same way WhatsApp Web does, using go.mau.fi/whatsmeow.
//
// This is not an official API: WhatsApp may restrict accounts that use
// unofficial clients. Behave like a person, not a bot.
package whatsapp

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/store/sqlstore"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	waLog "go.mau.fi/whatsmeow/util/log"
	"google.golang.org/protobuf/proto"

	"github.com/AbrarZaved/SocioTerm/internal/core"
	"github.com/AbrarZaved/SocioTerm/internal/msgstore"
)

// Config says where the device keys and the message cache are kept.
type Config struct {
	SessionPath  string // whatsmeow device store (encryption keys!)
	MessagesPath string // local chat and message cache
}

// HasSession reports whether a device has been linked. A store left behind
// by an interrupted login does not count.
func (c Config) HasSession() bool {
	if st, err := os.Stat(c.SessionPath); err != nil || st.Size() == 0 {
		return false
	}
	db, err := sql.Open("sqlite", msgstore.DSN(c.SessionPath, "query_only(1)"))
	if err != nil {
		return false
	}
	defer db.Close()
	var n int
	err = db.QueryRow(`SELECT COUNT(*) FROM whatsmeow_device`).Scan(&n)
	return err == nil && n > 0
}

func init() {
	// Name shown under "Linked devices" on the phone.
	store.SetOSInfo("SocioTerm", [3]uint32{0, 1, 0})
}

func openDevice(ctx context.Context, cfg Config) (*sqlstore.Container, *store.Device, error) {
	c, err := sqlstore.New(ctx, "sqlite", msgstore.DSN(cfg.SessionPath, "foreign_keys(1)"), waLog.Noop)
	if err != nil {
		return nil, nil, fmt.Errorf("whatsapp: open session: %w", err)
	}
	dev, err := c.GetFirstDevice(ctx)
	if err != nil {
		c.Close()
		return nil, nil, fmt.Errorf("whatsapp: read session: %w", err)
	}
	return c, dev, nil
}

// Adapter implements core.Adapter for WhatsApp.
type Adapter struct {
	cfg       Config
	container *sqlstore.Container
	client    *whatsmeow.Client
	store     *msgstore.Store

	emitMu  sync.RWMutex
	emit    func(core.Event)
	started atomic.Bool
	ready   chan error

	// onHistory, when set, is told about each history sync chunk (login).
	onHistory func(chats int)
}

// New creates a WhatsApp adapter. It needs a session made by Login.
func New(cfg Config) *Adapter { return &Adapter{cfg: cfg} }

func (a *Adapter) Platform() core.Platform { return core.WhatsApp }

func (a *Adapter) send(e core.Event) {
	a.emitMu.RLock()
	emit := a.emit
	a.emitMu.RUnlock()
	if emit != nil {
		emit(e)
	}
}

func (a *Adapter) signalReady(err error) {
	select {
	case a.ready <- err:
	default:
	}
}

func (a *Adapter) Start(ctx context.Context, emit func(core.Event)) error {
	if !a.cfg.HasSession() {
		return fmt.Errorf("whatsapp: %w (run: socioterm login whatsapp)", core.ErrNotLoggedIn)
	}
	container, dev, err := openDevice(ctx, a.cfg)
	if err != nil {
		return err
	}
	if dev.ID == nil {
		container.Close()
		return fmt.Errorf("whatsapp: %w (run: socioterm login whatsapp)", core.ErrNotLoggedIn)
	}
	st, err := msgstore.Open(a.cfg.MessagesPath, core.WhatsApp)
	if err != nil {
		container.Close()
		return err
	}
	a.container, a.store = container, st
	a.emitMu.Lock()
	a.emit = emit
	a.emitMu.Unlock()
	a.ready = make(chan error, 1)

	a.client = whatsmeow.NewClient(dev, waLog.Noop)
	a.client.AddEventHandler(a.handle)

	cleanup := func() {
		a.client.Disconnect()
		st.Close()
		container.Close()
	}
	if err := a.client.Connect(); err != nil {
		cleanup()
		return fmt.Errorf("whatsapp: connect: %w", err)
	}
	select {
	case err := <-a.ready:
		if err != nil {
			cleanup()
			return err
		}
	case <-time.After(60 * time.Second):
		cleanup()
		return errors.New("whatsapp: timed out connecting")
	case <-ctx.Done():
		cleanup()
		return ctx.Err()
	}
	a.started.Store(true)
	go func() {
		<-ctx.Done()
		cleanup()
	}()
	return nil
}

// handle receives every whatsmeow event.
func (a *Adapter) handle(evt any) {
	ctx := context.Background()
	fail := func(err error) {
		a.signalReady(err)
		if a.started.Load() {
			a.send(core.StatusEvent{Platform: core.WhatsApp, Text: "error", Err: err})
		}
	}
	switch v := evt.(type) {
	case *events.Message:
		a.onMessage(ctx, v, true)
	case *events.HistorySync:
		a.onHistorySync(ctx, v)
	case *events.Connected:
		a.signalReady(nil)
		if a.started.Load() {
			a.send(core.StatusEvent{Platform: core.WhatsApp, Connected: true, Text: "online"})
		}
	case *events.Disconnected:
		if a.started.Load() {
			a.send(core.StatusEvent{Platform: core.WhatsApp, Text: "reconnecting…"})
		}
	case *events.LoggedOut:
		fail(errors.New("whatsapp: this device was unlinked; run: socioterm login whatsapp"))
	case *events.StreamReplaced:
		fail(errors.New("whatsapp: another session took over this connection"))
	case *events.ClientOutdated:
		fail(errors.New("whatsapp: client outdated; update whatsmeow (go get -u go.mau.fi/whatsmeow)"))
	case *events.TemporaryBan:
		fail(fmt.Errorf("whatsapp: %s", v.String()))
	case *events.ConnectFailure:
		fail(fmt.Errorf("whatsapp: connect failed: %v %s", v.Reason, v.Message))
	}
}

// chatKey normalises a chat JID. Private chats addressed by LID are mapped
// to the phone-number JID when known, so one person is one chat. Status
// updates and channels return "".
func (a *Adapter) chatKey(ctx context.Context, jid types.JID) string {
	jid = jid.ToNonAD()
	switch jid.Server {
	case types.BroadcastServer, types.NewsletterServer:
		return ""
	case types.HiddenUserServer:
		if pn, err := a.client.Store.LIDs.GetPNForLID(ctx, jid); err == nil && !pn.IsEmpty() {
			jid = pn.ToNonAD()
		}
	}
	return jid.String()
}

// chatKind tells groups from people by the chat ID. Channels (newsletters)
// and status broadcasts are not shown at all.
func chatKind(id string) core.ChatKind {
	if strings.HasSuffix(id, "@"+types.GroupServer) {
		return core.KindGroup
	}
	return core.KindPerson
}

func (a *Adapter) isSelf(jid types.JID) bool {
	id := a.client.Store.ID
	return id != nil && jid.User == id.User && jid.Server == types.DefaultUserServer
}

// userName finds a display name for a person from the contact store.
func (a *Adapter) userName(ctx context.Context, jid types.JID, pushName string) string {
	jid = jid.ToNonAD()
	if a.isSelf(jid) {
		return "You (notes)"
	}
	lookup := []types.JID{jid}
	if jid.Server == types.HiddenUserServer {
		if pn, err := a.client.Store.LIDs.GetPNForLID(ctx, jid); err == nil && !pn.IsEmpty() {
			lookup = append([]types.JID{pn.ToNonAD()}, lookup...)
		}
	}
	redacted := ""
	for _, j := range lookup {
		c, err := a.client.Store.Contacts.GetContact(ctx, j)
		if err != nil || !c.Found {
			continue
		}
		for _, n := range []string{c.FullName, c.FirstName, c.BusinessName, c.PushName} {
			if n != "" {
				return n
			}
		}
		if redacted == "" {
			redacted = c.RedactedPhone
		}
	}
	switch {
	case pushName != "":
		return pushName
	case lookup[0].Server == types.DefaultUserServer:
		return "+" + lookup[0].User
	case redacted != "":
		return redacted
	}
	return "Unknown"
}

func (a *Adapter) onMessage(ctx context.Context, v *events.Message, live bool) {
	if v.IsEdit || v.Message.GetProtocolMessage() != nil {
		return // edits and deletions are not shown yet
	}
	text := messageText(v.Message)
	if text == "" {
		return
	}
	key := a.chatKey(ctx, v.Info.Chat)
	if key == "" {
		return
	}
	m := core.Message{
		ID:       v.Info.ID,
		Chat:     core.ChatRef{Platform: core.WhatsApp, ID: key},
		ChatKind: chatKind(key),
		Text:     text,
		Time:     v.Info.Timestamp,
		Outgoing: v.Info.IsFromMe,
	}
	switch {
	case v.Info.IsFromMe:
		m.Sender = "You"
	default:
		m.Sender = a.userName(ctx, v.Info.Sender, v.Info.PushName)
	}
	isNew, err := a.store.AddMessage(ctx, m, live && !m.Outgoing)
	if err != nil || !isNew || !live {
		return
	}
	if !v.Info.IsGroup && a.store.ChatName(ctx, key) == "" {
		_ = a.store.SetChat(ctx, key, a.userName(ctx, v.Info.Chat, v.Info.PushName), -1)
	}
	a.send(core.MessageEvent{Message: m})
}

func (a *Adapter) onHistorySync(ctx context.Context, v *events.HistorySync) {
	convs := v.Data.GetConversations()
	for _, conv := range convs {
		jid, err := types.ParseJID(conv.GetID())
		if err != nil {
			continue
		}
		key := a.chatKey(ctx, jid)
		if key == "" {
			continue
		}
		name := conv.GetName()
		if name == "" {
			name = conv.GetDisplayName()
		}
		_ = a.store.SetChat(ctx, key, name, int(conv.GetUnreadCount()))
		for _, hm := range conv.GetMessages() {
			evt, err := a.client.ParseWebMessage(jid, hm.GetMessage())
			if err != nil {
				continue
			}
			a.onMessage(ctx, evt, false)
		}
	}
	if a.onHistory != nil {
		a.onHistory(len(convs))
	}
	if a.started.Load() {
		a.send(core.ChatsChangedEvent{Platform: core.WhatsApp})
	}
}

// messageText turns a WhatsApp message into one line of text. Messages
// with nothing to show (reactions, receipts, key exchanges) give "".
func messageText(m *waE2E.Message) string {
	withCaption := func(label, caption string) string {
		if caption == "" {
			return label
		}
		return label + " " + caption
	}
	switch {
	case m == nil:
		return ""
	case m.GetConversation() != "":
		return m.GetConversation()
	case m.GetExtendedTextMessage() != nil:
		return m.GetExtendedTextMessage().GetText()
	case m.GetImageMessage() != nil:
		return withCaption("[photo]", m.GetImageMessage().GetCaption())
	case m.GetVideoMessage() != nil:
		return withCaption("[video]", m.GetVideoMessage().GetCaption())
	case m.GetAudioMessage() != nil:
		if m.GetAudioMessage().GetPTT() {
			return "[voice message]"
		}
		return "[audio]"
	case m.GetDocumentMessage() != nil:
		d := m.GetDocumentMessage()
		return withCaption("[file] "+d.GetFileName(), d.GetCaption())
	case m.GetStickerMessage() != nil:
		return "[sticker]"
	case m.GetLocationMessage() != nil:
		return "[location]"
	case m.GetContactMessage() != nil:
		return withCaption("[contact]", m.GetContactMessage().GetDisplayName())
	case m.GetPollCreationMessage() != nil:
		return withCaption("[poll]", m.GetPollCreationMessage().GetName())
	}
	return ""
}

func (a *Adapter) connected() error {
	if !a.started.Load() {
		return errors.New("whatsapp: not connected")
	}
	return nil
}

func (a *Adapter) Chats(ctx context.Context, limit int) ([]core.Chat, error) {
	if err := a.connected(); err != nil {
		return nil, err
	}
	if limit <= 0 {
		limit = 100
	}
	rows, err := a.store.Chats(ctx, limit)
	if err != nil {
		return nil, err
	}
	groupLookups := 0
	out := make([]core.Chat, 0, len(rows))
	for _, r := range rows {
		name := r.Name
		if name == "" {
			jid, _ := types.ParseJID(r.ID)
			if jid.Server == types.GroupServer {
				// Ask the server for a few unnamed groups per refresh.
				if groupLookups < 10 {
					groupLookups++
					if info, err := a.client.GetGroupInfo(ctx, jid); err == nil && info.Name != "" {
						name = info.Name
					}
				}
				if name == "" {
					name = "Group"
				}
			} else {
				name = a.userName(ctx, jid, "")
			}
			_ = a.store.SetChat(ctx, r.ID, name, -1)
		}
		out = append(out, core.Chat{
			Ref:      core.ChatRef{Platform: core.WhatsApp, ID: r.ID},
			Kind:     chatKind(r.ID),
			Title:    name,
			LastText: r.LastText,
			LastTime: r.LastTime,
			Unread:   r.Unread,
		})
	}
	return out, nil
}

func (a *Adapter) History(ctx context.Context, chatID string, limit int) ([]core.Message, error) {
	if err := a.connected(); err != nil {
		return nil, err
	}
	if limit <= 0 {
		limit = 50
	}
	_ = a.store.MarkRead(ctx, chatID)
	return a.store.Messages(ctx, chatID, limit)
}

func (a *Adapter) Send(ctx context.Context, chatID, text string) (core.Message, error) {
	if err := a.connected(); err != nil {
		return core.Message{}, err
	}
	jid, err := types.ParseJID(chatID)
	if err != nil {
		return core.Message{}, fmt.Errorf("whatsapp: bad chat id %q: %w", chatID, err)
	}
	resp, err := a.client.SendMessage(ctx, jid, &waE2E.Message{Conversation: proto.String(text)})
	if err != nil {
		return core.Message{}, err
	}
	m := core.Message{
		ID:       resp.ID,
		Chat:     core.ChatRef{Platform: core.WhatsApp, ID: chatID},
		Sender:   "You",
		Text:     text,
		Time:     resp.Timestamp,
		Outgoing: true,
	}
	if m.Time.IsZero() {
		m.Time = time.Now()
	}
	_, _ = a.store.AddMessage(ctx, m, false)
	return m, nil
}

// digitsOnly keeps the digits of a phone number.
func digitsOnly(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r >= '0' && r <= '9' {
			b.WriteRune(r)
		}
	}
	return b.String()
}
