package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/giaever-online-iot/home-assistant/internal/config"
	"github.com/giaever-online-iot/home-assistant/internal/docker"
	"github.com/giaever-online-iot/home-assistant/internal/dockerargs"
	"github.com/giaever-online-iot/home-assistant/internal/haapi"
	"github.com/giaever-online-iot/home-assistant/internal/ingress"
	"github.com/giaever-online-iot/home-assistant/internal/reconcile"
)

const w15Token = "eyJhbGciOiJIUzI1NiJ9.eyJpc3MiOiJ3MTUifQ.c2lnbmF0dXJlLXNlbnRpbmVs"

// fakeHAClient stands in for *haapi.Client in the wiring tests.
type fakeHAClient struct {
	state           string
	stateOut        haapi.Outcome
	callOut         haapi.Outcome
	states, calls   int
	port            int
	token           string
	domain, service string
}

func (f *fakeHAClient) State(context.Context) (string, haapi.Outcome) {
	f.states++
	return f.state, f.stateOut
}

func (f *fakeHAClient) CallService(_ context.Context, domain, service string, _ any) haapi.Outcome {
	f.calls++
	f.domain, f.service = domain, service
	return f.callOut
}

var haOK = haapi.Outcome{Kind: haapi.OutcomeOK, Status: 200}

// useFakeHA installs f as the client and stores a token under a temp
// $SNAP_COMMON; it returns the ha-api dir.
func useFakeHA(t *testing.T, f *fakeHAClient, storeToken bool) string {
	t.Helper()
	t.Setenv("SNAP_COMMON", t.TempDir())
	dir := haAPIDir()
	if storeToken {
		if err := haapi.SaveToken(dir, w15Token); err != nil {
			t.Fatal(err)
		}
	}
	old := newHAClient
	newHAClient = func(port int, token string) haClient {
		f.port, f.token = port, token
		return f
	}
	t.Cleanup(func() { newHAClient = old })
	return dir
}

// changedFake is a running HA with hass_ingress (manifest version) holding
// an older panel file, so applyIngress has a real change to apply.
func changedFake(version string) *fakeRunner {
	f := syncFake("old:\n  url: \"http://x\"", "default_config:\n"+includeYAMLLine)
	withManifest(f, manifestJSON(version))
	return f
}

var haNone = haReconcile{Action: reconcile.ActionNone}

// noTokenInDocker fails when the token reached docker: an argument list or a
// file written into a container (D2c, M32, M33).
func noTokenInDocker(t *testing.T, name string, f *fakeRunner) {
	t.Helper()
	for _, c := range f.calls {
		if strings.Contains(c, w15Token) {
			t.Errorf("%s: a docker call carries the token: %q", name, c)
		}
	}
	for k, v := range f.stdin {
		if strings.Contains(v, w15Token) {
			t.Errorf("%s: the stdin of %q carries the token", name, k)
		}
	}
}

// T4, M15: a reload does not restart, says so, and `ingress sync` does not
// claim "panels unchanged".
func TestApplyIngressReloads(t *testing.T) {
	ha := &fakeHAClient{state: "RUNNING", stateOut: haOK, callOut: haOK}
	useFakeHA(t, ha, true)
	f := changedFake("1.4.0")
	var stdout, stderr bytes.Buffer
	if err := runIngress(docker.NewWithRunner(f), zwaveCfg, []string{"sync"}, &stdout, &stderr); err != nil {
		t.Fatal(err)
	}
	if n := f.count(keyRestart); n != 0 {
		t.Errorf("restart called %d times, want 0", n)
	}
	noTokenInDocker(t, "reload", f)
	if ha.domain != "ingress" || ha.service != "reload" || ha.token != w15Token || ha.port != 8123 {
		t.Errorf("client got %s.%s on port %d", ha.domain, ha.service, ha.port)
	}
	if want := "Reloaded 1 ingress panel(s) without restarting Home Assistant.\n"; !strings.HasSuffix(stderr.String(), want) {
		t.Errorf("stderr %q lacks %q", stderr.String(), want)
	}
	if stdout.Len() != 0 {
		t.Errorf("stdout %q, want nothing (no panels-unchanged line after a reload)", stdout.String())
	}
	res, err := applyIngress(docker.NewWithRunner(changedFake("1.4.0")), zwaveCfg, false, haNone, io.Discard)
	if err != nil || res != ingressReloaded {
		t.Errorf("applyIngress = %v, %v; want ingressReloaded", res, err)
	}
}

