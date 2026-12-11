package main

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
)

// TestMain puts a slackctl that always fails first on PATH, so no test can reach the real one by accident.
// Tests that need slackctl install their own fake in front of it.
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "no-slackctl")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	script := "#!/bin/sh\necho 'real slackctl is blocked in tests' >&2\nexit 97\n"
	if err := os.WriteFile(filepath.Join(dir, "slackctl"), []byte(script), 0o755); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	code := m.Run()
	os.RemoveAll(dir)
	if autopilotBuild.root != "" {
		os.RemoveAll(autopilotBuild.root)
	}
	os.Exit(code)
}

const groupID = "G0000000003"

// channelListSlackctl installs a fake slackctl whose channel list knows channelID and groupID, and returns the file
// that logs each channel list call.
func channelListSlackctl(t *testing.T, names string) string {
	t.Helper()
	log := filepath.Join(t.TempDir(), "list.log")
	fakeSlackctl(t, `case "$1 $2" in
"channel list") echo "$*" >> '`+log+`'; echo '`+names+`' ;;
*) exit 1 ;;
esac
`)
	return log
}

func knownChannels(channelName string) string {
	return `[{"id":"` + channelID + `","name":"` + channelName + `"},{"id":"` + groupID + `","name":"mpdm-a--b-1"}]`
}

func failingSlackctl(t *testing.T) {
	t.Helper()
	fakeSlackctl(t, "echo 'not_authed' >&2\nexit 1\n")
}

func captureStderr(t *testing.T, fn func() int) (string, int) {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	orig := os.Stderr
	os.Stderr = w
	code := fn()
	os.Stderr = orig
	_ = w.Close()
	out, _ := io.ReadAll(r)
	return string(out), code
}

func storedRule(t *testing.T, store *Store, kind, target string) AutosendRule {
	t.Helper()
	cfg, err := store.AutosendConfig()
	if err != nil {
		t.Fatal(err)
	}
	r, ok := cfg.rule(kind, target)
	if !ok {
		t.Fatalf("no %s rule for %s in %+v", kind, target, cfg.rules)
	}
	return r
}

func update(m model, msg tea.Msg) model {
	u, _ := m.Update(msg)
	return u.(model)
}

