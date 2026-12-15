package autoupdate

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"
)

// Phase is the step an update run has reached (D13); "" is idle.
type Phase string

const (
	PhaseIdle             Phase = ""
	PhaseStopped          Phase = "stopped"
	PhaseSnapshotted      Phase = "snapshotted"
	PhaseUnpinned         Phase = "unpinned"
	PhaseRecreating       Phase = "recreating"
	PhaseChecking         Phase = "checking"
	PhaseRollingBack      Phase = "rolling-back"
	PhaseRollbackChecking Phase = "rollback-checking"
)

// Result is how a run ended (D5: all but ResultTransient complete the night).
type Result string

const (
	ResultUpToDate    Result = "up-to-date"
	ResultSkipped     Result = "skipped"
	ResultUpdated     Result = "updated"
	ResultRolledBack  Result = "rolled-back"
	ResultSuspended   Result = "suspended"
	ResultInterrupted Result = "interrupted"
	ResultTransient   Result = "transient"
)

// Completes reports whether r sets windowDone (D5): a transient failure and
// an interrupted run leave the night open for the next tick.
func (r Result) Completes() bool {
	return r != ResultTransient && r != ResultInterrupted
}

// RunRecord is what an unfinished run needs for recovery (D13).
type RunRecord struct {
	Old       string `json:"old"`       // running digest before the update
	Candidate string `json:"candidate"` // digest of the pulled registry:channel
	Snapshot  string `json:"snapshot"`  // auto-update-<ts>
	Unpinned  bool   `json:"unpinned"`  // we unset our auto pin in this run
}

type LastRun struct {
	At      time.Time `json:"at"`
	Result  Result    `json:"result"`
	Message string    `json:"message"`
}

type BadDigest struct {
	Digest string    `json:"digest"`
	At     time.Time `json:"at"`
}

// State is $SNAP_COMMON/auto-update/state.json (D20).
type State struct {
	LastRun    *LastRun   `json:"lastRun,omitempty"`
	WindowDone *time.Time `json:"windowDone,omitempty"`
	Phase      Phase      `json:"phase,omitempty"`
	Run        *RunRecord `json:"run,omitempty"`
	AutoPin    string     `json:"autoPin,omitempty"`
	Bad        *BadDigest `json:"bad,omitempty"`
	Previous   string     `json:"previous,omitempty"`
	Suspended  bool       `json:"suspended,omitempty"`
}

func (s State) Idle() bool { return s.Phase == PhaseIdle }

// Load reads the state; a missing file is the zero state.
func Load(path string) (State, error) {
	var s State
	raw, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return s, err
	}
	if err := json.Unmarshal(raw, &s); err != nil {
		return State{}, fmt.Errorf("parsing %s: %w", path, err)
	}
	return s, nil
}

// Save writes the state atomically: a temp file in the same directory,
// fsynced, then renamed over the old one.
func Save(path string, s State) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".state-*.json")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name()) // no-op after the rename
	// CreateTemp makes 0600; status is readable without sudo (D20).
	if err := tmp.Chmod(0o644); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(append(raw, '\n')); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return err
	}
	// The rename survives a power cut only once the directory is synced
	// (D20; the cabin Pi loses power).
	d, err := os.Open(filepath.Dir(path))
	if err != nil {
		return err
	}
	if err := d.Sync(); err != nil {
		d.Close()
		return err
	}
	return d.Close()
}
