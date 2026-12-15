package main

import (
	"bytes"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/giaever-online-iot/home-assistant/internal/autoupdate"
	"github.com/giaever-online-iot/home-assistant/internal/backup"
	"github.com/giaever-online-iot/home-assistant/internal/docker"
)

const (
	keyPullStable = "pull " + haRegistry + ":stable"
	keyStopHA     = "stop -t 120 homeassistant"
	keyImagesHA   = "images --digests --no-trunc --format {{.ID}} {{.Digest}} " + haRegistry
	snapName      = "auto-update-20261215-031500"
)

var auNow = time.Date(2026, 12, 15, 3, 15, 0, 0, time.UTC)

// fakeSnapctl records snapctl set/unset as "<snapctl …>" markers in the
// docker fake's call list, so tests can order them against docker calls.
// A marker in the fake's errs fails that call (off by default).
type fakeSnapctl struct{ f *fakeRunner }

func (s fakeSnapctl) Set(k, v string) error {
	m := "<snapctl set " + k + "=" + v + ">"
	s.f.calls = append(s.f.calls, m)
	return s.f.errs[m]
}
func (s fakeSnapctl) Unset(k string) error {
	m := "<snapctl unset " + k + ">"
	s.f.calls = append(s.f.calls, m)
	return s.f.errs[m]
}

// auBox is a host with HA running image sha256:old while
// registry:stable now points at newDigest. Creating HA from a reference
// makes the container report that reference's digest and the run's spec
// hash; rm makes it absent.
func auBox(newDigest string) *fakeRunner {
	f := &fakeRunner{
		outputs: map[string]string{
			keyExistsHA:                            "homeassistant",
			keyHashHA:                              "stale",
			keyHAImageID:                           "sha256:img-old",
			keyRepoDigests("sha256:img-old"):       haRegistry + "@sha256:old",
			keyRepoDigests("sha256:img-cand"):      haRegistry + "@" + newDigest,
			keyRepoDigests(haRegistry + ":stable"): haRegistry + "@" + newDigest,
			keyImagesHA:                            "sha256:img-old sha256:old\nsha256:img-cand " + newDigest + "\nsha256:img-ancient sha256:ancient",
		},
		errs:   map[string]error{},
		checks: map[string]bool{},
	}
	f.hook = func(f *fakeRunner, call string) {
		switch {
		case call == keyRemoveHA:
			f.outputs[keyExistsHA] = ""
			f.errs[keyHAImageID] = errors.New("No such object: homeassistant")
		case strings.HasPrefix(call, prefixRunHA):
			f.outputs[keyExistsHA] = "homeassistant"
			delete(f.errs, keyHAImageID)
			if _, rest, ok := strings.Cut(call, "spec-hash="); ok {
				f.outputs[keyHashHA], _, _ = strings.Cut(rest, " ")
			}
			if strings.HasSuffix(call, ":stable") {
				f.outputs[keyHAImageID] = "sha256:img-cand"
			} else {
				f.outputs[keyHAImageID] = "sha256:img-old"
			}
		}
	}
	return f
}

// newTestUpdater wires an updater to the fake; precheck and the health
// checks leave markers in the call list and answer from healthy.
func newTestUpdater(t *testing.T, f *fakeRunner, cfgJSON string, st autoupdate.State, healthy map[healthPurpose]bool) (*updater, *bytes.Buffer) {
	t.Helper()
	var out bytes.Buffer
	u := &updater{
		cli: docker.NewWithRunner(f), cfg: mustParse(t, cfgJSON), st: st,
		statePath: filepath.Join(t.TempDir(), "state.json"),
		snapctl:   fakeSnapctl{f}, out: &out, now: func() time.Time { return auNow },
		precheck: func() bool { f.calls = append(f.calls, "<precheck>"); return true },
		health: func(p healthPurpose) autoupdate.Report {
			name := map[healthPurpose]string{healthUpdate: "update", healthRollback: "rollback"}[p]
			f.calls = append(f.calls, "<health "+name+">")
			if healthy[p] {
				return autoupdate.Report{Healthy: true, Records: 7, Took: 42 * time.Second}
			}
			return autoupdate.Report{Reason: "no 200 from /manifest.json within 15m0s of the start"}
		},
	}
	return u, &out
}

var allHealthy = map[healthPurpose]bool{healthUpdate: true, healthRollback: true}

// lastIndexOfCall is the last call starting with prefix, or -1.
func lastIndexOfCall(calls []string, prefix string) int {
	for i := len(calls) - 1; i >= 0; i-- {
		if strings.HasPrefix(calls[i], prefix) {
			return i
		}
	}
	return -1
}

