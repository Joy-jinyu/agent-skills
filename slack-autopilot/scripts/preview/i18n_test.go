package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"
)

// useLanguage saves code in the store (the console re-reads it on every reload) and makes it current.
func useLanguage(t *testing.T, store *Store, code string) {
	t.Helper()
	if err := store.SetLanguage(code); err != nil {
		t.Fatal(err)
	}
	setCurrentLanguage(code)
	t.Cleanup(func() { setCurrentLanguage("en") })
}

var reVerb = regexp.MustCompile(`%[-+# 0]*[0-9]*(?:\.[0-9]+)?[a-zA-Z%]`)

func formatVerbs(s string) []string {
	var out []string
	for _, v := range reVerb.FindAllString(s, -1) {
		if v != "%%" {
			out = append(out, v)
		}
	}
	return out
}

func TestCatalogsMatchEnglish(t *testing.T) {
	en := languages[0].catalog
	for _, l := range languages[1:] {
		for key, format := range en {
			got, ok := l.catalog[key]
			if !ok {
				t.Errorf("%s: missing %q", l.code, key)
				continue
			}
			if want, have := formatVerbs(format), formatVerbs(got); strings.Join(want, " ") != strings.Join(have, " ") {
				t.Errorf("%s %q: verbs %v, English has %v", l.code, key, have, want)
			}
		}
		for key := range l.catalog {
			if _, ok := en[key]; !ok {
				t.Errorf("%s: %q is not in the English catalog", l.code, key)
			}
		}
	}
}

// TestSourceKeysExist checks every key the code looks up, literal or built from a fixed list, is in the catalog.
func TestSourceKeysExist(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	reKey := regexp.MustCompile(`\bT\("([^"]+)"\s*[,)]`)
	var keys []string
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range reKey.FindAllStringSubmatch(string(src), -1) {
			keys = append(keys, m[1])
		}
	}
	if len(keys) < 100 {
		t.Fatalf("found only %d literal keys; the scan is broken", len(keys))
	}
	for _, b := range []boxKind{boxPending, boxSent, boxSkipped} {
		keys = append(keys, "box."+b.statusStr(), "list.empty."+b.statusStr(), "list.noMatch."+b.statusStr())
	}
	for _, n := range groupModeNames {
		keys = append(keys, "group."+n)
	}
	for _, p := range themes {
		keys = append(keys, "theme."+p.Name)
	}
	for _, k := range nagKinds {
		keys = append(keys, "nag."+k)
	}
	for _, k := range nagKinds[1:] {
		keys = append(keys, "card."+k)
	}
	for _, k := range keys {
		if _, ok := languages[0].catalog[k]; !ok {
			t.Errorf("key %q is used but not in the English catalog", k)
		}
	}
}

func TestTFallsBackToEnglish(t *testing.T) {
	setCurrentLanguage("ja")
	t.Cleanup(func() { setCurrentLanguage("en") })
	delete(catalogJa, "key.quit")
	t.Cleanup(func() { catalogJa["key.quit"] = "終了" })
	if got := T("key.quit"); got != "quit" {
		t.Fatalf("missing entry should fall back to English, got %q", got)
	}
	if got := T("key.help"); got != "ヘルプ" {
		t.Fatalf("got %q", got)
	}
}

// layoutStore holds a countdown row (Bob, person rule), a stuck sending row (Carol) and a thread draft.
func layoutStore(t *testing.T) *Store {
	t.Helper()
	store := newTestStore(t)
	if _, err := store.AddAutosendRule("user", bobID, "Bob"); err != nil {
		t.Fatal(err)
	}
	addDraft(t, store, "Bob", bobID, dmID)
	carol := addDraft(t, store, "Carol", "", channelID)
	if tok, err := store.claimForSend(carol.ID, "", ""); err != nil || tok == "" {
		t.Fatalf("claim: %q %v", tok, err)
	}
	ageClaim(t, store, carol.ID, 10*time.Minute)
	if _, err := store.AddDraft(Draft{Topic: "release-check", Body: "Line one\n\nLine two", Meta: DraftMeta{To: "Dave", Channel: channelID, ThreadTS: "1.2"}}); err != nil {
		t.Fatal(err)
	}
	return store
}

// mustHaveLine checks whole lines (trimmed), for group headers like "DM · 1" that a row's time ("· 18:53") would
// otherwise also match.
func mustHaveLine(t *testing.T, view, label string, wants ...string) {
	t.Helper()
	lines := map[string]bool{}
	for _, l := range strings.Split(view, "\n") {
		lines[strings.TrimSpace(l)] = true
	}
	for _, w := range wants {
		if !lines[w] {
			t.Fatalf("%s: no line %q:\n%s", label, w, view)
		}
	}
}

func mustContain(t *testing.T, view, label string, wants ...string) {
	t.Helper()
	for _, w := range wants {
		if !strings.Contains(view, w) {
			t.Fatalf("%s: missing %q (cut or wrapped?):\n%s", label, w, view)
		}
	}
}

