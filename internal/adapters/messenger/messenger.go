// Package messenger connects SocioTerm to Facebook Messenger with the
// session cookies of a logged-in facebook.com browser, using the messagix
// library from the mautrix-meta project.
//
// Two connections are used: Messenger's own sync socket for regular chats,
// and a WhatsApp-protocol device for end-to-end encrypted chats (most
// one-to-one chats today). This is not an official API: Meta may restrict
// accounts that use unofficial clients.
package messenger

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/rs/zerolog"
	"go.mau.fi/mautrix-meta/pkg/messagix"
	"go.mau.fi/mautrix-meta/pkg/messagix/httpclient"
	"go.mau.fi/mautrix-meta/pkg/messagix/methods"
	"go.mau.fi/mautrix-meta/pkg/messagix/socket"
	"go.mau.fi/mautrix-meta/pkg/messagix/table"
	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/store/sqlstore"

	"github.com/AbrarZaved/SocioTerm/internal/core"
	"github.com/AbrarZaved/SocioTerm/internal/msgstore"
)

// Chat kinds stored in msgstore.
const (
	kindGroup     = "group"
	kindE2EE      = "e2ee"
	kindE2EEGroup = "e2ee-group"
)

// Config says where the session and caches are kept.
type Config struct {
	CookiesPath  string // facebook.com session cookies (full account access!)
	E2EEPath     string // encryption keys of the e2ee device
	MessagesPath string // local chat and message cache
}

// HasSession reports whether usable cookies are saved.
func (c Config) HasSession() bool {
	_, err := loadCookies(c.CookiesPath)
	return err == nil
}

// Adapter implements core.Adapter for Messenger.
type Adapter struct {
	cfg    Config
	client *messagix.Client
	store  *msgstore.Store
	selfID int64

	e2ee      *whatsmeow.Client
	container *sqlstore.Container
	e2eeUp    atomic.Bool

	emitMu  sync.RWMutex
	emit    func(core.Event)
	started atomic.Bool
	ready   chan error

	mu      sync.Mutex
	names   map[int64]string
	pending map[string]chan string // otid -> real message ID
}

// New creates a Messenger adapter. It needs cookies saved by Login.
func New(cfg Config) *Adapter {
	return &Adapter{cfg: cfg, names: map[int64]string{}, pending: map[string]chan string{}}
}

func (a *Adapter) Platform() core.Platform { return core.Messenger }

func (a *Adapter) send(e core.Event) {
	a.emitMu.RLock()
	emit := a.emit
	a.emitMu.RUnlock()
	if emit != nil {
		emit(e)
	}
}

func (a *Adapter) status(text string, err error) {
	if a.started.Load() {
		a.send(core.StatusEvent{Platform: core.Messenger, Connected: err == nil && text == "online", Text: text, Err: err})
	}
}

// loginError turns library errors into advice.
func loginError(err error) error {
	switch {
	case errors.Is(err, httpclient.ErrTokenInvalidated):
		return errors.New("messenger: Facebook ended this session; run: socioterm login messenger")
	case errors.Is(err, httpclient.ErrChallengeRequired), errors.Is(err, httpclient.ErrCheckpointRequired):
		return errors.New("messenger: Facebook wants you to confirm your account; open facebook.com in your browser, finish the check, then log in again")
	case errors.Is(err, httpclient.ErrConsentRequired):
		return errors.New("messenger: Facebook needs you to accept something on facebook.com first")
	case errors.Is(err, httpclient.ErrRateLimited):
		return errors.New("messenger: Facebook is rate-limiting this account; try again later")
	}
	return fmt.Errorf("messenger: %w", err)
}

