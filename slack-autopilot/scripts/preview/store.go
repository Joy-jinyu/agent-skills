package main

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

type boxKind int

const (
	boxPending boxKind = iota
	boxSent
	boxSkipped
)

func (b boxKind) statusStr() string {
	switch b {
	case boxSent:
		return "sent"
	case boxSkipped:
		return "skipped"
	default:
		return "pending"
	}
}

func (b boxKind) label() string {
	switch b {
	case boxSent:
		return "Sent"
	case boxSkipped:
		return "Skipped"
	default:
		return "Pending"
	}
}

type DraftMeta struct {
	ID       string `json:"id"`
	To       string `json:"to"`
	Channel  string `json:"channel"`
	ThreadTS string `json:"thread_ts,omitempty"`
	Source   string `json:"source,omitempty"`
	Created  string `json:"created,omitempty"`
}

type Draft struct {
	ID         string    `json:"id"`
	Seq        int       `json:"seq"`
	Topic      string    `json:"topic"`
	Status     string    `json:"status"`
	Context    string    `json:"context,omitempty"`
	Evidence   string    `json:"evidence,omitempty"`
	Body       string    `json:"body"`
	SentTS     string    `json:"sent_ts,omitempty"`
	SentAt     string    `json:"sent_at,omitempty"`
	UpdatedAt  string    `json:"updated_at"`
	LegacyFile string    `json:"legacy_file,omitempty"`
	Meta       DraftMeta `json:"meta"`
}

type boxCounts struct {
	Pending int `json:"pending"`
	Sent    int `json:"sent"`
	Skipped int `json:"skipped"`
}

type Store struct {
	root   string
	dbPath string
	db     *sql.DB
}

func openStore(root string) (*Store, error) {
	if err := os.MkdirAll(root, 0o755); err != nil {
		return nil, fmt.Errorf("create root dir %s: %w", root, err)
	}
	dbPath := filepath.Join(root, "autopilot.db")
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		return nil, fmt.Errorf("open sqlite %s: %w", dbPath, err)
	}
	// Single-connection writer safety + WAL for concurrent CLI/TUI access.
	db.SetMaxOpenConns(1)

	for _, pragma := range []string{
		"PRAGMA journal_mode = WAL",
		"PRAGMA busy_timeout = 5000",
		"PRAGMA synchronous = NORMAL",
		"PRAGMA foreign_keys = ON",
	} {
		if _, err := db.Exec(pragma); err != nil {
			_ = db.Close()
			return nil, fmt.Errorf("%s: %w", pragma, err)
		}
	}

	s := &Store{root: root, dbPath: dbPath, db: db}
	if err := s.initSchema(); err != nil {
		_ = db.Close()
		return nil, err
	}
	return s, nil
}

func (s *Store) Close() error {
	if s.db == nil {
		return nil
	}
	return s.db.Close()
}

func (s *Store) initSchema() error {
	const ddl = `
CREATE TABLE IF NOT EXISTS drafts (
    id          TEXT PRIMARY KEY,
    seq         INTEGER NOT NULL DEFAULT 0,
    topic       TEXT NOT NULL DEFAULT '',
    recipient   TEXT NOT NULL DEFAULT '',
    channel     TEXT NOT NULL DEFAULT '',
    thread_ts   TEXT NOT NULL DEFAULT '',
    source      TEXT NOT NULL DEFAULT '',
    context     TEXT NOT NULL DEFAULT '',
    evidence    TEXT NOT NULL DEFAULT '',
    body        TEXT NOT NULL DEFAULT '',
    status      TEXT NOT NULL DEFAULT 'pending',
    sent_ts     TEXT NOT NULL DEFAULT '',
    sent_at     TEXT NOT NULL DEFAULT '',
    created_at  TEXT NOT NULL DEFAULT '',
    updated_at  TEXT NOT NULL DEFAULT '',
    legacy_file TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_drafts_status_created ON drafts(status, created_at, id);

CREATE TABLE IF NOT EXISTS app_state (
    key   TEXT PRIMARY KEY,
    value TEXT NOT NULL
);
`
	_, err := s.db.Exec(ddl)
	return err
}

