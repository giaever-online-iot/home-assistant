package autoupdate

import (
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/giaever-online-iot/home-assistant/internal/docker"
)

var started = time.Date(2026, 12, 15, 3, 10, 0, 0, time.UTC)

type fakeClock struct{ now time.Time }

func (c *fakeClock) Now() time.Time        { return c.now }
func (c *fakeClock) Sleep(d time.Duration) { c.now = c.now.Add(d) }

// fakeInspector is HA's container as the health check sees it over time.
type fakeInspector struct {
	clk        *fakeClock
	running    bool
	restarting bool
	restartAt  time.Time // StartedAt moves here (a crash under unless-stopped)
	log        string
	logsSince  []time.Time
	logsReader func(name string, since time.Time) (string, error)
	// stateErr fails every ContainerState call after the first stateOK.
	stateErr   error
	stateOK    int
	stateCalls int
}

func (f *fakeInspector) ContainerState(string) (docker.ContainerState, error) {
	f.stateCalls++
	if f.stateErr != nil && f.stateCalls > f.stateOK {
		return docker.ContainerState{}, f.stateErr
	}
	s := docker.ContainerState{Running: f.running, Restarting: f.restarting, StartedAt: started}
	if !f.restartAt.IsZero() && !f.clk.now.Before(f.restartAt) {
		s.StartedAt = f.restartAt
	}
	return s, nil
}

func (f *fakeInspector) LogsSince(name string, since time.Time) (string, error) {
	f.logsSince = append(f.logsSince, since)
	if f.logsReader != nil {
		return f.logsReader(name, since)
	}
	return f.log, nil
}

// okAfter answers 200 from d after the container's start, else refuses.
func okAfter(clk *fakeClock, d time.Duration) Probe {
	return func(string) (int, error) {
		if clk.now.Before(started.Add(d)) {
			return 0, errors.New("connection refused")
		}
		return 200, nil
	}
}

const (
	haLine       = "\x1b[33m2026-12-15 03:10:41.123 WARNING (MainThread) [homeassistant.loader] We found a custom integration hacs which has not been tested by Home Assistant\x1b[0m"
	recoveryLine = "\x1b[31m2026-12-15 03:10:30.000 ERROR (MainThread) [homeassistant.bootstrap] Failed to parse configuration.yaml: bad indentation. Activating recovery mode\x1b[0m"
)

// T5 (D10): the health table.
func TestCheckHealth(t *testing.T) {
	cases := []struct {
		name      string
		running   bool
		okAfter   time.Duration
		restartAt time.Duration // 0 = never
		log       string
		healthy   bool
		reason    string
	}{
		{"200 at once, stable, clean log", true, 0, 0, haLine, true, ""},
		{"200 after 14 min", true, 14 * time.Minute, 0, haLine, true, ""},
		{"never 200", true, 99 * time.Hour, 0, haLine, false, "no 200 from /manifest.json within 15m0s"},
		{"crash during settle", true, 0, 60 * time.Second, haLine, false, "restarted"},
		{"not running", false, 0, 0, haLine, false, "not running"},
		{"recovery mode", true, 0, 0, haLine + "\n" + recoveryLine, false, "recovery mode"},
	}
	for _, tc := range cases {
		clk := &fakeClock{now: started}
		ins := &fakeInspector{clk: clk, running: tc.running, log: tc.log}
		if tc.restartAt != 0 {
			ins.restartAt = started.Add(tc.restartAt)
		}
		r := CheckHealth(ins, okAfter(clk, tc.okAfter), clk, "homeassistant", DefaultLimits)
		if r.Healthy != tc.healthy || !strings.Contains(r.Reason, tc.reason) {
			t.Errorf("%s: %+v, want healthy=%v with a reason containing %q", tc.name, r, tc.healthy, tc.reason)
		}
	}
}

// T5 (D10): unhealthy at 15 minutes, not later; healthy only after the
// whole 120 s settle; the log is read from the container's start.
func TestCheckHealthBounds(t *testing.T) {
	clk := &fakeClock{now: started}
	ins := &fakeInspector{clk: clk, running: true, log: haLine}
	r := CheckHealth(ins, okAfter(clk, time.Hour), clk, "homeassistant", DefaultLimits)
	if r.Healthy || clk.now.After(started.Add(15*time.Minute+DefaultLimits.Poll)) {
		t.Errorf("gave up at %v after start, want 15m", clk.now.Sub(started))
	}

	clk = &fakeClock{now: started}
	ins = &fakeInspector{clk: clk, running: true, log: haLine}
	r = CheckHealth(ins, okAfter(clk, 30*time.Second), clk, "homeassistant", DefaultLimits)
	if !r.Healthy || clk.now.Before(started.Add(30*time.Second+120*time.Second)) {
		t.Errorf("healthy=%v at %v after start; want healthy no earlier than 2m30s", r.Healthy, clk.now.Sub(started))
	}
	if r.Records != 1 || r.Took != 30*time.Second {
		t.Errorf("Records=%d Took=%v, want 1 record and 30s to the first 200", r.Records, r.Took)
	}
	if len(ins.logsSince) != 1 || !ins.logsSince[0].Equal(started) {
		t.Errorf("logs read since %v, want the container's start %v", ins.logsSince, started)
	}
}

