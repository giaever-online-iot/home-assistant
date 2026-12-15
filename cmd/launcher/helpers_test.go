package main

import (
	"bytes"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/giaever-online-iot/home-assistant/internal/autoupdate"
	"github.com/giaever-online-iot/home-assistant/internal/backup"
	"github.com/giaever-online-iot/home-assistant/internal/config"
	"github.com/giaever-online-iot/home-assistant/internal/docker"
)

// W-18 F5: leftover snapshot/restore helpers (their launcher killed: a snap
// refresh, the start timeout, S24's kill) are found by this listing.
const keyHelpers = "ps -a --filter label=io.giaever.home-assistant.helper=config --format {{.Names}}"

// The leftovers are force-removed before the new helper starts, in order,
// and the journal names how many.
func TestSnapshotRemovesLeftoverHelpersFirst(t *testing.T) {
	f := &fakeRunner{outputs: map[string]string{keyHelpers: "sweet_tesla\nbrave_curie"}, errs: map[string]error{}}
	cfg, _ := config.Parse([]byte(`{}`))
	var log bytes.Buffer
	if err := snapshotAsTo(docker.NewWithRunner(f), cfg, "manual-20261215-030000", "sha256:d", &log); err != nil {
		t.Fatal(err)
	}
	inOrder(t, f.calls, keyHelpers, "rm -f -v sweet_tesla", "rm -f -v brave_curie", prefixSnap)
	if !strings.Contains(log.String(), "removed 2 leftover backup helper container(s)") {
		t.Errorf("journal %q names no count", log.String())
	}
}

// A docker error while listing or removing a leftover is "cannot tell":
// no helper starts.
func TestSnapshotHelperCleanupErrorAborts(t *testing.T) {
	for name, f := range map[string]*fakeRunner{
		"list":   {outputs: map[string]string{}, errs: map[string]error{keyHelpers: errors.New("daemon not running")}},
		"remove": {outputs: map[string]string{keyHelpers: "sweet_tesla"}, errs: map[string]error{}, streamErrs: map[string]error{"rm -f -v sweet_tesla": errors.New("busy")}},
		"name":   {outputs: map[string]string{}, errs: map[string]error{keyHelperName: errors.New("daemon not running")}},
	} {
		cfg, _ := config.Parse([]byte(`{}`))
		if err := snapshotAsTo(docker.NewWithRunner(f), cfg, "manual-20261215-030000", "sha256:d", &bytes.Buffer{}); err == nil {
			t.Errorf("%s: snapshotAs returned no error", name)
		}
		if f.count("run ") != 0 {
			t.Errorf("%s: a helper started after a cleanup error; calls %q", name, f.calls)
		}
	}
}

// The auto-update rollback clears leftovers before its restore, in the
// run itself (update → unhealthy → rollback) and in recovery.
func TestRollbackRemovesLeftoverHelpersBeforeRestore(t *testing.T) {
	restore := strings.Join(backup.RestoreArgs("homeassistant-config", haRegistry+"@sha256:old", snapName), " ")
	f := auBox("sha256:new")
	f.outputs[strings.Join(backup.ListArgs(haRegistry+"@sha256:old"), " ")] = snapName + ".tar.gz\n"
	f.outputs[keyHelpers] = "sweet_tesla"
	u, _ := newTestUpdater(t, f, `{}`, autoupdate.State{}, map[healthPurpose]bool{healthRollback: true})
	if got := u.check(); got.result != autoupdate.ResultRolledBack {
		t.Fatalf("result %v %q, want rolled back", got.result, got.message)
	}
	inOrder(t, f.calls, "<health update>", keyHelpers, "rm -f -v sweet_tesla", restore)

	f = auBox("sha256:new")
	f.outputs[keyHelpers] = "sweet_tesla"
	u, _ = newTestUpdater(t, f, `{}`, inPhase(autoupdate.PhaseRollingBack, recRun), allHealthy)
	if got := u.recover(actorTick); got.result != autoupdate.ResultRolledBack {
		t.Fatalf("recovery: result %v %q, want rolled back", got.result, got.message)
	}
	inOrder(t, f.calls, keyHelpers, "rm -f -v sweet_tesla", restore)
}

