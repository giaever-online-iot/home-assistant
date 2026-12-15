package haapi

import (
	"bufio"
	"context"
	"crypto/tls"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// sentinel is the token every client test uses; T2's scan asserts it never
// appears in an outcome.
const sentinel = "SENTINEL.t0ken-w15.SENTINEL"

// short keeps the timeout cases fast.
var short = Options{DiscoverTimeout: 300 * time.Millisecond, StateTimeout: 300 * time.Millisecond, CallTimeout: 300 * time.Millisecond}

// hit is one request a fake HA saw.
type hit struct{ method, path, auth, ctype, body string }

// fakeHA records every request and answers /manifest.json with 200, then
// /api/config and /api/services/* from status and state.
type fakeHA struct {
	mu     sync.Mutex
	hits   []hit
	status int    // answer to the authenticated requests; 0 = 200
	state  string // /api/config's state; "" = RUNNING
	sleep  time.Duration
}

func (f *fakeHA) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	b := make([]byte, 1024)
	n, _ := r.Body.Read(b)
	f.mu.Lock()
	f.hits = append(f.hits, hit{r.Method, r.URL.Path, r.Header.Get("Authorization"), r.Header.Get("Content-Type"), string(b[:n])})
	f.mu.Unlock()
	if r.URL.Path == "/manifest.json" {
		w.WriteHeader(http.StatusOK)
		return
	}
	time.Sleep(f.sleep)
	if f.status != 0 && f.status != http.StatusOK {
		w.WriteHeader(f.status)
		return
	}
	if r.URL.Path == "/api/config" {
		st := f.state
		if st == "" {
			st = "RUNNING"
		}
		w.Write([]byte(`{"components":["ingress"],"state":"` + st + `","version":"2026.12.2"}`))
		return
	}
	w.Write([]byte("[]"))
}

func (f *fakeHA) all() []hit {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]hit(nil), f.hits...)
}

// portOf is the port of an httptest server's 127.0.0.1 listener.
func portOf(t *testing.T, rawURL string) int {
	t.Helper()
	u, err := url.Parse(rawURL)
	if err != nil {
		t.Fatal(err)
	}
	p, _ := strconv.Atoi(u.Port())
	return p
}

// noToken is T2's sentinel scan for one outcome.
func noToken(t *testing.T, name string, o Outcome) {
	t.Helper()
	if s := o.String() + " " + o.Detail; strings.Contains(s, sentinel) || strings.Contains(s, "Bearer") {
		t.Errorf("%s: outcome text %q carries the token", name, s)
	}
}

// closedPort is a port nothing listens on.
func closedPort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	p := ln.Addr().(*net.TCPAddr).Port
	ln.Close()
	return p
}

// T2: the request shapes.
func TestClientRequests(t *testing.T) {
	ha := &fakeHA{}
	srv := httptest.NewServer(ha)
	defer srv.Close()
	c := NewClient(portOf(t, srv.URL), sentinel, short)
	state, o := c.State(context.Background())
	if !o.OK() || state != "RUNNING" {
		t.Fatalf("State = %q, %v", state, o)
	}
	noToken(t, "State", o)
	o = c.CallService(context.Background(), "ingress", "reload", nil)
	if !o.OK() {
		t.Fatalf("CallService = %v", o)
	}
	noToken(t, "CallService", o)
	hits := ha.all()
	want := []hit{
		{"GET", "/manifest.json", "", "", ""},
		{"GET", "/api/config", "Bearer " + sentinel, "", ""},
		{"POST", "/api/services/ingress/reload", "Bearer " + sentinel, "application/json", ""},
	}
	if len(hits) != len(want) {
		t.Fatalf("hits %+v, want %+v", hits, want)
	}
	for i := range want {
		if hits[i] != want[i] {
			t.Errorf("hit %d = %+v, want %+v", i, hits[i], want[i])
		}
	}
	if o := c.CallService(context.Background(), "persistent_notification", "create", map[string]string{"message": "m"}); !o.OK() {
		t.Fatalf("CallService with data = %v", o)
	}
	if last := ha.all()[3]; last.body != `{"message":"m"}` {
		t.Errorf("data body = %q", last.body)
	}
}

// T2, M8, M14: each answer is classified; 403 is banned, not unauthorized.
func TestClientOutcomes(t *testing.T) {
	cases := []struct {
		status int
		kind   OutcomeKind
		text   string
	}{
		{200, OutcomeOK, "ok"},
		{400, OutcomeBadRequest, "Home Assistant answered 400"},
		{401, OutcomeUnauthorized, "rejected (401)"},
		{403, OutcomeBanned, "banned (403)"},
		{500, OutcomeOther, "Home Assistant answered 500"},
		{503, OutcomeStopping, "Home Assistant is stopping"},
	}
	for _, tc := range cases {
		srv := httptest.NewServer(&fakeHA{status: tc.status})
		o := NewClient(portOf(t, srv.URL), sentinel, short).CallService(context.Background(), "ingress", "reload", nil)
		srv.Close()
		if o.Kind != tc.kind || o.Status != tc.status || o.String() != tc.text {
			t.Errorf("%d: outcome %+v %q, want %s %q", tc.status, o, o.String(), tc.kind, tc.text)
		}
		noToken(t, strconv.Itoa(tc.status), o)
	}
}

