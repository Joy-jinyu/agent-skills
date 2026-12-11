package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
)

func seedStore(t *testing.T) (*Store, []Draft) {
	t.Helper()
	store, err := openStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	var out []Draft
	for _, in := range []Draft{
		{Topic: "alice-api", Body: "API field notes", Meta: DraftMeta{To: "Alice", Channel: "D001"}},
		{Topic: "bob-ui", Body: "button style issue", Meta: DraftMeta{To: "Bob", Channel: "C900", ThreadTS: "1.2"}},
		{Topic: "alice-deploy", Body: "deploy progress", Meta: DraftMeta{To: "Alice", Channel: "D001"}},
	} {
		d, err := store.AddDraft(in)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, d)
	}
	return store, out
}

func press(m model, keys ...string) model {
	for _, k := range keys {
		var msg tea.KeyMsg
		switch k {
		case "esc":
			msg = tea.KeyMsg{Type: tea.KeyEsc}
		case "enter":
			msg = tea.KeyMsg{Type: tea.KeyEnter}
		default:
			msg = tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(k)}
		}
		u, _ := m.Update(msg)
		m = u.(model)
	}
	return m
}

func sized(m model, w, h int) model {
	u, _ := m.Update(tea.WindowSizeMsg{Width: w, Height: h})
	return u.(model)
}

func screen(t *testing.T, m model, w, h int) string {
	t.Helper()
	view := m.View()
	lines := strings.Split(view, "\n")
	if len(lines) != h {
		t.Fatalf("expected %d lines, got %d:\n%s", h, len(lines), ansi.Strip(view))
	}
	for i, l := range lines {
		if lw := ansi.StringWidth(l); lw > w {
			t.Fatalf("line %d exceeded width %d: %d", i+1, w, lw)
		}
	}
	return ansi.Strip(view)
}

func TestSearchFiltersKeepsOrdinalsAndCurrentDraft(t *testing.T) {
	store, ds := seedStore(t)
	m := sized(newModel(store, nil), 70, 30)

	m = press(m, "/", "but", "ton")
	view := screen(t, m, 70, 30)
	if !strings.Contains(view, "2  Bob") || strings.Contains(view, "Alice") {
		t.Fatalf("search should show only Bob with ordinal 2:\n%s", view)
	}
	if !strings.Contains(view, "/ button") || !strings.Contains(view, "1 found") {
		t.Fatalf("search input line missing:\n%s", view)
	}

	m = press(m, "enter")
	if cur, _ := store.GetCurrentID(); cur != ds[0].ID {
		t.Fatalf("typing a search must not change current draft, got %s", cur)
	}
	if view = screen(t, m, 70, 30); !strings.Contains(view, "› ● 2  Bob") {
		t.Fatalf("search should highlight the only match:\n%s", view)
	}

	m = press(m, "esc")
	if view = screen(t, m, 70, 30); !strings.Contains(view, "› ● 1  Alice") {
		t.Fatalf("esc should return highlight to stored current draft:\n%s", view)
	}

	m = press(m, "/", "but", "ton", "enter", "j")
	if cur, _ := store.GetCurrentID(); cur != ds[1].ID {
		t.Fatalf("explicit navigation during search should update current draft, got %s", cur)
	}

	m = press(m, "/", "nosuchword")
	view = screen(t, m, 70, 30)
	if !strings.Contains(view, "No pending drafts match") {
		t.Fatalf("empty search state missing:\n%s", view)
	}
	if cur, _ := store.GetCurrentID(); cur != ds[1].ID {
		t.Fatalf("empty search must not clear current draft, got %q", cur)
	}

	m = press(m, "esc")
	view = screen(t, m, 70, 30)
	for _, want := range []string{"1  Alice", "2  Bob", "3  Alice"} {
		if !strings.Contains(view, want) {
			t.Fatalf("esc should restore full list, missing %q:\n%s", want, view)
		}
	}
}

