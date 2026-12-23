package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"math"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	stateAutosendEnabled = "autosend_enabled"
	stateAutosendDelay   = "autosend_delay_seconds"
	defaultAutosendDelay = 60
	minAutosendDelay     = 10
	// autoSendLayout keeps auto_send_at in UTC, so string comparison holds across time zones and DST changes.
	autoSendLayout = "2006-01-02T15:04:05Z"
	// autosendStaleAfter: a draft overdue by more than this had no sender running and is not posted that late.
	autosendStaleAfter = 10 * time.Minute
)

var (
	reUserID    = regexp.MustCompile(`^[UW][A-Z0-9]+$`)
	reChannelID = regexp.MustCompile(`^[CGD][A-Z0-9]+$`)
)

// dbtx is satisfied by *sql.DB, *sql.Tx and connTx. The store has a single connection, so code running inside a
// transaction must query through the transaction or it deadlocks.
type dbtx interface {
	Exec(query string, args ...any) (sql.Result, error)
	Query(query string, args ...any) (*sql.Rows, error)
	QueryRow(query string, args ...any) *sql.Row
}

type connTx struct{ c *sql.Conn }

func (t connTx) Exec(q string, args ...any) (sql.Result, error) {
	return t.c.ExecContext(context.Background(), q, args...)
}

func (t connTx) Query(q string, args ...any) (*sql.Rows, error) {
	return t.c.QueryContext(context.Background(), q, args...)
}

func (t connTx) QueryRow(q string, args ...any) *sql.Row {
	return t.c.QueryRowContext(context.Background(), q, args...)
}

// immediateTx takes the write lock up front (BEGIN IMMEDIATE), so a concurrent writer in another process waits out
// busy_timeout instead of failing on a lock upgrade. fn must use only the given dbtx, never s.db.
func (s *Store) immediateTx(fn func(tx dbtx) error) error {
	ctx := context.Background()
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		return err
	}
	err = fn(connTx{conn})
	if err == nil {
		_, err = conn.ExecContext(ctx, "COMMIT")
	}
	if err != nil {
		if _, rbErr := conn.ExecContext(ctx, "ROLLBACK"); rbErr != nil {
			return fmt.Errorf("%w (rollback failed: %v)", err, rbErr)
		}
	}
	return err
}

// AutosendRule picks the drafts that send themselves after the delay: kind is user, channel or all.
type AutosendRule struct {
	Kind      string `json:"kind"`
	Target    string `json:"target"`
	Label     string `json:"label,omitempty"`
	CreatedAt string `json:"created_at,omitempty"`
	// ChannelName is the Slack name of a channel rule's channel, without "#", read from channel_names; empty until
	// looked up.
	ChannelName string `json:"channel_name"`
}

func (r AutosendRule) matches(d Draft) bool {
	switch r.Kind {
	case "all":
		return true
	case "channel":
		return r.Target == d.Meta.Channel
	case "user":
		return d.Meta.RecipientUser != "" && r.Target == d.Meta.RecipientUser
	}
	return false
}

// describe is the language-neutral rule name used in JSON output.
func (r AutosendRule) describe() string {
	switch r.Kind {
	case "all":
		return "all drafts"
	case "channel":
		return "channel " + r.Target
	}
	return fallback(r.Label, r.Target)
}

// describeLocal is describe in the current language, for the console and human CLI output.
func (r AutosendRule) describeLocal() string {
	switch r.Kind {
	case "all":
		return T("rule.all")
	case "channel":
		return fallback(r.channelTitle(), T("rule.channel", r.Target))
	}
	return fallback(r.Label, r.Target)
}

// channelTitle names a channel rule for people: "#name", or who a D… channel is with. Empty when neither is known.
func (r AutosendRule) channelTitle() string {
	switch {
	case r.Kind != "channel":
		return ""
	case r.ChannelName != "":
		return "#" + r.ChannelName
	case strings.HasPrefix(r.Target, "D") && r.Label != "":
		return T("rule.dm", r.Label)
	}
	return ""
}

