package main

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"html"
	"regexp"
	"strings"
	"time"
)

// Incoming messages: the listener's relay stores each one it prints for the agent, so the web console can list them
// and alert about them even when the agent only reports a message, or its session is gone. Unlike drafts they need no
// agent. Rows older than messageKeepFor are deleted.
const (
	messageDM        = "dm"
	messageMention   = "mention"
	messageBroadcast = "broadcast" // @channel / @here / @everyone

	messageKeepFor = 14 * 24 * time.Hour
	messageListMax = 200
)

// A message's alert state. Undecided ones are settled by the web server's alert loop (see alerts.go).
const (
	alertUndecided = ""
	alertOn        = "on"    // in the alert window until it is dismissed or the message is read
	alertDone      = "done"  // shown
	alertQuiet     = "quiet" // the settings said no
)

type Message struct {
	ID          int64  `json:"id"`
	Kind        string `json:"kind"`
	Channel     string `json:"channel"`
	User        string `json:"user"`
	TS          string `json:"ts"`
	ThreadTS    string `json:"thread_ts"`
	Text        string `json:"text"`
	ReceivedAt  string `json:"received_at"` // UTC, autoSendLayout
	Read        bool   `json:"read"`
	UserName    string `json:"user_name"`
	ChannelName string `json:"channel_name"`
	alert       string
}

func ensureMessageSchema(db *sql.DB) error {
	if _, err := db.Exec(`
CREATE TABLE IF NOT EXISTS messages (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    kind        TEXT NOT NULL,
    channel     TEXT NOT NULL,
    user_id     TEXT NOT NULL DEFAULT '',
    ts          TEXT NOT NULL,
    thread_ts   TEXT NOT NULL DEFAULT '',
    text        TEXT NOT NULL DEFAULT '',
    received_at TEXT NOT NULL,
    read_at     TEXT NOT NULL DEFAULT '',
    alert       TEXT NOT NULL DEFAULT '',
    UNIQUE(channel, ts)
);
CREATE TABLE IF NOT EXISTS user_names (
    id         TEXT PRIMARY KEY,
    name       TEXT NOT NULL,
    updated_at TEXT NOT NULL
);
`); err != nil {
		return fmt.Errorf("create messages: %w", err)
	}
	return nil
}

// listenEvent is a message line listen.sh prints: kind is REPLY_OK, ALL_REPORT_ONLY or _self (the user's own).
type listenEvent struct {
	Kind string `json:"kind"`
	selfMessage
}

func (e listenEvent) messageKind() string {
	switch {
	case e.Kind == "ALL_REPORT_ONLY":
		return messageBroadcast
	case e.Kind != "REPLY_OK":
		return ""
	case strings.HasPrefix(e.Channel, "D"):
		return messageDM
	}
	return messageMention
}

// RecordListenLine stores the message in one listener line. The user's own message marks what it answers as read
// instead. Lines that are no message are ignored.
func (s *Store) RecordListenLine(line string, now time.Time) error {
	var e listenEvent
	if err := json.Unmarshal([]byte(line), &e); err != nil {
		return fmt.Errorf("unreadable listener line: %w", err)
	}
	if e.Channel == "" || e.TS == "" {
		return nil
	}
	thread := ""
	if e.ThreadTS != nil {
		thread = *e.ThreadTS
	}
	if e.Kind == "_self" {
		return s.markAnswered(e.Channel, thread, e.TS, now)
	}
	kind := e.messageKind()
	// Without an author it is no new message: Slack reports edits, deletions and link previews in a DM that way.
	if kind == "" || e.User == "" {
		return nil
	}
	if _, err := s.db.Exec(`
		INSERT OR IGNORE INTO messages(kind, channel, user_id, ts, thread_ts, text, received_at) VALUES(?, ?, ?, ?, ?, ?, ?)
	`, kind, e.Channel, e.User, e.TS, thread, e.Text, now.UTC().Format(autoSendLayout)); err != nil {
		return err
	}
	return s.PruneMessages(now)
}

// PruneMessages deletes the messages older than messageKeepFor.
func (s *Store) PruneMessages(now time.Time) error {
	_, err := s.db.Exec(`DELETE FROM messages WHERE received_at < ?`, now.Add(-messageKeepFor).UTC().Format(autoSendLayout))
	return err
}

// markAnswered marks the messages before ts as read in the place the user just posted: the same thread (its first
// message included), or the top level of the same conversation.
func (s *Store) markAnswered(channel, thread, ts string, now time.Time) error {
	_, err := s.db.Exec(`
		UPDATE messages SET read_at = ? WHERE channel = ? AND read_at = '' AND ts <= ?
		  AND ((? = '' AND thread_ts = '') OR (? <> '' AND (thread_ts = ? OR ts = ?)))
	`, now.UTC().Format(autoSendLayout), channel, ts, thread, thread, thread, thread)
	return err
}

