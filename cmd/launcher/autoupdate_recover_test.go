package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/giaever-online-iot/home-assistant/internal/autoupdate"
	"github.com/giaever-online-iot/home-assistant/internal/backup"
	"github.com/giaever-online-iot/home-assistant/internal/config"
	"github.com/giaever-online-iot/home-assistant/internal/docker"
	"github.com/giaever-online-iot/home-assistant/internal/dockerargs"
)

var recRun = autoupdate.RunRecord{Old: "sha256:old", Candidate: "sha256:new", Snapshot: snapName}

func inPhase(p autoupdate.Phase, rec autoupdate.RunRecord) autoupdate.State {
	r := rec
	return autoupdate.State{Phase: p, Run: &r}
}

// haIs puts the fake's HA container on the candidate, or makes it absent;
// auBox starts it on the old image.
func haIs(f *fakeRunner, which string) {
	switch which {
	case "candidate":
		f.outputs[keyHAImageID] = "sha256:img-cand"
	case "absent":
		f.outputs[keyExistsHA] = ""
		f.errs[keyHAImageID] = errors.New("No such object: homeassistant")
	}
}

// T10 (D13): tick recovery, one case per table row.
func TestTickRecovery(t *testing.T) {
	restore := strings.Join(backup.RestoreArgs("homeassistant-config", haRegistry+"@sha256:old", snapName), " ")
	unpinned := recRun
	unpinned.Unpinned = true
	same := autoupdate.RunRecord{Old: "sha256:old", Candidate: "sha256:old", Snapshot: snapName}
	cases := []struct {
		name    string
		st      autoupdate.State
		ha      string // old, candidate, absent
		healthy map[healthPurpose]bool
		result  autoupdate.Result
		has     []string // calls that must appear, in order
		hasNot  []string
	}{
		{"stopped: partials deleted, no rollback", inPhase(autoupdate.PhaseStopped, recRun), "old", allHealthy, autoupdate.ResultInterrupted,
			[]string{strings.Join(backup.RemovePartialArgs(haRegistry+":stable", snapName), " ")}, []string{keyRemoveHA, "<health"}},
		{"snapshotted + unpinned: re-pin", inPhase(autoupdate.PhaseSnapshotted, unpinned), "old", allHealthy, autoupdate.ResultInterrupted,
			[]string{"<snapctl set image.digest=sha256:old>"}, []string{keyRemoveHA, "<health"}},
		{"unpinned + old present: re-pin, nothing else", inPhase(autoupdate.PhaseUnpinned, unpinned), "old", allHealthy, autoupdate.ResultInterrupted,
			[]string{"<snapctl set image.digest=sha256:old>"}, []string{keyRemoveHA, "<health", restore}},
		{"recreating + candidate + unhealthy: rollback to the recorded snapshot", inPhase(autoupdate.PhaseRecreating, recRun), "candidate", map[healthPurpose]bool{healthRollback: true}, autoupdate.ResultRolledBack,
			[]string{"<health update>", "<snapctl set image.digest=sha256:old>", keyRemoveHA, restore, "<health rollback>"}, nil},
		{"checking + candidate + healthy: success", inPhase(autoupdate.PhaseChecking, recRun), "candidate", allHealthy, autoupdate.ResultUpdated,
			[]string{"<health update>"}, []string{keyRemoveHA}},
		{"checking + absent: rollback path", inPhase(autoupdate.PhaseChecking, recRun), "absent", allHealthy, autoupdate.ResultRolledBack,
			[]string{"<snapctl set image.digest=sha256:old>", restore, prefixRunHA, "<health rollback>"}, []string{"<health update>"}},
		{"rolling-back: pin and restore again", inPhase(autoupdate.PhaseRollingBack, recRun), "candidate", allHealthy, autoupdate.ResultRolledBack,
			[]string{"<snapctl set image.digest=sha256:old>", keyRemoveHA, restore, prefixRunHA, "<health rollback>"}, []string{"<health update>"}},
		{"rollback-checking + unhealthy: suspend", inPhase(autoupdate.PhaseRollbackChecking, recRun), "old", nil, autoupdate.ResultSuspended,
			[]string{"<health rollback>"}, []string{keyRemoveHA}},
		{"rollback-checking + absent: rollback path again (reviewer note 2)", inPhase(autoupdate.PhaseRollbackChecking, recRun), "absent", allHealthy, autoupdate.ResultRolledBack,
			[]string{"<snapctl set image.digest=sha256:old>", restore, prefixRunHA, "<health rollback>"}, nil},
		{"rehearsal old == candidate: the health check runs (reviewer note 1)", inPhase(autoupdate.PhaseRecreating, same), "old", allHealthy, autoupdate.ResultUpdated,
			[]string{"<health update>"}, []string{keyRemoveHA}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := auBox("sha256:new")
			haIs(f, tc.ha)
			u, _ := newTestUpdater(t, f, `{}`, tc.st, tc.healthy)
			got := u.recover(actorTick)
			if got.result != tc.result {
				t.Fatalf("result %v %q, want %v; calls:\n%s", got.result, got.message, tc.result, strings.Join(f.calls, "\n"))
			}
			if len(tc.has) > 0 {
				inOrder(t, f.calls, tc.has...)
			}
			for _, c := range tc.hasNot {
				if indexOfCall(f.calls, c) >= 0 {
					t.Errorf("unexpected %q; calls:\n%s", c, strings.Join(f.calls, "\n"))
				}
			}
			if f.count("pull ") != 0 {
				t.Errorf("recovery pulled")
			}
			if !u.st.Idle() {
				t.Errorf("phase %q after recovery, want idle", u.st.Phase)
			}
			if tc.name == "unpinned + old present: re-pin, nothing else" && u.st.Bad != nil {
				t.Errorf("a candidate that never ran was recorded as bad")
			}
		})
	}
}