func nowTimestamp() string {
	return time.Now().Format("2006-01-02 15:04:05")
}

func nowCreatedMinute() string {
	return time.Now().Format("2006-01-02 15:04")
}

var reTopicSlug = regexp.MustCompile(`[^a-zA-Z0-9\p{Han}_-]+`)

func slugifyTopic(s string) string {
	s = strings.TrimSpace(s)
	s = reTopicSlug.ReplaceAllString(s, "-")
	s = strings.Trim(s, "-")
	if s == "" {
		return "draft"
	}
	return s
}

func topicFromFilename(path string) string {
	base := filepath.Base(path)
	base = strings.TrimSuffix(base, ".md")
	if idx := strings.IndexByte(base, '-'); idx >= 0 {
		base = base[idx+1:]
	}
	if idx := strings.IndexByte(base, '-'); idx >= 0 {
		base = base[idx+1:]
	}
	return base
}

var reSentComment = regexp.MustCompile(`<!--\s*sent_at:\s*([^t]+?)\s+ts:\s*(\S+)\s*-->`)

func parseMarkdownDraft(path string, status string, modTime time.Time, content string) Draft {
	lines := strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n")

	var meta DraftMeta
	inFM := false
	section := ""
	var ctxLines, evLines, bodyLines []string
	var sentAt, sentTS string

	for i, raw := range lines {
		line := strings.TrimSuffix(raw, "\r")
		if i == 0 && line == "---" {
			inFM = true
			continue
		}
		if inFM {
			if line == "---" {
				inFM = false
				continue
			}
			if k, v, ok := strings.Cut(line, ":"); ok {
				val := strings.TrimSpace(v)
				switch k {
				case "id":
					meta.ID = val
				case "to":
					meta.To = val
				case "channel":
					meta.Channel = val
				case "thread_ts":
					meta.ThreadTS = val
				case "source":
					meta.Source = val
				case "created":
					meta.Created = val
				}
			}
			continue
		}

		trimmed := strings.TrimSpace(line)
		if m := reSentComment.FindStringSubmatch(trimmed); len(m) == 3 {
			sentAt = strings.TrimSpace(m[1])
			sentTS = strings.TrimSpace(m[2])
			continue
		}

		switch strings.TrimRight(line, " \t") {
		case "## Context":
			section = "context"
			continue
		case "## Evidence":
			section = "evidence"
			continue
		case "## Draft":
			section = "body"
			continue
		}

		switch section {
		case "context":
			ctxLines = append(ctxLines, line)
		case "evidence":
			evLines = append(evLines, line)
		case "body":
			bodyLines = append(bodyLines, line)
		}
	}

	id := meta.ID
	if id == "" && path != "" {
		id = strings.TrimSuffix(filepath.Base(path), ".md")
		meta.ID = id
	}
	seq := parseSeqFromID(id)
	created := meta.Created
	if created == "" && !modTime.IsZero() {
		created = modTime.Format("2006-01-02 15:04")
		meta.Created = created
	}
	updated := created
	if !modTime.IsZero() {
		updated = modTime.Format("2006-01-02 15:04:05")
	}
	topic := ""
	if path != "" {
		topic = topicFromFilename(path)
	}
	if topic == "" {
		topic = slugifyTopic(id)
	}

	return Draft{
		ID:         id,
		Seq:        seq,
		Topic:      topic,
		Status:     status,
		Context:    trimBlankEdges(ctxLines),
		Evidence:   trimBlankEdges(evLines),
		Body:       trimBlankEdges(bodyLines),
		SentTS:     sentTS,
		SentAt:     sentAt,
		UpdatedAt:  updated,
		LegacyFile: path,
		Meta:       meta,
	}
}

func parseSeqFromID(id string) int {
	parts := strings.SplitN(id, "-", 3)
	if len(parts) < 2 {
		return 0
	}
	var seq int
	if _, err := fmt.Sscanf(parts[1], "%d", &seq); err == nil && seq > 0 {
		return seq
	}
	return 0
}

