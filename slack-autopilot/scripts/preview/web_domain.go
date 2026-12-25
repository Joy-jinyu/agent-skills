package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"
)

// The web console's own name, such as slack.localhost. It opens the page at http://<name>:<port>/ and, while the
// server also holds port 80, at http://<name>/, whatever the port is. The literal address always keeps working.
//
// http://<name>/ has a token of its own. Once port 80 is given up, its next owner serves that origin and can read what
// the browser stored for it, so that token is replaced whenever that address changes hands, and at every start, while
// pages on the port stay signed in. A change that this server did not make is usually noticed within a few
// seconds (webDomainCheck).
const (
	stateWebDomain  = "web_domain"
	stateWebPort80  = "web_port80" // "off": leave port 80 to other programs
	webHTTPPort     = 80
	webProbeWait    = time.Second
	webDomainCheck  = 5 * time.Second
	webPort80Header = "X-Autopilot-Port80"

	port80Held   = "held"
	port80Busy   = "busy"
	port80Denied = "denied"
	port80Off    = "off"
)

// webDomain is the name's settings and what came of them when they were last applied.
type webDomain struct {
	Name      string `json:"name"`
	UsePort80 bool   `json:"use_port80"`
	Port80    string `json:"port80"`
	// URL is the address with the name that opens this page; empty: none does.
	URL string `json:"url"`
	// Fix is the command that points the name at this computer. Without it and URL, another program is in the way.
	Fix string `json:"fix"`
}

var (
	loopbackIPs  = []string{"127.0.0.1", "::1"}
	numericLabel = regexp.MustCompile(`^([0-9]+|0x[0-9a-f]*)$`)
	domainLabel  = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
	// Browsers only open names under these over HTTPS, which this server does not speak.
	httpsOnlyTLDs = []string{"app", "bank", "boo", "channel", "dad", "day", "dev", "esq", "foo", "ing", "insurance", "meme", "mov", "new", "nexus", "page", "phd", "prof", "rsvp", "zip"}
)

// parseDomain checks a name the user typed; a pasted http:// address is accepted too. An empty name turns it off.
func parseDomain(raw string) (string, error) {
	name := strings.ToLower(strings.TrimSpace(raw))
	name = strings.TrimSuffix(strings.TrimPrefix(name, "http://"), "/")
	if name == "" {
		return "", nil
	}
	labels := strings.Split(name, ".")
	last := labels[len(labels)-1]
	// A numeric last label makes it an IP address to browsers.
	if numericLabel.MatchString(last) || len(name) > 253 || slices.ContainsFunc(labels, func(l string) bool { return !domainLabel.MatchString(l) }) {
		return "", errors.New(T("web.err.domain"))
	}
	if slices.Contains(httpsOnlyTLDs, last) {
		return "", errors.New(T("web.err.domainHTTPS", "."+last))
	}
	return name, nil
}

func (s *Store) WebDomain() (name string, usePort80 bool, err error) {
	if name, err = s.GetState(stateWebDomain); err != nil {
		return "", false, err
	}
	v, err := s.GetState(stateWebPort80)
	return name, v != "off", err
}

func (s *Store) SetWebDomain(name string, usePort80 bool) error {
	v := ""
	if !usePort80 {
		v = "off"
	}
	if err := s.SetState(stateWebPort80, v); err != nil {
		return err
	}
	return s.SetState(stateWebDomain, name)
}

// loopbackOnly drops connections from other computers: macOS lets a normal user listen on port 80 only on all
// addresses at once.
type loopbackOnly struct{ net.Listener }

func (l loopbackOnly) Accept() (net.Conn, error) {
	for {
		c, err := l.Listener.Accept()
		if err != nil {
			return nil, err
		}
		if a, ok := c.RemoteAddr().(*net.TCPAddr); ok && a.IP.IsLoopback() {
			return c, nil
		}
		_ = c.Close()
	}
}

func listenHTTPPort(port int) (net.Listener, error) {
	host := "127.0.0.1"
	if runtime.GOOS == "darwin" {
		host = ""
	}
	ln, err := net.Listen("tcp", net.JoinHostPort(host, strconv.Itoa(port)))
	if err != nil {
		return nil, err
	}
	return loopbackOnly{ln}, nil
}

