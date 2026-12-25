package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// domainTest is a console on real ports: its own, and a free one in place of port 80.
type domainTest struct {
	t    *testing.T
	ws   *webServer
	base string
	port int // stands in for port 80
}

type domainAnswer struct {
	status int
	open   string
	domain webDomain
}

func freePort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", ":0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port
}

func newDomainTest(t *testing.T) *domainTest {
	t.Helper()
	store, err := openStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	ws := newWebServer(store, store.root, "", webInfo{Port: port, Token: testToken, ID: "this-run"}, func() {})
	ws.httpPort = freePort(t)
	srv := &http.Server{Handler: ws.handler()}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() {
		ws.domainMu.Lock()
		ws.releaseHTTPPort()
		ws.domainMu.Unlock()
		_ = srv.Close()
		store.Close()
	})
	return &domainTest{t: t, ws: ws, base: fmt.Sprintf("http://127.0.0.1:%d", port), port: ws.httpPort}
}

// do sends a request to the server at base as if the browser had opened it under host.
func (d *domainTest) do(method, base, host, path, token, body string) (int, string) {
	d.t.Helper()
	req, err := http.NewRequest(method, base+path, strings.NewReader(body))
	if err != nil {
		d.t.Fatal(err)
	}
	req.Host = host
	req.Header.Set(webTokenHeader, token)
	client := http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{DisableKeepAlives: true}}
	resp, err := client.Do(req)
	if err != nil {
		return 0, err.Error()
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(raw)
}

func (d *domainTest) mainHost() string { return strings.TrimPrefix(d.base, "http://") }
func (d *domainTest) bareBase() string { return fmt.Sprintf("http://127.0.0.1:%d", d.port) }
func (d *domainTest) bareHost(name string) string {
	return fmt.Sprintf("%s:%d", name, d.port)
}

// save changes the setting from the page at base and host, and reads the outcome back the way the page does.
func (d *domainTest) save(base, host, token, name string, port80 bool) domainAnswer {
	d.t.Helper()
	status, body := d.do("PUT", base, host, "/api/domain", token, fmt.Sprintf(`{"name":%q,"use_port80":%v}`, name, port80))
	var out struct{ Open string }
	_ = json.Unmarshal([]byte(body), &out)
	var state webState
	if _, raw := d.do("GET", d.base, d.mainHost(), "/api/state", testToken, ""); json.Unmarshal([]byte(raw), &state) != nil {
		d.t.Fatalf("state: %s", raw)
	}
	return domainAnswer{status: status, open: out.Open, domain: state.Settings.Domain}
}

// signIn redeems the code in an open address at that address, and returns the token the page there would keep.
func (d *domainTest) signIn(open string) string {
	d.t.Helper()
	u, err := url.Parse(open)
	if err != nil {
		d.t.Fatal(err)
	}
	fragment, _ := url.ParseQuery(u.Fragment)
	status, body := d.do("POST", "http://127.0.0.1:"+u.Port(), u.Host, "/api/session", "", fmt.Sprintf(`{"code":%q}`, fragment.Get("code")))
	var out struct{ Token string }
	if err := json.Unmarshal([]byte(body), &out); status != 200 || err != nil || out.Token == "" {
		d.t.Fatalf("sign in at %s: status %d, %s", open, status, body)
	}
	return out.Token
}

func (d *domainTest) code() string {
	d.t.Helper()
	_, body := d.do("POST", d.base, d.mainHost(), "/api/code", testToken, "")
	var out struct{ Code string }
	if err := json.Unmarshal([]byte(body), &out); err != nil {
		d.t.Fatal(err)
	}
	return out.Code
}

func TestDomainNames(t *testing.T) {
	for raw, want := range map[string]string{
		"slack.localhost": "slack.localhost", " HTTP://Slack.LocalHost/ ": "slack.localhost", "autopilot": "autopilot", "": "",
	} {
		if got, err := parseDomain(raw); err != nil || got != want {
			t.Errorf("%q: %q, %v; want %q", raw, got, err, want)
		}
	}
	for _, raw := range []string{"slack.dev", "a.app", "127.0.0.1", "[::1]", "a:80", "a/b", "a b", "-a.localhost", "a..b", "a.0x7f", "a.99999999999999999999", "a_b.localhost",
		"https://slack.localhost", "a.localhost'; echo", "例子.localhost", strings.Repeat("a.", 130) + "localhost"} {
		if got, err := parseDomain(raw); err == nil {
			t.Errorf("%q was accepted as %q", raw, got)
		}
	}
}