func trimBlankEdges(lines []string) string {
	start := 0
	for start < len(lines) && strings.TrimSpace(lines[start]) == "" {
		start++
	}
	end := len(lines)
	for end > start && strings.TrimSpace(lines[end-1]) == "" {
		end--
	}
	if start >= end {
		return ""
	}
	return strings.Join(lines[start:end], "\n")
}

func (d Draft) RenderMarkdown() string {
	var b strings.Builder
	b.WriteString("---\n")
	b.WriteString("id: " + d.ID + "\n")
	b.WriteString("to: " + d.Meta.To + "\n")
	b.WriteString("channel: " + d.Meta.Channel + "\n")
	b.WriteString("thread_ts: " + d.Meta.ThreadTS + "\n")
	b.WriteString("source: " + d.Meta.Source + "\n")
	b.WriteString("created: " + d.Meta.Created + "\n")
	b.WriteString("---\n\n")
	b.WriteString("## Context\n\n")
	if strings.TrimSpace(d.Context) != "" {
		b.WriteString(d.Context + "\n\n")
	} else {
		b.WriteString("(none)\n\n")
	}
	b.WriteString("## Evidence\n\n")
	if strings.TrimSpace(d.Evidence) != "" {
		b.WriteString(d.Evidence + "\n\n")
	} else {
		b.WriteString("(none)\n\n")
	}
	b.WriteString("## Draft\n\n")
	if strings.TrimSpace(d.Body) != "" {
		b.WriteString(d.Body + "\n")
	}
	if d.Status == "sent" && d.SentAt != "" {
		b.WriteString(fmt.Sprintf("\n<!-- sent_at: %s ts: %s -->\n", d.SentAt, d.SentTS))
	}
	return b.String()
}

func (s *Store) AddDraft(input Draft) (Draft, error) {
	if strings.TrimSpace(input.Meta.Channel) == "" {
		return Draft{}, errors.New("missing channel")
	}
	if strings.TrimSpace(input.Body) == "" {
		return Draft{}, errors.New("missing draft body")
	}

	now := nowTimestamp()
	if input.Meta.Created == "" {
		input.Meta.Created = nowCreatedMinute()
	}
	if input.UpdatedAt == "" {
		input.UpdatedAt = now
	}
	if input.Status == "" {
		input.Status = "pending"
	}

	tx, err := s.db.Begin()
	if err != nil {
		return Draft{}, err
	}
	defer func() { _ = tx.Rollback() }()

	datePrefix := time.Now().Format("20060102")
	if input.Seq == 0 {
		var maxSeq int
		_ = tx.QueryRow(`SELECT COALESCE(MAX(seq), 0) FROM drafts WHERE id LIKE ?`, datePrefix+"-%").Scan(&maxSeq)
		input.Seq = maxSeq + 1
	}
	if input.Topic == "" {
		input.Topic = slugifyTopic(input.Meta.To)
	} else {
		input.Topic = slugifyTopic(input.Topic)
	}
	if input.ID == "" {
		input.ID = fmt.Sprintf("%s-%d-%s", datePrefix, input.Seq, input.Topic)
	}
	input.Meta.ID = input.ID

	_, err = tx.Exec(`
		INSERT INTO drafts (
			id, seq, topic, recipient, channel, thread_ts, source,
			context, evidence, body, status, sent_ts, sent_at,
			created_at, updated_at, legacy_file
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`,
		input.ID, input.Seq, input.Topic, input.Meta.To, input.Meta.Channel,
		input.Meta.ThreadTS, input.Meta.Source, input.Context, input.Evidence,
		input.Body, input.Status, input.SentTS, input.SentAt,
		input.Meta.Created, input.UpdatedAt, input.LegacyFile,
	)
	if err != nil {
		return Draft{}, err
	}

	if input.Status == "pending" {
		var cur string
		_ = tx.QueryRow(`SELECT value FROM app_state WHERE key = 'current_draft_id'`).Scan(&cur)
		if cur == "" {
			if _, err := tx.Exec(`
				INSERT INTO app_state(key, value) VALUES('current_draft_id', ?)
				ON CONFLICT(key) DO UPDATE SET value = excluded.value
			`, input.ID); err != nil {
				return Draft{}, err
			}
		}
	}

	if err := tx.Commit(); err != nil {
		return Draft{}, err
	}
	return input, nil
}

