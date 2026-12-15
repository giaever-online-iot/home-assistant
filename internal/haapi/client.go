package haapi

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// host is the only address the client ever calls (D4).
const host = "127.0.0.1"

// maxBody bounds how much of any answer is read (D6).
const maxBody = 64 << 10

// OutcomeKind classifies one exchange with HA (D8 row 7).
type OutcomeKind string

const (
	OutcomeOK           OutcomeKind = "ok"           // 2xx
	OutcomeBadRequest   OutcomeKind = "bad_request"  // 400: e.g. the service is not registered
	OutcomeUnauthorized OutcomeKind = "unauthorized" // 401: token invalid, revoked or not admin
	OutcomeBanned       OutcomeKind = "banned"       // 403: the caller's address is banned
	OutcomeStopping     OutcomeKind = "stopping"     // 503: HA is stopping
	OutcomeUnreachable  OutcomeKind = "unreachable"  // no HTTP answer: refused, timeout, not HTTP
	OutcomeOther        OutcomeKind = "other"        // any other answer
)

// Outcome is what one exchange came to. Detail is a short transport error
// (unreachable) or a note (other); it never holds request data.
type Outcome struct {
	Kind   OutcomeKind
	Status int
	Detail string
}

// OK reports a 2xx answer.
func (o Outcome) OK() bool { return o.Kind == OutcomeOK }

// String is a short human text for the outcome.
func (o Outcome) String() string {
	switch o.Kind {
	case OutcomeOK:
		return "ok"
	case OutcomeUnauthorized:
		return "rejected (401)"
	case OutcomeBanned:
		return "banned (403)"
	case OutcomeStopping:
		return "Home Assistant is stopping"
	case OutcomeUnreachable:
		return "Home Assistant API not reachable (" + o.Detail + ")"
	}
	if o.Detail != "" {
		return o.Detail
	}
	return "Home Assistant answered " + strconv.Itoa(o.Status)
}

func classify(status int) Outcome {
	o := Outcome{Status: status}
	switch {
	case status >= 200 && status < 300:
		o.Kind = OutcomeOK
	case status == http.StatusBadRequest:
		o.Kind = OutcomeBadRequest
	case status == http.StatusUnauthorized:
		o.Kind = OutcomeUnauthorized
	case status == http.StatusForbidden:
		o.Kind = OutcomeBanned
	case status == http.StatusServiceUnavailable:
		o.Kind = OutcomeStopping
	default:
		o.Kind = OutcomeOther
	}
	return o
}

// Options are the per-request timeouts; zero means the D6 default.
type Options struct {
	DiscoverTimeout time.Duration // per discovery attempt; default 5 s
	StateTimeout    time.Duration // GET /api/config; default 5 s
	CallTimeout     time.Duration // POST /api/services/...; default 30 s
}

func orDefault(d, def time.Duration) time.Duration {
	if d <= 0 {
		return def
	}
	return d
}

// effective is the timeouts in use: the D6 defaults (5 s per discovery
// attempt, 5 s for State, 30 s for a service call) for every zero field, so
// a hung HA delays a fallback restart by at most 45 s.
func (o Options) effective() (discover, state, call time.Duration) {
	return orDefault(o.DiscoverTimeout, 5*time.Second),
		orDefault(o.StateTimeout, 5*time.Second),
		orDefault(o.CallTimeout, 30*time.Second)
}

// Client talks to HA on 127.0.0.1:port. It never uses a proxy, never follows
// a redirect and sends the token only after discovery found HA (D6).
type Client struct {
	port     int
	token    string
	opts     Options
	hc       *http.Client
	scheme   string   // "" until Discover succeeds
	attempts []string // the schemes discovery tried, in order (tests)
}

