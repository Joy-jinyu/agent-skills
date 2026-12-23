package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestMatchWakeWholeTokenAnyCase(t *testing.T) {
	words := []string{"@autopilot"}
	for _, tc := range []struct {
		text, instruction string
		ok                bool
	}{
		{"@autopilot 帮我回", "帮我回", true},
		{"hi @AutoPilot, 看下", "hi 看下", true},
		{"@autopilot帮我回", "帮我回", true},
		{"帮我回@autopilot", "帮我回", true},
		{"please @autopilot reply", "please reply", true},
		{"@AUTOPILOT", "", true},
		{"@autopilot: say it ships Friday.", "say it ships Friday.", true},
		{"(@autopilot)", "()", true},
		{"@autopilots", "", false},
		{"mail@autopilot", "", false},
		{"@autopilot_bot", "", false},
		{"@autopilot-bot", "", false},
		{"autopilot", "", false},
		{"", "", false},
		{"see https://example.com/@autopilot", "", false},
		{"https://example.com/?q=@autopilot", "", false},
		{"<https://example.com/x?q=@autopilot|link>", "", false},
		{"a:@autopilot", "", false},
		{"<https://example.com|docs> @autopilot 看下", "<https://example.com|docs> 看下", true},
		{"<@U0000000002> @autopilot 回他", "<@U0000000002> 回他", true},
	} {
		word, instruction, ok := matchWake(tc.text, words)
		if ok != tc.ok || instruction != tc.instruction || (ok && word != "@autopilot") {
			t.Errorf("matchWake(%q) = %q, %q, %v; want instruction %q, %v", tc.text, word, instruction, ok, tc.instruction, tc.ok)
		}
	}
	if word, instruction, ok := matchWake("看下 AP! 谢谢", []string{"@autopilot", "ap!"}); !ok || word != "ap!" || instruction != "看下 谢谢" {
		t.Fatalf("a word without @ reports itself as saved: %q %q %v", word, instruction, ok)
	}
	if _, _, ok := matchWake("x/ap", []string{"/ap"}); ok {
		t.Fatal("a word starting with / still needs a boundary before it")
	}
	if _, instruction, ok := matchWake("run /ap now", []string{"/ap"}); !ok || instruction != "run now" {
		t.Fatalf("a word starting with / matches after a space: %q %v", instruction, ok)
	}
	if _, _, ok := matchWake("@autopilot", nil); ok {
		t.Fatal("no wake words: nothing matches")
	}
}

func runWake(t *testing.T, root string, args ...string) (string, int) {
	t.Helper()
	return captureStdout(t, func() int { return runCLI(root, append([]string{"wake"}, args...)) })
}

func wakeJSON(t *testing.T, root string) []string {
	t.Helper()
	out, code := runWake(t, root, "list", "--json")
	var got struct{ Words []string }
	if code != 0 || json.Unmarshal([]byte(out), &got) != nil {
		t.Fatalf("wake list --json: %d %q", code, out)
	}
	return got.Words
}

func TestWakeCLI(t *testing.T) {
	root := t.TempDir()
	if out, code := runWake(t, root); code != 0 || strings.TrimSpace(out) != "Wake words: @autopilot" {
		t.Fatalf("default list: %d %q", code, out)
	}
	if out, code := runWake(t, root, "add", "/AP"); code != 0 || strings.TrimSpace(out) != "Wake words: @autopilot · /AP" {
		t.Fatalf("add prints the new list: %d %q", code, out)
	}
	for _, bad := range []string{"/ap", "@AutoPilot", "two words", "", strings.Repeat("长", maxWakeWordRunes+1), "a<b", "a>b", "a&b"} {
		if _, code := runWake(t, root, "add", bad); code != 1 {
			t.Fatalf("add %q should be refused, got exit %d", bad, code)
		}
	}
	if _, code := runWake(t, root, "add", strings.Repeat("长", maxWakeWordRunes)); code != 0 {
		t.Fatalf("a %d-character word is allowed", maxWakeWordRunes)
	}
	if got := wakeJSON(t, root); strings.Join(got, ",") != "@autopilot,/AP,"+strings.Repeat("长", maxWakeWordRunes) {
		t.Fatalf("refused adds must not change the list: %q", got)
	}
	if _, code := runWake(t, root, "remove", "@AUTOPILOT"); code != 0 {
		t.Fatal("remove matches any letter case")
	}
	if _, code := runWake(t, root, "remove", "@autopilot"); code != 1 {
		t.Fatal("removing a word that is not there fails")
	}
	runWake(t, root, "remove", "/ap")
	runWake(t, root, "remove", strings.Repeat("长", maxWakeWordRunes))
	if got := wakeJSON(t, root); len(got) != 0 {
		t.Fatalf("removing every word leaves an empty list (off), not the default: %q", got)
	}
	if out, _ := runWake(t, root); !strings.Contains(out, "No wake words") {
		t.Fatalf("empty list: %q", out)
	}
	if out, code := runWake(t, root, "reset"); code != 0 || strings.TrimSpace(out) != "Wake words: @autopilot" {
		t.Fatalf("reset restores the default: %d %q", code, out)
	}
	for _, args := range [][]string{{"add"}, {"add", "a", "b"}, {"list", "x"}, {"bogus"}} {
		if _, code := runWake(t, root, args...); code != 2 {
			t.Fatalf("wake %q should be a usage error, got %d", args, code)
		}
	}
}