// hello asks the program at base for its id, without sending it anything secret. A connection goes to dial when that is
// set, else where the system says the name leads, but never to another computer. reached is false when nothing accepts the connection, onPort80 is true
// for an answer that came straight from the server's own listener on port 80 rather than through a proxy.
func hello(base, dial string) (id string, reached, onPort80 bool) {
	var accepted atomic.Bool // the dial can outlive the request
	dialer := &net.Dialer{Control: func(_, address string, _ syscall.RawConn) error {
		if ip, err := netip.ParseAddrPort(address); err != nil || !ip.Addr().Unmap().IsLoopback() {
			return errors.New("not this computer")
		}
		return nil
	}}
	tr := &http.Transport{DisableKeepAlives: true, DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
		if dial != "" {
			addr = dial
		}
		c, err := dialer.DialContext(ctx, network, addr)
		if err == nil {
			accepted.Store(true)
		}
		return c, err
	}}
	client := &http.Client{Timeout: webProbeWait, Transport: tr, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Get(base + "api/hello")
	if err != nil {
		return "", accepted.Load(), false
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 256))
	if err != nil || resp.StatusCode != http.StatusOK {
		return "", true, false
	}
	return string(raw), true, resp.Header.Get(webPort80Header) != ""
}

// leadsHere reports whether base opens the server with this id on this computer. Browsers may try either loopback
// address first, so another program on just one of them counts as in the way. onPort80 asks for hello's onPort80.
func leadsHere(base, id string, port int, onPort80 bool) bool {
	for _, ip := range loopbackIPs {
		got, reached, direct := hello(base, net.JoinHostPort(ip, strconv.Itoa(port)))
		if !reached && ip != loopbackIPs[0] {
			continue
		}
		if got != id || id == "" || onPort80 && !direct {
			return false
		}
	}
	return true
}

// isLocalhost: browsers take these names for this computer without asking the system's resolver, which may not know them.
func isLocalhost(name string) bool {
	return name == "localhost" || strings.HasSuffix(name, ".localhost")
}

// answersAt reports whether a browser that opens base gets the server with this id.
func answersAt(base, id string) bool {
	u, err := url.Parse(base)
	if err != nil {
		return false
	}
	if isLocalhost(u.Hostname()) {
		port := webHTTPPort
		if u.Port() != "" {
			port, _ = strconv.Atoi(u.Port())
		}
		return leadsHere(base, id, port, false)
	}
	got, _, _ := hello(base, "")
	return id != "" && got == id
}

// pageURL is the address to open the page at: the one with the name while it works.
func (i webInfo) pageURL() string {
	if i.DomainURL != "" && answersAt(i.DomainURL, i.ID) {
		return i.DomainURL
	}
	return i.url()
}

// bareHost is the Host header of the name's address without the server's own port.
func (ws *webServer) bareHost(name string) string {
	if ws.httpPort == webHTTPPort {
		return name
	}
	return fmt.Sprintf("%s:%d", name, ws.httpPort)
}

// tokenFor returns the token of the pages at host; ok is false for a host that is not this server's.
func (ws *webServer) tokenFor(host string) (token string, ok bool) {
	ws.mu.Lock()
	defer ws.mu.Unlock()
	name := ws.name
	switch {
	case host == ws.host, name != "" && host == fmt.Sprintf("%s:%d", name, ws.info.Port):
		return ws.info.Token, true
	case name != "" && host == ws.bareHost(name):
		return ws.info.DomainToken, true
	}
	return "", false
}

func (ws *webServer) currentDomain() webDomain {
	ws.mu.Lock()
	defer ws.mu.Unlock()
	return ws.domain
}

// changeDomain saves the settings and puts them into effect.
func (ws *webServer) changeDomain(name string, usePort80 bool) error {
	ws.domainMu.Lock()
	defer ws.domainMu.Unlock()
	if err := ws.store.SetWebDomain(name, usePort80); err != nil {
		return err
	}
	return ws.applyDomain(name, usePort80)
}

// startDomain puts the saved settings into effect.
func (ws *webServer) startDomain() error {
	ws.domainMu.Lock()
	defer ws.domainMu.Unlock()
	name, usePort80, err := ws.store.WebDomain()
	if err != nil {
		return err
	}
	return ws.applyDomain(name, usePort80)
}

// applyDomain takes the name and port 80 into use, or gives them up. Pages already open on the port are not disturbed.
// The caller holds domainMu.
func (ws *webServer) applyDomain(name string, usePort80 bool) error {
	// A page can only be asked for under the name once the server accepts it.
	ws.mu.Lock()
	ws.name = name
	ws.mu.Unlock()

	d := webDomain{Name: name, UsePort80: usePort80, Port80: port80Off}
	if name != "" && usePort80 {
		d.Port80 = ws.claimHTTPPort(name)
	} else {
		ws.releaseHTTPPort()
	}
	return ws.publishDomain(ws.locateDomain(d))
}

// recheckDomain notices that the name began to lead somewhere else, or here again. It never takes port 80: the program
// that has it may only be restarting.
func (ws *webServer) recheckDomain() error {
	ws.domainMu.Lock()
	defer ws.domainMu.Unlock()
	old := ws.currentDomain()
	if old.Name == "" {
		return nil
	}
	d := old
	// One missed answer proves nothing on a busy computer.
	if d.Port80 == port80Held && !ws.onHTTPPort(d.Name) && !ws.onHTTPPort(d.Name) {
		ws.releaseHTTPPort()
		d.Port80 = port80Busy
	}
	if ws.locateDomain(d) == old {
		return nil
	}
	if d = ws.locateDomain(d); d == old {
		return nil
	}
	return ws.publishDomain(d)
}

