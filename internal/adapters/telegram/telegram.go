// Package telegram connects SocioTerm to a personal Telegram account through
// the official MTProto client API (github.com/gotd/td).
package telegram

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gotd/td/session"
	"github.com/gotd/td/telegram"
	"github.com/gotd/td/telegram/auth"
	"github.com/gotd/td/telegram/updates"
	"github.com/gotd/td/tg"

	"github.com/AbrarZaved/SocioTerm/internal/core"
)

// Config holds the app credentials from https://my.telegram.org and where the
// login session is kept.
type Config struct {
	APIID       int
	APIHash     string
	SessionPath string
}

func (c Config) validate() error {
	if c.APIID == 0 || c.APIHash == "" {
		return errors.New("telegram: api_id and api_hash are required (get them at https://my.telegram.org)")
	}
	if c.SessionPath == "" {
		return errors.New("telegram: session path is empty")
	}
	return nil
}

// HasSession reports whether a login session file exists.
func (c Config) HasSession() bool {
	st, err := os.Stat(c.SessionPath)
	return err == nil && st.Size() > 0
}

func (c Config) newClient(h telegram.UpdateHandler) *telegram.Client {
	return telegram.NewClient(c.APIID, c.APIHash, telegram.Options{
		SessionStorage: &session.FileStorage{Path: c.SessionPath},
		UpdateHandler:  h,
	})
}

func (c Config) pendingPath() string { return c.SessionPath + ".pending" }

// Login runs the interactive phone + code (+ 2FA password) flow and saves the
// session. ua asks the user for each value.
//
// The Telegram client writes its session file as soon as it connects, before
// the user has logged in. So the login works on a ".pending" copy that only
// replaces the real session file once the login has succeeded; an
// interrupted login never leaves a session that looks valid.
func Login(ctx context.Context, cfg Config, ua auth.UserAuthenticator) (*tg.User, error) {
	if err := cfg.validate(); err != nil {
		return nil, err
	}
	pending := cfg
	pending.SessionPath = cfg.pendingPath()
	_ = os.Remove(pending.SessionPath)
	defer os.Remove(pending.SessionPath)
	if b, err := os.ReadFile(cfg.SessionPath); err == nil {
		// Reuse an existing session: if it is still authorized, no prompts.
		if err := os.WriteFile(pending.SessionPath, b, 0o600); err != nil {
			return nil, err
		}
	}

	client := pending.newClient(nil)
	var self *tg.User
	err := client.Run(ctx, func(ctx context.Context) error {
		if err := client.Auth().IfNecessary(ctx, auth.NewFlow(ua, auth.SendCodeOptions{})); err != nil {
			return err
		}
		u, err := client.Self(ctx)
		self = u
		return err
	})
	if err != nil {
		return nil, err
	}
	if err := os.Rename(pending.SessionPath, cfg.SessionPath); err != nil {
		return nil, fmt.Errorf("telegram: save session: %w", err)
	}
	return self, nil
}

