package whatsapp

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/mdp/qrterminal/v3"
	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/types/events"
	waLog "go.mau.fi/whatsmeow/util/log"

	"github.com/AbrarZaved/SocioTerm/internal/core"
	"github.com/AbrarZaved/SocioTerm/internal/msgstore"
)

// ErrAlreadyLoggedIn is returned by Login when a device is already linked.
var ErrAlreadyLoggedIn = errors.New("whatsapp: already logged in")

// Login links SocioTerm as a new device. With an empty phone number it shows
// a QR code to scan; otherwise it shows an 8-character pairing code to type
// into the phone. After linking it waits for WhatsApp to send recent chats.
func Login(ctx context.Context, cfg Config, phone string, out io.Writer) error {
	container, dev, err := openDevice(ctx, cfg)
	if err != nil {
		return err
	}
	defer container.Close()
	if dev.ID != nil {
		return ErrAlreadyLoggedIn
	}
	st, err := msgstore.Open(cfg.MessagesPath, core.WhatsApp)
	if err != nil {
		return err
	}
	defer st.Close()

	chunks := make(chan int, 64)
	a := &Adapter{cfg: cfg, container: container, store: st, ready: make(chan error, 1)}
	a.onHistory = func(n int) {
		select {
		case chunks <- n:
		default:
		}
	}
	a.client = whatsmeow.NewClient(dev, waLog.Noop)
	a.client.AddEventHandler(a.handle)
	a.client.AddEventHandler(func(evt any) {
		if _, ok := evt.(*events.PairSuccess); ok {
			fmt.Fprintln(out, "\nLinked! Finishing setup…")
		}
	})
	defer a.client.Disconnect()

	qrChan, err := a.client.GetQRChannel(ctx)
	if err != nil {
		return fmt.Errorf("whatsapp: %w", err)
	}
	if err := a.client.Connect(); err != nil {
		return fmt.Errorf("whatsapp: connect: %w", err)
	}

	phone = digitsOnly(phone)
	codeShown := false
	paired := false
	for item := range qrChan {
		switch item.Event {
		case whatsmeow.QRChannelEventCode:
			if phone != "" {
				if codeShown {
					continue
				}
				code, err := a.client.PairPhone(ctx, phone, true, whatsmeow.PairClientChrome, "Chrome (Windows)")
				if err != nil {
					return fmt.Errorf("whatsapp: pairing code: %w", err)
				}
				codeShown = true
				fmt.Fprintf(out, "\nOn your phone: WhatsApp → Settings → Linked devices → Link a device →\n"+
					"\"Link with phone number instead\", then enter this code:\n\n    %s\n\n"+
					"(You may also get a notification on the phone to tap.)\n", code)
				continue
			}
			fmt.Fprint(out, "\033[2J\033[H") // clear screen so each new QR replaces the old one
			fmt.Fprintln(out, "On your phone: WhatsApp → Settings → Linked devices → Link a device, then scan:")
			fmt.Fprintln(out)
			qrterminal.GenerateWithConfig(item.Code, qrterminal.Config{
				Level:          qrterminal.L,
				Writer:         out,
				HalfBlocks:     true,
				BlackChar:      qrterminal.BLACK_BLACK,
				WhiteBlackChar: qrterminal.WHITE_BLACK,
				WhiteChar:      qrterminal.WHITE_WHITE,
				BlackWhiteChar: qrterminal.BLACK_WHITE,
				QuietZone:      2,
			})
			fmt.Fprintf(out, "\nCode refreshes in %s. QR not readable? Press Ctrl+C and run:\n"+
				"  socioterm login whatsapp --phone +<your number>\n", item.Timeout.Round(time.Second))
		case whatsmeow.QRChannelSuccess.Event:
			paired = true
		case whatsmeow.QRChannelEventError:
			return fmt.Errorf("whatsapp: pairing failed: %w", item.Error)
		case whatsmeow.QRChannelTimeout.Event:
			return errors.New("whatsapp: timed out waiting for the phone; run the login again")
		default:
			return fmt.Errorf("whatsapp: pairing failed (%s)", item.Event)
		}
	}
	if !paired {
		if err := ctx.Err(); err != nil {
			return err
		}
		return errors.New("whatsapp: pairing did not finish")
	}

	// WhatsApp now pushes recent chats in several chunks. Collect them until
	// it goes quiet, so the first start already has something to show.
	fmt.Fprintln(out, "Syncing recent chats from your phone (keep WhatsApp open on it)…")
	total, got := 0, 0
	overall := time.After(3 * time.Minute)
	idle := time.NewTimer(90 * time.Second) // first chunk can take a while
	defer idle.Stop()
	for {
		select {
		case n := <-chunks:
			got++
			total += n
			fmt.Fprintf(out, "  received part %d (%d chats so far)\n", got, total)
			idle.Reset(20 * time.Second)
		case <-idle.C:
			return finishLogin(out, got)
		case <-overall:
			return finishLogin(out, got)
		case <-ctx.Done():
			return finishLogin(out, got)
		}
	}
}

func finishLogin(out io.Writer, chunks int) error {
	if chunks == 0 {
		fmt.Fprintln(out, "No chat history arrived yet; it will sync the next time SocioTerm runs.")
	}
	return nil
}

// Logout unlinks the device and deletes the session and the message cache.
// The local files are removed even if WhatsApp can't be reached; the device
// then has to be removed from the phone's "Linked devices" list by hand.
func Logout(ctx context.Context, cfg Config) error {
	var remoteErr error
	if cfg.HasSession() {
		container, dev, err := openDevice(ctx, cfg)
		if err != nil {
			return err
		}
		if dev.ID != nil {
			remoteErr = logoutRemote(ctx, dev)
		}
		container.Close()
	}
	for _, p := range []string{cfg.SessionPath, cfg.MessagesPath} {
		for _, f := range []string{p, p + "-wal", p + "-shm"} {
			if err := os.Remove(f); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
	}
	if remoteErr != nil {
		return fmt.Errorf("local session deleted, but unlinking failed (%w); remove \"SocioTerm\" under Linked devices on your phone", remoteErr)
	}
	return nil
}

// logoutRemote connects briefly and tells WhatsApp to unlink this device.
func logoutRemote(ctx context.Context, dev *store.Device) error {
	client := whatsmeow.NewClient(dev, waLog.Noop)
	connected := make(chan struct{}, 1)
	client.AddEventHandler(func(evt any) {
		if _, ok := evt.(*events.Connected); ok {
			select {
			case connected <- struct{}{}:
			default:
			}
		}
	})
	if err := client.Connect(); err != nil {
		return err
	}
	defer client.Disconnect()
	select {
	case <-connected:
	case <-time.After(30 * time.Second):
		return errors.New("timed out connecting")
	case <-ctx.Done():
		return ctx.Err()
	}
	return client.Logout(ctx)
}
