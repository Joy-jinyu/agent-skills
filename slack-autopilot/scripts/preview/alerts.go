package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"
)

const (
	stateAlerts = "alerts"
	// alertStyleWindow stays on screen until it is dismissed and needs no macOS permission; alertStyleBanner is a
	// Notification Center banner, which macOS hides after a few seconds unless the user made it persistent.
	alertStyleWindow = "window"
	alertStyleBanner = "banner"
	clockLayout      = "15:04"
)

// alertDesigns are the window's layouts, drawn in scripts/notifier/designs.swift; the first is the default.
var alertDesigns = []string{"call", "system", "bar", "slack", "solid", "cards"}

type alertPerson struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// alertSettings says which incoming messages alert the user, how, and when. Alerts are opt-in.
type alertSettings struct {
	Enabled   bool   `json:"enabled"`
	Style     string `json:"style"`
	Design    string `json:"design"` // the window's layout, one of alertDesigns
	DM        bool   `json:"dm"`
	Mention   bool   `json:"mention"`
	Broadcast bool   `json:"broadcast"`
	// People limits alerts to messages from these users; empty means everyone.
	People []alertPerson `json:"people"`
	// Scheduled limits alerts to Days (1 Monday … 7 Sunday) between From and To, local time. A message that arrives
	// outside waits, and alerts when the next window starts if it is still unread.
	Scheduled bool   `json:"scheduled"`
	Days      []int  `json:"days"`
	From      string `json:"from"`
	To        string `json:"to"`
	// ListenerDown also alerts when the listener has been down for listenerDownAfter without a deliberate stop.
	ListenerDown bool `json:"listener_down"`
}

func defaultAlertSettings() alertSettings {
	return alertSettings{Style: alertStyleWindow, Design: alertDesigns[0], DM: true, Mention: true, People: []alertPerson{},
		Days: []int{1, 2, 3, 4, 5}, From: "09:00", To: "20:00", ListenerDown: true}
}

// normalized writes the times as HH:MM, which open compares as text.
func (a alertSettings) normalized() (alertSettings, error) {
	for _, v := range []*string{&a.From, &a.To} {
		t, err := time.Parse(clockLayout, *v)
		if err != nil {
			return a, fmt.Errorf("invalid time %q", *v)
		}
		*v = t.Format(clockLayout)
	}
	return a, nil
}

func (a alertSettings) validate() error {
	if a.Style != alertStyleWindow && a.Style != alertStyleBanner {
		return fmt.Errorf("unknown alert style %q", a.Style)
	}
	if !slices.Contains(alertDesigns, a.Design) {
		return fmt.Errorf("unknown alert design %q", a.Design)
	}
	for _, p := range a.People {
		if !reUserID.MatchString(p.ID) {
			return fmt.Errorf("invalid Slack user ID %q", p.ID)
		}
	}
	for _, d := range a.Days {
		if d < 1 || d > 7 {
			return fmt.Errorf("invalid weekday %d", d)
		}
	}
	if a.Scheduled && len(a.Days) == 0 {
		return errors.New("pick at least one day")
	}
	if a.Scheduled && a.From == a.To {
		return errors.New("the start and end time are the same")
	}
	return nil
}

// open reports whether alerts may show at now. A window whose end is before its start runs past midnight and
// belongs to the day it starts on.
func (a alertSettings) open(now time.Time) bool {
	if !a.Scheduled {
		return true
	}
	day := (int(now.Weekday())+6)%7 + 1
	clock := now.Format(clockLayout)
	if a.From <= a.To {
		return slices.Contains(a.Days, day) && clock >= a.From && clock < a.To
	}
	yesterday := (day+5)%7 + 1
	return (slices.Contains(a.Days, day) && clock >= a.From) || (slices.Contains(a.Days, yesterday) && clock < a.To)
}

func (a alertSettings) wants(m Message) bool {
	kinds := map[string]bool{messageDM: a.DM, messageMention: a.Mention, messageBroadcast: a.Broadcast}
	if !a.Enabled || !kinds[m.Kind] {
		return false
	}
	return len(a.People) == 0 || slices.ContainsFunc(a.People, func(p alertPerson) bool { return p.ID == m.User })
}

func (s *Store) AlertSettings() (alertSettings, error) {
	a := defaultAlertSettings()
	raw, err := s.GetState(stateAlerts)
	if err != nil || raw == "" {
		return a, err
	}
	if err := json.Unmarshal([]byte(raw), &a); err != nil {
		return defaultAlertSettings(), fmt.Errorf("invalid saved alert settings: %w", err)
	}
	return a, nil
}

func (s *Store) SetAlertSettings(a alertSettings) error {
	a, err := a.normalized()
	if err != nil {
		return err
	}
	if err := a.validate(); err != nil {
		return err
	}
	raw, err := json.Marshal(a)
	if err != nil {
		return err
	}
	return s.SetState(stateAlerts, string(raw))
}

// SettleAlerts decides every undecided message under a and returns the ones that now alert. Outside the schedule
// the wanted ones stay undecided until it opens. Messages already alerting stop when a no longer wants them.
func (s *Store) SettleAlerts(a alertSettings, now time.Time) ([]Message, error) {
	alerting, err := s.unreadWithAlert(alertOn)
	if err != nil {
		return nil, err
	}
	for _, m := range alerting {
		if !a.wants(m) {
			if err := s.setMessageAlert(alertQuiet, m.ID); err != nil {
				return nil, err
			}
		}
	}
	msgs, err := s.unreadWithAlert(alertUndecided)
	if err != nil {
		return nil, err
	}
	var started []Message
	for _, m := range msgs {
		state := alertQuiet
		if a.wants(m) {
			if !a.open(now) {
				continue
			}
			state = alertOn
			started = append(started, m)
		}
		if err := s.setMessageAlert(state, m.ID); err != nil {
			return started, err
		}
	}
	return started, nil
}
