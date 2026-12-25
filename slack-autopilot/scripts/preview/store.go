package main

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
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
	return T("box." + b.statusStr())
}

type DraftMeta struct {
	ID       string `json:"id"`
	To       string `json:"to"`
	Channel  string `json:"channel"`
	ThreadTS string `json:"thread_ts,omitempty"`
	Source   string `json:"source,omitempty"`
	Created  string `json:"created,omitempty"`
	// RecipientUser is the Slack user ID of the person this draft answers; auto-send person rules match on it.
	RecipientUser string `json:"recipient_user,omitempty"`
}

type Draft struct {
	ID         string    `json:"id"`
	Seq        int       `json:"seq"`
	Topic      string    `json:"topic"`
	Status     string    `json:"status"`
	Context    string    `json:"context,omitempty"`
	Question   string    `json:"question,omitempty"` // the triggering Slack message text, verbatim
	Evidence   string    `json:"evidence,omitempty"`
	Body       string    `json:"body"`
	SentTS     string    `json:"sent_ts,omitempty"`
	SentAt     string    `json:"sent_at,omitempty"`
	UpdatedAt  string    `json:"updated_at"`
	LegacyFile string    `json:"legacy_file,omitempty"`
	Meta       DraftMeta `json:"meta"`
	// AutoSendAt is UTC in autoSendLayout so it compares as a string; empty means not scheduled.
	AutoSendAt        string `json:"auto_send_at,omitempty"`
	AutoSendCancelled bool   `json:"auto_send_cancelled,omitempty"`
	// ClaimedAt is when a sender claimed the draft (UTC, autoSendLayout); see stuckAfter.
	ClaimedAt string `json:"claimed_at,omitempty"`
	// SendingStuck is computed when the row is read, for JSON consumers such as review-nag.sh.
	SendingStuck bool   `json:"sending_stuck,omitempty"`
	claimToken   string // owner of the current claim; never shown
	// channelName is Meta.Channel's name from channel_names, without "#"; empty until looked up. Not in JSON.
	channelName string
	// Task is the draft's latest task (see tasks.go); nil when it never had one.
	Task *DraftTask `json:"task,omitempty"`
	// SupersededBy is the id of the newer draft for the same conversation that moved this one to skipped.
	SupersededBy string `json:"superseded_by,omitempty"`
	// supersededAt is that newer draft's created time ("2006-01-02 15:04", local); empty when it is gone. Not in JSON.
	supersededAt string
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
	if err := os.MkdirAll(root, 0o700); err != nil {
		return nil, fmt.Errorf("create root dir %s: %w", root, err)
	}
	dbPath := filepath.Join(root, "autopilot.db")
	if err := makeDBPrivate(dbPath); err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		return nil, fmt.Errorf("open sqlite %s: %w", dbPath, err)
	}
	// Single-connection writer safety + WAL for concurrent CLI/TUI access.
	db.SetMaxOpenConns(1)

	// busy_timeout goes first so the other pragmas also wait for a concurrent process instead of failing.
	for _, pragma := range []string{
		"PRAGMA busy_timeout = 5000",
		"PRAGMA journal_mode = WAL",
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

// makeDBPrivate keeps other users of this machine out of the database, which holds private messages: it creates the file
// for its owner only and tightens files an earlier version left readable. SQLite gives new -wal and -shm files the
// database's own mode. An existing database is never opened here: closing it would drop the locks SQLite holds on it
// through this process's other connections, and another process would then delete the WAL they still write to.
func makeDBPrivate(dbPath string) error {
	f, err := os.OpenFile(dbPath, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600)
	if err == nil {
		err = f.Close()
	}
	if err != nil && !errors.Is(err, os.ErrExist) {
		return fmt.Errorf("open sqlite %s: %w", dbPath, err)
	}
	for _, path := range []string{dbPath, dbPath + "-wal", dbPath + "-shm"} {
		fi, err := os.Stat(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		if fi.Mode().Perm()&0o077 == 0 {
			continue
		}
		// Another process may delete the -wal and -shm files at any moment.
		if err := os.Chmod(path, 0o600); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("make %s private: %w", path, err)
		}
	}
	return nil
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
	if _, err := s.db.Exec(ddl); err != nil {
		return err
	}
	if err := ensureAutosendSchema(s.db); err != nil {
		return err
	}
	if err := ensureTaskSchema(s.db); err != nil {
		return err
	}
	return ensureMessageSchema(s.db)
}

const timestampLayout = "2006-01-02 15:04:05"

func nowTimestamp() string {
	return time.Now().Format(timestampLayout)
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
	d, _, err := s.addDraft(input, false)
	return d, err
}

// AddEditedCopy keeps an edit of a draft that a newer one superseded meanwhile: the text becomes its own pending
// draft for the same conversation, next to the newer one, with auto-send held.
func (s *Store) AddEditedCopy(edited Draft) (Draft, error) {
	return s.AddDraft(Draft{
		Topic: edited.Topic, Context: edited.Context, Evidence: edited.Evidence, Question: edited.Question,
		Body: edited.Body, Meta: DraftMeta{To: edited.Meta.To, Channel: edited.Meta.Channel, ThreadTS: edited.Meta.ThreadTS,
			Source: edited.Meta.Source, RecipientUser: edited.Meta.RecipientUser},
		AutoSendCancelled: true,
	})
}

// supersedeResult is what AddDraftSuperseding did to the conversation's other pending drafts.
type supersedeResult struct {
	// Superseded moved to skipped with superseded_by set.
	Superseded []string `json:"superseded"`
	// KeptForTask stayed pending because the agent is working on their task (queued or running, not stale).
	KeptForTask []string `json:"kept_for_task"`
}

// AddDraftSuperseding adds a pending draft and, in the same transaction, moves the other pending drafts of its
// conversation to skipped with superseded_by set and their countdowns cancelled (see supersedesWithin for what one
// conversation is). Drafts in sending and drafts whose task is with the agent are never touched. When a superseded
// draft had its auto-send cancelled (--no-autosend, or the user held it), the new draft starts with it cancelled too.
func (s *Store) AddDraftSuperseding(input Draft) (Draft, supersedeResult, error) {
	return s.addDraft(input, true)
}

// supersedesWithin reports whether a draft replaces the older pending drafts of its conversation: within the same
// thread anywhere, and at the top level only of a 1:1 DM (D…); the top level of a channel or group DM holds many
// independent conversations.
func supersedesWithin(m DraftMeta) bool {
	return m.ThreadTS != "" || strings.HasPrefix(m.Channel, "D")
}

// supersedeConversation runs inside addDraft's transaction, before the new draft (input) is inserted. held reports
// that a superseded draft had its auto-send cancelled.
func supersedeConversation(tx dbtx, input Draft, now string) (res supersedeResult, held bool, err error) {
	res = supersedeResult{Superseded: []string{}, KeptForTask: []string{}}
	activeAfter := time.Now().Add(-taskQuietFor).Format(timestampLayout)
	// The old auto_send_cancelled comes back because this statement leaves it alone; the next one sets it.
	rows, err := tx.Query(`
		UPDATE drafts SET status = 'skipped', superseded_by = ?, auto_send_at = '', updated_at = ?
		WHERE status = 'pending' AND channel = ? AND thread_ts = ? AND id <> ?
		  AND NOT EXISTS (SELECT 1 FROM tasks t WHERE t.draft_id = drafts.id
		      AND t.id = (SELECT MAX(id) FROM tasks WHERE draft_id = drafts.id)
		      AND t.status IN ('queued', 'running') AND t.updated_at > ?)
		RETURNING id, auto_send_cancelled
	`, input.ID, now, input.Meta.Channel, input.Meta.ThreadTS, input.ID, activeAfter)
	if err != nil {
		return res, false, err
	}
	for rows.Next() {
		var id string
		var cancelled bool
		if err := rows.Scan(&id, &cancelled); err != nil {
			rows.Close()
			return res, false, err
		}
		res.Superseded = append(res.Superseded, id)
		held = held || cancelled
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return res, false, err
	}
	if _, err := tx.Exec(`UPDATE drafts SET auto_send_cancelled = 1 WHERE status = 'skipped' AND superseded_by = ?`, input.ID); err != nil {
		return res, false, err
	}
	// What is still pending in the conversation now is what the task exception kept.
	rows, err = tx.Query(`SELECT id FROM drafts WHERE status = 'pending' AND channel = ? AND thread_ts = ? AND id <> ? ORDER BY seq`,
		input.Meta.Channel, input.Meta.ThreadTS, input.ID)
	if err != nil {
		return res, false, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return res, false, err
		}
		res.KeptForTask = append(res.KeptForTask, id)
	}
	return res, held, rows.Err()
}