// needsChannelName reports a channel rule whose name is unknown but can be looked up (1:1 DMs have none).
func (r AutosendRule) needsChannelName() bool {
	return r.Kind == "channel" && r.ChannelName == "" && namedChannel(r.Target)
}

func (c autosendConfig) rule(kind, target string) (AutosendRule, bool) {
	for _, r := range c.rules {
		if r.Kind == kind && r.Target == target {
			return r, true
		}
	}
	return AutosendRule{}, false
}

func validateAutosendTarget(kind, target string) error {
	switch kind {
	case "all":
		if target != "" {
			return errors.New("an 'all' rule takes no target")
		}
	case "user":
		if !reUserID.MatchString(target) {
			return fmt.Errorf("invalid Slack user ID %q: expected an ID starting with U or W, e.g. U0000000001", target)
		}
	case "channel":
		if !reChannelID.MatchString(target) {
			return fmt.Errorf("invalid Slack channel ID %q: expected an ID starting with C, G or D, e.g. C0000000001", target)
		}
	default:
		return fmt.Errorf("unknown rule kind %q (user|channel|all)", kind)
	}
	return nil
}

type autosendConfig struct {
	enabled bool
	delay   int
	rules   []AutosendRule
}

func (c autosendConfig) matchingRule(d Draft) (AutosendRule, bool) {
	for _, r := range c.rules {
		if r.matches(d) {
			return r, true
		}
	}
	return AutosendRule{}, false
}

// nextAutoSendAt is the single scheduling rule: the auto_send_at a draft should have under this config.
// An existing schedule is kept, so changing the delay never moves drafts already counting down.
func (c autosendConfig) nextAutoSendAt(d Draft, now time.Time) string {
	if d.Status != "pending" || d.AutoSendCancelled || !c.enabled {
		return ""
	}
	if _, ok := c.matchingRule(d); !ok {
		return ""
	}
	if d.AutoSendAt != "" {
		return d.AutoSendAt
	}
	return now.UTC().Add(time.Duration(c.delay) * time.Second).Format(autoSendLayout)
}

func ensureAutosendSchema(db *sql.DB) error {
	if _, err := db.Exec(`
CREATE TABLE IF NOT EXISTS autosend_rules (
    kind       TEXT NOT NULL CHECK(kind IN ('user', 'channel', 'all')),
    target     TEXT NOT NULL DEFAULT '',
    label      TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL DEFAULT '',
    channel_name TEXT NOT NULL DEFAULT '',
    PRIMARY KEY(kind, target)
)`); err != nil {
		return fmt.Errorf("create autosend_rules: %w", err)
	}
	for _, col := range []struct{ table, name, ddl string }{
		{"drafts", "recipient_user", "recipient_user TEXT NOT NULL DEFAULT ''"},
		{"drafts", "auto_send_at", "auto_send_at TEXT NOT NULL DEFAULT ''"},
		{"drafts", "auto_send_cancelled", "auto_send_cancelled INTEGER NOT NULL DEFAULT 0"},
		{"drafts", "claimed_at", "claimed_at TEXT NOT NULL DEFAULT ''"},
		{"drafts", "claim_token", "claim_token TEXT NOT NULL DEFAULT ''"},
		{"drafts", "question", "question TEXT NOT NULL DEFAULT ''"},
		{"drafts", "superseded_by", "superseded_by TEXT NOT NULL DEFAULT ''"},
		{"autosend_rules", "channel_name", "channel_name TEXT NOT NULL DEFAULT ''"},
	} {
		has, err := tableHasColumn(db, col.table, col.name)
		if err != nil {
			return err
		}
		if has {
			continue
		}
		if _, err := db.Exec("ALTER TABLE " + col.table + " ADD COLUMN " + col.ddl); err != nil {
			// Another process may have added it between the check and the ALTER.
			if has, _ := tableHasColumn(db, col.table, col.name); has {
				continue
			}
			return fmt.Errorf("add %s.%s: %w", col.table, col.name, err)
		}
	}
	return ensureChannelNamesSchema(db)
}

