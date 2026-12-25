package main

import (
	"bytes"
	"crypto/rand"
	"crypto/subtle"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

// The web console: a page on 127.0.0.1 that shows and does what the terminal console does, plus incoming messages and
// desktop alerts. `web start` runs the server in the background; one runs per data directory.
//
// It can post to Slack as the user, so every /api request needs the token in web.json (readable by the user only),
// sent in a header another site cannot set. The page gets it by trading a code that works once and for a minute, so
// the token never appears in a URL, the browser history or a process list.
const (
	webFileName    = "web.json"
	webLockName    = "web.lock"
	webLogName     = "web.log"
	webDefaultPort = 47615
	webTokenHeader = "X-Autopilot-Token"
	webCodeTTL     = time.Minute
	webBodyMax     = 1 << 20
	webStartWait   = 8 * time.Second
	webLockWait    = 5 * time.Second // longer than alertStopWait: a stopping server keeps the lock that long
	alertStopWait  = 3 * time.Second
	webHeaderWait  = 5 * time.Second

	stateWebAutoOpen = "web_auto_open"
	// scriptsDirEnv is set by autopilot.sh; the server needs it to run notifier.sh.
	scriptsDirEnv = "SLACK_AUTOPILOT_SCRIPTS_DIR"
)

//go:embed web/index.html web/app.js web/app.css
var webAssets embed.FS

type webInfo struct {
	PID   int    `json:"pid"`
	Port  int    `json:"port"`
	Token string `json:"token"`
	Build string `json:"build"` // see buildID
	ID    string `json:"id"`    // names this run to answersAt; not a secret

	// See web_domain.go.
	Domain      string `json:"domain,omitempty"`
	DomainURL   string `json:"domain_url,omitempty"`
	DomainToken string `json:"domain_token,omitempty"`
	HoldsPort80 bool   `json:"holds_port80,omitempty"`
}

// buildID tells one build of this binary from another, so `web start` replaces a server left from an older one.
func buildID() string {
	exe, err := os.Executable()
	if err != nil {
		return ""
	}
	fi, err := os.Stat(exe)
	if err != nil {
		return ""
	}
	return fmt.Sprintf("%d-%d", fi.ModTime().UnixNano(), fi.Size())
}

func randomHex(n int) (string, error) {
	raw := make([]byte, n)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	return hex.EncodeToString(raw), nil
}

func writeFileAtomic(path string, data []byte) error {
	tmp := fmt.Sprintf("%s.%d.tmp", path, os.Getpid())
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

func readWebInfo(root string) (webInfo, error) {
	var info webInfo
	raw, err := os.ReadFile(filepath.Join(root, webFileName))
	if err != nil {
		return info, err
	}
	return info, json.Unmarshal(raw, &info)
}

func (i webInfo) url() string { return fmt.Sprintf("http://127.0.0.1:%d/", i.Port) }

// call sends an authenticated request to the running server and decodes its JSON answer into out (if not nil).
func (i webInfo) call(method, path string, out any) error {
	req, err := http.NewRequest(method, i.url()+"api/"+path, nil)
	if err != nil {
		return err
	}
	req.Header.Set(webTokenHeader, i.Token)
	resp, err := (&http.Client{Timeout: 3 * time.Second}).Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("web server answered %s", resp.Status)
	}
	if out == nil {
		return nil
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

type webPing struct {
	PID   int    `json:"pid"`
	Build string `json:"build"`
}

// webLocked reports whether a server holds root's lock.
func webLocked(root string) bool {
	f, err := os.Open(filepath.Join(root, webLockName))
	if err != nil {
		return false
	}
	defer f.Close()
	return errors.Is(syscall.Flock(int(f.Fd()), syscall.LOCK_SH|syscall.LOCK_NB), syscall.EWOULDBLOCK)
}

// runningWeb returns the running server; ok is false when none answers. Nothing is asked unless the lock is held and the
// process that wrote web.json is alive (a server that is starting has the lock before it writes its own): another
// program may have taken the port since, and the request would hand it the token.
func runningWeb(root string) (webInfo, bool) {
	info, err := readWebInfo(root)
	if err != nil || info.Port == 0 || info.PID <= 0 || syscall.Kill(info.PID, 0) != nil || !webLocked(root) {
		return info, false
	}
	var ping webPing
	if err := info.call("GET", "ping", &ping); err != nil {
		return info, false
	}
	info.PID, info.Build = ping.PID, ping.Build
	return info, true
}

func (s *Store) WebAutoOpen() (bool, error) {
	v, err := s.GetState(stateWebAutoOpen)
	return v != "off", err
}

func openURL(url string) error {
	if runtime.GOOS == "linux" {
		// Not waited for: xdg-open may run the browser in the foreground.
		return exec.Command("xdg-open", url).Start()
	}
	return exec.Command("open", url).Run()
}

// openWebPage opens the page signed in, on view (drafts, messages or settings; empty keeps the page's own choice).
func openWebPage(root, view string) error {
	info, ok := runningWeb(root)
	if !ok {
		return errors.New("the web console is not running; start it with: autopilot web start")
	}
	var c struct {
		Code string `json:"code"`
	}
	if err := info.call("POST", "code", &c); err != nil {
		return err
	}
	return openURL(info.pageURL() + "#code=" + c.Code + "&view=" + view)
}

func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// webOpenCommand is the shell command a clicked notification runs to open the page.
func webOpenCommand(root, view string) (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	// A click runs with launchd's environment. If the server has to be started, it needs this one's PATH (for slackctl)
	// and scripts directory.
	return strings.Join([]string{"env", "PATH=" + shellQuote(os.Getenv("PATH")), scriptsDirEnv + "=" + shellQuote(os.Getenv(scriptsDirEnv)),
		shellQuote(exe), "web", "open", view, "--home", shellQuote(root)}, " "), nil
}

func startWeb(root string) (webInfo, error) {
	if info, ok := runningWeb(root); ok {
		if info.Build == buildID() {
			return info, nil
		}
		if err := stopWeb(root); err != nil {
			return info, err
		}
	}
	exe, err := os.Executable()
	if err != nil {
		return webInfo{}, err
	}
	if err := os.MkdirAll(root, 0o700); err != nil {
		return webInfo{}, err
	}
	logPath := filepath.Join(root, webLogName)
	logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return webInfo{}, err
	}
	defer logFile.Close()
	cmd := exec.Command(exe, "web", "serve", "--home", root)
	cmd.Stdout, cmd.Stderr = logFile, logFile
	// Its own session, so it outlives the agent's shell and terminal.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return webInfo{}, err
	}
	_ = cmd.Process.Release()
	for deadline := time.Now().Add(webStartWait); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		if info, ok := runningWeb(root); ok {
			return info, nil
		}
	}
	return webInfo{}, fmt.Errorf("the web console did not start; see %s", logPath)
}