// inOrder fails the test unless each prefix first appears after the one
// before it.
func inOrder(t *testing.T, calls []string, prefixes ...string) {
	t.Helper()
	last := -1
	for _, p := range prefixes {
		i := indexOfCall(calls[last+1:], p)
		if i < 0 {
			t.Fatalf("%q missing after call %d; calls:\n%s", p, last, strings.Join(calls, "\n"))
		}
		last += 1 + i
	}
}

const withAddon = `{"addons":{"nodered":{"image":"nodered/node-red:4","ports":{"ui":1880}}}}`

// T6 (D12, D16): pull → pre-check → stop -t 120 → snapshot of the old
// digest → rm → run from registry:stable, no pull after the stop, health;
// no add-on is touched.
func TestUpdateOrder(t *testing.T) {
	f := auBox("sha256:new")
	u, _ := newTestUpdater(t, f, withAddon, autoupdate.State{}, allHealthy)
	got := u.check()
	if got.result != autoupdate.ResultUpdated {
		t.Fatalf("result %v %q, want updated; calls:\n%s", got.result, got.message, strings.Join(f.calls, "\n"))
	}
	inOrder(t, f.calls, keyPullStable, "<precheck>", keyStopHA, prefixSnap, keyRemoveHA, prefixRunHA, "<health update>")
	if !strings.Contains(f.calls[indexOfCall(f.calls, prefixSnap)], `"sha256:old"`) {
		t.Errorf("the snapshot does not record the old digest")
	}
	if run := f.calls[indexOfCall(f.calls, prefixRunHA)]; !strings.HasSuffix(run, haRegistry+":stable") {
		t.Errorf("HA created from %q, want registry:stable", run)
	}
	stop := indexOfCall(f.calls, keyStopHA)
	if i := indexOfCall(f.calls[stop:], "pull "); i >= 0 {
		t.Errorf("a pull after the stop: %q", f.calls[stop+i])
	}
	for _, c := range f.calls {
		if strings.Contains(c, "ha-addon") || strings.Contains(c, "nodered") {
			t.Errorf("an add-on call: %q (D16)", c)
		}
	}
	if u.st.Previous != "sha256:old" || !u.st.Idle() || u.st.AutoPin != "" {
		t.Errorf("state %+v, want previous sha256:old, idle, no pin", u.st)
	}
}

// T6a (D14): with our auto pin, image.digest is unset after the snapshot
// and HA is created from registry:channel, not registry@pin.
func TestUpdateUnpinsOurPin(t *testing.T) {
	f := auBox("sha256:newer")
	st := autoupdate.State{AutoPin: "sha256:old", Bad: &autoupdate.BadDigest{Digest: "sha256:bad", At: auNow}}
	u, _ := newTestUpdater(t, f, `{"image":{"digest":"sha256:old"}}`, st, allHealthy)
	if got := u.check(); got.result != autoupdate.ResultUpdated {
		t.Fatalf("result %v %q, want updated", got.result, got.message)
	}
	inOrder(t, f.calls, keyPullStable, prefixSnap, "<snapctl unset image.digest>", keyRemoveHA, prefixRunHA)
	if run := f.calls[indexOfCall(f.calls, prefixRunHA)]; !strings.HasSuffix(run, haRegistry+":stable") {
		t.Errorf("HA created from %q, want registry:stable (M17)", run)
	}
}

// T7 (D12, D25): a failed snapshot starts HA again, deletes the partials,
// never removes HA, and is transient.
func TestUpdateSnapshotFailure(t *testing.T) {
	f := auBox("sha256:new")
	f.streamErrs = map[string]error{prefixSnap: errors.New("no space left on device")}
	u, _ := newTestUpdater(t, f, `{}`, autoupdate.State{}, allHealthy)
	got := u.check()
	if got.result != autoupdate.ResultTransient {
		t.Fatalf("result %v, want transient", got.result)
	}
	inOrder(t, f.calls, keyStopHA, prefixSnap, strings.Join(backup.RemovePartialArgs(haRegistry+":stable", snapName), " "), keyStartHA)
	if f.count(keyRemoveHA) != 0 {
		t.Errorf("HA was removed after a failed snapshot")
	}
	if !u.st.Idle() {
		t.Errorf("phase %q, want idle", u.st.Phase)
	}
}

