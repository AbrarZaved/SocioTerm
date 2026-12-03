// Package config loads SocioTerm's settings and locates its data folder.
package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
)

// Config is read from <data dir>/config.json. Environment variables override
// the file: TG_API_ID, TG_API_HASH.
type Config struct {
	Telegram struct {
		APIID   int    `json:"api_id"`
		APIHash string `json:"api_hash"`
	} `json:"telegram"`

	// Dir is the data folder (sessions, config). Not stored in the file.
	Dir string `json:"-"`
}

// DefaultDir is %AppData%\SocioTerm on Windows, ~/.config/socioterm elsewhere,
// unless SOCIOTERM_HOME is set.
func DefaultDir() (string, error) {
	if d := os.Getenv("SOCIOTERM_HOME"); d != "" {
		return d, nil
	}
	base, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(base, "SocioTerm"), nil
}

// Load reads the config from dir (DefaultDir when empty) and creates the
// folder if needed. A missing config.json is not an error.
func Load(dir string) (Config, error) {
	var c Config
	if dir == "" {
		d, err := DefaultDir()
		if err != nil {
			return c, err
		}
		dir = d
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return c, err
	}
	c.Dir = dir

	b, err := os.ReadFile(c.Path())
	switch {
	case err == nil:
		if err := json.Unmarshal(b, &c); err != nil {
			return c, fmt.Errorf("%s: %w", c.Path(), err)
		}
	case !errors.Is(err, os.ErrNotExist):
		return c, err
	}

	if v := os.Getenv("TG_API_ID"); v != "" {
		id, err := strconv.Atoi(v)
		if err != nil {
			return c, fmt.Errorf("TG_API_ID: %w", err)
		}
		c.Telegram.APIID = id
	}
	if v := os.Getenv("TG_API_HASH"); v != "" {
		c.Telegram.APIHash = v
	}
	return c, nil
}

// Path is the config file's location.
func (c Config) Path() string { return filepath.Join(c.Dir, "config.json") }

// Save writes the config file, readable only by the current user.
func (c Config) Save() error {
	b, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(c.Path(), append(b, '\n'), 0o600)
}

// SessionPath is where a platform's login session is stored.
func (c Config) SessionPath(platform string) string {
	return filepath.Join(c.Dir, "sessions", platform+".session")
}

// EnsureSessionDir creates the sessions folder.
func (c Config) EnsureSessionDir() error {
	return os.MkdirAll(filepath.Join(c.Dir, "sessions"), 0o700)
}
