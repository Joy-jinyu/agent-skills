package main

import (
	"fmt"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
)

// Row indexes on the Settings page; rule rows start at rowFirstRule.
const (
	rowLanguage = iota
	rowTheme
	rowGrouping
	rowReminders
	rowInterval
	rowAutosend
	rowDelay
	rowFirstRule
)

// onRow opens the page and moves the cursor down to row i.
func onRow(m model, i int) model {
	m = press(m, ",")
	for ; i > 0; i-- {
		m = press(m, "j")
	}
	return m
}

func lineWith(view, needle string) string {
	for _, l := range strings.Split(view, "\n") {
		if strings.Contains(l, needle) {
			return l
		}
	}
	return ""
}

func TestSettingsOpensAndCloses(t *testing.T) {
	store, _ := seedStore(t)
	m := sized(newModel(store, nil), 80, 24)
	mustContain(t, screen(t, m, 80, 24), "main footer", ", settings")

	m = press(m, ",")
	view := screen(t, m, 80, 24)
	mustContain(t, view, "open", "Settings", "General", "Language", "Reminders", "Auto-send", "Delay", ", / esc back")
	if strings.Contains(view, "alice-api") || strings.Contains(view, "API field notes") {
		t.Fatalf("settings should cover the draft list:\n%s", view)
	}

	m = press(m, ",")
	if view = screen(t, m, 80, 24); strings.Contains(view, "General") || !strings.Contains(view, "1  Alice") {
		t.Fatalf(", should close settings:\n%s", view)
	}
	m = press(m, ",", "esc")
	if view = screen(t, m, 80, 24); strings.Contains(view, "General") {
		t.Fatalf("esc should close settings:\n%s", view)
	}

	m = press(m, ",")
	for _, k := range []string{"q", "ctrl+c"} {
		var msg tea.KeyMsg
		if k == "ctrl+c" {
			msg = tea.KeyMsg{Type: tea.KeyCtrlC}
		} else {
			msg = tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(k)}
		}
		_, cmd := m.Update(msg)
		if cmd == nil {
			t.Fatalf("%s on settings should quit", k)
		}
		if _, ok := cmd().(tea.QuitMsg); !ok {
			t.Fatalf("%s on settings should quit", k)
		}
	}

	view = screen(t, press(m, "esc", "?"), 80, 24)
	mustContain(t, view, "help", ", Settings: see and turn off everything", "autosend add all")
}

func TestSettingsChangesPersistToTheStore(t *testing.T) {
	store, _ := seedStore(t)
	t.Cleanup(func() { setCurrentLanguage("en") })
	m := sized(newModel(store, nil), 80, 24)

	m = onRow(m, rowLanguage)
	for _, step := range []struct{ key, want string }{{"enter", "zh-Hans"}, {"h", "en"}, {"h", "ko"}, {"l", "en"}, {" ", "zh-Hans"}, {"h", "en"}} {
		m = press(m, step.key)
		if got, _ := store.Language(); got != step.want {
			t.Fatalf("language after %q: got %s, want %s", step.key, got, step.want)
		}
	}

	m = press(m, "j")
	before := m.themeIdx
	m = press(m, "enter")
	if got, _ := store.GetState(stateTheme); got != themes[(before+1)%len(themes)].Name {
		t.Fatalf("theme should step forward and persist, got %q", got)
	}
	m = press(m, "h")
	if got, _ := store.GetState(stateTheme); got != themes[before].Name {
		t.Fatalf("h should step the theme back, got %q", got)
	}

	m = press(m, "j", "enter")
	if got, _ := store.GetState(stateGroupMode); got != "recipient" {
		t.Fatalf("grouping should persist, got %q", got)
	}
	m = press(m, "h")
	if got, _ := store.GetState(stateGroupMode); got != "none" {
		t.Fatalf("h should step grouping back, got %q", got)
	}

	m = press(m, "j", "enter")
	if on, _, _ := store.NotifySettings(); on {
		t.Fatal("enter on Reminders should turn them off in the store")
	}
	if !strings.Contains(lineWith(screen(t, m, 80, 24), "› On/Off"), "Off") {
		t.Fatalf("Reminders row should read Off:\n%s", screen(t, m, 80, 24))
	}
	m = press(m, " ")
	if on, _, _ := store.NotifySettings(); !on {
		t.Fatal("space on Reminders should turn them back on")
	}

	m = press(m, "j")
	for _, step := range []struct {
		key  string
		want int
	}{{"l", 300}, {"h", 180}, {"h", 60}} {
		m = press(m, step.key)
		if _, every, _ := store.NotifySettings(); every != step.want {
			t.Fatalf("interval after %q: got %d, want %d", step.key, every, step.want)
		}
	}

	m = press(m, "j", "j")
	for _, step := range []struct {
		key  string
		want int
	}{{"enter", 120}, {"h", 60}, {"h", 30}, {"h", 10}, {"h", 600}} {
		m = press(m, step.key)
		if cfg, _ := store.AutosendConfig(); cfg.delay != step.want {
			t.Fatalf("delay after %q: got %d, want %d", step.key, cfg.delay, step.want)
		}
	}
	if !strings.Contains(lineWith(screen(t, m, 80, 24), "› Delay"), "10 min") {
		t.Fatalf("Delay row should show the new value:\n%s", screen(t, m, 80, 24))
	}
}

