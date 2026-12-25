package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
)

// Listener connection state, written by listen.sh through `autopilot listen state` and read by the console and
// `autopilot listen status`. Times are UTC in autoSendLayout.
const (
	stateListen        = "listen_state"
	stateListenSince   = "listen_since"
	stateListenDetail  = "listen_detail"
	stateListenPID     = "listen_pid"
	stateListenLastGap = "listen_last_gap"
	// stateListenDownSince is when the current period without a live connection was written; empty while connected.
	stateListenDownSince = "listen_down_since"
	// stateListenDownKind is how the current outage began: downDrop (the connection dropped) or downStop (the
	// listener stopped, a renewal included). The header's grace period depends on it.
	stateListenDownKind = "listen_down_kind"
	// stateListenDownNoticed is when the current outage was written; the header's grace period counts from it.
	stateListenDownNoticed = "listen_down_noticed"
	// stateListenLastChecked is the end of the last completed catch-up, set by the session (SKILL.md) through
	// `listen checked`; a deliberate stop clears it. The listener never writes it.
	stateListenLastChecked = "listen_last_checked"

	downDrop = "drop"
	downStop = "stop"

	listenConnected    = "connected"
	listenDisconnected = "disconnected"
	listenStopped      = "stopped"
	listenFailed       = "failed"
	// listenUnknown: no state was ever written (no listener has run with this version).
	listenUnknown = "unknown"
)

var listenKeys = []string{stateListen, stateListenSince, stateListenDetail, stateListenPID, stateListenLastGap,
	stateListenDownSince, stateListenDownKind, stateListenDownNoticed, stateListenLastChecked}

func validListenState(s string) bool {
	switch s {
	case listenConnected, listenDisconnected, listenStopped, listenFailed:
		return true
	}
	return false
}

// SetListenState is the single owner of the transition rules:
//   - a write from a pid that is not a running listen.sh (a dead listener's leftover writer) is ignored;
//   - a connected or disconnected record whose listener is dead is read as stopped;
//   - while the stored listener is alive, a stopped from another pid (an old listener exiting late) is ignored,
//     and another listener's writes are ordinary transitions;
//   - same state: since is kept; detail and pid are updated only when given;
//   - new state: since = now;
//   - stopped never overwrites failed (listen.sh's EXIT trap runs after a fatal error);
//   - leaving connected starts an outage when it is written: down_since = now, with its kind (drop or stop);
//   - connected clears detail and, after an outage, records it as last_gap and clears down_since.
//
// The first run ever has no outage: it starts from no state, so down_since is not set.
func (s *Store) SetListenState(state, detail string, pid int, now time.Time) error {
	if !validListenState(state) {
		return fmt.Errorf("unknown listener state %q (connected|disconnected|stopped|failed)", state)
	}
	stamp := now.UTC().Format(autoSendLayout)
	if pid != 0 && !pidAlive(pid) {
		return nil
	}
	pre, err := s.ListenStatus()
	if err != nil {
		return err
	}
	return s.immediateTx(func(tx dbtx) error {
		cur, err := readListenRaw(tx)
		if err != nil {
			return err
		}
		cur.resolve(pre.aliveCache())
		running := cur.State == listenConnected || cur.State == listenDisconnected
		if state == listenStopped && running && cur.PIDAlive && pid != 0 && pid != cur.PID {
			return nil
		}
		down, kind, noticed := cur.DownSince, cur.downKind, cur.downNoticed
		replaced := running && cur.PID > 0 && !cur.PIDAlive
		prev := cur.State
		if replaced {
			prev = listenStopped
		}
		if state == listenStopped && prev == listenFailed {
			return nil
		}

		writes := map[string]string{}
		if replaced || prev != state {
			writes[stateListen] = state
			writes[stateListenSince] = stamp
			writes[stateListenDetail] = detail
		} else if detail != "" {
			writes[stateListenDetail] = detail
		}
		if replaced && down == "" {
			// A dead listener's time of death is unknown: its outage is counted from now.
			down, kind, noticed = stamp, downStop, stamp
		}
		if state == listenConnected {
			writes[stateListenDetail] = ""
			if down != "" {
				writes[stateListenLastGap] = down + " " + stamp
			}
			down, kind, noticed = "", "", ""
		} else if prev == listenConnected {
			down, kind, noticed = stamp, downDrop, stamp
			if state == listenStopped {
				kind = downStop
			}
		}
		writes[stateListenDownSince] = down
		writes[stateListenDownKind] = kind
		writes[stateListenDownNoticed] = noticed
		if pid != 0 {
			writes[stateListenPID] = strconv.Itoa(pid)
		}
		for k, v := range writes {
			if err := writeState(tx, k, v); err != nil {
				return err
			}
		}
		return nil
	})
}

