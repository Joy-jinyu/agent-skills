package main

import (
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/viewport"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
)

type confirmKind int

const (
	confirmNone confirmKind = iota
	confirmSend
	confirmSkip
)

type sendResultMsg struct {
	draftID string
	to      string
	err     error
}

type openURLResultMsg struct {
	err error
}

type execFinishedMsg struct {
	action   string
	draftID  string
	tempFile string
	origBody string
	err      error
}

type model struct {
	store *Store

	width  int
	height int
	ready  bool

	activeBox boxKind
	counts    boxCounts

	all             []Draft
	items           []viewItem
	drafts          []Draft
	selectedIdx     int
	selectedID      string
	selectedUpdated string

	viewport viewport.Model
	status   string
	sending  bool

	confirm      confirmKind
	confirmTitle string
	confirmDraft Draft
	// confirmHeldAuto: opening the prompt stopped this draft's auto-send countdown.
	confirmHeldAuto bool

	showHelp bool

	query     string
	searching bool
	group     groupMode
	layout    layoutMode
	themeIdx  int

	notifyOn    bool
	notifyEvery int

	autosend    autosendConfig
	autoSending bool

	watchCh <-chan struct{}
}

func newModel(store *Store, watchCh <-chan struct{}) model {
	vp := viewport.New(80, 12)
	vp.YPosition = 0

	m := model{
		store:       store,
		width:       80,
		height:      24,
		activeBox:   boxPending,
		selectedIdx: -1,
		viewport:    vp,
		watchCh:     watchCh,
	}
	m.loadPreferences()
	m.reloadDrafts(true)
	return m
}

// loadPreferences loads saved theme, grouping and reminder settings; on failure it falls back to defaults and reports it in the status line.
func (m *model) loadPreferences() {
	name, err := m.store.GetState(stateTheme)
	m.themeIdx = themeIndex(name)
	if m.themeIdx < 0 {
		m.themeIdx = defaultThemeIndex()
	}
	applyTheme(themes[m.themeIdx])
	groupName, gerr := m.store.GetState(stateGroupMode)
	m.group = parseGroupMode(groupName)
	on, every, nerr := m.store.NotifySettings()
	m.notifyOn, m.notifyEvery = on, every
	for _, e := range []error{err, gerr, nerr} {
		if e != nil {
			m.status = fmt.Sprintf("✕ Failed to load UI settings: %v", e)
		}
	}
}

func (m model) Init() tea.Cmd {
	return tea.Batch(waitFSChange(m.watchCh), m.nextTick())
}

func (m *model) reloadDrafts(resetScrollIfChanged bool) {
	if counts, err := m.store.Counts(); err == nil {
		m.counts = counts
	}

	all, err := m.store.ListDrafts(m.activeBox.statusStr())
	if err != nil {
		m.status = fmt.Sprintf("✕ Failed to load drafts: %v", err)
		return
	}
	m.all = all
	m.syncNotifySettings()
	m.syncAutosend()
	m.rebuildView(resetScrollIfChanged)
}

// syncNotifySettings re-reads reminder settings; the CLI or another session may have changed them.
func (m *model) syncNotifySettings() bool {
	on, every, err := m.store.NotifySettings()
	if err != nil {
		m.status = fmt.Sprintf("✕ Failed to load reminder settings: %v", err)
		return false
	}
	m.notifyOn, m.notifyEvery = on, every
	return true
}

// rebuildView rebuilds the list for the current query and grouping, keeping the selection.
func (m *model) rebuildView(resetScrollIfChanged bool) {
	m.items = buildView(m.all, m.query, m.group, time.Now())
	drafts := viewDrafts(m.items)

	prevID := m.selectedID
	prevUpdated := m.selectedUpdated

	idx, id := -1, ""
	switch {
	case m.activeBox == boxPending && m.query != "":
		// Search only moves the highlight and never writes the DB: "this one" in the main session refers to the stored current draft, which search must not change.
		idx, id = m.searchSelection(drafts, prevID)
	case m.activeBox == boxPending:
		var selErr error
		idx, id, selErr = m.store.ResolvePendingSelection(drafts)
		if selErr != nil && m.status == "" {
			m.status = fmt.Sprintf("✕ Failed to update selected draft: %v", selErr)
		}
	default:
		idx, id = resolveHistorySelection(drafts, prevID)
	}

	m.drafts = drafts
	m.selectedIdx = idx
	m.selectedID = id
	if idx >= 0 && idx < len(drafts) {
		m.selectedUpdated = drafts[idx].UpdatedAt
	} else {
		m.selectedUpdated = ""
	}

	m.syncViewportLayout()

	changed := prevID != m.selectedID || prevUpdated != m.selectedUpdated
	if changed || !m.ready {
		m.refreshViewportContent(resetScrollIfChanged && prevID != m.selectedID)
	}
}

