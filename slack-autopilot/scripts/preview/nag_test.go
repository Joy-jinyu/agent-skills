package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// nagNote is one notification review-nag.sh handed to the notifier app (or, with via "osascript", its fallback).
type nagNote struct {
	via, title, subtitle, body, group string
}

// nagRun is review-nag.sh running from a temp scripts directory against a temp data directory. Its notifier.sh is a
// fake that records each card (failing when fail is set, so the terminal / osascript fallback runs), and its PATH
// starts with fakes: uname says Darwin and swiftc exists (so the notifier path is taken on any OS), tmux finds no
// server, osascript records the message, and slackctl answers ok:false.
type nagRun struct {
	e     *scriptEnv
	store *Store
	rec   string
	dir   string
	cmd   *exec.Cmd
}

func newNagRun(t *testing.T, failNotifier bool) *nagRun {
	t.Helper()
	e := newScriptEnv(t)
	dir := t.TempDir()
	src, err := os.ReadFile(filepath.Join(e.scripts, "review-nag.sh"))
	if err != nil {
		t.Fatal(err)
	}
	exit := "0"
	if failNotifier {
		exit = "1"
	}
	files := map[string]string{
		"review-nag.sh": string(src),
		"autopilot.sh":  "#!/usr/bin/env bash\nexec bash \"$AP\" \"$@\"\n",
		"notifier.sh":   "#!/usr/bin/env bash\n[ \"$1\" = send ] || exit 2\nexit " + exit + "\n",
	}
	if !failNotifier {
		files["notifier.sh"] = "#!/usr/bin/env bash\n[ \"$1\" = send ] || exit 2\nprintf 'notifier\\x1f%s\\x1f%s\\x1f%s\\x1f%s\\x1e' \"$2\" \"$3\" \"$4\" \"$5\" >>\"$STATE_DIR/notes\"\n"
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	bin := t.TempDir()
	for name, body := range map[string]string{
		"uname":  "echo Darwin",
		"swiftc": "exit 0",
		"tmux":   "exit 1",
		// Octal escapes: /bin/sh is dash on Linux, whose printf has no \x escapes.
		"osascript": `printf 'osascript\037%s\037\037\037\036' "$7" >>"$STATE_DIR/notes"`,
	} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	slackctl := fakeSlackctlPath(t, `echo '{"ok":false,"error":"channel_not_found"}'`)
	e.set("PATH="+bin+string(os.PathListSeparator)+slackctl, "HOME="+e.tmp,
		"SLACK_AUTOPILOT_NAG_POLL_S=1", "SLACK_AUTOPILOT_NAG_NEW_WINDOW_S=1", "SLACK_AUTOPILOT_NAG_EVERY_S=2")
	store, err := openStore(e.home)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	return &nagRun{e: e, store: store, rec: filepath.Join(e.tmp, "notes"), dir: dir}
}

func (r *nagRun) start(t *testing.T) {
	t.Helper()
	r.cmd = r.e.command("bash", filepath.Join(r.dir, "review-nag.sh"))
	stderr, err := os.Create(filepath.Join(r.e.tmp, "stderr"))
	if err != nil {
		t.Fatal(err)
	}
	r.cmd.Stderr = stderr
	if err := r.cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = r.cmd.Process.Signal(syscall.SIGTERM)
		done := make(chan struct{})
		go func() { _ = r.cmd.Wait(); close(done) }()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			_ = r.cmd.Process.Kill()
			<-done
		}
		stderr.Close()
	})
}

func (r *nagRun) notes() []nagNote {
	raw, _ := os.ReadFile(r.rec)
	var out []nagNote
	for _, rec := range strings.Split(string(raw), "\x1e") {
		f := strings.Split(rec, "\x1f")
		if len(f) == 5 {
			out = append(out, nagNote{via: f[0], title: f[1], subtitle: f[2], body: f[3], group: f[4]})
		}
	}
	return out
}

// waitNotes waits until at least n notifications arrived, then for one more poll round to catch extras.
func (r *nagRun) waitNotes(t *testing.T, n int) []nagNote {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for len(r.notes()) < n {
		if time.Now().After(deadline) {
			t.Fatalf("waited for %d notifications, got %+v", n, r.notes())
		}
		time.Sleep(100 * time.Millisecond)
	}
	time.Sleep(1500 * time.Millisecond)
	return r.notes()
}

