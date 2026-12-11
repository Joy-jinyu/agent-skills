package main

import (
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
)

// autosendDelayPresets are the auto-send delays (seconds) cycled on the Settings page; all at least minAutosendDelay.
var autosendDelayPresets = []int{10, 30, 60, 120, 300, 600}

// settingsPage is the full-screen page opened with ",": every switch and auto-send rule in one list.
type settingsPage struct {
	open        bool
	cursor      int
	confirming  bool // waiting for y before removing confirmRule
	confirmRule AutosendRule
	pending     []Draft // pending drafts, for each rule's countdown count
}

type settingKind int

const (
	settingLanguage settingKind = iota
	settingTheme
	settingGroup
	settingReminders
	settingInterval
	settingAutosend
	settingDelay
	settingRule
)

type settingRow struct {
	kind settingKind
	rule AutosendRule
}

func (m model) settingRows() []settingRow {
	rows := []settingRow{
		{kind: settingLanguage}, {kind: settingTheme}, {kind: settingGroup},
		{kind: settingReminders}, {kind: settingInterval},
		{kind: settingAutosend}, {kind: settingDelay},
	}
	for _, r := range m.autosend.rules {
		rows = append(rows, settingRow{kind: settingRule, rule: r})
	}
	return rows
}

func (m *model) openSettings() {
	m.settings = settingsPage{open: true}
	m.status = ""
	m.reloadDrafts(false)
}

// syncSettingsPage re-reads what only the page shows (theme, grouping, pending drafts); reloadDrafts already
// re-reads language, reminders and auto-send. A no-op while the page is closed.
func (m *model) syncSettingsPage() {
	if !m.settings.open {
		return
	}
	name, err := m.store.GetState(stateTheme)
	if i := themeIndex(name); err == nil && i >= 0 && i != m.themeIdx {
		m.themeIdx = i
		applyTheme(themes[i])
		m.refreshViewportContent(false)
	}
	groupName, gerr := m.store.GetState(stateGroupMode)
	if gerr == nil {
		m.group = parseGroupMode(groupName)
	}
	pending, perr := m.store.ListDrafts("pending")
	if perr == nil {
		m.settings.pending = pending
	}
	for _, e := range []error{err, gerr, perr} {
		if e != nil {
			m.status = "✕ " + T("status.loadSettingsFailed", e)
		}
	}
	m.settings.cursor = min(m.settings.cursor, len(m.settingRows())-1)
}

func (m model) handleSettingsKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	key := msg.String()
	if m.settings.confirming {
		return m.handleRemoveRuleKey(key)
	}
	rows := m.settingRows()
	row := rows[m.settings.cursor]
	switch key {
	case "ctrl+c", "q":
		return m, tea.Quit
	case ",", "esc":
		m.settings = settingsPage{}
		return m, nil
	case "j", "down":
		m.settings.cursor = (m.settings.cursor + 1) % len(rows)
	case "k", "up":
		m.settings.cursor = (m.settings.cursor - 1 + len(rows)) % len(rows)
	case "enter", "d", "x":
		if row.kind == settingRule {
			m.settings.confirming = true
			m.settings.confirmRule = row.rule
			return m, nil
		}
		if key == "enter" {
			m.changeSetting(row.kind, 1)
		}
	case " ", "l", "right":
		m.changeSetting(row.kind, 1)
	case "h", "left":
		m.changeSetting(row.kind, -1)
	}
	return m, nil
}

// handleRemoveRuleKey answers "Remove auto-send rule for X? y/n": only y removes, any other key keeps the rule.
func (m model) handleRemoveRuleKey(key string) (tea.Model, tea.Cmd) {
	r := m.settings.confirmRule
	m.settings.confirming = false
	m.settings.confirmRule = AutosendRule{}
	switch key {
	case "ctrl+c":
		return m, tea.Quit
	case "y", "Y":
		changes, err := m.store.RemoveAutosendRule(r.Kind, r.Target)
		if err != nil {
			m.status = "✕ " + T("status.saveRuleFailed", err)
		} else {
			m.status = "✓ " + T("status.autoOffFor", r.describeLocal())
			if note := changes.note(m.autosend.delay); note != "" {
				m.status += " · " + note
			}
		}
		m.reloadDrafts(false)
	default:
		m.status = T("settings.ruleKept", r.describeLocal())
	}
	return m, nil
}

// changeSetting applies one step to a setting row: toggles flip, the rest move step presets along.
func (m *model) changeSetting(kind settingKind, step int) {
	switch kind {
	case settingLanguage:
		m.stepLanguage(step)
	case settingTheme:
		m.stepTheme(step)
	case settingGroup:
		m.stepGroup(step)
	case settingReminders:
		m.toggleReminders()
	case settingInterval:
		m.stepReminderInterval(step)
	case settingAutosend:
		m.toggleAutosend()
	case settingDelay:
		m.stepAutosendDelay(step)
	}
}