// ensureChannelNamesSchema creates channel_names, the one place channel names are stored, and copies in the names
// older versions kept on autosend_rules.channel_name. That column is no longer written. The copy is guarded by a
// read, so an open only takes the write lock when there is something left to copy (usually just the first time).
func ensureChannelNamesSchema(db *sql.DB) error {
	if _, err := db.Exec(`
CREATE TABLE IF NOT EXISTS channel_names (
    id         TEXT PRIMARY KEY,
    name       TEXT NOT NULL,
    updated_at TEXT NOT NULL
)`); err != nil {
		return fmt.Errorf("create channel_names: %w", err)
	}
	var pending int
	if err := db.QueryRow(`
		SELECT COUNT(*) FROM autosend_rules r
		WHERE r.kind = 'channel' AND r.channel_name <> ''
		  AND NOT EXISTS (SELECT 1 FROM channel_names c WHERE c.id = r.target)
	`).Scan(&pending); err != nil {
		return fmt.Errorf("check rule channel names: %w", err)
	}
	if pending == 0 {
		return nil
	}
	if _, err := db.Exec(`
		INSERT OR IGNORE INTO channel_names(id, name, updated_at)
		SELECT target, channel_name, ? FROM autosend_rules WHERE kind = 'channel' AND channel_name <> ''
	`, nowTimestamp()); err != nil {
		return fmt.Errorf("copy rule channel names: %w", err)
	}
	return nil
}

// tableHasColumn checks one of this file's own tables; table is never user input (PRAGMA takes no bound name).
func tableHasColumn(db *sql.DB, table, name string) (bool, error) {
	rows, err := db.Query(`PRAGMA table_info(` + table + `)`)
	if err != nil {
		return false, fmt.Errorf("read %s columns: %w", table, err)
	}
	defer rows.Close()
	found := false
	for rows.Next() {
		var cid, notNull, pk int
		var colName, colType string
		var dflt sql.NullString
		if err := rows.Scan(&cid, &colName, &colType, &notNull, &dflt, &pk); err != nil {
			return false, err
		}
		if colName == name {
			found = true
		}
	}
	return found, rows.Err()
}

func readState(q dbtx, key string) (string, error) {
	var val string
	err := q.QueryRow(`SELECT value FROM app_state WHERE key = ?`, key).Scan(&val)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return val, err
}

func loadAutosendConfig(q dbtx) (autosendConfig, error) {
	cfg := autosendConfig{enabled: true, delay: defaultAutosendDelay}
	enabled, err := readState(q, stateAutosendEnabled)
	if err != nil {
		return cfg, err
	}
	cfg.enabled = enabled != "off"
	raw, err := readState(q, stateAutosendDelay)
	if err != nil {
		return cfg, err
	}
	if raw != "" {
		n, perr := strconv.Atoi(raw)
		if perr != nil || n < minAutosendDelay {
			return cfg, fmt.Errorf("invalid auto-send delay: %q", raw)
		}
		cfg.delay = n
	}
	rows, err := q.Query(`
		SELECT r.kind, r.target, r.label, r.created_at, COALESCE(n.name, '')
		FROM autosend_rules r LEFT JOIN channel_names n ON r.kind = 'channel' AND n.id = r.target
		ORDER BY r.created_at, r.kind, r.target
	`)
	if err != nil {
		return cfg, err
	}
	defer rows.Close()
	for rows.Next() {
		var r AutosendRule
		if err := rows.Scan(&r.Kind, &r.Target, &r.Label, &r.CreatedAt, &r.ChannelName); err != nil {
			return cfg, err
		}
		cfg.rules = append(cfg.rules, r)
	}
	return cfg, rows.Err()
}