func stopWeb(root string) error {
	info, ok := runningWeb(root)
	if !ok {
		return nil
	}
	if err := info.call("POST", "shutdown", nil); err != nil {
		return err
	}
	for deadline := time.Now().Add(webStartWait); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		if _, ok := runningWeb(root); !ok {
			return nil
		}
	}
	return errors.New("the web console did not stop")
}

func runWebCLI(root string, args []string) int {
	fs := flag.NewFlagSet("web", flag.ContinueOnError)
	homeFlag := fs.String("home", root, "autopilot data directory")
	jsonFlag := fs.Bool("json", false, "output JSON")
	noOpen := fs.Bool("no-open", false, "start: do not open the page in the browser")
	port := fs.Int("port", 0, "serve: port on 127.0.0.1 (default: the last one used)")
	pos, err := parseFlagsAnyOrder(fs, args)
	if err != nil {
		return 2
	}
	sub, view := "status", ""
	if len(pos) > 0 {
		sub = pos[0]
	}
	if len(pos) > 1 {
		view = pos[1]
	}
	if len(pos) > 2 || (view != "" && (sub != "open" || (view != "drafts" && view != "messages" && view != "settings"))) {
		fmt.Fprintln(os.Stderr, "usage: autopilot web start [--no-open] | open [drafts|messages|settings] | status [--json] | stop | click-command")
		return 2
	}
	home, err := filepath.Abs(*homeFlag)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if sub == "serve" {
		if err := serveWeb(home, *port); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		return 0
	}

	store, err := openCLIStore(home)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer store.Close()
	autoOpen, err := store.WebAutoOpen()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	switch sub {
	case "start":
		_, err = startWeb(home)
		if err == nil && autoOpen && !*noOpen {
			// The server runs either way: print its address below.
			if openErr := openWebPage(home, view); openErr != nil {
				fmt.Fprintf(os.Stderr, "warning: could not open the browser: %v\n", openErr)
			}
		}
	case "open":
		if _, err = startWeb(home); err == nil {
			err = openWebPage(home, view)
		}
	case "stop":
		err = stopWeb(home)
	case "click-command":
		// For review-nag.sh: what a click on a draft notification runs, when the page is the user's console.
		if _, ok := runningWeb(home); !ok || !autoOpen {
			return 1
		}
		var cmd string
		if cmd, err = webOpenCommand(home, "drafts"); err == nil {
			fmt.Println(cmd)
			return 0
		}
	case "status":
	default:
		fmt.Fprintf(os.Stderr, "unknown web subcommand: %s (start|open|status|stop|click-command)\n", sub)
		return 2
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	info, ok := runningWeb(home)
	if *jsonFlag {
		out := map[string]any{"running": ok, "auto_open": autoOpen}
		if ok {
			out["url"], out["pid"] = info.pageURL(), info.PID
		}
		raw, _ := json.Marshal(out)
		fmt.Println(string(raw))
		return 0
	}
	if ok {
		fmt.Println(T("cli.web.running", info.pageURL()))
	} else {
		fmt.Println(T("cli.web.stopped"))
	}
	return 0
}

type webServer struct {
	store   *Store
	root    string
	scripts string
	info    webInfo
	host    string
	alerts  *alerter
	quit    func()
	// stopping makes ping fail, so that nobody takes a server that is about to exit for a running one.
	stopping atomic.Bool

	domainMu sync.Mutex // held while the name or port 80 changes; guards httpLn and httpSrv
	httpPort int        // webHTTPPort, but for tests
	httpLn   net.Listener
	httpSrv  *http.Server

	mu     sync.Mutex // guards the fields below and info's Domain fields
	name   string     // the accepted name; domain follows once it is known what came of it
	domain webDomain
	codes  map[string]time.Time
	// Slack facts asked for once: the workspace URL (for links) and the directory (for pickers).
	workspace string
	team      string
	directory map[string]directoryCache
}

func newWebServer(store *Store, root, scripts string, info webInfo, quit func()) *webServer {
	ws := &webServer{store: store, root: root, scripts: scripts, info: info, host: fmt.Sprintf("127.0.0.1:%d", info.Port),
		quit: quit, httpPort: webHTTPPort, codes: map[string]time.Time{}, directory: map[string]directoryCache{}}
	ws.alerts = newAlerter(store, root, scripts, func(m Message) (string, string) { return ws.appLink(m), ws.permalink(m) })
	return ws
}

func listenLoopback(ports ...int) (net.Listener, error) {
	var err error
	for _, p := range ports {
		var ln net.Listener
		if ln, err = net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", p)); err == nil {
			return ln, nil
		}
	}
	return nil, err
}