// stepTheme is the T key (step 1) and the Theme row.
func (m *model) stepTheme(step int) {
	n := len(themes)
	m.themeIdx = ((m.themeIdx+step)%n + n) % n
	applyTheme(themes[m.themeIdx])
	m.saveState(stateTheme, themes[m.themeIdx].Name, T("status.theme", themeLabel(themes[m.themeIdx])))
	m.refreshViewportContent(false)
}

// stepGroup is the m key (step 1) and the Grouping row.
func (m *model) stepGroup(step int) {
	n := int(groupModeCount)
	m.group = groupMode(((int(m.group)+step)%n + n) % n)
	m.saveState(stateGroupMode, m.group.name(), T("status.group", m.group.label()))
	m.rebuildView(false)
}

// toggleReminders is the N key and the Reminders row; it flips the stored value, which the CLI may have changed.
func (m *model) toggleReminders() {
	if !m.syncNotifySettings() {
		return
	}
	on := !m.notifyOn
	if err := m.store.SetNotifyEnabled(on); err != nil {
		m.status = "✕ " + T("status.saveReminderFailed", err)
		return
	}
	m.notifyOn = on
	m.status = "✓ " + T("status.remindersOff")
	if on {
		m.status = "✓ " + T("status.remindersOn", formatInterval(m.notifyEvery))
	}
}

// stepReminderInterval is the i key (step 1) and the reminder Interval row.
func (m *model) stepReminderInterval(step int) {
	if !m.syncNotifySettings() {
		return
	}
	every := stepPreset(notifyPresets, m.notifyEvery, step)
	if err := m.store.SetNotifyEvery(every); err != nil {
		m.status = "✕ " + T("status.saveIntervalFailed", err)
		return
	}
	m.notifyEvery = every
	m.status = "✓ " + T("status.interval", formatInterval(every))
}

// toggleAutosend flips the auto-send master switch and reports the countdowns it started or cleared.
func (m *model) toggleAutosend() {
	cfg, err := m.store.AutosendConfig()
	if err != nil {
		m.status = "✕ " + T("status.loadAutosendFailed", err)
		return
	}
	on := !cfg.enabled
	changes, err := m.store.SetAutosendEnabled(on)
	if err != nil {
		m.status = "✕ " + T("status.saveAutosendFailed", err)
		return
	}
	m.status = "✓ " + T("status.autosendOff")
	if on {
		m.status = "✓ " + T("status.autosendOn")
	}
	if note := changes.note(cfg.delay); note != "" {
		m.status += " · " + note
	}
	m.reloadDrafts(false)
}

// stepAutosendDelay moves the auto-send delay along autosendDelayPresets; running countdowns keep their time.
func (m *model) stepAutosendDelay(step int) {
	cfg, err := m.store.AutosendConfig()
	if err != nil {
		m.status = "✕ " + T("status.loadAutosendFailed", err)
		return
	}
	delay := stepPreset(autosendDelayPresets, cfg.delay, step)
	if err := m.store.SetAutosendDelay(delay); err != nil {
		m.status = "✕ " + T("status.saveAutosendFailed", err)
		return
	}
	m.status = "✓ " + T("status.autosendDelay", formatInterval(delay))
	m.reloadDrafts(false)
}

func onOff(on bool) string {
	if on {
		return T("settings.on")
	}
	return T("settings.off")
}

// settingsRuleLabel names a rule by kind and target. A channel rule's label is the recipient of the draft it was
// added from, not the channel's name, so a known name replaces it.
func settingsRuleLabel(r AutosendRule) string {
	switch r.Kind {
	case "all":
		return T("settings.ruleAll")
	case "channel":
		switch {
		case r.ChannelName != "":
			return T("settings.ruleChannel", "#"+r.ChannelName)
		case strings.HasPrefix(r.Target, "D") && r.Label != "":
			return T("settings.ruleDM", r.Label)
		case r.Label != "":
			return T("settings.ruleChannelFrom", r.Target, r.Label)
		}
		return T("settings.ruleChannel", r.Target)
	}
	switch {
	case r.Label == "":
		return T("settings.rulePersonID", r.Target)
	case strings.Contains(r.Label, r.Target):
		// Labels written by the agent often already carry the ID, e.g. "Alice (U0000000001)".
		return T("settings.rulePersonID", r.Label)
	}
	return T("settings.rulePerson", r.Label, r.Target)
}

// countingDown is how many pending drafts this rule has a countdown running for.
func (m model) countingDown(r AutosendRule) int {
	n := 0
	for _, d := range m.settings.pending {
		if d.Status == "pending" && d.AutoSendAt != "" && r.matches(d) {
			n++
		}
	}
	return n
}

