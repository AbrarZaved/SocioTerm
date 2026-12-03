# SocioTerm

**All your chats in one terminal.** Read and reply to Telegram, WhatsApp and Facebook Messenger from a single fast, keyboard-driven window.

[![CI](https://github.com/AbrarZaved/SocioTerm/actions/workflows/ci.yml/badge.svg)](https://github.com/AbrarZaved/SocioTerm/actions/workflows/ci.yml)
[![License: MIT](https://img.shields.io/badge/license-MIT-blue.svg)](LICENSE)
![Go](https://img.shields.io/badge/go-1.27+-00ADD8?logo=go&logoColor=white)

```
 Chats  ↑↓ enter              │ WA Dev Team
 WA Dev Team                  │── Thu, 3 Dec 2026 ──
 TG Alice (2)                 │13:02 Rahim: Deploy is green ✅
 FB Climbing crew             │13:03 You: Nice, thanks
 WA Mom                       │13:04 Rahim: Can someone review PR 42?
 TG Saved Messages            │14:02 You: On it
                              │
                              │───────────────────────────────────────────
                              │> Type a message…
 TG ● online  WA ● online  FB ● online  tab switch · ctrl+r reload · ctrl+c quit
```

## Features

- **One inbox** for every connected account, sorted by latest message, with unread counts
- **Live**: new messages appear instantly; reply without leaving the terminal
- **Real logins, no browser automation**: Telegram's official client API, WhatsApp's linked-device protocol and Messenger's own web protocol
- **Encrypted Messenger chats** work too (marked 🔒)
- **Single binary**, no runtime dependencies, no C compiler needed (pure-Go SQLite)
- Works on **Windows, macOS and Linux**
- **Tabs** for All · People · Groups · Channels, and a filter to show one app at a time
- **Desktop notifications** for messages from people (groups and channels stay quiet), bundled when many arrive at once
- **Demo mode** (`--mock`) to try it without any account

## Platforms

| Platform  | Status         | How it connects |
|-----------|----------------|-----------------|
| Telegram  | ✅ Working     | Official MTProto client API via [gotd/td](https://github.com/gotd/td). Phone number + code login. |
| WhatsApp  | ✅ Working     | Linked device (like WhatsApp Web) via [whatsmeow](https://github.com/tulir/whatsmeow). QR or pairing-code login. *Unofficial.* |
| Messenger | ✅ Working     | Your facebook.com session cookies, via [mautrix-meta](https://github.com/mautrix/meta)'s messagix. Regular and end-to-end encrypted chats. *Unofficial.* |

## Install

Requires [Go 1.27+](https://go.dev/dl/). Build from source:

```sh
git clone https://github.com/AbrarZaved/SocioTerm.git
cd SocioTerm
go build -o bin/socioterm ./cmd/socioterm      # bin\socioterm.exe on Windows
```

Then put `bin/` on your `PATH`, or run `bin/socioterm` directly.

> `go install …@latest` doesn't work: the Messenger library needs a patched HTTP client, which Go only allows through a `replace` in `go.mod`, and `go install` refuses modules that have one.

## Quick start

Try the interface with fake chats:

```sh
socioterm --mock
```

### Connect Telegram

1. Get a free API ID: sign in at <https://my.telegram.org> → **API development tools** → create an app.
2. Log in. SocioTerm asks for the `api_id`, `api_hash`, your phone number, the code Telegram sends, and your two-step password if you have one:

   ```sh
   socioterm login telegram
   ```

### Connect WhatsApp

```sh
socioterm login whatsapp
```

Scan the QR code with your phone: **WhatsApp → Settings → Linked devices → Link a device**.
If the QR code doesn't scan in your terminal, link with a code instead:

```sh
socioterm login whatsapp --phone +15551234567
```

Keep WhatsApp open on the phone for a minute after linking while your recent chats sync.

### Connect Messenger

Facebook has no login for third-party apps, so SocioTerm borrows the session of a facebook.com login in your browser:

1. Open a **private / incognito window** and log in to <https://www.facebook.com>.
   (Using a separate login means your everyday browsing can't end SocioTerm's session, and vice versa.)
2. Press **F12** → **Application** tab (Firefox: **Storage**) → **Cookies** → `https://www.facebook.com`.
3. Run the login and paste the values of `c_user`, `xs` and `datr` when asked:

   ```sh
   socioterm login messenger
   ```

   You can also paste a whole `Cookie:` header or the JSON from a cookie-export extension.
4. **Close the private window without logging out.** Logging out there would end SocioTerm's session too.

You don't need to keep Facebook open in a browser afterwards: SocioTerm keeps its own copy of the session and talks to Facebook directly. The session ends only if it is logged out — from that browser, from Facebook's **Settings → Where you're logged in**, by changing your password, or by Facebook itself. SocioTerm then says so; run `socioterm login messenger` again.

The first start registers SocioTerm as a device for your encrypted chats; that takes a few seconds.

### Chat

```sh
socioterm            # opens every connected account
socioterm status     # shows what is connected
socioterm --no-notify  # no desktop notifications
socioterm logout telegram|whatsapp|messenger
```

## Keys

| Key | Action |
|-----|--------|
| `↑` `↓` / `j` `k` | Move in the chat list |
| `Enter` | Open chat / send message |
| `←` `→` / `h` `l`, `1`–`4` | Switch tab: All · People · Groups · Channels |
| `a` | Show one app only; press again for the next app, then all |
| `Tab`, `Esc` | Switch between chat list and message box |
| `PgUp` `PgDn` | Scroll messages |
| `Ctrl+R` | Reload chats |
| `Ctrl+C` | Quit |

## Your data

Everything stays on your computer. There is no SocioTerm server.

| What | Where |
|------|-------|
| Settings (Telegram API ID) | `config.json` in the data folder |
| Login sessions | `sessions/` in the data folder |
| WhatsApp message cache | `whatsapp-messages.db` in the data folder |
| Messenger message cache | `messenger-messages.db` in the data folder |

The data folder is `%AppData%\SocioTerm` on Windows and `~/.config/SocioTerm` on Linux (`~/Library/Application Support/SocioTerm` on macOS). Change it with `--home DIR` or `SOCIOTERM_HOME`.
`TG_API_ID` / `TG_API_HASH` environment variables override `config.json`.

> **Session files give full access to your accounts.** Keep the data folder private, never commit it, and use `socioterm logout …` on machines you don't own.

## How it works

```
                ┌───────────────────────── TUI (Bubble Tea) ─────────────────────────┐
                │              chat list · conversation · input · status             │
                └──────────────────────────────────┬─────────────────────────────────┘
                                                   │ events / commands
                                        ┌──────────┴──────────┐
                                        │    core.Hub         │  merges all platforms
                                        └──┬───────┬───────┬──┘
                              ┌────────────┘       │       └────────────┐
                       Telegram adapter     WhatsApp adapter     Messenger adapter
                       (gotd, MTProto)      (whatsmeow + SQLite)   (messagix + whatsmeow)
```

Every platform implements one small interface, `core.Adapter` (`Start`, `Chats`, `History`, `Send`). The UI only ever talks to the hub, so adding a platform doesn't touch the interface code.

```
cmd/socioterm/       CLI: UI, login, logout, status
internal/core/       message model, Adapter interface, Hub
internal/adapters/   telegram, whatsapp, messenger, mock (one package per platform)
internal/msgstore/   local SQLite chat and message cache
internal/tui/        terminal interface
internal/config/     settings and data folder
```

## Limitations

- Text only for now: photos, files and voice notes show as `[photo]`, `[file]`, `[voice message]` and can't be sent yet.
- Opening a chat clears its unread count in SocioTerm only; read receipts aren't sent yet.
- WhatsApp: only the recent history your phone shares at link time is available; edits, deletions and reactions aren't shown yet.
- Telegram: messages that arrived while SocioTerm was closed show up in the chat's history, not as new notifications.
- Messenger: encrypted (🔒) chats only show messages from the time SocioTerm was linked; older ones stay on your other devices. Facebook may end the session if it looks unusual; log in again when that happens.

## Roadmap

- [x] Telegram
- [x] WhatsApp
- [x] Facebook Messenger
- [ ] Instagram DMs
- [ ] Read receipts and typing indicators
- [ ] Send photos and files
- [ ] Search across all chats
- [x] Desktop notifications
- [ ] Mute individual chats

## Contributing

Issues and pull requests are welcome. See [CONTRIBUTING.md](CONTRIBUTING.md).

## Disclaimer

SocioTerm is an independent project and is not affiliated with, endorsed by, or connected to Telegram, WhatsApp or Meta. WhatsApp and Messenger support uses unofficial protocols; those services may restrict accounts that use unofficial clients. Use it for your own accounts, at your own risk, and never for spam or automated messaging.

## License

[MIT](LICENSE)
