package main

import (
	"bytes"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/giaever-online-iot/home-assistant/internal/autoupdate"
	"github.com/giaever-online-iot/home-assistant/internal/config"
	"github.com/giaever-online-iot/home-assistant/internal/lock"
)

const enabledUTC = `{"docker":{"timezone":"UTC"},"auto-update":{"enabled":true,"window":"03:00-05:00"}}`

var (
	inWindow  = time.Date(2026, 12, 15, 3, 15, 0, 0, time.UTC)
	outWindow = time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
)

// tickRig counts what a tick touches.
type tickRig struct {
	deps                          tickDeps
	f                             *fakeRunner
	out                           bytes.Buffer
	path                          string
	dockerChecks, locks, updaters int
	busy                          bool
}

func newTickRig(t *testing.T, cfgJSON string, st autoupdate.State, now time.Time, candidate string) *tickRig {
	t.Helper()
	r := &tickRig{f: auBox(candidate), path: filepath.Join(t.TempDir(), "state.json")}
	if err := autoupdate.Save(r.path, st); err != nil {
		t.Fatal(err)
	}
	r.deps = tickDeps{
		loadConfig:  func() (config.Config, error) { return config.Parse([]byte(cfgJSON)) },
		statePath:   r.path,
		now:         func() time.Time { return now },
		dockerSteps: func() []string { r.dockerChecks++; return nil },
		tryLock: func() (func(), lock.Holder, error) {
			r.locks++
			if r.busy {
				return nil, lock.Holder{Command: "auto-update run", PID: 7, Since: inWindow}, lock.ErrBusy
			}
			return func() {}, lock.Holder{}, nil
		},
		newUpdater: func(cfg config.Config, st autoupdate.State) *updater {
			r.updaters++
			u, _ := newTestUpdater(t, r.f, cfgJSON, st, allHealthy)
			u.cfg, u.statePath, u.out, u.now = cfg, r.path, &r.out, func() time.Time { return now }
			return u
		},
		out: &r.out,
	}
	return r
}

func (r *tickRig) state(t *testing.T) autoupdate.State {
	st, err := autoupdate.Load(r.path)
	if err != nil {
		t.Fatal(err)
	}
	return st
}

// summaryLines are the auto-update: lines (D21: exactly one per tick that
// passes gating; progress lines start "auto-update progress:").
func (r *tickRig) summaryLines() []string {
	var s []string
	for _, l := range strings.Split(r.out.String(), "\n") {
		if strings.HasPrefix(l, "auto-update: ") {
			s = append(s, l)
		}
	}
	return s
}

// T3 (D5, D15): idle + disabled → no docker check, no lock, no output, and
// suspended is cleared.
func TestTickDisabledClearsSuspended(t *testing.T) {
	r := newTickRig(t, `{}`, autoupdate.State{Suspended: true}, inWindow, "sha256:new")
	if err := runTick(r.deps); err != nil {
		t.Fatal(err)
	}
	if r.dockerChecks+r.locks+r.updaters != 0 || r.out.Len() != 0 || len(r.f.calls) != 0 {
		t.Errorf("docker checks %d, locks %d, updaters %d, output %q, calls %q; want none",
			r.dockerChecks, r.locks, r.updaters, r.out.String(), r.f.calls)
	}
	if r.state(t).Suspended {
		t.Error("suspended not cleared")
	}
}

// T3 (D5): outside the window, or the night already done → silent no-op;
// suspended stays.
func TestTickGatedOut(t *testing.T) {
	done := time.Date(2026, 12, 15, 3, 0, 0, 0, time.UTC)
	for name, tc := range map[string]struct {
		st  autoupdate.State
		now time.Time
	}{
		"outside the window": {autoupdate.State{Suspended: true}, outWindow},
		"windowDone":         {autoupdate.State{WindowDone: &done}, inWindow},
	} {
		r := newTickRig(t, enabledUTC, tc.st, tc.now, "sha256:new")
		if err := runTick(r.deps); err != nil {
			t.Fatal(err)
		}
		if r.dockerChecks+r.locks+r.updaters != 0 || r.out.Len() != 0 {
			t.Errorf("%s: docker checks %d, locks %d, updaters %d, output %q; want none", name, r.dockerChecks, r.locks, r.updaters, r.out.String())
		}
		if name == "outside the window" && !r.state(t).Suspended {
			t.Errorf("%s: suspended cleared by an enabled tick", name)
		}
	}
}