func (s *Store) AutosendConfig() (autosendConfig, error) {
	return loadAutosendConfig(s.db)
}

// countdownChanges counts what a rule or switch change did to pending drafts.
type countdownChanges struct {
	started, cleared int
}

// note tells the user what the change set in motion, e.g. "2 pending drafts will send in 60s · 1 countdown cleared".
func (c countdownChanges) note(delay int) string {
	var parts []string
	switch c.started {
	case 0:
	case 1:
		parts = append(parts, T("note.startedOne", secs(delay)))
	default:
		parts = append(parts, T("note.started", c.started, secs(delay)))
	}
	switch c.cleared {
	case 0:
	case 1:
		parts = append(parts, T("note.clearedOne"))
	default:
		parts = append(parts, T("note.cleared", c.cleared))
	}
	return strings.Join(parts, " · ")
}

// rescheduleAll applies nextAutoSendAt to every pending draft after the rules or the switch changed.
func rescheduleAll(tx dbtx, now time.Time) (countdownChanges, error) {
	var changes countdownChanges
	cfg, err := loadAutosendConfig(tx)
	if err != nil {
		return changes, err
	}
	rows, err := tx.Query(`SELECT ` + draftColumns + ` FROM drafts WHERE status = 'pending'`)
	if err != nil {
		return changes, err
	}
	var pending []Draft
	for rows.Next() {
		d, err := scanDraft(rows)
		if err != nil {
			rows.Close()
			return changes, err
		}
		pending = append(pending, d)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return changes, err
	}
	for _, d := range pending {
		next := cfg.nextAutoSendAt(d, now)
		if next == d.AutoSendAt {
			continue
		}
		if _, err := tx.Exec(`UPDATE drafts SET auto_send_at = ? WHERE id = ? AND status = 'pending'`, next, d.ID); err != nil {
			return changes, err
		}
		if d.AutoSendAt == "" {
			changes.started++
		} else if next == "" {
			changes.cleared++
		}
	}
	return changes, nil
}

// inAutosendTx runs a settings or rule change and the re-evaluation of pending drafts in one transaction.
func (s *Store) inAutosendTx(change func(tx dbtx) error) (countdownChanges, error) {
	var changes countdownChanges
	err := s.immediateTx(func(tx dbtx) error {
		if err := change(tx); err != nil {
			return err
		}
		var err error
		changes, err = rescheduleAll(tx, time.Now())
		return err
	})
	return changes, err
}

func (s *Store) SetAutosendEnabled(on bool) (countdownChanges, error) {
	v := "off"
	if on {
		v = "on"
	}
	return s.inAutosendTx(func(tx dbtx) error {
		_, err := tx.Exec(`
			INSERT INTO app_state(key, value) VALUES(?, ?)
			ON CONFLICT(key) DO UPDATE SET value = excluded.value
		`, stateAutosendEnabled, v)
		return err
	})
}

func (s *Store) SetAutosendDelay(seconds int) error {
	if seconds < minAutosendDelay {
		return fmt.Errorf("auto-send delay must be at least %d s", minAutosendDelay)
	}
	return s.SetState(stateAutosendDelay, strconv.Itoa(seconds))
}

func (s *Store) AddAutosendRule(kind, target, label string) (countdownChanges, error) {
	if err := validateAutosendTarget(kind, target); err != nil {
		return countdownChanges{}, err
	}
	return s.inAutosendTx(func(tx dbtx) error {
		_, err := tx.Exec(`
			INSERT INTO autosend_rules(kind, target, label, created_at) VALUES(?, ?, ?, ?)
			ON CONFLICT(kind, target) DO UPDATE SET label = excluded.label
		`, kind, target, label, nowTimestamp())
		return err
	})
}