// nagLanguage saves the language review-nag.sh reads, leaving this process's language alone (the script tests run in
// parallel).
func nagLanguage(t *testing.T, store *Store, code string) {
	t.Helper()
	if err := store.SetLanguage(code); err != nil {
		t.Fatal(err)
	}
}

func nagDraft(t *testing.T, store *Store, to, channel, thread string) Draft {
	t.Helper()
	d, err := store.AddDraft(Draft{Topic: "t", Question: "能看一下吗？", Body: "看过了。", Meta: DraftMeta{To: to, Channel: channel, ThreadTS: thread}})
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// TestNagMergesNewDraftsAndReminders: three drafts arriving together are one "3 new drafts" notification, and each
// reminder round is one "3 drafts waiting" notification, both in their own stable group, never one per draft.
func TestNagMergesNewDraftsAndReminders(t *testing.T) {
	t.Parallel()
	r := newNagRun(t, false)
	nagLanguage(t, r.store, "zh-Hans")
	nagDraft(t, r.store, "Alice", dmID, "")
	nagDraft(t, r.store, "Bob", channelID, "1.2")
	nagDraft(t, r.store, "Carol", "D0000000002", "")
	r.start(t)
	notes := r.waitNotes(t, 2)
	want0 := nagNote{via: "notifier", title: "3 条新草稿待审核", body: "Alice、Bob、Carol", group: "drafts-new"}
	if notes[0] != want0 {
		t.Fatalf("first notification %+v, want %+v", notes[0], want0)
	}
	want := nagNote{via: "notifier", title: "3 条草稿待审核", body: "Alice、Bob、Carol", group: "drafts-waiting"}
	for _, n := range notes[1:] {
		if n != want {
			t.Fatalf("reminder %+v, want %+v (all: %+v)", n, want, notes)
		}
	}
}

// TestNagFallbackUsesMergedText: without the notifier app the osascript line carries the same summary.
func TestNagFallbackUsesMergedText(t *testing.T) {
	t.Parallel()
	r := newNagRun(t, true)
	nagLanguage(t, r.store, "zh-Hans")
	nagDraft(t, r.store, "Alice", dmID, "")
	nagDraft(t, r.store, "Bob", channelID, "1.2")
	r.start(t)
	notes := r.waitNotes(t, 1)
	if n := notes[0]; n.via != "osascript" || n.title != "2 条新的 Slack 草稿待审核 · Alice、Bob" {
		t.Fatalf("fallback notification %+v", n)
	}
}

// TestNagSingleNewDraftKeepsTheCard: one new draft is announced with its own card (who and where, question, answer).
// A draft superseded before the window ended is never announced.
func TestNagSingleNewDraftKeepsTheCard(t *testing.T) {
	t.Parallel()
	r := newNagRun(t, false)
	nagLanguage(t, r.store, "zh-Hans")
	// The replacement comes while the first draft's window is still open, after review-nag has seen the first one.
	r.e.set("SLACK_AUTOPILOT_NAG_NEW_WINDOW_S=4")
	r.start(t)
	time.Sleep(1200 * time.Millisecond)
	old := nagDraft(t, r.store, "Carol", dmID, "")
	time.Sleep(2 * time.Second)
	_, res, err := r.store.AddDraftSuperseding(Draft{Topic: "t", Question: "能看一下吗？", Body: "看过了，没问题。", Meta: DraftMeta{To: "Carol", Channel: dmID}})
	if err != nil || len(res.Superseded) != 1 || res.Superseded[0] != old.ID {
		t.Fatalf("supersede: %v %v", res, err)
	}
	notes := r.waitNotes(t, 1)
	// In the summary's group, so it replaces an older "N new drafts" banner.
	want := nagNote{via: "notifier", title: "Carol · 私聊", subtitle: "新草稿待审核", body: "问：能看一下吗？\n答：看过了，没问题。", group: "drafts-new"}
	if notes[0] != want {
		t.Fatalf("notification %+v, want %+v", notes[0], want)
	}
	for _, n := range notes[1:] {
		if n.subtitle == "新草稿待审核" || strings.Contains(n.body, "答：看过了。") {
			t.Fatalf("the superseded draft was announced: %+v", notes)
		}
	}
}

// TestNagIgnoresABadKnob: a knob that is not a positive whole number is logged once and the default used.
func TestNagIgnoresABadKnob(t *testing.T) {
	t.Parallel()
	r := newNagRun(t, false)
	nagLanguage(t, r.store, "en")
	r.e.set("SLACK_AUTOPILOT_NAG_EVERY_S=-3")
	nagDraft(t, r.store, "Alice", dmID, "")
	r.start(t)
	if notes := r.waitNotes(t, 1); notes[0].subtitle != "New draft to review" || len(notes) != 1 {
		t.Fatalf("notifications %+v (a reminder every -3 s?)", notes)
	}
	log, _ := os.ReadFile(filepath.Join(r.e.tmp, "stderr"))
	if strings.Count(string(log), "ignoring SLACK_AUTOPILOT_NAG_EVERY_S=-3 (not a positive whole number of seconds)") != 1 {
		t.Fatalf("stderr %q", log)
	}
}

// TestNagFailureAlertsStayIndividual: two failed auto-sends are two alerts, one per draft.
func TestNagFailureAlertsStayIndividual(t *testing.T) {
	t.Parallel()
	r := newNagRun(t, false)
	nagLanguage(t, r.store, "en")
	if _, err := r.store.AddAutosendRule("all", "", ""); err != nil {
		t.Fatal(err)
	}
	a := nagDraft(t, r.store, "Alice", dmID, "")
	b := nagDraft(t, r.store, "Bob", channelID, "1.2")
	makeDue(t, r.store, a.ID)
	makeDue(t, r.store, b.ID)
	r.start(t)
	notes := r.waitNotes(t, 2)
	failed := map[string]bool{}
	for _, n := range notes {
		if n.subtitle == "Auto-send failed — back in Pending" {
			failed[n.group] = true
		}
	}
	if len(failed) != 2 || !failed["draft-"+a.ID] || !failed["draft-"+b.ID] {
		t.Fatalf("want one failure alert per draft, got %+v", notes)
	}
}

func TestNotifyBatchText(t *testing.T) {
	store := newTestStore(t)
	var ids []string
	for _, to := range []string{"Alice", "Bob", "Alice", "Carol", "Dave"} {
		ids = append(ids, nagDraft(t, store, to, dmID, "").ID)
	}
	cases := []struct {
		lang, kind, want string
	}{
		{"en", "new-batch", "5 new Slack drafts to review · Alice, Bob, Carol and others"},
		{"en", "waiting-batch", "5 Slack drafts still waiting for review · Alice, Bob, Carol and others"},
		{"zh-Hans", "new-batch", "5 条新的 Slack 草稿待审核 · Alice、Bob、Carol 等"},
		{"zh-Hans", "waiting-batch", "5 条 Slack 草稿仍在等待审核 · Alice、Bob、Carol 等"},
	}
	for _, c := range cases {
		useLanguage(t, store, c.lang)
		out, code := captureStdout(t, func() int { return runNotifyCLI(store.root, append([]string{"message", c.kind}, ids...)) })
		if code != 0 || strings.TrimSpace(out) != c.want {
			t.Fatalf("%s %s: exit %d, %q, want %q", c.lang, c.kind, code, out, c.want)
		}
	}
	useLanguage(t, store, "en")
	out, _ := captureStdout(t, func() int { return runNotifyCLI(store.root, []string{"card", "waiting-batch", ids[0], ids[1]}) })
	var c notifyCard
	if json.Unmarshal([]byte(out), &c) != nil || c != (notifyCard{Title: "2 drafts waiting for review", Body: "Alice, Bob", Group: "drafts-waiting"}) {
		t.Fatalf("card %q", out)
	}
	// One id is the single draft's own card, in the summary's group.
	out, _ = captureStdout(t, func() int { return runNotifyCLI(store.root, []string{"card", "waiting-batch", ids[1]}) })
	if json.Unmarshal([]byte(out), &c) != nil || c.Subtitle != "Still waiting for review" || c.Group != "drafts-waiting" || !strings.HasPrefix(c.Title, "Bob") {
		t.Fatalf("single batch card %q", out)
	}
	// One id is the single draft's own notification.
	out, _ = captureStdout(t, func() int { return runNotifyCLI(store.root, []string{"message", "new-batch", ids[1]}) })
	if strings.TrimSpace(out) != "New Slack draft to review: "+ids[1]+" (Bob)" {
		t.Fatalf("single batch message %q", out)
	}
}