// T3 (D5, M14): an unfinished run is recovered whatever enabled, the window
// and windowDone say, under the lock, with one summary line.
func TestTickRecoversWhenDisabledOutsideTheWindow(t *testing.T) {
	r := newTickRig(t, `{}`, inPhase(autoupdate.PhaseStopped, recRun), outWindow, "sha256:new")
	if err := runTick(r.deps); err != nil {
		t.Fatal(err)
	}
	if r.locks != 1 || r.updaters != 1 {
		t.Fatalf("locks %d, updaters %d; want the recovery under the lock", r.locks, r.updaters)
	}
	if l := r.summaryLines(); len(l) != 1 || !strings.Contains(l[0], "interrupted before the update") {
		t.Errorf("summary lines %q", l)
	}
	if st := r.state(t); !st.Idle() || st.WindowDone != nil {
		t.Errorf("state %+v, want idle and no windowDone", st)
	}
}

// T10 (R3, M26): while a live run holds the lock with phase ≠ idle, the
// tick does nothing at all.
func TestTickLeavesALiveRunAlone(t *testing.T) {
	r := newTickRig(t, enabledUTC, inPhase(autoupdate.PhaseChecking, recRun), inWindow, "sha256:new")
	r.busy = true
	if err := runTick(r.deps); err != nil {
		t.Fatal(err)
	}
	if r.updaters != 0 || r.out.Len() != 0 || len(r.f.calls) != 0 {
		t.Errorf("updaters %d, output %q, calls %q; want nothing", r.updaters, r.out.String(), r.f.calls)
	}
}

// T10 (D13 R3, M14b): an unfinished run that someone else finished while
// the tick waited for the lock: the state re-read under the lock is idle,
// so the tick does nothing; with auto-update off and outside the window
// it must not fall through to a check.
func TestTickRereadsTheStateUnderTheLock(t *testing.T) {
	r := newTickRig(t, `{"docker":{"timezone":"UTC"}}`, inPhase(autoupdate.PhaseChecking, recRun), outWindow, "sha256:new")
	lockOnly := r.deps.tryLock
	r.deps.tryLock = func() (func(), lock.Holder, error) {
		if err := autoupdate.Save(r.path, autoupdate.State{}); err != nil { // the other holder finished
			t.Fatal(err)
		}
		return lockOnly()
	}
	if err := runTick(r.deps); err != nil {
		t.Fatal(err)
	}
	if r.updaters != 0 || r.out.Len() != 0 || len(r.f.calls) != 0 {
		t.Errorf("updaters %d, output %q, calls %q; want nothing", r.updaters, r.out.String(), r.f.calls)
	}
}

// T3 (D5, D21, M9): a completed run sets windowDone to the occurrence
// start; a transient one does not; each prints exactly one summary line.
func TestTickWindowDone(t *testing.T) {
	start := time.Date(2026, 12, 15, 3, 0, 0, 0, time.UTC)
	r := newTickRig(t, enabledUTC, autoupdate.State{}, inWindow, "sha256:old") // up to date
	if err := runTick(r.deps); err != nil {
		t.Fatal(err)
	}
	if st := r.state(t); st.WindowDone == nil || !st.WindowDone.Equal(start) || st.LastRun.Result != autoupdate.ResultUpToDate {
		t.Errorf("up to date: state %+v, want windowDone %v", st, start)
	}
	if l := r.summaryLines(); len(l) != 1 || l[0] != "auto-update: up to date (sha256:old)" {
		t.Errorf("summary lines %q", l)
	}

	r = newTickRig(t, enabledUTC, autoupdate.State{}, inWindow, "sha256:new")
	r.f.streamErrs = map[string]error{keyPullStable: errors.New("ghcr.io: no route to host")}
	if err := runTick(r.deps); err != nil {
		t.Fatal(err)
	}
	if st := r.state(t); st.WindowDone != nil || st.LastRun.Result != autoupdate.ResultTransient {
		t.Errorf("transient: state %+v, want no windowDone", st)
	}
	if l := r.summaryLines(); len(l) != 1 {
		t.Errorf("summary lines %q, want one", l)
	}
}