func (s *Store) GetDraft(id string) (Draft, error) {
	row := s.db.QueryRow(`
		SELECT id, seq, topic, recipient, channel, thread_ts, source,
		       context, evidence, body, status, sent_ts, sent_at,
		       created_at, updated_at, legacy_file
		FROM drafts WHERE id = ?
	`, id)
	return scanDraft(row)
}

type rowScanner interface {
	Scan(dest ...any) error
}

func scanDraft(r rowScanner) (Draft, error) {
	var d Draft
	err := r.Scan(
		&d.ID, &d.Seq, &d.Topic, &d.Meta.To, &d.Meta.Channel, &d.Meta.ThreadTS, &d.Meta.Source,
		&d.Context, &d.Evidence, &d.Body, &d.Status, &d.SentTS, &d.SentAt,
		&d.Meta.Created, &d.UpdatedAt, &d.LegacyFile,
	)
	d.Meta.ID = d.ID
	return d, err
}

func (s *Store) ListDrafts(status string) ([]Draft, error) {
	order := "ASC"
	if status != "pending" && status != "all" {
		order = "DESC"
	}

	var rows *sql.Rows
	var err error
	if status == "all" || status == "" {
		rows, err = s.db.Query(`
			SELECT id, seq, topic, recipient, channel, thread_ts, source,
			       context, evidence, body, status, sent_ts, sent_at,
			       created_at, updated_at, legacy_file
			FROM drafts
			ORDER BY CASE status WHEN 'pending' THEN 0 WHEN 'sent' THEN 1 ELSE 2 END,
			         created_at DESC, id DESC
		`)
	} else {
		rows, err = s.db.Query(fmt.Sprintf(`
			SELECT id, seq, topic, recipient, channel, thread_ts, source,
			       context, evidence, body, status, sent_ts, sent_at,
			       created_at, updated_at, legacy_file
			FROM drafts
			WHERE status = ?
			ORDER BY created_at %s, seq %s, id %s
		`, order, order, order), status)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []Draft
	for rows.Next() {
		d, err := scanDraft(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

func (s *Store) Counts() (boxCounts, error) {
	rows, err := s.db.Query(`SELECT status, COUNT(*) FROM drafts GROUP BY status`)
	if err != nil {
		return boxCounts{}, err
	}
	defer rows.Close()

	var c boxCounts
	for rows.Next() {
		var status string
		var n int
		if err := rows.Scan(&status, &n); err != nil {
			return boxCounts{}, err
		}
		switch status {
		case "pending":
			c.Pending = n
		case "sent":
			c.Sent = n
		case "skipped":
			c.Skipped = n
		}
	}
	return c, rows.Err()
}

const (
	stateCurrentDraft  = "current_draft_id"
	stateTheme         = "theme"
	stateGroupMode     = "group_mode"
	stateNotifyEnabled = "notify_enabled"
	stateNotifyEvery   = "notify_interval_seconds"
)

// GetState reads app_state; returns "" when the key is absent.
func (s *Store) GetState(key string) (string, error) {
	var val string
	err := s.db.QueryRow(`SELECT value FROM app_state WHERE key = ?`, key).Scan(&val)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return val, err
}

// SetState writes app_state; an empty value deletes the key.
func (s *Store) SetState(key, value string) error {
	if value == "" {
		_, err := s.db.Exec(`DELETE FROM app_state WHERE key = ?`, key)
		return err
	}
	_, err := s.db.Exec(`
		INSERT INTO app_state(key, value) VALUES(?, ?)
		ON CONFLICT(key) DO UPDATE SET value = excluded.value
	`, key, value)
	return err
}

func (s *Store) GetCurrentID() (string, error) {
	return s.GetState(stateCurrentDraft)
}

func (s *Store) SetCurrentID(id string) error {
	return s.SetState(stateCurrentDraft, id)
}

func (s *Store) ResolvePendingSelection(drafts []Draft) (int, string, error) {
	if len(drafts) == 0 {
		cur, _ := s.GetCurrentID()
		if cur != "" {
			if err := s.SetCurrentID(""); err != nil {
				return -1, "", err
			}
		}
		return -1, "", nil
	}

	cur, err := s.GetCurrentID()
	if err == nil && cur != "" {
		for i, d := range drafts {
			if d.ID == cur {
				return i, d.ID, nil
			}
		}
	}

	first := drafts[0].ID
	if err := s.SetCurrentID(first); err != nil {
		return 0, first, err
	}
	return 0, first, nil
}

func (s *Store) UpdateDraft(d Draft) error {
	res, err := s.db.Exec(`
		UPDATE drafts
		SET recipient = ?, channel = ?, thread_ts = ?, source = ?,
		    context = ?, evidence = ?, body = ?, updated_at = ?
		WHERE id = ?
	`,
		d.Meta.To, d.Meta.Channel, d.Meta.ThreadTS, d.Meta.Source,
		d.Context, d.Evidence, d.Body, nowTimestamp(), d.ID,
	)
	if err != nil {
		return err
	}
	affected, _ := res.RowsAffected()
	if affected == 0 {
		return fmt.Errorf("draft not found: %s", d.ID)
	}
	return nil
}

func (s *Store) MarkSkipped(id string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	res, err := tx.Exec(`
		UPDATE drafts SET status = 'skipped', updated_at = ?
		WHERE id = ? AND status = 'pending'
	`, nowTimestamp(), id)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return fmt.Errorf("draft is not pending or does not exist: %s", id)
	}
	if _, err := tx.Exec(`DELETE FROM app_state WHERE key = 'current_draft_id' AND value = ?`, id); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) MarkSent(id, sentTS string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	now := nowTimestamp()
	res, err := tx.Exec(`
		UPDATE drafts SET status = 'sent', sent_ts = ?, sent_at = ?, updated_at = ?
		WHERE id = ? AND status = 'pending'
	`, sentTS, now, now, id)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return fmt.Errorf("draft is not pending or does not exist: %s", id)
	}
	if _, err := tx.Exec(`DELETE FROM app_state WHERE key = 'current_draft_id' AND value = ?`, id); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) SendDraft(id string) (Draft, error) {
	if id == "" {
		var err error
		id, err = s.GetCurrentID()
		if err != nil {
			return Draft{}, err
		}
		if id == "" {
			return Draft{}, errors.New("no draft ID given and no current draft selected")
		}
	}

	d, err := s.GetDraft(id)
	if err != nil {
		return Draft{}, fmt.Errorf("draft %s not found: %w", id, err)
	}
	if d.Status != "pending" {
		return Draft{}, fmt.Errorf("draft %s is %s, cannot send", d.ID, d.Status)
	}
	if strings.TrimSpace(d.Meta.Channel) == "" {
		return Draft{}, errors.New("draft has no channel")
	}
	if strings.TrimSpace(d.Body) == "" {
		return Draft{}, errors.New("draft body is empty")
	}

	args := []string{"message", "send", d.Meta.Channel, d.Body}
	if d.Meta.ThreadTS != "" {
		args = append(args, "--thread-ts", d.Meta.ThreadTS)
	}
	// Parse stdout only: warnings on stderr would break JSON parsing, so a sent message would look failed and a retry would post it twice.
	var stdout, stderr bytes.Buffer
	cmd := exec.Command("slackctl", args...)
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return Draft{}, fmt.Errorf("slackctl failed: %v: %s", err, strings.TrimSpace(strings.TrimSpace(stderr.String())+" "+strings.TrimSpace(stdout.String())))
	}
	out := stdout.Bytes()

	var resp struct {
		OK    bool   `json:"ok"`
		TS    string `json:"ts"`
		Error string `json:"error"`
	}
	if err := json.Unmarshal(out, &resp); err != nil || !resp.OK {
		return Draft{}, fmt.Errorf("send failed: %s", strings.TrimSpace(string(out)))
	}

	if err := s.MarkSent(d.ID, resp.TS); err != nil {
		return Draft{}, err
	}
	d.Status = "sent"
	d.SentTS = resp.TS
	d.SentAt = nowTimestamp()
	return d, nil
}