func TestOldRulesTableGetsChannelName(t *testing.T) {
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
    PRIMARY KEY(kind, target)
);
INSERT INTO autosend_rules (kind, target, label) VALUES ('channel', 'C0000000001', 'Bob');
`); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()

	for i := 0; i < 2; i++ {
		store, err := openStore(root)
		if err != nil {
			t.Fatalf("open %d: %v", i, err)
		}
		r := storedRule(t, store, "channel", channelID)
		if r.Label != "Bob" {
			t.Fatalf("open %d: old rule lost its label: %+v", i, r)
		}
		switch i {
		case 0:
			if r.ChannelName != "" {
				t.Fatalf("migrated rule should start without a name, got %q", r.ChannelName)
			}
			if err := store.SetChannelNames(map[string]string{channelID: "release-train"}); err != nil {
				t.Fatal(err)
			}
		case 1:
			if r.ChannelName != "release-train" {
				t.Fatalf("name should survive a reopen, got %q", r.ChannelName)
			}
		}
		_ = store.Close()
	}
}

func TestChannelKeyAddsRuleThenShowsName(t *testing.T) {
	store := newTestStore(t)
	channelListSlackctl(t, knownChannels("release-train"))
	addDraft(t, store, "Carol", "", channelID)
	m := sized(newModel(store, nil), 80, 24)

	m, cmd := keyCmd(m, "A")
	if cmd == nil {
		t.Fatal("A on a channel draft should start a name lookup")
	}
	if r := storedRule(t, store, "channel", channelID); r.ChannelName != "" {
		t.Fatalf("the rule is added before the lookup finishes, got %+v", r)
	}
	view := screen(t, m, 80, 24)
	if !hasCountdown(view, "✓ Auto-send on for channel "+channelID+" · 1 pending draft will send in 60s") {
		t.Fatalf("first flash names the channel by ID:\n%s", view)
	}

	m = update(m, cmd())
	if r := storedRule(t, store, "channel", channelID); r.ChannelName != "release-train" {
		t.Fatalf("lookup should store the name, got %+v", r)
	}
	view = screen(t, m, 80, 24)
	for _, want := range []string{"✓ Auto-send on for #release-train · 1 pending draft will send in 60s", "Auto-send in 60s · #release-train"} {
		if !hasCountdown(view, want) {
			t.Fatalf("view missing %q:\n%s", want, view)
		}
	}

	// A again removes the rule by its name and starts no lookup.
	m, cmd = keyCmd(m, "A")
	if cmd != nil {
		t.Fatal("removing a rule must not look anything up")
	}
	if view = screen(t, m, 80, 24); !strings.Contains(view, "Auto-send off for #release-train") {
		t.Fatalf("expected removal by name:\n%s", view)
	}
}

func TestChannelKeyLookupFailureKeepsRule(t *testing.T) {
	store := newTestStore(t)
	failingSlackctl(t)
	addDraft(t, store, "Carol", "", channelID)
	m := sized(newModel(store, nil), 80, 24)
	m, cmd := keyCmd(m, "A")
	if cmd == nil {
		t.Fatal("expected a lookup")
	}
	m = update(m, cmd())
	if r := storedRule(t, store, "channel", channelID); r.ChannelName != "" {
		t.Fatalf("a failed lookup stores no name, got %+v", r)
	}
	if view := screen(t, m, 80, 24); !strings.Contains(view, "Auto-send on for channel "+channelID) {
		t.Fatalf("the flash should stay on the ID:\n%s", view)
	}
}

func TestCLIAddChannelStoresName(t *testing.T) {
	store := newTestStore(t)
	log := channelListSlackctl(t, knownChannels("release-train"))
	addDraft(t, store, "Carol", "", channelID)
	out, code := captureStdout(t, func() int {
		return runAutosendCLI(store.root, []string{"add", "channel", channelID, "--label", "Carol"})
	})
	if code != 0 {
		t.Fatalf("add exit %d:\n%s", code, out)
	}
	if r := storedRule(t, store, "channel", channelID); r.ChannelName != "release-train" {
		t.Fatalf("CLI add should store the name, got %+v", r)
	}
	if raw, _ := os.ReadFile(log); !strings.Contains(string(raw), "channel list --types public_channel,private_channel,mpim --limit 1000") {
		t.Fatalf("unexpected slackctl call: %q", raw)
	}
	for _, want := range []string{"  channel " + channelID + " (#release-train)", "· in 60s (", "· #release-train"} {
		if !hasCountdown(out, want) {
			t.Fatalf("status text missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "(Carol)") {
		t.Fatalf("a known name replaces the draft recipient label:\n%s", out)
	}

	// A DM channel has no name: no lookup, no note.
	errOut, code := captureStderr(t, func() int {
		return runAutosendCLI(store.root, []string{"add", "channel", dmID, "--label", "Bob", "--json"})
	})
	if code != 0 || errOut != "" {
		t.Fatalf("DM rule: exit %d, stderr %q", code, errOut)
	}
	if n := callCount(t, log); n != 1 {
		t.Fatalf("a DM rule must not list channels, slackctl ran %d times", n)
	}
}

func TestCLIAddChannelLookupFailureStillAdds(t *testing.T) {
	store := newTestStore(t)
	failingSlackctl(t)
	errOut, code := captureStderr(t, func() int {
		return runAutosendCLI(store.root, []string{"add", "channel", channelID, "--json"})
	})
	if code != 0 {
		t.Fatalf("a failed lookup must not fail the add, exit %d: %s", code, errOut)
	}
	if r := storedRule(t, store, "channel", channelID); r.ChannelName != "" {
		t.Fatalf("no name expected, got %+v", r)
	}
	lines := strings.Split(strings.TrimSpace(errOut), "\n")
	if len(lines) != 1 || !strings.HasPrefix(lines[0], "Channel name unknown, the rule shows its ID: ") {
		t.Fatalf("expected one note line, got %q", errOut)
	}

	// An ID the listing does not contain is also unknown, not an error.
	channelListSlackctl(t, `[{"id":"C0000000777","name":"other"}]`)
	errOut, code = captureStderr(t, func() int { return runAutosendCLI(store.root, []string{"add", "channel", groupID, "--json"}) })
	if code != 0 || !strings.Contains(errOut, "Channel name unknown") {
		t.Fatalf("unlisted ID: exit %d, stderr %q", code, errOut)
	}
}

func TestStatusJSONHasChannelName(t *testing.T) {
	store := newTestStore(t)
	for _, r := range []AutosendRule{{Kind: "channel", Target: channelID}, {Kind: "user", Target: aliceID, Label: "Alice"}} {
		if _, err := store.AddAutosendRule(r.Kind, r.Target, r.Label); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.SetChannelNames(map[string]string{channelID: "release-train"}); err != nil {
		t.Fatal(err)
	}
	addDraft(t, store, "Carol", "", channelID)
	out, _ := captureStdout(t, func() int { return runAutosendCLI(store.root, []string{"status", "--json"}) })
	var got struct {
		Rules     []map[string]any `json:"rules"`
		Scheduled []map[string]any `json:"scheduled"`
	}
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("%v:\n%s", err, out)
	}
	if len(got.Rules) != 2 || got.Rules[0]["channel_name"] != "release-train" || got.Rules[1]["channel_name"] != "" {
		t.Fatalf("rules should carry channel_name:\n%s", out)
	}
	if got.Rules[0]["target"] != channelID || got.Rules[0]["kind"] != "channel" {
		t.Fatalf("existing fields must not change:\n%s", out)
	}
	if len(got.Scheduled) != 1 || got.Scheduled[0]["rule"] != "channel "+channelID {
		t.Fatalf("scheduled rule text stays language-neutral and unchanged:\n%s", out)
	}
}

func TestBackfillFillsNamesOncePerSession(t *testing.T) {
	store := newTestStore(t)
	log := channelListSlackctl(t, knownChannels("release-train"))
	for _, r := range []AutosendRule{
		{Kind: "channel", Target: channelID, Label: "Bob"},
		{Kind: "channel", Target: groupID},
		{Kind: "channel", Target: dmID, Label: "Bob"},
		{Kind: "user", Target: aliceID, Label: "Alice"},
	} {
		if _, err := store.AddAutosendRule(r.Kind, r.Target, r.Label); err != nil {
			t.Fatal(err)
		}
	}
	m := sized(newModel(store, nil), 80, 30)
	var start tea.Msg
	for _, msg := range runBatch(m.Init()) {
		if _, ok := msg.(backfillNamesMsg); ok {
			start = msg
		}
	}
	if start == nil {
		t.Fatal("the console should ask for the backfill when it starts")
	}
	u, cmd := m.Update(start)
	m = u.(model)
	if cmd == nil {
		t.Fatal("unnamed channel rules should start a backfill")
	}
	m = update(m, cmd())
	if a, b := storedRule(t, store, "channel", channelID).ChannelName, storedRule(t, store, "channel", groupID).ChannelName; a != "release-train" || b != "mpdm-a--b-1" {
		t.Fatalf("backfill should name both channels, got %q %q", a, b)
	}
	if r := storedRule(t, store, "channel", dmID); r.ChannelName != "" {
		t.Fatalf("a DM rule gets no name, got %+v", r)
	}
	if m.status != "" {
		t.Fatalf("a backfill that worked flashes nothing, got %q", m.status)
	}

	// A new unnamed rule later in the session waits for the next session.
	if _, err := store.AddAutosendRule("channel", "C0000000555", ""); err != nil {
		t.Fatal(err)
	}
	m, cmd = keyCmd(m, ",")
	if cmd != nil {
		t.Fatal("the backfill runs at most once per session")
	}
	if n := callCount(t, log); n != 1 {
		t.Fatalf("one listing for the whole backfill, got %d", n)
	}
	view := screen(t, m, 80, 30)
	for _, want := range []string{"Channel #release-train", "Channel #mpdm-a--b-1", "Direct message with Bob", "Channel C0000000555"} {
		if !strings.Contains(view, want) {
			t.Fatalf("settings missing %q:\n%s", want, view)
		}
	}
	if strings.Contains(view, "added from") {
		t.Fatalf("named and DM rules no longer say which draft added them:\n%s", view)
	}
}

func TestBackfillOnSettingsOpenAndQuietFailure(t *testing.T) {
	store := newTestStore(t)
	failingSlackctl(t)
	m := sized(newModel(store, nil), 80, 24)
	if _, cmd := m.Update(backfillNamesMsg{}); cmd != nil {
		t.Fatal("no channel rules: nothing to backfill at start")
	}
	if _, err := store.AddAutosendRule("channel", channelID, "Bob"); err != nil {
		t.Fatal(err)
	}
	m, cmd := keyCmd(m, ",")
	if cmd == nil {
		t.Fatal("opening Settings with an unnamed rule should backfill")
	}
	m = update(m, cmd())
	view := screen(t, m, 80, 24)
	if !strings.Contains(view, "Channel names unavailable: ") || strings.Contains(view, "✕") {
		t.Fatalf("a failed backfill shows one muted line, no error mark:\n%s", view)
	}
	if line := lineWith(view, "Channel "+channelID); !strings.Contains(line, "(added from Bob's draft)") {
		t.Fatalf("without a name the row keeps today's wording:\n%s", view)
	}
	m = press(m, "esc")
	if _, cmd = keyCmd(m, ","); cmd != nil {
		t.Fatal("a failed backfill is not retried in the same session")
	}
}

func TestDMChannelRuleWording(t *testing.T) {
	store := newTestStore(t)
	addDraft(t, store, "Bob", "", dmID)
	m := sized(newModel(store, nil), 80, 24)
	m, cmd := keyCmd(m, "A")
	if cmd != nil {
		t.Fatal("a DM channel has no name to look up")
	}
	view := screen(t, m, 80, 24)
	for _, want := range []string{"Auto-send on for direct message with Bob", "Auto-send in 60s · direct message with Bob"} {
		if !hasCountdown(view, want) {
			t.Fatalf("view missing %q:\n%s", want, view)
		}
	}
	m = press(m, ",")
	if view = screen(t, m, 80, 24); !strings.Contains(view, "Direct message with Bob") || strings.Contains(view, "Channel "+dmID) {
		t.Fatalf("settings should name the DM partner:\n%s", view)
	}
	out, _ := captureStdout(t, func() int { return runAutosendCLI(store.root, []string{"status"}) })
	if !strings.Contains(out, "  channel "+dmID+" (direct message with Bob)") {
		t.Fatalf("status text should name the DM partner:\n%s", out)
	}
}

// TestLongChannelNameFits80x24 shows a 40-character CJK channel name in the body header, the flash and the Settings
// row in every language: screen() fails on any line wider than 80 columns, and the row's countdown must survive.
func TestLongChannelNameFits80x24(t *testing.T) {
	const w, h = 80, 24
	long := strings.Repeat("频", 40)
	for _, l := range languages {
		t.Run(l.code, func(t *testing.T) {
			store := newTestStore(t)
			channelListSlackctl(t, knownChannels(long))
			addDraft(t, store, "Carol", "", channelID)
			useLanguage(t, store, l.code)
			m := sized(newModel(store, nil), w, h)
			m, cmd := keyCmd(m, "A")
			m = update(m, cmd())
			if r := storedRule(t, store, "channel", channelID); r.ChannelName != long {
				t.Fatalf("name not stored: %+v", r)
			}
			view := screen(t, m, w, h)
			mustContain(t, view, "body header", T("body.reply"), "#频频")
			m = onRow(m, rowFirstRule)
			view = screen(t, m, w, h)
			cur := lineWith(view, "›")
			if !strings.Contains(cur, "#频频") || !strings.Contains(cur, "…") || !strings.Contains(cur, T("settings.countingDown", 1)) {
				t.Fatalf("rule row should truncate the name and keep the count: %q\n%s", cur, view)
			}
		})
	}
}