// searchSelection picks the highlight during search: previous highlight, then the stored current draft, else the first; never writes the DB.
func (m *model) searchSelection(drafts []Draft, prevID string) (int, string) {
	if len(drafts) == 0 {
		return -1, ""
	}
	cur, err := m.store.GetCurrentID()
	if err != nil {
		m.status = fmt.Sprintf("✕ Failed to read current draft: %v", err)
	}
	for _, want := range []string{prevID, cur} {
		for i, d := range drafts {
			if want != "" && d.ID == want {
				return i, d.ID
			}
		}
	}
	return 0, drafts[0].ID
}

func resolveHistorySelection(drafts []Draft, prevID string) (int, string) {
	if len(drafts) == 0 {
		return -1, ""
	}
	if prevID != "" {
		for i, d := range drafts {
			if d.ID == prevID {
				return i, d.ID
			}
		}
	}
	return 0, drafts[0].ID
}

func (m model) twoLineRows() bool {
	return m.height >= 22
}

func (m model) maxVisibleItems() int {
	if len(m.drafts) == 0 {
		return 0
	}
	var vis int
	if m.twoLineRows() {
		vis = 4
		if m.height < 28 {
			vis = 3
		}
		if m.height < 24 {
			vis = 2
		}
	} else {
		vis = 5
		if m.height < 16 {
			vis = 2
		}
		if m.height < 13 {
			vis = 1
		}
	}
	if vis > len(m.drafts) {
		vis = len(m.drafts)
	}
	if vis < 1 {
		vis = 1
	}
	return vis
}

// listHeight is the max rows for the list: 0 in full-body layout, everything between header and footer in full-list layout.
func (m model) listHeight() int {
	switch m.layout {
	case layoutBodyFull:
		return 0
	case layoutListFull:
		return max(2, m.height-6)
	}
	vis := m.maxVisibleItems()
	h := vis
	if m.twoLineRows() {
		h *= 2
	}
	if m.group != groupNone {
		h += min(vis, len(groupSizes(m.items)))
	}
	// Header 3 rows + footer 3 rows + body title 2 rows, leaving at least 1 row for the body.
	avail := m.height - 6 - 1
	if m.selectedIdx >= 0 {
		avail -= 2
	}
	return max(1, min(h, avail))
}

// listBlock is the rendered list area (including the empty state).
func (m model) listBlock() []string {
	if m.layout == layoutBodyFull {
		return nil
	}
	if len(m.drafts) == 0 {
		title := fmt.Sprintf("○ No %s drafts", strings.ToLower(m.activeBox.label()))
		hint := "  New drafts show up here once written to SQLite"
		switch {
		case m.query != "":
			title = fmt.Sprintf("○ No %s drafts match \"%s\"", strings.ToLower(m.activeBox.label()), m.query)
			hint = "  Esc to clear search"
		case m.activeBox != boxPending:
			hint = "  Tab / ←→ to go back to Pending"
		}
		return m.padListFull([]string{
			padLeftLine(styleRowMeta.Render(title), m.width),
			padLeftLine(styleHeaderMeta.Render(hint), m.width),
		})
	}
	lines, selFirst, selLast := listLines(m.items, m.selectedIdx, m.group, m.activeBox, m.twoLineRows(), m.width)
	return m.padListFull(windowLines(lines, selFirst, selLast, m.listHeight()))
}

// padListFull pads the full-list layout with blank rows so the screen height stays fixed.
func (m model) padListFull(block []string) []string {
	if m.layout == layoutListFull {
		for len(block) < m.listHeight() {
			block = append(block, "")
		}
	}
	return block
}