// T4: nothing changed → ingressNone, no client, and the unchanged line.
func TestApplyIngressNothingChanged(t *testing.T) {
	ha := &fakeHAClient{state: "RUNNING", stateOut: haOK, callOut: haOK}
	useFakeHA(t, ha, true)
	f := syncFake(ingress.Render(ingress.MergedEntries(zwaveCfg)), "default_config:\n"+includeYAMLLine)
	var stdout bytes.Buffer
	if err := runIngress(docker.NewWithRunner(f), zwaveCfg, []string{"sync"}, &stdout, io.Discard); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(stdout.String(), unchangedMsg) || ha.states+ha.calls != 0 {
		t.Errorf("stdout %q, %d request(s); want the unchanged line and none", stdout.String(), ha.states+ha.calls)
	}
}

// T4, M4, M6, M8, M9, M14, M17, M18, M21, M22: every failure row restarts
// exactly once with exactly one reason line, and writes the D9 marker on a
// 401 or 403, from State or from the call.
func TestApplyIngressFallsBackToRestart(t *testing.T) {
	stateFail := func(o haapi.Outcome) *fakeHAClient { return &fakeHAClient{stateOut: o, callOut: haOK} }
	callFail := func(o haapi.Outcome) *fakeHAClient {
		return &fakeHAClient{state: "RUNNING", stateOut: haOK, callOut: o}
	}
	cases := []struct {
		name          string
		ha            *fakeHAClient
		token         bool
		force         bool
		haRes         haReconcile
		version       string
		reason        string
		states, calls int
		marker        haapi.MarkerKind // "" = haNone
	}{
		{"--force", callFail(haOK), true, true, haNone, "1.4.0", "restarting Home Assistant…", 0, 0, ""},
		{"HA created", callFail(haOK), true, false, haReconcile{Action: reconcile.ActionCreated}, "1.4.0", "(it was just started; a reload could race its own setup)", 0, 0, ""},
		{"HA reconcile error", callFail(haOK), true, false, haReconcile{Action: reconcile.ActionNone, Err: errors.New("x")}, "1.4.0", "(it was just started; a reload could race its own setup)", 0, 0, ""},
		{"no token", callFail(haOK), false, false, haNone, "1.4.0", "(no HA API token: ", 0, 0, ""},
		{"hass_ingress 1.3.2", callFail(haOK), true, false, haNone, "1.3.2", "(hass_ingress 1.3.2 has no verified reload; 1.4.0 or later does)", 0, 0, ""},
		{"STARTING", &fakeHAClient{state: "STARTING", stateOut: haOK, callOut: haOK}, true, false, haNone, "1.4.0", "(Home Assistant is STARTING, not RUNNING)", 1, 0, ""},
		{"State 401", stateFail(haapi.Outcome{Kind: haapi.OutcomeUnauthorized, Status: 401}), true, false, haNone, "1.4.0", "(the HA API token was rejected (401); ", 1, 0, haapi.MarkRejected},
		{"State 403", stateFail(haapi.Outcome{Kind: haapi.OutcomeBanned, Status: 403}), true, false, haNone, "1.4.0", "(HA has banned this address (403); remove it from /config/ip_bans.yaml", 1, 0, haapi.MarkBanned},
		{"State unreachable", stateFail(haapi.Outcome{Kind: haapi.OutcomeUnreachable, Detail: "timed out"}), true, false, haNone, "1.4.0", "(Home Assistant API not reachable (timed out))", 1, 0, ""},
		{"400", callFail(haapi.Outcome{Kind: haapi.OutcomeBadRequest, Status: 400}), true, false, haNone, "1.4.0", "(ingress.reload is not available yet (hass_ingress not loaded))", 1, 1, ""},
		{"401", callFail(haapi.Outcome{Kind: haapi.OutcomeUnauthorized, Status: 401}), true, false, haNone, "1.4.0", "(the HA API token was rejected (401); ", 1, 1, haapi.MarkRejected},
		{"403", callFail(haapi.Outcome{Kind: haapi.OutcomeBanned, Status: 403}), true, false, haNone, "1.4.0", "(HA has banned this address (403); ", 1, 1, haapi.MarkBanned},
		{"503", callFail(haapi.Outcome{Kind: haapi.OutcomeStopping, Status: 503}), true, false, haNone, "1.4.0", "(Home Assistant is stopping)", 1, 1, ""},
		{"timeout", callFail(haapi.Outcome{Kind: haapi.OutcomeUnreachable, Detail: "timed out"}), true, false, haNone, "1.4.0", "(Home Assistant API not reachable (timed out))", 1, 1, ""},
		{"500", callFail(haapi.Outcome{Kind: haapi.OutcomeOther, Status: 500}), true, false, haNone, "1.4.0", "(Home Assistant answered 500)", 1, 1, ""},
	}
	for _, tc := range cases {
		dir := useFakeHA(t, tc.ha, tc.token)
		f := changedFake(tc.version)
		var buf bytes.Buffer
		res, err := applyIngress(docker.NewWithRunner(f), zwaveCfg, tc.force, tc.haRes, &buf)
		if err != nil || res != ingressRestarted {
			t.Errorf("%s: applyIngress = %v, %v; want ingressRestarted", tc.name, res, err)
		}
		if n := f.count(keyRestart); n != 1 {
			t.Errorf("%s: restart called %d times, want 1", tc.name, n)
		}
		if lines := strings.Count(buf.String(), "\n"); lines != 1 || !strings.Contains(buf.String(), tc.reason) {
			t.Errorf("%s: output %q, want one line with %q", tc.name, buf.String(), tc.reason)
		}
		if tc.ha.states != tc.states || tc.ha.calls != tc.calls {
			t.Errorf("%s: %d State and %d CallService, want %d and %d", tc.name, tc.ha.states, tc.ha.calls, tc.states, tc.calls)
		}
		m, marked := haapi.Marker(dir)
		if (tc.marker == "") == marked || (marked && m.Kind != tc.marker) {
			t.Errorf("%s: marker %+v (present %v), want %q", tc.name, m, marked, tc.marker)
		}
		if strings.Contains(buf.String(), w15Token) {
			t.Errorf("%s: the output carries the token", tc.name)
		}
		noTokenInDocker(t, tc.name, f)
	}
}

