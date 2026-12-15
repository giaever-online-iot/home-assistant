package main

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/giaever-online-iot/home-assistant/internal/haapi"
)

// tokenEnv is a root api-token run against a temp ha-api dir, with stdin
// and the HA client faked.
func tokenEnv(t *testing.T, stdin string, ha *fakeHAClient) (apiTokenEnv, *bytes.Buffer) {
	t.Helper()
	out := &bytes.Buffer{}
	return apiTokenEnv{
		dir:    filepath.Join(t.TempDir(), "ha-api"),
		euid:   0,
		stdin:  strings.NewReader(stdin),
		stdout: out,
		stderr: out,
		port:   func() (int, error) { return 8123, nil },
		client: func(int, string) haClient { return ha },
		now:    func() time.Time { return time.Date(2026, 12, 15, 10, 30, 0, 0, time.Local) },
	}, out
}

// T7: set from a pipe stores the token; unset then status gives "not set".
func TestAPITokenSetUnset(t *testing.T) {
	env, out := tokenEnv(t, w15Token+"\n", nil)
	if err := runAPIToken([]string{"set"}, env); err != nil {
		t.Fatal(err)
	}
	if got, err := haapi.LoadToken(env.dir); err != nil || got != w15Token {
		t.Errorf("stored %q, %v", got, err)
	}
	if err := runAPIToken([]string{"unset"}, env); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if err := runAPIToken([]string{"status"}, env); err != nil || out.String() != "not set\n" {
		t.Errorf("status after unset: %q, %v", out.String(), err)
	}
}

// T7: the hidden prompt is used when stdin is a terminal.
func TestAPITokenSetFromTerminal(t *testing.T) {
	env, _ := tokenEnv(t, "", nil)
	env.stdinTTY = true
	env.readHidden = func() ([]byte, error) { return []byte(w15Token), nil }
	if err := runAPIToken([]string{"set"}, env); err != nil {
		t.Fatal(err)
	}
	if got, _ := haapi.LoadToken(env.dir); got != w15Token {
		t.Errorf("stored %q", got)
	}
}

// T7, M13: status shows the date and the marker, and no 4-byte run of the
// token; a bad set and a token given as an argument are not echoed either.
func TestAPITokenStatusHidesToken(t *testing.T) {
	env, out := tokenEnv(t, w15Token, nil)
	if err := runAPIToken([]string{"set"}, env); err != nil {
		t.Fatal(err)
	}
	if err := haapi.Mark(env.dir, haapi.MarkRejected, 401, env.now()); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if err := runAPIToken([]string{"status"}, env); err != nil {
		t.Fatal(err)
	}
	s := out.String()
	// The whole output, so a length, prefix, suffix or hash cannot hide in it (D2a, M37).
	want := regexp.MustCompile(`^set \(stored \d{4}-\d{2}-\d{2} \d{2}:\d{2}\)\n` +
		`marker: rejected \(401\) on 2026-12-15 10:30: store a new token with: sudo home-assistant\.api-token set\n$`)
	if !want.MatchString(s) {
		t.Errorf("status = %q, want exactly the stored line and the marker line", s)
	}
	for i := 0; i+4 <= len(w15Token); i++ {
		if strings.Contains(s, w15Token[i:i+4]) {
			t.Fatalf("status %q contains %q from the token", s, w15Token[i:i+4])
		}
	}
	err := runAPIToken([]string{"set", w15Token}, env)
	if err == nil || strings.Contains(err.Error(), w15Token) {
		t.Errorf("set with an argument: err = %v; want a usage error without the argument", err)
	}
	env.stdin = strings.NewReader("not a token at all")
	err = runAPIToken([]string{"set"}, env)
	if err == nil || strings.Contains(err.Error(), "not a token") {
		t.Errorf("bad set: err = %v; want a format error that does not quote the input", err)
	}
}

