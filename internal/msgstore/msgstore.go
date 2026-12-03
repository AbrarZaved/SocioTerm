// Package msgstore keeps chats and messages on disk for platforms that have
// no API to fetch the chat list or old messages on demand (WhatsApp), or
// only part of it (Messenger's encrypted chats).
package msgstore

import (
	"context"
	"database/sql"
	"path/filepath"
	"time"

	_ "modernc.org/sqlite" // pure-Go SQLite driver, registered as "sqlite"

	"github.com/AbrarZaved/SocioTerm/internal/core"
)

// Store is one platform's chat and message cache.
type Store struct {
	db       *sql.DB
	platform core.Platform
}

// ChatRow is one chat as stored.
type ChatRow struct {
	ID       string
	Name     string
	Kind     string // platform-specific, e.g. "e2ee"
	LastTime time.Time
	LastText string
	Unread   int
}

const schema = `
CREATE TABLE IF NOT EXISTS chats (
	jid       TEXT PRIMARY KEY,
	name      TEXT NOT NULL DEFAULT '',
	last_ts   INTEGER NOT NULL DEFAULT 0,
	last_text TEXT NOT NULL DEFAULT '',
	unread    INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE IF NOT EXISTS messages (
	chat    TEXT NOT NULL,
	id      TEXT NOT NULL,
	sender  TEXT NOT NULL,
	text    TEXT NOT NULL,
	ts      INTEGER NOT NULL,
	from_me INTEGER NOT NULL,
	PRIMARY KEY (chat, id)
);
CREATE INDEX IF NOT EXISTS messages_chat_ts ON messages (chat, ts);
`

// migrations run in order; each must be safe to run on an up-to-date db.
var migrations = []string{
	`ALTER TABLE chats ADD COLUMN kind TEXT NOT NULL DEFAULT ''`,
}

// DSN builds a modernc SQLite connection string with busy_timeout and the
// given extra pragmas, e.g. "foreign_keys(1)".
func DSN(path string, pragmas ...string) string {
	dsn := "file:" + filepath.ToSlash(path) + "?_pragma=busy_timeout(10000)"
	for _, p := range pragmas {
		dsn += "&_pragma=" + p
	}
	return dsn
}

// Open opens (or creates) the database at path for one platform.
func Open(path string, platform core.Platform) (*Store, error) {
	db, err := sql.Open("sqlite", DSN(path, "journal_mode(WAL)"))
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(schema); err != nil {
		db.Close()
		return nil, err
	}
	for _, m := range migrations {
		// "duplicate column" means the migration already ran.
		_, _ = db.Exec(m)
	}
	return &Store{db: db, platform: platform}, nil
}

func (s *Store) Close() error { return s.db.Close() }

// SetChat creates or updates a chat. An empty name keeps the current one;
// unread < 0 keeps the current unread count.
func (s *Store) SetChat(ctx context.Context, id, name string, unread int) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO chats (jid, name, unread) VALUES (?, ?, max(?, 0))
		ON CONFLICT (jid) DO UPDATE SET
			name   = CASE WHEN excluded.name <> '' THEN excluded.name ELSE chats.name END,
			unread = CASE WHEN ? >= 0 THEN excluded.unread ELSE chats.unread END`,
		id, name, unread, unread)
	return err
}

// SetKind records a platform-specific chat kind (e.g. "e2ee").
func (s *Store) SetKind(ctx context.Context, id, kind string) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO chats (jid, kind) VALUES (?, ?)
		ON CONFLICT (jid) DO UPDATE SET kind = excluded.kind`, id, kind)
	return err
}

// Kind returns a chat's kind, or "".
func (s *Store) Kind(ctx context.Context, id string) string {
	var kind string
	_ = s.db.QueryRowContext(ctx, `SELECT kind FROM chats WHERE jid = ?`, id).Scan(&kind)
	return kind
}

// SetPreview sets a chat's last-activity text and time if it is newer than
// what is stored. It lets a chat show up before any message is stored.
func (s *Store) SetPreview(ctx context.Context, id, text string, at time.Time) error {
	ts := at.UnixMilli()
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO chats (jid, last_ts, last_text) VALUES (?, ?, ?)
		ON CONFLICT (jid) DO UPDATE SET last_ts = excluded.last_ts, last_text = excluded.last_text
		WHERE excluded.last_ts >= chats.last_ts`, id, ts, text)
	return err
}

// AddMessage stores a message and updates its chat's preview. It reports
// false if the message was already stored. countUnread bumps the chat's
// unread counter for new messages.
func (s *Store) AddMessage(ctx context.Context, m core.Message, countUnread bool) (bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()

	ts := m.Time.UnixMilli()
	res, err := tx.ExecContext(ctx,
		`INSERT OR IGNORE INTO messages (chat, id, sender, text, ts, from_me) VALUES (?, ?, ?, ?, ?, ?)`,
		m.Chat.ID, m.ID, m.Sender, m.Text, ts, m.Outgoing)
	if err != nil {
		return false, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return false, nil
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO chats (jid) VALUES (?) ON CONFLICT (jid) DO NOTHING`, m.Chat.ID); err != nil {
		return false, err
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE chats SET last_ts = ?, last_text = ? WHERE jid = ? AND last_ts <= ?`,
		ts, m.Text, m.Chat.ID, ts); err != nil {
		return false, err
	}
	if countUnread {
		if _, err := tx.ExecContext(ctx, `UPDATE chats SET unread = unread + 1 WHERE jid = ?`, m.Chat.ID); err != nil {
			return false, err
		}
	}
	return true, tx.Commit()
}

// Chats returns chats with some activity, newest first.
func (s *Store) Chats(ctx context.Context, limit int) ([]ChatRow, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT jid, name, kind, last_ts, last_text, unread FROM chats
		WHERE last_ts > 0 ORDER BY last_ts DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ChatRow
	for rows.Next() {
		var r ChatRow
		var ts int64
		if err := rows.Scan(&r.ID, &r.Name, &r.Kind, &ts, &r.LastText, &r.Unread); err != nil {
			return nil, err
		}
		r.LastTime = time.UnixMilli(ts)
		out = append(out, r)
	}
	return out, rows.Err()
}

// ChatName returns the stored name of a chat, or "".
func (s *Store) ChatName(ctx context.Context, id string) string {
	var name string
	_ = s.db.QueryRowContext(ctx, `SELECT name FROM chats WHERE jid = ?`, id).Scan(&name)
	return name
}

// Count returns how many messages a chat has stored.
func (s *Store) Count(ctx context.Context, id string) int {
	var n int
	_ = s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM messages WHERE chat = ?`, id).Scan(&n)
	return n
}

// Messages returns the latest messages of a chat, oldest first.
func (s *Store) Messages(ctx context.Context, id string, limit int) ([]core.Message, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, sender, text, ts, from_me FROM messages
		WHERE chat = ? ORDER BY ts DESC, rowid DESC LIMIT ?`, id, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []core.Message
	for rows.Next() {
		m := core.Message{Chat: core.ChatRef{Platform: s.platform, ID: id}}
		var ts int64
		if err := rows.Scan(&m.ID, &m.Sender, &m.Text, &ts, &m.Outgoing); err != nil {
			return nil, err
		}
		m.Time = time.UnixMilli(ts)
		out = append(out, m)
	}
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out, rows.Err()
}

// MarkRead clears a chat's unread counter.
func (s *Store) MarkRead(ctx context.Context, id string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE chats SET unread = 0 WHERE jid = ?`, id)
	return err
}
