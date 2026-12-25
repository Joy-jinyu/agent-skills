package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

func writeScript(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte("#!/bin/bash\n"+body+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
}

func enableAlerts(t *testing.T, s *Store, style string) {
	t.Helper()
	cfg := defaultAlertSettings()
	cfg.Enabled, cfg.Style = true, style
	if err := s.SetAlertSettings(cfg); err != nil {
		t.Fatal(err)
	}
}

func TestDatabaseIsPrivate(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{"autopilot.db", "autopilot.db-wal", "autopilot.db-shm"} {
		if err := os.WriteFile(filepath.Join(root, name), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	s, err := openStore(root)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	record(t, s, listenLine("REPLY_OK", "D0000000001", "U0000000001", "1.1", "", "private"))
	files, err := filepath.Glob(filepath.Join(root, "autopilot.db*"))
	if err != nil || len(files) < 2 {
		t.Fatalf("database files %v (%v)", files, err)
	}
	for _, f := range files {
		if fi, err := os.Stat(f); err != nil || fi.Mode().Perm() != 0o600 {
			t.Errorf("%s: mode %v (%v), want 0600", filepath.Base(f), fi.Mode().Perm(), err)
		}
	}
}

// TestSecondStoreKeepsTheFirstOnesLocks: the relay holds two connections while commands come and go.
func TestSecondStoreKeepsTheFirstOnesLocks(t *testing.T) {
	e := newScriptEnv(t)
	first, err := openStore(e.home)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	record(t, first, listenLine("REPLY_OK", "D0000000001", "U0000000001", "1.1", "", "one"))
	second, err := openStore(e.home)
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()
	for _, ts := range []string{"1.2", "1.3"} {
		if out, err := e.command(autopilotBuild.bin, "listen", "status", "--home", e.home).CombinedOutput(); err != nil {
			t.Fatalf("status: %v\n%s", err, out)
		}
		record(t, first, listenLine("REPLY_OK", "D0000000001", "U0000000001", ts, "", "more"))
	}
	fresh, err := openStore(e.home)
	if err != nil {
		t.Fatal(err)
	}
	defer fresh.Close()
	if n, err := fresh.UnreadMessages(); err != nil || n != 3 {
		t.Fatalf("others see %d messages (%v), want 3", n, err)
	}
}

func TestOlderUnreadMessagesStayListed(t *testing.T) {
	w := newWebTest(t)
	record(t, w.store, listenLine("REPLY_OK", "D0000000001", "U0000000001", "1.1", "", "oldest"))
	for i := range messageListMax + 5 {
		record(t, w.store, listenLine("REPLY_OK", "D0000000002", "U0000000001", fmt.Sprintf("%d.1", 1000+i), "", "later"))
	}
	record(t, w.store, listenLine("_self", "D0000000002", "U0000000009", "9999.1", "", "ok"))
	s := w.state()
	if last := s.Messages[len(s.Messages)-1]; s.Unread != 1 || last.Text != "oldest" || len(s.Messages) != messageListMax+1 {
		t.Fatalf("unread %d, %d listed, last %q", s.Unread, len(s.Messages), last.Text)
	}
}

func TestAlertLoopDeletesOldMessages(t *testing.T) {
	w := newWebTest(t)
	old := time.Now().Add(-messageKeepFor - time.Hour)
	if err := w.store.RecordListenLine(listenLine("REPLY_OK", "D0000000001", "U0000000001", "1.1", "", "old"), old); err != nil {
		t.Fatal(err)
	}
	if err := w.server.alerts.step(time.Now()); err != nil {
		t.Fatal(err)
	}
	if n := len(w.state().Messages); n != 0 {
		t.Fatalf("%d expired messages are still stored", n)
	}
}

func TestAlertTimesAreComparable(t *testing.T) {
	w := newWebTest(t)
	cfg := defaultAlertSettings()
	cfg.Scheduled, cfg.From = true, "9:00"
	if err := w.store.SetAlertSettings(cfg); err != nil {
		t.Fatal(err)
	}
	got, err := w.store.AlertSettings()
	if err != nil {
		t.Fatal(err)
	}
	if monday := time.Date(2026, 12, 28, 10, 0, 0, 0, time.Local); !got.open(monday) {
		t.Fatalf("closed at 10:00 although it opens at %q", got.From)
	}
}

// TestSlowNamesDoNotHoldAlerts: the alert waits a few seconds for the sender's name, then shows without it.
func TestSlowNamesDoNotHoldAlerts(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("desktop alerts need macOS")
	}
	release := filepath.Join(t.TempDir(), "release")
	fakeSlackctl(t, `while [ ! -e `+release+` ]; do sleep 0.05; done; echo '{"id":"U0000000001","display_name":"Alice"}'`)
	w := newWebTest(t)
	scripts := t.TempDir()
	writeScript(t, filepath.Join(scripts, "notifier.sh"), `while [ -e "$2" ]; do sleep 0.05; done`)
	a := newAlerter(w.store, w.store.root, scripts, w.server.alerts.links)
	enableAlerts(t, w.store, alertStyleWindow)
	record(t, w.store, listenLine("REPLY_OK", "D0000000001", "U0000000001", "1.1", "", "hello"))
	shown := func(at time.Time) string {
		t.Helper()
		begin := time.Now()
		if err := a.step(at); err != nil {
			t.Fatal(err)
		}
		if took := time.Since(begin); took > 2*time.Second {
			t.Fatalf("one round took %s while Slack was slow", took)
		}
		raw, _ := os.ReadFile(filepath.Join(w.store.root, alertWindowFile))
		return string(raw)
	}
	now := time.Now()
	if got := shown(now); got != "" {
		t.Fatalf("shown before the name had a chance: %s", got)
	}
	if got := shown(now.Add(nameHold)); !strings.Contains(got, "hello") || !strings.Contains(got, "U0000000001") {
		t.Fatalf("not shown without the name: %s", got)
	}
	if err := os.WriteFile(release, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if !waitFor(5*time.Second, func() bool { return strings.Contains(shown(now.Add(nameHold)), "Alice") }) {
		t.Fatal("the open window never got the name")
	}
	a.closeWindow()
	<-a.results
}

// TestNewSendersDoNotProlongTheWait: every lookup that ends finds another unknown sender.
func TestNewSendersDoNotProlongTheWait(t *testing.T) {
	fakeSlackctl(t, `echo "{\"id\":\"$3\",\"display_name\":\"Name $3\"}"`)
	w := newWebTest(t)
	a := newAlerter(w.store, w.store.root, "", w.server.alerts.links)
	start := time.Now()
	for i := range 4 {
		record(t, w.store, listenLine("REPLY_OK", "D0000000001", fmt.Sprintf("U000000000%d", i+1), fmt.Sprintf("%d.1", i+1), "", "hi"))
		at := start.Add(time.Duration(i) * nameHold / 3)
		wait, err := a.lookupNames(at)
		if err != nil {
			t.Fatal(err)
		}
		if want := i < 3; wait != want {
			t.Fatalf("%s after the first message: wait %v, want %v", at.Sub(start), wait, want)
		}
		if !waitFor(5*time.Second, func() bool { return len(a.names) == 1 }) {
			t.Fatal("the lookup did not end")
		}
	}
}

func TestClearedNamesAreAskedForAgain(t *testing.T) {
	fakeSlackctl(t, `echo '{"id":"U0000000001","display_name":"Alice"}'`)
	w := newWebTest(t)
	a := newAlerter(w.store, w.store.root, "", w.server.alerts.links)
	record(t, w.store, listenLine("REPLY_OK", "D0000000001", "U0000000001", "1.1", "", "hi"))
	named := func() bool {
		if _, err := a.lookupNames(time.Now()); err != nil {
			t.Fatal(err)
		}
		return w.state().Messages[0].UserName == "Alice"
	}
	if !waitFor(5*time.Second, named) {
		t.Fatal("no name")
	}
	if _, err := w.store.db.Exec(`DELETE FROM user_names`); err != nil { // what clearing the data does
		t.Fatal(err)
	}
	if !waitFor(5*time.Second, named) {
		t.Fatal("the name never came back")
	}
}

func TestManyBannersBecomeOne(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("desktop alerts need macOS")
	}
	w := newWebTest(t)
	scripts := t.TempDir()
	log := filepath.Join(scripts, "log")
	writeScript(t, filepath.Join(scripts, "notifier.sh"), `printf '%s|%s\n' "$2" "$4" >>'`+log+`'`)
	a := newAlerter(w.store, w.store.root, scripts, w.server.alerts.links)
	enableAlerts(t, w.store, alertStyleBanner)
	for i, name := range []string{"Alice", "Bob"} {
		if err := w.store.SetUserName(fmt.Sprintf("U000000000%d", i+1), name); err != nil {
			t.Fatal(err)
		}
	}
	for i := range 10 {
		record(t, w.store, listenLine("REPLY_OK", "D0000000001", fmt.Sprintf("U000000000%d", i%2+1), fmt.Sprintf("%d.1", i+1), "", "hi"))
	}
	for range 2 {
		if err := a.step(time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	raw, _ := os.ReadFile(log)
	got := strings.TrimSpace(string(raw))
	if strings.Contains(got, "\n") || !strings.HasPrefix(got, T("web.alert.titleN", 10)) || !strings.Contains(got, "Alice") || !strings.Contains(got, "Bob") {
		t.Fatalf("banners for ten messages:\n%s", got)
	}
	if n := w.state().Unread; n != 10 {
		t.Fatalf("a banner must leave its messages unread, %d are", n)
	}
}

// TestSenderNameIsNoScript: osascript reads arguments that start with -e as code unless they come after --.
func TestSenderNameIsNoScript(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("osascript is macOS only")
	}
	bin := t.TempDir()
	log := filepath.Join(bin, "log")
	writeScript(t, filepath.Join(bin, "osascript"), `
while [ "$1" = -e ]; do shift 2; done
case "$1" in --) shift ;; -*) echo "ran as an option: $1" >>'`+log+`'; exit 0 ;; esac
echo "text: $1" >>'`+log+`'`)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	if err := showBanner("", t.TempDir(), alertItem{ID: "1", Who: "-eproperty x : 1", Text: "hi"}); err != nil {
		t.Fatal(err)
	}
	if raw, _ := os.ReadFile(log); string(raw) != "text: -eproperty x : 1\n" {
		t.Fatalf("osascript got: %s", raw)
	}
}

type relayRun struct {
	cmd *exec.Cmd
	in  *os.File
	out *bufio.Reader
}

func startRelay(t *testing.T, e *scriptEnv, listener int) relayRun {
	t.Helper()
	fifo := filepath.Join(e.tmp, "fifo")
	if err := exec.Command("mkfifo", fifo).Run(); err != nil {
		t.Fatal(err)
	}
	cmd := e.command(autopilotBuild.bin, "listen", "relay", "--home", e.home, "--from", fifo, "--listener", fmt.Sprint(listener), "--poll", "1h")
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill() })
	in, err := os.OpenFile(fifo, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { in.Close() })
	return relayRun{cmd: cmd, in: in, out: bufio.NewReader(out)}
}

// TestStoppedRelayStoresWhatItHolds: SIGTERM is how listen.sh stops the relay.
func TestStoppedRelayStoresWhatItHolds(t *testing.T) {
	e := newScriptEnv(t)
	store, err := openStore(e.home)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	r := startRelay(t, e, os.Getpid())
	err = store.immediateTx(func(dbtx) error { // the database is busy, so the messages wait in the relay
		for _, ts := range []string{"1.1", "1.2", "1.3"} {
			if _, err := r.in.WriteString(listenLine("REPLY_OK", "D0000000001", "U0000000001", ts, "", "hi")); err != nil {
				return err
			}
			if _, err := r.out.ReadString('\n'); err != nil {
				return err
			}
		}
		if err := r.cmd.Process.Signal(syscall.SIGTERM); err != nil {
			return err
		}
		time.Sleep(300 * time.Millisecond)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	_ = r.cmd.Wait()
	if n, err := store.UnreadMessages(); err != nil || n != 3 {
		t.Fatalf("stored %d messages (%v), want 3", n, err)
	}
}

// TestStoppedRelayEmptiesItsFIFO: nobody reads stdout, so the relay is stuck writing when it is stopped.
func TestStoppedRelayEmptiesItsFIFO(t *testing.T) {
	e := newScriptEnv(t)
	store, err := openStore(e.home)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	r := startRelay(t, e, os.Getpid())
	const count = 200
	pad := strings.Repeat("x", 1000) // together more than stdout's pipe takes
	written := make(chan error, 1)
	go func() {
		for i := range count {
			if _, err := r.in.WriteString(listenLine("REPLY_OK", "D0000000001", "U0000000001", fmt.Sprintf("%d.1", i+1), "", pad)); err != nil {
				written <- err
				return
			}
		}
		written <- r.in.Close()
	}()
	time.Sleep(500 * time.Millisecond)
	if err := r.cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	if err := <-written; err != nil {
		t.Fatal(err)
	}
	if _, err := r.cmd.Process.Wait(); err != nil {
		t.Fatal(err)
	}
	if n, err := store.UnreadMessages(); err != nil || n != count {
		t.Fatalf("stored %d messages (%v), want %d", n, err, count)
	}
}

func TestMessageIsStoredWhenStdoutIsGone(t *testing.T) {
	e := newScriptEnv(t)
	listener := exec.Command("sleep", "60") // the relay stops it
	if err := listener.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Process.Kill(); _ = listener.Wait() })
	fifo := filepath.Join(e.tmp, "fifo")
	if err := exec.Command("mkfifo", fifo).Run(); err != nil {
		t.Fatal(err)
	}
	read, write, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd := e.command(autopilotBuild.bin, "listen", "relay", "--home", e.home, "--from", fifo, "--listener", fmt.Sprint(listener.Process.Pid), "--poll", "1h")
	cmd.Stdout = write
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill() })
	read.Close()
	write.Close()
	in, err := os.OpenFile(fifo, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	if _, err := in.WriteString(listenLine("REPLY_OK", "D0000000001", "U0000000001", "1.1", "", "last")); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()
	store, err := openStore(e.home)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if n, err := store.UnreadMessages(); err != nil || n != 1 {
		t.Fatalf("stored %d messages (%v), want 1", n, err)
	}
}