// T4, M4, M5, M21: after a 401 or 403 (on State or on the call) the next
// panel change sends no request at all and restarts with the marker's line.
func TestApplyIngressMarkerStopsRequests(t *testing.T) {
	for _, tc := range []struct {
		name string
		ha   *fakeHAClient
		next string
	}{
		{"call 401", &fakeHAClient{state: "RUNNING", stateOut: haOK, callOut: haapi.Outcome{Kind: haapi.OutcomeUnauthorized, Status: 401}}, "(the HA API token was rejected on "},
		{"call 403", &fakeHAClient{state: "RUNNING", stateOut: haOK, callOut: haapi.Outcome{Kind: haapi.OutcomeBanned, Status: 403}}, "(HA banned this address on "},
		{"State 401", &fakeHAClient{stateOut: haapi.Outcome{Kind: haapi.OutcomeUnauthorized, Status: 401}}, "(the HA API token was rejected on "},
		{"State 403", &fakeHAClient{stateOut: haapi.Outcome{Kind: haapi.OutcomeBanned, Status: 403}}, "(HA banned this address on "},
	} {
		useFakeHA(t, tc.ha, true)
		if _, err := applyIngress(docker.NewWithRunner(changedFake("1.4.0")), zwaveCfg, false, haNone, io.Discard); err != nil {
			t.Fatal(err)
		}
		before := tc.ha.states + tc.ha.calls
		var buf bytes.Buffer
		f := changedFake("1.4.0")
		if _, err := applyIngress(docker.NewWithRunner(f), zwaveCfg, false, haNone, &buf); err != nil {
			t.Fatal(err)
		}
		if n := tc.ha.states + tc.ha.calls - before; n != 0 {
			t.Errorf("%s: the second change sent %d request(s), want 0", tc.name, n)
		}
		if !strings.Contains(buf.String(), tc.next) || f.count(keyRestart) != 1 {
			t.Errorf("%s: second change %q (restarts %d), want one restart with %q", tc.name, buf.String(), f.count(keyRestart), tc.next)
		}
	}
}