func (a *Adapter) Start(ctx context.Context, emit func(core.Event)) error {
	raw, err := loadCookies(a.cfg.CookiesPath)
	if err != nil {
		return fmt.Errorf("messenger: %w (run: socioterm login messenger)", core.ErrNotLoggedIn)
	}
	st, err := msgstore.Open(a.cfg.MessagesPath, core.Messenger)
	if err != nil {
		return err
	}
	a.store = st
	a.emitMu.Lock()
	a.emit = emit
	a.emitMu.Unlock()
	a.ready = make(chan error, 1)

	jar := toMeta(raw)
	a.client = messagix.NewClient(jar, zerolog.Nop(), &messagix.Config{})
	user, tbl, err := a.client.LoadMessagesPage(ctx)
	if err != nil {
		st.Close()
		return loginError(err)
	}
	a.selfID = user.GetFBID()
	a.setName(a.selfID, "You")
	a.handleTable(ctx, tbl, false)
	_ = saveCookies(a.cfg.CookiesPath, fromMeta(jar)) // keep refreshed cookies

	a.client.SetEventHandler(a.onEvent)
	if err := a.client.Connect(ctx); err != nil {
		st.Close()
		return loginError(err)
	}
	select {
	case err := <-a.ready:
		if err != nil {
			a.client.Disconnect()
			st.Close()
			return loginError(err)
		}
	case <-time.After(60 * time.Second):
		a.client.Disconnect()
		st.Close()
		return errors.New("messenger: timed out connecting")
	case <-ctx.Done():
		a.client.Disconnect()
		st.Close()
		return ctx.Err()
	}
	a.started.Store(true)

	go func() {
		if err := a.startE2EE(ctx); err != nil && ctx.Err() == nil {
			a.status("online (encrypted chats unavailable)", fmt.Errorf("messenger: encrypted chats: %w", err))
		}
	}()
	go func() {
		<-ctx.Done()
		a.client.Disconnect()
		if a.e2ee != nil {
			a.e2ee.Disconnect()
		}
		if a.container != nil {
			a.container.Close()
		}
		st.Close()
	}()
	return nil
}

func (a *Adapter) onEvent(ctx context.Context, evt any) {
	signal := func(err error) {
		select {
		case a.ready <- err:
		default:
		}
	}
	switch v := evt.(type) {
	case *table.LSTable:
		a.handleTable(ctx, v, true)
	case *messagix.ConnectedEvent:
		signal(nil)
	case *messagix.ReconnectedEvent:
		a.status("online", nil)
		a.send(core.ChatsChangedEvent{Platform: core.Messenger})
	case *messagix.TransientDisconnectEvent:
		a.status("reconnecting…", nil)
	case *messagix.PermanentErrorEvent:
		signal(v.Err)
		a.status("error", loginError(v.Err))
	}
}

func (a *Adapter) setName(id int64, name string) {
	if id == 0 || name == "" {
		return
	}
	a.mu.Lock()
	a.names[id] = name
	a.mu.Unlock()
}

