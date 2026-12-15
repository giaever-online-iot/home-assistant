package autoupdate

import "testing"

// T10/T10a (D13): one row per table line, branching on the HA container
// that exists (its digest of image.registry), not on the phase alone.
func TestRecoveryStep(t *testing.T) {
	rec := RunRecord{Old: "sha256:old", Candidate: "sha256:new", Snapshot: "auto-update-20261215-030000"}
	same := RunRecord{Old: "sha256:cur", Candidate: "sha256:cur", Snapshot: "auto-update-20261215-030000"} // a rehearsal
	const absent = "<absent>"
	cases := []struct {
		phase     Phase
		container string // a digest, or absent
		rec       RunRecord
		want      Step
	}{
		{PhaseStopped, "sha256:old", rec, StepInterrupted},
		{PhaseSnapshotted, "sha256:old", rec, StepInterrupted},
		{PhaseUnpinned, "sha256:old", rec, StepRepinIdle},
		{PhaseRecreating, "sha256:old", rec, StepRepinIdle},
		{PhaseUnpinned, "sha256:new", rec, StepCheckUpdate},
		{PhaseRecreating, "sha256:new", rec, StepCheckUpdate},
		{PhaseChecking, "sha256:new", rec, StepCheckUpdate},
		// G3: checking with the old container (something else recreated
		// HA) re-pins and goes idle; it never rolls back a healthy old HA.
		{PhaseChecking, "sha256:old", rec, StepRepinIdle},
		{PhaseRecreating, absent, rec, StepRollback},
		{PhaseChecking, absent, rec, StepRollback},
		{PhaseChecking, "sha256:other", rec, StepRollback},
		{PhaseRollingBack, "sha256:old", rec, StepRollback},
		{PhaseRollingBack, absent, rec, StepRollback},
		{PhaseRollbackChecking, "sha256:old", rec, StepCheckRollback},
		// Spec reviewer note 2: HA missing after a rollback → the rollback
		// path recreates it from the local old image.
		{PhaseRollbackChecking, absent, rec, StepRollback},
		{PhaseRollbackChecking, "sha256:new", rec, StepRollback},
		// Spec reviewer note 1: in a rehearsal old == candidate, so the
		// old and candidate rows both match; the one that health-checks wins.
		{PhaseRecreating, "sha256:cur", same, StepCheckUpdate},
		{PhaseUnpinned, "sha256:cur", same, StepCheckUpdate},
		{PhaseRollbackChecking, "sha256:cur", same, StepCheckRollback},
	}
	for _, tc := range cases {
		exists, digest := tc.container != absent, tc.container
		if !exists {
			digest = ""
		}
		if got := RecoveryStep(tc.phase, exists, digest, tc.rec); got != tc.want {
			t.Errorf("%s with HA %s (old %s, candidate %s): %v, want %v", tc.phase, tc.container, tc.rec.Old, tc.rec.Candidate, got, tc.want)
		}
	}
}
