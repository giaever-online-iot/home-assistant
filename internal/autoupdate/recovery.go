package autoupdate

// Step is what recovery does for an unfinished run (D13). The tick and the
// daemon act on it differently; see cmd/launcher/autoupdate_recover.go.
type Step int

const (
	// StepInterrupted: stopped/snapshotted. Tick: delete the run's
	// .partial files, re-pin if we unpinned, "interrupted before the
	// update", idle. Daemon: reconcile (starts the stopped HA), phase kept.
	StepInterrupted Step = iota + 1
	// StepRepinIdle: the old container was never swapped. Both: re-pin if
	// we unpinned (before any reconcile), idle.
	StepRepinIdle
	// StepCheckUpdate: the candidate runs. Tick: health check → success or
	// rollback. Daemon: reconcile (start it if stopped), phase kept.
	StepCheckUpdate
	// StepRollback: the rollback path (pin, rm, restore, create from the
	// local old image), then phase rollback-checking.
	StepRollback
	// StepCheckRollback: the old image runs after a rollback. Tick: health
	// check → rolled back, or suspend. Daemon: reconcile, phase kept.
	StepCheckRollback
)

func (s Step) String() string {
	return [...]string{"?", "interrupted", "re-pin and idle", "check the update", "rollback", "check the rollback"}[s]
}

// RecoveryStep reads D13's table. exists/digest describe the HA container
// now (digest of image.registry). When old == candidate (a rehearsal) the
// row that health-checks wins (spec reviewer note 1).
func RecoveryStep(phase Phase, exists bool, digest string, rec RunRecord) Step {
	isCand := exists && digest == rec.Candidate
	isOld := exists && digest == rec.Old
	switch phase {
	case PhaseStopped, PhaseSnapshotted:
		return StepInterrupted
	case PhaseUnpinned, PhaseRecreating, PhaseChecking:
		switch {
		case isCand:
			return StepCheckUpdate
		case isOld:
			return StepRepinIdle
		}
		return StepRollback
	case PhaseRollbackChecking:
		if isOld {
			return StepCheckRollback
		}
		return StepRollback
	}
	return StepRollback // PhaseRollingBack, and any phase this build does not know
}