// A cleanup error in the rollback path is transient: no restore, the phase
// stays rolling-back for the next try, and nothing is marked bad.
func TestRollbackHelperCleanupErrorIsTransient(t *testing.T) {
	t.Run("run", func(t *testing.T) {
		f := auBox("sha256:new")
		hook := f.hook
		f.hook = func(f *fakeRunner, call string) {
			hook(f, call)
			if strings.HasPrefix(call, prefixSnap) { // the snapshot's own cleanup went fine
				f.errs[keyHelpers] = errors.New("daemon not running")
			}
		}
		u, _ := newTestUpdater(t, f, `{}`, autoupdate.State{}, map[healthPurpose]bool{healthRollback: true})
		got := u.check()
		if got.result != autoupdate.ResultTransient || indexOfCall(f.calls, "run --rm -v homeassistant-config:/config ") >= 0 ||
			u.st.Phase != autoupdate.PhaseRollingBack || u.st.Bad != nil {
			t.Errorf("result %v %q, phase %q, bad %+v; want transient, rolling-back, no restore, no bad; calls:\n%s",
				got.result, got.message, u.st.Phase, u.st.Bad, strings.Join(f.calls, "\n"))
		}
	})
	t.Run("recovery", func(t *testing.T) {
		f := auBox("sha256:new")
		f.errs[keyHelpers] = errors.New("daemon not running")
		u, _ := newTestUpdater(t, f, `{}`, inPhase(autoupdate.PhaseRollingBack, recRun), allHealthy)
		got := u.recover(actorTick)
		if got.result != autoupdate.ResultTransient {
			t.Errorf("result %v %q, want transient", got.result, got.message)
		}
		if f.count("run --rm") != 0 || u.st.Phase != autoupdate.PhaseRollingBack || u.st.Bad != nil {
			t.Errorf("phase %q bad %+v; calls:\n%s", u.st.Phase, u.st.Bad, strings.Join(f.calls, "\n"))
		}
	})
}

// Recovery of a run stopped mid-snapshot removes a leftover snapshot helper
// before deleting the partials: else the helper may still rename its
// .partial into a snapshot after the run is forgotten.
func TestInterruptedRecoveryRemovesLeftoverHelpersFirst(t *testing.T) {
	f := auBox("sha256:new")
	f.outputs[keyHelpers] = "sweet_tesla"
	u, _ := newTestUpdater(t, f, `{}`, inPhase(autoupdate.PhaseStopped, recRun), allHealthy)
	if got := u.recover(actorTick); got.result != autoupdate.ResultInterrupted {
		t.Fatalf("result %v %q, want interrupted", got.result, got.message)
	}
	inOrder(t, f.calls, keyHelpers, "rm -f -v sweet_tesla", strings.Join(backup.RemovePartialArgs(haRegistry+":stable", snapName), " "))

	f = auBox("sha256:new")
	f.errs[keyHelpers] = errors.New("daemon not running")
	u, _ = newTestUpdater(t, f, `{}`, inPhase(autoupdate.PhaseStopped, recRun), allHealthy)
	if got := u.recover(actorTick); got.result != autoupdate.ResultTransient || u.st.Phase != autoupdate.PhaseStopped || f.count("run --rm") != 0 {
		t.Errorf("list error: result %v %q, phase %q, want transient and stopped with no helper; calls:\n%s", got.result, got.message, u.st.Phase, strings.Join(f.calls, "\n"))
	}
}

// The manual rollback clears leftovers before removing HA and restoring;
// a cleanup error leaves HA and /config untouched.
func TestManualRollbackRemovesLeftoverHelpersFirst(t *testing.T) {
	setup := func() *fakeRunner {
		f := auBox("sha256:new")
		f.outputs[strings.Join(backup.ListArgs(haRegistry+":stable"), " ")] = "manual-20261215-040000.tar.gz\nmanual-20261215-040000.image"
		f.outputs[strings.Join(backup.ReadMetaArgs(haRegistry+":stable", "manual-20261215-040000"), " ")] = "sha256:old"
		return f
	}
	f := setup()
	f.outputs[keyHelpers] = "sweet_tesla"
	if err := runRollback(docker.NewWithRunner(f), mustParse(t, `{}`), fakeSnapctl{f}, savedState(t, autoupdate.State{})); err != nil {
		t.Fatal(err)
	}
	restore := strings.Join(backup.RestoreArgs("homeassistant-config", haRegistry+":stable", "manual-20261215-040000"), " ")
	inOrder(t, f.calls, keyHelpers, "rm -f -v sweet_tesla", keyRemoveHA, restore)

	f = setup()
	f.errs[keyHelpers] = errors.New("daemon not running")
	if err := runRollback(docker.NewWithRunner(f), mustParse(t, `{}`), fakeSnapctl{f}, savedState(t, autoupdate.State{})); err == nil {
		t.Error("runRollback returned no error")
	}
	if indexOfCall(f.calls, keyRemoveHA) >= 0 || indexOfCall(f.calls, "run --rm -v homeassistant-config:/config ") >= 0 {
		t.Errorf("HA removed or /config restored after a cleanup error; calls:\n%s", strings.Join(f.calls, "\n"))
	}
}

// W-18 F8: the helper's fixed name. A killed launcher's orphaned docker CLI
// may create its helper after the clear; docker then refuses ours by name.
const keyHelperName = "ps -a --filter name=^/home-assistant-config-helper$ --format {{.Names}}"