func serveWeb(root string, port int) error {
	if err := os.MkdirAll(root, 0o700); err != nil {
		return err
	}
	// The lock lives as long as the process, so two starts at once never leave two servers alerting twice.
	lock, err := os.OpenFile(filepath.Join(root, webLockName), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer lock.Close()
	// A server that is just stopping, or a webLocked probe, holds the lock for a moment.
	for deadline := time.Now().Add(webLockWait); ; time.Sleep(20 * time.Millisecond) {
		if err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err == nil {
			break
		}
		if time.Now().After(deadline) {
			return errors.New("another web console is running for this data directory")
		}
	}
	// notifier.sh names its app in the language saved in this data directory.
	if err := os.Setenv("SLACK_AUTOPILOT_HOME", root); err != nil {
		return err
	}
	// The port and token stay the same across restarts, so an open or bookmarked page keeps working.
	info, _ := readWebInfo(root)
	savedPort := info.Port
	ports := []int{info.Port, webDefaultPort, 0}
	if port != 0 {
		ports = []int{port}
	} else if info.Port == 0 {
		ports = ports[1:]
	}
	ln, err := listenLoopback(ports...)
	if err != nil {
		return err
	}
	info.Port, info.PID, info.Build = ln.Addr().(*net.TCPAddr).Port, os.Getpid(), buildID()
	// On a new port the token is new too: whatever program took the old port may have been sent the old one.
	if info.Token == "" || info.Port != savedPort {
		if info.Token, err = randomHex(32); err != nil {
			return err
		}
	}
	info.DomainToken = "" // port 80 was free while no server ran
	if info.ID, err = randomHex(8); err != nil {
		return err
	}
	store, err := openCLIStore(root)
	if err != nil {
		return err
	}
	defer store.Close()

	stop := make(chan struct{})
	quit := sync.OnceFunc(func() { close(stop) })
	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, syscall.SIGINT, syscall.SIGTERM)
	go func() { <-sigs; quit() }()

	ws := newWebServer(store, root, os.Getenv(scriptsDirEnv), info, quit)
	go ws.loadWorkspace()
	alertsDone := make(chan struct{})
	go func() { defer close(alertsDone); ws.alerts.run(stop) }()
	srv := &http.Server{Handler: ws.handler(), ReadHeaderTimeout: webHeaderWait}
	go func() {
		<-stop
		// First, so that port 80 is free once the server counts as stopped.
		ws.domainMu.Lock()
		ws.releaseHTTPPort()
		ws.domainMu.Unlock()
		ws.stopping.Store(true)
		// Let the answer to the shutdown request go out.
		time.Sleep(100 * time.Millisecond)
		// The alert loop removes the file the alert window lives by.
		select {
		case <-alertsDone:
		case <-time.After(alertStopWait):
			ws.alerts.closeWindow()
		}
		_ = srv.Close()
	}()
	served := make(chan error, 1)
	go func() { served <- srv.Serve(ln) }()
	// Writes web.json, which tells the commands that the server is ready.
	if err := ws.startDomain(); err != nil {
		return err
	}
	go func() {
		tick := time.NewTicker(webDomainCheck)
		defer tick.Stop()
		for {
			select {
			case <-stop:
				return
			case <-tick.C:
				if err := ws.recheckDomain(); err != nil {
					fmt.Fprintln(os.Stderr, "custom domain:", err)
				}
			}
		}
	}()
	if err := <-served; !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

func (ws *webServer) handler() http.Handler {
	api := http.NewServeMux()
	ws.routes(api)
	mux := http.NewServeMux()
	for path, asset := range map[string]struct{ file, mime string }{
		"/{$}":     {"index.html", "text/html"},
		"/app.js":  {"app.js", "text/javascript"},
		"/app.css": {"app.css", "text/css"},
	} {
		mux.HandleFunc("GET "+path, func(w http.ResponseWriter, _ *http.Request) {
			data, err := webAssets.ReadFile("web/" + asset.file)
			if err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			w.Header().Set("Content-Type", asset.mime+"; charset=utf-8")
			_, _ = w.Write(data)
		})
	}
	mux.HandleFunc("POST /api/session", ws.handleSession)
	mux.HandleFunc("GET /api/hello", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, ws.info.ID) })
	mux.HandleFunc("/api/", func(w http.ResponseWriter, r *http.Request) {
		token, ok := ws.tokenFor(r.Host)
		if !ok || token == "" || subtle.ConstantTimeCompare([]byte(r.Header.Get(webTokenHeader)), []byte(token)) != 1 {
			// The command that opens a signed-in page; only this origin can read the answer.
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnauthorized)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "not signed in",
				"command": ws.openCommand()})
			return
		}
		api.ServeHTTP(w, r)
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self'; connect-src 'self'; img-src data:; base-uri 'none'; form-action 'none'; frame-ancestors 'none'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Cache-Control", "no-store")
		// Only the literal address and the user's own name: a site that rebinds its name to 127.0.0.1 is refused.
		if _, ok := ws.tokenFor(r.Host); !ok {
			writeError(w, http.StatusForbidden, errors.New("wrong host"))
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, webBodyMax)
		mux.ServeHTTP(w, r)
	})
}

