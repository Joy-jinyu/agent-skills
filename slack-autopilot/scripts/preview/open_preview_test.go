package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

type previewEnv struct {
	t      *testing.T
	script string
	bin    string
	log    string
	env    map[string]string
}

func newPreviewEnv(t *testing.T, stubs map[string]string) *previewEnv {
	t.Helper()
	tmp := t.TempDir()
	bin := filepath.Join(tmp, "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(tmp, "calls.log")
	// Add a default ps stub that reports no running preview process unless overridden.
	all := map[string]string{
		"ps":    "exit 0",
		"uname": "echo Linux",
	}
	for k, v := range stubs {
		all[k] = v
	}
	// "ps eww" reads one process's environment (PS_ENV); any other call lists processes.
	all["ps"] = `case "$1" in eww) printf '%s\n' "$PS_ENV"; exit 0 ;; esac` + "\n" + all["ps"]
	for name, body := range all {
		p := filepath.Join(bin, name)
		if err := os.WriteFile(p, []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// Resolve the script path relative to this test package (scripts/preview -> scripts/open-preview.sh).
	script, err := filepath.Abs(filepath.Join("..", "open-preview.sh"))
	if err != nil {
		t.Fatal(err)
	}
	// Ensure standard utilities (awk, dirname, sleep) stay reachable while hiding real multiplexers/terminals.
	sysBin := filepath.Join(tmp, "sys")
	if err := os.MkdirAll(sysBin, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, util := range []string{"awk", "bash", "cat", "dirname", "env", "sleep"} {
		if target, err := exec.LookPath(util); err == nil {
			if err := os.Symlink(target, filepath.Join(sysBin, util)); err != nil {
				t.Fatal(err)
			}
		}
	}
	return &previewEnv{
		t:      t,
		script: script,
		bin:    bin,
		log:    log,
		env: map[string]string{
			"PATH":            bin + string(os.PathListSeparator) + sysBin,
			"CALL_LOG":        log,
			"HOME":            tmp,
			"TMUX":            "",
			"ZELLIJ":          "",
			"STY":             "",
			"WEZTERM_PANE":    "",
			"KITTY_WINDOW_ID": "",
			"TERM_PROGRAM":    "",
		},
	}
}

func (p *previewEnv) run(extra ...string) (int, string, string) {
	p.t.Helper()
	cmd := exec.Command("/bin/bash", append([]string{p.script}, extra...)...)
	envMap := make(map[string]string, len(p.env))
	for k, v := range p.env {
		envMap[k] = v
	}
	env := make([]string, 0, len(envMap))
	for k, v := range envMap {
		if v != "" {
			env = append(env, k+"="+v)
		}
	}
	cmd.Env = env
	var outBuf, errBuf strings.Builder
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf
	err := cmd.Run()
	code := 0
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			code = ee.ExitCode()
		} else {
			p.t.Fatalf("failed to run open-preview.sh: %v", err)
		}
	}
	calls := ""
	if b, err := os.ReadFile(p.log); err == nil {
		calls = string(b)
	}
	return code, outBuf.String() + errBuf.String(), calls
}

func TestOpenPreviewNoTmuxManualFallback(t *testing.T) {
	e := newPreviewEnv(t, nil)
	code, out, calls := e.run()
	if code != 1 {
		t.Fatalf("exit=%d, want 1; out=%q", code, out)
	}
	if !strings.Contains(out, "run manually:") || !strings.Contains(out, "preview.sh") {
		t.Fatalf("expected manual preview command, got %q", out)
	}
	if calls != "" {
		t.Fatalf("expected no launcher calls, got %q", calls)
	}
}

func TestOpenPreviewDetectsExistingProcess(t *testing.T) {
	for _, tc := range []struct {
		name string
		ps   string
		want string
		home string
	}{
		{"preview.sh", `printf '4242 ? bash /tmp/skill/scripts/preview.sh\n'`, "already open (pid 4242)", ""},
		{"preview.sh with env", `printf '4243 ? env SLACK_AUTOPILOT_HOME=/tmp/h bash /tmp/skill/scripts/preview.sh\n'`, "already open (pid 4243)", ""},
		{"preview.sh with abs env and bash", `printf '4244 ? /usr/bin/env SLACK_AUTOPILOT_HOME=/tmp/h /bin/bash /tmp/skill/scripts/preview.sh\n'`, "already open (pid 4244)", ""},
		{"preview.sh with spaced env value", `printf '4245 ? env SLACK_AUTOPILOT_HOME=/tmp/custom home bash /tmp/skill/scripts/preview.sh\n'`, "already open (pid 4245)", ""},
		{"preview.sh quoted with spaces", `printf "4246 ? bash '/tmp/my skill/scripts/preview.sh'\n"`, "already open (pid 4246)", ""},
		{"preview.sh separately quoted tokens", `printf "4247 ? 'bash' '/tmp/my skill/scripts/preview.sh'\n"`, "already open (pid 4247)", ""},
		{"autopilot preview binary", `printf '5150 ? /tmp/cache/slack-autopilot/abcd/autopilot preview\n'`, "already open (pid 5150)", ""},
		{"autopilot preview spaced binary path", `printf '5151 ? /tmp/Jane Doe/.cache/slack-autopilot/abcd/autopilot preview\n'`, "already open (pid 5151)", ""},
		{"autopilot preview separately quoted", `printf "5154 ? '/tmp/my dir/autopilot' 'preview'\n"`, "already open (pid 5154)", ""},
		{"autopilot preview spaced home", `printf '5152 ? /tmp/autopilot preview --home /tmp/my home\n'`, "already open (pid 5152)", "/tmp/my home"},
		{"autopilot bare cache binary", `printf '5153 ? /tmp/cache/slack-autopilot/abcd/autopilot\n'`, "already open (pid 5153)", ""},
		{"autopilot quoted spaced cache binary", `printf "5155 ? '/tmp/Jane Doe/.cache/slack-autopilot/abcd/autopilot'\n"`, "already open (pid 5155)", ""},
		{"autopilot.sh preview", `printf '6160 ? bash /tmp/skill/scripts/autopilot.sh preview\n'`, "already open (pid 6160)", ""},
		{"autopilot.sh preview quoted", `printf "6161 ? bash '/tmp/my skill/scripts/autopilot.sh' preview\n"`, "already open (pid 6161)", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newPreviewEnv(t, map[string]string{
				"ps":     tc.ps,
				"zellij": `echo "zellij $*" >>"$CALL_LOG"`,
			})
			e.env["ZELLIJ"] = "0"
			e.env["SLACK_AUTOPILOT_HOME"] = tc.home
			code, out, calls := e.run()
			if code != 0 || !strings.Contains(out, tc.want) {
				t.Fatalf("exit=%d out=%q, want %q", code, out, tc.want)
			}
			if calls != "" {
				t.Fatalf("should not launch when already running; calls=%q", calls)
			}
		})
	}
}

func TestOpenPreviewIgnoresUnrelatedProcesses(t *testing.T) {
	e := newPreviewEnv(t, map[string]string{
		"ps": strings.Join([]string{
			`printf '100 ? vim /tmp/skill/scripts/preview.sh\n'`,
			`printf '101 ? bash /tmp/skill/scripts/open-preview.sh\n'`,
			`printf '102 ? /tmp/cache/slack-autopilot/abcd/autopilot listen relay\n'`,
			`printf '103 ? bash -n slack-autopilot/scripts/preview.sh\n'`,
			`printf '104 ? bash -c echo /tmp/preview.sh\n'`,
			`printf '105 ? env SLACK_AUTOPILOT_HOME=/tmp/h bash -n /tmp/skill/scripts/preview.sh\n'`,
			`printf '106 ? /usr/local/bin/autopilot\n'`,
			`printf '107 ? vim /tmp/autopilot preview\n'`,
			`printf '108 ? echo /tmp/autopilot preview\n'`,
			`printf '109 ? ls /tmp/alice/.cache/slack-autopilot/abcd/autopilot\n'`,
			`printf '110 ? rm -f /tmp/alice/.cache/slack-autopilot/abcd/autopilot\n'`,
			`printf '111 ? bash -c /tmp/autopilot preview\n'`,
			`printf '112 ? /usr/bin/ls /tmp/alice/.cache/slack-autopilot/abcd/autopilot\n'`,
		}, "\n"),
	})
	code, out, _ := e.run("--check")
	if code != 1 || !strings.Contains(out, "not running") {
		t.Fatalf("unrelated processes should not match; exit=%d out=%q", code, out)
	}
}

func TestOpenPreviewMatchesDataDirectory(t *testing.T) {
	const list = `printf '4242 ? /tmp/cache/slack-autopilot/abcd/autopilot preview\n'`
	for _, tc := range []struct {
		name  string
		ps    string
		psEnv string
		home  string
		reuse bool
	}{
		{"same directory", list, "autopilot preview HOME=/h SLACK_AUTOPILOT_HOME=/tmp/a PATH=/bin", "/tmp/a", true},
		{"same directory, trailing slash", list, "autopilot preview HOME=/h SLACK_AUTOPILOT_HOME=/tmp/a/ PATH=/bin", "/tmp/a", true},
		{"same directory with spaces", list, "autopilot preview HOME=/h SLACK_AUTOPILOT_HOME=/tmp/my home PATH=/bin X=1", "/tmp/my home", true},
		{"other directory", list, "autopilot preview HOME=/h SLACK_AUTOPILOT_HOME=/tmp/a PATH=/bin", "/tmp/b", false},
		{"panel on the default directory", list, "autopilot preview HOME=/h PATH=/bin", "/tmp/b", false},
		{"both on the default directory", list, "autopilot preview HOME=$HOME PATH=/bin", "", true},
		{"panel under another HOME", list, "autopilot preview HOME=/h PATH=/bin", "", false},
		{"empty variable means the default", list, "autopilot preview SLACK_AUTOPILOT_HOME= HOME=$HOME", "", true},
		{"exported function after the variable", list, "autopilot preview HOME=/h SLACK_AUTOPILOT_HOME=/tmp/a BASH_FUNC_which%%=() { true; }", "/tmp/a", true},
		{"environment not readable", list, "autopilot preview", "/tmp/b", true},
		{"home flag wins", `printf '4242 ? /tmp/autopilot preview --home /tmp/b\n'`, "autopilot preview HOME=/h SLACK_AUTOPILOT_HOME=/tmp/a", "/tmp/b", true},
		{"second panel matches", list + "\n" + `printf '4243 ? /tmp/autopilot preview --home /tmp/b\n'`, "autopilot preview HOME=/h", "/tmp/b", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newPreviewEnv(t, map[string]string{"ps": tc.ps})
			e.env["PS_ENV"] = strings.ReplaceAll(tc.psEnv, "$HOME", e.env["HOME"])
			e.env["SLACK_AUTOPILOT_HOME"] = tc.home
			code, out, _ := e.run("--check")
			if reused := code == 0 && strings.Contains(out, "already open"); reused != tc.reuse {
				t.Fatalf("reused=%v, want %v; exit=%d out=%q", reused, tc.reuse, code, out)
			}
		})
	}
}