func TestGroupModesKeepOrdinalsAndPersist(t *testing.T) {
	store, ds := seedStore(t)
	m := sized(newModel(store, nil), 70, 40)

	m = press(m, "m") // by recipient
	view := screen(t, m, 70, 40)
	if !strings.Contains(view, "By recipient") || !strings.Contains(view, "Alice · 2") || !strings.Contains(view, "Bob · 1") {
		t.Fatalf("recipient grouping missing headers:\n%s", view)
	}
	if strings.Index(view, "3  Alice") > strings.Index(view, "2  Bob") {
		t.Fatalf("Alice's drafts should be grouped before Bob:\n%s", view)
	}

	m = press(m, "3")
	if cur, _ := store.GetCurrentID(); cur != ds[2].ID {
		t.Fatalf("digit 3 should select ordinal 3 regardless of grouping, got %s", cur)
	}

	m = press(m, "m") // by date
	if view = screen(t, m, 70, 40); !strings.Contains(view, "Today · 3") {
		t.Fatalf("date grouping missing Today header:\n%s", view)
	}
	m = press(m, "m") // by conversation
	mustHaveLine(t, screen(t, m, 70, 40), "kind grouping headers", "DM · 2", "Channel · 1")
	m = press(m, "m") // by channel
	if view = screen(t, m, 70, 40); !strings.Contains(view, "D001 · 2") || !strings.Contains(view, "C900 · 1") {
		t.Fatalf("channel grouping headers missing:\n%s", view)
	}

	reopened := sized(newModel(store, nil), 70, 40)
	if view = screen(t, reopened, 70, 40); !strings.Contains(view, "By channel") {
		t.Fatalf("group mode should persist across restarts:\n%s", view)
	}
}

func TestDateGroupingBuckets(t *testing.T) {
	now := time.Date(2026, 12, 10, 9, 0, 0, 0, time.Local)
	drafts := []Draft{
		{ID: "a", Meta: DraftMeta{Created: "2026-12-01 10:00"}},
		{ID: "b", Meta: DraftMeta{Created: "2026-12-09T17:45:00+08:00"}},
		{ID: "c", Meta: DraftMeta{Created: "2026-12-10 08:00"}},
	}
	items := buildView(drafts, "", groupDate, now)
	got := []string{}
	for _, it := range items {
		got = append(got, it.Group)
	}
	if strings.Join(got, ",") != "Earlier,Yesterday,Today" {
		t.Fatalf("unexpected date buckets: %v", got)
	}
}

func TestFullscreenLayouts(t *testing.T) {
	store, _ := seedStore(t)
	m := sized(newModel(store, nil), 60, 24)

	m = press(m, "z")
	view := screen(t, m, 60, 24)
	if !strings.Contains(view, "Full list") || strings.Contains(view, "Reply") {
		t.Fatalf("list fullscreen should hide body:\n%s", view)
	}
	for _, want := range []string{"1  Alice", "2  Bob", "3  Alice"} {
		if !strings.Contains(view, want) {
			t.Fatalf("list fullscreen should show all rows, missing %q:\n%s", want, view)
		}
	}

	m = press(m, "/", "nosuchword")
	if view = screen(t, m, 60, 24); !strings.Contains(view, "No pending drafts match") {
		t.Fatalf("empty list in fullscreen should keep full height:\n%s", view)
	}
	m = press(m, "esc")

	m = press(m, "z")
	view = screen(t, m, 60, 24)
	if !strings.Contains(view, "Full body") || !strings.Contains(view, "API field notes") || strings.Contains(view, "2  Bob") {
		t.Fatalf("body fullscreen should show body only:\n%s", view)
	}

	m = press(m, "v")
	view = screen(t, m, 60, 24)
	if strings.Contains(view, "Full ") || !strings.Contains(view, "Reply") || !strings.Contains(view, "1  Alice") {
		t.Fatalf("v should return to normal layout:\n%s", view)
	}
	m = press(m, "v")
	if view = screen(t, m, 60, 24); !strings.Contains(view, "Full body") {
		t.Fatalf("v should enter body fullscreen:\n%s", view)
	}
	m = press(m, "esc")
	if view = screen(t, m, 60, 24); strings.Contains(view, "Full ") {
		t.Fatalf("esc should leave fullscreen:\n%s", view)
	}
}

