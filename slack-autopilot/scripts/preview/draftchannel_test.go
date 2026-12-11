package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
)

func cacheNames(t *testing.T, store *Store, names map[string]string) {
	t.Helper()
	if err := store.SetChannelNames(names); err != nil {
		t.Fatal(err)
	}
}

func addSentDraft(t *testing.T, store *Store, to, channel string) Draft {
	t.Helper()
	d, err := store.AddDraft(Draft{Topic: "done", Body: "sent to " + to, Status: "sent", SentTS: "1.2", Meta: DraftMeta{To: to, Channel: channel}})
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// bodyHeader is the body title row: the one carrying "Reply".
func bodyHeader(view string) string { return lineWith(view, T("body.reply")) }

func TestRuleChannelNamesMoveIntoCache(t *testing.T) {
	root := t.TempDir()
	db, err := sql.Open("sqlite", filepath.Join(root, "autopilot.db"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`
CREATE TABLE autosend_rules (
    kind       TEXT NOT NULL CHECK(kind IN ('user', 'channel', 'all')),
    target     TEXT NOT NULL DEFAULT '',
    label      TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL DEFAULT '',
    channel_name TEXT NOT NULL DEFAULT '',
    PRIMARY KEY(kind, target)
);
INSERT INTO autosend_rules (kind, target, label, channel_name) VALUES ('channel', 'C0000000001', 'Bob', 'release-train');
INSERT INTO autosend_rules (kind, target, label, channel_name) VALUES ('channel', 'G0000000003', '', '');
`); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()

	store, err := openStore(root)
	if err != nil {
		t.Fatal(err)
	}
	if r := storedRule(t, store, "channel", channelID); r.ChannelName != "release-train" || r.Label != "Bob" {
		t.Fatalf("the old rule's name should come through the cache: %+v", r)
	}
	addDraft(t, store, "Carol", "", channelID)
	m := sized(newModel(store, nil), 80, 24)
	if h := bodyHeader(screen(t, m, 80, 24)); !strings.HasSuffix(strings.TrimSpace(h), "#release-train") {
		t.Fatalf("a draft in the rule's channel shares the migrated name: %q", h)
	}

	// Names now go only to the cache; a renamed channel is not reverted by the copy on the next open.
	cacheNames(t, store, map[string]string{channelID: "release-train-2", groupID: "mpdm-a--b-1"})
	var col string
	if err := store.db.QueryRow(`SELECT channel_name FROM autosend_rules WHERE target = ?`, groupID).Scan(&col); err != nil || col != "" {
		t.Fatalf("autosend_rules.channel_name is no longer written, got %q (%v)", col, err)
	}
	_ = store.Close()
	store, err = openStore(root)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if a, b := storedRule(t, store, "channel", channelID).ChannelName, storedRule(t, store, "channel", groupID).ChannelName; a != "release-train-2" || b != "mpdm-a--b-1" {
		t.Fatalf("reopen should keep the cached names, got %q %q", a, b)
	}
}

func TestLookupCachesEveryListedName(t *testing.T) {
	store := newTestStore(t)
	channelListSlackctl(t, knownChannels("release-train"))
	addDraft(t, store, "Carol", "", channelID)
	addSentDraft(t, store, "Dana", groupID)
	if _, code := captureStdout(t, func() int {
		return runAutosendCLI(store.root, []string{"add", "channel", channelID, "--json"})
	}); code != 0 {
		t.Fatalf("add exit %d", code)
	}
	m := press(sized(newModel(store, nil), 80, 24), "l")
	if h := bodyHeader(screen(t, m, 80, 24)); !strings.HasSuffix(strings.TrimSpace(h), "#mpdm-a--b-1") {
		t.Fatalf("the CLI lookup should also name the sent draft's channel: %q", h)
	}
}

func TestBackfillNamesDraftChannelsOncePerSession(t *testing.T) {
	store := newTestStore(t)
	log := channelListSlackctl(t, knownChannels("release-train"))
	addDraft(t, store, "Carol", "", channelID)
	addDraft(t, store, "Bob", "", dmID)
	addSentDraft(t, store, "Dana", groupID)

	m := sized(newModel(store, nil), 80, 24)
	var start tea.Msg
	for _, msg := range runBatch(m.Init()) {
		if _, ok := msg.(backfillNamesMsg); ok {
			start = msg
		}
	}
	if start == nil {
		t.Fatal("the console should ask for the backfill when it starts")
	}
	if h := bodyHeader(screen(t, m, 80, 24)); !strings.Contains(h, channelID) {
		t.Fatalf("before the backfill the header shows the ID: %q", h)
	}
	m, cmd := keyCmdMsg(m, start)
	if cmd == nil {
		t.Fatal("unnamed draft channels should start a backfill, with no rules at all")
	}
	m = update(m, cmd())
	if h := bodyHeader(screen(t, m, 80, 24)); !strings.Contains(h, "#release-train") {
		t.Fatalf("the backfill should name the pending draft's channel: %q", h)
	}
	m = press(m, "l")
	if h := bodyHeader(screen(t, m, 80, 24)); !strings.Contains(h, "#mpdm-a--b-1") {
		t.Fatalf("the backfill also covers drafts in other tabs: %q", h)
	}

	addDraft(t, store, "Erin", "", "C0000000555")
	m = press(m, "l", "l")
	if _, cmd = keyCmd(m, ","); cmd != nil {
		t.Fatal("the backfill runs at most once per session")
	}
	if n := callCount(t, log); n != 1 {
		t.Fatalf("one listing per session, got %d", n)
	}

	// A new session with every channel named (and DMs, which have none) looks nothing up.
	cacheNames(t, store, map[string]string{"C0000000555": "ops"})
	if _, cmd := keyCmdMsg(sized(newModel(store, nil), 80, 24), backfillNamesMsg{}); cmd != nil {
		t.Fatal("nothing left to name: no lookup")
	}
}

func keyCmdMsg(m model, msg tea.Msg) (model, tea.Cmd) {
	u, cmd := m.Update(msg)
	return u.(model), cmd
}

func TestDraftChannelNameInHeaderRowGroupAndSearch(t *testing.T) {
	const w, h = 80, 24
	store := newTestStore(t)
	d, err := store.AddDraft(Draft{Topic: "deploy", Body: "on it", Meta: DraftMeta{To: "Carol", Channel: channelID, ThreadTS: "1.2"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SetState(stateGroupMode, "channel"); err != nil {
		t.Fatal(err)
	}
	ts := shortTime(d)

	m := sized(newModel(store, nil), w, h)
	view := screen(t, m, w, h)
	mustContain(t, bodyHeader(view), "header without name", channelID+" · "+T("kind.channel")+" · "+T("kind.thread"))
	mustContain(t, view, "without name", "deploy · "+T("kind.channel")+" · "+T("kind.thread")+" · "+ts, channelID+" · 1")
	if m = press(m, "/", "release"); !strings.Contains(screen(t, m, w, h), T("list.noMatch.pending", "release")) {
		t.Fatal("search must not match a name that is not known")
	}
	m = press(m, "esc")

	cacheNames(t, store, map[string]string{channelID: "release-train"})
	m = press(m, "r")
	view = screen(t, m, w, h)
	mustContain(t, bodyHeader(view), "header with name", "#release-train · "+T("kind.thread"))
	if strings.Contains(bodyHeader(view), channelID) {
		t.Fatalf("the name replaces the ID in the header: %q", bodyHeader(view))
	}
	mustContain(t, view, "with name", "deploy · #release-train · "+T("kind.thread")+" · "+ts, "#release-train · 1")
	for _, q := range []string{"release", "#release-tr"} {
		mm := press(m, "/", q)
		if v := screen(t, mm, w, h); !strings.Contains(v, "1  Carol") {
			t.Fatalf("search %q should match the channel name:\n%s", q, v)
		}
	}
}

func TestDMThreadReplyKeepsDM(t *testing.T) {
	const w, h = 80, 24
	store := newTestStore(t)
	d, err := store.AddDraft(Draft{Topic: "t", Body: "on it", Meta: DraftMeta{To: "Bob", Channel: dmID, ThreadTS: "1.2"}})
	if err != nil {
		t.Fatal(err)
	}
	m := sized(newModel(store, nil), w, h)
	view := screen(t, m, w, h)
	mustContain(t, view, "row", "t · "+T("kind.dm")+" · "+T("kind.thread")+" · "+shortTime(d))
	mustContain(t, bodyHeader(view), "header", dmID+" · "+T("kind.dm")+" · "+T("kind.thread"))
	long := strings.Repeat("x", 60)
	tight := Draft{Topic: long, Meta: DraftMeta{Channel: dmID, ThreadTS: "1.2", Created: d.Meta.Created}}
	if row := draftSubline(tight, 70); row != long+" · "+shortTime(tight) {
		t.Fatalf("a tight row without a name drops the kind and keeps the time: %q", row)
	}
	if err := store.SetState(stateGroupMode, "kind"); err != nil {
		t.Fatal(err)
	}
	view = screen(t, sized(newModel(store, nil), w, h), w, h)
	mustHaveLine(t, view, "grouped by kind", T("kind.dm")+" · 1")
	for _, line := range strings.Split(view, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), T("kind.thread")+" · ") {
			t.Fatalf("a thread reply is not a group of its own:\n%s", view)
		}
	}
}

func TestDMDraftIgnoresChannelNames(t *testing.T) {
	const w, h = 80, 24
	store := newTestStore(t)
	d := addDraft(t, store, "Bob", "", dmID)
	cacheNames(t, store, map[string]string{dmID: "not-a-channel"})
	if err := store.SetState(stateGroupMode, "channel"); err != nil {
		t.Fatal(err)
	}
	view := screen(t, sized(newModel(store, nil), w, h), w, h)
	if strings.Contains(view, "not-a-channel") {
		t.Fatalf("a 1:1 DM never shows a name:\n%s", view)
	}
	mustContain(t, view, "DM", "t · "+T("kind.dm")+" · "+shortTime(d), dmID+" · 1")
	if hd := bodyHeader(view); !strings.HasSuffix(strings.TrimSpace(hd), dmID) {
		t.Fatalf("the DM header keeps the ID: %q", hd)
	}
}

func TestDraftJSONUnchangedByChannelName(t *testing.T) {
	store := newTestStore(t)
	addDraft(t, store, "Carol", "", channelID)
	cacheNames(t, store, map[string]string{channelID: "release-train"})
	out, code := captureStdout(t, func() int { return runCLI(store.root, []string{"draft", "list", "--json"}) })
	if code != 0 {
		t.Fatalf("draft list exit %d:\n%s", code, out)
	}
	var drafts []map[string]any
	if err := json.Unmarshal([]byte(out), &drafts); err != nil || len(drafts) != 1 {
		t.Fatalf("%v:\n%s", err, out)
	}
	if strings.Contains(out, "release-train") || strings.Contains(out, "channel_name") {
		t.Fatalf("draft JSON keeps its fields:\n%s", out)
	}
}

// TestLongDraftChannelNameFits80x24: a 40-character CJK name is cut, not overflowing, in the pending and sent tabs
// and the by-channel grouping in every language; the kind word in the header, the row's time and the group count stay.
func TestLongDraftChannelNameFits80x24(t *testing.T) {
	const w, h = 80, 24
	long := strings.Repeat("频", 40)
	for _, l := range languages {
		t.Run(l.code, func(t *testing.T) {
			store := newTestStore(t)
			p, err := store.AddDraft(Draft{Topic: "release-check", Body: "on it", Meta: DraftMeta{To: "Carol", Channel: channelID, ThreadTS: "1.2"}})
			if err != nil {
				t.Fatal(err)
			}
			s := addSentDraft(t, store, "Dana", groupID)
			cacheNames(t, store, map[string]string{channelID: long, groupID: long})
			useLanguage(t, store, l.code)
			m := sized(newModel(store, nil), w, h)

			for tab, d := range []Draft{p, s} {
				view := screen(t, m, w, h)
				wantEnd := []string{"… · " + T("kind.thread"), "…"}[tab]
				if hd := strings.TrimSpace(bodyHeader(view)); !strings.Contains(hd, "#频频") || !strings.HasSuffix(hd, wantEnd) {
					t.Fatalf("tab %d: header should cut the name and end with %q: %q", tab, wantEnd, hd)
				}
				row := lineWith(view, d.Topic+" · #频")
				if !strings.Contains(row, "…") || !strings.HasSuffix(strings.TrimRight(row, " "), " · "+shortTime(d)) {
					t.Fatalf("tab %d: row should cut the name and keep the time: %q\n%s", tab, row, view)
				}
				m = press(m, "l")
			}

			m = press(m, "l", "m", "m", "m", "m")
			view := screen(t, m, w, h)
			if head := lineWith(view, "#频频"); !strings.Contains(head, "…") || !strings.HasSuffix(strings.TrimRight(head, " "), " · 1") {
				t.Fatalf("group heading should cut the name and keep the count: %q\n%s", head, view)
			}
		})
	}
}

func TestStaleChannelNamesAreListedAgain(t *testing.T) {
	store := newTestStore(t)
	addDraft(t, store, "Bob", bobID, "C0000000001")
	if err := store.SetChannelNames(map[string]string{"C0000000001": "old-name"}); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if need, err := store.NeedsChannelNames(now); err != nil || need {
		t.Fatalf("a fresh name needs no listing, got %v %v", need, err)
	}
	if need, err := store.NeedsChannelNames(now.Add(channelNamesMaxAge + time.Minute)); err != nil || !need {
		t.Fatalf("a name older than a day should be listed again to pick up renames, got %v %v", need, err)
	}
}

func TestOpenDoesNotWaitForWriteLockWhenNothingToCopy(t *testing.T) {
	dir := t.TempDir()
	first, err := openStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	conn, err := first.db.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := conn.ExecContext(context.Background(), "BEGIN IMMEDIATE"); err != nil {
		t.Fatal(err)
	}
	defer conn.ExecContext(context.Background(), "ROLLBACK")

	start := time.Now()
	second, err := openStore(dir)
	if err != nil {
		t.Fatalf("opening while another process writes should not fail: %v", err)
	}
	second.Close()
	if took := time.Since(start); took > 2*time.Second {
		t.Fatalf("open waited %s for the write lock although there was nothing to copy", took)
	}
}