// T7a (D12): a recreate failure before the rm starts HA and re-pins; one
// after the rm, or a wrong digest after the recreate, rolls back.
func TestUpdateRecreateFailures(t *testing.T) {
	pinned := autoupdate.State{AutoPin: "sha256:old"}
	t.Run("before rm", func(t *testing.T) {
		f := auBox("sha256:new")
		f.errs[keyHashHA] = errors.New("inspect failed")
		u, _ := newTestUpdater(t, f, `{"image":{"digest":"sha256:old"}}`, pinned, allHealthy)
		if got := u.check(); got.result != autoupdate.ResultTransient {
			t.Fatalf("result %v %q, want transient", got.result, got.message)
		}
		inOrder(t, f.calls, "<snapctl unset image.digest>", keyStartHA, "<snapctl set image.digest=sha256:old>")
		if f.count(keyRemoveHA) != 0 || u.cfg.ImageDigest != "sha256:old" {
			t.Errorf("rm calls %d, cfg digest %q; want no rm and the pin back", f.count(keyRemoveHA), u.cfg.ImageDigest)
		}
	})
	t.Run("run fails after rm", func(t *testing.T) {
		f := auBox("sha256:new")
		f.failOnce = map[string]error{prefixRunHA: errors.New("port in use")}
		u, _ := newTestUpdater(t, f, `{}`, autoupdate.State{}, allHealthy)
		if got := u.check(); got.result != autoupdate.ResultRolledBack {
			t.Fatalf("result %v %q, want rolled back", got.result, got.message)
		}
	})
	t.Run("wrong digest after recreate", func(t *testing.T) {
		f := auBox("sha256:new")
		f.outputs[keyRepoDigests("sha256:img-cand")] = haRegistry + "@sha256:other"
		u, _ := newTestUpdater(t, f, `{}`, autoupdate.State{}, allHealthy)
		if got := u.check(); got.result != autoupdate.ResultRolledBack {
			t.Fatalf("result %v %q, want rolled back", got.result, got.message)
		}
		if n := strings.Count(strings.Join(f.calls, "\n"), "<health update>"); n != 0 {
			t.Errorf("the wrong image was health-checked")
		}
	})
}

// T8 (D14, D26): unhealthy → pin before rm, restore this run's snapshot
// (not the newest), create from registry@old with no pull; bad recorded.
func TestUnhealthyRollsBack(t *testing.T) {
	f := auBox("sha256:new")
	f.outputs[strings.Join(backup.ListArgs(haRegistry+"@sha256:old"), " ")] = snapName + ".tar.gz\nmanual-20261215-040000.tar.gz\n"
	u, _ := newTestUpdater(t, f, `{}`, autoupdate.State{}, map[healthPurpose]bool{healthRollback: true})
	got := u.check()
	if got.result != autoupdate.ResultRolledBack {
		t.Fatalf("result %v %q, want rolled back", got.result, got.message)
	}
	pin := indexOfCall(f.calls, "<snapctl set image.digest=sha256:old>")
	rm := lastIndexOfCall(f.calls, keyRemoveHA)
	if pin < 0 || pin > rm {
		t.Errorf("pin at %d, last rm at %d: the pin must come first (M16)", pin, rm)
	}
	restore := strings.Join(backup.RestoreArgs("homeassistant-config", haRegistry+"@sha256:old", snapName), " ")
	inOrder(t, f.calls, "<health update>", "<snapctl set image.digest=sha256:old>", restore, prefixRunHA, "<health rollback>")
	if run := f.calls[lastIndexOfCall(f.calls, prefixRunHA)]; !strings.HasSuffix(run, haRegistry+"@sha256:old") {
		t.Errorf("rollback created HA from %q, want registry@sha256:old", run)
	}
	stop := indexOfCall(f.calls, keyStopHA)
	if i := indexOfCall(f.calls[stop:], "pull "); i >= 0 {
		t.Errorf("a pull during the rollback: %q", f.calls[stop+i])
	}
	if u.st.AutoPin != "sha256:old" || u.st.Bad == nil || u.st.Bad.Digest != "sha256:new" || !u.st.Idle() {
		t.Errorf("state %+v, want autoPin old, bad new, idle", u.st)
	}
}

// phaseAtLine records the saved phase when a progress line containing
// marker is written.
type phaseAtLine struct {
	marker, path string
	seen         autoupdate.Phase
	hit          bool
}

func (w *phaseAtLine) Write(p []byte) (int, error) {
	if !w.hit && bytes.Contains(p, []byte(w.marker)) {
		st, _ := autoupdate.Load(w.path)
		w.seen, w.hit = st.Phase, true
	}
	return len(p), nil
}