// daemonBox is auBox with a state file in the given phase; it returns the
// fake, the state path and the daemon's start config.
func daemonBox(t *testing.T, st autoupdate.State, ha string, cfgJSON string) (*fakeRunner, string, config.Config) {
	t.Helper()
	f := auBox("sha256:new")
	haIs(f, ha)
	path := filepath.Join(t.TempDir(), "state.json")
	if err := autoupdate.Save(path, st); err != nil {
		t.Fatal(err)
	}
	return f, path, mustParse(t, cfgJSON)
}

// daemonStart is the daemon's D13 recovery followed by its start reconcile.
func daemonStart(t *testing.T, f *fakeRunner, path string, cfg config.Config) config.Config {
	t.Helper()
	cli := docker.NewWithRunner(f)
	var out bytes.Buffer
	cfg, noPull, err := daemonRecover(cli, cfg, fakeSnapctl{f}, path, &out)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reconcileSetWith(cli, cfg, false, noPull, false); err != nil {
		t.Fatal(err)
	}
	return cfg
}

// T10a (D13, D26): the daemon on phase rolling-back, or recreating with HA
// absent: pin, rm, restore, create from registry@old, never a pull and
// never a create from registry:channel.
func TestDaemonRecoveryRollsBackWithoutPull(t *testing.T) {
	for _, tc := range []struct {
		phase autoupdate.Phase
		ha    string
	}{{autoupdate.PhaseRollingBack, "candidate"}, {autoupdate.PhaseRecreating, "absent"}} {
		f, path, cfg := daemonBox(t, inPhase(tc.phase, recRun), tc.ha, `{}`)
		cfg = daemonStart(t, f, path, cfg)
		if cfg.ImageDigest != "sha256:old" {
			t.Errorf("%s: cfg digest %q, want sha256:old", tc.phase, cfg.ImageDigest)
		}
		inOrder(t, f.calls, "<snapctl set image.digest=sha256:old>", strings.Join(backup.RestoreArgs("homeassistant-config", haRegistry+"@sha256:old", snapName), " "), prefixRunHA)
		if f.count("pull ") != 0 {
			t.Errorf("%s: the daemon pulled (M15/M19)", tc.phase)
		}
		for _, c := range f.calls {
			if strings.HasPrefix(c, prefixRunHA) && strings.HasSuffix(c, ":stable") {
				t.Errorf("%s: HA created from the floating tag", tc.phase)
			}
		}
		st, _ := autoupdate.Load(path)
		if st.Phase != autoupdate.PhaseRollbackChecking {
			t.Errorf("%s: phase %q, want rollback-checking (the tick checks)", tc.phase, st.Phase)
		}
	}
}