// TestListenScriptWakeWords runs listen.sh end to end: only the user's own messages holding a wake word come out, as
// WAKE lines; changing the words mid-run applies to the next message without a restart.
func TestListenScriptWakeWords(t *testing.T) {
	t.Parallel()
	e := newScriptEnv(t)
	msg := func(fields string) string { return `{"type":"message",` + fields + `}` }
	const me, other = `"user":"U0000000001"`, `"user":"U0000000002"`
	lines := []string{
		msg(`"channel":"C0000000001",` + me + `,"ts":"1.1","thread_ts":"1.0","text":"@autopilot 帮我回一下"`),
		msg(`"channel":"C0000000001",` + me + `,"ts":"1.2","text":"no wake word here"`),
		msg(`"channel":"D0000000001",` + me + `,"ts":"1.3","text":"hi @AutoPilot, 看下 <@U0000000002>"`),
		msg(`"channel":"C0000000001",` + other + `,"ts":"1.4","text":"@autopilot please"`),
		msg(`"channel":"D0000000001",` + other + `,"ts":"1.5","text":"@autopilot in a DM"`),
		msg(`"channel":"C0000000001",` + other + `,"ts":"1.6","text":"<@U0000000001> @autopilot"`),
		msg(`"channel":"C0000000001",` + me + `,"subtype":"message_changed","ts":"1.7","text":"@autopilot edited","message":{` + me + `,"text":"@autopilot edited"}`),
		msg(`"channel":"C0000000001",` + me + `,"subtype":"file_share","ts":"1.8","text":"@autopilot 看图"`),
		msg(`"channel":"C0000000001",` + me + `,"subtype":"me_message","ts":"1.9","text":"@autopilot waves"`),
		msg(`"channel":"C0000000001",` + me + `,"ts":"2.0","text":"@autopilot from a bot","bot_id":"B0000000001"`),
		msg(`"channel":"C0000000001",` + me + `,"ts":"2.1","text":"mail@autopilot @autopilots"`),
		msg(`"channel":"C0000000001",` + me + `,"ts":"2.2","text":"@autopilot帮我回"`),
	}
	script := `if [ "$1" = auth ]; then printf '%s\n' "$AUTH_OK"; exit 0; fi
echo '{"type":"_connected"}'
`
	for _, l := range lines {
		script += "echo '" + l + "'\n"
	}
	script += `bash "$AP" wake add /ap >/dev/null
bash "$AP" wake remove @autopilot >/dev/null
echo '` + msg(`"channel":"C0000000001",`+me+`,"ts":"3.1","text":"/AP 回他"`) + `'
echo '` + msg(`"channel":"C0000000001",`+me+`,"ts":"3.2","text":"@autopilot no longer a word"`) + `'
`
	e.fakeSlackctl(t, script)
	out, err := e.command("bash", filepath.Join(e.scripts, "listen.sh")).Output()
	if err != nil {
		t.Fatalf("listen.sh: %v", err)
	}
	got := strings.Split(strings.TrimSpace(string(out)), "\n")
	want := []string{
		`{"kind":"WAKE","channel":"C0000000001","user":"U0000000001","ts":"1.1","thread_ts":"1.0","text":"@autopilot 帮我回一下","wake":"@autopilot","instruction":"帮我回一下"}`,
		`{"kind":"WAKE","channel":"D0000000001","user":"U0000000001","ts":"1.3","thread_ts":null,"text":"hi @AutoPilot, 看下 <@U0000000002>","wake":"@autopilot","instruction":"hi 看下 <@U0000000002>"}`,
		`REPLY_OK 1.5`,
		`REPLY_OK 1.6`,
		`{"kind":"WAKE","channel":"C0000000001","user":"U0000000001","ts":"1.8","thread_ts":null,"text":"@autopilot 看图","wake":"@autopilot","instruction":"看图"}`,
		`{"kind":"WAKE","channel":"C0000000001","user":"U0000000001","ts":"1.9","thread_ts":null,"text":"@autopilot waves","wake":"@autopilot","instruction":"waves"}`,
		`{"kind":"WAKE","channel":"C0000000001","user":"U0000000001","ts":"2.2","thread_ts":null,"text":"@autopilot帮我回","wake":"@autopilot","instruction":"帮我回"}`,
		`{"kind":"WAKE","channel":"C0000000001","user":"U0000000001","ts":"3.1","thread_ts":null,"text":"/AP 回他","wake":"/ap","instruction":"回他"}`,
	}
	if len(got) != len(want) {
		t.Fatalf("want %d lines, got:\n%s", len(want), out)
	}
	for i, w := range want {
		if ts, ok := strings.CutPrefix(w, "REPLY_OK "); ok {
			var ev map[string]any
			if json.Unmarshal([]byte(got[i]), &ev) != nil || ev["kind"] != "REPLY_OK" || ev["ts"] != ts {
				t.Fatalf("line %d: want REPLY_OK for ts %s, got %s", i+1, ts, got[i])
			}
			continue
		}
		if got[i] != w {
			t.Fatalf("line %d:\nwant %s\ngot  %s", i+1, w, got[i])
		}
	}
}