func (m model) shortcutItems() []shortcutItem {
	if m.showHelp {
		return []shortcutItem{
			{key: "? / esc", desc: "back"},
			{key: "q", desc: "quit"},
		}
	}
	if m.activeBox == boxPending {
		return []shortcutItem{
			{key: "?", desc: "help"},
			{key: "↑↓/jk", desc: "move"},
			{key: "s", desc: "send"},
			{key: "e", desc: "edit"},
			{key: "x", desc: "skip"},
			{key: "/", desc: "search"},
			{key: "m", desc: "group"},
			{key: "z", desc: "zoom"},
			{key: "tab", desc: "status"},
			{key: "q", desc: "quit"},
		}
	}
	return []shortcutItem{
		{key: "?", desc: "help"},
		{key: "tab", desc: "status"},
		{key: "↑↓/jk", desc: "move"},
		{key: "/", desc: "search"},
		{key: "m", desc: "group"},
		{key: "z", desc: "zoom"},
		{key: "o", desc: "source"},
		{key: "q", desc: "quit"},
	}
}

func (m *model) syncViewportLayout() {
	fixed := 3 + len(m.listBlock()) + 3
	if m.selectedIdx >= 0 {
		switch m.layout {
		case layoutNormal:
			fixed += 2
		case layoutBodyFull:
			fixed++
		}
	}
	bodyHeight := m.height - fixed
	if bodyHeight < 1 {
		bodyHeight = 1
	}
	m.viewport.Width = max(1, m.width)
	m.viewport.Height = bodyHeight
}

func (m *model) refreshViewportContent(resetTop bool) {
	if m.selectedIdx < 0 || m.selectedIdx >= len(m.drafts) {
		m.viewport.SetContent("")
		m.viewport.GotoTop()
		return
	}
	d := m.drafts[m.selectedIdx]
	content := formatDraftBody(d.Body, m.viewport.Width)
	m.viewport.SetContent(content)
	if resetTop {
		m.viewport.GotoTop()
	}
}

func (m *model) moveSelection(step int) {
	n := len(m.drafts)
	if n == 0 {
		return
	}
	idx := m.selectedIdx
	if idx < 0 {
		idx = 0
	}
	idx = ((idx+step)%n + n) % n
	m.selectIndex(idx)
}

func (m *model) selectIndex(idx int) {
	if idx < 0 || idx >= len(m.drafts) {
		return
	}
	target := m.drafts[idx]
	if m.activeBox == boxPending {
		if err := m.store.SetCurrentID(target.ID); err != nil {
			m.status = fmt.Sprintf("✕ Failed to update current draft: %v", err)
			return
		}
	}
	m.selectedIdx = idx
	m.selectedID = target.ID
	m.selectedUpdated = target.UpdatedAt
	m.status = ""
	m.refreshViewportContent(true)
}

func (m *model) switchBox(step int) {
	boxes := []boxKind{boxPending, boxSent, boxSkipped}
	cur := 0
	for i, b := range boxes {
		if b == m.activeBox {
			cur = i
			break
		}
	}
	next := ((cur+step)%len(boxes) + len(boxes)) % len(boxes)
	m.activeBox = boxes[next]
	m.selectedID = ""
	m.selectedUpdated = ""
	m.status = ""
	m.reloadDrafts(true)
}

func (m model) currentDraft() (Draft, bool) {
	if m.selectedIdx < 0 || m.selectedIdx >= len(m.drafts) {
		return Draft{}, false
	}
	return m.drafts[m.selectedIdx], true
}