func TestSettingsAutosendSwitchReportsCountdowns(t *testing.T) {
	store := newTestStore(t)
	if _, err := store.AddAutosendRule("user", aliceID, "Alice"); err != nil {
		t.Fatal(err)
	}
	d := addDraft(t, store, "Alice", aliceID, channelID)
	m := onRow(sized(newModel(store, nil), 80, 24), rowAutosend)

	m = press(m, "enter")
	if cfg, _ := store.AutosendConfig(); cfg.enabled {
		t.Fatal("enter on Auto-send should turn it off in the store")
	}
	if mustGet(t, store, d.ID).AutoSendAt != "" {
		t.Fatal("turning auto-send off should clear the countdown")
	}
	view := screen(t, m, 80, 24)
	mustContain(t, view, "off", "✓ Auto-send off · 1 countdown cleared")

	m = press(m, "enter")
	mustContain(t, screen(t, m, 80, 24), "on", "✓ Auto-send on · 1 pending draft will send in 60s")
}

func TestSettingsRemoveRuleNeedsConfirmation(t *testing.T) {
	store := newTestStore(t)
	if _, err := store.AddAutosendRule("user", aliceID, "Alice"); err != nil {
		t.Fatal(err)
	}
	addDraft(t, store, "Alice", aliceID, channelID)
	m := onRow(sized(newModel(store, nil), 80, 24), rowFirstRule)

	for _, ask := range []string{"enter", "d", "x"} {
		m = press(m, ask)
		mustContain(t, screen(t, m, 80, 24), ask+" asks", "Remove auto-send rule for Alice? y/n", "y remove · n keep")
		m = press(m, "n")
		if cfg, _ := store.AutosendConfig(); len(cfg.rules) != 1 {
			t.Fatalf("n after %s must keep the rule, got %+v", ask, cfg.rules)
		}
		mustContain(t, screen(t, m, 80, 24), "kept", "Kept auto-send rule for Alice")
	}

	m = press(m, "d", "y")
	if cfg, _ := store.AutosendConfig(); len(cfg.rules) != 0 {
		t.Fatalf("y must remove the rule, got %+v", cfg.rules)
	}
	view := screen(t, m, 80, 24)
	mustContain(t, view, "removed", "✓ Auto-send off for Alice · 1 countdown cleared", "No rules · press a / A on a draft, or autopilot.sh autosend add all")
	if !strings.Contains(lineWith(view, "›"), "@autopilot") {
		t.Fatalf("cursor should stay in place, on the next row (the first wake word):\n%s", view)
	}
}

func TestSettingsRuleRowsNameKindTargetAndLabel(t *testing.T) {
	store := newTestStore(t)
	for _, r := range []AutosendRule{
		{Kind: "user", Target: aliceID, Label: "Alice"},
		{Kind: "user", Target: bobID},
		{Kind: "channel", Target: channelID, Label: "Bob"},
		{Kind: "channel", Target: dmID},
	} {
		if _, err := store.AddAutosendRule(r.Kind, r.Target, r.Label); err != nil {
			t.Fatal(err)
		}
	}
	addDraft(t, store, "Alice", aliceID, "C0000000099")
	addDraft(t, store, "Alice", aliceID, "C0000000099")
	addDraft(t, store, "Carol", "", channelID)
	m := press(sized(newModel(store, nil), 80, 30), ",")

	view := screen(t, m, 80, 30)
	for want, count := range map[string]string{
		"Person Alice (" + aliceID + ")":                     "2 counting down",
		"Person " + bobID:                                    "",
		"Channel " + channelID + " (added from Bob's draft)": "1 counting down",
		"Channel " + dmID:                                    "",
	} {
		line := lineWith(view, want)
		if line == "" || (count != "" && !strings.Contains(line, count)) || (count == "" && strings.Contains(line, "counting")) {
			t.Fatalf("rule row %q should read %q:\n%s", want, count, view)
		}
	}

	if _, err := store.AddAutosendRule("all", "", ""); err != nil {
		t.Fatal(err)
	}
	u, _ := m.Update(tickMsg(time.Now()))
	m = u.(model)
	if line := lineWith(screen(t, m, 80, 30), "All drafts"); !strings.Contains(line, "3 counting down") {
		t.Fatalf("a rule added elsewhere should appear on the next tick with its count:\n%s", screen(t, m, 80, 30))
	}
}