// T2, M3: a slow HA and a refused port are unreachable, with a short error
// that carries neither the token nor the URL.
func TestClientUnreachable(t *testing.T) {
	srv := httptest.NewServer(&fakeHA{sleep: time.Second})
	defer srv.Close()
	start := time.Now()
	o := NewClient(portOf(t, srv.URL), sentinel, short).CallService(context.Background(), "ingress", "reload", nil)
	if o.Kind != OutcomeUnreachable || o.Detail != "timed out" {
		t.Errorf("slow HA: %+v, want unreachable (timed out)", o)
	}
	if d := time.Since(start); d > 900*time.Millisecond {
		t.Errorf("slow HA took %v, want about the 300 ms call timeout", d)
	}
	noToken(t, "timeout", o)
	o = NewClient(closedPort(t), sentinel, short).CallService(context.Background(), "ingress", "reload", nil)
	if o.Kind != OutcomeUnreachable || !strings.Contains(o.Detail, "connection refused") || strings.Contains(o.Detail, "http://") {
		t.Errorf("refused: %+v, want unreachable with a short connection-refused error", o)
	}
	noToken(t, "refused", o)
}

// T2, M2: a redirect is not followed and comes back as a non-2xx outcome.
func TestClientNoRedirect(t *testing.T) {
	target := &fakeHA{}
	tsrv := httptest.NewServer(target)
	defer tsrv.Close()
	mux := http.NewServeMux()
	mux.HandleFunc("/manifest.json", func(w http.ResponseWriter, r *http.Request) {})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, tsrv.URL+r.URL.Path, http.StatusFound)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	o := NewClient(portOf(t, srv.URL), sentinel, short).CallService(context.Background(), "ingress", "reload", nil)
	if o.OK() || o.Status != http.StatusFound {
		t.Errorf("outcome %+v, want the 302 itself", o)
	}
	noToken(t, "redirect", o)
	if n := len(target.all()); n != 0 {
		t.Errorf("the redirect target got %d request(s), want 0", n)
	}
}

// T2, M1: no proxy, ever. Go never proxies 127.0.0.1 from the environment,
// so the recording proxy alone cannot catch ProxyFromEnvironment; the
// transport's Proxy field must be nil.
func TestClientNoProxy(t *testing.T) {
	proxy := &fakeHA{}
	psrv := httptest.NewServer(proxy)
	defer psrv.Close()
	t.Setenv("HTTP_PROXY", psrv.URL)
	t.Setenv("HTTPS_PROXY", psrv.URL)
	srv := httptest.NewServer(&fakeHA{})
	defer srv.Close()
	c := NewClient(portOf(t, srv.URL), sentinel, short)
	o := c.CallService(context.Background(), "ingress", "reload", nil)
	if !o.OK() {
		t.Errorf("outcome %+v", o)
	}
	noToken(t, "proxy", o)
	if n := len(proxy.all()); n != 0 {
		t.Errorf("the proxy got %d request(s), want 0", n)
	}
	if tr := c.hc.Transport.(*http.Transport); tr.Proxy != nil {
		t.Error("the transport has a Proxy func; it must be nil (D6)")
	}
}

// opaqueConn hides *tls.Conn from net/http's server, which would otherwise
// answer a plain request with its own "400 Bad Request". Hidden, a plain
// request just fails the handshake and the connection closes, which is what
// HA's aiohttp TLS listener does.
type opaqueConn struct{ net.Conn }

type opaqueListener struct {
	net.Listener
	cfg *tls.Config
}

func (l opaqueListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	return opaqueConn{tls.Server(c, l.cfg)}, nil
}

// newTLSHA serves h over TLS with httptest's self-signed certificate, the
// way HA does with ssl_certificate set.
func newTLSHA(t *testing.T, h http.Handler) int {
	t.Helper()
	cert := httptest.NewTLSServer(h) // only for its certificate
	cfg := cert.TLS.Clone()
	cert.Close()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: h}
	go srv.Serve(opaqueListener{ln, cfg})
	t.Cleanup(func() { srv.Close() })
	return ln.Addr().(*net.TCPAddr).Port
}

// T2, M12: against TLS, plain fails as not-HTTP, https succeeds, and the
// token is sent only on the authenticated request after discovery.
func TestDiscoverTLS(t *testing.T) {
	ha := &fakeHA{}
	c := NewClient(newTLSHA(t, ha), sentinel, short)
	state, o := c.State(context.Background())
	if !o.OK() || state != "RUNNING" {
		t.Fatalf("State over TLS = %q, %+v", state, o)
	}
	noToken(t, "TLS", o)
	if strings.Join(c.attempts, ",") != "http,https" {
		t.Errorf("attempts %v, want [http https]", c.attempts)
	}
	for _, h := range ha.all() {
		if h.path == "/manifest.json" && h.auth != "" {
			t.Errorf("discovery sent Authorization %q", h.auth)
		}
	}
}

