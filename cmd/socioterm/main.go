// SocioTerm: read and reply to your messaging apps from the terminal.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/rs/zerolog"
	zlog "github.com/rs/zerolog/log"

	"github.com/AbrarZaved/SocioTerm/internal/adapters/messenger"
	"github.com/AbrarZaved/SocioTerm/internal/adapters/mock"
	"github.com/AbrarZaved/SocioTerm/internal/adapters/telegram"
	"github.com/AbrarZaved/SocioTerm/internal/adapters/whatsapp"
	"github.com/AbrarZaved/SocioTerm/internal/config"
	"github.com/AbrarZaved/SocioTerm/internal/core"
	"github.com/AbrarZaved/SocioTerm/internal/notify"
	"github.com/AbrarZaved/SocioTerm/internal/tui"
)

const usage = `SocioTerm - your chats, in the terminal

Usage:
  socioterm [--mock] [--no-notify]         open the chat UI (--mock adds a demo platform,
                                           --no-notify turns off desktop notifications)
  socioterm login telegram                 log in to Telegram with your phone number
  socioterm login whatsapp [--phone +N]    link WhatsApp by QR code (or pairing code with --phone)
  socioterm login messenger                connect Messenger with your facebook.com cookies
  socioterm logout <platform>              log out and delete the saved session
  socioterm status                         show which platforms are set up

Global flags:
  --home DIR   data folder (default: %s)
`

func main() {
	// Some libraries log to the global loggers no matter what logger they
	// are given; anything they print would garble the full-screen UI.
	zlog.Logger = zerolog.Nop()
	log.SetOutput(io.Discard)

	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	def, _ := config.DefaultDir()
	fs := flag.NewFlagSet("socioterm", flag.ContinueOnError)
	fs.Usage = func() { fmt.Fprintf(os.Stderr, usage, def) }
	home := fs.String("home", "", "data folder")
	useMock := fs.Bool("mock", false, "add a demo platform")
	noNotify := fs.Bool("no-notify", false, "no desktop notifications")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}

	cfg, err := config.Load(*home)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	rest := fs.Args()
	if len(rest) == 0 {
		return runUI(ctx, cfg, *useMock, !*noNotify)
	}
	switch rest[0] {
	case "login", "logout":
		if len(rest) < 2 {
			return fmt.Errorf("usage: socioterm %s <telegram|whatsapp|messenger>", rest[0])
		}
		if err := cfg.EnsureSessionDir(); err != nil {
			return err
		}
		login := rest[0] == "login"
		switch strings.ToLower(rest[1]) {
		case "telegram", "tg":
			if login {
				return loginTelegram(ctx, cfg)
			}
			return logoutTelegram(ctx, cfg)
		case "whatsapp", "wa":
			if login {
				lf := flag.NewFlagSet("login whatsapp", flag.ContinueOnError)
				phone := lf.String("phone", "", "link with a pairing code sent to this number instead of a QR code")
				if err := lf.Parse(rest[2:]); err != nil {
					return err
				}
				return loginWhatsApp(ctx, cfg, *phone)
			}
			return logoutWhatsApp(ctx, cfg)
		case "messenger", "facebook", "fb":
			if login {
				return loginMessenger(ctx, cfg)
			}
			return logoutMessenger(cfg)
		}
		return fmt.Errorf("%s is not supported (telegram, whatsapp, messenger)", rest[1])
	case "status":
		return status(cfg)
	case "help":
		fs.Usage()
		return nil
	}
	fs.Usage()
	return fmt.Errorf("unknown command %q", rest[0])
}

func telegramConfig(cfg config.Config) telegram.Config {
	return telegram.Config{
		APIID:       cfg.Telegram.APIID,
		APIHash:     cfg.Telegram.APIHash,
		SessionPath: cfg.SessionPath("telegram"),
	}
}

func runUI(ctx context.Context, cfg config.Config, useMock, notifications bool) error {
	var adapters []core.Adapter
	if tc := telegramConfig(cfg); tc.APIID != 0 && tc.HasSession() {
		adapters = append(adapters, telegram.New(tc))
	}
	if wc := whatsappConfig(cfg); wc.HasSession() {
		adapters = append(adapters, whatsapp.New(wc))
	}
	if mc := messengerConfig(cfg); mc.HasSession() {
		adapters = append(adapters, messenger.New(mc))
	}
	if useMock {
		adapters = append(adapters, mock.New())
	}
	if len(adapters) == 0 {
		return errors.New("no platforms are set up yet.\n" +
			"  Try the demo:        socioterm --mock\n" +
			"  Connect Telegram:    socioterm login telegram\n" +
			"  Connect WhatsApp:    socioterm login whatsapp\n" +
			"  Connect Messenger:   socioterm login messenger")
	}
	var onMessage func(string, core.Message)
	if notifications {
		n := notify.Desktop()
		go n.Run(ctx)
		onMessage = n.Add
	}
	return tui.Run(ctx, core.NewHub(adapters...), onMessage)
}