func TestThemeCyclesAndPersists(t *testing.T) {
	store, _ := seedStore(t)
	m := sized(newModel(store, nil), 60, 24)
	start := m.themeIdx
	for i := 1; i <= len(themes); i++ {
		m = press(m, "T")
		want := themes[(start+i)%len(themes)]
		if got, _ := store.GetState(stateTheme); got != want.Name {
			t.Fatalf("press %d: saved theme %q, want %q", i, got, want.Name)
		}
		if view := screen(t, m, 60, 24); !strings.Contains(view, "Theme: "+themeLabel(want)) {
			t.Fatalf("theme switch not reported:\n%s", view)
		}
	}
	m = press(m, "T")
	saved, _ := store.GetState(stateTheme)
	reopened := newModel(store, nil)
	if themes[reopened.themeIdx].Name != saved {
		t.Fatalf("reopened model should use saved theme %q", saved)
	}
	applyTheme(themes[0])
}

func TestNotifyToggleIntervalAndCLI(t *testing.T) {
	store, _ := seedStore(t)
	m := sized(newModel(store, nil), 70, 24)
	if view := screen(t, m, 70, 24); !strings.Contains(view, "Reminders 3 min") {
		t.Fatalf("default notify label missing:\n%s", view)
	}

	m = press(m, "N")
	if on, _, _ := store.NotifySettings(); on {
		t.Fatalf("N should turn notifications off")
	}
	if view := screen(t, m, 70, 24); !strings.Contains(view, "Reminders off") {
		t.Fatalf("off label missing:\n%s", view)
	}
	m = press(m, "N", "i")
	on, every, _ := store.NotifySettings()
	if !on || every != 300 {
		t.Fatalf("expected on/300s, got %v/%d", on, every)
	}

	if code := runNotifyCLI(store.root, []string{"interval", "10m"}); code != 0 {
		t.Fatalf("notify interval 10m exit %d", code)
	}
	if _, every, _ = store.NotifySettings(); every != 600 {
		t.Fatalf("expected 600s, got %d", every)
	}
	if code := runNotifyCLI(store.root, []string{"interval", "5"}); code == 0 {
		t.Fatalf("interval below minimum should fail")
	}
	if code := runNotifyCLI(store.root, []string{"off"}); code != 0 {
		t.Fatalf("notify off exit %d", code)
	}
	if on, _, _ = store.NotifySettings(); on {
		t.Fatalf("CLI off should disable notifications")
	}
}

func TestViewHeightExactAcrossSizesGroupsAndLayouts(t *testing.T) {
	store, err := openStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	for i := 0; i < 12; i++ {
		to := []string{"Alice", "Bob", "Carol", "Dave"}[i%4]
		ch := []string{"D001", "C002", "D003"}[i%3]
		if _, err := store.AddDraft(Draft{Topic: "t", Body: "body", Meta: DraftMeta{To: to, Channel: ch}}); err != nil {
			t.Fatal(err)
		}
	}
	base := newModel(store, nil)
	if lines := strings.Split(sized(base, 40, 9).View(), "\n"); len(lines) > 9 {
		t.Fatalf("h=9 must not overflow, got %d lines", len(lines))
	}
	for h := 10; h <= 30; h++ {
		for _, w := range []int{20, 40, 80} {
			for g := groupNone; g < groupModeCount; g++ {
				for _, l := range []layoutMode{layoutNormal, layoutListFull, layoutBodyFull} {
					m := base
					m.group = g
					m.layout = l
					m.rebuildView(false)
					m = sized(m, w, h)
					lines := strings.Split(m.View(), "\n")
					if len(lines) != h {
						t.Fatalf("w=%d h=%d group=%s layout=%d: got %d lines", w, h, g.name(), l, len(lines))
					}
					for _, ln := range lines {
						if ansi.StringWidth(ln) > w {
							t.Fatalf("w=%d h=%d group=%s layout=%d: line too wide", w, h, g.name(), l)
						}
					}
				}
			}
		}
	}
}

