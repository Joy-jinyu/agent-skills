package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	alertTick = time.Second
	// listenerDownAfter is longer than the stop and restart of a routine renewal and slackctl's own reconnects.
	listenerDownAfter = 2 * time.Minute
	// Ids of the alert window's items that are no message.
	alertItemListener = "listener"
	alertItemTest     = "test"

	alertTextRunes  = 700
	plainAlertItems = 4
	alertWindowFile = "alert-window.json"
	// notifierUnavailable is notifier.sh's exit code when the native app cannot run here.
	notifierUnavailable = 1
)

// alertItem is one entry of the alert window; scripts/notifier/notifier.swift reads this JSON.
type alertItem struct {
	ID    string `json:"id"`
	Who   string `json:"who"`
	Place string `json:"place"`
	Time  string `json:"time"`
	Text  string `json:"text"`
}

type alertWindow struct {
	Title string      `json:"title"`
	Items []alertItem `json:"items"`
	Read  string      `json:"read"`
	Look  webLook     `json:"look"`
	More  string      `json:"more"` // "%d" stands for the number of items that do not fit
}

type alertResult struct {
	ids []string // what the user acknowledged; empty when the window closed by itself
	err error
}

// alerter shows incoming messages on the desktop. It runs in the web server, on one goroutine (see run); only the
// fields under mu are read by request handlers.
type alerter struct {
	store   *Store
	root    string
	scripts string // directory of notifier.sh; empty when unknown

	open     bool   // an alert window is on screen
	shown    []byte // its current file content
	results  chan alertResult
	lookedUp map[string]bool // users and channels already asked for in this run
	downKey  string          // the outage being timed, and since when
	downAt   time.Time
	downDone string // the outage already dismissed

	mu      sync.Mutex
	test    bool
	lastErr string
}

func newAlerter(store *Store, root, scripts string) *alerter {
	return &alerter{store: store, root: root, scripts: scripts, results: make(chan alertResult, 1), lookedUp: map[string]bool{}}
}

func (a *alerter) requestTest() {
	a.mu.Lock()
	a.test = true
	a.mu.Unlock()
}

func (a *alerter) testing() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.test
}

func (a *alerter) lastError() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.lastErr
}

func (a *alerter) setError(err error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.lastErr = ""
	if err != nil {
		a.lastErr = err.Error()
	}
}

func (a *alerter) clearTest() {
	a.mu.Lock()
	a.test = false
	a.mu.Unlock()
}

func (a *alerter) run(stop <-chan struct{}) {
	ticker := time.NewTicker(alertTick)
	defer ticker.Stop()
	defer os.Remove(filepath.Join(a.root, alertWindowFile))
	for {
		select {
		case <-stop:
			return
		case res := <-a.results:
			a.closed(res)
		case <-ticker.C:
			if err := a.step(time.Now()); err != nil {
				a.setError(err)
			}
		}
	}
}

func (a *alerter) step(now time.Time) error {
	_ = applyStoredLanguage(a.store)
	cfg, err := a.store.AlertSettings()
	if err != nil {
		return err
	}
	if err := a.lookupNames(); err != nil {
		return err
	}
	started, err := a.store.SettleAlerts(cfg, now)
	if err != nil {
		return err
	}
	if len(started) > 0 {
		a.setError(nil)
	}
	outage := a.outage(cfg, now)
	if cfg.Style == alertStyleWindow {
		items, err := a.items(outage, now)
		if err != nil {
			return err
		}
		return a.updateWindow(items)
	}
	if a.open {
		// The style was changed while a window is up: close it first, then its messages come as banners.
		return a.updateWindow([]alertItem{})
	}
	return a.banners(outage, now)
}