// locateDomain fills in the address that works, or else the command that would make one work.
func (ws *webServer) locateDomain(d webDomain) webDomain {
	d.URL, d.Fix = "", ""
	if d.Name == "" {
		return d
	}
	// Without port 80 the bare name can still lead here, through a proxy that the user runs on it.
	for _, base := range []string{"http://" + ws.bareHost(d.Name) + "/", fmt.Sprintf("http://%s:%d/", d.Name, ws.info.Port)} {
		if answersAt(base, ws.info.ID) {
			d.URL = base
			return d
		}
	}
	// A name that always leads here has another program in the way instead.
	if !isLocalhost(d.Name) {
		d.Fix = fmt.Sprintf("echo '127.0.0.1 %s' | sudo tee -a /etc/hosts", d.Name)
	}
	return d
}

// publishDomain makes d what the page shows, and saves it in web.json for the commands.
func (ws *webServer) publishDomain(d webDomain) error {
	ws.mu.Lock()
	defer ws.mu.Unlock()
	held := d.Port80 == port80Held
	if d.Name == "" {
		ws.info.DomainToken = ""
	} else if ws.info.DomainToken == "" || ws.info.Domain != d.Name || ws.info.HoldsPort80 != held || ws.info.DomainURL != d.URL {
		token, err := randomHex(32)
		if err != nil {
			return err
		}
		ws.info.DomainToken = token
	}
	ws.info.Domain, ws.info.HoldsPort80, ws.info.DomainURL = d.Name, held, d.URL
	ws.domain = d
	raw, err := json.Marshal(ws.info)
	if err != nil {
		return err
	}
	return writeFileAtomic(filepath.Join(ws.root, webFileName), raw)
}

// claimHTTPPort serves on port 80 as well and returns the port80… state it ends in.
func (ws *webServer) claimHTTPPort(name string) string {
	if ws.httpSrv == nil {
		ln, err := listenHTTPPort(ws.httpPort)
		if errors.Is(err, syscall.EACCES) {
			return port80Denied
		}
		if err != nil {
			return port80Busy
		}
		handler := ws.handler()
		ws.httpLn, ws.httpSrv = ln, &http.Server{ReadHeaderTimeout: webHeaderWait, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set(webPort80Header, "1")
			handler.ServeHTTP(w, r)
		})}
		go func(srv *http.Server) { _ = srv.Serve(ln) }(ws.httpSrv)
	}
	// macOS lets two programs listen on one port when their addresses differ, so a successful listen is no proof that
	// the port was free. Staying on it next to a proxy would keep the proxy from starting again.
	if !ws.onHTTPPort(name) {
		ws.releaseHTTPPort()
		return port80Busy
	}
	return port80Held
}

// onHTTPPort reports whether requests to port 80 of this computer arrive at this server's own listener.
func (ws *webServer) onHTTPPort(name string) bool {
	return leadsHere("http://"+ws.bareHost(name)+"/", ws.info.ID, ws.httpPort, true)
}

// releaseHTTPPort frees port 80 at once; a request being answered on it, such as the one that asked for this, ends.
func (ws *webServer) releaseHTTPPort() {
	if ws.httpSrv == nil {
		return
	}
	ws.mu.Lock()
	ws.info.DomainToken = "" // before anyone else can have the port
	ws.mu.Unlock()
	srv := ws.httpSrv
	_ = ws.httpLn.Close()
	ws.httpLn, ws.httpSrv = nil, nil
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), webHeaderWait)
		defer cancel()
		if srv.Shutdown(ctx) != nil {
			_ = srv.Close()
		}
	}()
}

func (ws *webServer) handleDomain(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Name      string `json:"name"`
		UsePort80 bool   `json:"use_port80"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	name, err := parseDomain(in.Name)
	if err != nil {
		ws.answer(w, nil, err)
		return
	}
	before, _ := ws.tokenFor(r.Host)
	if err := ws.changeDomain(name, in.UsePort80); err != nil {
		ws.answer(w, nil, err)
		return
	}
	var out struct {
		// Open signs in at the current address. It is set when the page that asked is no longer served where it is.
		Open string `json:"open"`
	}
	if after, ok := ws.tokenFor(r.Host); !ok || after != before {
		code, err := ws.newCode()
		if err != nil {
			ws.answer(w, nil, err)
			return
		}
		base := ws.currentDomain().URL
		if base == "" {
			base = "http://" + ws.host + "/"
		}
		out.Open = base + "#code=" + code + "&view=settings&section=general"
	}
	ws.answer(w, out, nil)
}
