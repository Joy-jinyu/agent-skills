package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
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

	// nameHold is how long new alerts wait for the names in them; after that they show IDs until the names arrive.
	nameHold = 5 * time.Second
	// nameRetry is when a name whose lookup failed is asked for again.
	nameRetry = 5 * time.Minute
	// maxBanners is how many banners go out at once; more messages than that become one summary.
	maxBanners = 4
	pruneEvery = time.Hour
)

// alertItem is one entry of the alert window; scripts/notifier/designs.swift reads this JSON.
type alertItem struct {
	ID    string `json:"id"`
	Who   string `json:"who"`
	Place string `json:"place"`
	Time  string `json:"time"`
	Text  string `json:"text"`
	Link  string `json:"link"` // opens the message in the Slack app; empty: nothing to open
	Web   string `json:"web"`  // the same in a browser, without the app
}

type alertWindow struct {
	Design  string      `json:"design"`
	Title   string      `json:"title"`
	Items   []alertItem `json:"items"`
	Read    string      `json:"read"`
	ReadAll string      `json:"readAll"`
	Open    string      `json:"open"`
	Look    webLook     `json:"look"`
	More    string      `json:"more"` // "%d" stands for the number of items that do not fit
}

type alertResult struct {
	ids    []string // what the user has just handled
	closed bool     // the window is gone
	err    error
}

// alerter shows incoming messages on the desktop. It runs in the web server, on one goroutine (see run); only the
// fields under mu are read by request handlers.
type alerter struct {
	store   *Store
	root    string
	scripts string // directory of notifier.sh; empty when unknown
	links   func(m Message) (app, web string)

	open     bool   // an alert window is on screen
	shown    []byte // its current file content
	results  chan alertResult
	askAfter map[string]time.Time      // when a user or channel without a name may be asked for again
	names    chan map[string]time.Time // gets the running lookup's additions to askAfter; nil: none runs
	held     time.Time                 // since when new alerts wait for names; zero: they do not (step resets it)
	pruned   time.Time
	failed   bool   // the last step failed, and lastErr says why
	downKey  string // the outage being timed, and since when
	downAt   time.Time
	downDone string // the outage already dismissed

	mu      sync.Mutex
	test    int // how many sample messages to show
	lastErr string
}

func newAlerter(store *Store, root, scripts string, links func(Message) (app, web string)) *alerter {
	return &alerter{store: store, root: root, scripts: scripts, links: links, results: make(chan alertResult, 1), askAfter: map[string]time.Time{}}
}

// maxTestItems is how many sample messages there are: as many as the window shows at once.
const maxTestItems = 4

func (a *alerter) requestTest(count int) {
	a.mu.Lock()
	a.test = min(max(count, 1), maxTestItems)
	a.mu.Unlock()
}

func (a *alerter) testing() int {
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
	a.test = 0
	a.mu.Unlock()
}

func (a *alerter) run(stop <-chan struct{}) {
	ticker := time.NewTicker(alertTick)
	defer ticker.Stop()
	defer a.closeWindow()
	var zone systemZone
	for {
		select {
		case <-stop:
			return
		case res := <-a.results:
			a.handle(res)
		case <-ticker.C:
			err := a.step(zone.now())
			if err != nil || a.failed {
				a.setError(err)
			}
			a.failed = err != nil
		}
	}
}

// closeWindow removes the alert window's file, which closes the window.
func (a *alerter) closeWindow() { _ = os.Remove(filepath.Join(a.root, alertWindowFile)) }

// systemZone follows the Mac's time zone, which Go reads only once per process: working hours must move with the user.
type systemZone struct {
	name string
	loc  *time.Location
}

func (z *systemZone) now() time.Time {
	now := time.Now()
	if _, fixed := os.LookupEnv("TZ"); fixed {
		return now
	}
	target, err := os.Readlink("/etc/localtime")
	_, name, ok := strings.Cut(target, "zoneinfo/")
	if err != nil || !ok {
		return now
	}
	if name != z.name || z.loc == nil {
		loc, err := time.LoadLocation(name)
		if err != nil {
			return now
		}
		z.name, z.loc = name, loc
	}
	return now.In(z.loc)
}