// TestEveryLanguageFits80x24 renders each screen at 80x24 in every language: screen() checks the row count and the
// display width, and the checks below make sure nothing the user needs was cut off to get there.
func TestEveryLanguageFits80x24(t *testing.T) {
	const w, h = 80, 24
	for _, l := range languages {
		t.Run(l.code, func(t *testing.T) {
			store := layoutStore(t)
			useLanguage(t, store, l.code)
			m := sized(newModel(store, nil), w, h)

			view := screen(t, m, w, h)
			header := strings.SplitN(view, "\n", 2)[0]
			mustContain(t, header, "header", T("header.title"), T("header.live"), m.notifyLabel(), m.autosendLabel())
			mustContain(t, view, "main", T("box.pending")+" 3", T("box.sent")+" 0", T("box.skipped")+" 0",
				"⏱ ", "⚠ "+T("badge.stuck"), T("body.reply"), T("body.autoSendIn", ""), T("key.help"))

			m = press(m, "?")
			view = screen(t, m, w, h)
			left, right := helpGroups()
			for _, g := range append(left, right...) {
				mustContain(t, view, "help", g.title)
				for _, e := range g.entries {
					mustContain(t, view, "help", e.desc)
				}
			}
			mustContain(t, view, "help", T("help.title"), T("help.note"), T("key.back"))
			m = press(m, "esc")

			m = press(m, "m")
			mustContain(t, screen(t, m, w, h), "grouped", m.group.label(), "Bob · 1")
			m = press(m, "m", "m")
			mustHaveLine(t, screen(t, m, w, h), "by kind", T("kind.dm")+" · 1", T("kind.channel")+" · 2")
			m = press(m, "m", "m", "z")
			mustContain(t, screen(t, m, w, h), "full list", T("header.fullList"))
			m = press(m, "z")
			mustContain(t, screen(t, m, w, h), "full body", T("header.fullBody"))
			m = press(m, "z")

			m = press(m, "l")
			mustContain(t, screen(t, m, w, h), "sent tab", T("header.history"), T("list.empty.sent"), T("list.backToPendingHint"))
			m = press(m, "l", "l", "/", "zzz")
			mustContain(t, screen(t, m, w, h), "no match", T("list.noMatch.pending", "zzz"), T("footer.searching", "zzz", 0))
			m = press(m, "esc")

			m = press(m, "N")
			mustContain(t, screen(t, m, w, h), "reminders off", T("status.remindersOff"), T("header.remindersOff"))

			m = press(m, "s")
			mustContain(t, screen(t, m, w, h), "confirm", T("confirm.title"), T("confirm.sendTo", "Bob"), T("confirm.otherKey"))
		})
	}
}

func TestLanguageKeyCyclesAndPersists(t *testing.T) {
	store, _ := seedStore(t)
	t.Cleanup(func() { setCurrentLanguage("en") })
	m := sized(newModel(store, nil), 80, 24)
	for i := 1; i <= len(languages); i++ {
		m = press(m, "L")
		want := languages[i%len(languages)]
		if got, _ := store.Language(); got != want.code {
			t.Fatalf("press %d: saved %q, want %q", i, got, want.code)
		}
		mustContain(t, screen(t, m, 80, 24), "flash", "✓ "+T("status.language", want.name), T("header.title"))
	}
	if currentLanguage().code != "en" {
		t.Fatalf("five presses should come back to English, got %s", currentLanguage().code)
	}

	// Another process changes the language: the console follows on its next reload.
	if err := store.SetLanguage("ko"); err != nil {
		t.Fatal(err)
	}
	m = press(m, "r")
	mustContain(t, screen(t, m, 80, 24), "reload", "검토 대기 3")
}

func TestLangCLI(t *testing.T) {
	store := newTestStore(t)
	t.Cleanup(func() { setCurrentLanguage("en") })

	out, code := captureStdout(t, func() int { return runLangCLI(store.root, nil) })
	if code != 0 || !strings.Contains(out, "Language: English (en)") || !strings.Contains(out, "zh-Hant 繁體中文") {
		t.Fatalf("default should be English with the choices listed (code %d):\n%s", code, out)
	}
	if code := runLangCLI(store.root, []string{"fr"}); code != 2 {
		t.Fatalf("unknown code should fail fast with 2, got %d", code)
	}
	if got, _ := store.Language(); got != "en" {
		t.Fatalf("a rejected code must not be saved, got %q", got)
	}

	out, code = captureStdout(t, func() int { return runLangCLI(store.root, []string{"zh-Hans"}) })
	if code != 0 || !strings.Contains(out, "语言：简体中文（zh-Hans）") {
		t.Fatalf("set should answer in the new language (code %d):\n%s", code, out)
	}
	out, _ = captureStdout(t, func() int { return runLangCLI(store.root, []string{"--json"}) })
	var got struct {
		Language string   `json:"language"`
		Choices  []string `json:"choices"`
	}
	if err := json.Unmarshal([]byte(out), &got); err != nil || got.Language != "zh-Hans" || len(got.Choices) != len(languages) {
		t.Fatalf("json: %+v %v\n%s", got, err, out)
	}

	setCurrentLanguage("en")
	out, _ = captureStdout(t, func() int {
		return cmdDraftAdd(store.root, []string{"--to", "Bob", "--channel", dmID, "--topic", "t", "--body", "hi"})
	})
	if !strings.Contains(out, "📝 已加入待审核 · Bob · t · id=") {
		t.Fatalf("draft add should print in the saved language:\n%s", out)
	}
	out, _ = captureStdout(t, func() int { return runNotifyCLI(store.root, nil) })
	if !strings.Contains(out, "提醒：开 · 每 3 分钟") {
		t.Fatalf("notify status should print in the saved language:\n%s", out)
	}
}