func (m model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width = msg.Width
		m.height = msg.Height
		m.ready = true
		m.syncViewportLayout()
		m.refreshViewportContent(false)
		return m, nil

	case fsChangedMsg:
		m.reloadDrafts(true)
		return m, waitFSChange(m.watchCh)

	case tickMsg:
		m.reloadDrafts(false)
		due := m.sendDueCmd() // sets m.autoSending; must run before m is returned
		return m, tea.Batch(due, m.nextTick())

	case autoSentMsg:
		m.applyAutoSent(msg)
		return m, nil

	case sendResultMsg:
		m.sending = false
		if msg.err == nil {
			m.status = fmt.Sprintf("✓ Sent to %s", msg.to)
		} else {
			m.status = fmt.Sprintf("✕ %s", msg.err.Error())
		}
		m.reloadDrafts(true)
		return m, nil

	case openURLResultMsg:
		if msg.err != nil {
			m.status = fmt.Sprintf("✕ Failed to open source message: %v", msg.err)
		} else {
			m.status = "✓ Opened source message in browser"
		}
		return m, nil

	case execFinishedMsg:
		if msg.tempFile != "" {
			defer os.Remove(msg.tempFile)
		}
		switch msg.action {
		case "edit":
			if msg.err != nil {
				m.status = fmt.Sprintf("✕ Editor exited with error: %v", msg.err)
			} else {
				m.applyEditedTempFile(msg)
			}
		case "view":
			if msg.err != nil {
				m.status = fmt.Sprintf("✕ Full-text viewer failed: %v", msg.err)
			}
		}
		m.reloadDrafts(false)
		return m, nil

	case tea.KeyMsg:
		if m.confirm != confirmNone {
			return m.handleConfirmKey(msg)
		}
		if m.showHelp {
			return m.handleHelpKey(msg)
		}
		if m.searching {
			return m.handleSearchKey(msg)
		}
		return m.handleNormalKey(msg)
	}

	return m, nil
}

func (m *model) applyEditedTempFile(msg execFinishedMsg) {
	raw, err := os.ReadFile(msg.tempFile)
	if err != nil {
		m.status = fmt.Sprintf("✕ Failed to read back edited file: %v", err)
		return
	}
	orig, err := m.store.GetDraft(msg.draftID)
	if err != nil {
		m.status = fmt.Sprintf("✕ Draft no longer exists: %s", msg.draftID)
		return
	}
	parsed := parseMarkdownDraft("", orig.Status, time.Now(), string(raw))
	if parsed.Body == "" {
		m.status = "✕ The \"## Draft\" section cannot be empty; not saved"
		return
	}
	if parsed.Meta.To == orig.Meta.To &&
		parsed.Meta.Channel == orig.Meta.Channel &&
		parsed.Meta.ThreadTS == orig.Meta.ThreadTS &&
		parsed.Meta.Source == orig.Meta.Source &&
		parsed.Context == orig.Context &&
		parsed.Evidence == orig.Evidence &&
		parsed.Body == orig.Body {
		m.status = "No changes"
		return
	}

	orig.Meta.To = parsed.Meta.To
	orig.Meta.Channel = parsed.Meta.Channel
	orig.Meta.ThreadTS = parsed.Meta.ThreadTS
	orig.Meta.Source = parsed.Meta.Source
	orig.Context = parsed.Context
	orig.Evidence = parsed.Evidence
	orig.Body = parsed.Body
	if err := m.store.UpdateDraft(orig); err != nil {
		m.status = fmt.Sprintf("✕ Not saved: %v", err)
		return
	}
	m.status = "✓ Changes saved"
}

func (m model) handleConfirmKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "ctrl+c":
		return m, tea.Quit
	case "y", "Y":
		kind := m.confirm
		draft := m.confirmDraft
		m.confirm = confirmNone
		m.confirmTitle = ""
		m.confirmDraft = Draft{}

		latest, err := m.store.GetDraft(draft.ID)
		skippable := kind == confirmSkip && latest.Status == "sending"
		if err != nil || (latest.Status != "pending" && !skippable) {
			m.status = "This draft was already handled or deleted"
			m.reloadDrafts(true)
			return m, nil
		}

		switch kind {
		case confirmSend:
			m.sending = true
			m.status = fmt.Sprintf("⏳ Sending to %s…", latest.Meta.To)
			return m, sendDraftCmd(m.store, latest)
		case confirmSkip:
			if err := m.store.MarkSkipped(latest.ID); err != nil {
				m.status = fmt.Sprintf("✕ Skip failed: %v", err)
			} else {
				m.status = fmt.Sprintf("✓ Skipped: %s", latest.ID)
			}
			m.reloadDrafts(true)
			return m, nil
		}
		return m, nil
	default:
		kind := m.confirm
		m.confirm = confirmNone
		m.confirmTitle = ""
		m.confirmDraft = Draft{}
		if kind == confirmSend {
			m.status = "Send cancelled"
		} else {
			m.status = "Cancelled"
		}
		if m.confirmHeldAuto {
			m.status += " · auto-send stays cancelled"
			m.reloadDrafts(false)
		}
		return m, nil
	}
}

func (m model) handleHelpKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "ctrl+c", "q":
		return m, tea.Quit
	case "?", "esc", "enter", " ":
		m.showHelp = false
		return m, nil
	}
	return m, nil
}

