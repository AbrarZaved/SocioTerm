package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/gotd/td/telegram/auth"
	"github.com/gotd/td/tg"
	"golang.org/x/term"
)

var stdin = bufio.NewReader(os.Stdin)

func ask(label string) (string, error) {
	fmt.Print(label)
	line, err := stdin.ReadString('\n')
	if err != nil && line == "" {
		return "", err
	}
	return strings.TrimSpace(line), nil
}

// askSecret reads a line without echoing it.
func askSecret(label string) (string, error) {
	fmt.Print(label)
	fd := int(os.Stdin.Fd())
	if !term.IsTerminal(fd) {
		return ask("")
	}
	b, err := term.ReadPassword(fd)
	fmt.Println()
	return strings.TrimSpace(string(b)), err
}

// termAuth asks for Telegram login details in the terminal.
type termAuth struct{ phone string }

func (t termAuth) Phone(context.Context) (string, error) {
	if t.phone != "" {
		return t.phone, nil
	}
	return ask("Phone number (international format, e.g. +8801XXXXXXXXX): ")
}

func (termAuth) Code(_ context.Context, sent *tg.AuthSentCode) (string, error) {
	where := "your Telegram app"
	if t, ok := sent.Type.(*tg.AuthSentCodeTypeSMS); ok && t != nil {
		where = "SMS"
	}
	return ask(fmt.Sprintf("Login code (sent to %s): ", where))
}

func (termAuth) Password(context.Context) (string, error) {
	return askSecret("Two-step verification password: ")
}

func (termAuth) AcceptTermsOfService(context.Context, tg.HelpTermsOfService) error {
	return errors.New("this number has no Telegram account: sign up in the official app first")
}

func (termAuth) SignUp(context.Context) (auth.UserInfo, error) {
	return auth.UserInfo{}, errors.New("this number has no Telegram account: sign up in the official app first")
}