func (s *Store) addDraft(input Draft, supersede bool) (Draft, supersedeResult, error) {
	if strings.TrimSpace(input.Meta.Channel) == "" {
		return Draft{}, supersedeResult{}, errors.New("missing channel")
	}
	if strings.TrimSpace(input.Body) == "" {
		return Draft{}, supersedeResult{}, errors.New("missing draft body")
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
		return Draft{}, supersedeResult{}, err
	}
	defer func() { _ = tx.Rollback() }()

	datePrefix := time.Now().Format("20060102")
	if input.Seq == 0 {
		var maxSeq int
		_ = tx.QueryRow(`SELECT COALESCE(MAX(seq), 0) FROM drafts WHERE id LIKE ?`, datePrefix+"-%").Scan(&maxSeq)
		floor, err := draftSeqFloor(tx, datePrefix)
		if err != nil {
			return Draft{}, supersedeResult{}, err
		}
		input.Seq = max(maxSeq, floor) + 1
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

	var res supersedeResult
	if supersede && input.Status == "pending" && supersedesWithin(input.Meta) {
		var held bool
		if res, held, err = supersedeConversation(tx, input, now); err != nil {
			return Draft{}, supersedeResult{}, err
		}
		// Replacing a draft never weakens its review: a held countdown stays held.
		input.AutoSendCancelled = input.AutoSendCancelled || held
	}

	cfg, err := loadAutosendConfig(tx)
	if err != nil {
		return Draft{}, supersedeResult{}, err
	}
	input.AutoSendAt = cfg.nextAutoSendAt(input, time.Now())

	_, err = tx.Exec(`
		INSERT INTO drafts (
			id, seq, topic, recipient, channel, thread_ts, source,
			context, evidence, body, status, sent_ts, sent_at,
			created_at, updated_at, legacy_file,
			recipient_user, auto_send_at, auto_send_cancelled, question
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`,
		input.ID, input.Seq, input.Topic, input.Meta.To, input.Meta.Channel,
		input.Meta.ThreadTS, input.Meta.Source, input.Context, input.Evidence,
		input.Body, input.Status, input.SentTS, input.SentAt,
		input.Meta.Created, input.UpdatedAt, input.LegacyFile,
		input.Meta.RecipientUser, input.AutoSendAt, input.AutoSendCancelled, input.Question,
	)
	if err != nil {
		return Draft{}, supersedeResult{}, err
	}

	if input.Status == "pending" {
		var cur string
		_ = tx.QueryRow(`SELECT value FROM app_state WHERE key = 'current_draft_id'`).Scan(&cur)
		// The console was showing a draft this one replaced: show its replacement instead.
		if cur == "" || slices.Contains(res.Superseded, cur) {
			if _, err := tx.Exec(`
				INSERT INTO app_state(key, value) VALUES('current_draft_id', ?)
				ON CONFLICT(key) DO UPDATE SET value = excluded.value
			`, input.ID); err != nil {
				return Draft{}, supersedeResult{}, err
			}
		}
	}

	if err := tx.Commit(); err != nil {
		return Draft{}, supersedeResult{}, err
	}
	return input, res, nil
}

func (s *Store) GetDraft(id string) (Draft, error) {
	row := s.db.QueryRow(`
		SELECT `+draftColumns+`
		FROM drafts WHERE id = ?
	`, id)
	return scanDraft(row)
}

const draftColumns = `id, seq, topic, recipient, channel, thread_ts, source,
	context, evidence, body, status, sent_ts, sent_at,
	created_at, updated_at, legacy_file,
	recipient_user, auto_send_at, auto_send_cancelled, claimed_at, claim_token, question, superseded_by,
	COALESCE((SELECT name FROM channel_names WHERE channel_names.id = drafts.channel), ''),
	COALESCE((SELECT n.created_at FROM drafts n WHERE n.id = drafts.superseded_by AND drafts.superseded_by <> ''), ''),` + draftTaskColumns

type rowScanner interface {
	Scan(dest ...any) error
}

func scanDraft(r rowScanner) (Draft, error) {
	var d Draft
	var task DraftTask
	err := r.Scan(
		&d.ID, &d.Seq, &d.Topic, &d.Meta.To, &d.Meta.Channel, &d.Meta.ThreadTS, &d.Meta.Source,
		&d.Context, &d.Evidence, &d.Body, &d.Status, &d.SentTS, &d.SentAt,
		&d.Meta.Created, &d.UpdatedAt, &d.LegacyFile,
		&d.Meta.RecipientUser, &d.AutoSendAt, &d.AutoSendCancelled, &d.ClaimedAt, &d.claimToken, &d.Question, &d.SupersededBy,
		&d.channelName, &d.supersededAt, &task.ID, &task.Status, &task.Summary, &task.Note, &task.UpdatedAt,
	)
	if task.ID > 0 {
		task.Stale = task.stale(time.Now())
		d.Task = &task
	}
	d.SendingStuck = sendingStuck(d, time.Now())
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
			SELECT ` + draftColumns + `
			FROM drafts
			ORDER BY CASE status WHEN 'pending' THEN 0 WHEN 'sending' THEN 0 WHEN 'sent' THEN 1 ELSE 2 END,
			         created_at DESC, id DESC
		`)
	} else {
		where, args := "status = ?", []any{status}
		if status == "pending" {
			// A draft stuck in 'sending' stays in Pending so the user can check Slack, then release or skip it.
			where, args = "status IN ('pending', 'sending')", nil
		}
		rows, err = s.db.Query(fmt.Sprintf(`
			SELECT %s
			FROM drafts
			WHERE %s
			ORDER BY created_at %s, seq %s, id %s
		`, draftColumns, where, order, order, order), args...)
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
		case "pending", "sending":
			c.Pending += n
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
	return readState(s.db, key)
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

// UpdateDraft saves edits to a pending draft; changing the body, channel or thread cancels auto-send in the
// same statement, so an auto-sender can never post text the user has not approved.
func (s *Store) UpdateDraft(d Draft) error { return s.updateDraft(d, nil) }

// errChangedMeanwhile refuses a change based on a text that is no longer the draft's.
var errDraftNotPending = errors.New("draft is not pending or does not exist")

// draftRefusal is an error with its own words that still counts as errDraftNotPending.
type draftRefusal struct{ error }

func (draftRefusal) Is(target error) bool { return target == errDraftNotPending }

var errChangedMeanwhile = errors.New("changed meanwhile")

// UpdateDraftFrom is UpdateDraft for an edit that started from the body base; it fails with errChangedMeanwhile when
// the draft was rewritten since.
func (s *Store) UpdateDraftFrom(d Draft, base string) error { return s.updateDraft(d, &base) }

func (s *Store) updateDraft(d Draft, base *string) error {
	res, err := s.db.Exec(`
		UPDATE drafts
		SET auto_send_cancelled = CASE WHEN body = ? AND channel = ? AND thread_ts = ? THEN auto_send_cancelled ELSE 1 END,
		    auto_send_at = CASE WHEN body = ? AND channel = ? AND thread_ts = ? THEN auto_send_at ELSE '' END,
		    recipient = ?, channel = ?, thread_ts = ?, source = ?,
		    context = ?, evidence = ?, body = ?, question = ?, updated_at = ?
		WHERE id = ? AND status = 'pending' AND (? IS NULL OR body = ?)
	`,
		d.Body, d.Meta.Channel, d.Meta.ThreadTS,
		d.Body, d.Meta.Channel, d.Meta.ThreadTS,
		d.Meta.To, d.Meta.Channel, d.Meta.ThreadTS, d.Meta.Source,
		d.Context, d.Evidence, d.Body, d.Question, nowTimestamp(), d.ID, base, base,
	)
	if err != nil {
		return err
	}
	affected, _ := res.RowsAffected()
	if affected == 0 {
		var status string
		if err := s.db.QueryRow(`SELECT status FROM drafts WHERE id = ?`, d.ID).Scan(&status); err != nil {
			return fmt.Errorf("draft not found: %s", d.ID)
		}
		if status == "pending" {
			return errChangedMeanwhile
		}
		return draftRefusal{fmt.Errorf("draft is %s, already sent or handled, not changed: %s", status, d.ID)}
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
		WHERE id = ? AND (status = 'pending' OR (status = 'sending' AND (claimed_at = '' OR claimed_at <= ?)))
	`, nowTimestamp(), id, stuckCutoff(time.Now()))
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		// Release the single connection before reading the draft again.
		_ = tx.Rollback()
		if err := s.refuseInFlight(id); err != nil {
			return err
		}
		return fmt.Errorf("%w: %s", errDraftNotPending, id)
	}
	if _, err := tx.Exec(`DELETE FROM app_state WHERE key = 'current_draft_id' AND value = ?`, id); err != nil {
		return err
	}
	return tx.Commit()
}

