package messenger

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"

	"go.mau.fi/mautrix-meta/pkg/messagix/cookies"
	"go.mau.fi/mautrix-meta/pkg/messagix/types"
)

// Required cookies from facebook.com.
var required = []string{"c_user", "xs", "datr"}

// ParseCookies reads Facebook cookies pasted by the user. It accepts:
//
//   - a Cookie header: "datr=…; c_user=…; xs=…" (with or without "Cookie:")
//   - a JSON object: {"c_user": "…", "xs": "…", "datr": "…"}
//   - a JSON array from cookie-export extensions: [{"name": "xs", "value": "…"}, …]
func ParseCookies(input string) (map[string]string, error) {
	// Windows pipes and exported files may start with a byte order mark.
	s := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(input), string(rune(0xFEFF))))
	out := map[string]string{}
	switch {
	case strings.HasPrefix(s, "{"):
		if err := json.Unmarshal([]byte(s), &out); err != nil {
			return nil, fmt.Errorf("not valid cookie JSON: %w", err)
		}
	case strings.HasPrefix(s, "["):
		var list []struct {
			Name  string `json:"name"`
			Value string `json:"value"`
		}
		if err := json.Unmarshal([]byte(s), &list); err != nil {
			return nil, fmt.Errorf("not valid cookie JSON: %w", err)
		}
		for _, c := range list {
			out[c.Name] = c.Value
		}
	default:
		if i := strings.Index(strings.ToLower(s), "cookie:"); i == 0 {
			s = s[len("cookie:"):]
		}
		for _, part := range strings.Split(s, ";") {
			k, v, ok := strings.Cut(strings.TrimSpace(part), "=")
			if ok && k != "" {
				out[strings.TrimSpace(k)] = strings.Trim(strings.TrimSpace(v), `"`)
			}
		}
	}
	for k, v := range out {
		if v == "" {
			delete(out, k)
		}
	}
	if missing := MissingCookies(out); len(missing) > 0 {
		return out, fmt.Errorf("missing cookies: %s", strings.Join(missing, ", "))
	}
	return out, nil
}

// MissingCookies lists required cookies that are absent.
func MissingCookies(c map[string]string) []string {
	var missing []string
	for _, k := range required {
		if c[k] == "" {
			missing = append(missing, k)
		}
	}
	sort.Strings(missing)
	return missing
}

type savedCookies struct {
	Cookies map[string]string `json:"cookies"`
}

func saveCookies(path string, c map[string]string) error {
	b, err := json.MarshalIndent(savedCookies{Cookies: c}, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func loadCookies(path string) (map[string]string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var s savedCookies
	if err := json.Unmarshal(b, &s); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if missing := MissingCookies(s.Cookies); len(missing) > 0 {
		return nil, errors.New("saved Facebook session is incomplete")
	}
	return s.Cookies, nil
}

// toMeta turns plain cookies into the library's cookie jar for facebook.com.
func toMeta(c map[string]string) *cookies.Cookies {
	jar := &cookies.Cookies{Platform: types.Facebook}
	vals := make(map[cookies.MetaCookieName]string, len(c))
	for k, v := range c {
		vals[cookies.MetaCookieName(k)] = v
	}
	jar.UpdateValues(vals)
	return jar
}

// fromMeta copies the jar back, picking up cookies Facebook refreshed.
func fromMeta(jar *cookies.Cookies) map[string]string {
	out := map[string]string{}
	for k, v := range jar.GetAll() {
		out[string(k)] = v
	}
	return out
}