func (a *alerter) step(now time.Time) error {
	_ = applyStoredLanguage(a.store)
	cfg, err := a.store.AlertSettings()
	if err != nil {
		return err
	}
	if now.Sub(a.pruned) >= pruneEvery {
		if err := a.store.PruneMessages(now); err != nil {
			return err
		}
		a.pruned = now
	}
	wait, err := a.lookupNames(now)
	if err != nil {
		return err
	}
	if !wait {
		a.held = time.Time{}
		started, err := a.store.SettleAlerts(cfg, now)
		if err != nil {
			return err
		}
		if len(started) > 0 {
			a.setError(nil)
		}
	}
	outage := a.outage(cfg, now)
	if cfg.Style == alertStyleWindow {
		items, err := a.items(outage, now)
		if err != nil {
			return err
		}
		return a.updateWindow(cfg.Design, items)
	}
	if a.open {
		// The style was changed while a window is up: close it first, then its messages come as banners.
		return a.updateWindow(cfg.Design, []alertItem{})
	}
	return a.banners(outage, now)
}

// lookupNames has the names missing from unread messages looked up in the background, so a slow Slack never holds the
// alert loop. wait asks the caller to leave new messages undecided for now, at most nameHold.
func (a *alerter) lookupNames(now time.Time) (wait bool, err error) {
	select {
	case failed := <-a.names:
		maps.Copy(a.askAfter, failed)
		a.names = nil
	default:
	}
	if a.names == nil {
		users, channels, err := a.missingNames(now)
		if err != nil || len(users)+len(channels) == 0 {
			return false, err
		}
		names := make(chan map[string]time.Time, 1)
		a.names = names
		if a.held.IsZero() {
			a.held = now
		}
		go func() { names <- fetchNames(a.store, users, channels) }()
	}
	return now.Sub(a.held) < nameHold, nil
}

// missingNames lists the users and channels of unread messages that have no name yet and may be asked for now.
func (a *alerter) missingNames(now time.Time) (users, channels []string, err error) {
	msgs, err := a.store.ListMessages()
	if err != nil {
		return nil, nil, err
	}
	known, err := a.store.UserNames()
	if err != nil {
		return nil, nil, err
	}
	due := func(list []string, id string) bool {
		return id != "" && !slices.Contains(list, id) && !now.Before(a.askAfter[id])
	}
	for _, m := range msgs {
		if m.Read {
			continue
		}
		ids := []string{m.User}
		for _, match := range reMentionedID.FindAllStringSubmatch(m.Text, -1) {
			ids = append(ids, match[1])
		}
		for _, id := range ids {
			if known[id] == "" && due(users, id) {
				users = append(users, id)
			}
		}
		if m.ChannelName == "" && namedChannel(m.Channel) && due(channels, m.Channel) {
			channels = append(channels, m.Channel)
		}
	}
	return users, channels, nil
}

// fetchNames asks Slack for the names and stores them. It returns the IDs that have none and when to ask again.
func fetchNames(store *Store, users, channels []string) map[string]time.Time {
	failed := map[string]time.Time{}
	for _, id := range users {
		name, err := lookupUserName(id)
		if err == nil {
			err = store.SetUserName(id, name)
		}
		if err != nil || name == "" {
			failed[id] = time.Now().Add(nameRetry)
		}
	}
	if len(channels) > 0 {
		names, err := listChannelNames()
		if err == nil {
			err = store.SetChannelNames(names)
		}
		for _, id := range channels {
			if err != nil || names[id] == "" {
				failed[id] = time.Now().Add(nameRetry)
			}
		}
	}
	return failed
}

// outage returns the alert for a listener that went down without a deliberate stop (`listen checked --clear`).
func (a *alerter) outage(cfg alertSettings, now time.Time) *alertItem {
	if !cfg.Enabled || !cfg.ListenerDown {
		a.downKey = ""
		return nil
	}
	st, err := a.store.ListenStatus()
	if err != nil || st.LastChecked == "" ||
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
	return clockText(time.Unix(int64(sec), 0).In(now.Location()), now, false)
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
	for i := range a.testing() {
		n := strconv.Itoa(i + 1)
		// slack://open only brings Slack forward: a sample has no message to go to.
		items = append(items, alertItem{ID: alertItemTest + n, Who: T("web.alert.testWho" + n), Place: T("kind.dm"), Time: now.Format(clockLayout),
			Text: T("web.alert.testText" + n), Link: "slack://open"})
	}
	// Newest first: the window shows the top few and counts the rest.
	slices.Reverse(msgs)
	for _, m := range msgs {
		app, web := a.links(m)
		items = append(items, alertItem{Link: app, Web: web, ID: strconv.FormatInt(m.ID, 10),
			Who: fallback(m.UserName, m.User), Place: messagePlace(m), Time: slackClock(m.TS, now),
			Text: clipRunes(plainText(m.Text, users), alertTextRunes)})
	}
	return items, nil
}