// T10a (D26, M15b), changed by controller ruling Q1 D (D13: the daemon
// only makes the box safe, "whole config"): the restore fails, so the
// rollback path stops with HA removed and /config possibly incomplete. The
// daemon must then neither create nor start HA (and never pull); it
// reconciles the add-ons only, prints one auto-update: line naming why and
// both fixes, records it as the last run, releases the lock and waits for
// the phase to leave rolling-back instead of re-running the restore.
func TestDaemonHoldsHAAfterAFailedRollback(t *testing.T) {
	f, path, cfg := daemonBox(t, inPhase(autoupdate.PhaseRollingBack, recRun), "candidate", withAddon)
	restore := strings.Join(backup.RestoreArgs("homeassistant-config", haRegistry+"@sha256:old", snapName), " ")
	f.streamErrs = map[string]error{restore: errors.New("no space left on device")}
	cli := docker.NewWithRunner(f)
	var out bytes.Buffer
	var order []string
	polls := 0
	var atFirstPoll autoupdate.State
	err := daemonSequence(daemonDeps{
		acquire:    func() (func(), error) { return func() { order = append(order, "release") }, nil },
		loadConfig: func() (config.Config, error) { return cfg, nil },
		prepare: func(c config.Config) (config.Config, bool, error) {
			return daemonRecover(cli, c, fakeSnapctl{f}, path, &out)
		},
		reconcile: func(c config.Config, noPull, withoutHA bool) error {
			order = append(order, "reconcile")
			_, err := reconcileSetWith(cli, c, false, noPull, withoutHA)
			return err
		},
		follow: func() error { order = append(order, "follow"); return nil },
		wait: func() error {
			order = append(order, "wait")
			return waitForRollback(path, func() {
				polls++
				if polls == 1 {
					atFirstPoll, _ = autoupdate.Load(path)
				}
				if polls == 2 { // the tick finished the rollback meanwhile
					_ = autoupdate.Save(path, autoupdate.State{})
				}
			})
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(order, ","); got != "reconcile,release,wait" || polls != 2 {
		t.Errorf("order %s, polls %d; want reconcile,release,wait and 2 polls", got, polls)
	}
	for _, c := range []string{prefixRunHA, keyStartHA, "pull " + haRegistry} { // the add-on's own create pulls its image
		if n := f.count(c); n != 0 {
			t.Errorf("%q called %d times, want 0; calls:\n%s", c, n, strings.Join(f.calls, "\n"))
		}
	}
	if f.count("run -d --name ha-addon-nodered ") != 1 {
		t.Errorf("the add-on was not reconciled; calls:\n%s", strings.Join(f.calls, "\n"))
	}
	var lines []string
	for _, l := range strings.Split(out.String(), "\n") {
		if strings.HasPrefix(l, "auto-update: ") {
			lines = append(lines, l)
		}
	}
	if len(lines) != 1 {
		t.Fatalf("auto-update: lines %q, want exactly one", lines)
	}
	t.Logf("journal: %s", lines[0])
	for _, want := range []string{"Home Assistant was not started", "sha256:old", "restoring " + snapName, "no space left on device", "/config may be incomplete", "hourly auto-update tick", "sudo home-assistant.rollback"} {
		if !strings.Contains(lines[0], want) {
			t.Errorf("the line lacks %q: %s", want, lines[0])
		}
	}
	lr := atFirstPoll.LastRun
	if atFirstPoll.Phase != autoupdate.PhaseRollingBack || lr == nil || lr.Result != autoupdate.ResultTransient || "auto-update: "+lr.Message != lines[0] {
		t.Errorf("state while waiting %+v, last run %+v; want rolling-back and the line as a transient last run", atFirstPoll, lr)
	}
}

// Controller ruling Q1 D: the tick's failed rollback after HA was removed
// says HA is not running and names the manual fix.
func TestTickRollbackFailureAfterTheRemoveNamesTheFix(t *testing.T) {
	f := auBox("sha256:new")
	f.streamErrs = map[string]error{strings.Join(backup.RestoreArgs("homeassistant-config", haRegistry+"@sha256:old", snapName), " "): errors.New("no space left on device")}
	u, _ := newTestUpdater(t, f, `{}`, inPhase(autoupdate.PhaseRollingBack, recRun), allHealthy)
	got := u.recover(actorTick)
	if got.result != autoupdate.ResultTransient || !strings.Contains(got.message, "Home Assistant is not running") || !strings.Contains(got.message, "sudo home-assistant.rollback") {
		t.Errorf("result %v %q, want transient naming HA not running and sudo home-assistant.rollback", got.result, got.message)
	}
	if u.st.Phase != autoupdate.PhaseRollingBack {
		t.Errorf("phase %q, want rolling-back", u.st.Phase)
	}
}

// T10a (R1, M25): phase unpinned with the old container present → re-pin
// before the reconcile, which then pulls, removes and runs nothing.
func TestDaemonRecoveryRepinsOldContainer(t *testing.T) {
	unpinned := recRun
	unpinned.Unpinned = true
	f, path, cfg := daemonBox(t, inPhase(autoupdate.PhaseUnpinned, unpinned), "old", `{}`)
	pinned := cfg
	pinned.ImageDigest = "sha256:old"
	f.outputs[keyHashHA] = dockerargs.SpecHash(pinned) // the old container was created pinned
	f.outputs["inspect -f {{.State.Running}} homeassistant"] = "true"
	daemonStart(t, f, path, cfg)
	if indexOfCall(f.calls, "<snapctl set image.digest=sha256:old>") < 0 {
		t.Fatal("no re-pin")
	}
	for _, p := range []string{"pull ", keyRemoveHA, prefixRunHA} {
		if n := f.count(p); n != 0 {
			t.Errorf("%q called %d times, want 0; calls:\n%s", p, n, strings.Join(f.calls, "\n"))
		}
	}
	if st, _ := autoupdate.Load(path); !st.Idle() {
		t.Errorf("phase %q, want idle", st.Phase)
	}
}

// T10a (D13): phase checking with the candidate running → a plain
// reconcile, no health check (daemonRecover's would panic), phase kept.
func TestDaemonRecoveryLeavesCheckToTheTick(t *testing.T) {
	f, path, cfg := daemonBox(t, inPhase(autoupdate.PhaseChecking, recRun), "candidate", `{}`)
	f.outputs[keyHashHA] = dockerargs.SpecHash(cfg)
	daemonStart(t, f, path, cfg)
	if f.count(keyRemoveHA) != 0 || f.count("pull ") != 0 {
		t.Errorf("the daemon touched the candidate; calls:\n%s", strings.Join(f.calls, "\n"))
	}
	if st, _ := autoupdate.Load(path); st.Phase != autoupdate.PhaseChecking {
		t.Errorf("phase %q, want checking", st.Phase)
	}
}

// D26 (M15b): a daemon reconcile during a non-idle phase recreates HA from the local image, never pulling.
func TestDaemonRecreatesWithoutPullDuringARun(t *testing.T) {
	f, path, cfg := daemonBox(t, inPhase(autoupdate.PhaseChecking, recRun), "candidate", `{}`)
	f.outputs[keyHashHA] = "stale"
	daemonStart(t, f, path, cfg)
	if f.count(keyRemoveHA) != 1 || f.count(prefixRunHA) != 1 {
		t.Errorf("HA not recreated once; calls:\n%s", strings.Join(f.calls, "\n"))
	}
	if n := f.count("pull "); n != 0 {
		t.Errorf("the daemon pulled %d time(s) during a run; calls:\n%s", n, strings.Join(f.calls, "\n"))
	}
}

// T12 (D17, M10, M21): the daemon takes the lock before loading the config
// and releases it before following the logs.
func TestDaemonLockOrder(t *testing.T) {
	var order []string
	step := func(s string) { order = append(order, s) }
	err := daemonSequence(daemonDeps{
		acquire:    func() (func(), error) { step("acquire"); return func() { step("release") }, nil },
		loadConfig: func() (config.Config, error) { step("load"); return config.Config{}, nil },
		prepare:    func(c config.Config) (config.Config, bool, error) { step("prepare"); return c, false, nil },
		reconcile:  func(config.Config, bool, bool) error { step("reconcile"); return nil },
		follow:     func() error { step("follow"); return nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(order, ","); got != "acquire,load,prepare,reconcile,release,follow" {
		t.Errorf("order %s, want acquire,load,prepare,reconcile,release,follow", got)
	}
}

// D17: a failed start reconcile still releases the lock (systemd restarts
// the daemon; the lock must not outlive it in the meantime).
func TestDaemonReleasesOnError(t *testing.T) {
	released := false
	_ = daemonSequence(daemonDeps{
		acquire:    func() (func(), error) { return func() { released = true }, nil },
		loadConfig: func() (config.Config, error) { return config.Config{}, nil },
		prepare:    func(c config.Config) (config.Config, bool, error) { return c, false, nil },
		reconcile:  func(config.Config, bool, bool) error { return errors.New("HA failed") },
		follow:     func() error { t.Error("followed logs after a failed reconcile"); return nil },
	})
	if !released {
		t.Error("lock not released after a failed reconcile")
	}
}

var errDockerDown = errors.New("Cannot connect to the Docker daemon at unix:///var/run/docker.sock. Is the docker daemon running?")

// Controller ruling Q1 A (D13): a docker error while recovery reads the HA
// container is "cannot tell", never "absent": no rm, no restore, no pin, no
// health check, the state file untouched, transient. The next tick tries
// again; a candidate is never recorded as bad on a docker error.
func TestTickRecoveryDockerErrorIsTransient(t *testing.T) {
	restore := strings.Join(backup.RestoreArgs("homeassistant-config", haRegistry+"@sha256:old", snapName), " ")
	unpinned := recRun
	unpinned.Unpinned = true
	for _, tc := range []struct {
		name    string
		st      autoupdate.State
		failing string
	}{
		{"checking, docker ps fails", inPhase(autoupdate.PhaseChecking, recRun), keyExistsHA},
		{"rollback-checking, docker ps fails", inPhase(autoupdate.PhaseRollbackChecking, recRun), keyExistsHA},
		{"unpinned, inspect of HA's image fails", inPhase(autoupdate.PhaseUnpinned, unpinned), keyHAImageID},
		{"rollback-checking, inspect of HA's image fails", inPhase(autoupdate.PhaseRollbackChecking, recRun), keyHAImageID},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := auBox("sha256:new")
			f.errs[tc.failing] = errDockerDown
			u, _ := newTestUpdater(t, f, `{}`, tc.st, allHealthy)
			if err := autoupdate.Save(u.statePath, tc.st); err != nil {
				t.Fatal(err)
			}
			before, _ := os.ReadFile(u.statePath)
			got := u.recover(actorTick)
			if got.result != autoupdate.ResultTransient || !strings.Contains(got.message, "cannot inspect Home Assistant") {
				t.Errorf("result %v %q, want transient \"cannot inspect Home Assistant\"", got.result, got.message)
			}
			for _, c := range []string{keyRemoveHA, restore, prefixRunHA, "<snapctl", "<health"} {
				if indexOfCall(f.calls, c) >= 0 {
					t.Errorf("unexpected %q on a docker error; calls:\n%s", c, strings.Join(f.calls, "\n"))
				}
			}
			if after, _ := os.ReadFile(u.statePath); !bytes.Equal(before, after) {
				t.Errorf("the state file changed:\n%s\nwant:\n%s", after, before)
			}
			if u.st.Phase != tc.st.Phase || u.st.Bad != nil || *u.st.Run != *tc.st.Run {
				t.Errorf("state %+v, want phase %s, the run untouched, no bad", u.st, tc.st.Phase)
			}
		})
	}
}

// Controller ruling Q1 A (D13): the daemon that cannot read the HA
// container exits with an error before its reconcile (systemd restarts it
// after restart-delay); it changes nothing.
func TestDaemonDockerErrorDoesNotReconcile(t *testing.T) {
	for _, tc := range []struct {
		phase   autoupdate.Phase
		failing string
	}{{autoupdate.PhaseChecking, keyExistsHA}, {autoupdate.PhaseRollbackChecking, keyExistsHA}, {autoupdate.PhaseRecreating, keyHAImageID}} {
		f, path, cfg := daemonBox(t, inPhase(tc.phase, recRun), "candidate", `{}`)
		f.errs[tc.failing] = errDockerDown
		before, _ := os.ReadFile(path)
		reconciled, released := false, false
		err := daemonSequence(daemonDeps{
			acquire:    func() (func(), error) { return func() { released = true }, nil },
			loadConfig: func() (config.Config, error) { return cfg, nil },
			prepare: func(c config.Config) (config.Config, bool, error) {
				return daemonRecover(docker.NewWithRunner(f), c, fakeSnapctl{f}, path, &bytes.Buffer{})
			},
			reconcile: func(config.Config, bool, bool) error { reconciled = true; return nil },
			follow:    func() error { t.Errorf("%s: followed logs", tc.phase); return nil },
		})
		if err == nil || reconciled || !released {
			t.Errorf("%s: err %v, reconciled %v, lock released %v; want an error, no reconcile, the lock released", tc.phase, err, reconciled, released)
		}
		for _, c := range []string{keyRemoveHA, "<snapctl", prefixRunHA, "run --rm"} {
			if indexOfCall(f.calls, c) >= 0 {
				t.Errorf("%s: unexpected %q; calls:\n%s", tc.phase, c, strings.Join(f.calls, "\n"))
			}
		}
		if after, _ := os.ReadFile(path); !bytes.Equal(before, after) {
			t.Errorf("%s: the state file changed:\n%s", tc.phase, after)
		}
	}
}

// Controller ruling Q1 B (D13): recovery whose re-pin fails keeps the phase
// and is transient (tick); the daemon exits before its reconcile, which
// would otherwise see an unpinned spec and pull the floating tag (R1).
func TestRecoveryPinFailureKeepsThePhase(t *testing.T) {
	unpinned := recRun
	unpinned.Unpinned = true
	for _, phase := range []autoupdate.Phase{autoupdate.PhaseSnapshotted, autoupdate.PhaseUnpinned} {
		f := auBox("sha256:new")
		f.errs[pinOld] = errSnapctl
		u, _ := newTestUpdater(t, f, `{}`, inPhase(phase, unpinned), allHealthy)
		got := u.recover(actorTick)
		if got.result != autoupdate.ResultTransient || u.st.Phase != phase || u.st.AutoPin != "" {
			t.Errorf("%s: result %v %q, phase %q, autoPin %q; want transient, phase kept, no autoPin", phase, got.result, got.message, u.st.Phase, u.st.AutoPin)
		}
	}
	f, path, cfg := daemonBox(t, inPhase(autoupdate.PhaseUnpinned, unpinned), "old", `{}`)
	f.errs[pinOld] = errSnapctl
	reconciled := false
	err := daemonSequence(daemonDeps{
		acquire:    func() (func(), error) { return func() {}, nil },
		loadConfig: func() (config.Config, error) { return cfg, nil },
		prepare: func(c config.Config) (config.Config, bool, error) {
			return daemonRecover(docker.NewWithRunner(f), c, fakeSnapctl{f}, path, &bytes.Buffer{})
		},
		reconcile: func(config.Config, bool, bool) error { reconciled = true; return nil },
		follow:    func() error { return nil },
	})
	if err == nil || reconciled {
		t.Errorf("daemon: err %v, reconciled %v; want an error and no reconcile", err, reconciled)
	}
	if st, _ := autoupdate.Load(path); st.Phase != autoupdate.PhaseUnpinned {
		t.Errorf("daemon: phase %q, want unpinned", st.Phase)
	}
}

// W-18 review 4a (controller ruling Q1 D): the held-back daemon keeps
// waiting while the state file cannot be read; only a readable phase other
// than rolling-back ends the wait. An unreadable state read as idle would
// restart the daemon into a reconcile that creates HA.
func TestWaitForRollbackWaitsOnAnUnreadableState(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	polls := 0
	err := waitForRollback(path, func() {
		polls++
		switch polls {
		case 1, 3:
			if err := os.WriteFile(path, []byte("{\"phase\": \"rolling-b"), 0o644); err != nil {
				t.Fatal(err)
			}
		case 2:
			if err := autoupdate.Save(path, inPhase(autoupdate.PhaseRollingBack, recRun)); err != nil {
				t.Fatal(err)
			}
		case 4:
			if err := autoupdate.Save(path, autoupdate.State{}); err != nil {
				t.Fatal(err)
			}
		case 10:
			t.Fatal("still waiting after a readable idle state")
		}
	})
	if err != nil || polls != 4 {
		t.Errorf("returned %v after %d polls, want nil after 4 (corrupt, rolling-back, corrupt, idle)", err, polls)
	}
}
