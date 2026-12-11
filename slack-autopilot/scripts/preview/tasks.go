package main

import (
	"database/sql"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

// A task is the work a draft implies ("please change X"), handed from the console to the main agent. It goes
// queued → running (the agent claimed it) → done or failed; the agent then rewrites the draft, which still waits
// for the user's send.
const (
	taskQueued  = "queued"
	taskRunning = "running"
	taskDone    = "done"
	taskFailed  = "failed"
)

const (
	// taskCancelledSummary is the stored summary of a task the user cancelled in the console; it is shown localized.
	taskCancelledSummary = "cancelled in the console"
	// taskQuietFor is how long a queued or running task keeps review reminders quiet for its draft; a task the agent
	// forgot (its session died) must not silence them forever.
	taskQuietFor = 4 * time.Hour
)

var (
	errTaskActive          = errors.New("already in progress")
	errTaskDraftNotPending = errors.New("not pending")
)

type Task struct {
	ID        int64  `json:"id,string"`
	DraftID   string `json:"draft_id"`
	Note      string `json:"note"`
	Status    string `json:"status"`
	Summary   string `json:"summary"`
	Window    string `json:"window"`
	CreatedAt string `json:"created_at"`
	UpdatedAt string `json:"updated_at"`
	// EmittedAt is when the listener last printed the task's event; empty means not yet.
	EmittedAt string `json:"emitted_at"`
}

// DraftTask is a draft's latest task, as draft JSON and the console show it.
type DraftTask struct {
	ID        int64  `json:"id,string"`
	Status    string `json:"status"`
	Summary   string `json:"summary"`
	Note      string `json:"note"`
	UpdatedAt string `json:"updated_at"`
	// Stale is computed when the row is read: queued or running for taskQuietFor or longer (review-nag.sh then
	// reminds about the draft again).
	Stale bool `json:"stale,omitempty"`
}

// stale reports an active task untouched for taskQuietFor or longer; timestamps are local, as nowTimestamp writes.
func (t *DraftTask) stale(now time.Time) bool {
	at, err := time.ParseInLocation(timestampLayout, t.UpdatedAt, time.Local)
	return t.active() && err == nil && now.Sub(at) >= taskQuietFor
}

func (t *DraftTask) cancelled() bool {
	return t != nil && t.Status == taskFailed && t.Summary == taskCancelledSummary
}

func (t *DraftTask) active() bool {
	return t != nil && (t.Status == taskQueued || t.Status == taskRunning)
}

// taskDetail is `task show`: the task plus the draft it was made from.
type taskDetail struct {
	Task
	DraftStatus string `json:"draft_status"`
	To          string `json:"to"`
	Question    string `json:"question"`
	Body        string `json:"body"`
}

type taskEvent struct {
	Type    string `json:"type"`
	TaskID  string `json:"task_id"`
	DraftID string `json:"draft_id"`
	Note    string `json:"note"`
}

// taskNotice is a finished task review-nag.sh has not notified yet.
type taskNotice struct {
	TaskID         string `json:"task_id"`
	DraftID        string `json:"draft_id"`
	Status         string `json:"status"`
	To             string `json:"to"`
	DraftUpdatedAt string `json:"draft_updated_at"`
}

func ensureTaskSchema(db *sql.DB) error {
	if _, err := db.Exec(`
CREATE TABLE IF NOT EXISTS tasks (
    id              INTEGER PRIMARY KEY AUTOINCREMENT,
    draft_id        TEXT NOT NULL,
    note            TEXT NOT NULL DEFAULT '',
    status          TEXT NOT NULL DEFAULT 'queued' CHECK(status IN ('queued', 'running', 'done', 'failed')),
    summary         TEXT NOT NULL DEFAULT '',
    window_target   TEXT NOT NULL DEFAULT '',
    created_at      TEXT NOT NULL DEFAULT '',
    updated_at      TEXT NOT NULL DEFAULT '',
    emitted_at      TEXT NOT NULL DEFAULT '',
    notified_status TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_tasks_draft ON tasks(draft_id, id);
CREATE INDEX IF NOT EXISTS idx_tasks_status ON tasks(status, id);
`); err != nil {
		return fmt.Errorf("create tasks: %w", err)
	}
	return nil
}

// draftTaskColumns reads a draft's latest task inside draftColumns.
const draftTaskColumns = `
	COALESCE((SELECT t.id FROM tasks t WHERE t.draft_id = drafts.id ORDER BY t.id DESC LIMIT 1), 0),
	COALESCE((SELECT t.status FROM tasks t WHERE t.draft_id = drafts.id ORDER BY t.id DESC LIMIT 1), ''),
	COALESCE((SELECT t.summary FROM tasks t WHERE t.draft_id = drafts.id ORDER BY t.id DESC LIMIT 1), ''),
	COALESCE((SELECT t.note FROM tasks t WHERE t.draft_id = drafts.id ORDER BY t.id DESC LIMIT 1), ''),
	COALESCE((SELECT t.updated_at FROM tasks t WHERE t.draft_id = drafts.id ORDER BY t.id DESC LIMIT 1), '')`

const taskColumns = `id, draft_id, note, status, summary, window_target, created_at, updated_at, emitted_at`

func scanTask(r rowScanner) (Task, error) {
	var t Task
	err := r.Scan(&t.ID, &t.DraftID, &t.Note, &t.Status, &t.Summary, &t.Window, &t.CreatedAt, &t.UpdatedAt, &t.EmittedAt)
	return t, err
}

// AddTask queues a task for a pending draft and stops the draft's countdown, as an edit does: the agent will
// rewrite the reply, so the current text must not go out meanwhile. A draft that already has a queued or running
// task is refused with errTaskActive.
func (s *Store) AddTask(draftID, note string) (Task, error) {
	var t Task
	err := s.immediateTx(func(tx dbtx) error {
		var status string
		if err := tx.QueryRow(`SELECT status FROM drafts WHERE id = ?`, draftID).Scan(&status); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return fmt.Errorf("draft not found: %s", draftID)
			}
			return err
		}
		if status != "pending" {
			return fmt.Errorf("draft %s is %s, %w: only a pending draft can get a task", draftID, status, errTaskDraftNotPending)
		}
		var activeID int64
		var activeStatus string
		err := tx.QueryRow(`
			SELECT id, status FROM tasks WHERE draft_id = ? AND status IN ('queued', 'running') ORDER BY id DESC LIMIT 1
		`, draftID).Scan(&activeID, &activeStatus)
		if err == nil {
			return fmt.Errorf("%w: task %d is %s for draft %s", errTaskActive, activeID, activeStatus, draftID)
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		now := nowTimestamp()
		res, err := tx.Exec(`
			INSERT INTO tasks(draft_id, note, status, created_at, updated_at) VALUES(?, ?, 'queued', ?, ?)
		`, draftID, note, now, now)
		if err != nil {
			return err
		}
		id, err := res.LastInsertId()
		if err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE drafts SET auto_send_cancelled = 1, auto_send_at = '' WHERE id = ?`, draftID); err != nil {
			return err
		}
		t = Task{ID: id, DraftID: draftID, Note: note, Status: taskQueued, CreatedAt: now, UpdatedAt: now}
		return nil
	})
	return t, err
}

func (s *Store) GetTask(id int64) (Task, error) {
	t, err := scanTask(s.db.QueryRow(`SELECT `+taskColumns+` FROM tasks WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return t, fmt.Errorf("task not found: %d", id)
	}
	return t, err
}

// transitionTask moves a task from one of the from states to status, with the column changes in set. It fails
// with the task's current state when it is in none of them (for example a second agent claiming it).
func (s *Store) transitionTask(id int64, from []string, status, set string, args ...any) (Task, error) {
	in := "'" + strings.Join(from, "', '") + "'"
	query := `UPDATE tasks SET status = ?, updated_at = ?` + set + ` WHERE id = ? AND status IN (` + in + `)`
	res, err := s.db.Exec(query, append(append([]any{status, nowTimestamp()}, args...), id)...)
	if err != nil {
		return Task{}, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		cur, err := s.GetTask(id)
		if err != nil {
			return Task{}, err
		}
		return cur, fmt.Errorf("task %d is %s, not %s; not changed", id, cur.Status, strings.Join(from, " or "))
	}
	return s.GetTask(id)
}

// ClaimTask takes a queued task for one agent; a second claim fails, so two agents never work on the same task.
func (s *Store) ClaimTask(id int64, window string) (Task, error) {
	return s.transitionTask(id, []string{taskQueued}, taskRunning,
		`, window_target = CASE WHEN ? = '' THEN window_target ELSE ? END`, window, window)
}

// FinishTask records the outcome (taskDone or taskFailed) and its summary.
func (s *Store) FinishTask(id int64, status, summary string) (Task, error) {
	return s.transitionTask(id, []string{taskQueued, taskRunning}, status, `, summary = ?`, summary)
}

// CancelTask is the user giving up on a task in the console: it fails with taskCancelledSummary and counts as
// notified, since the user already knows.
func (s *Store) CancelTask(id int64) (Task, error) {
	return s.transitionTask(id, []string{taskQueued, taskRunning}, taskFailed,
		`, summary = ?, notified_status = 'failed'`, taskCancelledSummary)
}

// ListTasks lists tasks oldest first. status is "all" (or empty), "active" (queued or running), or one or more
// task states separated by commas ("queued,running").
func (s *Store) ListTasks(status string) ([]Task, error) {
	var states []any
	switch status {
	case "", "all":
	case "active":
		states = []any{taskQueued, taskRunning}
	default:
		for _, st := range strings.Split(status, ",") {
			switch st = strings.TrimSpace(st); st {
			case taskQueued, taskRunning, taskDone, taskFailed:
				states = append(states, st)
			default:
				return nil, fmt.Errorf("unknown task status %q (queued|running|done|failed, comma-separated, or active|all)", st)
			}
		}
	}
	where := ""
	if len(states) > 0 {
		where = ` WHERE status IN (?` + strings.Repeat(", ?", len(states)-1) + `)`
	}
	rows, err := s.db.Query(`SELECT `+taskColumns+` FROM tasks`+where+` ORDER BY id`, states...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Task{}
	for rows.Next() {
		t, err := scanTask(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

func (s *Store) TaskDetail(id int64) (taskDetail, error) {
	t, err := s.GetTask(id)
	if err != nil {
		return taskDetail{}, err
	}
	td := taskDetail{Task: t}
	err = s.db.QueryRow(`SELECT status, recipient, question, body FROM drafts WHERE id = ?`, t.DraftID).
		Scan(&td.DraftStatus, &td.To, &td.Question, &td.Body)
	if errors.Is(err, sql.ErrNoRows) {
		td.DraftStatus, err = "missing", nil
	}
	return td, err
}

// LatestTask is the draft's most recent task in status, for the notification about that outcome.
func (s *Store) LatestTask(draftID, status string) (Task, error) {
	return scanTask(s.db.QueryRow(`
		SELECT `+taskColumns+` FROM tasks WHERE draft_id = ? AND status = ? ORDER BY id DESC LIMIT 1
	`, draftID, status))
}

// QueuedTaskEvents returns the queued tasks the listener has not printed yet; the caller marks each one with
// MarkTaskEmitted once its line is written. reset first forgets what was printed for every queued task, so a
// listener that starts again repeats requests nobody claimed.
func (s *Store) QueuedTaskEvents(reset bool) ([]Task, error) {
	if reset {
		if _, err := s.db.Exec(`UPDATE tasks SET emitted_at = '' WHERE status = 'queued' AND emitted_at <> ''`); err != nil {
			return nil, err
		}
	}
	rows, err := s.db.Query(`SELECT ` + taskColumns + ` FROM tasks WHERE status = 'queued' AND emitted_at = '' ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Task{}
	for rows.Next() {
		t, err := scanTask(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// MarkTaskEmitted records that the listener printed the task's event.
func (s *Store) MarkTaskEmitted(id int64) error {
	_, err := s.db.Exec(`UPDATE tasks SET emitted_at = ? WHERE id = ? AND status = 'queued'`, nowTimestamp(), id)
	return err
}

// NotifyDueTasks returns the done or failed tasks not notified in that state yet and records them as notified, so
// review-nag.sh announces each outcome once.
func (s *Store) NotifyDueTasks() ([]taskNotice, error) {
	const due = `t.status IN ('done', 'failed') AND t.notified_status <> t.status`
	out := []taskNotice{}
	var n int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM tasks t WHERE ` + due).Scan(&n); err != nil || n == 0 {
		return out, err
	}
	err := s.immediateTx(func(tx dbtx) error {
		rows, err := tx.Query(`
			SELECT t.id, t.draft_id, t.status, COALESCE(d.recipient, ''), COALESCE(d.updated_at, '')
			FROM tasks t LEFT JOIN drafts d ON d.id = t.draft_id
			WHERE ` + due + ` ORDER BY t.id`)
		if err != nil {
			return err
		}
		for rows.Next() {
			var id int64
			var tn taskNotice
			if err := rows.Scan(&id, &tn.DraftID, &tn.Status, &tn.To, &tn.DraftUpdatedAt); err != nil {
				rows.Close()
				return err
			}
			tn.TaskID = strconv.FormatInt(id, 10)
			out = append(out, tn)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		for _, tn := range out {
			if _, err := tx.Exec(`UPDATE tasks SET notified_status = ? WHERE id = ?`, tn.Status, tn.TaskID); err != nil {
				return err
			}
		}
		return nil
	})
	return out, err
}

func runTaskCLI(root string, args []string) int {
	fs := flag.NewFlagSet("task", flag.ContinueOnError)
	homeFlag := fs.String("home", root, "autopilot data directory")
	jsonFlag := fs.Bool("json", false, "output JSON")
	note := fs.String("note", "", "task add: the user's one-line instruction (may be empty)")
	window := fs.String("window", "", "task claim: the tmux target working on it")
	summary := fs.String("summary", "", "task done/fail: the result or failure reason (or - for stdin)")
	status := fs.String("status", "all", "task list: queued|running|done|failed (comma-separated), active or all")
	reset := fs.Bool("reset", false, "task pending-events: print every queued task again (the listener just started)")
	pos, err := parseFlagsAnyOrder(fs, args)
	if err != nil {
		return 2
	}
	if len(pos) == 0 {
		fmt.Fprintln(os.Stderr, "usage: autopilot task add|claim|done|fail|list|show|pending-events|notify-due …")
		return 2
	}
	sub := pos[0]
	var id int64
	switch sub {
	case "claim", "done", "fail", "show":
		if len(pos) != 2 {
			fmt.Fprintf(os.Stderr, "usage: autopilot task %s <task-id>\n", sub)
			return 2
		}
		if id, err = strconv.ParseInt(pos[1], 10, 64); err != nil || id <= 0 {
			fmt.Fprintf(os.Stderr, "invalid task id %q\n", pos[1])
			return 2
		}
	case "add":
		if len(pos) != 2 {
			fmt.Fprintln(os.Stderr, "usage: autopilot task add <draft-id> [--note TEXT]")
			return 2
		}
	case "list", "pending-events", "notify-due":
	default:
		fmt.Fprintf(os.Stderr, "unknown task subcommand: %s (add|claim|done|fail|list|show|pending-events|notify-due)\n", sub)
		return 2
	}
	if (sub == "done" || sub == "fail") && strings.TrimSpace(*summary) == "" {
		fmt.Fprintf(os.Stderr, "usage: autopilot task %s <task-id> --summary TEXT\n", sub)
		return 2
	}

	store, err := openCLIStore(*homeFlag)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer store.Close()

	var t Task
	switch sub {
	case "add":
		if t, err = store.AddTask(pos[1], strings.TrimSpace(*note)); err == nil && !*jsonFlag {
			fmt.Println(T("cli.task.added", t.ID, t.DraftID))
		}
	case "claim":
		if t, err = store.ClaimTask(id, *window); err == nil && !*jsonFlag {
			fmt.Println(T("cli.task.claimed", t.ID))
		}
	case "done", "fail":
		text, rerr := readStdinOrValue(*summary)
		if rerr != nil {
			fmt.Fprintln(os.Stderr, rerr)
			return 1
		}
		to, key := taskDone, "cli.task.done"
		if sub == "fail" {
			to, key = taskFailed, "cli.task.failed"
		}
		if t, err = store.FinishTask(id, to, text); err == nil && !*jsonFlag {
			fmt.Println(T(key, t.ID))
		}
	case "show":
		return printTaskDetail(store, id, *jsonFlag)
	case "list":
		return printTaskList(store, *status, *jsonFlag)
	case "pending-events":
		return printTaskEvents(store, *reset)
	case "notify-due":
		return printTaskNotices(store, *jsonFlag)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if *jsonFlag {
		_ = json.NewEncoder(os.Stdout).Encode(t)
	}
	return 0
}

func printTaskDetail(store *Store, id int64, asJSON bool) int {
	td, err := store.TaskDetail(id)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if asJSON {
		_ = json.NewEncoder(os.Stdout).Encode(td)
		return 0
	}
	fmt.Printf("task %d · %s · draft %s (%s) · %s\n", td.ID, td.Status, td.DraftID, td.DraftStatus, td.To)
	for _, f := range []struct{ label, value string }{{"note", td.Note}, {"window", td.Window}, {"summary", td.Summary}} {
		if f.value != "" {
			fmt.Printf("%s: %s\n", f.label, f.value)
		}
	}
	return 0
}

func printTaskList(store *Store, status string, asJSON bool) int {
	tasks, err := store.ListTasks(status)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if asJSON {
		_ = json.NewEncoder(os.Stdout).Encode(tasks)
		return 0
	}
	for _, t := range tasks {
		fmt.Println(joinMeta(strconv.FormatInt(t.ID, 10), t.Status, t.DraftID, t.Note))
	}
	return 0
}

// printTaskEvents prints one autopilot_task line per queued task not printed yet, marking each after it is written
// (the same lines `listen relay` puts on the listener's stdout).
func printTaskEvents(store *Store, reset bool) int {
	tasks, err := store.QueuedTaskEvents(reset)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	for _, t := range tasks {
		if _, err := os.Stdout.WriteString(taskEventLine(t)); err != nil {
			return 1
		}
		if err := store.MarkTaskEmitted(t.ID); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
	}
	return 0
}

func printTaskNotices(store *Store, asJSON bool) int {
	notices, err := store.NotifyDueTasks()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if asJSON {
		out, _ := json.Marshal(notices)
		fmt.Println(string(out))
		return 0
	}
	for _, n := range notices {
		fmt.Println(joinMeta(n.TaskID, n.Status, n.DraftID, n.To))
	}
	return 0
}