// writeState is SetState inside a transaction: an empty value deletes the key.
func writeState(tx dbtx, key, value string) error {
	if value == "" {
		_, err := tx.Exec(`DELETE FROM app_state WHERE key = ?`, key)
		return err
	}
	_, err := tx.Exec(`
		INSERT INTO app_state(key, value) VALUES(?, ?)
		ON CONFLICT(key) DO UPDATE SET value = excluded.value
	`, key, value)
	return err
}

// listenGap is the most recent period without a live connection.
type listenGap struct {
	From string `json:"from"`
	To   string `json:"to"`
}

// listenStatus is the stored listener state plus what is computed when it is read.
type listenStatus struct {
	State          string     `json:"state"`
	EffectiveState string     `json:"effective_state"`
	Since          string     `json:"since"`
	Detail         string     `json:"detail"`
	PID            int        `json:"pid"`
	PIDAlive       bool       `json:"pid_alive"`
	LastGap        *listenGap `json:"last_gap"`
	DownSince      string     `json:"down_since"`
	LastChecked    string     `json:"last_checked"`
	downKind       string     // see stateListenDownKind
	downNoticed    string     // see stateListenDownNoticed
}

// pidAlive is true only for a running listen.sh: the pid exists (EPERM means it belongs to someone else, so it
// still counts) and its command line names listen.sh, so a reused pid does not keep a dead listener alive.
func pidAlive(pid int) bool { return pidRuns(pid, "listen.sh") }

// pidRuns reports whether pid exists and its command line names script.
func pidRuns(pid int, script string) bool {
	if pid <= 0 {
		return false
	}
	if err := syscall.Kill(pid, 0); err != nil && !errors.Is(err, syscall.EPERM) {
		return false
	}
	out, err := exec.Command("ps", "-o", "command=", "-p", strconv.Itoa(pid)).Output()
	return err == nil && strings.Contains(string(out), script)
}

// ListenStatus reads the listener state and resolves its effective state.
func (s *Store) ListenStatus() (listenStatus, error) {
	st, err := readListenRaw(s.db)
	if err != nil {
		return st, err
	}
	st.resolve(pidAlive)
	return st, nil
}

// resolve decides the effective state, here only: a connected or disconnected listener that is no longer running
// (killed before its EXIT trap ran) is stopped. alive is asked only for those two states. Nothing is written here.
func (st *listenStatus) resolve(alive func(pid int) bool) {
	st.EffectiveState = st.State
	if (st.State == listenConnected || st.State == listenDisconnected) && st.PID > 0 {
		st.PIDAlive = alive(st.PID)
		if !st.PIDAlive {
			st.EffectiveState = listenStopped
		}
	}
}

// shownDetail is the detail worth showing: the cause of a disconnect or failure, or the reason a listener stopped
// (slackctl's last log line). A dead listener's stored detail is stale, and "starting" says nothing.
func (st listenStatus) shownDetail() string {
	switch {
	case st.EffectiveState == listenDisconnected, st.EffectiveState == listenFailed:
		return st.Detail
	case st.EffectiveState == listenStopped && st.State == listenStopped && st.Detail != "starting":
		return st.Detail
	}
	return ""
}

// dead reports a record whose listener died without writing stopped.
func (st listenStatus) dead() bool {
	return (st.State == listenConnected || st.State == listenDisconnected) && st.EffectiveState == listenStopped
}

// aliveCache answers pidAlive from this already-resolved status, so a transaction re-reading the same record does
// not run ps while it holds the write lock; any other pid is checked live.
func (st listenStatus) aliveCache() func(pid int) bool {
	return func(pid int) bool {
		if pid == st.PID && (st.State == listenConnected || st.State == listenDisconnected) {
			return st.PIDAlive
		}
		return pidAlive(pid)
	}
}