func (a *Adapter) name(id int64) string {
	if id == a.selfID {
		return "You"
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if n, ok := a.names[id]; ok {
		return n
	}
	return ""
}

func key(id int64) string { return strconv.FormatInt(id, 10) }

// chatKind maps a stored chat kind to the UI's categories.
func chatKind(kind string) core.ChatKind {
	if strings.HasSuffix(kind, "group") {
		return core.KindGroup
	}
	return core.KindPerson
}

func kindOf(t table.ThreadType) string {
	switch t {
	case table.ENCRYPTED_OVER_WA_ONE_TO_ONE:
		return kindE2EE
	case table.ENCRYPTED_OVER_WA_GROUP:
		return kindE2EEGroup
	case table.GROUP_THREAD, table.COMMUNITY_GROUP:
		return kindGroup
	}
	return ""
}

// handleTable stores what a Messenger sync table contains: contacts, chats
// and messages. live marks real-time updates (as opposed to the initial
// load and history fetches), which raise unread counts and UI events.
func (a *Adapter) handleTable(ctx context.Context, tbl *table.LSTable, live bool) {
	if tbl == nil {
		return
	}
	for _, c := range tbl.LSVerifyContactRowExists {
		a.setName(c.ContactId, c.Name)
	}
	for _, c := range tbl.LSDeleteThenInsertContact {
		a.setName(c.Id, c.Name)
	}

	chatsChanged := false
	for _, th := range tbl.LSDeleteThenInsertThread {
		k := key(th.ThreadKey)
		unread := -1
		if !live {
			unread = 0
			if th.LastActivityTimestampMs > th.LastReadWatermarkTimestampMs {
				unread = 1
			}
		}
		_ = a.store.SetChat(ctx, k, th.ThreadName, unread)
		_ = a.store.SetKind(ctx, k, kindOf(th.ThreadType))
		if th.LastActivityTimestampMs > 0 {
			_ = a.store.SetPreview(ctx, k, th.Snippet, time.UnixMilli(th.LastActivityTimestampMs))
		}
		chatsChanged = true
	}
	for _, n := range tbl.LSSyncUpdateThreadName {
		_ = a.store.SetChat(ctx, key(n.ThreadKey), n.ThreadName, -1)
		chatsChanged = true
	}

	// Attachments arrive in their own rows; label the message they belong to.
	labels := map[string]string{}
	for _, b := range tbl.LSInsertBlobAttachment {
		labels[b.MessageId] = blobLabel(b.AttachmentType, b.Filename)
	}
	for _, s := range tbl.LSInsertStickerAttachment {
		labels[s.MessageId] = "[sticker]"
	}
	for _, x := range tbl.LSInsertXmaAttachment {
		if _, ok := labels[x.MessageId]; !ok {
			labels[x.MessageId] = "[attachment]"
		}
	}

	for _, m := range tbl.LSUpsertMessage {
		a.addMessage(ctx, m.ThreadKey, m.MessageId, m.SenderId, m.Text, m.TimestampMs, m.IsUnsent, labels[m.MessageId], live)
	}
	for _, m := range tbl.LSInsertMessage {
		a.addMessage(ctx, m.ThreadKey, m.MessageId, m.SenderId, m.Text, m.TimestampMs, m.IsUnsent, labels[m.MessageId], live)
	}

	for _, r := range tbl.LSReplaceOptimsiticMessage {
		a.mu.Lock()
		if ch, ok := a.pending[r.OfflineThreadingId]; ok {
			select {
			case ch <- r.MessageId:
			default:
			}
		}
		a.mu.Unlock()
	}

	if live && chatsChanged {
		a.send(core.ChatsChangedEvent{Platform: core.Messenger})
	}
}

func blobLabel(t table.AttachmentType, filename string) string {
	switch t {
	case table.AttachmentTypeImage, table.AttachmentTypeAnimatedImage, table.AttachmentTypeEphemeralImage:
		return "[photo]"
	case table.AttachmentTypeVideo, table.AttachmentTypeEphemeralVideo:
		return "[video]"
	case table.AttachmentTypeAudio, table.AttachmentTypeSoundBite:
		return "[voice message]"
	case table.AttachmentTypeFile:
		if filename != "" {
			return "[file] " + filename
		}
		return "[file]"
	}
	return "[attachment]"
}

func (a *Adapter) addMessage(ctx context.Context, thread int64, id string, sender int64, text string, tsMs int64, unsent bool, label string, live bool) {
	if unsent || id == "" {
		return
	}
	switch {
	case label != "" && text != "":
		text = label + " " + text
	case label != "":
		text = label
	}
	if text == "" {
		return
	}
	m := core.Message{
		ID:       id,
		Chat:     core.ChatRef{Platform: core.Messenger, ID: key(thread)},
		ChatKind: chatKind(a.store.Kind(ctx, key(thread))),
		Sender:   a.senderName(sender),
		Text:     text,
		Time:     time.UnixMilli(tsMs),
		Outgoing: sender == a.selfID,
	}
	isNew, err := a.store.AddMessage(ctx, m, live && !m.Outgoing)
	if err == nil && isNew && live {
		a.send(core.MessageEvent{Message: m})
	}
}

func (a *Adapter) senderName(id int64) string {
	if n := a.name(id); n != "" {
		return n
	}
	return "Facebook user"
}

func (a *Adapter) connected() error {
	if !a.started.Load() {
		return errors.New("messenger: not connected")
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
	out := make([]core.Chat, 0, len(rows))
	for _, r := range rows {
		name := r.Name
		if name == "" {
			// One-to-one chats are keyed by the other person's ID.
			if id, err := strconv.ParseInt(r.ID, 10, 64); err == nil {
				name = a.name(id)
			}
			if name != "" {
				_ = a.store.SetChat(ctx, r.ID, name, -1)
			} else if strings.HasSuffix(r.Kind, "group") || r.Kind == kindGroup {
				name = "Group chat"
			} else {
				name = "Facebook user"
			}
		}
		if strings.HasPrefix(r.Kind, kindE2EE) {
			name += " 🔒"
		}
		out = append(out, core.Chat{
			Ref:      core.ChatRef{Platform: core.Messenger, ID: r.ID},
			Kind:     chatKind(r.Kind),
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
	// Regular chats can fetch older messages from Facebook; encrypted ones
	// only have what arrived since SocioTerm was linked.
	if !strings.HasPrefix(a.store.Kind(ctx, chatID), kindE2EE) && a.store.Count(ctx, chatID) < 20 {
		a.fetchHistory(ctx, chatID)
	}
	return a.store.Messages(ctx, chatID, limit)
}

func (a *Adapter) fetchHistory(ctx context.Context, chatID string) {
	thread, err := strconv.ParseInt(chatID, 10, 64)
	if err != nil {
		return
	}
	var task socket.Task
	if old, _ := a.store.Messages(ctx, chatID, 1); len(old) > 0 {
		// Messages(…, 1) is the newest; ask for everything before "now".
		task = &socket.FetchMessagesTask{
			ThreadKey:            thread,
			Direction:            0,
			ReferenceTimestampMs: time.Now().UnixMilli(),
			ReferenceMessageId:   "",
			SyncGroup:            1,
			Cursor:               a.client.GetCursor(1),
		}
	} else {
		task = &socket.CreateThreadTask{ThreadFBID: thread, SyncGroup: 1}
	}
	tctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if tbl, err := a.client.ExecuteTasks(tctx, task); err == nil {
		a.handleTable(ctx, tbl, false)
	}
}

func (a *Adapter) Send(ctx context.Context, chatID, text string) (core.Message, error) {
	if err := a.connected(); err != nil {
		return core.Message{}, err
	}
	kind := a.store.Kind(ctx, chatID)
	otid := methods.GenerateEpochID()
	m := core.Message{
		Chat:     core.ChatRef{Platform: core.Messenger, ID: chatID},
		Sender:   "You",
		Text:     text,
		Time:     time.Now(),
		Outgoing: true,
	}

	var err error
	if strings.HasPrefix(kind, kindE2EE) {
		m.ID, m.Time, err = a.sendE2EE(ctx, chatID, kind == kindE2EEGroup, otid, text)
	} else {
		m.ID, err = a.sendRegular(ctx, chatID, otid, text)
	}
	if err != nil {
		return core.Message{}, err
	}
	_, _ = a.store.AddMessage(ctx, m, false)
	return m, nil
}

func (a *Adapter) sendRegular(ctx context.Context, chatID string, otid int64, text string) (string, error) {
	thread, err := strconv.ParseInt(chatID, 10, 64)
	if err != nil {
		return "", fmt.Errorf("messenger: bad chat id %q", chatID)
	}
	otidStr := strconv.FormatInt(otid, 10)
	ch := make(chan string, 1)
	a.mu.Lock()
	a.pending[otidStr] = ch
	a.mu.Unlock()
	defer func() {
		a.mu.Lock()
		delete(a.pending, otidStr)
		a.mu.Unlock()
	}()

	tbl, err := a.client.ExecuteTasks(ctx, &socket.SendMessageTask{
		ThreadId:         thread,
		Otid:             otid,
		Source:           table.MESSENGER_INBOX_IN_THREAD,
		InitiatingSource: table.FACEBOOK_INBOX,
		SendType:         table.TEXT,
		SyncGroup:        1,
		Text:             text,
	})
	if err != nil {
		return "", fmt.Errorf("messenger: send: %w", err)
	}
	a.handleTable(ctx, tbl, false)
	// Facebook swaps our temporary ID for the real one, in the reply or
	// shortly after on the socket.
	select {
	case id := <-ch:
		return id, nil
	case <-time.After(5 * time.Second):
		return "otid:" + otidStr, nil
	case <-ctx.Done():
		return "otid:" + otidStr, nil
	}
}

// Logout deletes the saved session and caches. The Facebook session itself
// belongs to the browser it came from and is not ended.
func Logout(cfg Config) error {
	for _, p := range []string{cfg.CookiesPath, cfg.E2EEPath, cfg.MessagesPath} {
		for _, f := range []string{p, p + "-wal", p + "-shm"} {
			if err := os.Remove(f); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
	}
	return nil
}