func (m model) settingLabelValue(row settingRow) (label, value string) {
	switch row.kind {
	case settingLanguage:
		return T("settings.language"), currentLanguage().name
	case settingTheme:
		return T("settings.theme"), themeLabel(themes[m.themeIdx])
	case settingGroup:
		return T("settings.grouping"), m.group.label()
	case settingReminders:
		return T("settings.switch"), onOff(m.notifyOn)
	case settingInterval:
		return T("settings.interval"), formatInterval(m.notifyEvery)
	case settingAutosend:
		return T("settings.switch"), onOff(m.autosend.enabled)
	case settingDelay:
		return T("settings.delay"), formatInterval(m.autosend.delay)
	}
	if n := m.countingDown(row.rule); n > 0 {
		value = T("settings.countingDown", n)
	}
	return settingsRuleLabel(row.rule), value
}

// settingsLines renders the sections and rows; sel is the cursor row's line index and top the number of lines the
// listener section takes at the top, with its blank separator.
func (m model) settingsLines() (lines []string, sel, top int) {
	headings := map[settingKind]string{
		settingLanguage:  T("settings.general"),
		settingReminders: T("settings.reminders"),
		settingAutosend:  T("settings.autosend"),
	}
	// The read-only listener status comes first: it is what a user opening Settings to check the connection reads.
	lines = m.listenInfoLines(time.Now())
	top = len(lines) + 1
	for i, row := range m.settingRows() {
		if h, ok := headings[row.kind]; ok {
			if len(lines) > 0 {
				lines = append(lines, "")
			}
			lines = append(lines, padLeftLine(styleHeaderTitle.Render(h), m.width))
		}
		label, value := m.settingLabelValue(row)
		valueStyle := styleHeading
		if row.kind == settingRule {
			valueStyle = styleRowMeta
		}
		if i == m.settings.cursor {
			sel = len(lines)
		}
		lines = append(lines, settingLine(label, value, valueStyle, i == m.settings.cursor, m.width))
	}
	if len(m.autosend.rules) == 0 {
		lines = append(lines, padLeftLine("  "+styleRowMeta.Render(T("settings.noRules")), m.width))
	}
	return lines, sel, top
}

// settingLine is one row: label on the left, value right-aligned; the label gives way when both do not fit.
func settingLine(label, value string, valueStyle lipgloss.Style, selected bool, width int) string {
	w := innerWidth(width) - 2
	valueW := ansi.StringWidth(value)
	labelMax := w
	if value != "" {
		labelMax = max(1, w-valueW-2)
	}
	label = ansi.Truncate(label, labelMax, "…")
	gap := strings.Repeat(" ", max(1, w-ansi.StringWidth(label)-valueW))
	if selected {
		return fillRow(styleRowSelBar.Render("› "+label+gap+value), width, colorSelBg)
	}
	return padLeftLine("  "+styleRowTitle.Render(label)+gap+valueStyle.Render(value), width)
}

func (m model) settingsShortcuts() []shortcutItem {
	if m.settings.confirming {
		return []shortcutItem{
			{key: "y", desc: T("key.remove")},
			{key: "n", desc: T("key.keep")},
		}
	}
	if m.settingRows()[m.settings.cursor].kind == settingRule {
		return []shortcutItem{
			{key: "↑↓/jk", desc: T("key.move")},
			{key: "enter/d", desc: T("key.remove")},
			{key: ", / esc", desc: T("key.back")},
			{key: "q", desc: T("key.quit")},
		}
	}
	return []shortcutItem{
		{key: "↑↓/jk", desc: T("key.move")},
		{key: "enter/space", desc: T("key.change")},
		{key: "←→/hl", desc: T("key.step")},
		{key: ", / esc", desc: T("key.back")},
		{key: "q", desc: T("key.quit")},
	}
}

// renderSettings draws the page under the shared header: title, a scrolling list that keeps the cursor in view,
// and the footer with the status line (results, errors and the remove prompt).
func (m model) renderSettings(headerLines []string) string {
	bodyHeight := max(1, m.height-len(headerLines)-3)
	body := []string{padLeftLine(styleHeaderTitle.Render(T("settings.title")), m.width), ""}
	lines, sel, top := m.settingsLines()
	// The page starts at the top (the listener section) whenever the cursor row fits below it. Scrolled further,
	// the window never starts inside the listener section: all of it or none of it.
	h := bodyHeight - len(body)
	start := 0
	if len(lines) > h && sel >= h {
		start = min(max(sel-(h-1)/2, 0), len(lines)-h)
		start = max(start, top)
	}
	body = append(body, lines[start:min(len(lines), start+h)]...)
	if len(body) > bodyHeight {
		body = body[:bodyHeight]
	}
	for len(body) < bodyHeight {
		body = append(body, "")
	}
	status := m.status
	if m.settings.confirming {
		status = T("settings.confirmRemove", m.settings.confirmRule.describeLocal())
	}
	out := append(headerLines, body...)
	out = append(out, renderHairline(m.width), renderStatusLine(status, m.width), renderSingleLineShortcuts(m.settingsShortcuts(), m.width))
	return strings.Join(out, "\n")
}