// MarkSent records a post made under claim token; it fails when this sender no longer owns the claim
// (the draft was released, skipped or re-claimed meanwhile).
func (s *Store) MarkSent(id, token, sentTS string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	now := nowTimestamp()
	res, err := tx.Exec(`
		UPDATE drafts SET status = 'sent', sent_ts = ?, sent_at = ?, updated_at = ?
		WHERE id = ? AND status = 'sending' AND claim_token = ?
	`, sentTS, now, now, id, token)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return fmt.Errorf("this sender no longer owns draft %s (released, skipped or re-claimed meanwhile)", id)
	}
	if _, err := tx.Exec(`DELETE FROM app_state WHERE key = 'current_draft_id' AND value = ?`, id); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) SendDraft(id string) (Draft, error) { return s.sendDraft(id, nil) }

// shownDraft is what the user approved: the text and where it goes.
type shownDraft struct {
	Body, Channel, ThreadTS string
}

// SendDraftShowing sends the draft only if it is still what shown says; otherwise it fails with errChangedMeanwhile
// and nothing is posted.
func (s *Store) SendDraftShowing(id string, shown shownDraft) (Draft, error) {
	return s.sendDraft(id, &shown)
}

func (s *Store) sendDraft(id string, shown *shownDraft) (Draft, error) {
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
		return Draft{}, draftRefusal{fmt.Errorf("draft %s is %s, cannot send", d.ID, d.Status)}
	}
	if err := checkSendable(d); err != nil {
		return Draft{}, err
	}
	token, err := s.claimForSend(d.ID, "", "")
	if err != nil {
		return Draft{}, err
	}
	if token == "" {
		return Draft{}, draftRefusal{fmt.Errorf("draft %s is already being sent or was handled", d.ID)}
	}
	// Post the text as stored at claim time; an edit between the first read and the claim must not be lost.
	if d, err = s.GetDraft(d.ID); err != nil {
		return Draft{}, s.releaseFailedSend(id, token, err)
	}
	// A claimed draft cannot be edited any more, so this check holds until it is posted.
	if shown != nil && *shown != (shownDraft{d.Body, d.Meta.Channel, d.Meta.ThreadTS}) {
		return Draft{}, s.releaseFailedSend(id, token, errChangedMeanwhile)
	}
	return s.postClaimed(d, token)
}