func TestDomainOpensThePageNextToThePort(t *testing.T) {
	d := newDomainTest(t)
	const name = "slack.localhost"
	if status, _ := d.do("GET", d.base, name, "/", "", ""); status != 403 {
		t.Fatalf("a name nobody configured: status %d", status)
	}
	got := d.save(d.base, d.mainHost(), testToken, name, true)
	want := webDomain{Name: name, UsePort80: true, Port80: port80Held, URL: "http://" + d.bareHost(name) + "/"}
	if got.status != 200 || got.domain != want || got.open != "" {
		t.Fatalf("saved: %+v, want %+v", got, want)
	}
	token := d.signIn(got.domain.URL + "#code=" + d.code())
	for _, c := range []struct {
		what, base, host, token string
		want                    int
	}{
		{"the literal address", d.base, d.mainHost(), testToken, 200},
		{"the name with the port", d.base, fmt.Sprintf("%s:%d", name, d.ws.info.Port), testToken, 200},
		{"the bare name", d.bareBase(), d.bareHost(name), token, 200},
		{"the bare name, through a proxy", d.base, d.bareHost(name), token, 200},
		{"the bare name without signing in", d.bareBase(), d.bareHost(name), "", 401},
		{"another name", d.bareBase(), d.bareHost("evil.localhost"), token, 403},
		{"a name below it", d.bareBase(), d.bareHost("a." + name), token, 403},
		{"the literal address of port 80", d.bareBase(), fmt.Sprintf("127.0.0.1:%d", d.port), token, 403},
	} {
		if status, body := d.do("GET", c.base, c.host, "/api/state", c.token, ""); status != c.want {
			t.Errorf("%s: status %d, want %d (%s)", c.what, status, c.want, body)
		}
	}
	if got := d.save(d.base, d.mainHost(), testToken, "slack.dev", true); got.status != 409 || got.domain != want {
		t.Errorf("a refused name changed the setting: %+v", got)
	}
}

// TestGivingUpPort80 turns the setting off from the page on the bare name: the port is free at once, the page is told
// where to go on, its token stops working, and a page on the port notices nothing.
func TestGivingUpPort80(t *testing.T) {
	d := newDomainTest(t)
	const name = "slack.localhost"
	url80 := d.save(d.base, d.mainHost(), testToken, name, true).domain.URL
	old := d.signIn(url80 + "#code=" + d.code())

	got := d.save(d.bareBase(), d.bareHost(name), old, name, false)
	withPort := fmt.Sprintf("http://%s:%d/", name, d.ws.info.Port)
	if got.status != 200 || got.domain.Port80 != port80Off || got.domain.URL != withPort || !strings.HasPrefix(got.open, withPort+"#code=") {
		t.Fatalf("after turning it off: %+v", got)
	}
	ln, err := net.Listen("tcp", fmt.Sprintf(":%d", d.port))
	if err != nil {
		t.Fatalf("the port is still taken: %v", err)
	}
	ln.Close()
	if d.signIn(got.open) != testToken {
		t.Error("the page did not go on at the port's address")
	}
	if status, _ := d.do("GET", d.base, d.bareHost(name), "/api/state", old, ""); status != 401 {
		t.Errorf("the token of the address given up: status %d", status)
	}

	if got = d.save(d.base, d.mainHost(), testToken, "", false); got.status != 200 || got.domain.URL != "" || got.open != "" {
		t.Errorf("turning the name off: %+v", got)
	}
	if status, _ := d.do("GET", d.base, fmt.Sprintf("%s:%d", name, d.ws.info.Port), "/", "", ""); status != 403 {
		t.Errorf("the name still opens the page: status %d", status)
	}
}

