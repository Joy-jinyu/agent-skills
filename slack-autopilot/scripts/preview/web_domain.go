package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// The web console's own name, such as slack.localhost. It opens the page at http://<name>:<port>/ and, while the
// server also holds port 80, at http://<name>/, whatever the port is. The literal address always keeps working.
//
// http://<name>/ has a token of its own. Once port 80 is given up, its next owner serves that origin and can read what
// the browser stored for it, so that token is replaced, also at every start, while pages on the port stay signed in.
const (
	stateWebDomain = "web_domain"
	stateWebPort80 = "web_port80" // "off": leave port 80 to other programs
	webHTTPPort    = 80
	webProbeWait   = time.Second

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
	// Fix is the command that points the name at this computer, set when URL is empty.
	Fix string `json:"fix"`
}

var (
	domainLabel = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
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
	if _, err := strconv.Atoi(last); err == nil || len(name) > 253 || slices.ContainsFunc(labels, func(l string) bool { return !domainLabel.MatchString(l) }) {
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

// answersAt reports whether the server with this id answers at base. It never sends a token, so any program may be
// asked. dial overrides the address the name leads to.
func answersAt(base, id, dial string) bool {
	if id == "" {
		return false
	}
	tr := &http.Transport{DisableKeepAlives: true, DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
		if dial != "" {
			addr = dial
		} else if host, port, err := net.SplitHostPort(addr); err == nil && strings.HasSuffix(host, ".localhost") {
			// Browsers take these for this computer without asking the system's resolver, which may not know them.
			addr = net.JoinHostPort("127.0.0.1", port)
		}
		return (&net.Dialer{}).DialContext(ctx, network, addr)
	}}
	client := &http.Client{Timeout: webProbeWait, Transport: tr, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Get(base + "api/hello")
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 256))
	return err == nil && resp.StatusCode == http.StatusOK && string(raw) == id
}

// pageURL is the address to open the page at: the one with the name while it works.
func (i webInfo) pageURL() string {
	if i.DomainURL != "" && answersAt(i.DomainURL, i.ID, "") {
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

// applyDomain saves the name and the use of port 80, takes them into use or gives them up, and leaves the outcome in
// web.json for the commands. Pages already open on the port are not disturbed.
func (ws *webServer) applyDomain(name string, usePort80 bool) error {
	ws.domainMu.Lock()
	defer ws.domainMu.Unlock()
	if err := ws.store.SetWebDomain(name, usePort80); err != nil {
		return err
	}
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
	if name != "" {
		// Without port 80 the bare name can still lead here, through a proxy that the user runs on it.
		for _, base := range []string{"http://" + ws.bareHost(name) + "/", fmt.Sprintf("http://%s:%d/", name, ws.info.Port)} {
			if answersAt(base, ws.info.ID, "") {
				d.URL = base
				break
			}
		}
		if d.URL == "" {
			d.Fix = fmt.Sprintf("echo '127.0.0.1 %s' | sudo tee -a /etc/hosts", name)
		}
	}

	ws.mu.Lock()
	defer ws.mu.Unlock()
	held := d.Port80 == port80Held
	if name == "" {
		ws.info.DomainToken = ""
	} else if ws.info.DomainToken == "" || ws.info.Domain != name || ws.info.HoldsPort80 != held {
		token, err := randomHex(32)
		if err != nil {
			return err
		}
		ws.info.DomainToken = token
	}
	ws.info.Domain, ws.info.HoldsPort80, ws.info.DomainURL = name, held, d.URL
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
		ws.httpLn, ws.httpSrv = ln, &http.Server{Handler: ws.handler(), ReadHeaderTimeout: webHeaderWait}
		go func(srv *http.Server) { _ = srv.Serve(ln) }(ws.httpSrv)
	}
	// Listening on all addresses can succeed while another program holds the loopback one, and gets the requests.
	if !answersAt("http://"+ws.bareHost(name)+"/", ws.info.ID, fmt.Sprintf("127.0.0.1:%d", ws.httpPort)) {
		ws.releaseHTTPPort()
		return port80Busy
	}
	return port80Held
}

// releaseHTTPPort frees port 80 at once; a request being answered on it, such as the one that asked for this, ends.
func (ws *webServer) releaseHTTPPort() {
	if ws.httpSrv == nil {
		return
	}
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
	if err := ws.applyDomain(name, in.UsePort80); err != nil {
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
