package main

import (
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
)

const (
	aliceID   = "U0000000001"
	bobID     = "U0000000002"
	channelID = "C0000000001"
	dmID      = "D0000000001"
)

func newTestStore(t *testing.T) *Store {
	t.Helper()
	store, err := openStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	return store
}

func addDraft(t *testing.T, store *Store, to, user, channel string) Draft {
	t.Helper()
	d, err := store.AddDraft(Draft{Topic: "t", Body: "reply to " + to, Meta: DraftMeta{To: to, RecipientUser: user, Channel: channel}})
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func mustGet(t *testing.T, store *Store, id string) Draft {
	t.Helper()
	d, err := store.GetDraft(id)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// makeDue moves a draft's countdown into the past, as if the delay had elapsed.
func makeDue(t *testing.T, store *Store, id string) {
	t.Helper()
	setAutoSendAt(t, store, id, time.Now().Add(-time.Second))
}

// ageClaim moves a draft's claim time into the past, as if its sender had been gone for age.
func ageClaim(t *testing.T, store *Store, id string, age time.Duration) {
	t.Helper()
	at := time.Now().Add(-age).UTC().Format(autoSendLayout)
	if _, err := store.db.Exec(`UPDATE drafts SET claimed_at = ? WHERE id = ?`, at, id); err != nil {
		t.Fatal(err)
	}
}

func setAutoSendAt(t *testing.T, store *Store, id string, at time.Time) {
	t.Helper()
	past := at.UTC().Format(autoSendLayout)
	if _, err := store.db.Exec(`UPDATE drafts SET auto_send_at = ? WHERE id = ?`, past, id); err != nil {
		t.Fatal(err)
	}
}

// recordingSlackctl installs a fake slackctl that logs each posted body and prints a success response.
func recordingSlackctl(t *testing.T, extra string) string {
	t.Helper()
	log := filepath.Join(t.TempDir(), "calls.log")
	fakeSlackctl(t, `echo "$4" >> '`+log+`'
`+extra+`
echo '{"ok":true,"ts":"1.2"}'
`)
	return log
}

func callCount(t *testing.T, log string) int {
	t.Helper()
	raw, err := os.ReadFile(log)
	if os.IsNotExist(err) {
		return 0
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.Count(string(raw), "\n")
}

// hasCountdown matches a countdown that may read 59 when the test crosses a second boundary.
func hasCountdown(text, pattern string) bool {
	return regexp.MustCompile(strings.ReplaceAll(regexp.QuoteMeta(pattern), "60s", "(59|60)s")).MatchString(text)
}

func captureStdout(t *testing.T, fn func() int) (string, int) {
	t.Helper()
	return captureFile(t, &os.Stdout, fn)
}

// captureFile runs fn with *f (os.Stdout or os.Stderr) redirected to a pipe and returns what fn wrote there.
func captureFile(t *testing.T, f **os.File, fn func() int) (string, int) {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	orig := *f
	*f = w
	code := fn()
	*f = orig
	_ = w.Close()
	out, _ := io.ReadAll(r)
	return string(out), code
}

func TestAutosendRuleMatching(t *testing.T) {
	dm := Draft{Meta: DraftMeta{Channel: dmID, RecipientUser: aliceID}}
	thread := Draft{Meta: DraftMeta{Channel: channelID, RecipientUser: aliceID, ThreadTS: "1.2"}}
	unknown := Draft{Meta: DraftMeta{Channel: channelID}}
	cases := []struct {
		rule AutosendRule
		d    Draft
		want bool
	}{
		{AutosendRule{Kind: "user", Target: aliceID}, dm, true},
		{AutosendRule{Kind: "user", Target: aliceID}, thread, true},
		{AutosendRule{Kind: "user", Target: bobID}, dm, false},
		{AutosendRule{Kind: "user", Target: ""}, unknown, false},
		{AutosendRule{Kind: "channel", Target: channelID}, thread, true},
		{AutosendRule{Kind: "channel", Target: channelID}, dm, false},
		{AutosendRule{Kind: "channel", Target: dmID}, dm, true},
		{AutosendRule{Kind: "all"}, unknown, true},
	}
	for i, c := range cases {
		if got := c.rule.matches(c.d); got != c.want {
			t.Fatalf("case %d: %+v matches %+v = %v, want %v", i, c.rule, c.d.Meta, got, c.want)
		}
	}
}

func TestAddDraftSchedulesOnlyMatchingDrafts(t *testing.T) {
	store := newTestStore(t)
	if _, err := store.AddAutosendRule("user", aliceID, "Alice"); err != nil {
		t.Fatal(err)
	}
	before := time.Now()
	alice := addDraft(t, store, "Alice", aliceID, channelID)
	bob := addDraft(t, store, "Bob", bobID, dmID)

	left, ok := secondsUntil(mustGet(t, store, alice.ID).AutoSendAt, before)
	if !ok || left < 59 || left > 61 {
		t.Fatalf("Alice's thread reply should be scheduled ~60 s out, got %d (ok=%v)", left, ok)
	}
	if got := mustGet(t, store, bob.ID).AutoSendAt; got != "" {
		t.Fatalf("Bob has no rule, expected no schedule, got %q", got)
	}

	if _, err := store.SetAutosendEnabled(false); err != nil {
		t.Fatal(err)
	}
	if got := addDraft(t, store, "Alice", aliceID, dmID).AutoSendAt; got != "" {
		t.Fatalf("auto-send off: new draft must not be scheduled, got %q", got)
	}
}

func TestRulesAndSwitchReevaluatePendingDrafts(t *testing.T) {
	store := newTestStore(t)
	alice := addDraft(t, store, "Alice", aliceID, channelID)
	bob := addDraft(t, store, "Bob", bobID, dmID)
	scheduled := func(id string) string { return mustGet(t, store, id).AutoSendAt }

	if scheduled(alice.ID) != "" || scheduled(bob.ID) != "" {
		t.Fatalf("no rules: nothing should be scheduled")
	}
	if _, err := store.AddAutosendRule("channel", channelID, ""); err != nil {
		t.Fatal(err)
	}
	if scheduled(alice.ID) == "" || scheduled(bob.ID) != "" {
		t.Fatalf("channel rule should schedule only the draft in %s", channelID)
	}

	first := scheduled(alice.ID)
	if err := store.SetAutosendDelay(300); err != nil {
		t.Fatal(err)
	}
	if _, err := store.AddAutosendRule("all", "", ""); err != nil {
		t.Fatal(err)
	}
	if scheduled(alice.ID) != first {
		t.Fatalf("changing the delay must not move an existing schedule: %q → %q", first, scheduled(alice.ID))
	}
	if left, _ := secondsUntil(scheduled(bob.ID), time.Now()); left < 290 {
		t.Fatalf("new schedule should use the new 300 s delay, got %d", left)
	}

	if _, err := store.SetAutosendEnabled(false); err != nil {
		t.Fatal(err)
	}
	if scheduled(alice.ID) != "" || scheduled(bob.ID) != "" {
		t.Fatalf("off should clear all countdowns")
	}
	if _, err := store.SetAutosendEnabled(true); err != nil {
		t.Fatal(err)
	}
	if scheduled(alice.ID) == "" || scheduled(bob.ID) == "" {
		t.Fatalf("on should schedule matching drafts again")
	}

	if _, err := store.RemoveAutosendRule("all", ""); err != nil {
		t.Fatal(err)
	}
	if scheduled(alice.ID) == "" || scheduled(bob.ID) != "" {
		t.Fatalf("removing 'all' should keep the channel match and clear Bob")
	}
	if _, err := store.RemoveAutosendRule("all", ""); err == nil {
		t.Fatalf("removing a missing rule should fail")
	}
	if _, err := store.AddAutosendRule("user", "alice", ""); err == nil {
		t.Fatalf("invalid user ID should be rejected")
	}
	if _, err := store.AddAutosendRule("channel", aliceID, ""); err == nil {
		t.Fatalf("a user ID is not a channel ID")
	}
}

func TestEditAndCancelStopTheCountdown(t *testing.T) {
	store := newTestStore(t)
	if _, err := store.AddAutosendRule("all", "", ""); err != nil {
		t.Fatal(err)
	}
	a := addDraft(t, store, "Alice", aliceID, dmID)
	b := addDraft(t, store, "Bob", bobID, dmID)

	if code := runDraftCLI(store.root, []string{"update", a.ID, "--evidence", "checked"}); code != 0 {
		t.Fatalf("draft update exit %d", code)
	}
	if mustGet(t, store, a.ID).AutoSendAt == "" {
		t.Fatalf("updating evidence only should keep the countdown")
	}
	if code := runDraftCLI(store.root, []string{"update", a.ID, "--body", "new text"}); code != 0 {
		t.Fatalf("draft update exit %d", code)
	}
	if got := mustGet(t, store, a.ID); got.AutoSendAt != "" || !got.AutoSendCancelled {
		t.Fatalf("editing the body must cancel auto-send, got at=%q cancelled=%v", got.AutoSendAt, got.AutoSendCancelled)
	}

	if code := runAutosendCLI(store.root, []string{"cancel", b.ID}); code != 0 {
		t.Fatalf("autosend cancel exit %d", code)
	}
	if _, err := store.AddAutosendRule("user", aliceID, ""); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{a.ID, b.ID} {
		if got := mustGet(t, store, id).AutoSendAt; got != "" {
			t.Fatalf("a cancelled draft must stay unscheduled after re-evaluation, %s got %q", id, got)
		}
	}
}

func TestDueSendsOnlyDueDrafts(t *testing.T) {
	store := newTestStore(t)
	log := recordingSlackctl(t, "")
	if _, err := store.AddAutosendRule("all", "", ""); err != nil {
		t.Fatal(err)
	}
	due := addDraft(t, store, "Alice", aliceID, dmID)
	later := addDraft(t, store, "Bob", bobID, dmID)
	manual := addDraft(t, store, "Carol", "", dmID)
	if _, _, err := store.CancelAutoSend(manual.ID); err != nil {
		t.Fatal(err)
	}
	makeDue(t, store, due.ID)

	results, err := store.SendDueDrafts(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 1 || !results[0].OK || results[0].ID != due.ID || results[0].TS != "1.2" {
		t.Fatalf("expected exactly the due draft to be sent, got %+v", results)
	}
	if got := mustGet(t, store, due.ID); got.Status != "sent" || got.SentTS != "1.2" {
		t.Fatalf("due draft should be sent, got %s", got.Status)
	}
	for _, id := range []string{later.ID, manual.ID} {
		if got := mustGet(t, store, id).Status; got != "pending" {
			t.Fatalf("%s should still be pending, got %s", id, got)
		}
	}
	if n := callCount(t, log); n != 1 {
		t.Fatalf("slackctl should run once, ran %d times", n)
	}

	out, code := captureStdout(t, func() int { return runAutosendCLI(store.root, []string{"due"}) })
	if code != 0 || strings.TrimSpace(out) != "" {
		t.Fatalf("nothing due: expected empty output, got %q (exit %d)", out, code)
	}
}

func TestClaimPreventsSecondSend(t *testing.T) {
	store := newTestStore(t)
	log := recordingSlackctl(t, "sleep 0.5")
	if _, err := store.AddAutosendRule("all", "", ""); err != nil {
		t.Fatal(err)
	}
	d := addDraft(t, store, "Alice", aliceID, dmID)
	makeDue(t, store, d.ID)

	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(2)
		go func() { defer wg.Done(); _, _ = store.SendDraft(d.ID) }()
		go func() { defer wg.Done(); _, _ = store.SendDueDrafts(time.Now()) }()
	}
	wg.Wait()

	if n := callCount(t, log); n != 1 {
		t.Fatalf("concurrent senders must post once, slackctl ran %d times", n)
	}
	if got := mustGet(t, store, d.ID).Status; got != "sent" {
		t.Fatalf("draft should end up sent, got %s", got)
	}
}

func TestClaimedDraftIsNotSentAgain(t *testing.T) {
	store := newTestStore(t)
	log := recordingSlackctl(t, "")
	d := addDraft(t, store, "Alice", aliceID, dmID)
	if claimed, err := store.claimForSend(d.ID, "", ""); err != nil || claimed == "" {
		t.Fatalf("first claim should win: %v %v", claimed, err)
	}
	if _, err := store.SendDraft(d.ID); err == nil {
		t.Fatalf("a draft in flight must not be sent again")
	}
	if n := callCount(t, log); n != 0 {
		t.Fatalf("slackctl must not run for a claimed draft, ran %d times", n)
	}
	if _, err := store.ListDrafts("all"); err != nil {
		t.Fatalf("listing with an in-flight draft failed: %v", err)
	}
}

func TestFailedAutoSendReturnsToPendingCancelled(t *testing.T) {
	store := newTestStore(t)
	log := filepath.Join(t.TempDir(), "calls.log")
	fakeSlackctl(t, `echo call >> '`+log+`'
echo '{"ok":false,"error":"channel_not_found"}'
exit 1
`)
	if _, err := store.AddAutosendRule("all", "", ""); err != nil {
		t.Fatal(err)
	}
	d := addDraft(t, store, "Alice", aliceID, dmID)
	makeDue(t, store, d.ID)

	results, err := store.SendDueDrafts(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 1 || results[0].OK || !strings.Contains(results[0].Error, "channel_not_found") {
		t.Fatalf("expected one failed result, got %+v", results)
	}
	got := mustGet(t, store, d.ID)
	if got.Status != "pending" || got.AutoSendAt != "" || !got.AutoSendCancelled {
		t.Fatalf("failed draft should be pending with auto-send cancelled, got status=%s at=%q cancelled=%v", got.Status, got.AutoSendAt, got.AutoSendCancelled)
	}
	if _, err := store.SendDueDrafts(time.Now()); err != nil {
		t.Fatal(err)
	}
	if n := callCount(t, log); n != 1 {
		t.Fatalf("a failed auto-send must not retry, slackctl ran %d times", n)
	}
}

func TestOldSchemaDatabaseGetsNewColumns(t *testing.T) {
	root := t.TempDir()
	db, err := sql.Open("sqlite", filepath.Join(root, "autopilot.db"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`
CREATE TABLE drafts (
    id TEXT PRIMARY KEY, seq INTEGER NOT NULL DEFAULT 0, topic TEXT NOT NULL DEFAULT '',
    recipient TEXT NOT NULL DEFAULT '', channel TEXT NOT NULL DEFAULT '', thread_ts TEXT NOT NULL DEFAULT '',
    source TEXT NOT NULL DEFAULT '', context TEXT NOT NULL DEFAULT '', evidence TEXT NOT NULL DEFAULT '',
    body TEXT NOT NULL DEFAULT '', status TEXT NOT NULL DEFAULT 'pending', sent_ts TEXT NOT NULL DEFAULT '',
    sent_at TEXT NOT NULL DEFAULT '', created_at TEXT NOT NULL DEFAULT '', updated_at TEXT NOT NULL DEFAULT '',
    legacy_file TEXT NOT NULL DEFAULT ''
);
INSERT INTO drafts (id, recipient, channel, body) VALUES ('20260101-1-old', 'Alice', 'D0000000001', 'old body');
`); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()

	for i := 0; i < 2; i++ {
		store, err := openStore(root)
		if err != nil {
			t.Fatalf("open %d: %v", i, err)
		}
		d, err := store.GetDraft("20260101-1-old")
		if err != nil || d.Body != "old body" || d.Meta.RecipientUser != "" {
			t.Fatalf("open %d: old row unreadable: %+v %v", i, d, err)
		}
		if i == 0 {
			if d.AutoSendAt != "" {
				t.Fatalf("migrated row should start unscheduled, got %q", d.AutoSendAt)
			}
			if _, err := store.AddAutosendRule("channel", dmID, ""); err != nil {
				t.Fatal(err)
			}
		}
		if got := mustGet(t, store, d.ID).AutoSendAt; got == "" {
			t.Fatalf("open %d: old pending draft should be schedulable and keep its schedule", i)
		}
		_ = store.Close()
	}
}

func TestDraftAddCLIReportsCountdown(t *testing.T) {
	store := newTestStore(t)
	if code := runAutosendCLI(store.root, []string{"add", "user", aliceID, "--label", "Alice"}); code != 0 {
		t.Fatalf("autosend add exit %d", code)
	}
	out, code := captureStdout(t, func() int {
		return runDraftCLI(store.root, []string{"add", "--to", "Alice", "--to-user", aliceID, "--channel", dmID, "--topic", "api", "--body", "hi"})
	})
	if code != 0 || !strings.HasPrefix(out, "⏱ Auto-send in ") || !hasCountdown(out, "⏱ Auto-send in 60s · Alice · api · id=") {
		t.Fatalf("unexpected draft add output %q (exit %d)", out, code)
	}
	out, _ = captureStdout(t, func() int {
		return runDraftCLI(store.root, []string{"add", "--keep-others", "--to", "Bob", "--to-user", bobID, "--channel", dmID, "--topic", "ui", "--body", "hi"})
	})
	if !strings.HasPrefix(out, "📝 Queued for review · Bob · ui · id=") {
		t.Fatalf("unmatched draft should be queued for review, got %q", out)
	}
	if code := runDraftCLI(store.root, []string{"add", "--to-user", "alice", "--channel", dmID, "--body", "hi"}); code == 0 {
		t.Fatalf("invalid --to-user should fail")
	}
	if code := runAutosendCLI(store.root, []string{"add", "channel", "X123"}); code == 0 {
		t.Fatalf("invalid channel ID should fail")
	}
	if code := runAutosendCLI(store.root, []string{"delay", "5s"}); code == 0 {
		t.Fatalf("delay below the minimum should fail")
	}
	if code := runAutosendCLI(store.root, []string{"delay", "2m"}); code != 0 {
		t.Fatalf("delay 2m exit %d", code)
	}
	out, _ = captureStdout(t, func() int { return runAutosendCLI(store.root, []string{"status"}) })
	for _, want := range []string{"Auto-send on · delay 120s", "user " + aliceID + " (Alice)", "· in 60s ("} {
		if !hasCountdown(out, want) {
			t.Fatalf("status missing %q:\n%s", want, out)
		}
	}
}

func TestTUIToggleRuleShowsCountdown(t *testing.T) {
	store := newTestStore(t)
	addDraft(t, store, "Alice", aliceID, channelID)
	addDraft(t, store, "Bob", "", dmID)
	m := sized(newModel(store, nil), 80, 24)

	m = press(m, "a")
	cfg, _ := store.AutosendConfig()
	if len(cfg.rules) != 1 || cfg.rules[0].Kind != "user" || cfg.rules[0].Target != aliceID || cfg.rules[0].Label != "Alice" {
		t.Fatalf("a should add a person rule for Alice, got %+v", cfg.rules)
	}
	view := screen(t, m, 80, 24)
	for _, want := range []string{"Auto-send on for Alice", "1  Alice  ⏱ 60s", "Auto-send in 60s · Alice", "Auto-send 1 rule · 60s"} {
		if !hasCountdown(view, want) && !strings.Contains(view, want) {
			t.Fatalf("view missing %q:\n%s", want, view)
		}
	}

	m = press(m, "a")
	if cfg, _ = store.AutosendConfig(); len(cfg.rules) != 0 {
		t.Fatalf("second a should remove the rule, got %+v", cfg.rules)
	}
	if view = screen(t, m, 80, 24); !strings.Contains(view, "Auto-send off for Alice") || strings.Contains(view, "⏱") {
		t.Fatalf("rule removed: countdown should be gone:\n%s", view)
	}

	m = press(m, "j", "a")
	if view = screen(t, m, 80, 24); !strings.Contains(view, "Looking up who this DM is with") {
		t.Fatalf("DM draft without user ID should start a lookup:\n%s", view)
	}
	m = press(m, "A")
	if cfg, _ = store.AutosendConfig(); len(cfg.rules) != 1 || cfg.rules[0].Kind != "channel" || cfg.rules[0].Target != dmID {
		t.Fatalf("A should add a channel rule, got %+v", cfg.rules)
	}
	if view = screen(t, m, 80, 24); !strings.Contains(view, "Auto-send on for direct message with Bob") || !hasCountdown(view, "2  Bob  ⏱ 60s") {
		t.Fatalf("channel rule should show countdown on Bob:\n%s", view)
	}
}

func TestHelpListsAutosendAndFits24Rows(t *testing.T) {
	store := newTestStore(t)
	m := sized(newModel(store, nil), 80, 24)
	view := screen(t, press(m, "?"), 80, 24)
	for _, want := range []string{"a         Auto-send this person", "A         Auto-send this channel", "autosend add all", "autosend delay", "Cycle interval", "Hand the task to the agent"} {
		if !strings.Contains(view, want) {
			t.Fatalf("help missing %q:\n%s", want, view)
		}
	}
}

func TestEditKeyCancelsCountdownStartedOffScreen(t *testing.T) {
	store := newTestStore(t)
	t.Setenv("TMPDIR", t.TempDir())
	t.Setenv("VISUAL", "true")
	d := addDraft(t, store, "Alice", aliceID, dmID)
	m := sized(newModel(store, nil), 80, 24)
	// The rule arrives from the CLI; the console has not refreshed, so it shows no countdown yet.
	if _, err := store.AddAutosendRule("all", "", ""); err != nil {
		t.Fatal(err)
	}
	if mustGet(t, store, d.ID).AutoSendAt == "" {
		t.Fatal("precondition: draft should be scheduled")
	}
	press(m, "e")
	if got := mustGet(t, store, d.ID); got.AutoSendAt != "" || !got.AutoSendCancelled {
		t.Fatalf("e must cancel auto-send even without a visible countdown, got at=%q cancelled=%v", got.AutoSendAt, got.AutoSendCancelled)
	}
}

func TestUpdateRefusesDraftThatLeftPending(t *testing.T) {
	store := newTestStore(t)
	recordingSlackctl(t, "")
	d := addDraft(t, store, "Alice", aliceID, dmID)
	if _, err := store.SendDraft(d.ID); err != nil {
		t.Fatal(err)
	}

	edited := mustGet(t, store, d.ID)
	edited.Body = "late edit"
	if err := store.UpdateDraft(edited); err == nil || !strings.Contains(err.Error(), "already sent or handled, not changed") {
		t.Fatalf("editing a sent draft must fail clearly, got %v", err)
	}
	if code := runDraftCLI(store.root, []string{"update", d.ID, "--body", "late edit"}); code == 0 {
		t.Fatalf("draft update of a sent draft must fail")
	}
	if got := mustGet(t, store, d.ID).Body; got != "reply to Alice" {
		t.Fatalf("sent text must stay as posted, got %q", got)
	}

	tmp := filepath.Join(t.TempDir(), "edit.md")
	if err := os.WriteFile(tmp, []byte(edited.RenderMarkdown()), 0o644); err != nil {
		t.Fatal(err)
	}
	m := sized(newModel(store, nil), 80, 24)
	u, _ := m.Update(execFinishedMsg{action: "edit", draftID: d.ID, tempFile: tmp})
	if view := screen(t, u.(model), 80, 24); !strings.Contains(view, "not changed") {
		t.Fatalf("TUI save of a sent draft should say it was not changed:\n%s", view)
	}
}

func TestStuckSendingDraftStaysVisibleAndRecoverable(t *testing.T) {
	store := newTestStore(t)
	log := recordingSlackctl(t, "")
	if _, err := store.AddAutosendRule("all", "", ""); err != nil {
		t.Fatal(err)
	}
	stuck := addDraft(t, store, "Alice", aliceID, dmID)
	other := addDraft(t, store, "Bob", bobID, dmID)
	for _, id := range []string{stuck.ID, other.ID} {
		makeDue(t, store, id)
		if claimed, err := store.claimForSend(id, "", ""); err != nil || claimed == "" {
			t.Fatalf("claim %s: %v %v", id, claimed, err)
		}
	}

	counts, err := store.Counts()
	if err != nil || counts.Pending != 2 {
		t.Fatalf("sending drafts count as Pending, got %+v %v", counts, err)
	}
	if results, err := store.SendDueDrafts(time.Now()); err != nil || len(results) != 0 || callCount(t, log) != 0 {
		t.Fatalf("a sending draft must never be re-posted automatically: %+v %v", results, err)
	}

	// Freshly claimed: a sender may still be posting, so nothing may act on it.
	m := sized(newModel(store, nil), 80, 24)
	view := screen(t, m, 80, 24)
	if strings.Count(view, "⏳ sending…") != 2 || strings.Contains(view, "⚠") {
		t.Fatalf("in-flight drafts should show the sending badge:\n%s", view)
	}
	m = press(m, "x")
	if view = screen(t, m, 80, 24); !strings.Contains(view, "still sending (claimed") || m.confirm != confirmNone {
		t.Fatalf("x on an in-flight draft must be refused without a prompt:\n%s", view)
	}
	if err := store.MarkSkipped(stuck.ID); err == nil || !strings.Contains(err.Error(), "still sending") {
		t.Fatalf("draft skip of an in-flight draft must be refused, got %v", err)
	}
	if code := runDraftCLI(store.root, []string{"release", other.ID}); code == 0 {
		t.Fatalf("draft release of an in-flight draft must be refused")
	}
	if err := store.ReleaseSending(other.ID); err == nil || !strings.Contains(err.Error(), "still sending (claimed") {
		t.Fatalf("release should explain the wait, got %v", err)
	}

	for _, id := range []string{stuck.ID, other.ID} {
		ageClaim(t, store, id, stuckAfter+time.Second)
	}
	m = sized(newModel(store, nil), 80, 24)
	if view = screen(t, m, 80, 24); strings.Count(view, "⚠ sending — check Slack") != 2 {
		t.Fatalf("drafts claimed over 5 minutes ago should show the warning badge:\n%s", view)
	}
	m = press(m, "x", "y")
	if got := mustGet(t, store, stuck.ID).Status; got != "skipped" {
		t.Fatalf("x should skip a stuck draft, got %s", got)
	}

	if code := runDraftCLI(store.root, []string{"release", other.ID}); code != 0 {
		t.Fatalf("draft release exit %d", code)
	}
	got := mustGet(t, store, other.ID)
	if got.Status != "pending" || got.AutoSendAt != "" || !got.AutoSendCancelled {
		t.Fatalf("released draft should be pending with auto-send cancelled, got %s %q %v", got.Status, got.AutoSendAt, got.AutoSendCancelled)
	}
	if code := runDraftCLI(store.root, []string{"release", other.ID}); code == 0 {
		t.Fatalf("releasing a draft that is not stuck should fail")
	}
}

func TestConfirmPromptsHoldTheCountdown(t *testing.T) {
	for _, key := range []string{"s", "x"} {
		store := newTestStore(t)
		if _, err := store.AddAutosendRule("all", "", ""); err != nil {
			t.Fatal(err)
		}
		d := addDraft(t, store, "Alice", aliceID, dmID)
		m := sized(newModel(store, nil), 80, 24)

		m = press(m, key)
		if got := mustGet(t, store, d.ID); got.AutoSendAt != "" || !got.AutoSendCancelled {
			t.Fatalf("%s prompt must stop the countdown, got at=%q", key, got.AutoSendAt)
		}
		m = press(m, "n")
		if view := screen(t, m, 80, 24); !strings.Contains(view, "auto-send stays cancelled") || strings.Contains(view, "⏱") {
			t.Fatalf("%s declined: flash should say auto-send stays cancelled:\n%s", key, view)
		}
		if got := mustGet(t, store, d.ID).Status; got != "pending" {
			t.Fatalf("declining must leave the draft pending, got %s", got)
		}
	}
}

func TestDueJSONIsAlwaysAnArray(t *testing.T) {
	store := newTestStore(t)
	out, _ := captureStdout(t, func() int { return runAutosendCLI(store.root, []string{"due", "--json"}) })
	if strings.TrimSpace(out) != "[]" {
		t.Fatalf("nothing due should print [], got %q", out)
	}
	_ = store.Close()
	out, code := captureStdout(t, func() int { return printDueResults(store, true) })
	if strings.TrimSpace(out) != "[]" || code == 0 {
		t.Fatalf("a failed query should still print [] and exit non-zero, got %q (exit %d)", out, code)
	}
}

func TestOverdueDraftIsNotPosted(t *testing.T) {
	store := newTestStore(t)
	log := recordingSlackctl(t, "")
	if _, err := store.AddAutosendRule("all", "", ""); err != nil {
		t.Fatal(err)
	}
	stale := addDraft(t, store, "Alice", aliceID, dmID)
	late := addDraft(t, store, "Bob", bobID, dmID)
	setAutoSendAt(t, store, stale.ID, time.Now().Add(-11*time.Minute))
	setAutoSendAt(t, store, late.ID, time.Now().Add(-9*time.Minute))

	out, code := captureStdout(t, func() int { return runAutosendCLI(store.root, []string{"due", "--json"}) })
	if code != 0 {
		t.Fatalf("due exit %d", code)
	}
	for _, want := range []string{`"id":"` + stale.ID + `","to":"Alice","status":"skipped-stale","ok":false`, `"id":"` + late.ID + `","to":"Bob","status":"sent","ok":true`} {
		if !strings.Contains(out, want) {
			t.Fatalf("due JSON missing %s:\n%s", want, out)
		}
	}
	got := mustGet(t, store, stale.ID)
	if got.Status != "pending" || got.AutoSendAt != "" || !got.AutoSendCancelled {
		t.Fatalf("stale draft should stay pending with auto-send cancelled, got %s %q %v", got.Status, got.AutoSendAt, got.AutoSendCancelled)
	}
	if n := callCount(t, log); n != 1 {
		t.Fatalf("only the 9-minute-late draft should post, slackctl ran %d times", n)
	}

	again := addDraft(t, store, "Carol", "", dmID)
	setAutoSendAt(t, store, again.ID, time.Now().Add(-time.Hour))
	out, _ = captureStdout(t, func() int { return runAutosendCLI(store.root, []string{"due"}) })
	if !strings.Contains(out, "Auto-send expired: id="+again.ID) {
		t.Fatalf("text output should report the expired draft, got %q", out)
	}
}

func TestAutoSendAtIsStoredInUTC(t *testing.T) {
	orig := time.Local
	time.Local = time.FixedZone("UTC+14", 14*3600)
	t.Cleanup(func() { time.Local = orig })

	store := newTestStore(t)
	if _, err := store.AddAutosendRule("user", aliceID, ""); err != nil {
		t.Fatal(err)
	}
	before := time.Now()
	d := addDraft(t, store, "Alice", aliceID, dmID)
	at := mustGet(t, store, d.ID).AutoSendAt
	parsed, err := time.Parse(autoSendLayout, at)
	if err != nil || !strings.HasSuffix(at, "Z") {
		t.Fatalf("auto_send_at should be UTC like 2006-01-02T15:04:05Z, got %q (%v)", at, err)
	}
	if diff := parsed.Sub(before.Add(60 * time.Second)); diff < -time.Second || diff > time.Second {
		t.Fatalf("UTC schedule should be now+60s, off by %s", diff)
	}
	if localClock(at) != parsed.In(time.Local).Format("15:04:05") {
		t.Fatalf("display should use local time, got %s", localClock(at))
	}
	if results, err := store.SendDueDrafts(time.Now()); err != nil || len(results) != 0 {
		t.Fatalf("a draft due in 60 s must not be due now in a UTC+14 zone: %+v %v", results, err)
	}
}

func TestToggleWhileSwitchOffSaysSo(t *testing.T) {
	store := newTestStore(t)
	addDraft(t, store, "Alice", aliceID, dmID)
	if _, err := store.SetAutosendEnabled(false); err != nil {
		t.Fatal(err)
	}
	m := press(sized(newModel(store, nil), 80, 24), "a")
	if view := screen(t, m, 80, 24); !strings.Contains(view, "but auto-send is off") {
		t.Fatalf("a with auto-send off should say the rule is saved but off:\n%s", view)
	}
}

func TestConsoleReportsExpiredAutoSend(t *testing.T) {
	store := newTestStore(t)
	recordingSlackctl(t, "")
	if _, err := store.AddAutosendRule("all", "", ""); err != nil {
		t.Fatal(err)
	}
	d := addDraft(t, store, "Alice", aliceID, dmID)
	setAutoSendAt(t, store, d.ID, time.Now().Add(-time.Hour))
	m := sized(newModel(store, nil), 80, 24)
	_, cmd := m.Update(tickMsg(time.Now()))
	var sent autoSentMsg
	for _, msg := range runBatch(cmd) {
		if am, ok := msg.(autoSentMsg); ok {
			sent = am
		}
	}
	u, _ := m.Update(sent)
	if view := screen(t, u.(model), 80, 24); !strings.Contains(view, "Auto-send expired for Alice") {
		t.Fatalf("console should report the expired draft:\n%s", view)
	}
}

// runBatch runs the immediate commands of a tick batch, skipping timers.
func runBatch(cmd tea.Cmd) []tea.Msg {
	if cmd == nil {
		return nil
	}
	msg := cmd()
	batch, ok := msg.(tea.BatchMsg)
	if !ok {
		return []tea.Msg{msg}
	}
	var out []tea.Msg
	for _, c := range batch {
		if c == nil {
			continue
		}
		done := make(chan tea.Msg, 1)
		go func() { done <- c() }()
		select {
		case m := <-done:
			out = append(out, m)
		case <-time.After(500 * time.Millisecond):
		}
	}
	return out
}

func TestReleaseDuringSlowSendIsRefused(t *testing.T) {
	store := newTestStore(t)
	log := recordingSlackctl(t, "sleep 1")
	d := addDraft(t, store, "Alice", aliceID, dmID)

	done := make(chan error, 1)
	go func() { _, err := store.SendDraft(d.ID); done <- err }()
	deadline := time.Now().Add(3 * time.Second)
	for mustGet(t, store, d.ID).Status != "sending" {
		if time.Now().After(deadline) {
			t.Fatal("draft never reached sending")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err := store.ReleaseSending(d.ID); err == nil || !strings.Contains(err.Error(), "still sending") {
		t.Fatalf("release during a send must be refused, got %v", err)
	}
	if _, err := store.SendDraft(d.ID); err == nil {
		t.Fatalf("a second send during the first must fail")
	}
	if err := <-done; err != nil {
		t.Fatalf("first send failed: %v", err)
	}
	if n := callCount(t, log); n != 1 {
		t.Fatalf("expected exactly one post, got %d", n)
	}
	if got := mustGet(t, store, d.ID).Status; got != "sent" {
		t.Fatalf("draft should end sent, got %s", got)
	}
}

func TestPostedButUnrecordedStaysSending(t *testing.T) {
	store := newTestStore(t)
	log := recordingSlackctl(t, "")
	if _, err := store.AddAutosendRule("all", "", ""); err != nil {
		t.Fatal(err)
	}
	d := addDraft(t, store, "Alice", aliceID, dmID)
	makeDue(t, store, d.ID)
	// Simulate the database refusing the write that marks the draft sent.
	if _, err := store.db.Exec(`CREATE TRIGGER block_sent BEFORE UPDATE OF status ON drafts
		WHEN NEW.status = 'sent' BEGIN SELECT RAISE(ABORT, 'simulated write failure'); END`); err != nil {
		t.Fatal(err)
	}

	out, code := captureStdout(t, func() int { return runAutosendCLI(store.root, []string{"due", "--json"}) })
	if code == 0 || !strings.Contains(out, `"status":"posted-unrecorded"`) || !strings.Contains(out, `"ts":"1.2"`) {
		t.Fatalf("expected posted-unrecorded with ts, got %q (exit %d)", out, code)
	}
	if got := mustGet(t, store, d.ID).Status; got != "sending" {
		t.Fatalf("a posted but unrecorded draft must stay sending, got %s", got)
	}
	if _, err := store.SendDueDrafts(time.Now()); err != nil {
		t.Fatal(err)
	}
	if n := callCount(t, log); n != 1 {
		t.Fatalf("it must never be posted again, slackctl ran %d times", n)
	}
}

func TestEditRefusesDraftThatLeftPending(t *testing.T) {
	store := newTestStore(t)
	t.Setenv("TMPDIR", t.TempDir())
	t.Setenv("VISUAL", "true")
	d := addDraft(t, store, "Alice", aliceID, dmID)
	m := sized(newModel(store, nil), 80, 24)
	if claimed, err := store.claimForSend(d.ID, "", ""); err != nil || claimed == "" {
		t.Fatalf("claim: %v %v", claimed, err)
	}
	u, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("e")})
	if cmd != nil {
		t.Fatalf("e must not open the editor for a draft that left Pending")
	}
	if view := screen(t, u.(model), 80, 24); !strings.Contains(view, "Not editable (status: Sending)") {
		t.Fatalf("expected not-editable flash:\n%s", view)
	}
}

func TestStatusListsSendingSeparately(t *testing.T) {
	store := newTestStore(t)
	if _, err := store.AddAutosendRule("all", "", ""); err != nil {
		t.Fatal(err)
	}
	inFlight := addDraft(t, store, "Alice", aliceID, dmID)
	waiting := addDraft(t, store, "Bob", bobID, dmID)
	if claimed, err := store.claimForSend(inFlight.ID, "", ""); err != nil || claimed == "" {
		t.Fatalf("claim: %v %v", claimed, err)
	}
	out, _ := captureStdout(t, func() int { return runAutosendCLI(store.root, []string{"status", "--json"}) })
	var st struct {
		Scheduled []struct{ ID string } `json:"scheduled"`
		Sending   []struct {
			ID    string `json:"id"`
			Stuck bool   `json:"stuck"`
		} `json:"sending"`
	}
	if err := json.Unmarshal([]byte(out), &st); err != nil {
		t.Fatalf("bad JSON %q: %v", out, err)
	}
	if len(st.Scheduled) != 1 || st.Scheduled[0].ID != waiting.ID {
		t.Fatalf("only the waiting draft is scheduled, got %+v", st.Scheduled)
	}
	if len(st.Sending) != 1 || st.Sending[0].ID != inFlight.ID || st.Sending[0].Stuck {
		t.Fatalf("the claimed draft is listed as sending (not stuck), got %+v", st.Sending)
	}
	out, _ = captureStdout(t, func() int { return runAutosendCLI(store.root, []string{"status"}) })
	if strings.Contains(strings.SplitN(out, "Sending:", 2)[0], inFlight.ID) || !strings.Contains(out, "Sending:\n  "+inFlight.ID) {
		t.Fatalf("text status should list the claimed draft only under Sending:\n%s", out)
	}
}

func TestRuleChangesReportStartedCountdowns(t *testing.T) {
	store := newTestStore(t)
	addDraft(t, store, "Alice", aliceID, dmID)
	addDraft(t, store, "Alice", aliceID, channelID)
	addDraft(t, store, "Bob", bobID, dmID)

	m := press(sized(newModel(store, nil), 80, 24), "a")
	if view := screen(t, m, 80, 24); !strings.Contains(view, "Auto-send on for Alice · 2 pending drafts will send in 60s") {
		t.Fatalf("a should say how many drafts started a countdown:\n%s", view)
	}
	if _, err := store.SetAutosendEnabled(false); err != nil {
		t.Fatal(err)
	}
	out, _ := captureStdout(t, func() int { return runAutosendCLI(store.root, []string{"on"}) })
	if !strings.HasPrefix(out, "2 pending drafts will send in 60s\n") {
		t.Fatalf("autosend on should report restarted countdowns, got %q", out)
	}
	out, _ = captureStdout(t, func() int { return runAutosendCLI(store.root, []string{"add", "all"}) })
	if !strings.HasPrefix(out, "1 pending draft will send in 60s\n") {
		t.Fatalf("autosend add all should count only newly started drafts, got %q", out)
	}
	out, _ = captureStdout(t, func() int { return runAutosendCLI(store.root, []string{"add", "all"}) })
	if strings.Contains(out, "will send in") {
		t.Fatalf("nothing new started, no count expected, got %q", out)
	}
}

func waitStatus(t *testing.T, store *Store, id, status string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for mustGet(t, store, id).Status != status {
		if time.Now().After(deadline) {
			t.Fatalf("draft %s never reached %s", id, status)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func sendAsync(store *Store, id string) <-chan error {
	done := make(chan error, 1)
	go func() { _, err := store.SendDraft(id); done <- err }()
	return done
}

// The next three tests age claimed_at to stand in for 2 minutes passing while a slow post is still running.

func TestLateSenderAfterReleaseAndResendDoesNotOwnTheRecord(t *testing.T) {
	store := newTestStore(t)
	log := filepath.Join(t.TempDir(), "calls.log")
	// The first post lands at 0.5 s, while the second sender (1.5 s) holds the claim.
	fakeSlackctl(t, `echo "$4" >> '`+log+`'
case "$4" in
*first*) sleep 0.5; echo '{"ok":true,"ts":"1.1"}' ;;
*) sleep 1.5; echo '{"ok":true,"ts":"2.2"}' ;;
esac
`)
	d, err := store.AddDraft(Draft{Topic: "t", Body: "first text", Meta: DraftMeta{To: "Alice", Channel: dmID}})
	if err != nil {
		t.Fatal(err)
	}

	first := sendAsync(store, d.ID)
	waitStatus(t, store, d.ID, "sending")
	ageClaim(t, store, d.ID, stuckAfter+time.Second)
	if err := store.ReleaseSending(d.ID); err != nil {
		t.Fatalf("release of an aged claim: %v", err)
	}
	released := mustGet(t, store, d.ID)
	released.Body = "second text"
	if err := store.UpdateDraft(released); err != nil {
		t.Fatal(err)
	}
	second := sendAsync(store, d.ID)
	waitStatus(t, store, d.ID, "sending")

	var unrecorded *postedUnrecordedError
	if err := <-first; !errors.As(err, &unrecorded) {
		t.Fatalf("the first sender lost its claim and must report posted-unrecorded, got %v", err)
	}
	if got := mustGet(t, store, d.ID).Status; got != "sending" {
		t.Fatalf("the late first post must not record over the second claim, got %s", got)
	}
	if err := <-second; err != nil {
		t.Fatalf("the second sender owns the claim and must record its post, got %v", err)
	}
	if got := mustGet(t, store, d.ID); got.Status != "sent" || got.SentTS != "2.2" {
		t.Fatalf("draft should be recorded with the second post, got %s %s", got.Status, got.SentTS)
	}
	if n := callCount(t, log); n != 2 {
		t.Fatalf("expected the two simulated posts, got %d", n)
	}
}

func TestLateSenderAfterSkipKeepsSkipped(t *testing.T) {
	store := newTestStore(t)
	recordingSlackctl(t, "sleep 1")
	d := addDraft(t, store, "Alice", aliceID, dmID)

	first := sendAsync(store, d.ID)
	waitStatus(t, store, d.ID, "sending")
	ageClaim(t, store, d.ID, stuckAfter+time.Second)
	if err := store.MarkSkipped(d.ID); err != nil {
		t.Fatalf("skip of an aged claim: %v", err)
	}
	var unrecorded *postedUnrecordedError
	if err := <-first; !errors.As(err, &unrecorded) {
		t.Fatalf("a post that lands after a skip must report posted-unrecorded, got %v", err)
	}
	if got := mustGet(t, store, d.ID).Status; got != "skipped" {
		t.Fatalf("the user's skip must stand, got %s", got)
	}
}

func TestLateFailureDoesNotResetAnotherClaim(t *testing.T) {
	store := newTestStore(t)
	fakeSlackctl(t, `case "$4" in
*first*) sleep 0.5; echo '{"ok":false,"error":"boom"}' ;;
*) sleep 1.5; echo '{"ok":true,"ts":"2.3"}' ;;
esac
`)
	d, err := store.AddDraft(Draft{Topic: "t", Body: "first text", Meta: DraftMeta{To: "Alice", Channel: dmID}})
	if err != nil {
		t.Fatal(err)
	}

	first := sendAsync(store, d.ID)
	waitStatus(t, store, d.ID, "sending")
	ageClaim(t, store, d.ID, stuckAfter+time.Second)
	if err := store.ReleaseSending(d.ID); err != nil {
		t.Fatal(err)
	}
	released := mustGet(t, store, d.ID)
	released.Body = "second text"
	if err := store.UpdateDraft(released); err != nil {
		t.Fatal(err)
	}
	second := sendAsync(store, d.ID)
	waitStatus(t, store, d.ID, "sending")

	if err := <-first; err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("first sender should fail, got %v", err)
	}
	if got := mustGet(t, store, d.ID).Status; got != "sending" {
		t.Fatalf("a late failure must not reset the second sender's claim, got %s", got)
	}
	if err := <-second; err != nil {
		t.Fatalf("second sender should record its post, got %v", err)
	}
	if got := mustGet(t, store, d.ID); got.Status != "sent" || got.SentTS != "2.3" {
		t.Fatalf("draft should be sent by the second sender, got %s %s", got.Status, got.SentTS)
	}
}

func TestSlowSlackctlTimeoutIsUncertain(t *testing.T) {
	origTimeout, origDelay := slackctlTimeout, slackctlWaitDelay
	slackctlTimeout, slackctlWaitDelay = 300*time.Millisecond, 200*time.Millisecond
	t.Cleanup(func() { slackctlTimeout, slackctlWaitDelay = origTimeout, origDelay })

	store := newTestStore(t)
	fakeSlackctl(t, "sleep 5\necho '{\"ok\":true,\"ts\":\"1.2\"}'\n")
	if _, err := store.AddAutosendRule("all", "", ""); err != nil {
		t.Fatal(err)
	}
	d := addDraft(t, store, "Alice", aliceID, dmID)
	start := time.Now()
	_, err := store.SendDraft(d.ID)
	var uncertain *uncertainSendError
	if !errors.As(err, &uncertain) || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("expected an uncertain timeout, got %v", err)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("the timeout must not wait for slackctl's children, took %s", elapsed)
	}
	if got := mustGet(t, store, d.ID).Status; got != "sending" {
		t.Fatalf("Slack may have taken a timed-out post, so it stays sending, got %s", got)
	}
	if _, err := store.SendDraft(d.ID); err == nil {
		t.Fatalf("an uncertain draft must not be sendable again")
	}
}

func TestOffReportsClearedCountdowns(t *testing.T) {
	store := newTestStore(t)
	if _, err := store.AddAutosendRule("all", "", ""); err != nil {
		t.Fatal(err)
	}
	addDraft(t, store, "Alice", aliceID, dmID)
	addDraft(t, store, "Bob", bobID, dmID)
	out, code := captureStdout(t, func() int { return runAutosendCLI(store.root, []string{"off"}) })
	if code != 0 || !strings.HasPrefix(out, "2 countdowns cleared\n") {
		t.Fatalf("autosend off should report cleared countdowns, got %q (exit %d)", out, code)
	}
	out, _ = captureStdout(t, func() int { return runAutosendCLI(store.root, []string{"off"}) })
	if strings.Contains(out, "cleared") {
		t.Fatalf("nothing left to clear, got %q", out)
	}

	if _, err := store.SetAutosendEnabled(true); err != nil {
		t.Fatal(err)
	}
	if _, err := store.RemoveAutosendRule("all", ""); err != nil {
		t.Fatal(err)
	}
	m := press(sized(newModel(store, nil), 80, 24), "a")
	m = press(m, "a")
	if view := screen(t, m, 80, 24); !strings.Contains(view, "Auto-send off for Alice · 1 countdown cleared") {
		t.Fatalf("turning a rule off should say what it cleared:\n%s", view)
	}
}

func TestDraftJSONMarksStuckSending(t *testing.T) {
	store := newTestStore(t)
	d := addDraft(t, store, "Alice", aliceID, dmID)
	if token, err := store.claimForSend(d.ID, "", ""); err != nil || token == "" {
		t.Fatalf("claim: %q %v", token, err)
	}
	list := func() string {
		out, _ := captureStdout(t, func() int { return runDraftCLI(store.root, []string{"list", "--json"}) })
		return out
	}
	if out := list(); !strings.Contains(out, `"status":"sending"`) || strings.Contains(out, "sending_stuck") || strings.Contains(out, "claim_token") {
		t.Fatalf("an in-flight draft is listed without sending_stuck or its token: %s", out)
	}
	ageClaim(t, store, d.ID, stuckAfter+time.Second)
	if out := list(); !strings.Contains(out, `"sending_stuck":true`) {
		t.Fatalf("a stuck draft should carry sending_stuck: %s", out)
	}
}

func TestFailureKindDecidesPendingOrSending(t *testing.T) {
	cases := []struct {
		name, script string
		uncertain    bool
	}{
		{"ok false, exit 0", `echo '{"ok":false,"error":"not_in_channel"}'`, false},
		{"ok false, exit 1", "echo '{\"ok\":false,\"error\":\"not_in_channel\"}'\nexit 1", false},
		{"exit 1, no JSON", "echo 'network down' >&2\nexit 1", true},
		{"exit 0, unreadable", "echo 'sent?'", true},
		{"ok true, exit 1", "echo '{\"ok\":true,\"ts\":\"1.2\"}'\nexit 1", true},
		{"killed", "kill -9 $$", true},
		{"JSON without ok", `echo '{"ts":"1.2","channel":"D1"}'`, true},
		{"empty object", `echo '{}'`, true},
		{"null", `echo 'null'`, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			store := newTestStore(t)
			fakeSlackctl(t, c.script+"\n")
			if _, err := store.AddAutosendRule("all", "", ""); err != nil {
				t.Fatal(err)
			}
			d := addDraft(t, store, "Alice", aliceID, dmID)
			makeDue(t, store, d.ID)
			results, err := store.SendDueDrafts(time.Now())
			if err != nil || len(results) != 1 {
				t.Fatalf("expected one result, got %+v %v", results, err)
			}
			got := mustGet(t, store, d.ID)
			if c.uncertain {
				if results[0].Status != "uncertain" || got.Status != "sending" {
					t.Fatalf("uncertain failure must stay sending, got result %s, draft %s", results[0].Status, got.Status)
				}
				return
			}
			if results[0].Status != "failed" || got.Status != "pending" || !got.AutoSendCancelled {
				t.Fatalf("definite failure must return to pending, got result %s, draft %s", results[0].Status, got.Status)
			}
		})
	}
}

func TestMissingSlackctlIsADefiniteFailure(t *testing.T) {
	store := newTestStore(t)
	t.Setenv("PATH", t.TempDir())
	d := addDraft(t, store, "Alice", aliceID, dmID)
	_, err := store.SendDraft(d.ID)
	var uncertain *uncertainSendError
	if err == nil || errors.As(err, &uncertain) || !strings.Contains(err.Error(), "could not start") {
		t.Fatalf("a missing slackctl never reached Slack, got %v", err)
	}
	if got := mustGet(t, store, d.ID).Status; got != "pending" {
		t.Fatalf("draft should be back in pending, got %s", got)
	}
}

func TestUncertainReportedByDue(t *testing.T) {
	store := newTestStore(t)
	fakeSlackctl(t, "exit 1\n")
	if _, err := store.AddAutosendRule("all", "", ""); err != nil {
		t.Fatal(err)
	}
	d := addDraft(t, store, "Alice", aliceID, dmID)
	makeDue(t, store, d.ID)
	out, code := captureStdout(t, func() int { return runAutosendCLI(store.root, []string{"due", "--json"}) })
	if code == 0 || !strings.Contains(out, `"id":"`+d.ID+`","to":"Alice","status":"uncertain"`) {
		t.Fatalf("due should report uncertain, got %q (exit %d)", out, code)
	}
}

func TestStaleCutoffIsTakenPerDraft(t *testing.T) {
	store := newTestStore(t)
	log := recordingSlackctl(t, "sleep 2.5")
	if _, err := store.AddAutosendRule("all", "", ""); err != nil {
		t.Fatal(err)
	}
	// Both drafts are 599–600 s overdue when due starts; the first post takes 2.5 s (stored times are whole seconds), which tips the second past 10 min.
	at := time.Now().Add(-autosendStaleAfter + time.Second)
	first := addDraft(t, store, "Alice", aliceID, dmID)
	second := addDraft(t, store, "Bob", bobID, dmID)
	setAutoSendAt(t, store, first.ID, at)
	setAutoSendAt(t, store, second.ID, at)

	results, err := store.SendDueDrafts(time.Now())
	if err != nil || len(results) != 2 {
		t.Fatalf("expected two results, got %+v %v", results, err)
	}
	if results[0].ID != first.ID || results[0].Status != "sent" {
		t.Fatalf("the first draft is still within 10 min and posts, got %+v", results[0])
	}
	if results[1].ID != second.ID || results[1].Status != "skipped-stale" {
		t.Fatalf("the second draft crossed 10 min while the first posted and must expire, got %+v", results[1])
	}
	if n := callCount(t, log); n != 1 {
		t.Fatalf("only one post expected, got %d", n)
	}
}

func TestClaimRejectsAStaleSchedule(t *testing.T) {
	store := newTestStore(t)
	d := addDraft(t, store, "Alice", aliceID, dmID)
	setAutoSendAt(t, store, d.ID, time.Now().Add(-autosendStaleAfter-time.Minute))
	now := time.Now().UTC()
	token, err := store.claimForSend(d.ID, now.Format(autoSendLayout), now.Add(-autosendStaleAfter).Format(autoSendLayout))
	if err != nil || token != "" {
		t.Fatalf("the claim itself must refuse a draft past the stale cutoff, got %q %v", token, err)
	}
}

func TestPostFinishingAfterStuckThresholdIsStillRecorded(t *testing.T) {
	store := newTestStore(t)
	log := recordingSlackctl(t, "sleep 1")
	d := addDraft(t, store, "Alice", aliceID, dmID)
	done := sendAsync(store, d.ID)
	waitStatus(t, store, d.ID, "sending")
	// The machine slept: wall-clock time says the claim is stuck, but nobody released it.
	ageClaim(t, store, d.ID, stuckAfter+time.Minute)
	if err := <-done; err != nil {
		t.Fatalf("the owner must still record its post, got %v", err)
	}
	if got := mustGet(t, store, d.ID).Status; got != "sent" || callCount(t, log) != 1 {
		t.Fatalf("expected sent after one post, got %s", got)
	}
}

// keyCmd presses one key and returns the command the model asked to run.
func keyCmd(m model, key string) (model, tea.Cmd) {
	u, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(key)})
	return u.(model), cmd
}

func TestPersonKeyLooksUpDMPartnerForOldDrafts(t *testing.T) {
	store := newTestStore(t)
	fakeSlackctl(t, `case "$1 $2" in
"auth test") echo '{"ok":true,"user_id":"U0000000009"}' ;;
"message list") echo '[{"user":"U0000000009"},{"user":"B0000000001"},{"user":"`+bobID+`"}]' ;;
esac
`)
	old := addDraft(t, store, "Bob", "", dmID)
	m := sized(newModel(store, nil), 80, 24)
	m, cmd := keyCmd(m, "a")
	if cmd == nil {
		t.Fatal("a on a DM draft without user ID should start a lookup")
	}
	u, _ := m.Update(cmd())
	m = u.(model)
	got, err := store.GetDraft(old.ID)
	if err != nil || got.Meta.RecipientUser != bobID {
		t.Fatalf("lookup should save Bob's ID on the draft, got %q %v", got.Meta.RecipientUser, err)
	}
	cfg, _ := store.AutosendConfig()
	if len(cfg.rules) != 1 || cfg.rules[0].Kind != "user" || cfg.rules[0].Target != bobID || cfg.rules[0].Label != "Bob" {
		t.Fatalf("a should add Bob's person rule, got %+v", cfg.rules)
	}
	if view := screen(t, m, 80, 24); !strings.Contains(view, "Auto-send on for Bob") {
		t.Fatalf("expected confirmation:\n%s", view)
	}
	// Pressing a again now uses the saved ID directly and removes the rule.
	if m, cmd = keyCmd(m, "a"); cmd != nil {
		t.Fatal("second a should not look up again")
	}
	if cfg, _ = store.AutosendConfig(); len(cfg.rules) != 0 {
		t.Fatalf("second a should remove the rule, got %+v", cfg.rules)
	}
}

func TestPersonKeyLookupFailureAndChannelDrafts(t *testing.T) {
	store := newTestStore(t)
	fakeSlackctl(t, `case "$1 $2" in
"auth test") echo '{"ok":true,"user_id":"U0000000009"}' ;;
"message list") echo '[{"user":"U0000000009"}]' ;;
esac
`)
	addDraft(t, store, "Carol", "", "C0000000001")
	addDraft(t, store, "Bob", "", dmID)
	m := sized(newModel(store, nil), 80, 24)
	m, cmd := keyCmd(m, "a")
	if cmd != nil || !strings.Contains(screen(t, m, 80, 24), "This draft has no user ID · press A for this channel") {
		t.Fatalf("a channel draft without user ID has no lookup and points to A:\n%s", screen(t, m, 80, 24))
	}
	m, cmd = keyCmd(press(m, "j"), "a")
	if cmd == nil {
		t.Fatal("DM draft should start a lookup")
	}
	u, _ := m.Update(cmd())
	m = u.(model)
	if view := screen(t, m, 80, 24); !strings.Contains(view, "No recent message from the other person in this DM") {
		t.Fatalf("lookup with only the user's own messages should fail clearly:\n%s", view)
	}
	if cfg, _ := store.AutosendConfig(); len(cfg.rules) != 0 {
		t.Fatalf("a failed lookup adds no rule, got %+v", cfg.rules)
	}
}

func TestPersonKeyDoublePressAndExistingRule(t *testing.T) {
	store := newTestStore(t)
	fakeSlackctl(t, `case "$1 $2" in
"auth test") echo '{"ok":true,"user_id":"U0000000009"}' ;;
"message list") echo '[{"user":"USLACKBOT"},{"user":"`+bobID+`"}]' ;;
esac
`)
	addDraft(t, store, "Bob", "", dmID)
	m := sized(newModel(store, nil), 80, 24)
	m, first := keyCmd(m, "a")
	m, second := keyCmd(m, "a")
	if first == nil || second != nil {
		t.Fatalf("a second a while the lookup runs must not start another (first=%v second=%v)", first != nil, second != nil)
	}
	u, _ := m.Update(first())
	m = u.(model)
	cfg, _ := store.AutosendConfig()
	if len(cfg.rules) != 1 || cfg.rules[0].Target != bobID {
		t.Fatalf("lookup should add Bob (skipping Slackbot), got %+v", cfg.rules)
	}

	// Another old DM draft for Bob: the lookup must keep his existing rule, not toggle it off.
	addDraft(t, store, "Bob", "", dmID)
	m = sized(newModel(store, nil), 80, 24)
	m, cmd := keyCmd(press(m, "j"), "a")
	if cmd == nil {
		t.Fatal("draft without user ID should look up")
	}
	u, _ = m.Update(cmd())
	m = u.(model)
	if cfg, _ = store.AutosendConfig(); len(cfg.rules) != 1 {
		t.Fatalf("existing rule must stay on, got %+v", cfg.rules)
	}
	if view := screen(t, m, 80, 24); !strings.Contains(view, "Auto-send already on for Bob") {
		t.Fatalf("expected 'already on':\n%s", view)
	}
}

func TestLookupOnOldDraftStartsCountdownUnderExistingRule(t *testing.T) {
	store := newTestStore(t)
	fakeSlackctl(t, `case "$1 $2" in
"auth test") echo '{"ok":true,"user_id":"U0000000009"}' ;;
"message list") echo '[{"user":"`+bobID+`"}]' ;;
esac
`)
	if _, err := store.AddAutosendRule("user", bobID, "Bob"); err != nil {
		t.Fatal(err)
	}
	old := addDraft(t, store, "Bob", "", dmID)
	if mustGet(t, store, old.ID).AutoSendAt != "" {
		t.Fatal("a draft without user ID cannot match the person rule yet")
	}
	m := sized(newModel(store, nil), 80, 24)
	m, cmd := keyCmd(m, "a")
	if cmd == nil {
		t.Fatal("expected a lookup")
	}
	u, _ := m.Update(cmd())
	m = u.(model)
	if mustGet(t, store, old.ID).AutoSendAt == "" {
		t.Fatal("saving the user ID under an existing rule must start the countdown")
	}
	if view := screen(t, m, 80, 24); !strings.Contains(view, "Auto-send already on for Bob") || !strings.Contains(view, "⏱") {
		t.Fatalf("expected 'already on' and a countdown:\n%s", view)
	}
}

func TestLookupWithNoPartnerPointsToChannelKey(t *testing.T) {
	store := newTestStore(t)
	fakeSlackctl(t, `case "$1 $2" in
"auth test") echo '{"ok":true,"user_id":"U0000000009"}' ;;
"message list") echo '[{"user":"U0000000009"}]' ;;
esac
`)
	addDraft(t, store, "Bob", "", dmID)
	m := sized(newModel(store, nil), 80, 24)
	if err := store.SetLanguage("zh-Hans"); err != nil {
		t.Fatal(err)
	}
	m.syncLanguage()
	defer func() { _ = store.SetLanguage("en"); m.syncLanguage() }()
	m, cmd := keyCmd(m, "a")
	u, _ := m.Update(cmd())
	m = u.(model)
	if view := screen(t, m, 80, 24); !strings.Contains(view, "这条私聊里最近没有对方的消息") {
		t.Fatalf("expected the translated no-partner message:\n%s", view)
	}
}