// T5 (D10, M7): plain HTTP fails at the TLS level, https (verification off)
// answers 200 → healthy.
func TestHTTPProbeFallsBackToHTTPS(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/manifest.json" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	hostport := strings.TrimPrefix(srv.URL, "https://")
	code, err := HTTPProbe(hostport)
	if err != nil || code != 200 {
		t.Fatalf("HTTPProbe(TLS server) = %d, %v; want 200 via https", code, err)
	}
	clk := &fakeClock{now: started}
	lim := DefaultLimits
	lim.HostPort = hostport
	r := CheckHealth(&fakeInspector{clk: clk, running: true, log: haLine}, HTTPProbe, clk, "homeassistant", lim)
	if !r.Healthy {
		t.Errorf("CheckHealth over TLS = %+v, want healthy", r)
	}
}

func TestHTTPProbePlain(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) }))
	defer srv.Close()
	if code, err := HTTPProbe(strings.TrimPrefix(srv.URL, "http://")); err != nil || code != 200 {
		t.Errorf("HTTPProbe(plain) = %d, %v", code, err)
	}
	l, _ := net.Listen("tcp", "127.0.0.1:0")
	addr := l.Addr().String()
	l.Close()
	if code, err := HTTPProbe(addr); err == nil {
		t.Errorf("HTTPProbe(closed port) = %d, nil; want an error", code)
	}
}

// D11: one 200 is enough for the pre-check; anything else fails it.
func TestPreCheck(t *testing.T) {
	if !PreCheck(func(string) (int, error) { return 200, nil }, "x") {
		t.Error("PreCheck(200) = false")
	}
	if PreCheck(func(string) (int, error) { return 503, nil }, "x") {
		t.Error("PreCheck(503) = true")
	}
	if PreCheck(func(string) (int, error) { return 0, errors.New("refused") }, "x") {
		t.Error("PreCheck(refused) = true")
	}
}

// D10 (V1): every path into recovery mode at HA 2026.12.2 carries the
// marker, colour codes and case aside; Records counts lines in HA's format.
func TestScanLog(t *testing.T) {
	v1 := []string{
		"2026-12-15 03:10:30.000 ERROR (MainThread) [homeassistant.bootstrap] Failed to parse configuration.yaml: x. Activating recovery mode",
		"2026-12-15 03:10:30.000 WARNING (MainThread) [homeassistant.bootstrap] Unable to set up core integrations. Activating recovery mode",
		"2026-12-15 03:10:30.000 WARNING (MainThread) [homeassistant.bootstrap] Detected that frontend did not load. Activating recovery mode",
		"2026-12-15 03:10:30.000 ERROR (MainThread) [homeassistant.bootstrap] Storage file core.config was created by a newer version of Home Assistant (storage version 2 > 1); activating recovery mode; on-disk data is preserved; upgrade Home Assistant or restore from a backup",
	}
	for _, line := range v1 {
		for _, l := range []string{line, "\x1b[31m" + line + "\x1b[0m"} {
			if n, rec := ScanLog(haLine + "\n" + l); rec == "" || n != 2 {
				t.Errorf("ScanLog missed %q: records=%d recovery=%q", l, n, rec)
			}
		}
	}
	if n, rec := ScanLog(haLine + "\nnot an HA record\n"); rec != "" || n != 1 {
		t.Errorf("clean log: records=%d recovery=%q, want 1 and none", n, rec)
	}
	// W-18 S17: HA 2026.12 writes a UTC offset after the time. The first
	// line is verbatim from lav918 (HA 2026.12.2, ANSI stripped).
	withOffset := []string{
		"2026-12-15 14:38:07.390+00:00 WARNING (SyncWorker_0) [homeassistant.loader] We found a custom integration ingress which has not been tested by Home Assistant. This component might cause stability problems, be sure to disable it if you experience issues with Home Assistant",
		"2026-12-15 14:38:07.390-05:30 INFO (MainThread) [homeassistant.setup] Setting up http",
		"2026-12-15 14:38:07.390Z ERROR (MainThread) [homeassistant.core] Error doing job",
	}
	for _, line := range withOffset {
		for _, l := range []string{line, "\x1b[33m" + line + "\x1b[0m"} {
			if n, rec := ScanLog(l); n != 1 || rec != "" {
				t.Errorf("ScanLog(%q): records=%d recovery=%q, want 1 and none", l, n, rec)
			}
		}
	}
}