// readListenRaw reads every listener key in one query, without the effective state (see resolve).
func readListenRaw(q dbtx) (listenStatus, error) {
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(listenKeys)), ",")
	args := make([]any, len(listenKeys))
	for i, k := range listenKeys {
		args[i] = k
	}
	rows, err := q.Query(`SELECT key, value FROM app_state WHERE key IN (`+placeholders+`)`, args...)
	if err != nil {
		return listenStatus{}, err
	}
	vals := map[string]string{}
	for rows.Next() {
		var k, v string
		if err := rows.Scan(&k, &v); err != nil {
			rows.Close()
			return listenStatus{}, err
		}
		vals[k] = v
	}
	if err := rows.Close(); err != nil {
		return listenStatus{}, err
	}
	if err := rows.Err(); err != nil {
		return listenStatus{}, err
	}

	st := listenStatus{
		State:       vals[stateListen],
		Since:       vals[stateListenSince],
		Detail:      vals[stateListenDetail],
		DownSince:   vals[stateListenDownSince],
		LastChecked: vals[stateListenLastChecked],
		downKind:    vals[stateListenDownKind],
		downNoticed: vals[stateListenDownNoticed],
	}
	if st.State == "" {
		st.State = listenUnknown
	}
	if raw := vals[stateListenPID]; raw != "" {
		pid, err := strconv.Atoi(raw)
		if err != nil {
			return listenStatus{}, fmt.Errorf("invalid listener pid %q", raw)
		}
		st.PID = pid
	}
	if from, to, ok := strings.Cut(vals[stateListenLastGap], " "); ok {
		st.LastGap = &listenGap{From: from, To: to}
	}
	return st, nil
}

const (
	// listenDropGrace: a dropped connection shows no header tag this long; slackctl usually reconnects on its own
	// within seconds, and a tag that flashes for such a blip is noise.
	listenDropGrace = 10 * time.Second
	// listenStopGrace: an outage that began with a stop shows no tag this long, so the stop and restart of a routine
	// renewal (every 30 minutes) does not flash the header.
	listenStopGrace = 60 * time.Second
)

// inGrace reports whether the header still hides the current outage: counted from when it was written, for
// listenDropGrace after a drop and listenStopGrace otherwise.
func (st listenStatus) inGrace(now time.Time) bool {
	from := st.downNoticed
	if from == "" {
		from = st.DownSince
	}
	if from == "" {
		from = st.Since
	}
	t, err := time.Parse(autoSendLayout, from)
	if err != nil {
		return false
	}
	grace := listenStopGrace
	if st.downKind == downDrop {
		grace = listenDropGrace
	}
	return now.Sub(t) < grace
}

// listenClock shows a stored UTC time as local wall-clock time (with seconds when withSec), prefixed with the date
// when it is not today.
func listenClock(at string, now time.Time, withSec bool) string {
	t, err := time.Parse(autoSendLayout, at)
	if err != nil {
		return at
	}
	return clockText(t, now, withSec)
}

// clockText is t as local wall-clock time (with seconds when withSec), prefixed with the date when it is not today.
func clockText(t, now time.Time, withSec bool) string {
	t, now = t.Local(), now.Local()
	layout := "15:04"
	if withSec {
		layout = "15:04:05"
	}
	if t.Year() != now.Year() || t.YearDay() != now.YearDay() {
		layout = "01-02 " + layout
	}
	return t.Format(layout)
}

// downSince is how long the listener has been without a connection: from down_since, or from since on a first run
// that never connected.
func (st listenStatus) downSince(now time.Time) time.Duration {
	from := st.DownSince
	if from == "" {
		from = st.Since
	}
	t, err := time.Parse(autoSendLayout, from)
	if err != nil {
		return 0
	}
	return max(0, now.Sub(t))
}

// downFor is downSince as text, in whole minutes once it passes one.
func (st listenStatus) downFor(now time.Time) string {
	sec := int(st.downSince(now).Seconds())
	if sec >= 60 {
		sec -= sec % 60
	}
	return formatInterval(sec)
}