// openCommand is what a page that is not signed in tells the user to run.
func (ws *webServer) openCommand() string {
	return "bash " + shellQuote(filepath.Join(ws.scripts, "autopilot.sh")) + " web open"
}

func writeJSON(w http.ResponseWriter, v any) {
	var buf bytes.Buffer
	if err := json.NewEncoder(&buf).Encode(v); err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(buf.Bytes())
}

func writeError(w http.ResponseWriter, code int, err error) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
}

func (ws *webServer) newCode() (string, error) {
	code, err := randomHex(16)
	if err != nil {
		return "", err
	}
	ws.mu.Lock()
	defer ws.mu.Unlock()
	for c, at := range ws.codes {
		if time.Since(at) > webCodeTTL {
			delete(ws.codes, c)
		}
	}
	ws.codes[code] = time.Now()
	return code, nil
}

func (ws *webServer) handleSession(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Code string `json:"code"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	ws.mu.Lock()
	at, ok := ws.codes[in.Code]
	delete(ws.codes, in.Code)
	ws.mu.Unlock()
	if !ok || time.Since(at) > webCodeTTL {
		writeError(w, http.StatusUnauthorized, errors.New("this sign-in link was used or has expired"))
		return
	}
	token, _ := ws.tokenFor(r.Host)
	writeJSON(w, map[string]string{"token": token})
}

func readJSON(w http.ResponseWriter, r *http.Request, out any) bool {
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	err := dec.Decode(out)
	if err == nil && dec.Decode(&struct{}{}) != io.EOF {
		err = errors.New("unexpected data after the JSON body")
	}
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return false
	}
	return true
}

// nagRunning reports whether review-nag.sh (draft reminders and auto-send) runs for this data directory.
func nagRunning(root string) bool {
	raw, err := os.ReadFile(filepath.Join(root, "review-nag.pid"))
	if err != nil {
		return false
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	return err == nil && pidRuns(pid, "review-nag.sh")
}