func (m model) handleNormalKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	key := msg.String()
	switch key {
	case "?":
		m.showHelp = true
		return m, nil
	case "q", "ctrl+c":
		return m, tea.Quit
	case "tab", "right", "l":
		m.switchBox(1)
		return m, nil
	case "shift+tab", "left", "h":
		m.switchBox(-1)
		return m, nil
	case "j", "n", "down":
		m.moveSelection(1)
		return m, nil
	case "k", "p", "up":
		m.moveSelection(-1)
		return m, nil
	case "1", "2", "3", "4", "5", "6", "7", "8", "9":
		ordinal := int(key[0] - '0')
		for i, it := range m.items {
			if it.Ordinal == ordinal {
				m.selectIndex(i)
				return m, nil
			}
		}
		m.status = fmt.Sprintf("#%d is not in the current list", ordinal)
		return m, nil
	case "/":
		m.searching = true
		m.status = ""
		return m, nil
	case "esc":
		switch {
		case m.query != "":
			m.query = ""
			m.rebuildView(true)
		case m.layout != layoutNormal:
			m.setLayout(layoutNormal)
		}
		return m, nil
	case "m":
		m.group = (m.group + 1) % groupModeCount
		m.saveState(stateGroupMode, m.group.name(), "Group: "+m.group.label())
		m.rebuildView(false)
		return m, nil
	case "T":
		m.themeIdx = (m.themeIdx + 1) % len(themes)
		applyTheme(themes[m.themeIdx])
		m.saveState(stateTheme, themes[m.themeIdx].Name, "Theme: "+themes[m.themeIdx].Label)
		m.refreshViewportContent(false)
		return m, nil
	case "z":
		m.setLayout((m.layout + 1) % 3)
		return m, nil
	case "N":
		if !m.syncNotifySettings() {
			return m, nil
		}
		on := !m.notifyOn
		if err := m.store.SetNotifyEnabled(on); err != nil {
			m.status = fmt.Sprintf("✕ Failed to save reminder setting: %v", err)
			return m, nil
		}
		m.notifyOn = on
		m.status = "✓ Reminders off"
		if on {
			m.status = "✓ Reminders on · every " + formatInterval(m.notifyEvery)
		}
		return m, nil
	case "i":
		if !m.syncNotifySettings() {
			return m, nil
		}
		every := nextNotifyPreset(m.notifyEvery)
		if err := m.store.SetNotifyEvery(every); err != nil {
			m.status = fmt.Sprintf("✕ Failed to save reminder interval: %v", err)
			return m, nil
		}
		m.notifyEvery = every
		m.status = "✓ Reminder interval: " + formatInterval(every)
		return m, nil
	case "a":
		m.toggleAutosendRule("user")
		return m, nil
	case "A":
		m.toggleAutosendRule("channel")
		return m, nil
	case "pgdown", "ctrl+d":
		m.viewport.HalfPageDown()
		return m, nil
	case "pgup", "ctrl+u":
		m.viewport.HalfPageUp()
		return m, nil
	case "J":
		m.viewport.ScrollDown(1)
		return m, nil
	case "K":
		m.viewport.ScrollUp(1)
		return m, nil
	case "g":
		m.viewport.GotoTop()
		return m, nil
	case "G":
		m.viewport.GotoBottom()
		return m, nil
	case "r":
		m.status = ""
		m.reloadDrafts(false)
		return m, nil
	case "v":
		if m.layout == layoutBodyFull {
			m.setLayout(layoutNormal)
		} else {
			m.setLayout(layoutBodyFull)
		}
		return m, nil
	case "V":
		d, ok := m.currentDraft()
		if !ok {
			return m, nil
		}
		cmd, err := viewFullCmd(d)
		if err != nil {
			m.status = fmt.Sprintf("✕ Failed to open full text: %v", err)
			return m, nil
		}
		return m, cmd
	case "e":
		if m.activeBox != boxPending {
			m.status = "History is read-only; press Tab to go back to Pending to edit"
			return m, nil
		}
		d, ok := m.currentDraft()
		if !ok {
			return m, nil
		}
		// Stop the countdown before the editor opens, even if none shows yet: review-nag.sh keeps sending meanwhile.
		pending, _, ok := m.holdAutoSend(d)
		if !ok {
			return m, nil
		}
		if !pending {
			latest, err := m.store.GetDraft(d.ID)
			m.status = "Draft no longer exists, not editable"
			if err == nil {
				m.status = fmt.Sprintf("Draft is %s, not editable", latest.Status)
			}
			m.reloadDrafts(false)
			return m, nil
		}
		cmd, err := editDraftCmd(d)
		if err != nil {
			m.status = fmt.Sprintf("✕ Failed to open editor: %v", err)
			return m, nil
		}
		return m, cmd
	case "s":
		if m.activeBox != boxPending {
			m.status = "History is read-only; press Tab to go back to Pending to send"
			return m, nil
		}
		if m.sending {
			return m, nil
		}
		d, ok := m.currentDraft()
		if !ok {
			return m, nil
		}
		threadNote := ""
		if d.Meta.ThreadTS != "" {
			threadNote = fmt.Sprintf("\nThread: %s", d.Meta.ThreadTS)
		}
		if m.refuseSending(d, "Stuck in sending: check Slack, then x to skip if it posted, or autopilot.sh draft release "+d.ID) {
			return m, nil
		}
		_, held, ok := m.holdAutoSend(d)
		if !ok {
			return m, nil
		}
		m.confirmHeldAuto = held
		m.confirm = confirmSend
		m.confirmDraft = d
		m.confirmTitle = fmt.Sprintf("Send to %s\nChannel: %s%s", d.Meta.To, d.Meta.Channel, threadNote)
		return m, nil
	case "x":
		if m.activeBox != boxPending {
			m.status = "History is read-only; press Tab to go back to Pending to skip"
			return m, nil
		}
		if m.sending {
			return m, nil
		}
		d, ok := m.currentDraft()
		if !ok {
			return m, nil
		}
		if m.refuseSending(d, "") {
			return m, nil
		}
		_, held, ok := m.holdAutoSend(d)
		if !ok {
			return m, nil
		}
		m.confirmHeldAuto = held
		m.confirm = confirmSkip
		m.confirmDraft = d
		m.confirmTitle = fmt.Sprintf("Skip \"%s\"?\nStatus will be set to skipped", d.ID)
		return m, nil
	case "o":
		d, ok := m.currentDraft()
		if !ok {
			return m, nil
		}
		if !strings.HasPrefix(d.Meta.Source, "http") {
			m.status = "This draft has no source message link"
			return m, nil
		}
		return m, openURLCmd(d.Meta.Source)
	}
	return m, nil
}