// lookupNames fills the name caches for unread messages, asking Slack once per unknown user and channel list.
func (a *alerter) lookupNames() error {
	msgs, err := a.store.unreadWithAlert(alertUndecided)
	if err != nil || len(msgs) == 0 {
		return err
	}
	known, err := a.store.UserNames()
	if err != nil {
		return err
	}
	for _, m := range msgs {
		ids := []string{m.User}
		for _, match := range reMentionedID.FindAllStringSubmatch(m.Text, -1) {
			ids = append(ids, match[1])
		}
		for _, id := range ids {
			if id == "" || known[id] != "" || a.lookedUp[id] {
				continue
			}
			a.lookedUp[id] = true
			// An unknown name is no reason to hold the alert back: the ID is shown instead.
			if name, err := lookupUserName(id); err == nil {
				if err := a.store.SetUserName(id, name); err != nil {
					return err
				}
			}
		}
		if m.ChannelName == "" && namedChannel(m.Channel) && !a.lookedUp[m.Channel] {
			a.lookedUp[m.Channel] = true
			if names, err := listChannelNames(); err == nil {
				if err := a.store.SetChannelNames(names); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// outage returns the alert for a listener that went down without a deliberate stop (`listen checked --clear`).
func (a *alerter) outage(cfg alertSettings, now time.Time) *alertItem {
	st, err := a.store.ListenStatus()
	if err != nil || !cfg.Enabled || !cfg.ListenerDown || st.LastChecked == "" ||
		st.EffectiveState == listenConnected || st.EffectiveState == listenUnknown {
		a.downKey = ""
		if st.EffectiveState == listenConnected {
			a.downDone = ""
		}
		return nil
	}
	key := st.DownSince + " " + st.LastChecked
	if key != a.downKey {
		a.downKey, a.downAt = key, now
	}
	if now.Sub(a.downAt) < listenerDownAfter || key == a.downDone || !cfg.open(now) {
		return nil
	}
	return &alertItem{ID: alertItemListener, Who: T("web.alert.down"), Text: joinLines(st.shownDetail(), T("web.alert.downHelp"))}
}

func messagePlace(m Message) string {
	switch {
	case m.Kind == messageDM:
		return T("kind.dm")
	case m.ChannelName != "":
		return "#" + m.ChannelName
	}
	return T("kind.channel")
}

// slackClock is a message's ts as local wall-clock time.
func slackClock(ts string, now time.Time) string {
	sec, err := strconv.ParseFloat(ts, 64)
	if err != nil {
		return ""
	}
	return clockText(time.Unix(int64(sec), 0), now, false)
}

func (a *alerter) items(outage *alertItem, now time.Time) ([]alertItem, error) {
	msgs, err := a.store.unreadWithAlert(alertOn)
	if err != nil {
		return nil, err
	}
	users, err := a.store.UserNames()
	if err != nil {
		return nil, err
	}
	items := []alertItem{}
	if outage != nil {
		items = append(items, *outage)
	}
	if a.testing() {
		items = append(items, alertItem{ID: alertItemTest, Who: T("web.alert.testWho"), Text: T("web.alert.testText")})
	}
	// Newest first: the window shows the top few and counts the rest.
	slices.Reverse(msgs)
	for _, m := range msgs {
		items = append(items, alertItem{ID: strconv.FormatInt(m.ID, 10),
			Who: fallback(m.UserName, m.User), Place: messagePlace(m), Time: slackClock(m.TS, now),
			Text: clipRunes(plainText(m.Text, users), alertTextRunes)})
	}
	return items, nil
}

// updateWindow keeps the one alert window in step with the unread alerting messages: it opens it, rewrites its file
// while it is open, and an empty list closes it.
func (a *alerter) updateWindow(items []alertItem) error {
	if len(items) == 0 && !a.open {
		return nil
	}
	title := T("web.alert.title")
	if len(items) > 1 {
		title = T("web.alert.titleN", len(items))
	}
	look, err := a.store.WebLook()
	if err != nil {
		return err
	}
	w := alertWindow{Look: look, Title: title, Items: items, Read: T("web.alert.read"), More: T("web.alert.more")}
	raw, err := json.Marshal(w)
	if err != nil {
		return err
	}
	if a.open && bytes.Equal(raw, a.shown) {
		return nil
	}
	path := filepath.Join(a.root, alertWindowFile)
	if err := writeFileAtomic(path, raw); err != nil {
		return err
	}
	a.shown = raw
	if !a.open {
		a.open = true
		go func() { a.results <- showAlertWindow(a.scripts, path, w) }()
	}
	return nil
}

// closed marks what the user acknowledged in the window as read.
func (a *alerter) closed(res alertResult) {
	a.open, a.shown = false, nil
	if res.err != nil {
		// Nothing can be shown here. Give up on these alerts instead of trying again every second; the messages stay
		// unread and the page shows the error.
		a.setError(res.err)
		a.clearTest()
		a.downDone = a.downKey
		msgs, err := a.store.unreadWithAlert(alertOn)
		if err != nil {
			return
		}
		for _, m := range msgs {
			_ = a.store.setMessageAlert(alertDone, m.ID)
		}
		return
	}
	var ids []int64
	for _, id := range res.ids {
		switch id {
		case alertItemTest:
			a.clearTest()
		case alertItemListener:
			a.downDone = a.downKey
		default:
			if n, err := strconv.ParseInt(id, 10, 64); err == nil {
				ids = append(ids, n)
			}
		}
	}
	if err := a.store.SetMessagesRead(true, ids...); err != nil {
		a.setError(err)
	}
}

// shownAsBanner ends an item's alert; unlike an acknowledged one, its message stays unread.
func (a *alerter) shownAsBanner(id string) error {
	if n, err := strconv.ParseInt(id, 10, 64); err == nil {
		return a.store.setMessageAlert(alertDone, n)
	}
	a.closed(alertResult{ids: []string{id}})
	return nil
}

func (a *alerter) banners(outage *alertItem, now time.Time) error {
	items, err := a.items(outage, now)
	if err != nil {
		return err
	}
	slices.Reverse(items)
	for _, it := range items {
		if err := showBanner(a.scripts, a.root, it); err != nil {
			a.closed(alertResult{err: err})
			return nil
		}
		if err := a.shownAsBanner(it.ID); err != nil {
			return err
		}
	}
	return nil
}

func notifierCmd(scripts string, args ...string) *exec.Cmd {
	return exec.Command("bash", append([]string{filepath.Join(scripts, "notifier.sh")}, args...)...)
}

// showAlertWindow blocks until the window closes. Without the native app it uses a plain macOS alert, which stays up
// too but cannot change while it is open.
func showAlertWindow(scripts, path string, w alertWindow) alertResult {
	if runtime.GOOS != "darwin" {
		return alertResult{err: errors.New(T("web.alert.unsupported"))}
	}
	if scripts != "" {
		out, err := notifierCmd(scripts, "window", path).Output()
		var exit *exec.ExitError
		if err == nil {
			return alertResult{ids: strings.Fields(string(out))}
		}
		if !errors.As(err, &exit) || exit.ExitCode() != notifierUnavailable {
			return alertResult{err: fmt.Errorf("alert window: %w", err)}
		}
	}
	var ids, lines []string
	// What does not fit comes up in the next alert.
	for _, it := range w.Items[:min(len(w.Items), plainAlertItems)] {
		ids = append(ids, it.ID)
		lines = append(lines, joinMeta(it.Who, it.Place)+"\n"+it.Text)
	}
	// Texts go in as arguments, never into the script, so they cannot inject AppleScript.
	_, err := exec.Command("osascript", "-e", "on run argv",
		"-e", "display alert (item 1 of argv) message (item 2 of argv) as critical buttons {item 3 of argv}", "-e", "end run",
		w.Title, strings.Join(lines, "\n\n"), w.Read).Output()
	if err != nil {
		return alertResult{err: fmt.Errorf("osascript alert: %w", err)}
	}
	return alertResult{ids: ids}
}

func showBanner(scripts, root string, it alertItem) error {
	if runtime.GOOS != "darwin" {
		return errors.New(T("web.alert.unsupported"))
	}
	text := clipRunes(strings.Join(strings.Fields(it.Text), " "), cardPreviewRunes)
	if scripts != "" {
		click, err := webOpenCommand(root, "messages")
		if err != nil {
			return err
		}
		if notifierCmd(scripts, "send", joinMeta(it.Who, it.Place), "", text, "message-"+it.ID, click).Run() == nil {
			return nil
		}
	}
	if err := exec.Command("osascript", "-e", "on run argv", "-e", "display notification (item 2 of argv) with title (item 1 of argv)",
		"-e", "end run", joinMeta(it.Who, it.Place), text).Run(); err != nil {
		return fmt.Errorf("osascript notification: %w", err)
	}
	return nil
}

// notifierInfo is the native app's notification permission, as `notifier.sh status` prints it.
type notifierInfo struct {
	Supported bool `json:"supported"`
	// Authorization is notDetermined, denied, authorized or provisional.
	Authorization string `json:"authorization"`
	// Style is none, banner or alert (stays until dismissed; only the user can choose it, in System Settings).
	Style string `json:"style"`
}

func readNotifierInfo(scripts, action string) notifierInfo {
	var info notifierInfo
	if runtime.GOOS != "darwin" || scripts == "" {
		return info
	}
	out, err := notifierCmd(scripts, action).Output()
	if err != nil || json.Unmarshal(out, &info) != nil {
		return notifierInfo{}
	}
	return info
}