// T3 (D5, D17): docker not ready, or the lock busy, inside the window →
// one line, transient, windowDone unset.
func TestTickTransientGates(t *testing.T) {
	r := newTickRig(t, enabledUTC, autoupdate.State{}, inWindow, "sha256:new")
	r.deps.dockerSteps = func() []string { return []string{"sudo snap connect home-assistant:docker docker:docker-daemon"} }
	if err := runTick(r.deps); err != nil {
		t.Fatal(err)
	}
	if l := r.summaryLines(); len(l) != 1 || !strings.Contains(l[0], "docker isn't ready") || r.locks != 0 {
		t.Errorf("docker not ready: lines %q, locks %d", l, r.locks)
	}

	r = newTickRig(t, enabledUTC, autoupdate.State{}, inWindow, "sha256:new")
	r.busy = true
	if err := runTick(r.deps); err != nil {
		t.Fatal(err)
	}
	l := r.summaryLines()
	if len(l) != 1 || !strings.Contains(l[0], "home-assistant.auto-update run (pid 7) has been running since") || !strings.Contains(l[0], "retrying next tick") {
		t.Errorf("busy: lines %q", l)
	}
	if r.state(t).WindowDone != nil || r.updaters != 0 {
		t.Error("busy tick set windowDone or ran")
	}
}

// T3 (D6): `run` never sets windowDone.
func TestRunNeverSetsWindowDone(t *testing.T) {
	f := auBox("sha256:old")
	u, out := newTestUpdater(t, f, enabledUTC, autoupdate.State{}, allHealthy)
	if err := u.finish(u.runOnce(), true); err != nil {
		t.Fatal(err)
	}
	if u.st.WindowDone != nil || !strings.HasPrefix(out.String(), "auto-update: up to date") {
		t.Errorf("windowDone %v, output %q", u.st.WindowDone, out.String())
	}
}

// D15: suspended exits non-zero; `run` also on a transient failure.
func TestFinishExitStatus(t *testing.T) {
	u, _ := newTestUpdater(t, auBox("sha256:old"), `{}`, autoupdate.State{}, allHealthy)
	if err := u.finish(outcome{autoupdate.ResultSuspended, "x"}, false); err == nil {
		t.Error("suspended returned nil")
	}
	if err := u.finish(outcome{autoupdate.ResultTransient, "x"}, false); err != nil {
		t.Error("a transient tick returned an error")
	}
	if err := u.finish(outcome{autoupdate.ResultTransient, "x"}, true); err == nil {
		t.Error("a transient run returned nil")
	}
}

// T16 (D7): the rehearsal flags parse; anything else is a usage error.
func TestParseRunArgs(t *testing.T) {
	zeros := "sha256:" + strings.Repeat("0", 64)
	o, err := parseRunArgs([]string{"--assume-running", zeros, "--simulate-unhealthy"})
	if err != nil || o.AssumeRunning != zeros || !o.SimulateUnhealthy {
		t.Errorf("parseRunArgs = %+v, %v", o, err)
	}
	for _, bad := range [][]string{{"--assume-running"}, {"--assume-running", "sha256:zz"}, {"--force"}} {
		if _, err := parseRunArgs(bad); err == nil {
			t.Errorf("parseRunArgs(%q) accepted", bad)
		}
	}
}

// D20: status names the pin, its cause and the way back.
func TestStatusLines(t *testing.T) {
	cfg := mustParse(t, `{"image":{"digest":"sha256:old"},"docker":{"timezone":"UTC"},"auto-update":{"enabled":true}}`)
	st := autoupdate.State{
		AutoPin: "sha256:old", Bad: &autoupdate.BadDigest{Digest: "sha256:new", At: inWindow},
		LastRun: &autoupdate.LastRun{At: inWindow, Result: autoupdate.ResultRolledBack, Message: "rolled back"},
	}
	got := strings.Join(statusLines(cfg, st, "sha256:old", outWindow), "\n")
	for _, want := range []string{
		"auto-update: enabled",
		"window: 03:00-05:00 (UTC), next 2026-12-16 03:00",
		"last run: 2026-12-15 03:15 rolled-back: rolled back",
		"running: sha256:old (ghcr.io/home-assistant/home-assistant:stable)",
		"bad: sha256:new failed on 2026-12-15",
		"HA is held at sha256:old after a failed update; `sudo home-assistant.update` returns to stable",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("status lacks %q:\n%s", want, got)
		}
	}
	if strings.Contains(strings.Join(statusLines(mustParse(t, `{}`), autoupdate.State{}, "", outWindow), "\n"), "held at") {
		t.Error("the hint shows without an auto pin")
	}
}