const messageColumns = `m.id, m.kind, m.channel, m.user_id, m.ts, m.thread_ts, m.text, m.received_at, m.read_at <> '', m.alert,
	COALESCE((SELECT name FROM user_names WHERE id = m.user_id), ''),
	COALESCE((SELECT name FROM channel_names WHERE id = m.channel), '')`

func (s *Store) queryMessages(rest string, args ...any) ([]Message, error) {
	rows, err := s.db.Query(`SELECT `+messageColumns+` FROM messages m `+rest, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Message{}
	for rows.Next() {
		var m Message
		if err := rows.Scan(&m.ID, &m.Kind, &m.Channel, &m.User, &m.TS, &m.ThreadTS, &m.Text, &m.ReceivedAt, &m.Read, &m.alert,
			&m.UserName, &m.ChannelName); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// ListMessages returns the newest messages first: messageListMax of them, plus every older one that is still unread, so
// the list never lacks a message the unread count holds.
func (s *Store) ListMessages() ([]Message, error) {
	return s.queryMessages(`WHERE m.read_at = '' OR m.id IN (SELECT id FROM messages ORDER BY ts DESC, id DESC LIMIT ?)
		ORDER BY m.ts DESC, m.id DESC`, messageListMax)
}

func (s *Store) UnreadMessages() (int, error) {
	var n int
	err := s.db.QueryRow(`SELECT COUNT(*) FROM messages WHERE read_at = ''`).Scan(&n)
	return n, err
}

// unreadWithAlert lists the unread messages in one alert state, oldest first.
func (s *Store) unreadWithAlert(state string) ([]Message, error) {
	return s.queryMessages(`WHERE m.read_at = '' AND m.alert = ? ORDER BY m.ts, m.id`, state)
}

func (s *Store) updateMessages(set string, value any, ids []int64) error {
	if len(ids) == 0 {
		return nil
	}
	args := []any{value}
	for _, id := range ids {
		args = append(args, id)
	}
	_, err := s.db.Exec(`UPDATE messages SET `+set+` WHERE id IN (?`+strings.Repeat(", ?", len(ids)-1)+`)`, args...)
	return err
}

func (s *Store) setMessageAlert(state string, ids ...int64) error {
	return s.updateMessages(`alert = ?`, state, ids)
}

// SetMessagesRead marks messages read or unread. An unread one never alerts again: the user has seen it.
func (s *Store) SetMessagesRead(read bool, ids ...int64) error {
	at := ""
	if read {
		at = time.Now().UTC().Format(autoSendLayout)
	} else if err := s.setMessageAlert(alertDone, ids...); err != nil {
		return err
	}
	return s.updateMessages(`read_at = ?`, at, ids)
}

// UserNames is the cache of names looked up for message authors and mentions: user ID → name.
func (s *Store) UserNames() (map[string]string, error) {
	rows, err := s.db.Query(`SELECT id, name FROM user_names`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	names := map[string]string{}
	for rows.Next() {
		var id, name string
		if err := rows.Scan(&id, &name); err != nil {
			return nil, err
		}
		names[id] = name
	}
	return names, rows.Err()
}

func (s *Store) SetUserName(id, name string) error {
	_, err := s.db.Exec(`
		INSERT INTO user_names(id, name, updated_at) VALUES(?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET name = excluded.name, updated_at = excluded.updated_at
	`, id, name, nowTimestamp())
	return err
}

type slackUser struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	DisplayName string `json:"display_name"`
	RealName    string `json:"real_name"`
}

func (u slackUser) label() string {
	return fallback(u.DisplayName, fallback(u.RealName, fallback(u.Name, u.ID)))
}

func lookupUserName(id string) (string, error) {
	var u slackUser
	if err := runSlackctlJSON(&u, "user", "get", id); err != nil {
		return "", err
	}
	return u.label(), nil
}

var (
	reSlackMarkup = regexp.MustCompile(`<([^<>]+)>`)
	reMentionedID = regexp.MustCompile(`<@([UW][A-Z0-9]+)`)
)

// plainText is a message as people read it in Slack: mentions, channels and links resolved, escapes undone.
func plainText(text string, users map[string]string) string {
	text = reSlackMarkup.ReplaceAllStringFunc(text, func(m string) string {
		target, label, _ := strings.Cut(m[1:len(m)-1], "|")
		switch {
		case strings.HasPrefix(target, "@"):
			return "@" + fallback(label, fallback(users[target[1:]], target[1:]))
		case strings.HasPrefix(target, "#"):
			return "#" + fallback(label, target[1:])
		case strings.HasPrefix(target, "!subteam^"):
			return fallback(label, "@"+strings.TrimPrefix(target, "!subteam^"))
		case strings.HasPrefix(target, "!"):
			return fallback(label, "@"+target[1:])
		case label == "" || strings.HasSuffix(target, label):
			return strings.TrimPrefix(target, "mailto:")
		}
		return label + " (" + target + ")"
	})
	return emojize(html.UnescapeString(text))
}