// D13, device step S24: "rolling back to" is printed only once phase
// rolling-back is saved, so stopping the run on that line leaves a state
// recovery rolls back from.
func TestRollbackLineFollowsTheSavedPhase(t *testing.T) {
	f := auBox("sha256:new")
	u, _ := newTestUpdater(t, f, `{}`, autoupdate.State{}, map[healthPurpose]bool{healthRollback: true})
	w := &phaseAtLine{marker: "rolling back to", path: u.statePath}
	u.out = w
	u.check()
	if !w.hit || w.seen != autoupdate.PhaseRollingBack {
		t.Errorf("at the \"rolling back to\" line the saved phase is %q (printed %v), want rolling-back", w.seen, w.hit)
	}
}

// T9 (D15): an unhealthy rollback suspends, with no docker call after it.
func TestUnhealthyRollbackSuspends(t *testing.T) {
	f := auBox("sha256:new")
	u, _ := newTestUpdater(t, f, `{}`, autoupdate.State{}, nil)
	got := u.check()
	if got.result != autoupdate.ResultSuspended || !u.st.Suspended {
		t.Fatalf("result %v, suspended %v; want suspended", got.result, u.st.Suspended)
	}
	if last := f.calls[len(f.calls)-1]; last != "<health rollback>" {
		t.Errorf("calls after the failed rollback check, last %q", last)
	}
}

// T11 (D19, M24): image cleanup after every run that pulled, never after a
// stage-1 skip; snapshot retention after a successful update only.
func TestCleanupCallSites(t *testing.T) {
	cases := []struct {
		name      string
		candidate string
		cfg       string
		st        autoupdate.State
		precheck  bool
		healthy   map[healthPurpose]bool
		result    autoupdate.Result
		cleanup   bool
	}{
		{"up to date", "sha256:old", `{}`, autoupdate.State{}, true, allHealthy, autoupdate.ResultUpToDate, true},
		{"bad candidate", "sha256:new", `{}`, autoupdate.State{Bad: &autoupdate.BadDigest{Digest: "sha256:new"}}, true, allHealthy, autoupdate.ResultSkipped, true},
		{"pre-check fails", "sha256:new", `{}`, autoupdate.State{}, false, allHealthy, autoupdate.ResultSkipped, true},
		{"updated", "sha256:new", `{}`, autoupdate.State{}, true, allHealthy, autoupdate.ResultUpdated, true},
		{"rolled back", "sha256:new", `{}`, autoupdate.State{}, true, map[healthPurpose]bool{healthRollback: true}, autoupdate.ResultRolledBack, true},
		{"user pin (stage 1)", "sha256:new", `{"image":{"digest":"sha256:user"}}`, autoupdate.State{}, true, allHealthy, autoupdate.ResultSkipped, false},
	}
	for _, tc := range cases {
		f := auBox(tc.candidate)
		u, _ := newTestUpdater(t, f, tc.cfg, tc.st, tc.healthy)
		pre := tc.precheck
		u.precheck = func() bool { return pre }
		got := u.check()
		if got.result != tc.result {
			t.Errorf("%s: result %v %q, want %v", tc.name, got.result, got.message, tc.result)
			continue
		}
		listed := f.count(keyImagesHA) > 0
		if listed != tc.cleanup {
			t.Errorf("%s: image cleanup ran = %v, want %v", tc.name, listed, tc.cleanup)
		}
		if tc.cleanup && f.count("image rm sha256:img-ancient") != 1 {
			t.Errorf("%s: the image outside {running, candidate, previous} was not removed", tc.name)
		}
		if f.count("image rm sha256:img-old") != 0 && tc.result != autoupdate.ResultUpdated {
			t.Errorf("%s: removed the running image", tc.name)
		}
		if !tc.cleanup && f.count("pull ") != 0 {
			t.Errorf("%s: pulled after a stage-1 skip", tc.name)
		}
	}
}

// T11 (D18): after a successful update, auto-update-* beyond keep are
// deleted; manual-*, pre-update-* and partials stay.
func TestUpdatePrunesSnapshots(t *testing.T) {
	f := auBox("sha256:new")
	f.outputs[strings.Join(backup.ListArgs(haRegistry+":stable"), " ")] = strings.Join([]string{
		"auto-update-20261201-030000.tar.gz", "auto-update-20261201-030000.image",
		"auto-update-20261205-030000.tar.gz", "auto-update-20261205-030000.image",
		"auto-update-20261210-030000.tar.gz", "auto-update-20261210-030000.image",
		snapName + ".tar.gz", snapName + ".image",
		"manual-20261101-120000.tar.gz", "pre-update-20261102-120000.tar.gz",
	}, "\n")
	u, _ := newTestUpdater(t, f, `{}`, autoupdate.State{}, allHealthy)
	if got := u.check(); got.result != autoupdate.ResultUpdated {
		t.Fatalf("result %v", got.result)
	}
	want := strings.Join(backup.DeleteArgs(haRegistry+":stable", []string{"auto-update-20261201-030000.tar.gz", "auto-update-20261201-030000.image"}), " ")
	if f.count(want) != 1 {
		t.Errorf("want exactly the oldest auto-update snapshot deleted; calls:\n%s", strings.Join(f.calls, "\n"))
	}
}