func TestPort80InUse(t *testing.T) {
	for what, address := range map[string]string{"on all addresses": ":%d", "on 127.0.0.1 only": "127.0.0.1:%d"} {
		t.Run(what, func(t *testing.T) {
			d := newDomainTest(t)
			ln, err := net.Listen("tcp", fmt.Sprintf(address, d.port))
			if err != nil {
				t.Fatal(err)
			}
			other := &http.Server{Handler: http.NotFoundHandler()}
			go func() { _ = other.Serve(ln) }()
			defer other.Close()

			const name = "slack.localhost"
			got := d.save(d.base, d.mainHost(), testToken, name, true)
			if got.domain.Port80 != port80Busy || got.domain.URL != fmt.Sprintf("http://%s:%d/", name, d.ws.info.Port) {
				t.Fatalf("saved: %+v", got)
			}
			other.Close()
			if got = d.save(d.base, d.mainHost(), testToken, name, true); got.domain.Port80 != port80Held || got.domain.URL != "http://"+d.bareHost(name)+"/" {
				t.Fatalf("after the other program stopped: %+v", got)
			}
		})
	}
}

// TestSavedDomainIsTheOneInUse: two pages change the setting at the same time.
func TestSavedDomainIsTheOneInUse(t *testing.T) {
	d := newDomainTest(t)
	for round := range 10 {
		var wg sync.WaitGroup
		for i := range 4 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				d.do("PUT", d.base, d.mainHost(), "/api/domain", testToken, fmt.Sprintf(`{"name":"n%d.localhost","use_port80":%v}`, i, i%2 == 0))
			}()
		}
		wg.Wait()
		live := d.ws.currentDomain()
		name, usePort80, err := d.ws.store.WebDomain()
		if err != nil || name != live.Name || usePort80 != live.UsePort80 {
			t.Fatalf("round %d: saved %q %v (%v), in use %+v", round, name, usePort80, err, live)
		}
	}
}

// occupy runs another program's server on address; it skips the test where the system has no such address.
func occupy(t *testing.T, address string, handler http.Handler) *http.Server {
	t.Helper()
	network := "tcp"
	if strings.HasPrefix(address, "0.0.0.0:") {
		network = "tcp4" // like nginx; Go would take the IPv6 addresses too
	}
	ln, err := net.Listen(network, address)
	if err != nil && strings.Contains(address, "::1") {
		t.Skip("no IPv6 here:", err)
	}
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: handler}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	return srv
}

// proxy forwards to the console with the Host unchanged.
func (d *domainTest) proxy() http.Handler {
	target, _ := url.Parse(d.base)
	return &httputil.ReverseProxy{Rewrite: func(r *httputil.ProxyRequest) {
		r.SetURL(target)
		r.Out.Host = r.In.Host
	}}
}

func (d *domainTest) recheck() webDomain {
	d.t.Helper()
	if err := d.ws.recheckDomain(); err != nil {
		d.t.Fatal(err)
	}
	return d.ws.currentDomain()
}

// TestPort80StaysWithTheProxy: the proxy that forwards the name here must be able to restart, and its successor must not
// get a working token.
func TestPort80StaysWithTheProxy(t *testing.T) {
	d := newDomainTest(t)
	address := fmt.Sprintf("0.0.0.0:%d", d.port)
	proxy := occupy(t, address, d.proxy())
	const name = "slack.localhost"
	bare := "http://" + d.bareHost(name) + "/"
	got := d.save(d.base, d.mainHost(), testToken, name, true)
	if got.domain.Port80 != port80Busy || got.domain.URL != bare {
		t.Fatalf("behind the proxy: %+v", got.domain)
	}
	token := d.signIn(bare + "#code=" + d.code())
	if d.recheck(); d.signIn(bare+"#code="+d.code()) != token {
		t.Error("a check that found no change replaced the token")
	}
	proxy.Close()
	occupy(t, address, http.NotFoundHandler()) // fails if the console joined the port
	if now := d.recheck(); now.URL == bare {
		t.Errorf("after another program took over: %+v", now)
	}
	if status, _ := d.do("GET", d.base, d.bareHost(name), "/api/state", token, ""); status != 401 {
		t.Errorf("the token the old address kept: status %d", status)
	}
}

// TestAnotherProgramTakesTheLoopbackAddress: browsers reach it instead of the console, which keeps its own listener.
func TestAnotherProgramTakesTheLoopbackAddress(t *testing.T) {
	for _, ip := range loopbackIPs {
		t.Run(ip, func(t *testing.T) {
			d := newDomainTest(t)
			const name = "slack.localhost"
			url80 := d.save(d.base, d.mainHost(), testToken, name, true).domain.URL
			token := d.signIn(url80 + "#code=" + d.code())
			ln, err := net.Listen("tcp", net.JoinHostPort(ip, fmt.Sprint(d.port)))
			if err != nil {
				t.Skip("the system keeps the address for the console:", err)
			}
			other := &http.Server{Handler: d.proxy()}
			go func() { _ = other.Serve(ln) }()
			defer other.Close()
			if now := d.recheck(); now.Port80 != port80Busy {
				t.Errorf("port 80: %+v", now)
			}
			if status, _ := d.do("GET", d.base, d.bareHost(name), "/api/state", token, ""); status != 401 {
				t.Errorf("the old token: status %d", status)
			}
		})
	}
}