// SetChannelNames saves looked-up names (channel ID → name) in the cache that rules and drafts read; a renamed
// channel gets its new name.
func (s *Store) SetChannelNames(names map[string]string) error {
	now := nowTimestamp()
	return s.immediateTx(func(tx dbtx) error {
		for id, name := range names {
			if _, err := tx.Exec(`
				INSERT INTO channel_names(id, name, updated_at) VALUES(?, ?, ?)
				ON CONFLICT(id) DO UPDATE SET name = excluded.name, updated_at = excluded.updated_at
				WHERE channel_names.name <> excluded.name
			`, id, name, now); err != nil {
				return err
			}
		}
		return nil
	})
}

// channelNamesMaxAge is how old a cached name may get before the console lists channels again (picks up renames).
const channelNamesMaxAge = 24 * time.Hour

// NeedsChannelNames reports a channel used by a draft (any status) or a channel rule that could have a name but has
// none in the cache, or whose cached name is older than channelNamesMaxAge.
func (s *Store) NeedsChannelNames(now time.Time) (bool, error) {
	rows, err := s.db.Query(`
		SELECT channel FROM drafts WHERE channel <> ''
		UNION SELECT target FROM autosend_rules WHERE kind = 'channel'
		EXCEPT SELECT id FROM channel_names WHERE updated_at >= ?
	`, now.Add(-channelNamesMaxAge).Format(timestampLayout))
	if err != nil {
		return false, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return false, err
		}
		if namedChannel(id) {
			return true, nil
		}
	}
	return false, rows.Err()
}

func (s *Store) RemoveAutosendRule(kind, target string) (countdownChanges, error) {
	if err := validateAutosendTarget(kind, target); err != nil {
		return countdownChanges{}, err
	}
	return s.inAutosendTx(func(tx dbtx) error {
		res, err := tx.Exec(`DELETE FROM autosend_rules WHERE kind = ? AND target = ?`, kind, target)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return fmt.Errorf("no auto-send rule for %s", strings.TrimSpace(kind+" "+target))
		}
		return nil
	})
}

// CancelAutoSend stops a pending draft's countdown until the user approves it again. found is false (and nothing
// changes) when the draft is not pending; wasScheduled reports whether a countdown was running.
func (s *Store) CancelAutoSend(id string) (found, wasScheduled bool, err error) {
	err = s.immediateTx(func(tx dbtx) error {
		var at string
		qerr := tx.QueryRow(`SELECT auto_send_at FROM drafts WHERE id = ? AND status = 'pending'`, id).Scan(&at)
		if errors.Is(qerr, sql.ErrNoRows) {
			return nil
		}
		if qerr != nil {
			return qerr
		}
		found, wasScheduled = true, at != ""
		_, uerr := tx.Exec(`UPDATE drafts SET auto_send_cancelled = 1, auto_send_at = '' WHERE id = ?`, id)
		return uerr
	})
	return found, wasScheduled, err
}

const (
	autoSendSent  = "sent"
	autoSendFail  = "failed"
	autoSendStale = "skipped-stale"
	// autoSendUnrecorded: Slack has the message but the draft could not be marked sent; it stays in 'sending'.
	autoSendUnrecorded = "posted-unrecorded"
	// autoSendUncertain: the post may or may not have reached Slack; the draft stays in 'sending'.
	autoSendUncertain = "uncertain"
)

type autoSendResult struct {
	ID     string `json:"id"`
	To     string `json:"to"`
	Status string `json:"status"`
	OK     bool   `json:"ok"`
	TS     string `json:"ts,omitempty"`
	Error  string `json:"error,omitempty"`
}