func TestNotifySettingsChangedElsewhereAreReflected(t *testing.T) {
	store, _ := seedStore(t)
	m := sized(newModel(store, nil), 70, 24)
	if err := store.SetNotifyEnabled(false); err != nil {
		t.Fatal(err)
	}
	u, _ := m.Update(tickMsg(time.Now()))
	m = u.(model)
	if view := screen(t, m, 70, 24); !strings.Contains(view, "Reminders off") {
		t.Fatalf("external off should show after refresh:\n%s", view)
	}
	if err := store.SetNotifyEnabled(true); err != nil {
		t.Fatal(err)
	}
	m = press(m, "N")
	if on, _, _ := store.NotifySettings(); on {
		t.Fatalf("N must toggle the latest stored value (on → off)")
	}
}

func fakeSlackctl(t *testing.T, script string) {
	t.Helper()
	t.Setenv("PATH", fakeSlackctlPath(t, script))
}

// fakeSlackctlPath writes a fake slackctl running script and returns a PATH value that finds it first.
func fakeSlackctlPath(t *testing.T, script string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "slackctl"), []byte("#!/bin/sh\n"+script), 0o755); err != nil {
		t.Fatal(err)
	}
	return dir + string(os.PathListSeparator) + os.Getenv("PATH")
}

func TestSendDraftIgnoresStderrWarnings(t *testing.T) {
	store, ds := seedStore(t)
	fakeSlackctl(t, `echo "warning: token expires soon" >&2
echo '{"ok":true,"ts":"1700000000.000100"}'
`)
	sent, err := store.SendDraft(ds[0].ID)
	if err != nil {
		t.Fatalf("send should succeed despite stderr warning: %v", err)
	}
	got, _ := store.GetDraft(ds[0].ID)
	if got.Status != "sent" || got.SentTS != "1700000000.000100" || sent.SentTS != got.SentTS {
		t.Fatalf("draft should be marked sent with ts, got status=%s ts=%s", got.Status, got.SentTS)
	}
}

func TestSendDraftFailureKeepsPending(t *testing.T) {
	store, ds := seedStore(t)
	// Slack answered ok:false, so the message was definitely not posted.
	fakeSlackctl(t, `echo '{"ok":false,"error":"channel_not_found"}'
exit 1
`)
	if _, err := store.SendDraft(ds[0].ID); err == nil || !strings.Contains(err.Error(), "channel_not_found") {
		t.Fatalf("expected failure mentioning the Slack error, got %v", err)
	}
	if got, _ := store.GetDraft(ds[0].ID); got.Status != "pending" {
		t.Fatalf("failed send must keep draft pending, got %s", got.Status)
	}
}

func TestShortTimeHandlesRFC3339(t *testing.T) {
	offset, _ := time.Parse(time.RFC3339, "2026-12-09T17:45:00+08:00")
	cases := map[string]string{
		// An explicit offset is shown in the viewer's zone, so the expected clock depends on TZ.
		"2026-12-09T17:45:00+08:00": offset.Local().Format("15:04"),
		"2026-12-09 23:49":          "23:49",
	}
	for in, want := range cases {
		if got := shortTime(Draft{Meta: DraftMeta{Created: in}}); got != want {
			t.Fatalf("shortTime(%q) = %q, want %q", in, got, want)
		}
	}
	utc := "2026-12-09T09:45:00Z"
	want, _ := time.Parse(time.RFC3339, utc)
	if got := shortTime(Draft{Meta: DraftMeta{Created: utc}}); got != want.Local().Format("15:04") {
		t.Fatalf("UTC time should show in local zone, got %q", got)
	}
	if got := shortTime(Draft{UpdatedAt: "2026-12-09 17:34:06"}); got != "17:34" {
		t.Fatalf("fallback to updated_at: got %q", got)
	}
}
