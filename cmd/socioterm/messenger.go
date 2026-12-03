package main

import (
	"context"
	"fmt"
	"path/filepath"

	"github.com/AbrarZaved/SocioTerm/internal/adapters/messenger"
	"github.com/AbrarZaved/SocioTerm/internal/config"
)

func messengerConfig(cfg config.Config) messenger.Config {
	return messenger.Config{
		CookiesPath:  cfg.SessionPath("messenger"),
		E2EEPath:     cfg.SessionPath("messenger-e2ee"),
		MessagesPath: filepath.Join(cfg.Dir, "messenger-messages.db"),
	}
}

const messengerHelp = `Messenger has no login for third-party apps, so SocioTerm uses the session
cookies of a facebook.com login in your browser.

Note: this is not an official API. Meta may restrict accounts that use
unofficial clients. The cookies give full access to your Facebook account;
SocioTerm stores them only on this computer.

Tip: log in to facebook.com in a private (incognito) window, copy the cookies
from there, then close that window WITHOUT logging out. SocioTerm then has a
session of its own that your normal browsing won't disturb.

How to copy them in Chrome:
  1. Open https://www.facebook.com (logged in) and press F12
  2. Application tab -> Storage -> Cookies -> https://www.facebook.com
  3. Find c_user, xs and datr and copy each Value

`

func loginMessenger(ctx context.Context, cfg config.Config) error {
	fmt.Print(messengerHelp)

	pasted, err := askSecret("Paste a Cookie header or exported cookie JSON, or press Enter to\nenter c_user, xs and datr one by one (input is hidden): ")
	if err != nil {
		return err
	}
	var cookies map[string]string
	if pasted != "" {
		cookies, err = messenger.ParseCookies(pasted)
		if err != nil {
			return fmt.Errorf("messenger: %w", err)
		}
	} else {
		cookies = map[string]string{}
		for _, c := range []struct {
			name   string
			secret bool
		}{{"c_user", false}, {"xs", true}, {"datr", true}} {
			ask := ask
			if c.secret {
				ask = askSecret
			}
			v, err := ask(c.name + ": ")
			if err != nil {
				return err
			}
			cookies[c.name] = v
		}
		if missing := messenger.MissingCookies(cookies); len(missing) > 0 {
			return fmt.Errorf("messenger: missing %v", missing)
		}
	}

	fmt.Println("Checking the session with Facebook…")
	name, err := messenger.Login(ctx, messengerConfig(cfg), cookies)
	if err != nil {
		return err
	}
	fmt.Printf("Logged in to Messenger as %s. Run socioterm to start chatting.\n", name)
	fmt.Println("The first start also sets up encrypted chats, which can take a few seconds.")
	return nil
}

func logoutMessenger(cfg config.Config) error {
	mc := messengerConfig(cfg)
	if !mc.HasSession() {
		fmt.Println("Not logged in to Messenger.")
		return nil
	}
	if err := messenger.Logout(mc); err != nil {
		return fmt.Errorf("messenger logout: %w", err)
	}
	fmt.Println("Deleted the Messenger session and message cache from this computer.")
	fmt.Println("The Facebook login itself is still active in the browser it came from;")
	fmt.Println("end it there, or under Facebook Settings -> Where you're logged in.")
	return nil
}
