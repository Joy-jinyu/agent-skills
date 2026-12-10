package main

import (
	"fmt"
	"time"

	tea "github.com/charmbracelet/bubbletea"
)

type autoSentMsg struct {
	results []autoSendResult
	err     error
}

// syncAutosend re-reads auto-send settings; the CLI or another session may have changed them.
func (m *model) syncAutosend() {
	cfg, err := m.store.AutosendConfig()
	if err != nil {
		m.status = fmt.Sprintf("✕ Failed to load auto-send settings: %v", err)
		return
	}
	m.autosend = cfg
}

// toggleAutosendRule adds or removes the person (kind "user") or channel rule for the selected draft.
func (m *model) toggleAutosendRule(kind string) {
	d, ok := m.currentDraft()
	if !ok {
		return
	}
	target, name := d.Meta.RecipientUser, fallback(d.Meta.To, d.Meta.RecipientUser)
	if kind == "channel" {
		target, name = d.Meta.Channel, "channel "+d.Meta.Channel
	}
	if target == "" {
		m.status = "This draft has no user ID"
		if kind == "channel" {
			m.status = "This draft has no channel"
		}
		return
	}
	m.syncAutosend()
	exists := false
	for _, r := range m.autosend.rules {
		if r.Kind == kind && r.Target == target {
			exists = true
		}
	}
	var err error
	var changes countdownChanges
	if exists {
		changes, err = m.store.RemoveAutosendRule(kind, target)
	} else {
		changes, err = m.store.AddAutosendRule(kind, target, d.Meta.To)
	}
	switch {
	case err != nil:
		m.status = fmt.Sprintf("✕ Failed to save auto-send rule: %v", err)
	case exists:
		m.status = "✓ Auto-send off for " + name
		if note := changes.note(m.autosend.delay); note != "" {
			m.status += " · " + note
		}
	case !m.autosend.enabled:
		m.status = "✓ Auto-send rule saved for " + name + ", but auto-send is off (autosend on to enable)"
	default:
		m.status = "✓ Auto-send on for " + name
		if note := changes.note(m.autosend.delay); note != "" {
			m.status += " · " + note
		}
	}
	m.reloadDrafts(false)
}

// autosendLabel is the header summary; empty when no rule exists, since nothing is sent automatically then.
func (m model) autosendLabel() string {
	n := len(m.autosend.rules)
	switch {
	case n == 0:
		return ""
	case !m.autosend.enabled:
		return "Auto-send off"
	case n == 1:
		return fmt.Sprintf("Auto-send 1 rule · %ds", m.autosend.delay)
	}
	return fmt.Sprintf("Auto-send %d rules · %ds", n, m.autosend.delay)
}

// autoSendBadge is the countdown shown on a pending row, e.g. "⏱ 42s", or the warning on a draft stuck mid-send.
func autoSendBadge(d Draft, now time.Time) string {
	if d.Status == "sending" {
		if sendingStuck(d, now) {
			return "⚠ sending — check Slack"
		}
		return "⏳ sending…"
	}
	if d.Status != "pending" {
		return ""
	}
	left, ok := secondsUntil(d.AutoSendAt, now)
	if !ok {
		return ""
	}
	if left == 0 {
		return "⏱ due"
	}
	return fmt.Sprintf("⏱ %ds", left)
}

// autosendBodyNote is appended to the body header of a draft that is counting down.
func (m model) autosendBodyNote(d Draft) string {
	left, ok := secondsUntil(d.AutoSendAt, time.Now())
	if !ok || d.Status != "pending" {
		return ""
	}
	note := fmt.Sprintf(" · Auto-send in %ds", left)
	if r, ok := m.autosend.matchingRule(d); ok {
		note += " · " + r.describe()
	}
	return note
}

func (m model) hasCountdown() bool {
	if m.activeBox != boxPending {
		return false
	}
	for _, d := range m.all {
		if d.Status == "pending" && d.AutoSendAt != "" {
			return true
		}
	}
	return false
}

// holdAutoSend stops the draft's countdown before the user acts on it. pending is false when the draft has left
// Pending meanwhile; held reports a countdown was running; ok is false when the cancel failed (status line says so).
func (m *model) holdAutoSend(d Draft) (pending, held, ok bool) {
	pending, held, err := m.store.CancelAutoSend(d.ID)
	if err != nil {
		m.status = fmt.Sprintf("✕ Failed to cancel auto-send: %v", err)
		return false, false, false
	}
	return pending, held, true
}

// refuseSending flashes why a 'sending' row cannot be acted on and reports whether it did.
func (m *model) refuseSending(d Draft, stuckHint string) bool {
	if d.Status != "sending" {
		return false
	}
	now := time.Now()
	if !sendingStuck(d, now) {
		m.status = "✕ " + stillSendingError(d, now).Error()
		return true
	}
	if stuckHint == "" {
		return false
	}
	m.status = stuckHint
	return true
}

// nextTick ticks every second while a countdown is on screen, otherwise at the slow sync rate.
func (m model) nextTick() tea.Cmd {
	if m.hasCountdown() {
		return tea.Tick(time.Second, func(t time.Time) tea.Msg { return tickMsg(t) })
	}
	return slowSyncTick()
}

// sendDueCmd lets the console send due drafts itself, so auto-send works without review-nag.sh.
func (m *model) sendDueCmd() tea.Cmd {
	if m.autoSending {
		return nil
	}
	m.autoSending = true
	store := m.store
	return func() tea.Msg {
		results, err := store.SendDueDrafts(time.Now())
		return autoSentMsg{results: results, err: err}
	}
}

func (m *model) applyAutoSent(msg autoSentMsg) {
	m.autoSending = false
	for _, r := range msg.results {
		switch r.Status {
		case autoSendSent:
			m.status = "✓ Auto-sent to " + r.To
		case autoSendStale:
			m.status = "Auto-send expired for " + r.To + " (overdue, not sent) · review it"
		case autoSendUncertain:
			m.status = "✕ Send to " + r.To + " uncertain — check Slack"
		case autoSendUnrecorded:
			m.status = "✕ Auto-sent to " + r.To + " but not recorded — check Slack"
		default:
			m.status = fmt.Sprintf("✕ Auto-send to %s failed: %s", r.To, r.Error)
		}
	}
	if msg.err != nil {
		m.status = fmt.Sprintf("✕ Auto-send failed: %v", msg.err)
	}
	if len(msg.results) > 0 || msg.err != nil {
		m.reloadDrafts(true)
	}
}
