package autoupdate

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

// T14 (D20): a missing file is the zero state (phase idle).
func TestLoadMissingIsZero(t *testing.T) {
	st, err := Load(filepath.Join(t.TempDir(), "auto-update", "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(st, State{}) || !st.Idle() {
		t.Errorf("Load(missing) = %+v, want the zero, idle state", st)
	}
}

// T14 (D20): every field survives a round trip, and the write goes through a
// temp file that is renamed (no temp file is left behind).
func TestSaveLoadRoundTrip(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "auto-update")
	path := filepath.Join(dir, "state.json")
	at := time.Date(2026, 12, 15, 3, 4, 5, 0, time.UTC)
	want := State{
		LastRun:    &LastRun{At: at, Result: ResultRolledBack, Message: "rolled back"},
		WindowDone: &at,
		Phase:      PhaseRollbackChecking,
		Run:        &RunRecord{Old: "sha256:old", Candidate: "sha256:new", Snapshot: "auto-update-20261215-030405", Unpinned: true},
		AutoPin:    "sha256:old",
		Bad:        &BadDigest{Digest: "sha256:new", At: at},
		Previous:   "sha256:prev",
		Suspended:  true,
	}
	if err := Save(path, want); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(path); err != nil || fi.Mode().Perm() != 0o644 {
		t.Errorf("state file mode %v (%v), want 0644 so status reads it without sudo", fi.Mode().Perm(), err)
	}
	got, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("round trip:\n got %+v\nwant %+v", got, want)
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 || entries[0].Name() != "state.json" {
		t.Errorf("dir holds %v, want only state.json (temp renamed away)", entries)
	}
}

func TestLoadCorruptIsAnError(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	if err := os.WriteFile(path, []byte("{"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path); err == nil {
		t.Error("Load(corrupt) returned no error")
	}
}