// T7, M16: without root, every subcommand fails with the root message, and
// status never says "not set".
func TestAPITokenNeedsRoot(t *testing.T) {
	for _, sub := range []string{"set", "unset", "status", "check"} {
		env, out := tokenEnv(t, w15Token, &fakeHAClient{stateOut: haOK})
		env.euid = 1000
		err := runAPIToken([]string{sub}, env)
		if err == nil || err.Error() != apiTokenNeedsRoot || strings.Contains(out.String(), "not set") {
			t.Errorf("%s as uid 1000: err %v, output %q", sub, err, out.String())
		}
	}
	if os.Geteuid() == 0 {
		t.Skip("root enters a 0000 directory; the EACCES case needs a non-root run")
	}
	for _, sub := range []string{"set", "unset", "status", "check"} {
		env, out := tokenEnv(t, w15Token, &fakeHAClient{stateOut: haOK})
		if err := os.MkdirAll(env.dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(env.dir, 0); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.Chmod(env.dir, 0o700) })
		err := runAPIToken([]string{sub}, env)
		if err == nil || err.Error() != apiTokenNeedsRoot || strings.Contains(out.String(), "not set") {
			t.Errorf("%s on an unreadable dir: err %v, output %q", sub, err, out.String())
		}
	}
}

// T7, M20: check says valid on 200, clears banned, keeps rejected; 401 and
// 403 write their markers and fail.
func TestAPITokenCheck(t *testing.T) {
	for _, tc := range []struct {
		kind haapi.MarkerKind
		kept bool
	}{{haapi.MarkBanned, false}, {haapi.MarkRejected, true}} {
		env, out := tokenEnv(t, w15Token, &fakeHAClient{state: "RUNNING", stateOut: haOK})
		if err := runAPIToken([]string{"set"}, env); err != nil {
			t.Fatal(err)
		}
		if err := haapi.Mark(env.dir, tc.kind, 0, env.now()); err != nil {
			t.Fatal(err)
		}
		out.Reset()
		if err := runAPIToken([]string{"check"}, env); err != nil {
			t.Fatal(err)
		}
		if want := "valid (state RUNNING; admin rights not checked: the first reload proves them)\n"; out.String() != want {
			t.Errorf("check = %q, want %q", out.String(), want)
		}
		if _, ok := haapi.Marker(env.dir); ok != tc.kept {
			t.Errorf("%s marker after a valid check: present %v, want %v", tc.kind, ok, tc.kept)
		}
	}
	for _, tc := range []struct {
		o    haapi.Outcome
		err  string
		mark haapi.MarkerKind
	}{
		{haapi.Outcome{Kind: haapi.OutcomeUnauthorized, Status: 401}, "rejected (401)", haapi.MarkRejected},
		{haapi.Outcome{Kind: haapi.OutcomeBanned, Status: 403}, "banned (403: this address is in /config/ip_bans.yaml)", haapi.MarkBanned},
		{haapi.Outcome{Kind: haapi.OutcomeUnreachable, Detail: "connect: connection refused"}, "unreachable (connect: connection refused)", ""},
	} {
		env, _ := tokenEnv(t, w15Token, &fakeHAClient{stateOut: tc.o})
		if err := runAPIToken([]string{"set"}, env); err != nil {
			t.Fatal(err)
		}
		err := runAPIToken([]string{"check"}, env)
		if err == nil || err.Error() != tc.err {
			t.Errorf("%v: err = %v, want %q", tc.o.Kind, err, tc.err)
		}
		m, ok := haapi.Marker(env.dir)
		if (tc.mark != "") != ok || (ok && m.Kind != tc.mark) {
			t.Errorf("%v: marker %+v present %v, want %q", tc.o.Kind, m, ok, tc.mark)
		}
	}
}

