package main

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
)

const (
	sampleQuestion = "明天的发布还按原计划吗？日志在这里：\n" +
		"https://example.com/ci/pipelines/123456789/jobs/987654321/artifacts/browse/logs/release-candidate-build-output.txt\n" +
		"\n" +
		"另外 *灰度* 比例要不要调整一下？如果需要的话，我们这边可以在今晚十点之前准备好新的配置文件和回滚方案。"
	sampleReply = "按原计划，今晚八点发布。\n\n灰度保持 10%，不用调整。\n\n_:melting_face: Drafted by Claude_"
)

func draftJSON(t *testing.T, root, id string) Draft {
	t.Helper()
	out, code := captureStdout(t, func() int { return runDraftCLI(root, []string{"show", id, "--json"}) })
	var d Draft
	if code != 0 || json.Unmarshal([]byte(out), &d) != nil {
		t.Fatalf("draft show exit %d, output %q", code, out)
	}
	return d
}

func TestDraftQuestionRoundTripsThroughCLI(t *testing.T) {
	store := newTestStore(t)
	asked := "first line with `code` and <https://example.com|a link>\n\n  second line, indented\n"
	out, code := captureStdout(t, func() int {
		return runDraftCLI(store.root, []string{"add", "--to", "Alice", "--channel", dmID, "--topic", "q",
			"--question", asked, "--body", "the reply", "--json"})
	})
	var added Draft
	if code != 0 || json.Unmarshal([]byte(out), &added) != nil {
		t.Fatalf("draft add exit %d, output %q", code, out)
	}
	want := strings.TrimRight(asked, "\n")
	if got := draftJSON(t, store.root, added.ID).Question; got != want {
		t.Fatalf("question after add = %q, want %q", got, want)
	}

	if code := runDraftCLI(store.root, []string{"update", added.ID, "--body", "a new reply"}); code != 0 {
		t.Fatalf("update body exit %d", code)
	}
	if got := draftJSON(t, store.root, added.ID).Question; got != want {
		t.Fatalf("updating the body changed the question to %q", got)
	}

	if code := runDraftCLI(store.root, []string{"update", added.ID, "--question", "message one\nmessage two"}); code != 0 {
		t.Fatalf("update question exit %d", code)
	}
	d := draftJSON(t, store.root, added.ID)
	if d.Question != "message one\nmessage two" || d.Body != "a new reply" {
		t.Fatalf("after update: question %q, body %q", d.Question, d.Body)
	}

	out, code = captureStdout(t, func() int { return runDraftCLI(store.root, []string{"list", "--json"}) })
	if code != 0 || !strings.Contains(out, `"question":"message one\nmessage two"`) {
		t.Fatalf("draft list --json lacks the question: exit %d, %s", code, out)
	}

	plain := addDraft(t, store, "Bob", "", dmID)
	out, _ = captureStdout(t, func() int { return runDraftCLI(store.root, []string{"show", plain.ID, "--json"}) })
	if strings.Contains(out, `"question"`) {
		t.Fatalf("a draft without a question should omit the field: %s", out)
	}
}

func TestOldDatabaseGetsQuestionColumn(t *testing.T) {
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

	store, err := openStore(root)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if d := mustGet(t, store, "20260101-1-old"); d.Question != "" || d.Body != "old body" {
		t.Fatalf("old row: %+v", d)
	}
	if code := runDraftCLI(root, []string{"update", "20260101-1-old", "--question", "what changed?"}); code != 0 {
		t.Fatalf("update exit %d", code)
	}
	var stored string
	if err := store.db.QueryRow(`SELECT question FROM drafts WHERE id = '20260101-1-old'`).Scan(&stored); err != nil || stored != "what changed?" {
		t.Fatalf("stored question %q, err %v", stored, err)
	}
}