// T4 (D8a): the include-only change goes through reloadOrRestart too.
func TestApplyIngressIncludeOnlyReloads(t *testing.T) {
	ha := &fakeHAClient{state: "RUNNING", stateOut: haOK, callOut: haOK}
	useFakeHA(t, ha, true)
	f := syncFake(ingress.Render(ingress.MergedEntries(zwaveCfg)), "default_config:")
	withManifest(f, manifestJSON("1.4.0"))
	var buf bytes.Buffer
	res, err := applyIngress(docker.NewWithRunner(f), zwaveCfg, false, haNone, &buf)
	if err != nil || res != ingressReloaded || ha.calls != 1 || f.count(keyRestart) != 0 {
		t.Errorf("include-only: %v, %v, %d call(s), %d restart(s); want a reload; output %q", res, err, ha.calls, f.count(keyRestart), buf.String())
	}
	noTokenInDocker(t, "include-only", f)
}

// T4, M23: reconcileSet hands HA's own action to applyIngress, so a
// just-created HA restarts without any request (D8 row 2).
func TestReconcileSetCreatedHAIsNotReloaded(t *testing.T) {
	ha := &fakeHAClient{state: "RUNNING", stateOut: haOK, callOut: haOK}
	useFakeHA(t, ha, true)
	f := syncFake("", "default_config:\n"+includeYAMLLine)
	withManifest(f, manifestJSON("1.4.0"))
	f.errs[keyCatIngres] = errors.New("exit status 1")
	if _, err := reconcileSet(docker.NewWithRunner(f), mustParse(t, modelBNodeRED), false); err != nil {
		t.Fatal(err)
	}
	if n := f.count(keyRestart); n != 1 || ha.states+ha.calls != 0 {
		t.Errorf("restarts %d, requests %d; want one restart and no request", n, ha.states+ha.calls)
	}
}

// T4: preSwapIngress never calls the client, even with a change and a token.
func TestPreSwapIngressNeverReloads(t *testing.T) {
	ha := &fakeHAClient{state: "RUNNING", stateOut: haOK, callOut: haOK}
	useFakeHA(t, ha, true)
	preSwapIngress(docker.NewWithRunner(changedFake("1.4.0")), zwaveCfg, io.Discard)
	if ha.states+ha.calls != 0 {
		t.Errorf("preSwapIngress sent %d request(s), want 0", ha.states+ha.calls)
	}
}

// T4: the production client, end to end against a fake HA on 127.0.0.1 at
// ha-api.port (model A).
func TestApplyIngressRealClient(t *testing.T) {
	t.Setenv("SNAP_COMMON", t.TempDir())
	if err := haapi.SaveToken(haAPIDir(), w15Token); err != nil {
		t.Fatal(err)
	}
	var reloads int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/manifest.json":
		case r.Header.Get("Authorization") != "Bearer "+w15Token:
			w.WriteHeader(http.StatusUnauthorized)
		case r.URL.Path == "/api/config":
			fmt.Fprint(w, `{"state":"RUNNING"}`)
		case r.Method == http.MethodPost && r.URL.Path == "/api/services/ingress/reload":
			reloads++
			fmt.Fprint(w, "[]")
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	u, _ := url.Parse(srv.URL)
	port, _ := strconv.Atoi(u.Port())
	cfg := zwaveCfg
	cfg.HAAPIPort = strconv.Itoa(port)
	f := changedFake("1.4.0")
	res, err := applyIngress(docker.NewWithRunner(f), cfg, false, haNone, io.Discard)
	if err != nil || res != ingressReloaded || reloads != 1 || f.count(keyRestart) != 0 {
		t.Errorf("res %v, err %v, reloads %d, restarts %d; want one reload and no restart", res, err, reloads, f.count(keyRestart))
	}
	noTokenInDocker(t, "real client", f)
}

