package main

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// authOK is what `slackctl auth test` prints on success: pretty JSON over several lines. Fakes print it from
// $AUTH_OK (set by useFakeAuth) so listen.sh is tested against the real layout.
const authOK = "{\n  \"ok\": true,\n  \"user\": \"me\",\n  \"user_id\": \"U0000000001\"\n}"

func useFakeAuth(t *testing.T) { t.Setenv("AUTH_OK", authOK) }

func setListen(t *testing.T, store *Store, state, detail string, pid int, at time.Time) {
	t.Helper()
	if err := store.SetListenState(state, detail, pid, at); err != nil {
		t.Fatal(err)
	}
}

func mustListen(t *testing.T, store *Store) listenStatus {
	t.Helper()
	st, err := store.ListenStatus()
	if err != nil {
		t.Fatal(err)
	}
	return st
}

func utc(at time.Time) string { return at.UTC().Format(autoSendLayout) }

// deadPID is the pid of a child that has already exited and been reaped.
func deadPID(t *testing.T) int {
	t.Helper()
	cmd := exec.Command("true")
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	return cmd.Process.Pid
}

// fakeListener starts a process whose command line names listen.sh, as pidAlive requires; it waits on stdin with
// a shell builtin, so it has no child of its own, and the cleanup stops it by its pid.
func fakeListener(t *testing.T) int {
	t.Helper()
	return startFakeListener(t).Process.Pid
}

// deadListener writes state for a live fake listener and then kills it (SIGKILL, no trap), as a listener killed
// before its EXIT trap leaves its record. It returns the dead pid.
func deadListener(t *testing.T, store *Store, state, detail string, at time.Time) int {
	t.Helper()
	cmd := startFakeListener(t)
	setListen(t, store, state, detail, cmd.Process.Pid, at)
	_ = cmd.Process.Kill()
	_ = cmd.Wait()
	return cmd.Process.Pid
}

