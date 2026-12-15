package main

import (
	"bytes"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/giaever-online-iot/home-assistant/internal/autoupdate"
	"github.com/giaever-online-iot/home-assistant/internal/backup"
	"github.com/giaever-online-iot/home-assistant/internal/docker"
)

func savedState(t *testing.T, st autoupdate.State) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "state.json")
	if err := autoupdate.Save(path, st); err != nil {
		t.Fatal(err)
	}
	return path
}

// T13 (D23, M17): a manual update with our auto pin unsets image.digest,
// clears it in the loaded config (HA is recreated from registry:channel)
// and forgets bad and suspended.
func TestManualUpdateClearsAutoPin(t *testing.T) {
	f := auBox("sha256:new")
	path := savedState(t, autoupdate.State{AutoPin: "sha256:old", Bad: &autoupdate.BadDigest{Digest: "sha256:new"}, Suspended: true})
	if err := runUpdate(docker.NewWithRunner(f), mustParse(t, `{"image":{"digest":"sha256:old"}}`), fakeSnapctl{f}, path); err != nil {
		t.Fatal(err)
	}
	// The pull proves the manual path keeps NoPullIfPresent off (D26, M19b).
	inOrder(t, f.calls, "<snapctl unset image.digest>", prefixSnap, keyPullStable, prefixRunHA)
	if run := f.calls[indexOfCall(f.calls, prefixRunHA)]; !strings.HasSuffix(run, haRegistry+":stable") {
		t.Errorf("HA recreated from %q, want registry:stable", run)
	}
	st, _ := autoupdate.Load(path)
	if st.AutoPin != "" || st.Bad != nil || st.Suspended {
		t.Errorf("state %+v, want autoPin, bad and suspended cleared", st)
	}
}

// T13 (D23): a user pin stays.
func TestManualUpdateKeepsUserPin(t *testing.T) {
	f := auBox("sha256:new")
	path := savedState(t, autoupdate.State{AutoPin: "sha256:old"})
	if err := runUpdate(docker.NewWithRunner(f), mustParse(t, `{"image":{"digest":"sha256:user"}}`), fakeSnapctl{f}, path); err != nil {
		t.Fatal(err)
	}
	if indexOfCall(f.calls, "<snapctl unset") >= 0 {
		t.Error("a user pin was unset")
	}
	if run := f.calls[indexOfCall(f.calls, prefixRunHA)]; !strings.HasSuffix(run, haRegistry+"@sha256:user") {
		t.Errorf("HA recreated from %q, want the user's pin", run)
	}
}

// T13 (D23): a manual rollback's pin is the user's: autoPin and suspended
// are cleared.
func TestManualRollbackClearsAutoPin(t *testing.T) {
	f := auBox("sha256:new")
	f.outputs[strings.Join(backup.ListArgs(haRegistry+":stable"), " ")] = "manual-20261215-040000.tar.gz\nmanual-20261215-040000.image"
	f.outputs[strings.Join(backup.ReadMetaArgs(haRegistry+":stable", "manual-20261215-040000"), " ")] = "sha256:old"
	path := savedState(t, autoupdate.State{AutoPin: "sha256:x", Suspended: true})
	if err := runRollback(docker.NewWithRunner(f), mustParse(t, `{}`), fakeSnapctl{f}, path); err != nil {
		t.Fatal(err)
	}
	if indexOfCall(f.calls, "<snapctl set image.digest=sha256:old>") < 0 {
		t.Errorf("no pin; calls %q", f.calls)
	}
	if st, _ := autoupdate.Load(path); st.AutoPin != "" || st.Suspended {
		t.Errorf("state %+v, want autoPin and suspended cleared", st)
	}
}