// T16 (D7): --assume-running changes only decide's running digest: the
// snapshot and the rollback pin use the real one.
func TestAssumeRunning(t *testing.T) {
	f := auBox("sha256:old") // stable == running: up to date without the flag
	u, _ := newTestUpdater(t, f, `{}`, autoupdate.State{}, map[healthPurpose]bool{healthRollback: true})
	u.opts = runOpts{AssumeRunning: "sha256:0000000000000000000000000000000000000000000000000000000000000000"}
	got := u.check()
	if got.result != autoupdate.ResultRolledBack {
		t.Fatalf("result %v %q, want the update path (rolled back here)", got.result, got.message)
	}
	if !strings.Contains(f.calls[indexOfCall(f.calls, prefixSnap)], `"sha256:old"`) || u.st.AutoPin != "sha256:old" {
		t.Errorf("snapshot/pin must use the real running digest sha256:old; autoPin %q", u.st.AutoPin)
	}
}

// T16 (D7): --simulate-unhealthy fails only the post-update check: the
// pre-check runs, and the rollback is checked for real.
func TestSimulateUnhealthy(t *testing.T) {
	f := auBox("sha256:new")
	u, _ := newTestUpdater(t, f, `{}`, autoupdate.State{}, allHealthy)
	u.opts = runOpts{SimulateUnhealthy: true}
	got := u.check()
	if got.result != autoupdate.ResultRolledBack {
		t.Fatalf("result %v %q, want rolled back", got.result, got.message)
	}
	if f.count("<precheck>") != 1 || f.count("<health update>") != 0 || f.count("<health rollback>") != 1 {
		t.Errorf("precheck %d, update check %d, rollback check %d; want 1, 0 (simulated), 1",
			f.count("<precheck>"), f.count("<health update>"), f.count("<health rollback>"))
	}
}

// Controller ruling Q1 A (D12, D13): an error reading the new container's
// digest is not "a different digest": no rollback, no bad, phase recreating
// stays saved for recovery, which checks the real container; transient.
func TestUpdateDigestInspectErrorIsTransient(t *testing.T) {
	f := auBox("sha256:new")
	swap := f.hook
	f.hook = func(f *fakeRunner, call string) {
		swap(f, call)
		if strings.HasPrefix(call, prefixRunHA) {
			f.errs[keyHAImageID] = errors.New("Cannot connect to the Docker daemon")
		}
	}
	u, _ := newTestUpdater(t, f, `{}`, autoupdate.State{}, allHealthy)
	got := u.check()
	if got.result != autoupdate.ResultTransient || !strings.Contains(got.message, "cannot read the new container's digest") {
		t.Fatalf("result %v %q, want transient \"cannot read the new container's digest\"", got.result, got.message)
	}
	run := indexOfCall(f.calls, prefixRunHA)
	for _, c := range []string{keyRemoveHA, "<snapctl set", "run --rm", "<health"} {
		if i := indexOfCall(f.calls[run:], c); i >= 0 {
			t.Errorf("%q after the recreate; calls:\n%s", c, strings.Join(f.calls, "\n"))
		}
	}
	saved, _ := autoupdate.Load(u.statePath)
	if u.st.Phase != autoupdate.PhaseRecreating || saved.Phase != autoupdate.PhaseRecreating || u.st.Bad != nil || saved.Run == nil {
		t.Errorf("state %+v, saved %+v; want phase recreating with the run, no bad", u.st, saved)
	}
}

const pinOld = "<snapctl set image.digest=sha256:old>"

var errSnapctl = errors.New("snapctl: cannot communicate with server: connection refused")