func (m *model) setLayout(l layoutMode) {
	m.layout = l
	m.syncViewportLayout()
	m.refreshViewportContent(false)
}

// saveState saves a UI setting and echoes it in the status line; save failures are reported as-is.
func (m *model) saveState(key, value, okMsg string) {
	if err := m.store.SetState(key, value); err != nil {
		m.status = fmt.Sprintf("✕ Failed to save setting: %v", err)
		return
	}
	m.status = "✓ " + okMsg
}

func (m model) handleSearchKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.Type {
	case tea.KeyCtrlC:
		return m, tea.Quit
	case tea.KeyEsc:
		m.searching = false
		m.query = ""
	case tea.KeyEnter:
		m.searching = false
		return m, nil
	case tea.KeyBackspace:
		r := []rune(m.query)
		if len(r) > 0 {
			m.query = string(r[:len(r)-1])
		}
	case tea.KeyCtrlU:
		m.query = ""
	case tea.KeyUp:
		m.moveSelection(-1)
		return m, nil
	case tea.KeyDown:
		m.moveSelection(1)
		return m, nil
	case tea.KeySpace:
		m.query += " "
	case tea.KeyRunes:
		m.query += string(msg.Runes)
	default:
		return m, nil
	}
	m.rebuildView(true)
	return m, nil
}

func (m model) notifyLabel() string {
	if !m.notifyOn {
		return "Reminders off"
	}
	return "Reminders " + formatInterval(m.notifyEvery)
}

func (m model) footerStatus() string {
	switch {
	case m.searching:
		return fmt.Sprintf("/ %s▏ · %d found · Enter apply · Esc clear", m.query, len(m.drafts))
	case m.status != "":
		return m.status
	case m.query != "":
		return fmt.Sprintf("Search \"%s\" · %d found · / edit · Esc clear", m.query, len(m.drafts))
	}
	return ""
}