// TestTokenIsNotSharedWithThePortsNextOwner: another program has taken the port of a console that no longer runs.
func TestTokenIsNotSharedWithThePortsNextOwner(t *testing.T) {
	var leaked atomic.Int32
	squatter := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get(webTokenHeader) != "" {
			leaked.Add(1)
		}
		w.WriteHeader(http.StatusTeapot)
	}))
	defer squatter.Close()
	port := squatter.Listener.Addr().(*net.TCPAddr).Port

	e := newScriptEnv(t)
	e.fakeSlackctl(t, `echo '{}'`)
	if err := os.MkdirAll(e.home, 0o700); err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(webInfo{Port: port, PID: os.Getpid(), Token: testToken})
	for name, data := range map[string][]byte{webFileName: raw, webLockName: nil} { // what a killed server leaves
		if err := os.WriteFile(filepath.Join(e.home, name), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	web := func(args ...string) *exec.Cmd {
		return e.command("bash", append([]string{filepath.Join(e.scripts, "autopilot.sh"), "web"}, args...)...)
	}
	t.Cleanup(func() { _ = web("stop").Run() })
	if out, err := web("start", "--no-open").CombinedOutput(); err != nil {
		t.Fatalf("start: %v\n%s", err, out)
	}
	info, err := readWebInfo(e.home)
	if err != nil {
		t.Fatal(err)
	}
	if n := leaked.Load(); n != 0 {
		t.Errorf("the other program was sent the token %d times", n)
	}
	if info.Port == port || info.Token == testToken || info.Token == "" {
		t.Errorf("after moving to another port: same port %v, same token %v", info.Port == port, info.Token == testToken)
	}
}

func TestStoppingConsoleIsNotTakenForRunning(t *testing.T) {
	e := newScriptEnv(t)
	e.fakeSlackctl(t, `echo '{}'`)
	web := func(args ...string) *exec.Cmd {
		return e.command("bash", append([]string{filepath.Join(e.scripts, "autopilot.sh"), "web"}, args...)...)
	}
	t.Cleanup(func() { _ = web("stop").Run() })
	if out, err := web("start", "--no-open").CombinedOutput(); err != nil {
		t.Fatalf("start: %v\n%s", err, out)
	}
	old, err := readWebInfo(e.home)
	if err != nil {
		t.Fatal(err)
	}
	w := newWebTest(t)
	w.server.stopping.Store(true)
	w.call("GET", "ping", nil, http.StatusServiceUnavailable)
	if err := syscall.Kill(old.PID, syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	time.Sleep(20 * time.Millisecond)
	if out, err := web("start", "--no-open").CombinedOutput(); err != nil {
		t.Fatalf("start while the old one stops: %v\n%s", err, out)
	}
	time.Sleep(time.Second)
	if info, ok := runningWeb(e.home); !ok || info.PID == old.PID {
		t.Fatalf("running %v, old process %v", ok, info.PID == old.PID)
	}
}

func TestWebStartWithoutABrowser(t *testing.T) {
	e := newScriptEnv(t)
	path := fakeSlackctlPath(t, `echo '{}'`)
	bin := strings.SplitN(path, string(os.PathListSeparator), 2)[0]
	for _, opener := range []string{"open", "xdg-open"} {
		writeScript(t, filepath.Join(bin, opener), "exit 1")
	}
	e.set("PATH=" + path)
	script := filepath.Join(e.scripts, "autopilot.sh")
	t.Cleanup(func() { _ = e.command("bash", script, "web", "stop").Run() })
	out, err := e.command("bash", script, "web", "start").Output()
	if err != nil || !strings.Contains(string(out), "http://127.0.0.1:") {
		t.Fatalf("start without a browser: %v, printed %q", err, out)
	}
}