// Controller ruling Q1 B (D14): a pin that could not be set is never
// "pinned". The rollback stops before the rm, restores nothing, keeps
// phase rolling-back (recovery retries) and never claims "held at".
func TestRollbackPinFailureStopsBeforeTheRemove(t *testing.T) {
	f := auBox("sha256:new")
	f.errs[pinOld] = errSnapctl
	u, _ := newTestUpdater(t, f, `{}`, autoupdate.State{}, map[healthPurpose]bool{healthRollback: true})
	got := u.check()
	if got.result != autoupdate.ResultTransient || strings.Contains(got.message, "held at") {
		t.Fatalf("result %v %q, want transient", got.result, got.message)
	}
	pin := indexOfCall(f.calls, pinOld)
	if pin < 0 {
		t.Fatalf("no pin attempt; calls:\n%s", strings.Join(f.calls, "\n"))
	}
	for _, c := range []string{keyRemoveHA, "run --rm", prefixRunHA, "<health rollback>"} {
		if i := indexOfCall(f.calls[pin:], c); i >= 0 {
			t.Errorf("%q after the failed pin; calls:\n%s", c, strings.Join(f.calls, "\n"))
		}
	}
	saved, _ := autoupdate.Load(u.statePath)
	if u.st.Phase != autoupdate.PhaseRollingBack || saved.Phase != autoupdate.PhaseRollingBack {
		t.Errorf("phase %q (saved %q), want rolling-back", u.st.Phase, saved.Phase)
	}
	if u.st.AutoPin != "" || u.cfg.ImageDigest != "" {
		t.Errorf("autoPin %q, cfg digest %q: recorded as pinned", u.st.AutoPin, u.cfg.ImageDigest)
	}
}

// Controller ruling Q1 B (D12, D14): an abort whose re-pin fails starts HA
// again but leaves phase unpinned, so recovery re-pins; never idle on an
// unpinned box.
func TestAbortPinFailureLeavesPhaseUnpinned(t *testing.T) {
	f := auBox("sha256:new")
	f.errs[keyHashHA] = errors.New("inspect failed") // the recreate fails before the rm
	f.errs[pinOld] = errSnapctl
	u, _ := newTestUpdater(t, f, `{"image":{"digest":"sha256:old"}}`, autoupdate.State{AutoPin: "sha256:old"}, allHealthy)
	got := u.check()
	if got.result != autoupdate.ResultTransient || !strings.Contains(got.message, "image.digest could not be set back to sha256:old") {
		t.Fatalf("result %v %q, want transient naming the failed pin", got.result, got.message)
	}
	inOrder(t, f.calls, "<snapctl unset image.digest>", keyStartHA, pinOld)
	saved, _ := autoupdate.Load(u.statePath)
	if u.st.Phase != autoupdate.PhaseUnpinned || saved.Phase != autoupdate.PhaseUnpinned || saved.Run == nil || !saved.Run.Unpinned {
		t.Errorf("phase %q, saved %+v; want phase unpinned with run.unpinned", u.st.Phase, saved)
	}
}

// Controller ruling Q1 C (D13, D14): when the rollback path cannot tell
// whether HA exists it stops: no rm, no restore of /config under an HA that
// may still run; phase rolling-back stays for recovery; transient.
func TestRollbackExistsErrorStopsBeforeTheRestore(t *testing.T) {
	f := auBox("sha256:new")
	haIs(f, "candidate")
	f.errs[keyExistsHA] = errors.New("Cannot connect to the Docker daemon")
	u, _ := newTestUpdater(t, f, `{}`, inPhase(autoupdate.PhaseChecking, recRun), allHealthy)
	got := u.rollback("unhealthy")
	if got.result != autoupdate.ResultTransient || !strings.Contains(got.message, "checking for Home Assistant") {
		t.Errorf("result %v %q, want transient \"checking for Home Assistant\"", got.result, got.message)
	}
	for _, c := range []string{keyRemoveHA, "run --rm", prefixRunHA, "<health"} {
		if indexOfCall(f.calls, c) >= 0 {
			t.Errorf("unexpected %q; calls:\n%s", c, strings.Join(f.calls, "\n"))
		}
	}
	if saved, _ := autoupdate.Load(u.statePath); saved.Phase != autoupdate.PhaseRollingBack || u.st.Bad != nil {
		t.Errorf("saved phase %q, bad %+v; want rolling-back, no bad", saved.Phase, u.st.Bad)
	}
}

// Task review (D19): without the running digest no removal list is
// computed: an unreadable or missing digest skips the image cleanup with a
// note, so the running image is never a removal candidate.
func TestCleanupSkipsWithoutTheRunningDigest(t *testing.T) {
	for name, breakIt := range map[string]func(f *fakeRunner){
		"inspect error": func(f *fakeRunner) { f.errs[keyHAImageID] = errors.New("Cannot connect to the Docker daemon") },
		"no digest":     func(f *fakeRunner) { f.outputs[keyRepoDigests("sha256:img-old")] = "" },
	} {
		f := auBox("sha256:new")
		breakIt(f)
		u, out := newTestUpdater(t, f, `{}`, autoupdate.State{}, allHealthy)
		u.cleanupImages("sha256:new")
		if n := f.count("image rm "); n != 0 {
			t.Errorf("%s: %d images removed; calls:\n%s", name, n, strings.Join(f.calls, "\n"))
		}
		if !strings.Contains(out.String(), "image cleanup skipped") {
			t.Errorf("%s: no note; output %q", name, out.String())
		}
	}
}

