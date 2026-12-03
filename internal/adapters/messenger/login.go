package messenger

import (
	"context"
	"fmt"

	"github.com/rs/zerolog"
	"go.mau.fi/mautrix-meta/pkg/messagix"
)

// Login checks the cookies against Facebook and saves them. It returns the
// account's display name.
func Login(ctx context.Context, cfg Config, c map[string]string) (string, error) {
	if missing := MissingCookies(c); len(missing) > 0 {
		return "", fmt.Errorf("messenger: missing cookies: %v", missing)
	}
	jar := toMeta(c)
	client := messagix.NewClient(jar, zerolog.Nop(), &messagix.Config{})
	user, _, err := client.LoadMessagesPage(ctx)
	if err != nil {
		return "", loginError(err)
	}
	if user.GetFBID() != jar.GetUserID() {
		return "", fmt.Errorf("messenger: the cookies belong to a different account than the one logged in")
	}
	if err := saveCookies(cfg.CookiesPath, fromMeta(jar)); err != nil {
		return "", err
	}
	return user.GetName(), nil
}
