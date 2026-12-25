package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
	"time"
)

const testToken = "test-token"

type webTest struct {
	t       *testing.T
	store   *Store
	server  *webServer
	handler http.Handler
}

func newWebTest(t *testing.T) *webTest {
	t.Helper()
	store, err := openStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	ws := newWebServer(store, store.root, "", webInfo{Port: 1234, Token: testToken}, func() {})
	return &webTest{t: t, store: store, server: ws, handler: ws.handler()}
}

func (w *webTest) request(method, path, body, token, host string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, "http://127.0.0.1:1234"+path, strings.NewReader(body))
	req.Host = host
	if token != "" {
		req.Header.Set(webTokenHeader, token)
	}
	rec := httptest.NewRecorder()
	w.handler.ServeHTTP(rec, req)
	return rec
}

// call sends a signed-in request and checks its status.
func (w *webTest) call(method, path string, body any, want int) string {
	w.t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		w.t.Fatal(err)
	}
	rec := w.request(method, "/api/"+path, string(raw), testToken, "127.0.0.1:1234")
	if rec.Code != want {
		w.t.Fatalf("%s %s: status %d, want %d: %s", method, path, rec.Code, want, rec.Body)
	}
	return rec.Body.String()
}

func (w *webTest) state() webState {
	w.t.Helper()
	var out webState
	if err := json.Unmarshal([]byte(w.call("GET", "state", nil, 200)), &out); err != nil {
		w.t.Fatal(err)
	}
	return out
}

func (w *webTest) draft(body string) Draft {
	w.t.Helper()
	d, err := w.store.AddDraft(Draft{Body: body, Meta: DraftMeta{To: "Alice", Channel: "D0000000001", RecipientUser: "U0000000001"}})
	if err != nil {
		w.t.Fatal(err)
	}
	return d
}

func listenLine(kind, channel, user, ts, thread, text string) string {
	line := map[string]any{"kind": kind, "channel": channel, "user": user, "ts": ts, "thread_ts": nil, "text": text}
	if thread != "" {
		line["thread_ts"] = thread
	}
	raw, _ := json.Marshal(line)
	return string(raw) + "\n"
}