// F1: on a 401 or a 403 whose marker cannot be written, check keeps its
// verdict and adds that the marker was not written. The marker target is a
// non-empty directory, so the atomic rename fails even as root.
func TestAPITokenCheckMarkerWriteFails(t *testing.T) {
	for _, tc := range []struct {
		o    haapi.Outcome
		want string
	}{
		{haapi.Outcome{Kind: haapi.OutcomeUnauthorized, Status: 401}, "rejected (401)"},
		{haapi.Outcome{Kind: haapi.OutcomeBanned, Status: 403}, "banned (403"},
	} {
		env, _ := tokenEnv(t, w15Token, &fakeHAClient{stateOut: tc.o})
		if err := runAPIToken([]string{"set"}, env); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(env.dir, "marker", "x"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := haapi.Mark(env.dir, haapi.MarkRejected, 401, env.now()); err == nil {
			t.Fatal("haapi.Mark succeeded onto a non-empty directory; the setup does not fail the write")
		}
		err := runAPIToken([]string{"check"}, env)
		if err == nil || !strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), "the marker could not be written") {
			t.Errorf("%v: err = %v, want %q and the marker-write failure", tc.o.Kind, err, tc.want)
		}
		if err != nil && strings.Contains(err.Error(), w15Token) {
			t.Errorf("%v: the error carries the token: %v", tc.o.Kind, err)
		}
	}
}

// D2a: any other answer is "unreachable (<the true answer>)", and writes no
// marker.
func TestAPITokenCheckOtherAnswers(t *testing.T) {
	for _, tc := range []struct {
		o   haapi.Outcome
		err string
	}{
		{haapi.Outcome{Kind: haapi.OutcomeStopping, Status: 503}, "unreachable (Home Assistant is stopping)"},
		{haapi.Outcome{Kind: haapi.OutcomeOther, Status: 500}, "unreachable (Home Assistant answered 500)"},
	} {
		env, _ := tokenEnv(t, w15Token, &fakeHAClient{stateOut: tc.o})
		if err := runAPIToken([]string{"set"}, env); err != nil {
			t.Fatal(err)
		}
		if err := runAPIToken([]string{"check"}, env); err == nil || err.Error() != tc.err {
			t.Errorf("%v: err = %v, want %q", tc.o.Kind, err, tc.err)
		}
		if m, ok := haapi.Marker(env.dir); ok {
			t.Errorf("%v: marker %+v written", tc.o.Kind, m)
		}
	}
}

// T7: the dispatch reaches runAPIToken before loadConfig and requireDocker,
// so it runs with a broken snap config and no docker (requireDocker would
// os.Exit).
func TestRunAPITokenIsDockerFree(t *testing.T) {
	// No docker, and a snapctl whose config does not parse, so loadConfig
	// fails: api-token must not need it (G12, M38).
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "snapctl"), []byte("#!/bin/sh\necho 'not json'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	t.Setenv("SNAP_COMMON", t.TempDir())
	old := os.Args
	os.Args = []string{"launcher", "api-token", "status"}
	t.Cleanup(func() { os.Args = old })
	err := run("api-token")
	if os.Geteuid() != 0 && (err == nil || err.Error() != apiTokenNeedsRoot) {
		t.Errorf("run(api-token) as non-root = %v, want %q", err, apiTokenNeedsRoot)
	}
	if os.Geteuid() == 0 && err != nil {
		t.Errorf("run(api-token) as root = %v", err)
	}
}

// T7, M31: check against a banned address, through the production client:
// HA answers 403 to the unauthenticated discovery already.
func TestAPITokenCheckBannedAtDiscovery(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
	}))
	defer srv.Close()
	u, _ := url.Parse(srv.URL)
	port, _ := strconv.Atoi(u.Port())
	env, _ := tokenEnv(t, w15Token, nil)
	env.port = func() (int, error) { return port, nil }
	env.client = func(p int, tok string) haClient { return haapi.NewClient(p, tok, haapi.Options{}) }
	if err := runAPIToken([]string{"set"}, env); err != nil {
		t.Fatal(err)
	}
	err := runAPIToken([]string{"check"}, env)
	if want := "banned (403: this address is in /config/ip_bans.yaml)"; err == nil || err.Error() != want {
		t.Errorf("check = %v, want %q", err, want)
	}
	if m, ok := haapi.Marker(env.dir); !ok || m.Kind != haapi.MarkBanned {
		t.Errorf("marker %+v (present %v), want banned", m, ok)
	}
}