// useRealTmux points the environment at a private tmux server with one session, and at a copy of the script whose
// preview.sh only sleeps. It returns a function that runs tmux on that server.
func (p *previewEnv) useRealTmux(session string) func(args ...string) string {
	t := p.t
	t.Helper()
	tmuxBin, err := exec.LookPath("tmux")
	if err != nil {
		t.Skip("tmux is not installed")
	}
	// Socket paths are limited to about 100 bytes, which t.TempDir() can exceed.
	dir, err := os.MkdirTemp("/tmp", "open-preview")
	if err != nil {
		t.Fatal(err)
	}
	sock := filepath.Join(dir, "sock")
	src, err := os.ReadFile(p.script)
	if err != nil {
		t.Fatal(err)
	}
	p.script = filepath.Join(dir, "open-preview.sh")
	for path, body := range map[string]string{
		p.script:                         string(src),
		filepath.Join(dir, "preview.sh"): "sleep 30\n",
		filepath.Join(p.bin, "tmux"):     "#!/bin/sh\nexec '" + tmuxBin + "' -S '" + sock + "' -f /dev/null \"$@\"\n",
	} {
		if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	tmux := func(args ...string) string {
		t.Helper()
		out, err := exec.Command(tmuxBin, append([]string{"-S", sock, "-f", "/dev/null"}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("tmux %v: %v: %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	t.Cleanup(func() {
		_ = exec.Command(tmuxBin, "-S", sock, "kill-server").Run()
		_ = os.RemoveAll(dir)
	})
	t.Setenv("SLACK_AUTOPILOT_HOME", "/tmp/from-tmux-server")
	tmux("new-session", "-d", "-s", session, "-n", "main", "sleep 60")
	p.env["TMUX"] = sock + ",1,0"
	return tmux
}

func TestOpenPreviewRealTmuxOpensInCurrentSession(t *testing.T) {
	for _, tc := range []struct {
		name     string
		session  string
		leftover bool
		want     string
	}{
		{"named session", "work", false, "work:main work:slack-review"},
		{"numeric session name", "0", false, "0:main 0:slack-review"},
		{"window of the same name already there", "work", true, "work:main work:slack-review work:slack-review"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newPreviewEnv(t, nil)
			tmux := e.useRealTmux(tc.session)
			if tc.leftover {
				tmux("new-window", "-d", "-t", "="+tc.session+":", "-n", "slack-review", "sleep 60")
			}
			code, out, _ := e.run()
			if code != 0 || !strings.Contains(out, "opened in tmux "+tc.session+":") {
				t.Fatalf("exit=%d out=%q", code, out)
			}
			// The caller's data directory is passed on, not the one the tmux server was started with.
			if start := tmux("list-panes", "-a", "-F", "#{pane_start_command}"); !strings.Contains(start, "SLACK_AUTOPILOT_HOME="+e.env["HOME"]+"/.slack-autopilot ") {
				t.Fatalf("start commands=%q, want the caller's data directory", start)
			}
			got := strings.Join(strings.Fields(tmux("list-windows", "-a", "-F", "#{session_name}:#{window_name}")), " ")
			if got != tc.want {
				t.Fatalf("windows=%q, want %q", got, tc.want)
			}
		})
	}
}

func TestOpenPreviewRealTmuxReportsExistingWindow(t *testing.T) {
	e := newPreviewEnv(t, map[string]string{
		"ps": `printf '4242 %s /tmp/cache/slack-autopilot/abcd/autopilot preview\n' "$PANE_TTY"`,
	})
	tmux := e.useRealTmux("work")
	e.env["PANE_TTY"] = strings.TrimPrefix(tmux("display-message", "-p", "-t", "=work:main", "#{pane_tty}"), "/dev/")
	code, out, _ := e.run()
	if code != 0 || !strings.Contains(out, "already open in tmux work:0 (main)") {
		t.Fatalf("exit=%d out=%q", code, out)
	}
}

func TestOpenPreviewIgnoresTmuxPaneWhoseConsoleQuit(t *testing.T) {
	e := newPreviewEnv(t, nil)
	tmux := e.useRealTmux("work")
	tmux("new-window", "-d", "-t", "=work:", "-n", "slack-review", "bash /tmp/skill/scripts/preview.sh; exec sleep 60")
	code, out, _ := e.run("--check")
	if code != 1 || !strings.Contains(out, "not running") {
		t.Fatalf("a pane left behind by a closed console should not match; exit=%d out=%q", code, out)
	}
}

func TestOpenPreviewMultiplexersWithoutTmux(t *testing.T) {
	for _, tc := range []struct {
		name    string
		envKey  string
		envVal  string
		binName string
		wantOut string
		wantCmd string
	}{
		{"zellij", "ZELLIJ", "0", "zellij", "opened in zellij tab slack-review", "zellij action new-tab --no-focus --name slack-review -- env SLACK_AUTOPILOT_HOME="},
		{"screen", "STY", "1234.pts-0", "screen", "opened in screen window slack-review", "screen -S 1234.pts-0 -X screen -t slack-review env SLACK_AUTOPILOT_HOME="},
		{"wezterm", "WEZTERM_PANE", "7", "wezterm", "opened in wezterm tab", "wezterm cli spawn -- env SLACK_AUTOPILOT_HOME="},
		{"kitty", "KITTY_WINDOW_ID", "3", "kitty", "opened in kitty tab slack-review", "kitty @ launch --type=tab --tab-title=slack-review env SLACK_AUTOPILOT_HOME="},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newPreviewEnv(t, map[string]string{
				tc.binName: `echo "` + tc.binName + ` $*" >>"$CALL_LOG"`,
			})
			e.env[tc.envKey] = tc.envVal
			code, out, calls := e.run()
			if code != 0 || !strings.Contains(out, tc.wantOut) {
				t.Fatalf("exit=%d out=%q, want %q", code, out, tc.wantOut)
			}
			if !strings.Contains(calls, tc.wantCmd) {
				t.Fatalf("calls=%q, want substring %q", calls, tc.wantCmd)
			}
		})
	}
}