// T20 (R2, M27): the health check fed through the real runner sees the
// recovery-mode line HA writes to stderr.
func TestCheckHealthReadsStderrThroughRealRunner(t *testing.T) {
	script := filepath.Join(t.TempDir(), "fake-docker")
	body := "#!/bin/sh\necho '" + strings.ReplaceAll(recoveryLine, "\x1b", "") + "' >&2\n"
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	clk := &fakeClock{now: started}
	ins := &fakeInspector{clk: clk, running: true, logsReader: docker.New(script).LogsSince}
	r := CheckHealth(ins, okAfter(clk, 0), clk, "homeassistant", DefaultLimits)
	if r.Healthy || !strings.Contains(r.Reason, "recovery mode") {
		t.Errorf("CheckHealth = %+v, want unhealthy for recovery mode", r)
	}
}

// Task review (D10): a plain 503 with https failing is never healthy; the
// check gives up at the 15-minute bound.
func TestCheckHealthPlain503(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusServiceUnavailable) }))
	defer srv.Close()
	clk := &fakeClock{now: started}
	lim := DefaultLimits
	lim.HostPort = strings.TrimPrefix(srv.URL, "http://")
	r := CheckHealth(&fakeInspector{clk: clk, running: true, log: haLine}, HTTPProbe, clk, "homeassistant", lim)
	if r.Healthy || !strings.Contains(r.Reason, "no 200 from /manifest.json within 15m0s") || clk.now.After(started.Add(15*time.Minute+lim.Poll)) {
		t.Errorf("CheckHealth(503) = %+v at %v after start; want unhealthy at the 15m bound", r, clk.now.Sub(started))
	}
}

// Task review (D10): a restarting container is unhealthy at once.
func TestCheckHealthRestarting(t *testing.T) {
	clk := &fakeClock{now: started}
	r := CheckHealth(&fakeInspector{clk: clk, running: true, restarting: true, log: haLine}, okAfter(clk, 0), clk, "homeassistant", DefaultLimits)
	if r.Healthy || !strings.Contains(r.Reason, "restarting=true") || !clk.now.Equal(started) {
		t.Errorf("CheckHealth(restarting) = %+v at %v after start; want unhealthy at once", r, clk.now.Sub(started))
	}
}

// Task review (D10): a first 200 is not enough; the probe after the settle
// must answer 200 too.
func TestCheckHealthSecondProbeFails(t *testing.T) {
	clk := &fakeClock{now: started}
	probe := func(string) (int, error) {
		if clk.now.Before(started.Add(DefaultLimits.Settle)) {
			return 200, nil
		}
		return 503, nil
	}
	r := CheckHealth(&fakeInspector{clk: clk, running: true, log: haLine}, probe, clk, "homeassistant", DefaultLimits)
	if r.Healthy || !strings.Contains(r.Reason, "stopped answering 200 after the settle") {
		t.Errorf("CheckHealth = %+v, want unhealthy after the settle", r)
	}
}

// W-18 review 1 (D10, D13): a docker error while checking is "cannot tell",
// carried as DockerErr; a probe that gets no 200 is ordinary unhealthy.
func TestCheckHealthDockerErrors(t *testing.T) {
	errDocker := errors.New("Cannot connect to the Docker daemon")
	cases := []struct {
		name      string
		setup     func(ins *fakeInspector)
		probe     func(clk *fakeClock) Probe
		dockerErr bool
	}{
		{"inspect fails at once", func(ins *fakeInspector) { ins.stateErr = errDocker },
			func(clk *fakeClock) Probe { return okAfter(clk, 0) }, true},
		{"inspect fails during the settle", func(ins *fakeInspector) { ins.stateErr, ins.stateOK = errDocker, 3 },
			func(clk *fakeClock) Probe { return okAfter(clk, 0) }, true},
		{"the log cannot be read", func(ins *fakeInspector) {
			ins.logsReader = func(string, time.Time) (string, error) { return "", errDocker }
		}, func(clk *fakeClock) Probe { return okAfter(clk, 0) }, true},
		{"never 200 (connection refused)", func(*fakeInspector) {},
			func(clk *fakeClock) Probe { return okAfter(clk, time.Hour) }, false},
		{"refused after the settle", func(*fakeInspector) {}, func(clk *fakeClock) Probe {
			n := 0
			return func(string) (int, error) {
				if n++; n == 1 {
					return 200, nil
				}
				return 0, errors.New("connection refused")
			}
		}, false},
	}
	for _, tc := range cases {
		clk := &fakeClock{now: started}
		ins := &fakeInspector{clk: clk, running: true, log: haLine}
		tc.setup(ins)
		r := CheckHealth(ins, tc.probe(clk), clk, "homeassistant", DefaultLimits)
		if r.Healthy {
			t.Errorf("%s: %+v, want not healthy", tc.name, r)
			continue
		}
		if tc.dockerErr && !errors.Is(r.DockerErr, errDocker) {
			t.Errorf("%s: DockerErr %v, want %v (reason %q)", tc.name, r.DockerErr, errDocker, r.Reason)
		}
		if !tc.dockerErr && r.DockerErr != nil {
			t.Errorf("%s: DockerErr %v, want nil: a probe failure is unhealthy", tc.name, r.DockerErr)
		}
		if r.Reason == "" {
			t.Errorf("%s: no reason", tc.name)
		}
	}
}
