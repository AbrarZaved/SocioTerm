package messenger

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/google/uuid"
	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waCommon"
	"go.mau.fi/whatsmeow/proto/waConsumerApplication"
	"go.mau.fi/whatsmeow/proto/waMsgApplication"
	"go.mau.fi/whatsmeow/store/sqlstore"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	waLog "go.mau.fi/whatsmeow/util/log"
	"google.golang.org/protobuf/proto"

	"github.com/AbrarZaved/SocioTerm/internal/core"
	"github.com/AbrarZaved/SocioTerm/internal/msgstore"
)

// startE2EE connects the device used for end-to-end encrypted chats,
// registering a new one with Facebook the first time.
func (a *Adapter) startE2EE(ctx context.Context) error {
	container, err := sqlstore.New(ctx, "sqlite", msgstore.DSN(a.cfg.E2EEPath, "foreign_keys(1)"), waLog.Noop)
	if err != nil {
		return err
	}
	a.container = container
	dev, err := container.GetFirstDevice(ctx)
	if err != nil {
		return err
	}
	isNew := dev.ID == nil
	if isNew {
		if id := a.client.MessengerLite.GetSuggestedDeviceID(); id != uuid.Nil {
			dev.FacebookUUID = id
		}
	}
	a.client.SetDevice(dev)
	if isNew {
		if err := a.client.RegisterE2EE(ctx, a.selfID); err != nil {
			return fmt.Errorf("register device: %w", err)
		}
		if err := dev.Save(ctx); err != nil {
			return fmt.Errorf("save device: %w", err)
		}
	}
	cli, err := a.client.PrepareE2EEClient()
	if err != nil {
		return err
	}
	cli.AddEventHandler(a.onE2EE)
	a.e2ee = cli
	return cli.Connect()
}

func (a *Adapter) onE2EE(evt any) {
	ctx := context.Background()
	switch v := evt.(type) {
	case *events.FBMessage:
		a.onFBMessage(ctx, v)
	case *events.Connected:
		a.e2eeUp.Store(true)
	case *events.Disconnected:
		a.e2eeUp.Store(false)
	case *events.LoggedOut:
		a.e2eeUp.Store(false)
		a.status("online (encrypted chats logged out)", errors.New("messenger: the encrypted-chat device was logged out; run: socioterm login messenger"))
	}
}

func (a *Adapter) onFBMessage(ctx context.Context, v *events.FBMessage) {
	app, ok := v.Message.(*waConsumerApplication.ConsumerApplication)
	if !ok {
		return
	}
	text := consumerText(app)
	if text == "" {
		return
	}
	chat := v.Info.Chat
	kind := kindE2EE
	if chat.Server == types.GroupServer {
		kind = kindE2EEGroup
	}
	_ = a.store.SetKind(ctx, chat.User, kind)

	sender, _ := strconv.ParseInt(v.Info.Sender.User, 10, 64)
	m := core.Message{
		ID:       v.Info.ID,
		Chat:     core.ChatRef{Platform: core.Messenger, ID: chat.User},
		ChatKind: chatKind(kind),
		Sender:   a.senderName(sender),
		Text:     text,
		Time:     v.Info.Timestamp,
		Outgoing: v.Info.IsFromMe,
	}
	if m.Outgoing {
		m.Sender = "You"
	} else if m.Sender == "Facebook user" && v.Info.PushName != "" {
		m.Sender = v.Info.PushName
	}
	if isNew, err := a.store.AddMessage(ctx, m, !m.Outgoing); err == nil && isNew {
		a.send(core.MessageEvent{Message: m})
	}
}

// consumerText turns an encrypted Messenger message into one line of text.
func consumerText(app *waConsumerApplication.ConsumerApplication) string {
	c := app.GetPayload().GetContent()
	if c == nil {
		return ""
	}
	withCaption := func(label string, caption *waCommon.MessageText) string {
		if t := caption.GetText(); t != "" {
			return label + " " + t
		}
		return label
	}
	switch {
	case c.GetMessageText() != nil:
		return c.GetMessageText().GetText()
	case c.GetExtendedTextMessage() != nil:
		return c.GetExtendedTextMessage().GetText().GetText()
	case c.GetImageMessage() != nil:
		return withCaption("[photo]", c.GetImageMessage().GetCaption())
	case c.GetVideoMessage() != nil:
		return withCaption("[video]", c.GetVideoMessage().GetCaption())
	case c.GetAudioMessage() != nil:
		return "[voice message]"
	case c.GetDocumentMessage() != nil:
		return "[file]"
	case c.GetStickerMessage() != nil:
		return "[sticker]"
	case c.GetLocationMessage() != nil, c.GetLiveLocationMessage() != nil:
		return "[location]"
	case c.GetContactMessage() != nil:
		return "[contact]"
	}
	return ""
}

func (a *Adapter) sendE2EE(ctx context.Context, chatID string, group bool, otid int64, text string) (string, time.Time, error) {
	if a.e2ee == nil || !a.e2eeUp.Load() {
		return "", time.Time{}, errors.New("messenger: encrypted chats aren't connected yet; try again in a moment")
	}
	to := types.JID{User: chatID, Server: types.MessengerServer}
	if group {
		to.Server = types.GroupServer
	}
	msg := &waConsumerApplication.ConsumerApplication{
		Payload: &waConsumerApplication.ConsumerApplication_Payload{
			Payload: &waConsumerApplication.ConsumerApplication_Payload_Content{
				Content: &waConsumerApplication.ConsumerApplication_Content{
					Content: &waConsumerApplication.ConsumerApplication_Content_MessageText{
						MessageText: &waCommon.MessageText{Text: proto.String(text)},
					},
				},
			},
		},
	}
	id := strconv.FormatInt(otid, 10)
	resp, err := a.e2ee.SendFBMessage(ctx, to, msg, &waMsgApplication.MessageApplication_Metadata{}, whatsmeow.SendRequestExtra{ID: id})
	if err != nil {
		return "", time.Time{}, fmt.Errorf("messenger: send: %w", err)
	}
	if resp.ID != "" {
		id = resp.ID
	}
	at := resp.Timestamp
	if at.IsZero() {
		at = time.Now()
	}
	return id, at, nil
}