func TestOpenPreviewKittyFailureFallsThrough(t *testing.T) {
	e := newPreviewEnv(t, map[string]string{
		"kitty": `echo "kitty fail" >>"$CALL_LOG"; exit 1`,
	})
	e.env["KITTY_WINDOW_ID"] = "3"
	code, out, calls := e.run()
	if code != 1 || !strings.Contains(out, "run manually:") {
		t.Fatalf("expected manual fallback after kitty failure; exit=%d out=%q", code, out)
	}
	if !strings.Contains(calls, "kitty fail") {
		t.Fatalf("expected kitty attempt; calls=%q", calls)
	}
}

func TestOpenPreviewMacOSTerminalsWithoutTmux(t *testing.T) {
	for _, tc := range []struct {
		name    string
		bundle  string
		prog    string
		wantOut string
		wantApp string
	}{
		{"iTerm2", "com.googlecode.iterm2", "iTerm.app", "opened in iTerm2 tab", `tell application "iTerm2"`},
		{"Terminal.app", "com.apple.Terminal", "Apple_Terminal", "opened in Terminal window", `tell application "Terminal"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newPreviewEnv(t, map[string]string{
				"uname":     "echo Darwin",
				"osascript": `cat >>"$CALL_LOG"; echo "ARGS:$*" >>"$CALL_LOG"`,
			})
			e.env["__CFBundleIdentifier"] = tc.bundle
			e.env["TERM_PROGRAM"] = tc.prog
			code, out, calls := e.run()
			if code != 0 || !strings.Contains(out, tc.wantOut) {
				t.Fatalf("exit=%d out=%q, want %q", code, out, tc.wantOut)
			}
			if !strings.Contains(calls, tc.wantApp) || !strings.Contains(calls, "preview.sh") {
				t.Fatalf("calls=%q, want app %q and preview.sh", calls, tc.wantApp)
			}
		})
	}
}

func TestOpenPreviewTmuxInsideAndFallback(t *testing.T) {
	tmuxStub := `
echo "tmux $*" >>"$CALL_LOG"
case "$1" in
  list-panes) exit 1 ;;
  display-message) echo "dev" ;;
  has-session) exit 1 ;;
  new-window) echo "%5 3" ;;
  new-session|capture-pane) exit 0 ;;