func TestJSONStaysLanguageNeutral(t *testing.T) {
	store := newTestStore(t)
	t.Cleanup(func() { setCurrentLanguage("en") })
	if _, err := store.AddAutosendRule("channel", channelID, "general"); err != nil {
		t.Fatal(err)
	}
	addDraft(t, store, "Bob", "", channelID)
	jsonOut := func() string {
		out, _ := captureStdout(t, func() int { return runAutosendCLI(store.root, []string{"status", "--json"}) })
		return regexp.MustCompile(`"seconds_left":\d+`).ReplaceAllString(out, "")
	}
	english := jsonOut()
	if !strings.Contains(english, `"rule":"channel `+channelID+`"`) {
		t.Fatalf("unexpected JSON:\n%s", english)
	}
	for _, l := range languages[1:] {
		if err := store.SetLanguage(l.code); err != nil {
			t.Fatal(err)
		}
		if got := jsonOut(); got != english {
			t.Fatalf("%s: JSON changed with the language:\n%s\nvs\n%s", l.code, got, english)
		}
	}
	human, _ := captureStdout(t, func() int { return runAutosendCLI(store.root, nil) })
	if !strings.Contains(human, "자동 전송: 켬") || !strings.Contains(human, "채널 "+channelID) {
		t.Fatalf("human output should follow the saved language (ko):\n%s", human)
	}
}

func TestNotifyMessage(t *testing.T) {
	store := newTestStore(t)
	t.Cleanup(func() { setCurrentLanguage("en") })
	msg := func(args ...string) (string, int) {
		return captureStdout(t, func() int { return runNotifyCLI(store.root, append([]string{"message"}, args...)) })
	}
	if out, _ := msg("sent", "d1", "Bob"); out != "Auto-sent Slack draft: d1 (Bob)\n" {
		t.Fatalf("got %q", out)
	}
	if err := store.SetLanguage("ja"); err != nil {
		t.Fatal(err)
	}
	cases := map[string]string{
		"title":         "Slack 下書きコンソール",
		"new":           "確認待ちの Slack 下書きがあります: d1（-rm -rf \"x\"）",
		"stuck":         "Slack を確認してください: d1（-rm -rf \"x\"）の送信が止まっています",
		"skipped-stale": "自動送信は期限切れです: d1（-rm -rf \"x\"）— 確認してください",
	}
	for kind, want := range cases {
		args := []string{kind, "d1", `-rm -rf "x"`}
		if kind == "title" {
			args = args[:1]
		}
		if out, code := msg(args...); code != 0 || out != want+"\n" {
			t.Fatalf("%s: got %q (code %d)", kind, out, code)
		}
	}
	if out, _ := msg("waiting", "d1", ""); !strings.Contains(out, "d1（）") {
		t.Fatalf("empty recipient (last TSV field) still renders: %q", out)
	}
	for _, bad := range [][]string{{}, {"bogus", "d1"}, {"sent"}, {"sent", "a", "b", "c"}} {
		if _, code := msg(bad...); code != 2 {
			t.Fatalf("%v should be a usage error, got %d", bad, code)
		}
	}
}

// TestHelpEntriesFitTheirColumn is the per-entry form of the help check: a long translation would be cut with "…".
func TestHelpEntriesFitTheirColumn(t *testing.T) {
	t.Cleanup(func() { setCurrentLanguage("en") })
	leftW := (innerWidth(80) - 3) / 2
	rightW := innerWidth(80) - 3 - leftW
	for _, l := range languages {
		setCurrentLanguage(l.code)
		left, right := helpGroups()
		for _, col := range []struct {
			groups []shortcutGroup
			width  int
		}{{left, leftW}, {right, rightW}} {
			for _, g := range col.groups {
				if ansi.StringWidth(g.title) > col.width {
					t.Errorf("%s: help title %q is wider than %d", l.code, g.title, col.width)
				}
				for _, e := range g.entries {
					if 10+ansi.StringWidth(e.desc) > col.width {
						t.Errorf("%s: help entry %q is wider than %d", l.code, e.desc, col.width-10)
					}
				}
			}
		}
	}
}