// Task review (D13): each journaled phase is on disk when its step runs:
// stopped at the stop, recreating at HA's run.
func TestPhasesAreOnDiskAtTheirSteps(t *testing.T) {
	f := auBox("sha256:new")
	u, _ := newTestUpdater(t, f, `{}`, autoupdate.State{}, allHealthy)
	seen := map[string]autoupdate.Phase{}
	swap := f.hook
	f.hook = func(f *fakeRunner, call string) {
		for name, prefix := range map[string]string{"stop": keyStopHA, "run": prefixRunHA} {
			if _, done := seen[name]; !done && strings.HasPrefix(call, prefix) {
				st, _ := autoupdate.Load(u.statePath)
				seen[name] = st.Phase
			}
		}
		swap(f, call)
	}
	if got := u.check(); got.result != autoupdate.ResultUpdated {
		t.Fatalf("result %v %q", got.result, got.message)
	}
	if seen["stop"] != autoupdate.PhaseStopped || seen["run"] != autoupdate.PhaseRecreating {
		t.Errorf("on disk at the stop %q, at HA's run %q; want stopped, recreating", seen["stop"], seen["run"])
	}
}

const keyStateHA = "inspect -f {{.State.Running}} {{.State.Restarting}} {{.State.StartedAt}} homeassistant"

type stepClock struct{ now time.Time }

func (c *stepClock) Now() time.Time        { return c.now }
func (c *stepClock) Sleep(d time.Duration) { c.now = c.now.Add(d) }

// useRealHealth runs the real D10 check over the fake docker for purpose
// real (a 200 at once, a fake clock), leaving its "<health …>" marker; the
// other purpose answers as newTestUpdater's does.
func useRealHealth(u *updater, f *fakeRunner, real healthPurpose) {
	fake := u.health
	u.health = func(p healthPurpose) autoupdate.Report {
		if p != real {
			return fake(p)
		}
		f.calls = append(f.calls, map[healthPurpose]string{healthUpdate: "<health update>", healthRollback: "<health rollback>"}[p])
		probe := func(string) (int, error) { return 200, nil }
		return autoupdate.CheckHealth(u.cli, probe, &stepClock{now: auNow}, "homeassistant", autoupdate.DefaultLimits)
	}
}

// dockerBack makes HA's state inspect answer again: running since auNow.
func dockerBack(f *fakeRunner) {
	delete(f.errs, keyStateHA)
	f.outputs[keyStateHA] = "true false " + auNow.Format(time.RFC3339Nano)
}

// noneAfter fails the test for any call starting with one of prefixes
// after the call at index i.
func noneAfter(t *testing.T, calls []string, i int, prefixes ...string) {
	t.Helper()
	if i < 0 {
		t.Fatalf("anchor call missing; calls:\n%s", strings.Join(calls, "\n"))
	}
	for _, p := range prefixes {
		if j := indexOfCall(calls[i+1:], p); j >= 0 {
			t.Errorf("%q after %q; calls:\n%s", calls[i+1+j], calls[i], strings.Join(calls, "\n"))
		}
	}
}

// W-18 review 1 (D10, D13; controller ruling b): a docker error during the
// post-update health check is "cannot tell", not unhealthy: transient, no
// rollback, nothing bad, phase checking kept for the next tick, whose
// recovery checks again.
func TestHealthDockerErrorAfterTheUpdateIsTransient(t *testing.T) {
	for _, path := range []string{"update", "recovery"} {
		t.Run(path, func(t *testing.T) {
			f := auBox("sha256:new")
			st := autoupdate.State{}
			if path == "recovery" {
				haIs(f, "candidate")
				st = inPhase(autoupdate.PhaseChecking, recRun)
			}
			u, _ := newTestUpdater(t, f, `{}`, st, allHealthy)
			if err := autoupdate.Save(u.statePath, st); err != nil { // recovery's phase is on disk
				t.Fatal(err)
			}
			useRealHealth(u, f, healthUpdate)
			f.errs[keyStateHA] = errDockerDown
			var got outcome
			if path == "update" {
				got = u.check()
			} else {
				got = u.recover(actorTick)
			}
			if got.result != autoupdate.ResultTransient || !strings.Contains(got.message, "cannot check Home Assistant's health") || !strings.Contains(got.message, "Cannot connect to the Docker daemon") {
				t.Fatalf("result %v %q, want transient \"cannot check Home Assistant's health (…Cannot connect…)\"", got.result, got.message)
			}
			noneAfter(t, f.calls, indexOfCall(f.calls, "<health update>"),
				keyRemoveHA, "run --rm", prefixRunHA, "<snapctl", "<health rollback>", keyImagesHA, "image rm ")
			saved, _ := autoupdate.Load(u.statePath)
			if u.st.Phase != autoupdate.PhaseChecking || saved.Phase != autoupdate.PhaseChecking || saved.Run == nil ||
				u.st.Bad != nil || saved.Bad != nil || u.st.Suspended || saved.Suspended || u.st.Previous != "" {
				t.Errorf("state %+v, saved %+v; want phase checking with the run, no bad, not suspended", u.st, saved)
			}
			dockerBack(f)
			if again := u.recover(actorTick); again.result != autoupdate.ResultUpdated || u.st.Bad != nil {
				t.Errorf("the next tick's recovery: %v %q, bad %+v; want updated", again.result, again.message, u.st.Bad)
			}
		})
	}
}