func startFakeListener(t *testing.T) *exec.Cmd {
	t.Helper()
	script := filepath.Join(t.TempDir(), "listen.sh")
	if err := os.WriteFile(script, []byte("read -r _\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("bash", script)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = stdin.Close()
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	return cmd
}

func TestListenStateTransitions(t *testing.T) {
	store := newTestStore(t)
	pid := fakeListener(t)
	t0 := time.Date(2026, 1, 2, 3, 0, 0, 0, time.UTC)

	if st := mustListen(t, store); st.State != listenUnknown || st.EffectiveState != listenUnknown || st.LastGap != nil {
		t.Fatalf("fresh store should be unknown with no gap, got %+v", st)
	}

	setListen(t, store, listenConnected, "", pid, t0)
	if st := mustListen(t, store); st.LastGap != nil {
		t.Fatalf("first connect has no previous period, so no gap: %+v", st.LastGap)
	}

	setListen(t, store, listenDisconnected, "connection closed: EOF", pid, t0.Add(time.Minute))
	setListen(t, store, listenDisconnected, "rtm.connect failed: no such host", 0, t0.Add(2*time.Minute))
	st := mustListen(t, store)
	if st.State != listenDisconnected || st.Since != utc(t0.Add(time.Minute)) {
		t.Fatalf("repeated disconnects should keep the first disconnect time, got %+v", st)
	}
	if st.Detail != "rtm.connect failed: no such host" || st.PID != pid || !st.PIDAlive {
		t.Fatalf("repeat should update detail and keep the pid, got %+v", st)
	}

	setListen(t, store, listenConnected, "", pid, t0.Add(3*time.Minute))
	st = mustListen(t, store)
	if st.State != listenConnected || st.Detail != "" || st.Since != utc(t0.Add(3*time.Minute)) {
		t.Fatalf("connected should clear detail and start a new since, got %+v", st)
	}
	if st.LastGap == nil || st.LastGap.From != utc(t0.Add(time.Minute)) || st.LastGap.To != utc(t0.Add(3*time.Minute)) {
		t.Fatalf("disconnected→connected should record the gap, got %+v", st.LastGap)
	}

	setListen(t, store, listenStopped, "", pid, t0.Add(10*time.Minute))
	setListen(t, store, listenConnected, "", pid, t0.Add(12*time.Minute))
	st = mustListen(t, store)
	if st.LastGap == nil || st.LastGap.From != utc(t0.Add(10*time.Minute)) || st.LastGap.To != utc(t0.Add(12*time.Minute)) {
		t.Fatalf("stopped→connected should record the gap, got %+v", st.LastGap)
	}

	setListen(t, store, listenFailed, "invalid_auth", pid, t0.Add(20*time.Minute))
	setListen(t, store, listenStopped, "", pid, t0.Add(21*time.Minute))
	st = mustListen(t, store)
	if st.State != listenFailed || st.Detail != "invalid_auth" || st.Since != utc(t0.Add(20*time.Minute)) {
		t.Fatalf("stopped must not overwrite failed, got %+v", st)
	}
	setListen(t, store, listenConnected, "", pid, t0.Add(30*time.Minute))
	st = mustListen(t, store)
	if st.LastGap == nil || st.LastGap.From != utc(t0.Add(20*time.Minute)) || st.LastGap.To != utc(t0.Add(30*time.Minute)) {
		t.Fatalf("failed→connected should record the gap too, got %+v", st.LastGap)
	}

	if err := store.SetListenState("bogus", "", 0, t0); err == nil {
		t.Fatal("unknown state should be refused")
	}
}

func TestDeadPIDReadsAsStopped(t *testing.T) {
	for _, state := range []string{listenConnected, listenDisconnected} {
		store := newTestStore(t)
		deadListener(t, store, state, "x", time.Now())
		st := mustListen(t, store)
		if st.State != state || st.EffectiveState != listenStopped || st.PIDAlive {
			t.Fatalf("%s with a dead pid should read as stopped, got %+v", state, st)
		}
	}
	store := newTestStore(t)
	deadListener(t, store, listenFailed, "boom", time.Now())
	if st := mustListen(t, store); st.EffectiveState != listenFailed {
		t.Fatalf("failed stays failed whatever the pid, got %+v", st)
	}
}

func runListen(t *testing.T, root string, args ...string) (string, int) {
	t.Helper()
	return captureStdout(t, func() int { return runCLI(root, append([]string{"listen"}, args...)) })
}

func TestListenStatusCLI(t *testing.T) {
	root := t.TempDir()
	if out, code := runListen(t, root, "status"); code != 0 || strings.TrimSpace(out) != "Slack listener: Never run" {
		t.Fatalf("unknown status: %d %q", code, out)
	}
	out, code := runListen(t, root, "status", "--json")
	var st listenStatus
	if code != 0 || json.Unmarshal([]byte(out), &st) != nil || st.EffectiveState != listenUnknown || st.LastGap != nil {
		t.Fatalf("unknown status JSON: %d %q", code, out)
	}
	if !strings.Contains(out, `"last_gap":null`) {
		t.Fatalf("no gap should be null in JSON: %s", out)
	}

	pid := fakeListener(t)
	for _, args := range [][]string{
		{"state", "connected", "--pid", "1"},
		{"state", "stopped", "--pid", "1"},
		{"state", "connected", "--pid", "1"},
		{"state", "disconnected", "--detail", "connection closed: EOF", "--pid", "1"},
	} {
		args[len(args)-1] = strconv.Itoa(pid)
		if _, code := runListen(t, root, args...); code != 0 {
			t.Fatalf("%v: exit %d", args, code)
		}
	}

	out, code = runListen(t, root, "status", "--json")
	var raw map[string]any
	if code != 0 || json.Unmarshal([]byte(out), &raw) != nil {
		t.Fatalf("status JSON: %d %q", code, out)
	}
	for _, k := range []string{"state", "effective_state", "since", "detail", "pid", "pid_alive", "last_gap", "down_since", "last_checked"} {
		if _, ok := raw[k]; !ok {
			t.Fatalf("JSON lacks %q: %s", k, out)
		}
	}
	_ = json.Unmarshal([]byte(out), &st)
	if st.State != listenDisconnected || st.EffectiveState != listenDisconnected || st.Detail != "connection closed: EOF" ||
		st.PID != pid || !st.PIDAlive || st.LastGap == nil || st.LastGap.From > st.LastGap.To ||
		st.DownSince != st.Since {
		t.Fatalf("status JSON: %+v", st)
	}

	// The CLI reads the clock between t1 and t2, so its line is one of the two expected ones; no assertion depends
	// on a second or minute boundary.
	want := func(now time.Time) string {
		value, _ := st.settingsStatus(now)
		return "Slack listener: " + value + " · connection closed: EOF · " + st.gapText(now)
	}
	t1 := time.Now()
	out, _ = runListen(t, root, "status")
	t2 := time.Now()
	if got := strings.TrimSpace(out); got != want(t1) && got != want(t2) {
		t.Fatalf("human line\n got %q\nwant %q", got, want(t1))
	}

	for _, args := range [][]string{{"state"}, {"state", "bogus"}, {"nope"}, {"state", "failed", "--pid", "-3"}} {
		if _, code := runListen(t, root, args...); code != 2 {
			t.Fatalf("%v should be a usage error, got %d", args, code)
		}
	}
}

func TestHumanLinePerState(t *testing.T) {
	now := time.Now()
	cases := []struct {
		st   listenStatus
		want string
	}{
		{listenStatus{EffectiveState: listenConnected, Since: utc(now)}, "Slack listener: Connected since " + now.Format("15:04")},
		{listenStatus{EffectiveState: listenStopped}, "Slack listener: Not listening"},
		{listenStatus{EffectiveState: listenFailed, Detail: "invalid_auth"}, "Slack listener: Error · invalid_auth"},
		{listenStatus{EffectiveState: listenDisconnected, Since: utc(now.Add(-20 * time.Second))}, "Slack listener: Reconnecting"},
		{listenStatus{EffectiveState: listenDisconnected, Since: utc(now.Add(-3*time.Minute - 10*time.Second))}, "Slack listener: Offline 3 min"},
		{listenStatus{EffectiveState: listenDisconnected, Since: utc(now.Add(-125 * time.Minute))}, "Slack listener: Offline 2 h 5 min"},
		{listenStatus{EffectiveState: listenDisconnected, Since: utc(now.Add(-120 * time.Minute))}, "Slack listener: Offline 2 h"},
	}
	for _, c := range cases {
		if got := c.st.line(now); got != c.want {
			t.Fatalf("got %q, want %q", got, c.want)
		}
	}
	// The CLI uses the console's words in every language, and never prints "0 min".
	t.Cleanup(func() { setCurrentLanguage("en") })
	setCurrentLanguage("zh-Hans")
	down := listenStatus{EffectiveState: listenDisconnected, Since: utc(now.Add(-125 * time.Minute))}
	if got := down.line(now); got != "Slack 监听：断开 2 小时 5 分钟" {
		t.Fatalf("zh-Hans line: %q", got)
	}
	for _, l := range languages {
		setCurrentLanguage(l.code)
		blip := listenStatus{EffectiveState: listenDisconnected, Since: utc(now.Add(-5 * time.Second))}
		value, _ := blip.settingsStatus(now)
		if got := blip.line(now); !strings.Contains(got, value) || strings.Contains(got, formatInterval(0)) {
			t.Fatalf("%s: under a minute the line should say %q, got %q", l.code, value, got)
		}
	}
}

// buildAutopilot builds the binary where autopilot.sh looks for it under a temp XDG_CACHE_HOME, newer than every
// source, so the script runs it without rebuilding and never touches the real cache. Skips without bash, jq or go.
func buildAutopilot(t *testing.T, tmp string) string {
	t.Helper()
	for _, tool := range []string{"bash", "jq", "go"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s not installed", tool)
		}
	}
	cache := filepath.Join(tmp, "cache")
	build := exec.Command("go", "build", "-o", filepath.Join(cache, "slack-autopilot", "autopilot"), ".")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	return cache
}

// TestListenScriptClassifiesOutput runs listen.sh end to end with a fake slackctl: only the message event reaches
// stdout, and the connection state ends up in the store.
func TestListenScriptClassifiesOutput(t *testing.T) {
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	cache := buildAutopilot(t, tmp)
	scripts, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	snap := filepath.Join(tmp, "snapshot.json")
	t.Setenv("SLACK_AUTOPILOT_HOME", home)
	t.Setenv("XDG_CACHE_HOME", cache)
	t.Setenv("AP", filepath.Join(scripts, "autopilot.sh"))
	t.Setenv("SNAP", snap)
	useFakeAuth(t)

	dm := `{"type":"message","channel":"D0000000001","user":"U0000000002","ts":"1700000000.000100","text":"hello"}`
	fakeSlackctl(t, `if [ "$1" = auth ]; then printf '%s\n' "$AUTH_OK"; exit 0; fi
echo '{"type":"_connected","at":"2026-01-02T03:00:00Z"}'
echo '`+dm+`'
echo '[slackctl listen] 2026-01-02T03:00:01Z connection closed: EOF' >&2
i=0
while [ $i -lt 100 ]; do
  bash "$AP" listen status --json > "$SNAP"
  grep -q '"detail":"connection closed' "$SNAP" && break
  sleep 0.1; i=$((i+1))
done
echo '[slackctl listen] 2026-01-02T03:00:02Z reconnecting in 1s (attempt 1)' >&2
echo '{"type":"_reconnected","at":"2026-01-02T03:00:03Z"}'
`)
	out, err := exec.Command("bash", filepath.Join(scripts, "listen.sh")).Output()
	if err != nil {
		t.Fatalf("listen.sh: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	if len(lines) != 1 {
		t.Fatalf("stdout should hold only the message event, got:\n%s", out)
	}
	var ev map[string]any
	if json.Unmarshal([]byte(lines[0]), &ev) != nil || ev["kind"] != "REPLY_OK" || ev["text"] != "hello" {
		t.Fatalf("message event: %s", lines[0])
	}

	var mid listenStatus
	raw, _ := os.ReadFile(snap)
	if json.Unmarshal(raw, &mid) != nil || mid.State != listenDisconnected || mid.Detail != "connection closed: EOF" || !mid.PIDAlive {
		t.Fatalf("while disconnected the store should say so with the stripped message: %s", raw)
	}

	store, err := openStore(home)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	st := mustListen(t, store)
	if st.State != listenStopped || st.Detail != "" {
		t.Fatalf("after exit the state should be stopped, got %+v", st)
	}
	if st.LastGap == nil || st.LastGap.From != mid.DownSince || st.LastGap.To < st.LastGap.From {
		t.Fatalf("the reconnect should record the gap from the outage start, got %+v (down since %s)", st.LastGap, mid.DownSince)
	}
}

// runListenScript runs listen.sh with a fake slackctl and temp home and cache; it returns stdout, the exit code and
// the final listener state.
func runListenScript(t *testing.T, slackctl string) (string, int, listenStatus) {
	t.Helper()
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	cache := buildAutopilot(t, tmp)
	t.Setenv("SLACK_AUTOPILOT_HOME", home)
	t.Setenv("XDG_CACHE_HOME", cache)
	t.Setenv("STATE_DIR", tmp)
	useFakeAuth(t)
	fakeSlackctl(t, slackctl)

	// A listen.sh that cannot read the user ID (for example from pretty-printed auth JSON) retries auth test
	// forever; the deadline turns that into a failure, and SIGTERM lets its EXIT trap stop its children.
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "bash", filepath.Join("..", "listen.sh"))
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	out, err := cmd.Output()
	if ctx.Err() != nil {
		t.Fatalf("listen.sh did not finish; stuck retrying auth test? stdout %q", out)
	}
	code := 0
	if ee, ok := err.(*exec.ExitError); ok {
		code = ee.ExitCode()
	} else if err != nil {
		t.Fatal(err)
	}
	store, err := openStore(home)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	return string(out), code, mustListen(t, store)
}

func TestListenScriptAuthFailure(t *testing.T) {
	for _, auth := range []string{
		`echo 'Error: Slack API error: invalid_auth' >&2; exit 1`,
		`echo 'Error: no Slack credentials available. Run "agent-slack auth add" or set SLACK_TOKEN' >&2; exit 1`,
		`echo 'Error: Slack API error: token_expired' >&2; exit 1`,
		`echo 'Error: Slack API error: enterprise_is_restricted' >&2; exit 1`,
		`echo 'Error: failed to parse credentials: unexpected end of JSON input' >&2; exit 1`,
		`echo 'Error: open /tmp/x/.config/agent-slack/credentials.json: permission denied' >&2; exit 1`,
		`echo 'Error: browser auth requires workspace URL' >&2; exit 1`,
		`echo 'Error: ambiguous selector "acme", matches: https://a.example.slack.com, https://b.example.slack.com' >&2; exit 1`,
	} {
		out, code, st := runListenScript(t, `if [ "$1" = auth ]; then `+auth+`; fi
echo should-not-listen`)
		if code != 1 || out != "" {
			t.Fatalf("%s: auth failure should exit 1 with no stdout, got %d %q", auth, code, out)
		}
		if st.State != listenFailed || !strings.HasPrefix(st.Detail, "slackctl auth test") {
			t.Fatalf("%s: auth failure should leave failed with its cause (not stopped), got %+v", auth, st)
		}
	}
}

func TestListenScriptRetriesAuthOnNetworkError(t *testing.T) {
	for _, first := range []string{
		`Error: Post "https://example.invalid/api/auth.test": dial tcp: lookup example.invalid: no such host`,
		`Error: Slack API error: team_added_to_org`,
		`Error: Slack API error: ekm_access_denied`,
	} {
		retryAuthThenListen(t, first)
	}
}

func retryAuthThenListen(t *testing.T, first string) {
	t.Helper()
	dm := `{"type":"message","channel":"D0000000001","user":"U0000000002","ts":"1700000000.000100","text":"hello"}`
	out, code, st := runListenScript(t, `if [ "$1" = auth ]; then
  if [ ! -e "$STATE_DIR/auth-tried" ]; then
    touch "$STATE_DIR/auth-tried"
    echo '`+first+`' >&2
    exit 1
  fi
  printf '%s\n' "$AUTH_OK"; exit 0
fi
echo '{"type":"_connected"}'
echo '`+dm+`'
`)
	if lines := strings.Split(strings.TrimSpace(out), "\n"); code != 0 || len(lines) != 1 || !strings.Contains(lines[0], `"text":"hello"`) {
		t.Fatalf("%s: the script should retry and deliver messages, got %d %q", first, code, out)
	}
	if st.State != listenStopped {
		t.Fatalf("%s: not a final error; after exit the state is stopped, got %+v", first, st)
	}
}

func TestListenScriptAuthErrorWhileListening(t *testing.T) {
	for _, rec := range []string{
		`{"type":"_auth_error","error":"invalid_auth","at":"2026-01-02T03:00:00Z"}`,
		`{"type":"_connect_error","error":"invalid_auth","at":"2026-01-02T03:00:00Z"}`,
	} {
		out, code, st := runListenScript(t, `if [ "$1" = auth ]; then printf '%s\n' "$AUTH_OK"; exit 0; fi
echo '{"type":"_connected"}'
echo '`+rec+`'
exit 1`)
		if out != "" || code == 0 {
			t.Fatalf("%s: no stdout and a non-zero exit expected, got %d %q", rec, code, out)
		}
		if st.State != listenFailed || st.Detail != "invalid_auth" {
			t.Fatalf("%s: should leave failed, not overwritten by stopped: %+v", rec, st)
		}
	}
}

// TestListenScriptRtmConnectFailedAndErrorExit: an rtm.connect failure reads as disconnected with its message, and
// when slackctl then exits on its own with an error, its last log line is kept as the stopped state's detail.
func TestListenScriptRtmConnectFailedAndErrorExit(t *testing.T) {
	scripts, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("AP", filepath.Join(scripts, "autopilot.sh"))
	snap := filepath.Join(t.TempDir(), "snap.json")
	t.Setenv("SNAP", snap)
	out, code, st := runListenScript(t, `if [ "$1" = auth ]; then printf '%s\n' "$AUTH_OK"; exit 0; fi
echo '{"type":"_connected"}'
echo '[slackctl listen] 2026-01-02T03:00:01Z rtm.connect failed: dial tcp: lookup example.invalid: no such host' >&2
i=0
while [ $i -lt 100 ]; do
  bash "$AP" listen status --json > "$SNAP"
  grep -q '"detail":"rtm.connect failed' "$SNAP" && break
  sleep 0.1; i=$((i+1))
done
echo 'noise without the slackctl prefix: connection closed: not a drop' >&2
echo '[slackctl listen] 2026-01-02T03:00:02Z write stdout: broken pipe' >&2
exit 3`)
	var mid listenStatus
	raw, _ := os.ReadFile(snap)
	if json.Unmarshal(raw, &mid) != nil || mid.State != listenDisconnected || mid.Detail != "rtm.connect failed: dial tcp: lookup example.invalid: no such host" {
		t.Fatalf("rtm.connect failed should read as disconnected with its message: %s", raw)
	}
	if out != "" || code != 3 {
		t.Fatalf("slackctl's error exit should pass through with no stdout, got %d %q", code, out)
	}
	if st.State != listenStopped || st.Detail != "write stdout: broken pipe" {
		t.Fatalf("stopped should keep slackctl's last log line, got %+v", st)
	}
}

// TestListenScriptMissingTools: without slackctl or jq on PATH the script fails at once instead of retrying.
func TestListenScriptMissingTools(t *testing.T) {
	for _, missing := range []string{"slackctl", "jq"} {
		tmp := t.TempDir()
		home := filepath.Join(tmp, "home")
		cache := buildAutopilot(t, tmp)
		bin := filepath.Join(tmp, "bin")
		if err := os.MkdirAll(bin, 0o755); err != nil {
			t.Fatal(err)
		}
		// Only what listen.sh and autopilot.sh need, plus the one of slackctl / jq that is present.
		for _, tool := range []string{"bash", "dirname", "mktemp", "rm", "cat", "ps", "slackctl", "jq"} {
			if tool == missing {
				continue
			}
			target, err := exec.LookPath(tool)
			if tool == "slackctl" {
				target, err = filepath.Join(tmp, "slackctl-fake"), os.WriteFile(filepath.Join(tmp, "slackctl-fake"), []byte("#!/bin/sh\nexit 1\n"), 0o755)
			}
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(target, filepath.Join(bin, tool)); err != nil {
				t.Fatal(err)
			}
		}
		cmd := exec.Command(filepath.Join(bin, "bash"), filepath.Join("..", "listen.sh"))
		cmd.Env = append(os.Environ(), "PATH="+bin, "SLACK_AUTOPILOT_HOME="+home, "XDG_CACHE_HOME="+cache)
		out, err := cmd.Output()
		if ee, ok := err.(*exec.ExitError); !ok || ee.ExitCode() != 1 || len(out) != 0 {
			t.Fatalf("missing %s: exit 1 with no stdout expected, got %v %q", missing, err, out)
		}
		store, err := openStore(home)
		if err != nil {
			t.Fatal(err)
		}
		st := mustListen(t, store)
		store.Close()
		if st.State != listenFailed || !strings.Contains(st.Detail, missing) {
			t.Fatalf("missing %s: failed naming it expected, got %+v", missing, st)
		}
	}
}

func TestOutageTracking(t *testing.T) {
	store := newTestStore(t)
	pid := fakeListener(t)
	at := func(hm string) time.Time {
		tm, err := time.Parse("15:04:05", hm)
		if err != nil {
			t.Fatal(err)
		}
		return time.Date(2026, 1, 2, tm.Hour(), tm.Minute(), tm.Second(), 0, time.UTC)
	}

	// First run ever: starting from nothing is not an outage.
	setListen(t, store, listenDisconnected, "starting", pid, at("10:00:00"))
	setListen(t, store, listenConnected, "", pid, at("10:00:02"))
	if st := mustListen(t, store); st.LastGap != nil || st.DownSince != "" {
		t.Fatalf("first run should leave no gap, got %+v", st)
	}

	// Drop written 10:20 → stopped 10:30 (renewal) → connected 10:30:05 keeps the 10:20 start.
	setListen(t, store, listenDisconnected, "connection closed: EOF", pid, at("10:20:00"))
	setListen(t, store, listenStopped, "", pid, at("10:30:00"))
	setListen(t, store, listenDisconnected, "starting", pid, at("10:30:01"))
	setListen(t, store, listenConnected, "", pid, at("10:30:05"))
	st := mustListen(t, store)
	if st.LastGap == nil || st.LastGap.From != utc(at("10:20:00")) || st.LastGap.To != utc(at("10:30:05")) {
		t.Fatalf("last gap should span the whole outage, got %+v", st.LastGap)
	}
	if st.DownSince != "" {
		t.Fatalf("connected should clear down_since, got %+v", st)
	}
}

// TestDeadListenerHasNoKnownOutageStart: a listener killed without its trap reads as stopped with no duration (its
// time of death is unknown); the next listener's outage is counted from its own first write.
func TestDeadListenerHasNoKnownOutageStart(t *testing.T) {
	t0 := time.Date(2026, 1, 2, 9, 0, 0, 0, time.UTC)
	store := newTestStore(t)
	deadListener(t, store, listenConnected, "", t0.Add(-time.Hour))
	st := mustListen(t, store)
	if st.EffectiveState != listenStopped || st.DownSince != "" {
		t.Fatalf("a dead listener should read as stopped with no outage start, got %+v", st)
	}
	if value, _ := st.settingsStatus(t0); value != T("settings.listenStopped") {
		t.Fatalf("a dead listener should read Not listening, got %q", value)
	}
	next := fakeListener(t)
	setListen(t, store, listenDisconnected, "starting", next, t0.Add(time.Hour))
	setListen(t, store, listenConnected, "", next, t0.Add(time.Hour+time.Minute))
	st = mustListen(t, store)
	if st.LastGap == nil || st.LastGap.From != utc(t0.Add(time.Hour)) {
		t.Fatalf("the gap should start at the new listener's first write, got %+v", st)
	}
}

// TestOverlappingListeners: a second listener starting while the first is alive does not turn the first one's live
// period into a gap, and the first one's late stopped does not overwrite the second.
func TestOverlappingListeners(t *testing.T) {
	t0 := time.Date(2026, 1, 2, 9, 0, 0, 0, time.UTC)
	store := newTestStore(t)
	old, next := fakeListener(t), fakeListener(t)
	setListen(t, store, listenConnected, "", old, t0.Add(-time.Hour))
	setListen(t, store, listenDisconnected, "starting", next, t0)
	setListen(t, store, listenConnected, "", next, t0.Add(5*time.Second))
	st := mustListen(t, store)
	if st.LastGap == nil || st.LastGap.From != utc(t0) {
		t.Fatalf("the gap should start at the new listener's start, not the old one's since, got %+v", st)
	}

	setListen(t, store, listenStopped, "", old, t0.Add(10*time.Second))
	st = mustListen(t, store)
	if st.State != listenConnected || st.PID != next || st.EffectiveState != listenConnected {
		t.Fatalf("a late stopped from the old pid must not overwrite the live listener, got %+v", st)
	}
	setListen(t, store, listenStopped, "", next, t0.Add(20*time.Second))
	if st = mustListen(t, store); st.State != listenStopped {
		t.Fatalf("the live listener's own stopped still counts, got %+v", st)
	}
}

func TestPidAliveNeedsListenScript(t *testing.T) {
	cmd := exec.Command("sleep", "60")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	if pidAlive(cmd.Process.Pid) {
		t.Fatal("a live process that is not listen.sh must not count as the listener")
	}
	if !pidAlive(fakeListener(t)) {
		t.Fatal("a running listen.sh should count as alive")
	}
	if pidAlive(deadPID(t)) {
		t.Fatal("an exited process is not alive")
	}
}

func TestListenScriptRecordsReconnectOnlyDrop(t *testing.T) {
	tmp := t.TempDir()
	snap := filepath.Join(tmp, "snapshot.json")
	t.Setenv("SNAP", snap)
	scripts, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("AP", filepath.Join(scripts, "autopilot.sh"))
	_, _, st := runListenScript(t, `if [ "$1" = auth ]; then printf '%s\n' "$AUTH_OK"; exit 0; fi
echo '{"type":"_connected"}'
echo '[slackctl listen] 2026-01-02T03:00:01Z reconnecting in 1s (attempt 1)' >&2
i=0
while [ $i -lt 100 ]; do
  bash "$AP" listen status --json > "$SNAP"
  grep -q '"state":"disconnected","effective_state":"disconnected","since":"[^"]*","detail":"reconnecting' "$SNAP" && break
  sleep 0.1; i=$((i+1))
done
echo '{"type":"_reconnected"}'
`)
	var mid listenStatus
	raw, _ := os.ReadFile(snap)
	if json.Unmarshal(raw, &mid) != nil || mid.State != listenDisconnected || mid.Detail != "reconnecting in 1s (attempt 1)" {
		t.Fatalf("a drop logged only as reconnecting should read as disconnected: %s", raw)
	}
	if st.LastGap == nil || st.LastGap.From != mid.DownSince {
		t.Fatalf("the reconnect should record the outage, got %+v (down since %s)", st, mid.DownSince)
	}
}

// childPIDs lists the direct children of pid, by parent PID.
func childPIDs(t *testing.T, pid int) []int {
	t.Helper()
	out, err := exec.Command("ps", "-A", "-o", "pid=,ppid=").Output()
	if err != nil {
		t.Fatal(err)
	}
	var kids []int
	for _, l := range strings.Split(string(out), "\n") {
		f := strings.Fields(l)
		if len(f) == 2 && f[1] == strconv.Itoa(pid) {
			if n, err := strconv.Atoi(f[0]); err == nil {
				kids = append(kids, n)
			}
		}
	}
	return kids
}

func processGone(pid int) bool {
	return syscall.Kill(pid, 0) == syscall.ESRCH
}

// liveListen is a running listen.sh with its children identified by PID.
type liveListen struct {
	cmd      *exec.Cmd
	done     chan error
	out      *strings.Builder
	home     string
	slack    int    // the fake slackctl
	jq       int    // the classifier
	writer   int    // the state writer (stdin is the states FIFO)
	loop     int    // the message loop (stdin is the events FIFO)
	watchdog int    // the watchdog
	workDir  string // listen.sh's FIFO directory
}

// fifoOnStdin is the path of the file on pid's stdin, from lsof.
func fifoOnStdin(t *testing.T, pid int) string {
	t.Helper()
	out, _ := exec.Command("lsof", "-a", "-p", strconv.Itoa(pid), "-d", "0", "-Fn").Output()
	for _, l := range strings.Split(string(out), "\n") {
		if strings.HasPrefix(l, "n") {
			return l[1:]
		}
	}
	return ""
}

// startListening runs listen.sh under sh (in its own process group) with a fake slackctl whose listen part is
// script; the fake records its pid in $STATE_DIR/slackctl.pid. It returns once the store says connected and all
// five children are identified.
func startListening(t *testing.T, sh, script string) *liveListen {
	t.Helper()
	if _, err := exec.LookPath("lsof"); err != nil {
		t.Skip("lsof not installed")
	}
	tmp := t.TempDir()
	l := &liveListen{home: filepath.Join(tmp, "home"), done: make(chan error, 1), out: &strings.Builder{}}
	cache := buildAutopilot(t, tmp)
	t.Setenv("SLACK_AUTOPILOT_HOME", l.home)
	t.Setenv("XDG_CACHE_HOME", cache)
	t.Setenv("STATE_DIR", tmp)
	useFakeAuth(t)
	fakeSlackctl(t, `if [ "$1" = auth ]; then printf '%s\n' "$AUTH_OK"; exit 0; fi
echo $$ > "$STATE_DIR/slackctl.pid"
echo '{"type":"_connected"}'
`+script)
	l.cmd = exec.Command(sh, filepath.Join("..", "listen.sh"))
	l.cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	l.cmd.Stdout = l.out
	if err := l.cmd.Start(); err != nil {
		t.Fatal(err)
	}
	go func() { l.done <- l.cmd.Wait() }()
	t.Cleanup(func() {
		for _, p := range []int{l.slack, l.jq, l.writer, l.loop, l.watchdog, l.cmd.Process.Pid} {
			if p > 0 && !processGone(p) {
				_ = syscall.Kill(p, syscall.SIGKILL)
			}
		}
	})

	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		raw, _ := os.ReadFile(filepath.Join(tmp, "slackctl.pid"))
		st := listenStatus{}
		if store, err := openStore(l.home); err == nil {
			st, _ = store.ListenStatus()
			store.Close()
		}
		if len(raw) > 0 && st.State == listenConnected {
			l.slack, _ = strconv.Atoi(strings.TrimSpace(string(raw)))
			for _, c := range childPIDs(t, l.cmd.Process.Pid) {
				comm, _ := exec.Command("ps", "-o", "comm=", "-p", strconv.Itoa(c)).Output()
				switch name := strings.TrimSpace(string(comm)); {
				case c == l.slack:
				case strings.HasSuffix(name, "jq"):
					l.jq = c
				case strings.HasSuffix(fifoOnStdin(t, c), "/states"):
					l.writer = c
					l.workDir = filepath.Dir(fifoOnStdin(t, c))
				case strings.HasSuffix(fifoOnStdin(t, c), "/events"):
					l.loop = c
				default:
					l.watchdog = c
				}
			}
			if l.slack > 0 && l.jq > 0 && l.writer > 0 && l.loop > 0 && l.watchdog > 0 {
				return l
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("listen.sh did not connect with all five children: %+v", l)
	return nil
}

// wait waits for listen.sh to exit and returns its exit code.
func (l *liveListen) wait(t *testing.T) int {
	t.Helper()
	select {
	case err := <-l.done:
		if ee, ok := err.(*exec.ExitError); ok {
			return ee.ExitCode()
		}
		return 0
	case <-time.After(20 * time.Second):
		t.Fatal("listen.sh did not exit")
	}
	return -1
}

func (l *liveListen) state(t *testing.T) listenStatus {
	t.Helper()
	store, err := openStore(l.home)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	return mustListen(t, store)
}

// TestListenScriptStopsItsChildrenOnSignal: Ctrl-C (SIGINT to the whole process group), and SIGTERM or SIGHUP to
// listen.sh alone, must stop the fake slackctl, jq, the writer and the loop, remove the FIFO directory, and leave
// the state stopped.
func TestListenScriptStopsItsChildrenOnSignal(t *testing.T) {
	shells := []string{"bash"}
	if _, err := os.Stat("/bin/bash"); err == nil {
		shells = append(shells, "/bin/bash")
	}
	for _, sh := range shells {
		for _, sig := range []string{"INT to group", "TERM to pid", "HUP to pid"} {
			t.Run(sh+"/"+sig, func(t *testing.T) {
				l := startListening(t, sh, "exec sleep 60\n")
				if _, err := os.Stat(l.workDir); err != nil {
					t.Fatalf("FIFO directory should exist while running: %v", err)
				}
				switch sig {
				case "INT to group":
					_ = syscall.Kill(-l.cmd.Process.Pid, syscall.SIGINT)
				case "TERM to pid":
					_ = syscall.Kill(l.cmd.Process.Pid, syscall.SIGTERM)
				default:
					_ = syscall.Kill(l.cmd.Process.Pid, syscall.SIGHUP)
				}
				l.wait(t)
				for _, p := range []int{l.slack, l.jq, l.writer, l.loop, l.watchdog} {
					for i := 0; i < 50 && !processGone(p); i++ {
						time.Sleep(100 * time.Millisecond)
					}
					if !processGone(p) {
						out, _ := exec.Command("ps", "-o", "pid=,command=", "-p", strconv.Itoa(p)).Output()
						t.Fatalf("child %d still running after listen.sh exited: %s", p, out)
					}
				}
				if _, err := os.Stat(l.workDir); !os.IsNotExist(err) {
					t.Fatalf("FIFO directory %s should be removed, got %v", l.workDir, err)
				}
				if st := l.state(t); st.State != listenStopped {
					t.Fatalf("state after the signal should be stopped, got %+v", st)
				}
			})
		}
	}
}

// TestListenScriptKeepsDeliveringWhenWriterDies: with the state writer gone, state writes are dropped but every
// message still reaches stdout, and the script ends normally.
func TestListenScriptKeepsDeliveringWhenWriterDies(t *testing.T) {
	l := startListening(t, "bash", `while [ ! -e "$STATE_DIR/go" ]; do sleep 0.1; done
echo '{"type":"message","channel":"D0000000001","user":"U0000000002","ts":"1.1","text":"first"}'
echo '[slackctl listen] 2026-01-02T03:00:01Z connection closed: EOF' >&2
echo '{"type":"_reconnected"}'
echo '{"type":"message","channel":"D0000000001","user":"U0000000002","ts":"1.2","text":"second"}'
`)
	if err := syscall.Kill(l.writer, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 50 && !processGone(l.writer); i++ {
		time.Sleep(100 * time.Millisecond)
	}
	if err := os.WriteFile(filepath.Join(os.Getenv("STATE_DIR"), "go"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if code := l.wait(t); code != 0 {
		t.Fatalf("listen.sh should end normally, got %d", code)
	}
	out := l.out.String()
	if !strings.Contains(out, `"text":"first"`) || !strings.Contains(out, `"text":"second"`) {
		t.Fatalf("both messages should be delivered with the writer dead:\n%s", out)
	}
	if st := l.state(t); st.State != listenStopped {
		t.Fatalf("the EXIT trap still writes stopped, got %+v", st)
	}
}

// TestDeadListenerWritesAreIgnored: A is killed (SIGKILL on its bash only), B starts and connects, then A's leftover
// writer reports a drop under A's pid: B's record stands.
func TestDeadListenerWritesAreIgnored(t *testing.T) {
	store := newTestStore(t)
	cmd := startFakeListener(t)
	a := cmd.Process.Pid
	setListen(t, store, listenConnected, "", a, time.Now().Add(-time.Hour))
	_ = cmd.Process.Kill()
	_ = cmd.Wait()
	b := fakeListener(t)
	setListen(t, store, listenDisconnected, "starting", b, time.Now().Add(-time.Minute))
	setListen(t, store, listenConnected, "", b, time.Now().Add(-50*time.Second))
	setListen(t, store, listenDisconnected, "connection closed: EOF", a, time.Now())
	setListen(t, store, listenFailed, "invalid_auth", a, time.Now())
	if st := mustListen(t, store); st.State != listenConnected || st.PID != b || st.Detail != "" {
		t.Fatalf("writes from a dead listener must be ignored, got %+v", st)
	}
	// A process that is alive but not listen.sh is ignored too.
	sleeper := exec.Command("sleep", "60")
	if err := sleeper.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sleeper.Process.Kill(); _ = sleeper.Wait() })
	setListen(t, store, listenStopped, "", sleeper.Process.Pid, time.Now())
	if st := mustListen(t, store); st.State != listenConnected {
		t.Fatalf("a write from a non-listener pid must be ignored, got %+v", st)
	}
}

// TestListenScriptExitsWhenStdoutGoes: when the monitor reading stdout goes away, listen.sh ends within seconds and
// leaves none of its children behind.
func TestListenScriptExitsWhenStdoutGoes(t *testing.T) {
	if _, err := exec.LookPath("lsof"); err != nil {
		t.Skip("lsof not installed")
	}
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	cache := buildAutopilot(t, tmp)
	t.Setenv("SLACK_AUTOPILOT_HOME", home)
	t.Setenv("XDG_CACHE_HOME", cache)
	t.Setenv("STATE_DIR", tmp)
	useFakeAuth(t)
	fakeSlackctl(t, `if [ "$1" = auth ]; then printf '%s\n' "$AUTH_OK"; exit 0; fi
echo $$ > "$STATE_DIR/slackctl.pid"
echo '{"type":"_connected"}'
while :; do
  echo '{"type":"message","channel":"D0000000001","user":"U0000000002","ts":"1.1","text":"tick"}'
  sleep 0.2
done
`)
	cmd := exec.Command("bash", filepath.Join("..", "listen.sh"))
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	stdout, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stdout = w
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	_ = w.Close()
	done := make(chan struct{})
	go func() { _ = cmd.Wait(); close(done) }()
	t.Cleanup(func() { _ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) })

	line := make([]byte, 1)
	if _, err := stdout.Read(line); err != nil {
		t.Fatalf("no message reached stdout: %v", err)
	}
	kids := childPIDs(t, cmd.Process.Pid)
	if len(kids) < 5 {
		t.Fatalf("expected five children, got %v", kids)
	}
	_ = stdout.Close()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("listen.sh kept running after its stdout went away")
	}
	for _, p := range kids {
		for i := 0; i < 50 && !processGone(p); i++ {
			time.Sleep(100 * time.Millisecond)
		}
		if !processGone(p) {
			out, _ := exec.Command("ps", "-o", "pid=,command=", "-p", strconv.Itoa(p)).Output()
			t.Fatalf("child %d still running: %s", p, out)
		}
	}
}

// TestWatchdogStopsChildrenWhenListenerIsKilled: SIGKILL on listen.sh alone (no trap runs) must not leave slackctl,
// jq, the writer or the loop running; the watchdog stops them within seconds.
func TestWatchdogStopsChildrenWhenListenerIsKilled(t *testing.T) {
	l := startListening(t, "bash", "exec sleep 60\n")
	if err := syscall.Kill(l.cmd.Process.Pid, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	l.wait(t)
	for _, p := range []int{l.slack, l.jq, l.writer, l.loop, l.watchdog} {
		for i := 0; i < 120 && !processGone(p); i++ {
			time.Sleep(100 * time.Millisecond)
		}
		if !processGone(p) {
			out, _ := exec.Command("ps", "-o", "pid=,command=", "-p", strconv.Itoa(p)).Output()
			t.Fatalf("child %d still running 12 s after listen.sh was killed: %s", p, out)
		}
	}
}

// TestWatchdogEndsListenerWhenItsParentIsGone: when the process that started listen.sh dies (nobody reads its
// events), listen.sh ends through its trap and writes stopped, even with no traffic.
func TestWatchdogEndsListenerWhenItsParentIsGone(t *testing.T) {
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	cache := buildAutopilot(t, tmp)
	t.Setenv("SLACK_AUTOPILOT_HOME", home)
	t.Setenv("XDG_CACHE_HOME", cache)
	useFakeAuth(t)
	fakeSlackctl(t, `if [ "$1" = auth ]; then printf '%s\n' "$AUTH_OK"; exit 0; fi
echo '{"type":"_connected"}'
exec sleep 60
`)
	script, err := filepath.Abs(filepath.Join("..", "listen.sh"))
	if err != nil {
		t.Fatal(err)
	}
	// The trailing true keeps sh from exec'ing bash, so sh stays listen.sh's parent.
	parent := exec.Command("sh", "-c", `bash "$0" >/dev/null; true`, script)
	parent.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := parent.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = syscall.Kill(-parent.Process.Pid, syscall.SIGKILL) })

	var listener int
	var kids []int
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		if c := childPIDs(t, parent.Process.Pid); len(c) == 1 {
			listener = c[0]
			if store, err := openStore(home); err == nil {
				st, _ := store.ListenStatus()
				store.Close()
				if st.State == listenConnected {
					kids = childPIDs(t, listener)
					break
				}
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	if listener == 0 || len(kids) < 5 {
		t.Fatalf("listen.sh did not connect with its children: listener %d, children %v", listener, kids)
	}
	_ = parent.Process.Kill()
	_ = parent.Wait()
	for _, p := range append([]int{listener}, kids...) {
		for i := 0; i < 150 && !processGone(p); i++ {
			time.Sleep(100 * time.Millisecond)
		}
		if !processGone(p) {
			out, _ := exec.Command("ps", "-o", "pid=,command=", "-p", strconv.Itoa(p)).Output()
			t.Fatalf("%d still running after the parent died: %s", p, out)
		}
	}
	store, err := openStore(home)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if st := mustListen(t, store); st.State != listenStopped {
		t.Fatalf("listen.sh should end through its trap and write stopped, got %+v", st)
	}
}

// TestLastCheckedCLI: `listen checked --at` stores the catch-up end and `--clear` forgets it; status shows it as
// last_checked, and listener state writes never touch it.
func TestLastCheckedCLI(t *testing.T) {
	root := t.TempDir()
	at := "2026-01-02T03:04:05Z"
	out, code := runListen(t, root, "checked", "--at", at, "--json")
	var st listenStatus
	if code != 0 || json.Unmarshal([]byte(out), &st) != nil || st.LastChecked != at {
		t.Fatalf("checked --at: %d %s", code, out)
	}
	pid := fakeListener(t)
	for _, state := range []string{"disconnected", "connected", "stopped"} {
		if _, code := runListen(t, root, "state", state, "--pid", strconv.Itoa(pid)); code != 0 {
			t.Fatalf("state %s: exit %d", state, code)
		}
	}
	out, _ = runListen(t, root, "status", "--json")
	if json.Unmarshal([]byte(out), &st) != nil || st.LastChecked != at {
		t.Fatalf("state writes must keep last_checked: %s", out)
	}
	out, code = runListen(t, root, "checked", "--clear", "--json")
	if code != 0 || !strings.Contains(out, `"last_checked":""`) {
		t.Fatalf("checked --clear: %d %s", code, out)
	}
	for _, args := range [][]string{
		{"checked"},
		{"checked", "--at", "2026-01-02 03:04:05"},
		{"checked", "--at", "yesterday"},
		{"checked", "--at", at, "--clear"},
	} {
		if _, code := runListen(t, root, args...); code != 2 {
			t.Fatalf("%v should be a usage error, got %d", args, code)
		}
	}
}

// TestStoppedShowsItsReason: a listener that stopped with a reason (slackctl's last log line) shows it in the CLI
// line and on the Settings page; "starting" is not a reason.
func TestStoppedShowsItsReason(t *testing.T) {
	store := newTestStore(t)
	pid := fakeListener(t)
	setListen(t, store, listenConnected, "", pid, time.Now().Add(-time.Hour))
	setListen(t, store, listenStopped, "write stdout: broken pipe", pid, time.Now().Add(-5*time.Minute))
	st := mustListen(t, store)
	if !strings.Contains(st.line(time.Now()), "Not listening · write stdout: broken pipe") {
		t.Fatalf("the CLI line should carry the stop reason: %q", st.line(time.Now()))
	}
	view := screen(t, press(sized(newModel(store, nil), 80, 24), ","), 80, 24)
	mustContain(t, view, "settings", T("settings.listenCause"), "write stdout: broken pipe")

	if got := (listenStatus{State: listenStopped, EffectiveState: listenStopped, Detail: "starting"}).shownDetail(); got != "" {
		t.Fatalf(`"starting" should not be shown as a reason, got %q`, got)
	}
}