// G14 (D23, M28): a manual update or rollback ends an unfinished run.
// Phase rollback-checking with HA on neither the run's old nor its
// candidate digest would otherwise send the daemon's recovery down the
// rollback path, undoing the manual command and restoring the run's
// snapshot over /config.
func TestManualCommandsEndAnUnfinishedRun(t *testing.T) {
	partials := strings.Join(backup.RemovePartialArgs(haRegistry+"@sha256:old", snapName), " ")
	for _, tc := range []struct {
		name string
		run  func(f *fakeRunner, path string) error
	}{
		{"update", func(f *fakeRunner, path string) error {
			return runUpdate(docker.NewWithRunner(f), mustParse(t, `{"image":{"digest":"sha256:old"}}`), fakeSnapctl{f}, path)
		}},
		{"rollback", func(f *fakeRunner, path string) error {
			f.outputs[strings.Join(backup.ListArgs(haRegistry+"@sha256:old"), " ")] = "manual-20261215-040000.tar.gz\nmanual-20261215-040000.image"
			f.outputs[strings.Join(backup.ReadMetaArgs(haRegistry+"@sha256:old", "manual-20261215-040000"), " ")] = "sha256:manual"
			return runRollback(docker.NewWithRunner(f), mustParse(t, `{"image":{"digest":"sha256:old"}}`), fakeSnapctl{f}, path)
		}},
	} {
		f := auBox("sha256:new")
		st := inPhase(autoupdate.PhaseRollbackChecking, recRun)
		st.AutoPin = "sha256:old"
		path := savedState(t, st)
		if err := tc.run(f, path); err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		got, _ := autoupdate.Load(path)
		if !got.Idle() || got.Run != nil {
			t.Errorf("%s: phase %q, run %+v; want idle with no run", tc.name, got.Phase, got.Run)
		}
		// Both remove the partials under the ref the run was taken with
		// (the loaded config's), not the rollback's new pin.
		if indexOfCall(f.calls, partials) < 0 {
			t.Errorf("%s: the run's partial snapshot files were not removed; calls:\n%s", tc.name, strings.Join(f.calls, "\n"))
		}
		// The daemon's next start finds nothing to recover.
		before := len(f.calls)
		if _, noPull, _ := daemonRecover(docker.NewWithRunner(f), mustParse(t, `{}`), fakeSnapctl{f}, path, &bytes.Buffer{}); noPull || len(f.calls) != before {
			t.Errorf("%s: the daemon recovered after the manual command: %q", tc.name, f.calls[before:])
		}
	}
}

// G14 (controller ruling on D23): a manual update or rollback ends the run
// only after its own recreate succeeds. When HA's container is already gone
// and the recreate fails, the recovery record stays for the daemon and the
// tick; the auto pin, bad and suspended are still cleared (D23).
func TestFailedManualUpdateKeepsTheRun(t *testing.T) {
	partials := strings.Join(backup.RemovePartialArgs(haRegistry+"@sha256:old", snapName), " ")
	for _, tc := range []struct {
		name string
		run  func(f *fakeRunner, path string) error
	}{
		{"update", func(f *fakeRunner, path string) error {
			return runUpdate(docker.NewWithRunner(f), mustParse(t, `{"image":{"digest":"sha256:old"}}`), fakeSnapctl{f}, path)
		}},
		{"rollback", func(f *fakeRunner, path string) error {
			f.outputs[strings.Join(backup.ListArgs(haRegistry+"@sha256:old"), " ")] = "manual-20261215-040000.tar.gz\nmanual-20261215-040000.image"
			f.outputs[strings.Join(backup.ReadMetaArgs(haRegistry+"@sha256:old", "manual-20261215-040000"), " ")] = "sha256:manual"
			return runRollback(docker.NewWithRunner(f), mustParse(t, `{"image":{"digest":"sha256:old"}}`), fakeSnapctl{f}, path)
		}},
	} {
		f := auBox("sha256:new")
		f.failOnce = map[string]error{prefixRunHA: errors.New("run failed")}
		st := inPhase(autoupdate.PhaseRollbackChecking, recRun)
		st.AutoPin = "sha256:old"
		st.Bad = &autoupdate.BadDigest{Digest: "sha256:new"}
		st.Suspended = true
		path := savedState(t, st)
		if err := tc.run(f, path); err == nil {
			t.Fatalf("%s: want the recreate's error", tc.name)
		}
		got, _ := autoupdate.Load(path)
		if got.Phase != autoupdate.PhaseRollbackChecking || got.Run == nil || got.Run.Snapshot != snapName {
			t.Errorf("%s: phase %q, run %+v; want the run kept", tc.name, got.Phase, got.Run)
		}
		if got.AutoPin != "" || (got.Bad != nil && tc.name == "update") || got.Suspended {
			t.Errorf("%s: state %+v, want autoPin, bad (update) and suspended cleared", tc.name, got)
		}
		if indexOfCall(f.calls, partials) >= 0 {
			t.Errorf("%s: the run's partial snapshot files were removed", tc.name)
		}
	}
}