// W-18 review 1 (D10, D13, D15; controller ruling b): a docker error
// during the post-rollback check neither records the candidate as bad nor
// suspends: transient, phase rollback-checking kept; the next tick's
// check then records bad as before.
func TestHealthDockerErrorAfterTheRollbackIsTransient(t *testing.T) {
	for _, path := range []string{"update", "recovery"} {
		t.Run(path, func(t *testing.T) {
			f := auBox("sha256:new")
			st := autoupdate.State{}
			if path == "recovery" {
				st = inPhase(autoupdate.PhaseRollbackChecking, recRun)
			}
			u, _ := newTestUpdater(t, f, `{}`, st, nil)              // the candidate is unhealthy
			if err := autoupdate.Save(u.statePath, st); err != nil { // recovery's phase is on disk
				t.Fatal(err)
			}
			useRealHealth(u, f, healthRollback)
			f.errs[keyStateHA] = errDockerDown
			var got outcome
			if path == "update" {
				got = u.check()
			} else {
				got = u.recover(actorTick)
			}
			if got.result != autoupdate.ResultTransient || !strings.Contains(got.message, "cannot check Home Assistant's health") || !strings.Contains(got.message, "Cannot connect to the Docker daemon") {
				t.Fatalf("result %v %q, want transient \"cannot check Home Assistant's health (…Cannot connect…)\"", got.result, got.message)
			}
			noneAfter(t, f.calls, indexOfCall(f.calls, "<health rollback>"),
				keyRemoveHA, "run --rm", prefixRunHA, "<snapctl", keyImagesHA, "image rm ")
			saved, _ := autoupdate.Load(u.statePath)
			if u.st.Phase != autoupdate.PhaseRollbackChecking || saved.Phase != autoupdate.PhaseRollbackChecking || saved.Run == nil ||
				u.st.Bad != nil || saved.Bad != nil || u.st.Suspended || saved.Suspended || u.st.Previous != "" || saved.Previous != "" {
				t.Errorf("state %+v, saved %+v; want phase rollback-checking with the run, no bad, not suspended", u.st, saved)
			}
			dockerBack(f)
			again := u.recover(actorTick)
			if again.result != autoupdate.ResultRolledBack || u.st.Bad == nil || u.st.Bad.Digest != "sha256:new" || u.st.Previous != "sha256:old" || !u.st.Idle() {
				t.Errorf("the next tick's recovery: %v %q, state %+v; want rolled-back, bad sha256:new, previous sha256:old", again.result, again.message, u.st)
			}
		})
	}
}

// W-18 re-review 2 (W-15 D8 row 2): the auto-update recreate hands HA's own
// reconcile action to the panel step, so a freshly created HA with a panel
// change is restarted, never sent an HA API reload that could race its
// setup during the health check.
func TestRecreateHAFreshHAIsNotReloaded(t *testing.T) {
	ha := &fakeHAClient{state: "RUNNING", stateOut: haOK, callOut: haOK}
	useFakeHA(t, ha, true)
	f := syncFake("", "default_config:\n"+includeYAMLLine)
	withManifest(f, manifestJSON("1.4.0"))
	f.errs[keyCatIngres] = errors.New("exit status 1")
	u, _ := newTestUpdater(t, f, modelBNodeRED, autoupdate.State{}, nil)
	if _, err := u.recreateHA(false); err != nil {
		t.Fatal(err)
	}
	if indexOfCall(f.calls, prefixRunHA) < 0 {
		t.Fatalf("HA was not created; calls:\n%s", strings.Join(f.calls, "\n"))
	}
	if n := f.count(keyRestart); n != 1 || ha.states+ha.calls != 0 {
		t.Errorf("restarts %d, HA API requests %d; want one restart and no request", n, ha.states+ha.calls)
	}
}