// NewClient returns a client for HA's API on 127.0.0.1:port.
func NewClient(port int, token string, opts Options) *Client {
	tr := &http.Transport{
		Proxy: nil, // D6: a proxy from the environment would carry the token off the box
		// HA's certificate names a domain, never 127.0.0.1, and the
		// connection never leaves the host (D6).
		TLSClientConfig:   &tls.Config{InsecureSkipVerify: true}, //nolint:gosec
		DisableKeepAlives: true,
	}
	return &Client{
		port:  port,
		token: token,
		opts:  opts,
		hc: &http.Client{
			Transport:     tr,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}
}

func (c *Client) url(scheme, path string) string {
	return scheme + "://" + net.JoinHostPort(host, strconv.Itoa(c.port)) + path
}

// Discover finds the scheme with an unauthenticated GET /manifest.json: plain
// HTTP first, https only when the plain attempt was accepted but not answered
// in HTTP (D6). The first 200 fixes the scheme for this client. A 403 is a
// ban (OutcomeBanned); any other non-200 is OutcomeOther.
func (c *Client) Discover(ctx context.Context) Outcome {
	if c.scheme != "" {
		return Outcome{Kind: OutcomeOK, Status: http.StatusOK}
	}
	o, err := c.probe(ctx, "http")
	if err != nil && notHTTP(err) {
		o, _ = c.probe(ctx, "https")
	}
	return o
}

func (c *Client) probe(ctx context.Context, scheme string) (Outcome, error) {
	c.attempts = append(c.attempts, scheme)
	discover, _, _ := c.opts.effective()
	ctx, cancel := context.WithTimeout(ctx, discover)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.url(scheme, "/manifest.json"), nil)
	if err != nil {
		return Outcome{Kind: OutcomeUnreachable, Detail: "bad request"}, err
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return Outcome{Kind: OutcomeUnreachable, Detail: shortErr(err)}, err
	}
	io.Copy(io.Discard, io.LimitReader(resp.Body, maxBody))
	resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusForbidden:
		// HA's ban middleware answers 403 to every request from a banned
		// address, before auth, so discovery sees the ban too (D9).
		return Outcome{Kind: OutcomeBanned, Status: http.StatusForbidden}, nil
	default:
		// Unauthenticated: a 401 here is not a token rejection (G4).
		return Outcome{Kind: OutcomeOther, Status: resp.StatusCode}, nil
	}
	c.scheme = scheme
	return Outcome{Kind: OutcomeOK, Status: resp.StatusCode}, nil
}

// notHTTP reports a connection that was accepted but did not answer in HTTP,
// which is what a TLS listener does to a plain request (D6). Refused and
// timed-out connections are not.
func notHTTP(err error) bool {
	var ne net.Error
	if errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &ne) && ne.Timeout()) {
		return false
	}
	return errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.Is(err, syscall.ECONNRESET) || strings.Contains(err.Error(), "malformed HTTP")
}

// shortErr is the Go error without the method and URL of url.Error.
func shortErr(err error) string {
	var ue *url.Error
	if errors.As(err, &ue) {
		err = ue.Err
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "timed out"
	}
	return err.Error()
}

// do sends one authenticated request after discovery and classifies it.
func (c *Client) do(ctx context.Context, timeout time.Duration, method, path string, body []byte) ([]byte, Outcome) {
	if o := c.Discover(ctx); !o.OK() {
		return nil, o
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var rd io.Reader
	if method == http.MethodPost {
		rd = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.url(c.scheme, path), rd)
	if err != nil {
		return nil, Outcome{Kind: OutcomeUnreachable, Detail: "bad request"}
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	if method == http.MethodPost {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return nil, Outcome{Kind: OutcomeUnreachable, Detail: shortErr(err)}
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	return b, classify(resp.StatusCode)
}

// State is GET /api/config's "state": RUNNING once integration setup is done
// (D8c).
func (c *Client) State(ctx context.Context) (string, Outcome) {
	_, timeout, _ := c.opts.effective()
	b, o := c.do(ctx, timeout, http.MethodGet, "/api/config", nil)
	if !o.OK() {
		return "", o
	}
	var doc struct {
		State string `json:"state"`
	}
	if json.Unmarshal(b, &doc) != nil || doc.State == "" {
		return "", Outcome{Kind: OutcomeOther, Status: o.Status, Detail: "Home Assistant's /api/config has no state"}
	}
	return doc.State, o
}

// CallService is POST /api/services/<domain>/<service> with data as JSON
// (an empty body when data is nil).
func (c *Client) CallService(ctx context.Context, domain, service string, data any) Outcome {
	var body []byte
	if data != nil {
		b, err := json.Marshal(data)
		if err != nil {
			return Outcome{Kind: OutcomeOther, Detail: fmt.Sprintf("encoding the %s.%s data failed", domain, service)}
		}
		body = b
	}
	path := "/api/services/" + url.PathEscape(domain) + "/" + url.PathEscape(service)
	_, _, timeout := c.opts.effective()
	_, o := c.do(ctx, timeout, http.MethodPost, path, body)
	return o
}