// T4, M31 (D9, ban.py:84-88): a banned address gets 403 even on the
// unauthenticated /manifest.json. The production client reports the ban,
// the change restarts with the ban line, the banned marker is written, and
// the next change sends nothing.
func TestApplyIngressBannedAtDiscovery(t *testing.T) {
	t.Setenv("SNAP_COMMON", t.TempDir())
	if err := haapi.SaveToken(haAPIDir(), w15Token); err != nil {
		t.Fatal(err)
	}
	var hits int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		w.WriteHeader(http.StatusForbidden)
	}))
	defer srv.Close()
	u, _ := url.Parse(srv.URL)
	cfg := zwaveCfg
	cfg.HAAPIPort = u.Port()
	var buf bytes.Buffer
	f := changedFake("1.4.0")
	res, err := applyIngress(docker.NewWithRunner(f), cfg, false, haNone, &buf)
	want := "Wrote 1 ingress panel(s); restarting Home Assistant (HA has banned this address (403); remove it from /config/ip_bans.yaml and restart HA)\n"
	if err != nil || res != ingressRestarted || f.count(keyRestart) != 1 || buf.String() != want {
		t.Errorf("banned: %v, %v, %d restart(s), output %q; want one restart with %q", res, err, f.count(keyRestart), buf.String(), want)
	}
	if m, ok := haapi.Marker(haAPIDir()); !ok || m.Kind != haapi.MarkBanned {
		t.Errorf("marker %+v (present %v), want banned", m, ok)
	}
	before := hits
	buf.Reset()
	if _, err := applyIngress(docker.NewWithRunner(changedFake("1.4.0")), cfg, false, haNone, &buf); err != nil {
		t.Fatal(err)
	}
	if hits != before || !strings.Contains(buf.String(), "(HA banned this address on ") {
		t.Errorf("second change: %d request(s), output %q; want none and the marker line", hits-before, buf.String())
	}
}

// G11, M36: a reconcile without a result for HA counts as an HA error, so
// the change restarts (D8 row 2) and never reloads.
func TestHAReconcileOfMissingHA(t *testing.T) {
	for name, results := range map[string][]reconcile.Result{
		"none":       nil,
		"addon only": {{Name: "zwave-js-ui", Action: reconcile.ActionNone}},
	} {
		got := haReconcileOf(results)
		if got.Err == nil {
			t.Errorf("%s: haReconcileOf = %+v, want an error", name, got)
		}
		if ok, reason := reloadDecision(reloadInputs{HA: got}); ok || reason != "it was just started; a reload could race its own setup" {
			t.Errorf("%s: decision %v %q, want a restart", name, ok, reason)
		}
	}
	if got := haReconcileOf([]reconcile.Result{{Name: dockerargs.ContainerName, Action: reconcile.ActionNone}}); got.Err != nil || got.Action != reconcile.ActionNone {
		t.Errorf("with HA: %+v, want its own result", got)
	}
}

// D10, M28: for reconcile callers an ingress failure stays a warning; here
// HA never comes up, so applyIngress's preflight fails after the reconcile.
func TestReconcileSetIngressErrorIsWarning(t *testing.T) {
	useFakeHA(t, &fakeHAClient{state: "RUNNING", stateOut: haOK, callOut: haOK}, true)
	f := syncFake("", "default_config:\n"+includeYAMLLine)
	f.outputs[keyRunning] = "false"
	f.outputs[keyExistsHA] = "homeassistant"
	f.outputs[keyHashHA] = "stale"
	if _, err := reconcileSet(docker.NewWithRunner(f), mustParse(t, modelBNodeRED), false); err != nil {
		t.Errorf("reconcileSet = %v; an ingress failure must stay a warning", err)
	}
}

// Review Focus 5: removing the last panel writes `{}` and reloads like any
// other change ("Reloaded 0 ingress panel(s)"); a non-2xx answer would
// restart through the same D8 path.
func TestApplyIngressLastPanelRemovedReloads(t *testing.T) {
	ha := &fakeHAClient{state: "RUNNING", stateOut: haOK, callOut: haOK}
	useFakeHA(t, ha, true)
	f := changedFake("1.4.0")
	var buf bytes.Buffer
	res, err := applyIngress(docker.NewWithRunner(f), config.Config{}, false, haNone, &buf)
	if err != nil || res != ingressReloaded || ha.calls != 1 || f.count(keyRestart) != 0 {
		t.Errorf("last panel removed: %v, %v, %d call(s), %d restart(s); output %q", res, err, ha.calls, f.count(keyRestart), buf.String())
	}
	if !strings.Contains(f.stdin[keyWriteIngress], "{}") || buf.String() != "Reloaded 0 ingress panel(s) without restarting Home Assistant.\n" {
		t.Errorf("wrote %q, output %q", f.stdin[keyWriteIngress], buf.String())
	}
	noTokenInDocker(t, "last panel", f)
}