// bodyLines returns the trimmed lines below the body header (the row that starts with the reply label and ordinal).
func bodyLines(t *testing.T, view string) []string {
	t.Helper()
	lines := strings.Split(view, "\n")
	for i, l := range lines {
		if strings.HasPrefix(strings.TrimSpace(l), T("body.reply")+" 1/1") {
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

func indexOf(lines []string, want string) int {
	for i, l := range lines {
		if l == want {
			return i
		}
	}
	return -1
}

func TestConsoleQuotesQuestionAboveReply(t *testing.T) {
	store := newTestStore(t)
	useLanguage(t, store, "zh-Hans")
	if _, err := store.AddDraft(Draft{Topic: "release", Context: "not shown when there is a question",
		Question: "发布还按原计划吗？\n灰度要调整吗？", Body: "按原计划。\n\n灰度不变。", Meta: DraftMeta{To: "Alice", Channel: dmID}}); err != nil {
		t.Fatal(err)
	}
	body := bodyLines(t, screen(t, sized(newModel(store, nil), 86, 54), 86, 54))
	asked, q1, q2 := indexOf(body, "对方问"), indexOf(body, "▎ 发布还按原计划吗？"), indexOf(body, "▎ 灰度要调整吗？")
	reply, r1 := indexOf(body, "回复"), indexOf(body, "按原计划。")
	if asked != 0 || q1 != 1 || q2 != 2 || body[3] != "" || reply != 4 || r1 != 5 {
		t.Fatalf("want label, question, blank, reply label, reply; got %q", body[:8])
	}
	if strings.Contains(strings.Join(body, "\n"), "not shown") {
		t.Fatalf("context shown although the draft has a question:\n%s", strings.Join(body, "\n"))
	}
}

func TestConsoleFallsBackToContextThenReplyAlone(t *testing.T) {
	store := newTestStore(t)
	useLanguage(t, store, "en")
	d, err := store.AddDraft(Draft{Topic: "ctx", Context: "Alice asked in the stand-up thread.", Body: "Done today.",
		Meta: DraftMeta{To: "Alice", Channel: dmID}})
	if err != nil {
		t.Fatal(err)
	}
	body := bodyLines(t, screen(t, sized(newModel(store, nil), 86, 54), 86, 54))
	if body[0] != "Context" || body[1] != "▎ Alice asked in the stand-up thread." || body[3] != "Reply" || body[4] != "Done today." {
		t.Fatalf("context fallback: %q", body[:6])
	}
	if indexOf(body, "They asked") >= 0 {
		t.Fatalf("question label without a question: %q", body)
	}

	if err := store.MarkSkipped(d.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.AddDraft(Draft{Topic: "bare", Body: "Just the reply.", Meta: DraftMeta{To: "Bob", Channel: dmID}}); err != nil {
		t.Fatal(err)
	}
	body = bodyLines(t, screen(t, sized(newModel(store, nil), 86, 54), 86, 54))
	if body[0] != "Just the reply." {
		t.Fatalf("a draft with neither should show the reply alone, first body line %q", body[0])
	}
	for _, label := range []string{"Context", "They asked", "Reply"} {
		if indexOf(body, label) >= 0 {
			t.Fatalf("label %q shown for a bare draft: %q", label, body)
		}
	}
}

// TestQuestionFitsEveryLanguageAndSize renders a long, multi-line question with a URL and CJK text at both
// sizes the user works in: screen() checks rows and display width, and scrolling must reach the reply.
func TestQuestionFitsEveryLanguageAndSize(t *testing.T) {
	for _, size := range [][2]int{{80, 24}, {86, 54}} {
		w, h := size[0], size[1]
		for _, l := range languages {
			t.Run(fmt.Sprintf("%s-%dx%d", l.code, w, h), func(t *testing.T) {
				store := layoutStore(t)
				useLanguage(t, store, l.code)
				drafts, err := store.ListDrafts("pending")
				if err != nil {
					t.Fatal(err)
				}
				first := drafts[0]
				first.Question, first.Body = sampleQuestion, sampleReply
				if err := store.UpdateDraft(first); err != nil {
					t.Fatal(err)
				}
				m := sized(newModel(store, nil), w, h)
				view := screen(t, m, w, h)
				mustHaveLine(t, view, "question top", T("body.question"), "▎ 明天的发布还按原计划吗？日志在这里：")
				mustContain(t, view, "question top", "▎ https://example.com/ci/", "▎ 另外 *灰度* 比例要不要调整一下？")

				m = press(m, "G")
				view = screen(t, m, w, h)
				mustHaveLine(t, view, "scrolled to the reply", T("body.reply"), "灰度保持 10%，不用调整。")

				m = press(m, "z", "z")
				view = screen(t, m, w, h)
				mustContain(t, view, "full body", T("header.fullBody"))
			})
		}
	}
}

func TestNotifyCardShowsQuestionThenReply(t *testing.T) {
	store := newTestStore(t)
	useLanguage(t, store, "zh-Hans")
	d, err := store.AddDraft(Draft{Topic: "release-check", Question: "\n  发布还按原计划吗？\n第二行", Body: "\n按原计划。\n签名",
		Meta: DraftMeta{To: "Carol", Channel: dmID}})
	if err != nil {
		t.Fatal(err)
	}
	card := func(id string) notifyCard {
		out, code := captureStdout(t, func() int { return runNotifyCLI(store.root, []string{"card", "new", id, "Carol"}) })
		var c notifyCard
		if code != 0 || json.Unmarshal([]byte(out), &c) != nil {
			t.Fatalf("exit %d, output %q", code, out)
		}
		return c
	}
	if c := card(d.ID); c.Title != "Carol · 私聊" || c.Subtitle != "新草稿待审核" || c.Body != "问：发布还按原计划吗？\n答：按原计划。" {
		t.Fatalf("card = %+v", c)
	}

	useLanguage(t, store, "en")
	if c := card(d.ID); c.Body != "Q: 发布还按原计划吗？\nA: 按原计划。" {
		t.Fatalf("en card body = %q", c.Body)
	}

	long, err := store.AddDraft(Draft{Topic: "long", Question: strings.Repeat("问", 200), Body: strings.Repeat("答", 200),
		Meta: DraftMeta{To: "Carol", Channel: dmID}})
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(card(long.ID).Body, "\n")
	if len(lines) != 2 {
		t.Fatalf("want two body lines, got %q", lines)
	}
	for i, want := range []struct {
		prefix string
		runes  int
	}{{"Q: ", cardQuestionRunes}, {"A: ", cardAnswerRunes}} {
		text, ok := strings.CutPrefix(lines[i], want.prefix)
		r := []rune(text)
		if !ok || len(r) != want.runes || r[len(r)-1] != '…' {
			t.Fatalf("line %d = %q (%d runes)", i, lines[i], len(r))
		}
	}

	ctxOnly, err := store.AddDraft(Draft{Topic: "ctx", Context: "some context", Body: "Yes.", Meta: DraftMeta{To: "Carol", Channel: dmID}})
	if err != nil {
		t.Fatal(err)
	}
	if c := card(ctxOnly.ID); c.Body != "ctx\nYes." {
		t.Fatalf("without a question the body stays topic plus reply, got %q", c.Body)
	}
}

// TestQuestionWrapKeepsWordsAndFillsCJK: Latin words move whole to the next line, CJK text after a space fills the
// line instead of starting a new one, and a URL wider than the line is cut at the edge.
func TestQuestionWrapKeepsWordsAndFillsCJK(t *testing.T) {
	store := newTestStore(t)
	useLanguage(t, store, "en")
	q := "Hey, quick one: does the preview endpoint still return the fee breakdown, or did that move?\n" +
		"看这里 *灰度* 比例要不要调整一下？如果需要的话，我们这边可以在今晚十点之前准备好新的配置文件和回滚方案。\n" +
		"See https://example.com/docs/api/orders/preview#response-fields-and-deprecations-for-the-next-release"
	if _, err := store.AddDraft(Draft{Topic: "wrap", Question: q, Body: "ok", Meta: DraftMeta{To: "Dana", Channel: dmID}}); err != nil {
		t.Fatal(err)
	}
	body := bodyLines(t, screen(t, sized(newModel(store, nil), 80, 24), 80, 24))
	want := []string{
		"They asked",
		"▎ Hey, quick one: does the preview endpoint still return the fee breakdown, or",
		"▎ did that move?",
		"▎ 看这里 *灰度* 比例要不要调整一下？如果需要的话，我们这边可以在今晚十点之前准",
		"▎ 备好新的配置文件和回滚方案。",
		"▎ See https://example.com/docs/api/orders/preview#response-fields-and-deprecat",
	}
	for i, w := range want {
		if body[i] != w {
			t.Fatalf("line %d = %q, want %q\n%s", i, body[i], w, strings.Join(body, "\n"))
		}
	}
}

// TestIndentedQuestionLineKeepsAllText: an indented line whose next piece fits the width alone but not after the
// indentation must wrap or drop the indentation, never run past the edge and lose its tail.
func TestIndentedQuestionLineKeepsAllText(t *testing.T) {
	store := newTestStore(t)
	useLanguage(t, store, "en")
	tail := strings.Repeat("y", 70) + "Z"
	if _, err := store.AddDraft(Draft{Topic: "indent", Question: "see:\n" + strings.Repeat(" ", 20) + tail, Body: "ok",
		Meta: DraftMeta{To: "Dana", Channel: dmID}}); err != nil {
		t.Fatal(err)
	}
	body := bodyLines(t, screen(t, sized(newModel(store, nil), 80, 24), 80, 24))
	if !strings.Contains(strings.Join(body, "\n"), tail) {
		t.Fatalf("indented question line lost text:\n%s", strings.Join(body, "\n"))
	}
}
