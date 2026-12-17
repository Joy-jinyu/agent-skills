package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// authOK is what `slackctl auth test` prints on success: pretty JSON over several lines. Fakes print it from
// $AUTH_OK (set by newScriptEnv) so listen.sh is tested against the real layout.
const authOK = "{\n  \"ok\": true,\n  \"user\": \"me\",\n  \"user_id\": \"U0000000001\"\n}"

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

// autopilotBuild is the binary built once for the whole test run; TestMain removes root.
var autopilotBuild struct {
	once  sync.Once
	root  string
	cache string
	bin   string
	err   error
}

// buildAutopilot returns a temp XDG_CACHE_HOME holding the binary where autopilot.sh looks for it, newer than every
// source, so the script runs it without rebuilding and never touches the real cache. It is built once and shared
// (read only); every test keeps its own data directory. Skips without bash, jq or go.
func buildAutopilot(t *testing.T) string {
	t.Helper()
	for _, tool := range []string{"bash", "jq", "go"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s not installed", tool)
		}
	}
	b := &autopilotBuild
	b.once.Do(func() {
		if b.root, b.err = os.MkdirTemp("", "autopilot-build"); b.err != nil {
			return
		}
		b.cache = filepath.Join(b.root, "cache")
		// autopilot.sh names the binary's path (one per scripts directory) without building anything.
		where := exec.Command("bash", filepath.Join("..", "autopilot.sh"), "--print-bin")
		where.Env = append(os.Environ(), "XDG_CACHE_HOME="+b.cache)
		out, err := where.Output()
		if err != nil {
			b.err = fmt.Errorf("autopilot.sh --print-bin: %v", err)
			return
		}
		b.bin = strings.TrimSpace(string(out))
		build := exec.Command("go", "build", "-o", b.bin, ".")
		if out, err := build.CombinedOutput(); err != nil {
			b.err = fmt.Errorf("build: %v\n%s", err, out)
		}
	})
	if b.err != nil {
		t.Fatal(b.err)
	}
	return b.cache
}

// fastListen shortens listen.sh's waits for tests (see the knobs at the top of listen.sh; the production defaults are
// 5 s retry base, 60 s cap, 5 s watchdog, 3 s task poll).
var fastListen = []string{
	"SLACK_AUTOPILOT_LISTEN_RETRY_BASE_MS=100",
	"SLACK_AUTOPILOT_LISTEN_RETRY_CAP_MS=400",
	"SLACK_AUTOPILOT_LISTEN_WATCHDOG_MS=200",
	"SLACK_AUTOPILOT_LISTEN_TASK_POLL_MS=200",
}

// scriptEnv is one test's listen.sh setup: a temp data directory, the shared binary, and the environment its commands
// get (never the test process's own, so script tests can run in parallel). Fakes see STATE_DIR (tmp), AP
// (autopilot.sh) and AUTH_OK.
type scriptEnv struct {
	tmp, home, scripts string
	env                []string
}

func newScriptEnv(t *testing.T) *scriptEnv {
	t.Helper()
	cache := buildAutopilot(t)
	scripts, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	tmp := t.TempDir()
	e := &scriptEnv{tmp: tmp, home: filepath.Join(tmp, "home"), scripts: scripts}
	e.env = append(os.Environ(), fastListen...)
	e.set("SLACK_AUTOPILOT_HOME="+e.home, "XDG_CACHE_HOME="+cache, "STATE_DIR="+tmp,
		"AP="+filepath.Join(scripts, "autopilot.sh"), "AUTH_OK="+authOK)
	return e
}

// set adds KEY=value entries; a later entry for the same key wins.
func (e *scriptEnv) set(kv ...string) { e.env = append(e.env, kv...) }

// fakeSlackctl puts a fake slackctl running script first on this setup's PATH, replacing an earlier fake.
func (e *scriptEnv) fakeSlackctl(t *testing.T, script string) {
	t.Helper()
	e.set("PATH=" + fakeSlackctlPath(t, script))
}

func (e *scriptEnv) command(name string, args ...string) *exec.Cmd {
	cmd := exec.Command(name, args...)
	cmd.Env = e.env
	return cmd
}