func TestSettingsReloadPicksUpOtherChanges(t *testing.T) {
	store := newTestStore(t)
	m := press(sized(newModel(store, nil), 80, 24), ",")
	mustContain(t, screen(t, m, 80, 24), "empty", "No rules")

	if _, err := store.AddAutosendRule("user", aliceID, "Alice"); err != nil {
		t.Fatal(err)
	}
	if err := store.SetNotifyEnabled(false); err != nil {
		t.Fatal(err)
	}
	if err := store.SetState(stateGroupMode, "date"); err != nil {
		t.Fatal(err)
	}
	u, _ := m.Update(tickMsg(time.Now()))
	m = u.(model)
	view := screen(t, m, 80, 24)
	mustContain(t, view, "reloaded", "Person Alice ("+aliceID+")", "By date")
	if strings.Contains(view, "No rules") || !strings.Contains(lineWith(view, "   On/Off "), "Off") {
		t.Fatalf("reload should show the changes made elsewhere:\n%s", view)
	}
}

// TestSettingsFits80x24 renders the page in every language with no rules and with 12, walking the cursor over every
// row: each row must be visible with the cursor on it, and nothing the user needs may be cut.
func TestSettingsFits80x24(t *testing.T) {
	const w, h = 80, 24
	for _, l := range languages {
		for _, n := range []int{0, 12} {
			t.Run(fmt.Sprintf("%s/%d rules", l.code, n), func(t *testing.T) {
				store := newTestStore(t)
				for i := 1; i <= n; i++ {
					if _, err := store.AddAutosendRule("user", fmt.Sprintf("U%010d", i), fmt.Sprintf("Member %d", i)); err != nil {
						t.Fatal(err)
					}
				}
				useLanguage(t, store, l.code)
				m := press(sized(newModel(store, nil), w, h), ",")

				view := screen(t, m, w, h)
				mustContain(t, view, "top", T("settings.title"), T("settings.general"), T("settings.language"), l.name)
				if n == 0 {
					mustContain(t, view, "no rules", T("settings.reminders"), T("settings.autosend"), T("settings.delay"), T("settings.noRules"))
				}
				mustContain(t, view, "footer", T("key.change"), T("key.step"), T("key.back"), T("key.quit"))
				rows := m.settingRows()
				for i, row := range rows {
					label, value := m.settingLabelValue(row)
					cur := lineWith(view, "›")
					if !strings.Contains(cur, label) || !strings.Contains(cur, value) {
						t.Fatalf("row %d: cursor line %q should hold %q and %q:\n%s", i, cur, label, value, view)
					}
					if i < len(rows)-1 {
						m = press(m, "j")
						view = screen(t, m, w, h)
					}
				}
				if n > 0 {
					m = press(onRow(press(m, ","), rowFirstRule+n-1), "d")
					mustContain(t, screen(t, m, w, h), "confirm", T("settings.confirmRemove", fmt.Sprintf("Member %d", n)))
				}
			})
		}
	}
}

func TestSettingsRuleLabelShowsTheIDOnce(t *testing.T) {
	r := AutosendRule{Kind: "user", Target: aliceID, Label: "Alice (" + aliceID + ")"}
	if got := settingsRuleLabel(r); strings.Count(got, aliceID) != 1 {
		t.Fatalf("label that already has the ID should show it once, got %q", got)
	}
	if got := settingsRuleLabel(AutosendRule{Kind: "user", Target: aliceID, Label: "Alice"}); !strings.Contains(got, "Alice") || !strings.Contains(got, aliceID) {
		t.Fatalf("plain label should show name and ID, got %q", got)
	}
}