// ensureTelegramApp asks for the API ID and hash once and saves them.
func ensureTelegramApp(cfg *config.Config) error {
	if cfg.Telegram.APIID != 0 && cfg.Telegram.APIHash != "" {
		return nil
	}
	fmt.Println("SocioTerm needs a Telegram API ID and hash (free, one time):")
	fmt.Println("  1. Open https://my.telegram.org and log in")
	fmt.Println("  2. Go to 'API development tools' and create an app")
	fmt.Println("  3. Copy the 'App api_id' and 'App api_hash' here")
	fmt.Println()
	idText, err := ask("api_id: ")
	if err != nil {
		return err
	}
	id, err := strconv.Atoi(idText)
	if err != nil || id <= 0 {
		return fmt.Errorf("api_id must be a number, got %q", idText)
	}
	hash, err := askSecret("api_hash: ")
	if err != nil {
		return err
	}
	if len(hash) != 32 {
		return errors.New("api_hash should be 32 characters")
	}
	cfg.Telegram.APIID, cfg.Telegram.APIHash = id, hash
	if err := cfg.Save(); err != nil {
		return err
	}
	fmt.Println("Saved to", cfg.Path())
	return nil
}

func loginTelegram(ctx context.Context, cfg config.Config) error {
	if err := ensureTelegramApp(&cfg); err != nil {
		return err
	}
	if err := cfg.EnsureSessionDir(); err != nil {
		return err
	}
	tc := telegramConfig(cfg)
	// An existing, authorized session skips the prompts; otherwise the full
	// flow runs. The saved session is only replaced if the login succeeds.
	self, err := telegram.Login(ctx, tc, termAuth{})
	if err != nil {
		return fmt.Errorf("telegram login: %w", err)
	}
	name := strings.TrimSpace(self.FirstName + " " + self.LastName)
	fmt.Printf("Logged in to Telegram as %s. Run socioterm to start chatting.\n", name)
	return nil
}

func logoutTelegram(ctx context.Context, cfg config.Config) error {
	tc := telegramConfig(cfg)
	if !tc.HasSession() {
		fmt.Println("Not logged in to Telegram.")
		return nil
	}
	if err := telegram.Logout(ctx, tc); err != nil {
		return fmt.Errorf("telegram logout: %w", err)
	}
	fmt.Println("Logged out of Telegram and removed the session.")
	return nil
}

func status(cfg config.Config) error {
	fmt.Println("Data folder:", cfg.Dir)
	tc := telegramConfig(cfg)
	switch {
	case tc.APIID == 0:
		fmt.Println("Telegram:  not set up      (socioterm login telegram)")
	case !tc.HasSession():
		fmt.Println("Telegram:  API key saved, not logged in (socioterm login telegram)")
	default:
		fmt.Println("Telegram:  logged in")
	}
	if whatsappConfig(cfg).HasSession() {
		fmt.Println("WhatsApp:  linked")
	} else {
		fmt.Println("WhatsApp:  not linked      (socioterm login whatsapp)")
	}
	if messengerConfig(cfg).HasSession() {
		fmt.Println("Messenger: logged in")
	} else {
		fmt.Println("Messenger: not logged in  (socioterm login messenger)")
	}
	return nil
}

func whatsappConfig(cfg config.Config) whatsapp.Config {
	return whatsapp.Config{
		SessionPath:  cfg.SessionPath("whatsapp"),
		MessagesPath: filepath.Join(cfg.Dir, "whatsapp-messages.db"),
	}
}

func loginWhatsApp(ctx context.Context, cfg config.Config, phone string) error {
	wc := whatsappConfig(cfg)
	fmt.Println("Note: WhatsApp has no official API for personal accounts. SocioTerm links as a")
	fmt.Println("device like WhatsApp Web does; WhatsApp may restrict accounts using unofficial clients.")
	fmt.Println()
	err := whatsapp.Login(ctx, wc, phone, os.Stdout)
	switch {
	case errors.Is(err, whatsapp.ErrAlreadyLoggedIn):
		fmt.Println("Already linked to WhatsApp. To switch accounts run: socioterm logout whatsapp")
		return nil
	case err != nil:
		// Don't leave a half-linked device behind.
		_ = whatsapp.Logout(context.Background(), wc)
		return err
	}
	fmt.Println("WhatsApp is linked. Run socioterm to start chatting.")
	return nil
}

func logoutWhatsApp(ctx context.Context, cfg config.Config) error {
	wc := whatsappConfig(cfg)
	if !wc.HasSession() {
		fmt.Println("Not linked to WhatsApp.")
		return nil
	}
	if err := whatsapp.Logout(ctx, wc); err != nil {
		return fmt.Errorf("whatsapp logout: %w", err)
	}
	fmt.Println("Unlinked WhatsApp and deleted the session and message cache.")
	return nil
}