// T2: a listener that answers with TLS alert bytes (not HTTP) also leads to
// the https attempt.
func TestDiscoverMalformedTriesHTTPS(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			// A TLS listener answers after reading; writing first races the
			// transport's idle-connection check.
			bufio.NewReader(c).ReadString('\n')
			c.Write([]byte("\x15\x03\x01\x00\x02\x02\x50"))
			c.Close()
		}
	}()
	c := NewClient(ln.Addr().(*net.TCPAddr).Port, sentinel, short)
	o := c.Discover(context.Background())
	if o.OK() || strings.Join(c.attempts, ",") != "http,https" {
		t.Errorf("outcome %+v, attempts %v; want a failure after http and https", o, c.attempts)
	}
	noToken(t, "malformed", o)
}

// T2, M19: a refused port and a plain 404 never try https; a listener that
// never answers is given up after the discovery timeout.
func TestDiscoverNoHTTPS(t *testing.T) {
	c := NewClient(closedPort(t), sentinel, short)
	if o := c.Discover(context.Background()); o.Kind != OutcomeUnreachable || len(c.attempts) != 1 {
		t.Errorf("refused: %+v after %v, want unreachable after http only", o, c.attempts)
	}

	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()
	c = NewClient(portOf(t, srv.URL), sentinel, short)
	if o := c.Discover(context.Background()); o.Kind != OutcomeOther || o.Status != 404 || len(c.attempts) != 1 {
		t.Errorf("404: %+v after %v, want answered 404 after http only", o, c.attempts)
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	var held []net.Conn
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			held = append(held, c) // accept, never answer
		}
	}()
	c = NewClient(ln.Addr().(*net.TCPAddr).Port, sentinel, short)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second) // bounds a mutant
	defer cancel()
	start := time.Now()
	o := c.Discover(ctx)
	if o.Kind != OutcomeUnreachable || len(c.attempts) != 1 {
		t.Errorf("silent: %+v after %v, want unreachable after http only", o, c.attempts)
	}
	if d := time.Since(start); d > 900*time.Millisecond {
		t.Errorf("silent listener held discovery %v, want about the 300 ms timeout", d)
	}
	noToken(t, "silent", o)
}

// T2, M31 (D9, ban.py:84-88): a banned address gets 403 on every request,
// the unauthenticated discovery included; that is banned, not "answered
// 403", and no https attempt follows.
func TestDiscoverBanned(t *testing.T) {
	ha := &fakeHA{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ha.ServeHTTP(httptest.NewRecorder(), r) // record the hit only
		w.WriteHeader(http.StatusForbidden)
	}))
	defer srv.Close()
	c := NewClient(portOf(t, srv.URL), sentinel, short)
	state, o := c.State(context.Background())
	if state != "" || o.Kind != OutcomeBanned || o.Status != 403 || o.String() != "banned (403)" {
		t.Errorf("State on a banned address = %q, %+v; want banned (403)", state, o)
	}
	if strings.Join(c.attempts, ",") != "http" {
		t.Errorf("attempts %v, want [http]", c.attempts)
	}
	for _, h := range ha.all() {
		if h.auth != "" || h.path != "/manifest.json" {
			t.Errorf("a banned discovery went on to %s %s (auth %q)", h.method, h.path, h.auth)
		}
	}
	noToken(t, "banned", o)
}

// D6, M34, M35: zero options mean 5 s per discovery attempt, 5 s for State
// and 30 s for a call (the 45 s worst case); a set field overrides only
// itself.
func TestDefaultTimeouts(t *testing.T) {
	d, s, c := Options{}.effective()
	if d != 5*time.Second || s != 5*time.Second || c != 30*time.Second {
		t.Errorf("Options{}.effective() = %v, %v, %v; want 5s, 5s, 30s", d, s, c)
	}
	d, s, c = Options{CallTimeout: time.Second}.effective()
	if d != 5*time.Second || s != 5*time.Second || c != time.Second {
		t.Errorf("CallTimeout 1s: %v, %v, %v; want 5s, 5s, 1s", d, s, c)
	}
}

// D6 (64 KiB bound), G7: a /api/config answer whose "state" comes after more
// than 64 KiB is cut off before it, so State reports no state, which the
// launcher turns into a restart. This pins the fail-safe; the bound is the
// approved spec's.
func TestStateBeyondTheBodyBoundFailsSafe(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/config" {
			w.WriteHeader(http.StatusOK)
			return
		}
		fmt.Fprintf(w, `{"components":["%s"],"state":"RUNNING"}`, strings.Repeat("a", 70<<10))
	}))
	defer srv.Close()
	c := NewClient(portOf(t, srv.URL), sentinel, short)
	state, o := c.State(context.Background())
	if state != "" || o.OK() || o.String() != "Home Assistant's /api/config has no state" {
		t.Errorf("State = %q, %+v (%q); want no state and the fail-safe outcome", state, o, o.String())
	}
	noToken(t, "oversized", o)
}