// waitFor polls cond until it holds or limit passes, and reports whether it held.
func waitFor(limit time.Duration, cond func() bool) bool {
	for deadline := time.Now().Add(limit); ; time.Sleep(50 * time.Millisecond) {
		if cond() {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
	}
}

// TestListenScriptClassifiesOutput runs listen.sh end to end with a fake slackctl: only the message event reaches
// stdout, and the connection state ends up in the store.
func TestListenScriptClassifiesOutput(t *testing.T) {
	t.Parallel()
	e := newScriptEnv(t)
	snap := filepath.Join(e.tmp, "snapshot.json")
	e.set("SNAP=" + snap)

	dm := `{"type":"message","channel":"D0000000001","user":"U0000000002","ts":"1700000000.000100","text":"hello"}`
	e.fakeSlackctl(t, `if [ "$1" = auth ]; then printf '%s\n' "$AUTH_OK"; exit 0; fi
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
	out, err := e.command("bash", filepath.Join(e.scripts, "listen.sh")).Output()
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

	store, err := openStore(e.home)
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

// runListenScript runs listen.sh with a fake slackctl, a fresh scriptEnv and the extra KEY=value entries in env; it
// returns stdout, the exit code and the final listener state.
func runListenScript(t *testing.T, slackctl string, env ...string) (string, int, listenStatus) {
	t.Helper()
	e := newScriptEnv(t)
	e.set(env...)
	e.fakeSlackctl(t, slackctl)

	// A listen.sh that cannot read the user ID (for example from pretty-printed auth JSON) retries auth test
	// forever; the deadline turns that into a failure, and SIGTERM lets its EXIT trap stop its children.
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "bash", filepath.Join("..", "listen.sh"))
	cmd.Env = e.env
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
	store, err := openStore(e.home)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	return string(out), code, mustListen(t, store)
}

func TestListenScriptAuthFailure(t *testing.T) {
	t.Parallel()
	for i, auth := range []string{
		`echo 'Error: Slack API error: invalid_auth' >&2; exit 1`,
		`echo 'Error: no Slack credentials available. Run "agent-slack auth add" or set SLACK_TOKEN' >&2; exit 1`,
		`echo 'Error: Slack API error: token_expired' >&2; exit 1`,
		`echo 'Error: Slack API error: enterprise_is_restricted' >&2; exit 1`,
		`echo 'Error: failed to parse credentials: unexpected end of JSON input' >&2; exit 1`,
		`echo 'Error: open /tmp/x/.config/agent-slack/credentials.json: permission denied' >&2; exit 1`,
		`echo 'Error: browser auth requires workspace URL' >&2; exit 1`,
		`echo 'Error: ambiguous selector "acme", matches: https://a.example.slack.com, https://b.example.slack.com' >&2; exit 1`,
	} {
		t.Run(strconv.Itoa(i), func(t *testing.T) {
			t.Parallel()
			out, code, st := runListenScript(t, `if [ "$1" = auth ]; then `+auth+`; fi
echo should-not-listen`)
			if code != 1 || out != "" {
				t.Fatalf("%s: auth failure should exit 1 with no stdout, got %d %q", auth, code, out)
			}
			if st.State != listenFailed || !strings.HasPrefix(st.Detail, "slackctl auth test") {
				t.Fatalf("%s: auth failure should leave failed with its cause (not stopped), got %+v", auth, st)
			}
		})
	}
}

func TestListenScriptRetriesAuthOnNetworkError(t *testing.T) {
	t.Parallel()
	for i, first := range []string{
		`Error: Post "https://example.invalid/api/auth.test": dial tcp: lookup example.invalid: no such host`,
		`Error: Slack API error: team_added_to_org`,
		`Error: Slack API error: ekm_access_denied`,
	} {
		t.Run(strconv.Itoa(i), func(t *testing.T) {
			t.Parallel()
			retryAuthThenListen(t, first)
		})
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
	t.Parallel()
	for i, rec := range []string{
		`{"type":"_auth_error","error":"invalid_auth","at":"2026-01-02T03:00:00Z"}`,
		`{"type":"_connect_error","error":"invalid_auth","at":"2026-01-02T03:00:00Z"}`,
	} {
		t.Run(strconv.Itoa(i), func(t *testing.T) {
			t.Parallel()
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
		})
	}
}

// TestListenScriptRtmConnectFailedAndErrorExit: an rtm.connect failure reads as disconnected with its message, and
// when slackctl then exits on its own with an error, its last log line is kept as the stopped state's detail.
func TestListenScriptRtmConnectFailedAndErrorExit(t *testing.T) {
	t.Parallel()
	snap := filepath.Join(t.TempDir(), "snap.json")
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
exit 3`, "SNAP="+snap)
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
	t.Parallel()
	for _, missing := range []string{"slackctl", "jq"} {
		tmp := t.TempDir()
		home := filepath.Join(tmp, "home")
		cache := buildAutopilot(t)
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
	t.Parallel()
	snap := filepath.Join(t.TempDir(), "snapshot.json")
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
`, "SNAP="+snap)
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

// descendants lists every process below pid (children, their children, …), by parent PID.
func descendants(t *testing.T, pid int) []int {
	t.Helper()
	out, err := exec.Command("ps", "-A", "-o", "pid=,ppid=").Output()
	if err != nil {
		t.Fatal(err)
	}
	kids := map[int][]int{}
	for _, l := range strings.Split(string(out), "\n") {
		f := strings.Fields(l)
		if len(f) != 2 {
			continue
		}
		c, err1 := strconv.Atoi(f[0])
		p, err2 := strconv.Atoi(f[1])
		if err1 == nil && err2 == nil {
			kids[p] = append(kids[p], c)
		}
	}
	var all []int
	for queue := kids[pid]; len(queue) > 0; queue = queue[1:] {
		all = append(all, queue[0])
		queue = append(queue, kids[queue[0]]...)
	}
	return all
}

// mustAllGo fails unless every pid has exited within limit; it names the survivors.
func mustAllGo(t *testing.T, pids []int, limit time.Duration) {
	t.Helper()
	deadline := time.Now().Add(limit)
	for _, p := range pids {
		for !processGone(p) && time.Now().Before(deadline) {
			time.Sleep(100 * time.Millisecond)
		}
		if !processGone(p) {
			out, _ := exec.Command("ps", "-o", "pid=,ppid=,command=", "-p", strconv.Itoa(p)).Output()
			t.Fatalf("process %d still running: %s", p, out)
		}
	}
}

func processGone(pid int) bool {
	return syscall.Kill(pid, 0) == syscall.ESRCH
}

// liveListen is a running listen.sh with its children identified by PID.
type liveListen struct {
	cmd     *exec.Cmd
	done    chan error
	out     *strings.Builder
	home    string
	tmp     string // STATE_DIR for the fake
	slack   int    // the fake slackctl
	jq      int    // the classifier
	writer  int    // the state writer (stdin is the states FIFO)
	loop    int    // the message loop (stdin is the events FIFO)
	helpers []int  // the task poller and the watchdog (subshells with nothing else to tell them apart)
	workDir string // listen.sh's FIFO directory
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
// six children are found.
func startListening(t *testing.T, sh, script string) *liveListen {
	t.Helper()
	if _, err := exec.LookPath("lsof"); err != nil {
		t.Skip("lsof not installed")
	}
	e := newScriptEnv(t)
	tmp := e.tmp
	l := &liveListen{home: e.home, tmp: tmp, done: make(chan error, 1), out: &strings.Builder{}}
	e.fakeSlackctl(t, `if [ "$1" = auth ]; then printf '%s\n' "$AUTH_OK"; exit 0; fi
echo $$ > "$STATE_DIR/slackctl.pid"
echo '{"type":"_connected"}'
`+script)
	l.cmd = e.command(sh, filepath.Join("..", "listen.sh"))
	l.cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	l.cmd.Stdout = l.out
	if err := l.cmd.Start(); err != nil {
		t.Fatal(err)
	}
	go func() { l.done <- l.cmd.Wait() }()
	// Whatever a test leaves, nothing below listen.sh may outlive it.
	t.Cleanup(func() {
		for _, p := range append(descendants(t, l.cmd.Process.Pid), l.cmd.Process.Pid) {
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
			l.helpers = nil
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
					l.helpers = append(l.helpers, c)
				}
			}
			if l.slack > 0 && l.jq > 0 && l.writer > 0 && l.loop > 0 && len(l.helpers) == 2 {
				return l
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("listen.sh did not connect with all six children: %+v", l)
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
// listen.sh alone, must stop the fake slackctl, jq, the writer, the loop and the task poller, remove the FIFO
// directory, and leave the state stopped.
func TestListenScriptStopsItsChildrenOnSignal(t *testing.T) {
	t.Parallel()
	shells := []string{"bash"}
	if _, err := os.Stat("/bin/bash"); err == nil {
		shells = append(shells, "/bin/bash")
	}
	for _, sh := range shells {
		for _, sig := range []string{"INT to group", "TERM to pid", "HUP to pid"} {
			t.Run(sh+"/"+sig, func(t *testing.T) {
				t.Parallel()
				l := startListening(t, sh, "exec sleep 60\n")
				if _, err := os.Stat(l.workDir); err != nil {
					t.Fatalf("FIFO directory should exist while running: %v", err)
				}
				all := descendants(t, l.cmd.Process.Pid)
				switch sig {
				case "INT to group":
					_ = syscall.Kill(-l.cmd.Process.Pid, syscall.SIGINT)
				case "TERM to pid":
					_ = syscall.Kill(l.cmd.Process.Pid, syscall.SIGTERM)
				default:
					_ = syscall.Kill(l.cmd.Process.Pid, syscall.SIGHUP)
				}
				l.wait(t)
				// Every process below listen.sh, the helpers' sleep included.
				mustAllGo(t, append(all, append([]int{l.slack, l.jq, l.writer, l.loop}, l.helpers...)...), 5*time.Second)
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
	t.Parallel()
	l := startListening(t, "bash", `while [ ! -e "$STATE_DIR/go" ]; do sleep 0.1; done
echo '{"type":"message","channel":"D0000000001","user":"U0000000002","ts":"1.1","text":"first"}'
echo '[slackctl listen] 2026-01-02T03:00:01Z connection closed: EOF' >&2
echo '{"type":"_reconnected"}'
echo '{"type":"message","channel":"D0000000001","user":"U0000000002","ts":"1.2","text":"second"}'
`)
	if err := syscall.Kill(l.writer, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	waitFor(5*time.Second, func() bool { return processGone(l.writer) })
	if err := os.WriteFile(filepath.Join(l.tmp, "go"), nil, 0o644); err != nil {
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
	t.Parallel()
	if _, err := exec.LookPath("lsof"); err != nil {
		t.Skip("lsof not installed")
	}
	e := newScriptEnv(t)
	e.fakeSlackctl(t, `if [ "$1" = auth ]; then printf '%s\n' "$AUTH_OK"; exit 0; fi
echo $$ > "$STATE_DIR/slackctl.pid"
echo '{"type":"_connected"}'
while :; do
  echo '{"type":"message","channel":"D0000000001","user":"U0000000002","ts":"1.1","text":"tick"}'
  sleep 0.2
done
`)
	cmd := e.command("bash", filepath.Join("..", "listen.sh"))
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
		if !waitFor(5*time.Second, func() bool { return processGone(p) }) {
			out, _ := exec.Command("ps", "-o", "pid=,command=", "-p", strconv.Itoa(p)).Output()
			t.Fatalf("child %d still running: %s", p, out)
		}
	}
}

// TestWatchdogStopsChildrenWhenListenerIsKilled: SIGKILL on listen.sh alone (no trap runs) must not leave slackctl,
// jq, the writer, the loop or the task poller running; the watchdog stops them within seconds.
func TestWatchdogStopsChildrenWhenListenerIsKilled(t *testing.T) {
	t.Parallel()
	l := startListening(t, "bash", "exec sleep 60\n")
	all := descendants(t, l.cmd.Process.Pid)
	if err := syscall.Kill(l.cmd.Process.Pid, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	l.wait(t)
	mustAllGo(t, all, 12*time.Second)
}

// TestWatchdogEndsListenerWhenItsParentIsGone: when the process that started listen.sh dies (nobody reads its
// events), listen.sh ends through its trap and writes stopped, even with no traffic.
func TestWatchdogEndsListenerWhenItsParentIsGone(t *testing.T) {
	t.Parallel()
	e := newScriptEnv(t)
	home := e.home
	e.fakeSlackctl(t, `if [ "$1" = auth ]; then printf '%s\n' "$AUTH_OK"; exit 0; fi
echo '{"type":"_connected"}'
exec sleep 60
`)
	script, err := filepath.Abs(filepath.Join("..", "listen.sh"))
	if err != nil {
		t.Fatal(err)
	}
	// The trailing true keeps sh from exec'ing bash, so sh stays listen.sh's parent.
	parent := e.command("sh", "-c", `bash "$0" >/dev/null; true`, script)
	parent.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := parent.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = syscall.Kill(-parent.Process.Pid, syscall.SIGKILL) })

	var listener int
	var kids []int
	waitFor(30*time.Second, func() bool {
		c := childPIDs(t, parent.Process.Pid)
		if len(c) != 1 {
			return false
		}
		listener = c[0]
		store, err := openStore(home)
		if err != nil {
			return false
		}
		st, _ := store.ListenStatus()
		store.Close()
		if st.State != listenConnected {
			return false
		}
		kids = childPIDs(t, listener)
		return true
	})
	if listener == 0 || len(kids) < 5 {
		t.Fatalf("listen.sh did not connect with its children: listener %d, children %v", listener, kids)
	}
	_ = parent.Process.Kill()
	_ = parent.Wait()
	for _, p := range append([]int{listener}, kids...) {
		if !waitFor(15*time.Second, func() bool { return processGone(p) }) {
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

// TestListenScriptPrintsTaskRequests: a task queued from the console reaches stdout once as an autopilot_task line,
// beside the message events; a task added while listening follows within a few polls; a restarted listener prints
// the tasks still queued again.
func TestListenScriptPrintsTaskRequests(t *testing.T) {
	t.Parallel()
	e := newScriptEnv(t)
	home := e.home
	store, err := openStore(home)
	if err != nil {
		t.Fatal(err)
	}
	first, second := taskDraft(t, store), taskDraft(t, store)
	if _, err := store.AddTask(first.ID, "改成蓝色"); err != nil {
		t.Fatal(err)
	}
	store.Close()
	e.set("SECOND=" + second.ID)

	// Long enough for several polls (200 ms, fastListen) after each task, so a repeat would show; the 4 s after the
	// second add leaves room for a slow `task add` on a loaded machine before the message line.
	e.fakeSlackctl(t, `if [ "$1" = auth ]; then printf '%s\n' "$AUTH_OK"; exit 0; fi
echo '{"type":"_connected"}'
sleep 1
bash "$AP" task add "$SECOND" >/dev/null
sleep 4
echo '{"type":"message","channel":"D0000000001","user":"U0000000002","ts":"1.1","text":"hello"}'
sleep 1
`)
	run := func() []string {
		out, err := e.command("bash", filepath.Join(e.scripts, "listen.sh")).Output()
		if err != nil {
			t.Fatalf("listen.sh: %v", err)
		}
		return strings.Split(strings.TrimSpace(string(out)), "\n")
	}
	task := func(id, draft, note string) string {
		return `{"type":"autopilot_task","task_id":"` + id + `","draft_id":"` + draft + `","note":"` + note + `"}`
	}
	lines := run()
	if len(lines) != 3 || lines[0] != task("1", first.ID, "改成蓝色") || lines[1] != task("2", second.ID, "") || !strings.Contains(lines[2], `"kind":"REPLY_OK"`) {
		t.Fatalf("each task once, then the message, got:\n%s", strings.Join(lines, "\n"))
	}

	// Nobody claimed task 2; task 1 was claimed. The next listener prints task 2 again, and only once.
	store, err = openStore(home)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.ClaimTask(1, ""); err != nil {
		t.Fatal(err)
	}
	store.Close()
	e.fakeSlackctl(t, `if [ "$1" = auth ]; then printf '%s\n' "$AUTH_OK"; exit 0; fi
echo '{"type":"_connected"}'
sleep 2
`)
	if lines := run(); len(lines) != 1 || lines[0] != task("2", second.ID, "") {
		t.Fatalf("a restart prints the still-queued task once, got:\n%s", strings.Join(lines, "\n"))
	}
}

// TestListenStdoutLinesNeverMix: long (5 KB) message lines stream while many task requests are printed, and stdout
// is read slowly so the pipe stays full (that is when the kernel splits long writes); every line must be one whole
// event. Two processes writing one pipe mix such lines (writes are atomic only up to 512 bytes on macOS); listen.sh
// has a single writer.
func TestListenStdoutLinesNeverMix(t *testing.T) {
	t.Parallel()
	e := newScriptEnv(t)
	store, err := openStore(e.home)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	const tasks = 60
	for i := 0; i < tasks; i++ {
		ids = append(ids, taskDraft(t, store).ID)
	}
	const messages = 300
	// The tasks are added from here, not from the fake: a shell whose background child exits while it writes into a
	// full pipe gets EINTR and cuts its line (real slackctl, a Go program, retries).
	e.fakeSlackctl(t, `if [ "$1" = auth ]; then printf '%s\n' "$AUTH_OK"; exit 0; fi
echo '{"type":"_connected"}'
big=$(head -c 5000 /dev/zero | tr '\0' 'x')
i=0
while [ $i -lt `+strconv.Itoa(messages)+` ]; do
  printf '{"type":"message","channel":"D0000000001","user":"U0000000002","ts":"1.%d","text":"%s"}\n' $i "$big"
  i=$((i+1))
  [ $((i % 10)) -eq 0 ] && sleep 0.2
done
sleep 1
`)
	cmd := e.command("bash", filepath.Join(e.scripts, "listen.sh"))
	pipe, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	added := make(chan error, 1)
	go func() {
		defer store.Close()
		time.Sleep(time.Second)
		for _, id := range ids {
			if _, err := store.AddTask(id, ""); err != nil {
				added <- err
				return
			}
			time.Sleep(50 * time.Millisecond)
		}
		added <- nil
	}()
	var out []byte
	buf := make([]byte, 1500)
	for {
		n, err := pipe.Read(buf)
		out = append(out, buf[:n]...)
		if err != nil {
			break
		}
		time.Sleep(10 * time.Millisecond) // about 150 KB/s, slower than the fake writes
	}
	if err := cmd.Wait(); err != nil {
		t.Fatalf("listen.sh: %v", err)
	}
	if err := <-added; err != nil {
		t.Fatal(err)
	}
	var msgs, taskLines, broken int
	seen := map[string]bool{}
	for _, line := range strings.Split(strings.TrimSuffix(string(out), "\n"), "\n") {
		var ev map[string]any
		switch {
		case json.Unmarshal([]byte(line), &ev) != nil:
			broken++
		case ev["kind"] == "REPLY_OK" && len(ev["text"].(string)) == 5000:
			msgs++
			seen[ev["ts"].(string)] = true
		case ev["type"] == "autopilot_task":
			taskLines++
		default:
			broken++
		}
	}
	if broken != 0 || msgs != messages || taskLines != tasks {
		var missing []string
		for i := 0; i < messages; i++ {
			if ts := "1." + strconv.Itoa(i); !seen[ts] {
				missing = append(missing, ts)
			}
		}
		t.Fatalf("want %d whole messages and %d task lines, got %d and %d with %d broken lines; missing %v",
			messages, tasks, msgs, taskLines, broken, missing)
	}
}

// TestListenDeliversTasksWhileAuthRetries: task requests do not wait for Slack; and the relay printing them stops
// with the listener.
func TestListenDeliversTasksWhileAuthRetries(t *testing.T) {
	t.Parallel()
	e := newScriptEnv(t)
	store, err := openStore(e.home)
	if err != nil {
		t.Fatal(err)
	}
	d := taskDraft(t, store)
	if _, err := store.AddTask(d.ID, "改成蓝色"); err != nil {
		t.Fatal(err)
	}
	store.Close()
	e.fakeSlackctl(t, `echo 'Error: dial tcp: lookup slack.com: no such host' >&2; exit 1`)

	cmd := e.command("bash", filepath.Join(e.scripts, "listen.sh"))
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	got := make(chan string, 1)
	go func() {
		line, _ := bufio.NewReader(stdout).ReadString('\n')
		got <- line
	}()
	select {
	case line := <-got:
		if want := `{"type":"autopilot_task","task_id":"1","draft_id":"` + d.ID + `","note":"改成蓝色"}` + "\n"; line != want {
			t.Fatalf("got %q, want %q", line, want)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("no task line while auth test keeps failing")
	}
	var relay int
	for _, c := range childPIDs(t, cmd.Process.Pid) {
		if comm, _ := exec.Command("ps", "-o", "comm=", "-p", strconv.Itoa(c)).Output(); strings.HasSuffix(strings.TrimSpace(string(comm)), "autopilot") {
			relay = c
		}
	}
	if relay == 0 {
		t.Fatal("relay not found among listen.sh's children")
	}
	_ = cmd.Process.Signal(syscall.SIGTERM)
	_ = cmd.Wait()
	if !waitFor(5*time.Second, func() bool { return processGone(relay) }) {
		t.Fatal("the relay outlived listen.sh")
	}
}

// TestRelayPollErrorsGoToTheLog: a database the relay cannot read never reaches stdout or stderr; the error goes to
// listen.log once, and message lines still pass.
func TestRelayPollErrorsGoToTheLog(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	buildAutopilot(t)
	home := filepath.Join(tmp, "home")
	if err := os.MkdirAll(filepath.Join(home, "autopilot.db"), 0o755); err != nil { // a directory: the store cannot open
		t.Fatal(err)
	}
	fifo := filepath.Join(tmp, "out")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	listener := startFakeListener(t)
	const poll = 50 * time.Millisecond
	cmd := exec.Command(autopilotBuild.bin, "listen", "relay", "--home", home,
		"--from", fifo, "--listener", strconv.Itoa(listener.Process.Pid), "--poll", poll.String())
	var stdout, stderr strings.Builder
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	w, err := os.OpenFile(fifo, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	logged := func() bool {
		raw, _ := os.ReadFile(filepath.Join(home, relayLogName))
		return strings.Contains(string(raw), "task poll:")
	}
	if !waitFor(10*time.Second, logged) {
		t.Fatal("the failing poll was not logged")
	}
	time.Sleep(10 * poll) // several more failing polls
	_, _ = w.WriteString("{\"kind\":\"REPLY_OK\"}\n")
	_ = w.Close()
	if err := cmd.Wait(); err != nil {
		t.Fatalf("relay: %v (stderr %q)", err, stderr.String())
	}
	if stdout.String() != "{\"kind\":\"REPLY_OK\"}\n" || stderr.String() != "" {
		t.Fatalf("stdout %q, stderr %q", stdout.String(), stderr.String())
	}
	raw, _ := os.ReadFile(filepath.Join(home, relayLogName))
	if n := strings.Count(string(raw), "task poll:"); n != 1 {
		t.Fatalf("the repeated error is logged once, got %d:\n%s", n, raw)
	}
}

// TestRelayMarksTaskOnlyAfterWriting: with stdout gone the task line is not written, so the task stays unemitted
// (the next listener prints it), and the relay stops its listener.
func TestRelayMarksTaskOnlyAfterWriting(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	buildAutopilot(t)
	home := filepath.Join(tmp, "home")
	store, err := openStore(home)
	if err != nil {
		t.Fatal(err)
	}
	d := taskDraft(t, store)
	added, _ := store.AddTask(d.ID, "")
	store.Close()
	fifo := filepath.Join(tmp, "out")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	listener := startFakeListener(t)
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	_ = r.Close() // nobody reads stdout
	cmd := exec.Command(autopilotBuild.bin, "listen", "relay", "--home", home,
		"--from", fifo, "--listener", strconv.Itoa(listener.Process.Pid))
	cmd.Stdout = w
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	_ = w.Close()
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("a relay that cannot write must fail")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("relay kept running with stdout gone")
	}
	if err := listener.Wait(); err == nil || !strings.Contains(err.Error(), "terminated") {
		t.Fatalf("the relay should have stopped its listener with SIGTERM, got %v", err)
	}
	store, err = openStore(home)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if got, _ := store.GetTask(added.ID); got.EmittedAt != "" {
		t.Fatalf("a task whose line was not written must stay unemitted, got %q", got.EmittedAt)
	}
}

// fakeRelayScripts copies listen.sh into a temp scripts directory whose autopilot.sh runs the real one, except that
// `listen relay` runs relay (a shell snippet). It returns the copied listen.sh.
func fakeRelayScripts(t *testing.T, scripts, relay string) string {
	t.Helper()
	return fakeAutopilotScripts(t, scripts, "if [ \"$1 $2\" = \"listen relay\" ]; then\n"+relay+"\nfi")
}

// fakeAutopilotScripts copies listen.sh into a temp scripts directory whose autopilot.sh runs intercept (a shell
// snippet seeing the arguments) and then the real autopilot.sh. It returns the copied listen.sh.
func fakeAutopilotScripts(t *testing.T, scripts, intercept string) string {
	t.Helper()
	dir := t.TempDir()
	src, err := os.ReadFile(filepath.Join(scripts, "listen.sh"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "listen.sh"), src, 0o755); err != nil {
		t.Fatal(err)
	}
	wrapper := "#!/usr/bin/env bash\n" + intercept + "\nexec bash \"$AP\" \"$@\"\n"
	if err := os.WriteFile(filepath.Join(dir, "autopilot.sh"), []byte(wrapper), 0o755); err != nil {
		t.Fatal(err)
	}
	return filepath.Join(dir, "listen.sh")
}

// waitListenExit runs cmd (started) to its end within limit and returns the final listener state.
func waitListenExit(t *testing.T, cmd *exec.Cmd, home string, limit time.Duration) listenStatus {
	t.Helper()
	done := make(chan struct{})
	go func() { _ = cmd.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(limit):
		t.Fatalf("listen.sh still running after %s", limit)
	}
	store, err := openStore(home)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	return mustListen(t, store)
}

// TestListenFailsWhenTheRelayDoesNotStart: a relay that exits at once (failed build, bad flag) must not leave
// listen.sh waiting forever on its FIFO: it ends within the watchdog interval, failed, with nothing left running.
func TestListenFailsWhenTheRelayDoesNotStart(t *testing.T) {
	t.Parallel()
	e := newScriptEnv(t)
	// A watchdog slow enough that the children can usually be listed with slackctl among them before it ends the
	// script.
	e.set("SLACK_AUTOPILOT_LISTEN_WATCHDOG_MS=3000")
	script := fakeRelayScripts(t, e.scripts, "exit 2")
	e.fakeSlackctl(t, `if [ "$1" = auth ]; then printf '%s\n' "$AUTH_OK"; exit 0; fi
echo $$ > "$STATE_DIR/slackctl.pid"
echo '{"type":"_connected"}'
exec sleep 60
`)
	cmd := e.command("bash", script)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	start := time.Now()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) })
	// The last list taken while listen.sh had children: once slackctl is among them, or when they are all gone
	// (the watchdog came first on a slow machine).
	var all []int
	if !waitFor(10*time.Second, func() bool {
		raw, _ := os.ReadFile(filepath.Join(e.tmp, "slackctl.pid"))
		slack, _ := strconv.Atoi(strings.TrimSpace(string(raw)))
		now := descendants(t, cmd.Process.Pid)
		if len(now) == 0 {
			return len(all) > 0
		}
		all = now
		return slack > 0 && slices.Contains(all, slack)
	}) {
		t.Fatalf("listen.sh did not start its children: %v", all)
	}
	st := waitListenExit(t, cmd, e.home, 15*time.Second)
	if st.State != listenFailed || !strings.Contains(st.Detail, "relay") {
		t.Fatalf("want failed with the relay named, got %+v", st)
	}
	mustAllGo(t, all, 5*time.Second)
	t.Logf("listen.sh ended %.1fs after its start, state %s: %s", time.Since(start).Seconds(), st.State, st.Detail)
}

// TestListenFailsWhenTheRelayDies: the relay killed mid-run ends listen.sh within the watchdog interval with the
// state failed, without waiting for the next Slack message; nothing is left running.
func TestListenFailsWhenTheRelayDies(t *testing.T) {
	t.Parallel()
	l := startListening(t, "bash", "exec sleep 60\n")
	var relay int
	for _, c := range l.helpers {
		if comm, _ := exec.Command("ps", "-o", "comm=", "-p", strconv.Itoa(c)).Output(); strings.HasSuffix(strings.TrimSpace(string(comm)), "autopilot") {
			relay = c
		}
	}
	if relay == 0 {
		t.Fatalf("relay not among the helpers %v", l.helpers)
	}
	all := descendants(t, l.cmd.Process.Pid)
	start := time.Now()
	_ = syscall.Kill(relay, syscall.SIGKILL)
	l.wait(t)
	took := time.Since(start)
	if took > 8*time.Second {
		t.Fatalf("listen.sh took %s to notice the relay was gone", took)
	}
	if st := l.state(t); st.State != listenFailed || !strings.Contains(st.Detail, "relay") {
		t.Fatalf("want failed with the relay named, got %+v", st)
	}
	mustAllGo(t, all, 5*time.Second)
	t.Logf("listen.sh ended %.1fs after the relay was killed", took.Seconds())
}

// TestWatchdogEndsListenerWhenParentGoesDuringAuthRetry: while auth test keeps failing, the parent's death still
// ends listen.sh and its relay.
func TestWatchdogEndsListenerWhenParentGoesDuringAuthRetry(t *testing.T) {
	t.Parallel()
	e := newScriptEnv(t)
	home := e.home
	e.fakeSlackctl(t, `echo 'Error: dial tcp: lookup slack.com: no such host' >&2; exit 1`)
	parent := e.command("sh", "-c", `bash "$0" >/dev/null; true`, filepath.Join(e.scripts, "listen.sh"))
	parent.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := parent.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = syscall.Kill(-parent.Process.Pid, syscall.SIGKILL) })
	var all []int
	waitFor(20*time.Second, func() bool {
		all = descendants(t, parent.Process.Pid)
		return len(all) >= 3
	})
	if len(all) < 3 {
		t.Fatalf("listen.sh did not start its relay and watchdog: %v", all)
	}
	_ = parent.Process.Kill()
	_ = parent.Wait()
	mustAllGo(t, all, 15*time.Second)
	store, err := openStore(home)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if st := mustListen(t, store); st.State != listenStopped {
		t.Fatalf("parent gone: stopped through the trap, got %+v", st)
	}
}