func (m model) View() string {
	// Header, footer, list and body need at least 10 rows; shorter terminals get a one-line hint.
	if m.height < 10 {
		return padLeftLine(styleHeaderTitle.Render("Slack Review")+" "+styleHeaderMeta.Render("· v body · q quit"), m.width)
	}
	if m.confirm != confirmNone {
		return m.renderConfirm()
	}

	var lines []string

	// 1) Top header + right metadata
	mode := "Live"
	if m.activeBox != boxPending {
		mode = "Read-only history"
	}
	meta := mode + " · " + m.notifyLabel()
	if l := m.autosendLabel(); l != "" {
		meta += " · " + l
	}
	rightMeta := styleHeaderMeta.Render(meta)
	lines = append(lines, renderHeaderRow(styleHeaderTitle.Render("Slack Review"), rightMeta, m.width))

	// 2) Tabs bar
	var viewMeta []string
	if m.group != groupNone {
		viewMeta = append(viewMeta, m.group.label())
	}
	switch m.layout {
	case layoutListFull:
		viewMeta = append(viewMeta, "Full list")
	case layoutBodyFull:
		viewMeta = append(viewMeta, "Full body")
	}
	lines = append(lines, renderTabs(m.activeBox, m.counts, strings.Join(viewMeta, " · "), m.width))

	// 3) Top divider
	lines = append(lines, renderHairline(m.width))

	if m.showHelp {
		return m.renderHelp(lines)
	}

	// 4) List rows (or empty state)
	lines = append(lines, m.listBlock()...)

	// 5) Draft preview section
	if m.layout == layoutListFull {
		// Full-list layout renders no body area.
	} else if m.selectedIdx >= 0 && m.selectedIdx < len(m.drafts) {
		d := m.drafts[m.selectedIdx]
		if m.layout == layoutNormal {
			lines = append(lines, renderHairline(m.width))
		}

		scrollHint := formatScrollHint(m.viewport.ScrollPercent(), m.viewport.TotalLineCount(), m.viewport.Height)
		leftSec := styleBodySection.Render("Reply") + " " + styleBodyMetaLabel.Render(fmt.Sprintf("%d/%d%s%s", m.items[m.selectedIdx].Ordinal, len(m.all), scrollHint, m.autosendBodyNote(d)))
		rightTarget := ""
		if d.Meta.Channel != "" {
			chKind := d.Meta.Channel
			if d.Meta.ThreadTS != "" {
				chKind += " · thread"
			}
			rightTarget = styleBodyMetaValue.Render(chKind)
		}
		lines = append(lines, renderHeaderRow(leftSec, rightTarget, m.width))
		lines = append(lines, m.viewport.View())
	} else {
		for i := 0; i < m.viewport.Height; i++ {
			lines = append(lines, "")
		}
	}

	// 6) Footer: hairline + status + single-line shortcuts
	lines = append(lines, renderHairline(m.width))
	lines = append(lines, renderStatusLine(m.footerStatus(), m.width))
	lines = append(lines, renderSingleLineShortcuts(m.shortcutItems(), m.width))

	return strings.Join(lines, "\n")
}