// TestSettingsWakeWords adds and removes wake words on the Settings page; a duplicate is refused with the reason.
func TestSettingsWakeWords(t *testing.T) {
	store := newTestStore(t)
	m := sized(newModel(store, nil), 80, 24)
	m = press(m, ",")
	add := len(m.settingRows()) - 1
	m = onRow(press(m, ","), add)
	view := screen(t, m, 80, 24)
	mustContain(t, view, "section", "Wake words", `Post “@autopilot …” in Slack to get a reply draft for that conversation`, "enter add")
	if !strings.Contains(lineWith(view, "›"), "Add a wake word…") {
		t.Fatalf("cursor should be on the add row:\n%s", view)
	}

	m = press(m, "enter")
	mustContain(t, screen(t, m, 80, 24), "input", "New wake word (no spaces · Enter · Esc cancels): ▏", "esc cancel")
	m = press(m, "/a", "q", "enter") // q types, it does not quit
	if words, _ := store.WakeWords(); strings.Join(words, ",") != "@autopilot,/aq" {
		t.Fatalf("enter saves the typed word: %q", words)
	}
	view = screen(t, m, 80, 24)
	mustContain(t, view, "added", "✓ Wake word /aq added", "/aq")
	if !strings.Contains(lineWith(view, "›"), "Add a wake word…") {
		t.Fatalf("after adding, the cursor stays on the add row so enter adds another:\n%s", view)
	}

	m = press(m, "enter", "@AUTOPILOT", "enter")
	mustContain(t, screen(t, m, 80, 24), "duplicate", `✕ Wake words not saved: wake word "@autopilot" is already in the list`)
	m = press(m, "enter", "x", "esc")
	if words, _ := store.WakeWords(); len(words) != 2 {
		t.Fatalf("esc must not save: %q", words)
	}

	m = onRow(press(m, ","), add-1)
	m = press(m, "d")
	mustContain(t, screen(t, m, 80, 24), "confirm", "Remove wake word @autopilot? y/n", "y remove · n keep")
	m = press(m, "n")
	mustContain(t, screen(t, m, 80, 24), "kept", "Kept wake word @autopilot")
	m = press(m, "enter", "y")
	if words, _ := store.WakeWords(); strings.Join(words, ",") != "/aq" {
		t.Fatalf("y removes the word: %q", words)
	}
	m = press(m, "d", "y")
	view = screen(t, m, 80, 24)
	mustContain(t, view, "none", "None · your own Slack messages never wake the agent")
	if !strings.Contains(lineWith(view, "›"), "Add a wake word…") {
		t.Fatalf("with no words the cursor ends on the add row:\n%s", view)
	}

	if err := store.AddWakeWord("/elsewhere"); err != nil {
		t.Fatal(err)
	}
	u, _ := m.Update(tickMsg(time.Now()))
	mustContain(t, screen(t, u.(model), 80, 24), "reload", "/elsewhere", `Post “/elsewhere …”`)
}