// TestNameIsNotOpenedAtAnotherProgram: a browser may try ::1 first, where the console does not listen on its own port.
func TestNameIsNotOpenedAtAnotherProgram(t *testing.T) {
	d := newDomainTest(t)
	other := occupy(t, fmt.Sprintf("[::1]:%d", d.ws.info.Port), http.NotFoundHandler())
	const name = "slack.localhost"
	if got := d.save(d.base, d.mainHost(), testToken, name, false); got.domain.URL != "" {
		t.Errorf("offered %s", got.domain.URL)
	}
	other.Close()
	if now := d.recheck(); now.URL != fmt.Sprintf("http://%s:%d/", name, d.ws.info.Port) {
		t.Errorf("after the other program stopped: %+v", now)
	}
}

func TestDomainThatLeadsElsewhere(t *testing.T) {
	d := newDomainTest(t)
	got := d.save(d.base, d.mainHost(), testToken, "autopilot.invalid", true)
	if got.status != 200 || got.domain.URL != "" || !strings.Contains(got.domain.Fix, "127.0.0.1 autopilot.invalid") {
		t.Fatalf("saved: %+v", got)
	}
}

// TestDomainIsKeptAcrossRestarts uses the real commands; port 80 is left alone.
func TestDomainIsKeptAcrossRestarts(t *testing.T) {
	e := newScriptEnv(t)
	e.fakeSlackctl(t, `echo '{}'`)
	store, err := openStore(e.home)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SetWebDomain("slack.localhost", false); err != nil {
		t.Fatal(err)
	}
	store.Close()
	script := filepath.Join(e.scripts, "autopilot.sh")
	t.Cleanup(func() { _ = e.command("bash", script, "web", "stop").Run() })
	lastToken := ""
	for range 2 {
		if out, err := e.command("bash", script, "web", "start", "--no-open").CombinedOutput(); err != nil {
			t.Fatalf("start: %v\n%s", err, out)
		}
		info, err := readWebInfo(e.home)
		if err != nil {
			t.Fatal(err)
		}
		// Another program may have served the bare name while no console ran.
		if info.DomainToken == "" || info.DomainToken == lastToken {
			t.Error("the bare name's token was kept across a restart")
		}
		lastToken = info.DomainToken
		want := fmt.Sprintf("http://slack.localhost:%d/", info.Port)
		out, err := e.command("bash", script, "web", "status").Output()
		if err != nil || !strings.Contains(string(out), want) {
			t.Fatalf("status: %v, %q; want %s", err, out, want)
		}
		if out, err := e.command("bash", script, "web", "stop").CombinedOutput(); err != nil {
			t.Fatalf("stop: %v\n%s", err, out)
		}
	}
	if fi, err := os.Stat(filepath.Join(e.home, webFileName)); err == nil && fi.Mode().Perm() != 0o600 {
		t.Errorf("web.json mode %v", fi.Mode().Perm())
	}
}

// TestPort80RefusesOtherComputers connects through this computer's network address, as another computer would.
func TestPort80RefusesOtherComputers(t *testing.T) {
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		t.Fatal(err)
	}
	var outside net.IP
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok && n.IP.To4() != nil && n.IP.IsGlobalUnicast() {
			outside = n.IP
			break
		}
	}
	if outside == nil {
		t.Skip("no network address")
	}
	d := newDomainTest(t)
	const name = "slack.localhost"
	if got := d.save(d.base, d.mainHost(), testToken, name, true); got.domain.Port80 != port80Held {
		t.Fatalf("saved: %+v", got)
	}
	if status, _ := d.do("GET", fmt.Sprintf("http://%s:%d", outside, d.port), d.bareHost(name), "/", "", ""); status != 0 {
		t.Errorf("answered a connection from %s with status %d", outside, status)
	}
}