// failMarkOn makes the marker target a non-empty directory the moment the
// request is made, so the 401/403 that follows cannot write its marker (even
// as root). It is done at request time because a marker that exists before
// the decision would stop the request altogether.
type failMarkOn struct {
	*fakeHAClient
	dir string
}

func (f failMarkOn) State(ctx context.Context) (string, haapi.Outcome) {
	os.MkdirAll(filepath.Join(f.dir, "marker", "x"), 0o700)
	return f.fakeHAClient.State(ctx)
}

func (f failMarkOn) CallService(ctx context.Context, d, s string, data any) haapi.Outcome {
	os.MkdirAll(filepath.Join(f.dir, "marker", "x"), 0o700)
	return f.fakeHAClient.CallService(ctx, d, s, data)
}

// G5: a 401 whose marker cannot be written still restarts once, on one line
// that says so.
func TestApplyIngressMarkerWriteFailsOneLine(t *testing.T) {
	unauth := haapi.Outcome{Kind: haapi.OutcomeUnauthorized, Status: 401}
	for _, tc := range []struct {
		name string
		ha   *fakeHAClient
	}{
		{"State 401", &fakeHAClient{stateOut: unauth, callOut: haOK}},
		{"call 401", &fakeHAClient{state: "RUNNING", stateOut: haOK, callOut: unauth}},
	} {
		dir := useFakeHA(t, tc.ha, true)
		newHAClient = func(int, string) haClient { return failMarkOn{tc.ha, dir} }
		f := changedFake("1.4.0")
		var buf bytes.Buffer
		res, err := applyIngress(docker.NewWithRunner(f), zwaveCfg, false, haNone, &buf)
		if err != nil || res != ingressRestarted {
			t.Fatalf("%s: %v, %v; want a restart", tc.name, res, err)
		}
		out := buf.String()
		if n := f.count(keyRestart); n != 1 {
			t.Errorf("%s: %d restart(s), want 1", tc.name, n)
		}
		if n := strings.Count(out, "restarting Home Assistant"); n != 1 || strings.Count(out, "\n") != 1 {
			t.Errorf("%s: output %q, want exactly one restart line", tc.name, out)
		}
		if !strings.Contains(out, "the marker could not be written") {
			t.Errorf("%s: output %q lacks the marker-write failure", tc.name, out)
		}
		if strings.Contains(out, w15Token) {
			t.Errorf("%s: output carries the token", tc.name)
		}
		noTokenInDocker(t, tc.name, f)
	}
}

// D8 row 3: a stored token that cannot be read restarts with that reason,
// sends no request and writes no marker.
func TestApplyIngressUnreadableTokenRestarts(t *testing.T) {
	ha := &fakeHAClient{state: "RUNNING", stateOut: haOK, callOut: haOK}
	dir := useFakeHA(t, ha, false)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "token"), []byte("not a jwt"), 0o600); err != nil {
		t.Fatal(err)
	}
	f := changedFake("1.4.0")
	var buf bytes.Buffer
	res, err := applyIngress(docker.NewWithRunner(f), zwaveCfg, false, haNone, &buf)
	if err != nil || res != ingressRestarted {
		t.Fatalf("%v, %v; want a restart", res, err)
	}
	if n := f.count(keyRestart); n != 1 || !strings.Contains(buf.String(), "the HA API token could not be read") {
		t.Errorf("restarts %d, output %q; want one restart with the unreadable-token reason", n, buf.String())
	}
	if ha.states+ha.calls != 0 {
		t.Errorf("%d request(s), want none", ha.states+ha.calls)
	}
	if _, ok := haapi.Marker(dir); ok {
		t.Error("a marker was written")
	}
}