// gapEnds formats last_gap's ends; when both fall in the same minute they carry seconds, so it never reads
// "23:26–23:26". Empty when there is no gap.
func (st listenStatus) gapEnds(now time.Time) (from, to string) {
	if st.LastGap == nil {
		return "", ""
	}
	withSec := false
	f, ferr := time.Parse(autoSendLayout, st.LastGap.From)
	t, terr := time.Parse(autoSendLayout, st.LastGap.To)
	if ferr == nil && terr == nil && f.Truncate(time.Minute).Equal(t.Truncate(time.Minute)) {
		withSec = true
	}
	from = listenClock(st.LastGap.From, now, withSec)
	// The end carries a date only when it is on another day than the start and is not today.
	to = listenClock(st.LastGap.To, now, withSec)
	if ferr == nil && terr == nil && sameDay(f, t) {
		to = listenClock(st.LastGap.To, t, withSec)
	}
	return from, to
}

func sameDay(a, b time.Time) bool {
	a, b = a.Local(), b.Local()
	return a.Year() == b.Year() && a.YearDay() == b.YearDay()
}

func (st listenStatus) gapText(now time.Time) string {
	if st.LastGap == nil {
		return ""
	}
	from, to := st.gapEnds(now)
	return T("listen.lastGap", from, to)
}

// line is the one-line human status printed by `autopilot listen status`, in the console's words.
func (st listenStatus) line(now time.Time) string {
	value, _ := st.settingsStatus(now)
	parts := []string{value}
	if d := st.shownDetail(); d != "" {
		parts = append(parts, d)
	}
	if g := st.gapText(now); g != "" {
		parts = append(parts, g)
	}
	return T("listen.line", strings.Join(parts, " · "))
}

// alertStyle colours the listener state when it is not connected: failed is an error, the rest a warning.
func (st listenStatus) alertStyle() lipgloss.Style {
	if st.EffectiveState == listenFailed {
		return styleStatusErr
	}
	return styleStatusWarn
}

// headerTag is the console header warning; empty while connected, when no listener has run, and while an outage
// is still in its grace period (see inGrace).
func (st listenStatus) headerTag(now time.Time) string {
	switch st.EffectiveState {
	case listenDisconnected:
		if st.inGrace(now) {
			return ""
		}
		if st.downSince(now) < time.Minute {
			return T("header.listenReconnecting")
		}
		return T("header.listenDown", st.downFor(now))
	case listenStopped:
		if st.inGrace(now) {
			return ""
		}
		return T("header.listenStopped")
	case listenFailed:
		return T("header.listenFailed")
	}
	return ""
}

// headerRow is the top row: title, then the listener tag two spaces after it, and the right meta. The tag and the
// title are never cut; when the row cannot hold everything, right-meta parts are dropped from the end, one whole
// part at a time. Without a tag the row is exactly what renderHeaderRow makes of the full meta.
func headerRow(title string, st listenStatus, metaParts []string, now time.Time, width int) string {
	tag := st.headerTag(now)
	if tag == "" {
		return renderHeaderRow(title, styleHeaderMeta.Render(strings.Join(metaParts, " · ")), width)
	}
	left := title + "  " + st.alertStyle().Render(tag)
	room := innerWidth(width) - ansi.StringWidth(left) - 2
	for len(metaParts) > 0 && ansi.StringWidth(strings.Join(metaParts, " · ")) > room {
		metaParts = metaParts[:len(metaParts)-1]
	}
	right := ""
	if len(metaParts) > 0 {
		right = styleHeaderMeta.Render(strings.Join(metaParts, " · "))
	}
	return renderHeaderRow(left, right, width)
}

// syncListen re-reads the listener state written by listen.sh. A dead listener's time of death is unknown, so the
// console remembers (in memory only, for display) when it first saw it dead and starts the stop grace from then.
func (m *model) syncListen() {
	st, err := m.store.ListenStatus()
	if err != nil {
		m.status = "✕ " + T("status.loadListenFailed", err)
		return
	}
	if st.dead() {
		if m.deadPID != st.PID {
			m.deadPID, m.deadSeen = st.PID, time.Now()
		}
		st.downKind, st.downNoticed = downStop, m.deadSeen.UTC().Format(autoSendLayout)
	} else {
		m.deadPID = 0
	}
	m.listen = st
}