func record(t *testing.T, s *Store, lines ...string) {
	t.Helper()
	for _, l := range lines {
		if err := s.RecordListenLine(l, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
}

func TestWebRefusesStrangers(t *testing.T) {
	w := newWebTest(t)
	for _, tc := range []struct {
		name, path, token, host string
		want                    int
	}{
		{"no token", "/api/state", "", "127.0.0.1:1234", 401},
		{"wrong token", "/api/state", "nope", "127.0.0.1:1234", 401},
		{"a name rebound to 127.0.0.1", "/api/state", testToken, "evil.example:1234", 403},
		{"the page itself needs no token", "/", "", "127.0.0.1:1234", 200},
		{"signed in", "/api/state", testToken, "127.0.0.1:1234", 200},
	} {
		if got := w.request("GET", tc.path, "", tc.token, tc.host).Code; got != tc.want {
			t.Errorf("%s: status %d, want %d", tc.name, got, tc.want)
		}
	}
}

func TestWebSignInCodeWorksOnce(t *testing.T) {
	w := newWebTest(t)
	var code struct{ Code string }
	if err := json.Unmarshal([]byte(w.call("POST", "code", nil, 200)), &code); err != nil {
		t.Fatal(err)
	}
	body := fmt.Sprintf(`{"code":%q}`, code.Code)
	first := w.request("POST", "/api/session", body, "", "127.0.0.1:1234")
	if first.Code != 200 || !strings.Contains(first.Body.String(), testToken) {
		t.Fatalf("first use: %d %s", first.Code, first.Body)
	}
	if second := w.request("POST", "/api/session", body, "", "127.0.0.1:1234"); second.Code != 401 || strings.Contains(second.Body.String(), testToken) {
		t.Fatalf("second use: %d %s", second.Code, second.Body)
	}
}

func TestWebSendsOnlyWhatThePageShowed(t *testing.T) {
	log := filepath.Join(t.TempDir(), "log")
	fakeSlackctl(t, `echo "$@" >>`+log+`; echo '{"ok":true,"ts":"1.2"}'`)
	w := newWebTest(t)
	d := w.draft("old text")
	d.Body = "rewritten by the agent"
	if err := w.store.UpdateDraft(d); err != nil {
		t.Fatal(err)
	}
	w.call("POST", "drafts/"+d.ID+"/send", map[string]string{"base": "old text"}, 409)
	w.call("PUT", "drafts/"+d.ID, map[string]string{"base": "old text", "body": "mine"}, 409)
	if raw, _ := os.ReadFile(log); strings.Contains(string(raw), "message send") {
		t.Fatalf("posted a text the page never showed: %s", raw)
	}
	w.call("POST", "drafts/"+d.ID+"/send", map[string]string{"base": "rewritten by the agent", "channel": "D0000000001"}, 200)
	raw, _ := os.ReadFile(log)
	if got := strings.Count(string(raw), "message send D0000000001 rewritten by the agent"); got != 1 {
		t.Fatalf("posted %d times: %s", got, raw)
	}
	if c := w.state().Counts; c.Pending != 0 || c.Sent != 1 {
		t.Fatalf("counts after sending: %+v", c)
	}
}

// TestWebEditOfASupersededDraftIsKept: the agent replaced the draft while the user was editing it.
func TestWebEditOfASupersededDraftIsKept(t *testing.T) {
	w := newWebTest(t)
	old := w.draft("old")
	if _, _, err := w.store.AddDraftSuperseding(Draft{Body: "newer", Meta: old.Meta}); err != nil {
		t.Fatal(err)
	}
	w.call("PUT", "drafts/"+old.ID, map[string]string{"base": "old", "body": "my edit"}, 200)
	var bodies []string
	for _, d := range w.state().Drafts {
		if d.Status == "pending" {
			bodies = append(bodies, d.Body)
		}
	}
	if strings.Join(bodies, ",") != "newer,my edit" {
		t.Fatalf("pending after saving the edit: %v", bodies)
	}
}

// TestRelayDoesNotWaitForTheDatabase holds the write lock while messages arrive.
func TestRelayDoesNotWaitForTheDatabase(t *testing.T) {
	e := newScriptEnv(t)
	store, err := openStore(e.home)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	fifo := filepath.Join(e.tmp, "fifo")
	if err := exec.Command("mkfifo", fifo).Run(); err != nil {
		t.Fatal(err)
	}
	cmd := e.command(autopilotBuild.bin, "listen", "relay", "--home", e.home, "--from", fifo, "--listener", fmt.Sprint(os.Getpid()), "--poll", "1h")
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	in, err := os.OpenFile(fifo, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	reader := bufio.NewReader(out)
	send := func(ts string) {
		t.Helper()
		line := listenLine("REPLY_OK", "D0000000001", "U0000000001", ts, "", "hi")
		if _, err := in.WriteString(line); err != nil {
			t.Fatal(err)
		}
		if got, err := reader.ReadString('\n'); err != nil || got != line {
			t.Fatalf("relayed %q (%v), want %q", got, err, line)
		}
	}
	send("1.1")
	err = store.immediateTx(func(dbtx) error {
		start := time.Now()
		for _, ts := range []string{"1.2", "1.3", "1.4"} {
			send(ts)
		}
		if took := time.Since(start); took > 2*time.Second {
			t.Errorf("three lines took %s while the database was busy", took)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	in.Close()
	if err := cmd.Wait(); err != nil {
		t.Fatal(err)
	}
	if n, err := store.UnreadMessages(); err != nil || n != 4 {
		t.Fatalf("stored %d messages (%v), want 4", n, err)
	}
}

func TestWebEditStopsCountdown(t *testing.T) {
	w := newWebTest(t)
	if _, err := w.store.AddAutosendRule("user", "U0000000001", "Alice"); err != nil {
		t.Fatal(err)
	}
	d := w.draft("text")
	if left := w.state().Drafts[0].SecondsLeft; left == nil {
		t.Fatal("no countdown for a draft that matches a rule")
	}
	w.call("PUT", "drafts/"+d.ID, map[string]string{"base": "text", "body": "better"}, 200)
	got := w.state().Drafts[0]
	if got.SecondsLeft != nil || got.Body != "better" {
		t.Fatalf("after the edit: countdown %v, body %q", got.SecondsLeft, got.Body)
	}
}

func TestWebSettingsRoundTrip(t *testing.T) {
	w := newWebTest(t)
	t.Cleanup(func() { setCurrentLanguage("en") })
	alerts := defaultAlertSettings()
	alerts.Enabled, alerts.Scheduled, alerts.People = true, true, []alertPerson{{ID: "U0000000001", Name: "Alice"}}
	w.call("PUT", "settings", map[string]any{"language": "zh-Hans", "auto_open": false, "notify_interval": 300,
		"autosend_delay": 120, "theme": "light", "group_mode": "date", "alerts": alerts,
		"appearance": "dark", "accent": "violet"}, 200)
	s := w.state().Settings
	if s.Language != "zh-Hans" || s.AutoOpen || s.NotifyInterval != 300 || s.AutosendDelay != 120 || s.Theme != "light" || s.GroupMode != "date" ||
		!s.Alerts.Enabled || len(s.Alerts.People) != 1 || s.Look.Appearance != "dark" || s.Look.Accent.Name != "violet" {
		t.Fatalf("settings not saved: %+v", s)
	}
	bad, ugly := alerts, alerts
	bad.Days, ugly.Design = nil, "nope"
	for _, patch := range []map[string]any{{"language": "xx"}, {"notify_interval": 1}, {"theme": "nope"}, {"group_mode": "nope"}, {"alerts": bad}, {"alerts": ugly},
		{"appearance": "nope"}, {"accent": "nope"}} {
		w.call("PUT", "settings", patch, 409)
	}
	w.call("PUT", "settings", map[string]any{"unknown": 1}, 400)
	if got := w.state().Settings.Alerts.Days; len(got) != 5 {
		t.Fatalf("a refused change was saved: days %v", got)
	}
}

func TestWebLocalRulesKeepNewerFile(t *testing.T) {
	w := newWebTest(t)
	path := filepath.Join(w.store.root, localRulesFile)
	w.call("PUT", "local-rules", map[string]string{"base": "", "text": "mine"}, 200)
	if err := os.WriteFile(path, []byte("edited elsewhere"), 0o600); err != nil {
		t.Fatal(err)
	}
	w.call("PUT", "local-rules", map[string]string{"base": "mine", "text": "mine 2"}, 409)
	if raw, _ := os.ReadFile(path); string(raw) != "edited elsewhere" {
		t.Fatalf("overwrote a newer local.md: %q", raw)
	}
}

func TestMessagesAreListedUntilAnswered(t *testing.T) {
	w := newWebTest(t)
	if err := w.store.SetUserName("U0000000009", "Me"); err != nil {
		t.Fatal(err)
	}
	record(t, w.store,
		listenLine("REPLY_OK", "D0000000001", "U0000000001", "100.1", "", "first"),
		listenLine("REPLY_OK", "D0000000001", "U0000000001", "100.1", "", "first"), // delivered again
		listenLine("REPLY_OK", "C0000000001", "U0000000002", "100.2", "", "<@U0000000009> see <https://example.com/a|the doc> &amp; <!here>"),
		listenLine("ALL_REPORT_ONLY", "C0000000001", "U0000000002", "100.3", "", "<!channel> freeze"),
		listenLine("REPLY_OK", "D0000000001", "", "100.35", "", ""), // an edit or a link preview in a DM
		`{"type":"autopilot_task","task_id":"1","draft_id":"x","note":""}`)
	s := w.state()
	if s.Unread != 3 || len(s.Messages) != 3 {
		t.Fatalf("unread %d, messages %+v", s.Unread, s.Messages)
	}
	if got := s.Messages[1]; got.Plain != "@Me see the doc (https://example.com/a) & @here" || got.Kind != messageMention {
		t.Fatalf("mention shown as %q (%s)", got.Plain, got.Kind)
	}
	// Answering in the DM, and in the mention's thread, reads those two and leaves the third.
	record(t, w.store, listenLine("_self", "D0000000001", "U0000000009", "100.4", "", "ok"),
		listenLine("_self", "C0000000001", "U0000000009", "100.5", "100.2", "looking"))
	for _, m := range w.state().Messages {
		if want := m.TS != "100.3"; m.Read != want {
			t.Errorf("message %s read=%v, want %v", m.TS, m.Read, want)
		}
	}
}

func TestWebDeletesDataButKeepsWhatIsInUse(t *testing.T) {
	w := newWebTest(t)
	record(t, w.store, listenLine("REPLY_OK", "D0000000001", "U0000000001", "1.1", "", "one"),
		listenLine("REPLY_OK", "D0000000001", "U0000000001", "1.2", "", "two"))
	gone, busy, working := w.draft("gone"), w.draft("busy"), w.draft("working")
	if _, err := w.store.claimForSend(busy.ID, "", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := w.store.AddTask(working.ID, ""); err != nil {
		t.Fatal(err)
	}
	last := w.draft("last")

	w.call("DELETE", "messages", map[string]any{"ids": []int64{w.state().Messages[0].ID}}, 200)
	if msgs := w.state().Messages; len(msgs) != 1 || msgs[0].Text != "one" {
		t.Fatalf("after deleting one message: %+v", msgs)
	}
	w.call("DELETE", "drafts/"+last.ID, nil, 200)
	w.call("DELETE", "drafts/"+busy.ID, nil, 409)
	w.call("DELETE", "drafts/"+working.ID, nil, 409)
	if again := w.draft("last"); again.ID == last.ID {
		t.Fatalf("a deleted draft's id %s was used again", last.ID)
	}

	if out := w.call("DELETE", "data", nil, 200); !strings.Contains(out, `"kept":2`) {
		t.Fatalf("clearing answered %s", out)
	}
	s := w.state()
	if len(s.Messages) != 0 || len(s.Drafts) != 2 {
		t.Fatalf("after clearing: %d messages, %d drafts", len(s.Messages), len(s.Drafts))
	}
	for _, d := range s.Drafts {
		if d.ID == gone.ID {
			t.Fatal("a deletable draft survived")
		}
	}
	if len(s.Settings.WakeWords) == 0 {
		t.Fatal("clearing the data touched the settings")
	}
}

func TestAlertSchedule(t *testing.T) {
	at := func(s string) time.Time {
		v, err := time.ParseInLocation("2006-01-02 15:04", s, time.Local)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	day := defaultAlertSettings()
	day.Scheduled = true
	night := day
	night.From, night.To, night.Days = "22:00", "02:00", []int{5}
	for _, tc := range []struct {
		a    alertSettings
		at   string // 2026-12-25 is a Friday
		want bool
	}{
		{day, "2026-12-25 08:59", false}, {day, "2026-12-25 09:00", true}, {day, "2026-12-25 19:59", true},
		{day, "2026-12-25 20:00", false}, {day, "2026-12-26 12:00", false}, {day, "2026-12-27 12:00", false}, {day, "2026-12-28 12:00", true},
		{night, "2026-12-25 23:00", true}, {night, "2026-12-26 01:59", true}, {night, "2026-12-26 02:00", false}, {night, "2026-12-25 01:00", false},
	} {
		if got := tc.a.open(at(tc.at)); got != tc.want {
			t.Errorf("%s–%s at %s: open=%v, want %v", tc.a.From, tc.a.To, tc.at, got, tc.want)
		}
	}
}

func TestAlertsPickMessagesAndWaitForWorkingHours(t *testing.T) {
	w := newWebTest(t)
	a := defaultAlertSettings()
	a.Enabled, a.Scheduled, a.People = true, true, []alertPerson{{ID: "U0000000001"}}
	record(t, w.store,
		listenLine("REPLY_OK", "D0000000001", "U0000000001", "1.1", "", "wanted"),
		listenLine("REPLY_OK", "D0000000002", "U0000000002", "1.2", "", "someone else"),
		listenLine("ALL_REPORT_ONLY", "C0000000001", "U0000000001", "1.3", "", "<!here> broadcast is off"))
	evening := time.Date(2026, 12, 25, 21, 0, 0, 0, time.Local)
	monday := time.Date(2026, 12, 28, 9, 0, 0, 0, time.Local)
	for _, step := range []struct {
		at   time.Time
		want int
	}{{evening, 0}, {monday, 1}, {monday, 0}} {
		started, err := w.store.SettleAlerts(a, step.at)
		if err != nil || len(started) != step.want {
			t.Fatalf("at %s: %d alerts (%v), want %d", step.at, len(started), err, step.want)
		}
		if step.want == 1 && started[0].Text != "wanted" {
			t.Fatalf("alerted about %q", started[0].Text)
		}
	}
}

// TestAlertWindow drives the alert loop with a fake notifier.sh: the window stays, takes in a message that arrives
// while it is open, and marks as read only what it says was on screen.
func TestAlertWindow(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("desktop alerts need macOS")
	}
	fakeSlackctl(t, `echo '{"id":"U0000000001","display_name":"Alice"}'`)
	w := newWebTest(t)
	scripts := t.TempDir()
	answer := filepath.Join(scripts, "answer")
	script := "#!/bin/bash\n[ \"$1\" = window ] || exit 2\nuntil [ -e " + answer + " ]; do sleep 0.05; done\ncat " + answer + "; rm " + answer + "\n"
	if err := os.WriteFile(filepath.Join(scripts, "notifier.sh"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	a := newAlerter(w.store, w.store.root, scripts, w.server.alerts.links)
	cfg := defaultAlertSettings()
	cfg.Enabled = true
	if err := w.store.SetAlertSettings(cfg); err != nil {
		t.Fatal(err)
	}
	shown := func() string {
		t.Helper()
		if err := a.step(time.Now()); err != nil {
			t.Fatal(err)
		}
		raw, _ := os.ReadFile(filepath.Join(w.store.root, alertWindowFile))
		return string(raw)
	}
	if got := shown(); got != "" {
		t.Fatalf("a window without messages: %s", got)
	}
	record(t, w.store, listenLine("REPLY_OK", "D0000000001", "U0000000001", "1.1", "", "first"))
	got := shown()
	for deadline := time.Now().Add(5 * time.Second); got == "" && time.Now().Before(deadline); got = shown() {
		time.Sleep(20 * time.Millisecond) // the name is being looked up
	}
	if !strings.Contains(got, "first") || !strings.Contains(got, "Alice") {
		t.Fatalf("window: %s", got)
	}
	record(t, w.store, listenLine("REPLY_OK", "D0000000001", "U0000000001", "1.2", "", "second"))
	if got := shown(); !strings.Contains(got, "first") || !strings.Contains(got, "second") {
		t.Fatalf("open window did not take in the new message: %s", got)
	}
	id := w.state().Messages[1].ID // "first"; "second" is not on screen
	if err := os.WriteFile(answer, []byte(fmt.Sprintf("%d\n", id)), 0o644); err != nil {
		t.Fatal(err)
	}
	for closed := false; !closed; {
		select {
		case res := <-a.results:
			a.handle(res)
			closed = res.closed
		case <-time.After(5 * time.Second):
			t.Fatal("the window did not close")
		}
	}
	if msgs := w.state().Messages; msgs[0].Read || !msgs[1].Read {
		t.Fatalf("read flags after dismissing: %+v", msgs)
	}
	if got := shown(); strings.Contains(got, "first") || !strings.Contains(got, "second") {
		t.Fatalf("the message that was not on screen must come up again: %s", got)
	}
	// Turning alerts off, or answering in Slack, empties the window, which closes it.
	record(t, w.store, listenLine("REPLY_OK", "D0000000002", "U0000000001", "1.4", "", "third"),
		listenLine("_self", "D0000000001", "U0000000009", "1.3", "", "ok"))
	if got := shown(); strings.Contains(got, "second") || !strings.Contains(got, "third") {
		t.Fatalf("window after answering one of two: %s", got)
	}
	cfg.Enabled = false
	if err := w.store.SetAlertSettings(cfg); err != nil {
		t.Fatal(err)
	}
	if got := shown(); !strings.Contains(got, `"items":[]`) {
		t.Fatalf("window after turning alerts off: %s", got)
	}
	_ = os.WriteFile(answer, nil, 0o644)
	<-a.results
}

func TestAlertsWhenListenerStops(t *testing.T) {
	w := newWebTest(t)
	a := newAlerter(w.store, w.store.root, "", w.server.alerts.links)
	cfg := defaultAlertSettings()
	cfg.Enabled = true
	now := time.Now()
	if err := w.store.SetListenState(listenStopped, "", 0, now); err != nil {
		t.Fatal(err)
	}
	a.outage(cfg, now)
	if a.outage(cfg, now.Add(time.Hour)) != nil {
		t.Fatal("alerted although the listener was stopped on purpose")
	}
	if err := w.store.SetState(stateListenLastChecked, "2026-12-25T10:00:00Z"); err != nil {
		t.Fatal(err)
	}
	if a.outage(cfg, now) != nil || a.outage(cfg, now.Add(time.Minute)) != nil {
		t.Fatal("alerted during the grace period")
	}
	if a.outage(cfg, now.Add(3*time.Minute)) == nil {
		t.Fatal("no alert for a listener that stayed down")
	}
	a.handle(alertResult{ids: []string{alertItemListener}})
	if a.outage(cfg, now.Add(4*time.Minute)) != nil {
		t.Fatal("the dismissed outage alerted again")
	}
	for i, state := range []string{listenConnected, listenStopped} {
		if err := w.store.SetListenState(state, "", 0, now.Add(time.Duration(5+i)*time.Minute)); err != nil {
			t.Fatal(err)
		}
		a.outage(cfg, now.Add(time.Duration(5+i)*time.Minute))
	}
	if a.outage(cfg, now.Add(10*time.Minute)) == nil {
		t.Fatal("no alert for the next outage")
	}
}

func TestAlertLinksGoToTheMessage(t *testing.T) {
	fakeSlackctl(t, `echo '{"url":"https://example.slack.com/","team_id":"T0000000001"}'`)
	w := newWebTest(t)
	m := Message{Channel: "C0000000001", TS: "1.2", ThreadTS: "1.1"}
	if app, web := w.server.alerts.links(m); app != "" || web != "" {
		t.Fatalf("links before the workspace is known: %q %q", app, web)
	}
	w.server.loadWorkspace()
	app, web := w.server.alerts.links(m)
	if app != "slack://channel?id=C0000000001&message=1.2&team=T0000000001&thread_ts=1.1" ||
		web != "https://example.slack.com/archives/C0000000001/p12?thread_ts=1.1&cid=C0000000001" {
		t.Fatalf("links: %q %q", app, web)
	}
}

// TestAlertDesignsAreDrawn: every design the settings offer has a name and a layout in the window ("call" is its default).
func TestAlertDesignsAreDrawn(t *testing.T) {
	src, err := os.ReadFile(filepath.Join("..", "notifier", "designs.swift"))
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range alertDesigns {
		if webText["web.design."+d][0] == "" {
			t.Errorf("design %s has no name", d)
		}
		if d != alertDesigns[0] && !strings.Contains(string(src), `case "`+d+`":`) {
			t.Errorf("design %s is not drawn", d)
		}
	}
}

// TestAccentsAreReadable checks each accent against its own text and against the page behind it (WCAG AA, 4.5:1).
func TestAccentsAreReadable(t *testing.T) {
	luminance := func(hex string) float64 {
		var r, g, b int
		if _, err := fmt.Sscanf(hex, "#%02x%02x%02x", &r, &g, &b); err != nil {
			t.Fatalf("%q: %v", hex, err)
		}
		lin := func(v int) float64 {
			c := float64(v) / 255
			if c <= 0.04045 {
				return c / 12.92
			}
			return math.Pow((c+0.055)/1.055, 2.4)
		}
		return 0.2126*lin(r) + 0.7152*lin(g) + 0.0722*lin(b)
	}
	contrast := func(a, b string) float64 {
		x, y := luminance(a), luminance(b)
		return (max(x, y) + 0.05) / (min(x, y) + 0.05)
	}
	for _, a := range webAccents {
		for _, pair := range [][2]string{{a.Light, "#ffffff"}, {a.Dark, accentInk}, {a.Dark, "#2a2f2d"}} {
			if c := contrast(pair[0], pair[1]); c < 4.5 {
				t.Errorf("%s: %s on %s has contrast %.2f", a.Name, pair[0], pair[1], c)
			}
		}
		if webText["web.accent."+a.Name][0] == "" {
			t.Errorf("accent %s has no name", a.Name)
		}
	}
}

// TestWebStartRunsOneServer uses the real scripts and binary.
func TestWebStartRunsOneServer(t *testing.T) {
	e := newScriptEnv(t)
	e.set("PATH=" + fakeSlackctlPath(t, `echo '{}'`))
	run := func(args ...string) map[string]any {
		t.Helper()
		out, err := e.command("bash", append([]string{filepath.Join(e.scripts, "autopilot.sh"), "web"}, args...)...).Output()
		if err != nil {
			t.Fatalf("web %v: %v\n%s", args, err, err.(*exec.ExitError).Stderr)
		}
		var st map[string]any
		_ = json.Unmarshal(out, &st)
		return st
	}
	t.Cleanup(func() { _ = e.command("bash", filepath.Join(e.scripts, "autopilot.sh"), "web", "stop").Run() })
	first := run("start", "--no-open", "--json")
	second := run("start", "--no-open", "--json")
	if first["running"] != true || first["pid"] != second["pid"] || first["url"] != second["url"] {
		t.Fatalf("two starts: %v then %v", first, second)
	}
	if fi, err := os.Stat(filepath.Join(e.home, webFileName)); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("web.json holds the token and must be private: %v %v", fi.Mode(), err)
	}
	if st := run("stop", "--json"); st["running"] != false {
		t.Fatalf("after stop: %v", st)
	}
	if again := run("start", "--no-open", "--json"); again["url"] != first["url"] {
		t.Fatalf("the address changed across a restart: %v then %v", first["url"], again["url"])
	}
}

// TestWebPageTextExists checks every text key app.js looks up, literally or by prefix, is in the catalog.
func TestWebPageTextExists(t *testing.T) {
	src, err := webAssets.ReadFile("web/app.js")
	if err != nil {
		t.Fatal(err)
	}
	texts := webTexts()["text"].(map[string]string)
	keys := regexp.MustCompile(`"((?:web|box|theme|group|settings)\.[A-Za-z.]+)"`).FindAllStringSubmatch(string(src), -1)
	if len(keys) < 90 {
		t.Fatalf("found only %d keys; the scan is broken", len(keys))
	}
	for _, k := range keys {
		if strings.HasSuffix(k[1], ".") {
			continue // a prefix, completed at run time
		}
		if texts[k[1]] == "" {
			t.Errorf("app.js uses %q, which has no text", k[1])
		}
	}
	for key, all := range webText {
		for i, text := range all {
			if text == "" {
				t.Errorf("%s: no text for %q", languages[i].code, key)
			}
		}
	}
}

func TestWebRefusalsUseTheSavedLanguage(t *testing.T) {
	w := newWebTest(t)
	useLanguage(t, w.store, "zh-Hans")
	d := w.draft("hello")
	w.call("POST", "drafts/"+d.ID+"/skip", map[string]any{}, 200)
	alerts := w.state().Settings.Alerts
	alerts.Scheduled, alerts.Days = true, nil
	for _, c := range []struct {
		method, path, want string
		body               any
	}{
		{"POST", "drafts/" + d.ID + "/skip", "已经发送、跳过或删除", map[string]any{}},
		{"POST", "drafts/" + d.ID + "/task", "已经发送、跳过或删除", map[string]any{}},
		{"PUT", "settings", "请至少选择一天", map[string]any{"alerts": alerts}},
		{"POST", "wake", "不能包含空格", map[string]any{"word": "two words"}},
	} {
		if got := w.call(c.method, c.path, c.body, 409); !strings.Contains(got, c.want) {
			t.Errorf("%s %s answered %s, want %q in it", c.method, c.path, got, c.want)
		}
	}
	d = w.draft("on its way")
	if _, err := w.store.claimForSend(d.ID, "", ""); err != nil {
		t.Fatal(err)
	}
	for _, action := range []string{"hold", "task", "send", "skip", "release"} {
		if got := w.call("POST", "drafts/"+d.ID+"/"+action, map[string]any{"base": d.Body}, 409); !strings.Contains(got, "正在发送") {
			t.Errorf("%s of a draft being sent answered %s", action, got)
		}
	}
	if got := w.call("PUT", "drafts/"+d.ID, map[string]any{"base": d.Body, "body": "new"}, 409); !strings.Contains(got, "正在发送") {
		t.Errorf("saving a draft being sent answered %s", got)
	}
	// Any other failure keeps its own words, even while the draft is marked as being sent.
	if _, err := w.store.db.Exec(`UPDATE drafts SET claimed_at = '2020-01-01T00:00:00Z' WHERE id = ?`, d.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := w.store.db.Exec(`CREATE TRIGGER broken BEFORE UPDATE ON drafts BEGIN SELECT RAISE(ABORT, 'disk trouble'); END`); err != nil {
		t.Fatal(err)
	}
	for _, action := range []string{"skip", "release"} {
		if got := w.call("POST", "drafts/"+d.ID+"/"+action, map[string]any{}, 409); !strings.Contains(got, "disk trouble") {
			t.Errorf("a failed %s answered %s", action, got)
		}
	}
}