// SendDueDrafts posts every pending draft whose auto_send_at has passed. Each draft is claimed first,
// so a draft cancelled, edited or sent elsewhere in the meantime is left alone. A draft overdue by more than
// autosendStaleAfter is not posted: its auto-send is cancelled and it is reported as skipped-stale.
func (s *Store) SendDueDrafts(now time.Time) ([]autoSendResult, error) {
	results := []autoSendResult{}
	rows, err := s.db.Query(`
		SELECT id, recipient FROM drafts
		WHERE status = 'pending' AND auto_send_at <> '' AND auto_send_at <= ?
		ORDER BY auto_send_at, seq, id
	`, now.UTC().Format(autoSendLayout))
	if err != nil {
		return results, err
	}
	var due []autoSendResult
	for rows.Next() {
		var r autoSendResult
		if err := rows.Scan(&r.ID, &r.To); err != nil {
			rows.Close()
			return results, err
		}
		due = append(due, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return results, err
	}

	for _, r := range due {
		// Posting earlier drafts takes time, so the cutoff is taken again for each one, and the claim re-checks it.
		at := time.Now().UTC()
		dueBy := at.Format(autoSendLayout)
		staleBefore := at.Add(-autosendStaleAfter).Format(autoSendLayout)
		expired, err := s.expireStale(r.ID, staleBefore)
		if err != nil {
			return results, err
		}
		if expired {
			r.Status = autoSendStale
			results = append(results, r)
			continue
		}
		token, err := s.claimForSend(r.ID, dueBy, staleBefore)
		if err != nil {
			return results, err
		}
		if token == "" {
			continue
		}
		d, err := s.GetDraft(r.ID)
		if err != nil {
			return results, s.releaseFailedSend(r.ID, token, err)
		}
		sent, err := s.postClaimed(d, token)
		var unrecorded *postedUnrecordedError
		var uncertain *uncertainSendError
		switch {
		case errors.As(err, &unrecorded):
			results = append(results, autoSendResult{ID: r.ID, To: d.Meta.To, Status: autoSendUnrecorded, TS: unrecorded.ts, Error: err.Error()})
			continue
		case errors.As(err, &uncertain):
			results = append(results, autoSendResult{ID: r.ID, To: d.Meta.To, Status: autoSendUncertain, Error: err.Error()})
			continue
		case err != nil:
			results = append(results, autoSendResult{ID: r.ID, To: d.Meta.To, Status: autoSendFail, Error: err.Error()})
			continue
		}
		results = append(results, autoSendResult{ID: r.ID, To: sent.Meta.To, Status: autoSendSent, OK: true, TS: sent.SentTS})
	}
	return results, nil
}

// expireStale cancels the auto-send of a pending draft scheduled before staleBefore.
func (s *Store) expireStale(id, staleBefore string) (bool, error) {
	res, err := s.db.Exec(`
		UPDATE drafts SET auto_send_cancelled = 1, auto_send_at = ''
		WHERE id = ? AND status = 'pending' AND auto_send_at <> '' AND auto_send_at < ?
	`, id, staleBefore)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

// secondsUntil rounds up, so a draft scheduled 60 s from now reads 60 rather than 59.
func secondsUntil(at string, now time.Time) (int, bool) {
	if at == "" {
		return 0, false
	}
	t, err := time.Parse(autoSendLayout, at)
	if err != nil {
		return 0, false
	}
	return max(0, int(math.Ceil(t.Sub(now).Seconds()))), true
}

// localClock shows a stored UTC auto_send_at as local wall-clock time.
func localClock(at string) string {
	t, err := time.Parse(autoSendLayout, at)
	if err != nil {
		return at
	}
	return t.Local().Format("15:04:05")
}

func runAutosendCLI(root string, args []string) int {
	fs := flag.NewFlagSet("autosend", flag.ContinueOnError)
	homeFlag := fs.String("home", root, "autopilot data directory")
	jsonFlag := fs.Bool("json", false, "output JSON")
	labelFlag := fs.String("label", "", "display name for the rule")
	pos, err := parseFlagsAnyOrder(fs, args)
	if err != nil {
		return 2
	}
	store, err := openCLIStore(*homeFlag)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer store.Close()

	sub := "status"
	if len(pos) > 0 {
		sub = pos[0]
	}
	var changes countdownChanges
	switch sub {
	case "status":
	case "on", "off":
		changes, err = store.SetAutosendEnabled(sub == "on")
	case "delay":
		if len(pos) < 2 {
			fmt.Fprintln(os.Stderr, "usage: autopilot autosend delay <90s|2m|120>")
			return 2
		}
		secs, perr := parseInterval(pos[1])
		if err = perr; err == nil {
			err = store.SetAutosendDelay(secs)
		}
	case "add", "remove":
		kind, target, ok := ruleArgs(pos[1:])
		if !ok {
			fmt.Fprintf(os.Stderr, "usage: autopilot autosend %s user <U…> | channel <C…|G…|D…> | all\n", sub)
			return 2
		}
		if sub == "add" {
			changes, err = store.AddAutosendRule(kind, target, *labelFlag)
			if err == nil && kind == "channel" && namedChannel(target) {
				err = storeChannelName(store, target)
			}
		} else {
			changes, err = store.RemoveAutosendRule(kind, target)
		}
	case "cancel":
		if len(pos) < 2 {
			fmt.Fprintln(os.Stderr, "usage: autopilot autosend cancel <id>")
			return 2
		}
		found, _, err := store.CancelAutoSend(pos[1])
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		if !found {
			fmt.Fprintf(os.Stderr, "draft is not pending or does not exist: %s\n", pos[1])
			return 1
		}
		fmt.Println(T("cli.autoCancelled", pos[1]))
		return 0
	case "due":
		return printDueResults(store, *jsonFlag)
	default:
		fmt.Fprintf(os.Stderr, "unknown autosend subcommand: %s (status|on|off|delay|add|remove|cancel|due)\n", sub)
		return 2
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if note := changes.note(mustDelay(store)); note != "" && !*jsonFlag {
		fmt.Println(note)
	}
	return printAutosendStatus(store, *jsonFlag)
}

// storeChannelName lists the channels and caches every name, then notes when target's name is still unknown. A
// failed lookup keeps the rule and only prints a note; a failed save is an error.
func storeChannelName(store *Store, target string) error {
	names, err := listChannelNames()
	if err != nil {
		fmt.Fprintln(os.Stderr, T("cli.channelNameUnknown", err))
		return nil
	}
	if err := store.SetChannelNames(names); err != nil {
		return err
	}
	if names[target] == "" {
		fmt.Fprintln(os.Stderr, T("cli.channelNameUnknown", fmt.Errorf("%s is not among the %d channels slackctl lists", target, len(names))))
	}
	return nil
}

// mustDelay reads the delay for messages; a read error falls back to the default (status prints the real error).
func mustDelay(store *Store) int {
	cfg, err := store.AutosendConfig()
	if err != nil {
		return defaultAutosendDelay
	}
	return cfg.delay
}

func ruleArgs(pos []string) (kind, target string, ok bool) {
	switch {
	case len(pos) == 1 && pos[0] == "all":
		return "all", "", true
	case len(pos) == 2 && (pos[0] == "user" || pos[0] == "channel"):
		return pos[0], pos[1], true
	}
	return "", "", false
}

func printDueResults(store *Store, asJSON bool) int {
	results, err := store.SendDueDrafts(time.Now())
	if results == nil {
		results = []autoSendResult{}
	}
	code := 0
	if asJSON {
		out, _ := json.Marshal(results)
		fmt.Println(string(out))
	}
	for _, r := range results {
		switch {
		case r.Status == autoSendFail:
			code = 1
			fmt.Fprintln(os.Stderr, T("cli.due.failed", r.ID, r.To, r.Error))
		case r.Status == autoSendUncertain:
			code = 1
			fmt.Fprintln(os.Stderr, T("cli.due.uncertain", r.ID, r.To, r.Error))
		case r.Status == autoSendUnrecorded:
			code = 1
			fmt.Fprintln(os.Stderr, T("cli.due.unrecorded", r.ID, r.To, r.TS, r.Error))
		case asJSON:
		case r.Status == autoSendStale:
			fmt.Println(T("cli.due.stale", r.ID, r.To, formatInterval(int(autosendStaleAfter.Seconds()))))
		default:
			fmt.Println(T("cli.due.sent", r.ID, r.To, r.TS))
		}
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return code
}

type sendingDraft struct {
	ID         string `json:"id"`
	To         string `json:"to"`
	ClaimedAt  string `json:"claimed_at"`
	SecondsAgo int    `json:"seconds_since_claim"`
	Stuck      bool   `json:"stuck"`
}

type scheduledDraft struct {
	ID          string `json:"id"`
	To          string `json:"to"`
	Channel     string `json:"channel"`
	AutoSendAt  string `json:"auto_send_at"`
	SecondsLeft int    `json:"seconds_left"`
	Rule        string `json:"rule"`
	ruleLocal   string
}

func printAutosendStatus(store *Store, asJSON bool) int {
	cfg, err := store.AutosendConfig()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	pending, err := store.ListDrafts("pending")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	now := time.Now()
	scheduled := []scheduledDraft{}
	sending := []sendingDraft{}
	for _, d := range pending {
		if d.Status == "sending" {
			claimed, _ := time.Parse(autoSendLayout, d.ClaimedAt)
			sending = append(sending, sendingDraft{ID: d.ID, To: d.Meta.To, ClaimedAt: d.ClaimedAt, SecondsAgo: int(now.Sub(claimed).Seconds()), Stuck: sendingStuck(d, now)})
			continue
		}
		left, ok := secondsUntil(d.AutoSendAt, now)
		if !ok {
			continue
		}
		rule, _ := cfg.matchingRule(d)
		scheduled = append(scheduled, scheduledDraft{ID: d.ID, To: d.Meta.To, Channel: d.Meta.Channel, AutoSendAt: d.AutoSendAt, SecondsLeft: left, Rule: rule.describe(), ruleLocal: rule.describeLocal()})
	}
	rules := cfg.rules
	if rules == nil {
		rules = []AutosendRule{}
	}

	if asJSON {
		out, _ := json.Marshal(map[string]any{
			"enabled":       cfg.enabled,
			"delay_seconds": cfg.delay,
			"rules":         rules,
			"scheduled":     scheduled,
			"sending":       sending,
		})
		fmt.Println(string(out))
		return 0
	}
	if cfg.enabled {
		fmt.Println(T("cli.auto.on", secs(cfg.delay)))
	} else {
		fmt.Println(T("cli.auto.off", secs(cfg.delay)))
	}
	if len(rules) == 0 {
		fmt.Println(T("cli.auto.noRules"))
	} else {
		fmt.Println(T("cli.auto.rules"))
		for _, r := range rules {
			line := "  " + strings.TrimSpace(r.Kind+" "+r.Target)
			if extra := fallback(r.channelTitle(), r.Label); extra != "" {
				line += " (" + extra + ")"
			}
			fmt.Println(line)
		}
	}
	if len(scheduled) > 0 {
		fmt.Println(T("cli.auto.scheduled"))
		for _, sd := range scheduled {
			fmt.Println("  " + T("cli.auto.scheduledRow", sd.ID, sd.To, secs(sd.SecondsLeft), localClock(sd.AutoSendAt), sd.ruleLocal))
		}
	}
	if len(sending) > 0 {
		fmt.Println(T("cli.auto.sending"))
		for _, sd := range sending {
			state := T("cli.auto.inFlight")
			if sd.Stuck {
				state = T("cli.auto.stuck")
			}
			fmt.Println("  " + T("cli.auto.sendingRow", sd.ID, sd.To, secs(sd.SecondsAgo), state))
		}
	}
	return 0
}