// Logout ends the session on Telegram's servers and deletes the session file.
func Logout(ctx context.Context, cfg Config) error {
	if err := cfg.validate(); err != nil {
		return err
	}
	if cfg.HasSession() {
		client := cfg.newClient(nil)
		err := client.Run(ctx, func(ctx context.Context) error {
			_, err := client.API().AuthLogOut(ctx)
			return err
		})
		if err != nil {
			return err
		}
	}
	for _, p := range []string{cfg.SessionPath, cfg.pendingPath()} {
		if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

// Adapter implements core.Adapter for Telegram.
type Adapter struct {
	cfg     Config
	client  *telegram.Client
	running atomic.Bool

	mu     sync.RWMutex
	selfID int64
	peers  map[string]tg.InputPeerClass // chat key -> peer usable in API calls
	names  map[string]string            // chat key -> display name
	kinds  map[string]core.ChatKind     // chat key -> person, group or channel
}

// New creates a Telegram adapter. It needs a session made by Login.
func New(cfg Config) *Adapter {
	return &Adapter{
		cfg:   cfg,
		peers: make(map[string]tg.InputPeerClass),
		names: make(map[string]string),
		kinds: make(map[string]core.ChatKind),
	}
}

func (a *Adapter) Platform() core.Platform { return core.Telegram }

func (a *Adapter) Start(ctx context.Context, emit func(core.Event)) error {
	if err := a.cfg.validate(); err != nil {
		return err
	}
	if !a.cfg.HasSession() {
		return fmt.Errorf("telegram: %w (run: socioterm login telegram)", core.ErrNotLoggedIn)
	}

	d := tg.NewUpdateDispatcher()
	onMessage := func(e tg.Entities, msg tg.MessageClass) {
		a.rememberEntities(e)
		if m, ok := a.convert(msg); ok {
			emit(core.MessageEvent{Message: m})
		}
	}
	d.OnNewMessage(func(ctx context.Context, e tg.Entities, u *tg.UpdateNewMessage) error {
		onMessage(e, u.Message)
		return nil
	})
	d.OnNewChannelMessage(func(ctx context.Context, e tg.Entities, u *tg.UpdateNewChannelMessage) error {
		onMessage(e, u.Message)
		return nil
	})
	gaps := updates.New(updates.Config{Handler: d})
	a.client = a.cfg.newClient(gaps)

	ready := make(chan error, 1)
	go func() {
		err := a.client.Run(ctx, func(ctx context.Context) error {
			st, err := a.client.Auth().Status(ctx)
			if err != nil {
				return err
			}
			if !st.Authorized {
				return fmt.Errorf("telegram: %w (session expired; run: socioterm login telegram)", core.ErrNotLoggedIn)
			}
			a.mu.Lock()
			a.selfID = st.User.ID
			a.mu.Unlock()
			a.remember([]tg.UserClass{st.User}, nil)
			a.running.Store(true)
			ready <- nil
			return gaps.Run(ctx, a.client.API(), st.User.ID, updates.AuthOptions{})
		})
		if a.running.Swap(false) {
			if ctx.Err() == nil {
				emit(core.StatusEvent{Platform: core.Telegram, Text: "disconnected", Err: err})
			}
			return
		}
		if err == nil {
			err = ctx.Err()
		}
		ready <- err
	}()

	select {
	case err := <-ready:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (a *Adapter) api() (*tg.Client, error) {
	if !a.running.Load() {
		return nil, errors.New("telegram: not connected")
	}
	return a.client.API(), nil
}

func (a *Adapter) Chats(ctx context.Context, limit int) ([]core.Chat, error) {
	api, err := a.api()
	if err != nil {
		return nil, err
	}
	if limit <= 0 {
		limit = 100
	}
	res, err := api.MessagesGetDialogs(ctx, &tg.MessagesGetDialogsRequest{
		OffsetPeer: &tg.InputPeerEmpty{},
		Limit:      limit,
	})
	if err != nil {
		return nil, err
	}
	dl, ok := res.AsModified()
	if !ok {
		return nil, nil
	}
	a.remember(dl.GetUsers(), dl.GetChats())

	last := make(map[string]core.Message)
	for _, raw := range dl.GetMessages() {
		if m, ok := a.convert(raw); ok {
			last[m.Chat.ID+"/"+m.ID] = m
		}
	}

	var chats []core.Chat
	for _, raw := range dl.GetDialogs() {
		d, ok := raw.(*tg.Dialog)
		if !ok {
			continue
		}
		key := peerKey(d.Peer)
		if key == "" {
			continue
		}
		c := core.Chat{
			Ref:    core.ChatRef{Platform: core.Telegram, ID: key},
			Kind:   a.kind(key),
			Title:  a.name(key),
			Unread: d.UnreadCount,
		}
		if m, ok := last[key+"/"+strconv.Itoa(d.TopMessage)]; ok {
			c.LastText, c.LastTime = m.Text, m.Time
		}
		chats = append(chats, c)
	}
	return chats, nil
}

func (a *Adapter) History(ctx context.Context, chatID string, limit int) ([]core.Message, error) {
	api, err := a.api()
	if err != nil {
		return nil, err
	}
	peer, err := a.peer(chatID)
	if err != nil {
		return nil, err
	}
	if limit <= 0 {
		limit = 50
	}
	res, err := api.MessagesGetHistory(ctx, &tg.MessagesGetHistoryRequest{Peer: peer, Limit: limit})
	if err != nil {
		return nil, err
	}
	mm, ok := res.AsModified()
	if !ok {
		return nil, nil
	}
	a.remember(mm.GetUsers(), mm.GetChats())

	raw := mm.GetMessages()
	out := make([]core.Message, 0, len(raw))
	for i := len(raw) - 1; i >= 0; i-- { // API returns newest first
		if m, ok := a.convert(raw[i]); ok {
			out = append(out, m)
		}
	}
	return out, nil
}

func (a *Adapter) Send(ctx context.Context, chatID, text string) (core.Message, error) {
	api, err := a.api()
	if err != nil {
		return core.Message{}, err
	}
	peer, err := a.peer(chatID)
	if err != nil {
		return core.Message{}, err
	}
	res, err := api.MessagesSendMessage(ctx, &tg.MessagesSendMessageRequest{
		Peer:     peer,
		Message:  text,
		RandomID: randomID(),
	})
	if err != nil {
		return core.Message{}, err
	}
	m := core.Message{
		Chat:     core.ChatRef{Platform: core.Telegram, ID: chatID},
		Sender:   "You",
		Text:     text,
		Time:     time.Now(),
		Outgoing: true,
	}
	if id, date := sentMessageID(res); id != 0 {
		m.ID = strconv.Itoa(id)
		if date != 0 {
			m.Time = time.Unix(int64(date), 0)
		}
	} else {
		m.ID = "local-" + strconv.FormatInt(time.Now().UnixNano(), 36)
	}
	return m, nil
}

// sentMessageID finds the ID Telegram gave to a message we just sent.
func sentMessageID(res tg.UpdatesClass) (id, date int) {
	var list []tg.UpdateClass
	switch u := res.(type) {
	case *tg.UpdateShortSentMessage:
		return u.ID, u.Date
	case *tg.Updates:
		list = u.Updates
	case *tg.UpdatesCombined:
		list = u.Updates
	}
	for _, up := range list {
		switch v := up.(type) {
		case *tg.UpdateNewMessage:
			if m, ok := v.Message.(*tg.Message); ok {
				return m.ID, m.Date
			}
		case *tg.UpdateNewChannelMessage:
			if m, ok := v.Message.(*tg.Message); ok {
				return m.ID, m.Date
			}
		case *tg.UpdateMessageID:
			id = v.ID
		}
	}
	return id, 0
}

func randomID() int64 {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return int64(binary.LittleEndian.Uint64(b[:]))
}

// peerKey turns a Telegram peer into SocioTerm's chat ID.
func peerKey(p tg.PeerClass) string {
	switch v := p.(type) {
	case *tg.PeerUser:
		return "u" + strconv.FormatInt(v.UserID, 10)
	case *tg.PeerChat:
		return "c" + strconv.FormatInt(v.ChatID, 10)
	case *tg.PeerChannel:
		return "ch" + strconv.FormatInt(v.ChannelID, 10)
	}
	return ""
}

func (a *Adapter) peer(chatID string) (tg.InputPeerClass, error) {
	a.mu.RLock()
	defer a.mu.RUnlock()
	p, ok := a.peers[chatID]
	if !ok {
		return nil, fmt.Errorf("telegram: unknown chat %s (refresh the chat list)", chatID)
	}
	return p, nil
}

func (a *Adapter) name(key string) string {
	a.mu.RLock()
	defer a.mu.RUnlock()
	if n, ok := a.names[key]; ok {
		return n
	}
	return key
}

// kind says whether a chat is a person, a group or a channel. Supergroups
// are channels to Telegram, so the cached channel flags decide.
func (a *Adapter) kind(key string) core.ChatKind {
	a.mu.RLock()
	k, ok := a.kinds[key]
	a.mu.RUnlock()
	switch {
	case ok:
		return k
	case strings.HasPrefix(key, "u"):
		return core.KindPerson
	case key == "":
		return core.KindUnknown
	}
	return core.KindGroup
}

func (a *Adapter) rememberEntities(e tg.Entities) {
	var users []tg.UserClass
	for _, u := range e.Users {
		users = append(users, u)
	}
	var chats []tg.ChatClass
	for _, c := range e.Chats {
		chats = append(chats, c)
	}
	for _, c := range e.Channels {
		chats = append(chats, c)
	}
	a.remember(users, chats)
}

// remember caches the peers and display names that API calls return, since
// Telegram needs a peer's access hash to talk to it later.
func (a *Adapter) remember(users []tg.UserClass, chats []tg.ChatClass) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, raw := range users {
		u, ok := raw.(*tg.User)
		if !ok {
			continue
		}
		key := "u" + strconv.FormatInt(u.ID, 10)
		a.kinds[key] = core.KindPerson
		// "min" users carry no usable access hash; keep the one we have.
		if _, have := a.peers[key]; !u.Min || !have {
			a.peers[key] = &tg.InputPeerUser{UserID: u.ID, AccessHash: u.AccessHash}
		}
		if u.Self {
			a.names[key] = "Saved Messages"
			continue
		}
		name := strings.TrimSpace(u.FirstName + " " + u.LastName)
		if name == "" && u.Username != "" {
			name = "@" + u.Username
		}
		if name == "" {
			name = "Deleted account"
		}
		a.names[key] = name
	}
	for _, raw := range chats {
		switch c := raw.(type) {
		case *tg.Chat:
			key := "c" + strconv.FormatInt(c.ID, 10)
			a.peers[key] = &tg.InputPeerChat{ChatID: c.ID}
			a.names[key] = c.Title
			a.kinds[key] = core.KindGroup
		case *tg.Channel:
			key := "ch" + strconv.FormatInt(c.ID, 10)
			if _, have := a.peers[key]; !c.Min || !have {
				a.peers[key] = &tg.InputPeerChannel{ChannelID: c.ID, AccessHash: c.AccessHash}
			}
			a.names[key] = c.Title
			if c.Broadcast {
				a.kinds[key] = core.KindChannel
			} else {
				a.kinds[key] = core.KindGroup
			}
		}
	}
}

// convert maps a Telegram message to a core.Message. Service messages
// (joins, pins, calls...) are skipped.
func (a *Adapter) convert(raw tg.MessageClass) (core.Message, bool) {
	msg, ok := raw.(*tg.Message)
	if !ok {
		return core.Message{}, false
	}
	key := peerKey(msg.PeerID)
	if key == "" {
		return core.Message{}, false
	}
	m := core.Message{
		ID:       strconv.Itoa(msg.ID),
		Chat:     core.ChatRef{Platform: core.Telegram, ID: key},
		ChatKind: a.kind(key),
		Text:     msg.Message,
		Time:     time.Unix(int64(msg.Date), 0),
		Outgoing: msg.Out,
	}
	switch {
	case msg.Out:
		m.Sender = "You"
	case msg.FromID != nil:
		m.Sender = a.name(peerKey(msg.FromID))
	default:
		m.Sender = a.name(key)
	}
	if label := mediaLabel(msg.Media); label != "" {
		if m.Text == "" {
			m.Text = label
		} else {
			m.Text = label + " " + m.Text
		}
	}
	if m.Text == "" {
		m.Text = "[unsupported message]"
	}
	return m, true
}

func mediaLabel(media tg.MessageMediaClass) string {
	switch media.(type) {
	case nil, *tg.MessageMediaEmpty, *tg.MessageMediaWebPage:
		return ""
	case *tg.MessageMediaPhoto:
		return "[photo]"
	case *tg.MessageMediaDocument:
		return "[file]"
	case *tg.MessageMediaGeo, *tg.MessageMediaGeoLive, *tg.MessageMediaVenue:
		return "[location]"
	case *tg.MessageMediaContact:
		return "[contact]"
	case *tg.MessageMediaPoll:
		return "[poll]"
	}
	return "[media]"
}
