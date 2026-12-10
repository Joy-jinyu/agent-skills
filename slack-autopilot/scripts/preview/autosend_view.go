package main

import (
	"errors"
	"strings"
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
		m.status = "✕ " + T("status.loadAutosendFailed", err)
		return
	}
	m.autosend = cfg
}

// toggleAutosendRule adds or removes the person (kind "user") or channel rule for the selected draft.
// A DM draft without a user ID first looks up who the DM is with (drafts added before auto-send carry none).
func (m *model) toggleAutosendRule(kind string) tea.Cmd {
	d, ok := m.currentDraft()
	if !ok {
		return nil
	}
	if kind == "user" && d.Meta.RecipientUser == "" {
		if !strings.HasPrefix(d.Meta.Channel, "D") {
			m.status = T("status.noUserID")
			return nil
		}
		if m.dmLookup == d.ID {
			return nil
		}
		m.dmLookup = d.ID
		m.status = T("status.lookingUpDM")
		id, channel := d.ID, d.Meta.Channel
		return func() tea.Msg {
			user, err := lookupDMPartner(channel)
			return dmPartnerMsg{draftID: id, user: user, err: err}
		}
	}
	if kind == "channel" {
		if d.Meta.Channel == "" {
			m.status = T("status.noChannel")
			return nil
		}
		m.toggleRule(kind, d.Meta.Channel, T("rule.channel", d.Meta.Channel), d.Meta.To)
		return nil
	}
	m.toggleRule(kind, d.Meta.RecipientUser, fallback(d.Meta.To, d.Meta.RecipientUser), d.Meta.To)
	return nil
}

type dmPartnerMsg struct {
	draftID, user string
	err           error
}

// applyDMPartner saves the looked-up user on the draft, then turns that person's rule on (never off: the user
// could not see whether the person already had a rule before the lookup).
func (m *model) applyDMPartner(msg dmPartnerMsg) {
	if m.dmLookup == msg.draftID {
		m.dmLookup = ""
	}
	if errors.Is(msg.err, errNoDMPartner) {
		m.status = "✕ " + T("status.dmNoPartner")
		return
	}
	if msg.err != nil {
		m.status = "✕ " + T("status.dmLookupFailed", msg.err)
		return
	}
	d, changes, err := m.store.SetRecipientUser(msg.draftID, msg.user)
	if err != nil {
		m.status = "✕ " + T("status.saveUserIDFailed", err)
		return
	}
	m.setRule("user", d.Meta.RecipientUser, fallback(d.Meta.To, d.Meta.RecipientUser), d.Meta.To, true)
	// The rule already existed: saving the ID is what started this draft's countdown, so report it.
	if note := changes.note(m.autosend.delay); note != "" && strings.HasPrefix(m.status, "✓ ") {
		m.status += " · " + note
	}
}

// toggleRule adds the rule if missing, otherwise removes it, and reports the result in the status line.
func (m *model) toggleRule(kind, target, name, label string) {
	m.setRule(kind, target, name, label, false)
}

// setRule toggles the rule, or with onlyAdd keeps an existing rule as it is.
func (m *model) setRule(kind, target, name, label string, onlyAdd bool) {
	m.syncAutosend()
	exists := false
	for _, r := range m.autosend.rules {
		if r.Kind == kind && r.Target == target {
			exists = true
		}
	}
	if exists && onlyAdd {
		m.status = "✓ " + T("status.autoAlreadyOn", name)
		m.reloadDrafts(false)
		return
	}
	var err error
	var changes countdownChanges
	if exists {
		changes, err = m.store.RemoveAutosendRule(kind, target)
	} else {
		changes, err = m.store.AddAutosendRule(kind, target, label)
	}
	switch {
	case err != nil:
		m.status = "✕ " + T("status.saveRuleFailed", err)
	case exists:
		m.status = "✓ " + T("status.autoOffFor", name)
		if note := changes.note(m.autosend.delay); note != "" {
			m.status += " · " + note
		}
	case !m.autosend.enabled:
		m.status = "✓ " + T("status.ruleSavedButOff", name)
	default:
		m.status = "✓ " + T("status.autoOnFor", name)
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
		return T("header.autoOff")
	case n == 1:
		return T("header.autoOneRule", secs(m.autosend.delay))
	}
	return T("header.autoRules", n, secs(m.autosend.delay))
}

// autoSendBadge is the countdown shown on a pending row, e.g. "⏱ 42s", or the warning on a draft stuck mid-send.
func autoSendBadge(d Draft, now time.Time) string {
	if d.Status == "sending" {
		if sendingStuck(d, now) {
			return "⚠ " + T("badge.stuck")
		}
		return "⏳ " + T("badge.sending")
	}
	if d.Status != "pending" {
		return ""
	}
	left, ok := secondsUntil(d.AutoSendAt, now)
	if !ok {
		return ""
	}
	if left == 0 {
		return "⏱ " + T("badge.due")
	}
	return "⏱ " + secs(left)
}

// autosendBodyNote is appended to the body header of a draft that is counting down.
func (m model) autosendBodyNote(d Draft) string {
	left, ok := secondsUntil(d.AutoSendAt, time.Now())
	if !ok || d.Status != "pending" {
		return ""
	}
	note := " · " + T("body.autoSendIn", secs(left))
	if r, ok := m.autosend.matchingRule(d); ok {
		note += " · " + r.describeLocal()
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
		m.status = "✕ " + T("status.cancelAutoFailed", err)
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
		m.status = "✕ " + T("status.stillSending", secs(claimAge(d, now)))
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
			m.status = "✓ " + T("status.autoSent", r.To)
		case autoSendStale:
			m.status = T("status.autoExpired", r.To)
		case autoSendUncertain:
			m.status = "✕ " + T("status.autoUncertain", r.To)
		case autoSendUnrecorded:
			m.status = "✕ " + T("status.autoUnrecorded", r.To)
		default:
			m.status = "✕ " + T("status.autoFailedFor", r.To, r.Error)
		}
	}
	if msg.err != nil {
		m.status = "✕ " + T("status.autoFailed", msg.err)
	}
	if len(msg.results) > 0 || msg.err != nil {
		m.reloadDrafts(true)
	}
}