// The clear removes a helper found by its fixed name (an older one may
// lack the label), once even when the label finds it too.
func TestClearHelpersRemovesByName(t *testing.T) {
	for name, labelled := range map[string]string{"name only": "", "name and label": backup.HelperName} {
		f := &fakeRunner{outputs: map[string]string{keyHelpers: labelled, keyHelperName: backup.HelperName}, errs: map[string]error{}}
		cfg, _ := config.Parse([]byte(`{}`))
		if err := snapshotAsTo(docker.NewWithRunner(f), cfg, "manual-20261215-030000", "sha256:d", &bytes.Buffer{}); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		inOrder(t, f.calls, "rm -f -v "+backup.HelperName, prefixSnap)
		if n := f.count("rm -f -v " + backup.HelperName); n != 1 {
			t.Errorf("%s: helper removed %d times, want 1", name, n)
		}
	}
}

// orphanOn makes a helper of the fixed name appear when a call starting
// with prefix runs, and that call fail as docker's name conflict does.
func orphanOn(f *fakeRunner, prefix string) {
	if f.streamErrs == nil {
		f.streamErrs = map[string]error{}
	}
	f.streamErrs[prefix] = errors.New("exit status 125")
	hook := f.hook
	f.hook = func(f *fakeRunner, call string) {
		if hook != nil {
			hook(f, call)
		}
		if strings.HasPrefix(call, prefix) {
			f.outputs[keyHelperName] = backup.HelperName
		}
	}
}

// A snapshot refused by name is "cannot tell": errHelperBusy, and no
// partials of ours are touched (ours never ran). Any other failure keeps
// D25's partial cleanup.
func TestSnapshotNameConflictIsBusy(t *testing.T) {
	cfg, _ := config.Parse([]byte(`{}`))
	partials := strings.Join(backup.RemovePartialArgs(haRegistry+":stable", "manual-20261215-030000"), " ")
	f := &fakeRunner{outputs: map[string]string{}, errs: map[string]error{}}
	orphanOn(f, prefixSnap)
	err := snapshotAsTo(docker.NewWithRunner(f), cfg, "manual-20261215-030000", "sha256:d", &bytes.Buffer{})
	if !errors.Is(err, errHelperBusy) || f.count(partials) != 0 {
		t.Errorf("err %v, partial removals %d; want errHelperBusy and none", err, f.count(partials))
	}
	f = &fakeRunner{outputs: map[string]string{}, errs: map[string]error{}, streamErrs: map[string]error{prefixSnap: errors.New("disk full")}}
	err = snapshotAsTo(docker.NewWithRunner(f), cfg, "manual-20261215-030000", "sha256:d", &bytes.Buffer{})
	if err == nil || errors.Is(err, errHelperBusy) || f.count(partials) != 1 {
		t.Errorf("plain failure: err %v, partial removals %d; want a non-busy error and one removal", err, f.count(partials))
	}
}

// A restore refused by name in the rollback path is transient: the phase
// stays rolling-back, nothing is marked bad, and the line names the helper.
func TestRollbackRestoreNameConflictIsTransient(t *testing.T) {
	f := auBox("sha256:new")
	orphanOn(f, strings.Join(backup.RestoreArgs("homeassistant-config", haRegistry+"@sha256:old", snapName), " "))
	u, _ := newTestUpdater(t, f, `{}`, inPhase(autoupdate.PhaseRollingBack, recRun), allHealthy)
	got := u.recover(actorTick)
	if got.result != autoupdate.ResultTransient || u.st.Phase != autoupdate.PhaseRollingBack || u.st.Bad != nil ||
		!strings.Contains(got.message, "leftover backup helper "+backup.HelperName) {
		t.Errorf("result %v %q, phase %q, bad %+v; want transient naming the helper, rolling-back, no bad", got.result, got.message, u.st.Phase, u.st.Bad)
	}
}

// The manual commands say to run them again.
func TestManualNameConflictSaysRetry(t *testing.T) {
	f := auBox("sha256:new")
	orphanOn(f, prefixSnap)
	if _, err := snapshot(docker.NewWithRunner(f), mustParse(t, `{}`), "manual"); !errors.Is(err, errHelperBusy) || !strings.Contains(fmt.Sprint(err), "run the command again") {
		t.Errorf("backup: %v; want errHelperBusy and «run the command again»", err)
	}
	f = auBox("sha256:new")
	f.outputs[strings.Join(backup.ListArgs(haRegistry+":stable"), " ")] = "manual-20261215-040000.tar.gz\nmanual-20261215-040000.image"
	f.outputs[strings.Join(backup.ReadMetaArgs(haRegistry+":stable", "manual-20261215-040000"), " ")] = "sha256:old"
	orphanOn(f, strings.Join(backup.RestoreArgs("homeassistant-config", haRegistry+":stable", "manual-20261215-040000"), " "))
	err := runRollback(docker.NewWithRunner(f), mustParse(t, `{}`), fakeSnapctl{f}, savedState(t, autoupdate.State{}))
	if !errors.Is(err, errHelperBusy) || !strings.Contains(fmt.Sprint(err), "run the command again") {
		t.Errorf("rollback: %v; want errHelperBusy and «run the command again»", err)
	}
}