// D17: the mutating commands lock; reads and the auto-update/daemon paths
// (which lock themselves) do not.
func TestLockedCommand(t *testing.T) {
	for _, c := range []struct {
		cmd  string
		args []string
		want bool
	}{
		{"reconcile", nil, true}, {"update", nil, true}, {"backup", nil, true}, {"rollback", nil, true},
		{"install", []string{"hacs"}, true}, {"ingress", []string{"sync"}, true},
		// W-18 re-review 1: bare `ingress` is sync (it may restart HA or call
		// the HA API since W-15); only `show` reads.
		{"ingress", nil, true}, {"ingress", []string{"sync", "--force"}, true}, {"ingress", []string{"show"}, false},
		{"check-config", nil, false}, {"cli", nil, false}, {"validate", nil, false}, {"prune-config", nil, false},
		{"daemon", nil, false}, {"auto-update", []string{"status"}, false},
	} {
		if got := lockedCommand(c.cmd, c.args); got != c.want {
			t.Errorf("lockedCommand(%s %v) = %v, want %v", c.cmd, c.args, got, c.want)
		}
	}
}

// T12 (D17): a busy CLI command fails naming the holder and the status
// command.
func TestTakeCLILockBusy(t *testing.T) {
	t.Setenv("SNAP_COMMON", t.TempDir())
	held, _, err := lock.TryAcquire(lockPath(), "auto-update run", inWindow)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Release()
	_, err = takeCLILock("reconcile")
	if err == nil || !strings.Contains(err.Error(), "home-assistant.auto-update run (pid ") || !strings.Contains(err.Error(), "see `home-assistant.auto-update status`") {
		t.Errorf("takeCLILock = %v", err)
	}
}

// Controller ruling Q1 A (D9, D5): a docker error reading HA at the start
// of a check is transient ("retrying next tick"), not stage-1 "cannot
// compare", which completes the night (windowDone). Nothing is pulled.
func TestTickCheckDockerErrorIsTransient(t *testing.T) {
	for _, failing := range []string{keyExistsHA, keyHAImageID} {
		r := newTickRig(t, enabledUTC, autoupdate.State{}, inWindow, "sha256:new")
		r.f.errs[failing] = errors.New("Cannot connect to the Docker daemon")
		if err := runTick(r.deps); err != nil {
			t.Fatal(err)
		}
		st := r.state(t)
		if st.WindowDone != nil || st.LastRun == nil || st.LastRun.Result != autoupdate.ResultTransient ||
			!strings.Contains(st.LastRun.Message, "cannot inspect Home Assistant") {
			t.Errorf("%s fails: state %+v, last run %+v; want transient, no windowDone", failing, st, st.LastRun)
		}
		if r.f.count("pull ") != 0 {
			t.Errorf("%s fails: pulled", failing)
		}
	}
}

// Controller ruling Q1 D (D20): while a rollback is unfinished, status says
// HA is not started until it completes, and both ways it completes.
func TestStatusLinesRollingBack(t *testing.T) {
	want := "Home Assistant is not started until the rollback completes; the hourly tick retries it, or run: `sudo home-assistant.rollback`"
	got := strings.Join(statusLines(mustParse(t, `{}`), inPhase(autoupdate.PhaseRollingBack, recRun), "", outWindow), "\n")
	if !strings.Contains(got, want) {
		t.Errorf("status lacks %q:\n%s", want, got)
	}
	if got := strings.Join(statusLines(mustParse(t, `{}`), inPhase(autoupdate.PhaseRollbackChecking, recRun), "", outWindow), "\n"); strings.Contains(got, "until the rollback completes") {
		t.Errorf("the rolling-back line shows in phase rollback-checking:\n%s", got)
	}
}

// W-18 review 2 (D20): while the rollback is unfinished, status names only
// the rollback. The pin is already set, but `update` would create HA from
// the floating tag on a possibly half-restored /config. Once HA is back on
// the old image (rollback-checking) the held line returns.
func TestStatusLinesRollingBackNoUpdateHint(t *testing.T) {
	cfg := mustParse(t, `{"image":{"digest":"sha256:old"}}`)
	st := inPhase(autoupdate.PhaseRollingBack, recRun)
	st.AutoPin = "sha256:old"
	got := strings.Join(statusLines(cfg, st, "", outWindow), "\n")
	if !strings.Contains(got, "`sudo home-assistant.rollback`") || strings.Contains(got, "home-assistant.update") {
		t.Errorf("rolling-back status must name home-assistant.rollback and never home-assistant.update:\n%s", got)
	}
	st.Phase = autoupdate.PhaseRollbackChecking
	if got := strings.Join(statusLines(cfg, st, "sha256:old", outWindow), "\n"); !strings.Contains(got, "HA is held at sha256:old") {
		t.Errorf("rollback-checking status lacks the held line:\n%s", got)
	}
}