esac
`
	t.Run("inside tmux", func(t *testing.T) {
		e := newPreviewEnv(t, map[string]string{"tmux": tmuxStub})
		e.env["TMUX"] = "/tmp/tmux,1,0"
		code, out, calls := e.run()
		if code != 0 || !strings.Contains(out, "opened in tmux dev:3 (slack-review)") {
			t.Fatalf("exit=%d out=%q", code, out)
		}
		if !strings.Contains(calls, "-t =dev: -n slack-review") {
			t.Fatalf("calls=%q", calls)
		}
	})
	t.Run("outside tmux fallback", func(t *testing.T) {
		e := newPreviewEnv(t, map[string]string{"tmux": tmuxStub})
		code, out, calls := e.run()
		if code != 0 || !strings.Contains(out, "opened in tmux slack-autopilot:3 (slack-review") || !strings.Contains(out, "tmux attach -t slack-autopilot") {
			t.Fatalf("exit=%d out=%q", code, out)
		}
		if !strings.Contains(calls, "tmux new-session -d -s slack-autopilot") {
			t.Fatalf("calls=%q", calls)
		}
	})
}

func TestOpenPreviewPassesSlackAutopilotHome(t *testing.T) {
	t.Run("argv launcher", func(t *testing.T) {
		e := newPreviewEnv(t, map[string]string{
			"zellij": `echo "zellij $*" >>"$CALL_LOG"`,
		})
		e.env["ZELLIJ"] = "0"
		e.env["SLACK_AUTOPILOT_HOME"] = "/tmp/custom home"
		code, out, calls := e.run()
		if code != 0 || !strings.Contains(out, "opened in zellij tab slack-review") {
			t.Fatalf("exit=%d out=%q", code, out)
		}
		if !strings.Contains(calls, "env SLACK_AUTOPILOT_HOME=/tmp/custom home bash ") {
			t.Fatalf("calls=%q", calls)
		}
	})
	t.Run("shell launcher escaping", func(t *testing.T) {
		e := newPreviewEnv(t, nil)
		e.env["SLACK_AUTOPILOT_HOME"] = "/tmp/custom home"
		code, out, _ := e.run()
		if code != 1 || !strings.Contains(out, `env SLACK_AUTOPILOT_HOME=/tmp/custom\ home bash `) {
			t.Fatalf("expected shell-escaped SLACK_AUTOPILOT_HOME; exit=%d out=%q", code, out)
		}
	})
}