// updateWindow keeps the one alert window in step with the unread alerting messages: it opens it, rewrites its file
// while it is open, and an empty list closes it.
func (a *alerter) updateWindow(design string, items []alertItem) error {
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
	w := alertWindow{Design: design, Look: look, Title: title, Items: items, Read: T("web.alert.read"), ReadAll: T("web.alert.readAll"), Open: T("web.openSlack"), More: T("web.alert.more")}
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
		go func() {
			err := showAlertWindow(a.scripts, path, w, func(ids []string) { a.results <- alertResult{ids: ids} })
			a.results <- alertResult{closed: true, err: err}
		}()
	}
	return nil
}

// handle marks what the user acknowledged or opened from the window as read.
func (a *alerter) handle(res alertResult) {
	if res.closed {
		a.open, a.shown = false, nil
	}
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
		switch {
		case strings.HasPrefix(id, alertItemTest):
			// One click ends the test: the samples are not worth going through one by one.
			a.clearTest()
		case id == alertItemListener:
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
	a.handle(alertResult{ids: []string{id}})
	return nil
}

func (a *alerter) banners(outage *alertItem, now time.Time) error {
	items, err := a.items(outage, now)
	if err != nil {
		return err
	}
	slices.Reverse(items)
	if len(items) > maxBanners {
		var who []string
		for _, it := range items {
			if it.ID != alertItemListener && !slices.Contains(who, it.Who) {
				who = append(who, it.Who)
			}
		}
		n := len(items)
		if outage != nil {
			n--
		}
		if err := showBanner(a.scripts, a.root, alertItem{ID: "summary", Who: T("web.alert.titleN", n), Text: strings.Join(who, ", ")}); err != nil {
			a.handle(alertResult{err: err})
			return nil
		}
		for _, it := range items {
			if it.ID == alertItemListener {
				continue
			}
			if err := a.shownAsBanner(it.ID); err != nil {
				return err
			}
		}
		items = slices.DeleteFunc(items, func(it alertItem) bool { return it.ID != alertItemListener })
	}
	for _, it := range items {
		if err := showBanner(a.scripts, a.root, it); err != nil {
			a.handle(alertResult{err: err})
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

// showAlertWindow blocks until the window closes and calls handled with the ids the user deals with meanwhile. Without
// the native app it uses a plain macOS alert, which stays up too but cannot change while it is open.
func showAlertWindow(scripts, path string, w alertWindow, handled func(ids []string)) error {
	if runtime.GOOS != "darwin" {
		return errors.New(T("web.alert.unsupported"))
	}
	if scripts != "" {
		cmd := notifierCmd(scripts, "window", path)
		out, err := cmd.StdoutPipe()
		if err != nil {
			return err
		}
		if err := cmd.Start(); err != nil {
			return err
		}
		for lines := bufio.NewScanner(out); lines.Scan(); {
			handled(strings.Fields(lines.Text()))
		}
		err = cmd.Wait()
		var exit *exec.ExitError
		if err == nil {
			return nil
		}
		if !errors.As(err, &exit) || exit.ExitCode() != notifierUnavailable {
			return fmt.Errorf("alert window: %w", err)
		}
	}
	var ids, lines []string
	// What does not fit comes up in the next alert.
	for _, it := range w.Items[:min(len(w.Items), plainAlertItems)] {
		ids = append(ids, it.ID)
		lines = append(lines, joinMeta(it.Who, it.Place)+"\n"+it.Text)
	}
	// Texts go in as arguments after --, never into the script, so they cannot inject AppleScript.
	if err := exec.Command("osascript", "-e", "on run argv",
		"-e", "display alert (item 1 of argv) message (item 2 of argv) as critical buttons {item 3 of argv}", "-e", "end run", "--",
		w.Title, strings.Join(lines, "\n\n"), w.Read).Run(); err != nil {
		return fmt.Errorf("osascript alert: %w", err)
	}
	handled(ids)
	return nil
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
	// Without --, osascript would run a sender's name that starts with -e as a script.
	if err := exec.Command("osascript", "-e", "on run argv", "-e", "display notification (item 2 of argv) with title (item 1 of argv)",
		"-e", "end run", "--", joinMeta(it.Who, it.Place), text).Run(); err != nil {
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