// settingsStatus is the Status row's value and style on the Settings page.
func (st listenStatus) settingsStatus(now time.Time) (string, lipgloss.Style) {
	switch st.EffectiveState {
	case listenConnected:
		return T("settings.listenConnected", listenClock(st.Since, now, false)), styleHeading
	case listenDisconnected:
		if st.downSince(now) < time.Minute {
			return T("settings.listenReconnecting"), st.alertStyle()
		}
		return T("settings.listenOffline", st.downFor(now)), st.alertStyle()
	case listenStopped:
		return T("settings.listenStopped"), st.alertStyle()
	case listenFailed:
		return T("settings.listenFailed"), st.alertStyle()
	}
	return T("settings.listenNever"), styleRowMeta
}

// listenCauseLines is how many lines the Cause text may take on the Settings page.
const listenCauseLines = 3

// listenInfoLines is the Settings page's read-only listener section, laid out like the other sections: a heading,
// then label/value rows that take no cursor. The cause sits under its own label, indented past the label column
// and dimmed, so it does not read as another label.
func (m model) listenInfoLines(now time.Time) []string {
	st := m.listen
	lines := []string{padLeftLine(styleHeaderTitle.Render(T("settings.listener")), m.width)}
	value, style := st.settingsStatus(now)
	lines = append(lines, settingLine(T("settings.listenStatus"), value, style, false, m.width))
	if from, to := st.gapEnds(now); from != "" {
		lines = append(lines, settingLine(T("settings.listenGap"), from+"–"+to, styleHeading, false, m.width))
	}
	if detail := st.shownDetail(); detail != "" {
		lines = append(lines, settingLine(T("settings.listenCause"), "", styleHeading, false, m.width))
		w := innerWidth(m.width) - 4
		cause := strings.Split(ansi.Wrap(detail, w, ""), "\n")
		if len(cause) > listenCauseLines {
			cause = cause[:listenCauseLines]
			cause[listenCauseLines-1] = ansi.Truncate(cause[listenCauseLines-1], w-1, "") + "…"
		}
		for _, l := range cause {
			lines = append(lines, padLeftLine("    "+styleRowMeta.Render(l), m.width))
		}
	}
	return lines
}

func runListenCLI(root string, args []string) int {
	if len(args) > 0 && args[0] == "relay" {
		return runListenRelay(root, args[1:])
	}
	fs := flag.NewFlagSet("listen", flag.ContinueOnError)
	homeFlag := fs.String("home", root, "autopilot data directory")
	detail := fs.String("detail", "", "latest error text")
	pid := fs.Int("pid", 0, "pid of listen.sh")
	jsonFlag := fs.Bool("json", false, "output JSON")
	atFlag := fs.String("at", "", "checked: UTC time the last catch-up covered (2006-01-02T15:04:05Z)")
	clearFlag := fs.Bool("clear", false, "checked: forget the last catch-up (a deliberate stop)")
	pos, err := parseFlagsAnyOrder(fs, args)
	if err != nil {
		return 2
	}
	sub := "status"
	if len(pos) > 0 {
		sub = pos[0]
	}
	switch sub {
	case "state":
		if len(pos) < 2 || !validListenState(pos[1]) {
			fmt.Fprintln(os.Stderr, "usage: autopilot listen state <connected|disconnected|stopped|failed> [--detail text] [--pid N]")
			return 2
		}
		if *pid < 0 {
			fmt.Fprintln(os.Stderr, "--pid must be a process ID, or 0 to keep the stored one")
			return 2
		}
	case "checked":
		_, perr := time.Parse(autoSendLayout, *atFlag)
		if (*atFlag == "") == !*clearFlag || (*atFlag != "" && perr != nil) {
			fmt.Fprintln(os.Stderr, "usage: autopilot listen checked --at <UTC time, e.g. 2026-01-02T03:04:05Z> | --clear")
			return 2
		}
	case "status":
	default:
		fmt.Fprintf(os.Stderr, "unknown listen subcommand: %s (state|checked|status)\n", sub)
		return 2
	}

	store, err := openCLIStore(*homeFlag)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer store.Close()

	now := time.Now()
	switch sub {
	case "state":
		err = store.SetListenState(pos[1], strings.TrimSpace(*detail), *pid, now)
	case "checked":
		err = store.SetState(stateListenLastChecked, *atFlag) // empty (--clear) deletes the key
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "save failed: %v\n", err)
		return 1
	}
	st, err := store.ListenStatus()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if *jsonFlag {
		out, _ := json.Marshal(st)
		fmt.Println(string(out))
		return 0
	}
	fmt.Println(st.line(now))
	return 0
}
