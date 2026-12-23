package main

import (
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

// supersedeStore holds, besides the conversation's older pending draft (Alice, DM top level, counting down), a draft
// in a thread of that DM, one in another channel, and one of the same conversation that is being sent.
func supersedeStore(t *testing.T) (store *Store, old, thread, other, sending Draft) {
	t.Helper()
	store = newTestStore(t)
	if _, err := store.AddAutosendRule("user", aliceID, "Alice"); err != nil {
		t.Fatal(err)
	}
	old = addDraft(t, store, "Alice", aliceID, dmID)
	if old.AutoSendAt == "" {
		t.Fatal("the older draft should be counting down")
	}
	var err error
	if thread, err = store.AddDraft(Draft{Topic: "t", Body: "thread", Meta: DraftMeta{To: "Alice", Channel: dmID, ThreadTS: "1.2"}}); err != nil {
		t.Fatal(err)
	}
	other = addDraft(t, store, "Bob", bobID, channelID)
	sending = addDraft(t, store, "Alice", "", dmID)
	if tok, err := store.claimForSend(sending.ID, "", ""); err != nil || tok == "" {
		t.Fatalf("claim: %q %v", tok, err)
	}
	return store, old, thread, other, sending
}

func TestDraftAddSupersedesTheConversationsPendingDrafts(t *testing.T) {
	store, old, thread, other, sending := supersedeStore(t)
	if err := store.SetCurrentID(old.ID); err != nil {
		t.Fatal(err)
	}
	out, code := captureStdout(t, func() int {
		return runDraftCLI(store.root, []string{"add", "--json", "--to", "Alice", "--to-user", aliceID, "--channel", dmID, "--topic", "merged", "--body", "both answers"})
	})
	var got struct {
		ID         string   `json:"id"`
		Status     string   `json:"status"`
		Superseded []string `json:"superseded"`
	}
	if code != 0 || json.Unmarshal([]byte(out), &got) != nil {
		t.Fatalf("exit %d, output %q", code, out)
	}
	if got.Status != "pending" || !slices.Equal(got.Superseded, []string{old.ID}) {
		t.Fatalf("draft add JSON = %+v, want superseded [%s]", got, old.ID)
	}
	o := mustGet(t, store, old.ID)
	if o.Status != "skipped" || o.SupersededBy != got.ID || o.AutoSendAt != "" || !o.AutoSendCancelled {
		t.Fatalf("superseded draft = status %s, by %q, auto %q cancelled %v", o.Status, o.SupersededBy, o.AutoSendAt, o.AutoSendCancelled)
	}
	for _, d := range []Draft{thread, other} {
		if d := mustGet(t, store, d.ID); d.Status != "pending" || d.SupersededBy != "" {
			t.Fatalf("draft of another conversation touched: %s is %s (%q)", d.ID, d.Status, d.SupersededBy)
		}
	}
	if s := mustGet(t, store, sending.ID); s.Status != "sending" || s.SupersededBy != "" {
		t.Fatalf("draft in sending touched: %s (%q)", s.Status, s.SupersededBy)
	}
	if cur, _ := store.GetCurrentID(); cur != got.ID {
		t.Fatalf("current draft %q, want the replacement %s", cur, got.ID)
	}
}

func TestDraftAddPrintsWhatItSuperseded(t *testing.T) {
	store := newTestStore(t)
	useLanguage(t, store, "zh-Hans")
	a := addDraft(t, store, "Alice", aliceID, dmID)
	b, err := store.AddDraft(Draft{Topic: "t", Body: "second", Meta: DraftMeta{To: "Alice", Channel: dmID}})
	if err != nil {
		t.Fatal(err)
	}
	out, code := captureStdout(t, func() int {
		return runDraftCLI(store.root, []string{"add", "--to", "Alice", "--channel", dmID, "--topic", "merged", "--body", "x"})
	})
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if code != 0 || len(lines) != 2 || !strings.HasPrefix(lines[0], "📝 已加入待审核 · Alice · merged · id=") {
		t.Fatalf("exit %d, output %q", code, out)
	}
	if want := "↪ 已取代这个会话里较早的待审核草稿（移到「已跳过」）：" + a.ID + ", " + b.ID; lines[1] != want &&
		lines[1] != "↪ 已取代这个会话里较早的待审核草稿（移到「已跳过」）："+b.ID+", "+a.ID {
		t.Fatalf("superseded line %q, want %q", lines[1], want)
	}
}

func TestDraftAddKeepOthers(t *testing.T) {
	store := newTestStore(t)
	a := addDraft(t, store, "Alice", aliceID, dmID)
	out, code := captureStdout(t, func() int {
		return runDraftCLI(store.root, []string{"add", "--json", "--keep-others", "--to", "Alice", "--channel", dmID, "--body", "separate"})
	})
	var got struct {
		Superseded []string `json:"superseded"`
	}
	if code != 0 || json.Unmarshal([]byte(out), &got) != nil || got.Superseded == nil || len(got.Superseded) != 0 {
		t.Fatalf("exit %d, output %q", code, out)
	}
	if d := mustGet(t, store, a.ID); d.Status != "pending" || d.AutoSendCancelled {
		t.Fatalf("--keep-others changed the other draft: %s cancelled=%v", d.Status, d.AutoSendCancelled)
	}
	out, _ = captureStdout(t, func() int {
		return runDraftCLI(store.root, []string{"add", "--keep-others", "--to", "Alice", "--channel", dmID, "--body", "third"})
	})
	if strings.Contains(out, "↪") {
		t.Fatalf("nothing superseded, yet printed %q", out)
	}
}

// TestSkippedTabShowsSupersededNote: the row carries a muted note and the body says when the draft that replaced it
// was written.
func TestSkippedTabShowsSupersededNote(t *testing.T) {
	for _, size := range [][2]int{{80, 24}, {86, 54}} {
		w, h := size[0], size[1]
		for _, lang := range []string{"zh-Hans", "en"} {
			store := newTestStore(t)
			useLanguage(t, store, lang)
			_, err := store.AddDraft(Draft{Topic: "release", Question: "发布还按原计划吗？", Body: "按原计划。", Meta: DraftMeta{To: "Alice", Channel: dmID}})
			if err != nil {
				t.Fatal(err)
			}
			plain := addDraft(t, store, "Bob", bobID, channelID)
			if err := store.MarkSkipped(plain.ID); err != nil {
				t.Fatal(err)
			}
			repl, _, err := store.AddDraftSuperseding(Draft{Topic: "release", Body: "按原计划，灰度不变。", Meta: DraftMeta{To: "Alice", Channel: dmID}})
			if err != nil {
				t.Fatal(err)
			}
			m := press(sized(newModel(store, nil), w, h), "l", "l")
			view := screen(t, m, w, h)
			hhmm := repl.Meta.Created[11:16]
			note, body := T("badge.superseded"), T("body.superseded", hhmm)
			aliceRow, bobRow := lineWith(view, "Alice"), lineWith(view, "Bob")
			if !strings.Contains(aliceRow, note) || strings.Contains(bobRow, note) {
				t.Fatalf("%s %dx%d: rows %q / %q, want the note only on Alice's:\n%s", lang, w, h, aliceRow, bobRow, view)
			}
			if !strings.Contains(lineWith(view, "›"), "Alice") {
				view = screen(t, press(m, "j"), w, h)
			}
			if bodyOf(t, view)[0] != body {
				t.Fatalf("%s %dx%d: body should open with %q:\n%s", lang, w, h, body, view)
			}
			if lang == "zh-Hans" && (note != "已被新草稿取代" || body != "已被 "+hhmm+" 的新草稿取代") ||
				lang == "en" && body != "Replaced by the newer draft from "+hhmm {
				t.Fatalf("zh-Hans wording: %q / %q", note, body)
			}
			t.Logf("%s %dx%d:\n%s", lang, w, h, view)
		}
	}
}

// bodyOf is the body below its header row ("Reply 1/1 …"), trimmed, in any tab.
func bodyOf(t *testing.T, view string) []string {
	t.Helper()
	lines := strings.Split(view, "\n")
	for i, l := range lines {
		if strings.HasPrefix(strings.TrimSpace(l), T("body.reply")+" ") {
			var out []string
			for _, b := range lines[i+1:] {
				out = append(out, strings.TrimSpace(b))
			}
			return out
		}
	}
	t.Fatalf("no body header in:\n%s", view)
	return nil
}

// TestSupersededLineDatesOtherDays: a replacement from another day shows its date, as the listener times do; one
// that is gone shows its id.
func TestSupersededLineDatesOtherDays(t *testing.T) {
	d := Draft{Status: "skipped", SupersededBy: "20010102-3-x", supersededAt: "2001-01-02 18:55"}
	if got := supersededBodyLines(d, 80); !strings.Contains(got[0], "Replaced by the newer draft from 01-02 18:55") {
		t.Fatalf("other day: %q", got[0])
	}
	d.supersededAt = time.Now().Format("2006-01-02") + " 18:55"
	if got := supersededBodyLines(d, 80); !strings.Contains(got[0], "from 18:55") || strings.Contains(got[0], "-") {
		t.Fatalf("today: %q", got[0])
	}
	d.supersededAt = ""
	if got := supersededBodyLines(d, 80); !strings.Contains(got[0], "from 20010102-3-x") {
		t.Fatalf("gone: %q", got[0])
	}
}

// TestSupersedeConversationIdentity: a thread is one conversation everywhere; a top level only in a 1:1 DM.
func TestSupersedeConversationIdentity(t *testing.T) {
	const groupDM = "G0000000001"
	cases := []struct {
		name            string
		channel, thread string
		supersedes      bool
	}{
		{"DM top level", dmID, "", true},
		{"DM thread", dmID, "1.2", true},
		{"channel thread", channelID, "1.2", true},
		{"group DM thread", groupDM, "1.2", true},
		{"channel top level", channelID, "", false},
		{"group DM top level", groupDM, "", false},
	}
	for _, c := range cases {
		store := newTestStore(t)
		old, err := store.AddDraft(Draft{Body: "old", Meta: DraftMeta{To: "Alice", Channel: c.channel, ThreadTS: c.thread}})
		if err != nil {
			t.Fatal(err)
		}
		otherThread, err := store.AddDraft(Draft{Body: "other", Meta: DraftMeta{To: "Alice", Channel: c.channel, ThreadTS: "9.9"}})
		if err != nil {
			t.Fatal(err)
		}
		_, res, err := store.AddDraftSuperseding(Draft{Body: "new", Meta: DraftMeta{To: "Alice", Channel: c.channel, ThreadTS: c.thread}})
		if err != nil {
			t.Fatal(err)
		}
		if got := mustGet(t, store, old.ID).Status == "skipped"; got != c.supersedes || slices.Contains(res.Superseded, old.ID) != c.supersedes {
			t.Fatalf("%s: superseded=%v (%v), want %v", c.name, got, res.Superseded, c.supersedes)
		}
		if mustGet(t, store, otherThread.ID).Status != "pending" {
			t.Fatalf("%s: another thread was superseded", c.name)
		}
	}
}

// TestSupersedeKeepsAHeldReview: replacing a draft whose auto-send was held (a wake draft) never starts a countdown;
// replacing one that was counting down does.
func TestSupersedeKeepsAHeldReview(t *testing.T) {
	store := newTestStore(t)
	if _, err := store.AddAutosendRule("all", "", ""); err != nil {
		t.Fatal(err)
	}
	add := func(extra ...string) (Draft, int) {
		t.Helper()
		args := append([]string{"add", "--json", "--to", "Alice", "--to-user", aliceID, "--channel", channelID, "--thread-ts", "1.2", "--body", "hi"}, extra...)
		out, code := captureStdout(t, func() int { return runDraftCLI(store.root, args) })
		var d Draft
		if json.Unmarshal([]byte(out), &d) != nil {
			t.Fatalf("draft add: %d %q", code, out)
		}
		return d, code
	}
	wake, _ := add("--no-autosend")
	if wake.AutoSendAt != "" || !wake.AutoSendCancelled {
		t.Fatalf("wake draft counts down: %+v", wake)
	}
	next, code := add()
	if code != 0 || next.AutoSendAt != "" || !next.AutoSendCancelled || mustGet(t, store, next.ID).AutoSendAt != "" {
		t.Fatalf("the draft replacing a held one must stay held: %+v", next)
	}
	if mustGet(t, store, wake.ID).SupersededBy != next.ID {
		t.Fatal("the wake draft was not superseded")
	}

	free := addDraft(t, store, "Bob", bobID, dmID)
	if free.AutoSendAt == "" {
		t.Fatal("the plain draft should count down")
	}
	repl, _, err := store.AddDraftSuperseding(Draft{Body: "new", Meta: DraftMeta{To: "Bob", RecipientUser: bobID, Channel: dmID}})
	if err != nil || repl.AutoSendAt == "" || repl.AutoSendCancelled {
		t.Fatalf("replacing a counting-down draft should count down: %+v %v", repl, err)
	}
}

// TestSupersedeLeavesDraftsWithATask: a draft whose task is with the agent stays pending and draft add says so; once
// the task is stale it is superseded like any other.
func TestSupersedeLeavesDraftsWithATask(t *testing.T) {
	store := newTestStore(t)
	busy := addDraft(t, store, "Alice", aliceID, dmID)
	if _, err := store.AddTask(busy.ID, "fix it"); err != nil {
		t.Fatal(err)
	}
	out, code := captureStdout(t, func() int {
		return runDraftCLI(store.root, []string{"add", "--to", "Alice", "--channel", dmID, "--body", "new"})
	})
	if code != 0 || !strings.Contains(out, "⏳ Left in place, the agent is working on its task: "+busy.ID) || strings.Contains(out, "↪") {
		t.Fatalf("exit %d, output %q", code, out)
	}
	if d := mustGet(t, store, busy.ID); d.Status != "pending" || d.SupersededBy != "" {
		t.Fatalf("draft with a task superseded: %s", d.Status)
	}
	stale := time.Now().Add(-taskQuietFor - time.Minute).Format(timestampLayout)
	if _, err := store.db.Exec(`UPDATE tasks SET updated_at = ? WHERE draft_id = ?`, stale, busy.ID); err != nil {
		t.Fatal(err)
	}
	out, _ = captureStdout(t, func() int {
		return runDraftCLI(store.root, []string{"add", "--json", "--to", "Alice", "--channel", dmID, "--body", "newer"})
	})
	var got struct {
		Superseded  []string `json:"superseded"`
		KeptForTask []string `json:"kept_for_task"`
	}
	if json.Unmarshal([]byte(out), &got) != nil || !slices.Contains(got.Superseded, busy.ID) || got.KeptForTask == nil || len(got.KeptForTask) != 0 {
		t.Fatalf("stale task: %q", out)
	}
}

// TestEditOfSupersededDraftBecomesANewDraft: the console's edit of a draft that a newer one replaced meanwhile is
// saved as its own pending draft (held), next to the newer one.
func TestEditOfSupersededDraftBecomesANewDraft(t *testing.T) {
	store := newTestStore(t)
	useLanguage(t, store, "zh-Hans")
	if _, err := store.AddAutosendRule("all", "", ""); err != nil {
		t.Fatal(err)
	}
	d := addDraft(t, store, "Alice", aliceID, dmID)
	m := sized(newModel(store, nil), 80, 24)
	tmp, err := writeTempDraftMarkdown(d)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Remove(tmp) })
	raw, _ := os.ReadFile(tmp)
	if err := os.WriteFile(tmp, []byte(strings.Replace(string(raw), "reply to Alice", "my careful edit", 1)), 0o644); err != nil {
		t.Fatal(err)
	}
	repl, _, err := store.AddDraftSuperseding(Draft{Body: "agent's newer reply", Meta: DraftMeta{To: "Alice", RecipientUser: aliceID, Channel: dmID}})
	if err != nil {
		t.Fatal(err)
	}
	u, _ := m.Update(execFinishedMsg{action: "edit", draftID: d.ID, tempFile: tmp})
	view := screen(t, u.(model), 80, 24)
	if !strings.Contains(view, "原草稿已被新草稿取代，你的修改另存为一条新草稿") {
		t.Fatalf("status missing:\n%s", view)
	}
	pending, err := store.ListDrafts("pending")
	if err != nil {
		t.Fatal(err)
	}
	var saved *Draft
	for i, p := range pending {
		if p.Body == "my careful edit" {
			saved = &pending[i]
		}
	}
	if len(pending) != 2 || saved == nil || saved.AutoSendAt != "" || !saved.AutoSendCancelled ||
		saved.Meta.Channel != dmID || saved.Meta.RecipientUser != aliceID || mustGet(t, store, repl.ID).Status != "pending" {
		t.Fatalf("want the newer draft and the held edit pending, got %+v", pending)
	}
	if cur, _ := store.GetCurrentID(); cur != saved.ID {
		t.Fatalf("current %q, want the saved edit %s", cur, saved.ID)
	}
	if _, err := os.Stat(tmp); !os.IsNotExist(err) {
		t.Fatalf("temp file left behind after a successful save: %v", err)
	}
}