// TestSettingsWakeSectionFits renders the section in zh-Hans and en at 80x24 and 86x54 (screen checks the width),
// with the cursor on the add row so the section is in view.
func TestSettingsWakeSectionFits(t *testing.T) {
	for _, code := range []string{"zh-Hans", "en"} {
		for _, size := range [][2]int{{80, 24}, {86, 54}} {
			t.Run(fmt.Sprintf("%s/%dx%d", code, size[0], size[1]), func(t *testing.T) {
				store := newTestStore(t)
				if _, err := store.AddAutosendRule("user", aliceID, "Alice"); err != nil {
					t.Fatal(err)
				}
				useLanguage(t, store, code)
				m := sized(newModel(store, nil), size[0], size[1])
				m = press(m, ",")
				m = onRow(press(m, ","), len(m.settingRows())-1)
				view := screen(t, m, size[0], size[1])
				mustContain(t, view, "wake section", T("settings.wake"), T("settings.wakeHint", "@autopilot"), "@autopilot", T("settings.wakeAdd"))
			})
		}
	}
}

// TestDraftAddNoAutosend: with an "all" rule on, a draft added with --no-autosend never gets a countdown, also when
// rules change later, and `autosend due` does not send it.
func TestDraftAddNoAutosend(t *testing.T) {
	root := t.TempDir()
	store, err := openStore(root)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if _, err := store.AddAutosendRule("all", "", ""); err != nil {
		t.Fatal(err)
	}
	add := func(extra ...string) Draft {
		t.Helper()
		args := append([]string{"draft", "add", "--to", "Alice", "--to-user", aliceID, "--channel", dmID, "--body", "hi", "--json"}, extra...)
		out, code := captureStdout(t, func() int { return runCLI(root, args) })
		var d Draft
		if code != 0 || json.Unmarshal([]byte(out), &d) != nil {
			t.Fatalf("draft add: %d %q", code, out)
		}
		return d
	}
	held, normal := add("--no-autosend"), add("--keep-others")
	if held.AutoSendAt != "" || !held.AutoSendCancelled || normal.AutoSendAt == "" {
		t.Fatalf("--no-autosend starts no countdown, a plain add does: %+v / %+v", held, normal)
	}
	if _, err := store.AddAutosendRule("user", aliceID, "Alice"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.SetAutosendEnabled(true); err != nil {
		t.Fatal(err)
	}
	if got, _ := store.GetDraft(held.ID); got.AutoSendAt != "" {
		t.Fatalf("a rule change must not start its countdown: %+v", got)
	}
	m := sized(newModel(store, nil), 80, 24)
	if view := screen(t, m, 80, 24); strings.Count(view, "⏱") != 1 {
		t.Fatalf("only the plain draft shows a countdown:\n%s", view)
	}
	fakeSlackctl(t, `echo '{"ok":true,"ts":"1700000000.000100"}'`)
	results, err := store.SendDueDrafts(time.Now().Add(2 * time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range results {
		if r.ID == held.ID {
			t.Fatalf("autosend due must never send a --no-autosend draft: %+v", results)
		}
	}
	if got, _ := store.GetDraft(held.ID); got.Status != "pending" {
		t.Fatalf("it waits for the user's send: %+v", got)
	}
}

// TestRelayDropsTheAutopilotsOwnPosts: a draft the autopilot posted comes back as the user's own message; with a wake
// word in it, it must not wake the autopilot, also when Slack echoes it before the sender recorded its ts.
func TestRelayDropsTheAutopilotsOwnPosts(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	buildAutopilot(t)
	home := filepath.Join(tmp, "home")
	store, err := openStore(home)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	sent := addDraft(t, store, "Alice", aliceID, channelID)
	tok, err := store.claimForSend(sent.ID, "", "")
	if err != nil || tok == "" {
		t.Fatalf("claim: %q %v", tok, err)
	}
	if err := store.MarkSent(sent.ID, tok, "5.1"); err != nil {
		t.Fatal(err)
	}
	inFlight := addDraft(t, store, "Bob", bobID, channelID)
	tok2, err := store.claimForSend(inFlight.ID, "", "")
	if err != nil || tok2 == "" {
		t.Fatalf("claim: %q %v", tok2, err)
	}

	fifo := filepath.Join(tmp, "out")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	listener := startFakeListener(t)
	cmd := exec.Command(autopilotBuild.bin, "listen", "relay", "--home", home, "--from", fifo,
		"--listener", strconv.Itoa(listener.Process.Pid))
	var stdout strings.Builder
	cmd.Stdout = &stdout
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	w, err := os.OpenFile(fifo, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	self := func(channel, ts string) string {
		return `{"kind":"_self","channel":"` + channel + `","user":"U0000000001","ts":"` + ts + `","thread_ts":null,"text":"@autopilot in the reply"}` + "\n"
	}
	_, _ = w.WriteString(self(channelID, "5.1")) // posted and recorded
	_, _ = w.WriteString(self(dmID, "5.1"))      // same ts, another conversation: the user's own
	_, _ = w.WriteString(self(channelID, "6.1")) // echoed while Bob's draft is still being posted
	time.Sleep(300 * time.Millisecond)
	if err := store.MarkSent(inFlight.ID, tok2, "6.1"); err != nil {
		t.Fatal(err)
	}
	_ = w.Close()
	if err := cmd.Wait(); err != nil {
		t.Fatalf("relay: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(stdout.String()), "\n")
	if len(lines) != 1 || !strings.Contains(lines[0], `"kind":"WAKE","channel":"`+dmID+`"`) {
		t.Fatalf("only the user's own message wakes the autopilot, got:\n%s", stdout.String())
	}
}

// TestAutopilotBinaryPerScriptsDir: every copy of the skill gets its own binary, so one copy never runs another's.
func TestAutopilotBinaryPerScriptsDir(t *testing.T) {
	cache := t.TempDir()
	where := func(script string) string {
		t.Helper()
		cmd := exec.Command("bash", script, "--print-bin")
		cmd.Env = append(os.Environ(), "XDG_CACHE_HOME="+cache)
		out, err := cmd.Output()
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(out))
	}
	src, err := os.ReadFile(filepath.Join("..", "autopilot.sh"))
	if err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(t.TempDir(), "autopilot.sh")
	if err := os.WriteFile(other, src, 0o755); err != nil {
		t.Fatal(err)
	}
	here, there := where(filepath.Join("..", "autopilot.sh")), where(other)
	if here == there || filepath.Dir(filepath.Dir(here)) != filepath.Join(cache, "slack-autopilot") {
		t.Fatalf("each scripts directory needs its own binary under the cache: %s / %s", here, there)
	}
	if again := where(filepath.Join("..", "autopilot.sh")); again != here {
		t.Fatalf("the path must be stable: %s then %s", here, again)
	}
}

// TestListenRefusesAnOldBinary: a binary without wake words (it has an old relay that would print the user's own
// messages) fails the listener with the rebuild command, before any message is read.
func TestListenRefusesAnOldBinary(t *testing.T) {
	t.Parallel()
	e := newScriptEnv(t)
	script := fakeAutopilotScripts(t, e.scripts, `if [ "$1" = wake ]; then echo "unknown subcommand: wake" >&2; exit 2; fi`)
	e.fakeSlackctl(t, `if [ "$1" = auth ]; then printf '%s\n' "$AUTH_OK"; exit 0; fi
echo '{"type":"message","channel":"C0000000001","user":"U0000000001","ts":"1.1","text":"@autopilot hi"}'
`)
	out, err := e.command("bash", script).Output()
	if ee, ok := err.(*exec.ExitError); !ok || ee.ExitCode() != 1 || len(out) != 0 {
		t.Fatalf("exit 1 with no stdout expected, got %v %q", err, out)
	}
	store, err := openStore(e.home)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if st := mustListen(t, store); st.State != listenFailed || !strings.Contains(st.Detail, "--rebuild") {
		t.Fatalf("want failed naming --rebuild, got %+v", st)
	}
}