func (m model) renderHelp(headerLines []string) string {
	leftGroups := []shortcutGroup{
		{
			title: "Navigation",
			entries: []shortcutEntry{
				{key: "↑ / k / p", desc: "Previous"},
				{key: "↓ / j / n", desc: "Next"},
				{key: "1–9", desc: "Jump to #N"},
				{key: "tab / ←→", desc: "Switch status tab"},
				{key: "pgup / ^u", desc: "Page up"},
				{key: "pgdn / ^d", desc: "Page down"},
				{key: "J / K", desc: "Scroll one line"},
				{key: "g / G", desc: "Body top / bottom"},
				{key: "q / ^c", desc: "Quit"},
			},
		},
		{
			title: "Reminders / auto-send",
			entries: []shortcutEntry{
				{key: "N", desc: "Reminders on / off"},
				{key: "i", desc: "Cycle interval"},
				{key: "a", desc: "Auto-send this person"},
				{key: "A", desc: "Auto-send this channel"},
			},
		},
	}
	rightGroups := []shortcutGroup{
		{
			title: "Draft actions",
			entries: []shortcutEntry{
				{key: "s", desc: "Send current draft"},
				{key: "x", desc: "Skip (mark skipped)"},
				{key: "e", desc: "Edit in editor"},
				{key: "V", desc: "View full text in bat"},
				{key: "o", desc: "Open source message"},
			},
		},
		{
			title: "View",
			entries: []shortcutEntry{
				{key: "/", desc: "Search (Esc clears)"},
				{key: "m", desc: "Cycle grouping"},
				{key: "z", desc: "Cycle layout"},
				{key: "v", desc: "Toggle full body"},
				{key: "T", desc: "Cycle theme"},
				{key: "r", desc: "Refresh"},
				{key: "?", desc: "Toggle shortcuts"},
			},
		},
	}

	bodyHeight := max(1, m.height-len(headerLines)-2)
	note := "More auto-send: autopilot.sh autosend add all · autosend delay 2m"
	body := renderHelpColumns(leftGroups, rightGroups, note, m.width, bodyHeight)

	lines := append(headerLines, body...)
	lines = append(lines, renderHairline(m.width))
	lines = append(lines, renderSingleLineShortcuts(m.shortcutItems(), m.width))
	return strings.Join(lines, "\n")
}

func (m model) renderConfirm() string {
	boxW := min(max(24, m.width-4), 56)
	content := strings.Join([]string{
		styleConfirmHead.Render("Confirm"),
		"",
		styleRowTitle.Render(m.confirmTitle),
		"",
		styleKeyName.Render("y") + " " + styleKeyDesc.Render("confirm") + styleKeySep.Render(" · ") + styleKeyDesc.Render("any other key cancels"),
	}, "\n")
	box := styleConfirmBox.Width(boxW).Render(content)
	return lipgloss.Place(m.width, m.height, lipgloss.Center, lipgloss.Center, box)
}

func sendDraftCmd(store *Store, d Draft) tea.Cmd {
	return func() tea.Msg {
		sent, err := store.SendDraft(d.ID)
		if err != nil {
			return sendResultMsg{draftID: d.ID, to: d.Meta.To, err: err}
		}
		return sendResultMsg{draftID: sent.ID, to: sent.Meta.To}
	}
}

func openURLCmd(url string) tea.Cmd {
	return func() tea.Msg {
		opener := "open"
		if runtime.GOOS == "linux" {
			opener = "xdg-open"
		}
		err := exec.Command(opener, url).Run()
		return openURLResultMsg{err: err}
	}
}

func writeTempDraftMarkdown(d Draft) (string, error) {
	f, err := os.CreateTemp("", "slack-draft-*.md")
	if err != nil {
		return "", err
	}
	path := f.Name()
	if _, err := f.WriteString(d.RenderMarkdown()); err != nil {
		_ = f.Close()
		_ = os.Remove(path)
		return "", err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(path)
		return "", err
	}
	return path, nil
}

func viewFullCmd(d Draft) (tea.Cmd, error) {
	tmp, err := writeTempDraftMarkdown(d)
	if err != nil {
		return nil, err
	}
	var cmd *exec.Cmd
	if _, err := exec.LookPath("bat"); err == nil {
		cmd = exec.Command("bat", "--style=plain", "--paging=always", "--color=always", "-l", "md", tmp)
	} else {
		cmd = exec.Command("less", tmp)
	}
	return tea.ExecProcess(cmd, func(err error) tea.Msg {
		return execFinishedMsg{action: "view", draftID: d.ID, tempFile: tmp, err: err}
	}), nil
}

func editDraftCmd(d Draft) (tea.Cmd, error) {
	tmp, err := writeTempDraftMarkdown(d)
	if err != nil {
		return nil, err
	}
	editor := os.Getenv("VISUAL")
	if editor == "" {
		editor = os.Getenv("EDITOR")
	}
	if editor == "" {
		if _, err := exec.LookPath("nvim"); err == nil {
			editor = "nvim"
		} else {
			editor = "vi"
		}
	}
	parts := strings.Fields(editor)
	args := append(parts[1:], tmp)
	cmd := exec.Command(parts[0], args...)
	return tea.ExecProcess(cmd, func(err error) tea.Msg {
		return execFinishedMsg{action: "edit", draftID: d.ID, tempFile: tmp, origBody: d.Body, err: err}
	}), nil
}
