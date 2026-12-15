package main

import (
	"fmt"
	"io"
	"time"

	"github.com/giaever-online-iot/home-assistant/internal/autoupdate"
	"github.com/giaever-online-iot/home-assistant/internal/backup"
	"github.com/giaever-online-iot/home-assistant/internal/config"
	"github.com/giaever-online-iot/home-assistant/internal/docker"
	"github.com/giaever-online-iot/home-assistant/internal/dockerargs"
)

type actor int

const (
	actorTick   actor = iota // the hourly tick or `auto-update run`: may take its time
	actorDaemon              // the daemon's start: only makes the box safe, never health-checks
)

const interruptedMsg = "an earlier run was interrupted before the update; Home Assistant stays on %s, and the next check in the window tries again"

// startIfStopped starts HA when it exists but is not running, so a
// recovery health check never judges a container nobody started.
func (u *updater) startIfStopped() {
	if running, _ := u.cli.Running(dockerargs.ContainerName); !running {
		_ = u.cli.Start(dockerargs.ContainerName)
	}
}

// recover finishes an unfinished run (D13). The caller holds the lock and
// has re-read the state under it; the phase is not idle. What it does
// depends on the phase and on the HA container that exists now.
func (u *updater) recover(a actor) outcome {
	if u.st.Run == nil {
		u.setPhase(autoupdate.PhaseIdle)
		return outcome{autoupdate.ResultInterrupted, fmt.Sprintf("phase %q had no run record; cleared", u.st.Phase)}
	}
	rec := *u.st.Run
	exists, digest, err := u.haDigest()
	if err != nil { // cannot tell is never absent: nothing is touched (controller ruling Q1 A)
		u.unsafe = err
		return outcome{autoupdate.ResultTransient, fmt.Sprintf("cannot inspect Home Assistant (%v); the interrupted run (phase %s) is left for the next try", err, u.st.Phase)}
	}
	// The killed run's snapshot or restore helper may still run (W-18 F5):
	// it goes before any step, so it can neither write /config beside a
	// new restore nor rename a .partial into a snapshot after the run ends.
	if err := clearHelpers(u.cli, u.out); err != nil {
		u.unsafe = err
		return outcome{autoupdate.ResultTransient, fmt.Sprintf("%v; the interrupted run (phase %s) is left for the next try", err, u.st.Phase)}
	}
	step := autoupdate.RecoveryStep(u.st.Phase, exists, digest, rec)
	u.progress("recovering an interrupted run: phase %s, Home Assistant %s → %s", u.st.Phase, describe(exists, digest), step)
	switch step {
	case autoupdate.StepInterrupted:
		if a == actorDaemon {
			return outcome{} // its reconcile starts the stopped HA; the tick cleans up
		}
		_ = u.cli.Run(backup.RemovePartialArgs(dockerargs.ImageRef(u.cfg), rec.Snapshot))
		if rec.Unpinned {
			if err := u.repin(); err != nil {
				return u.pinFailed(err)
			}
		}
		u.setPhase(autoupdate.PhaseIdle)
		return outcome{autoupdate.ResultInterrupted, fmt.Sprintf(interruptedMsg, rec.Old)}
	case autoupdate.StepRepinIdle:
		if rec.Unpinned {
			// Before any reconcile: the spec hash then matches the old container (R1).
			if err := u.repin(); err != nil {
				return u.pinFailed(err)
			}
		}
		u.setPhase(autoupdate.PhaseIdle)
		return outcome{autoupdate.ResultInterrupted, fmt.Sprintf(interruptedMsg, rec.Old)}
	case autoupdate.StepCheckUpdate:
		if a == actorDaemon {
			return outcome{} // its reconcile starts it if stopped; the tick checks
		}
		u.startIfStopped()
		u.setPhase(autoupdate.PhaseChecking)
		return u.afterUpdateCheck()
	case autoupdate.StepRollback:
		o, ok := u.rollbackPath("recovering an interrupted run")
		if !ok || a == actorDaemon {
			return o
		}
		return u.afterRollbackCheck("recovered after an interruption")
	case autoupdate.StepCheckRollback:
		if a == actorDaemon {
			return outcome{}
		}
		u.startIfStopped()
		return u.afterRollbackCheck("recovered after an interruption")
	}
	return outcome{}
}

// pinFailed keeps the phase: the next tick, or the daemon's next start,
// re-pins. The daemon must not reconcile with an unpinned spec, which would
// pull the floating tag (R1; controller ruling Q1 B).
func (u *updater) pinFailed(err error) outcome {
	u.unsafe = err
	return outcome{autoupdate.ResultTransient, fmt.Sprintf("image.digest could not be set back to %s (%v); the interrupted run (phase %s) is left for the next try",
		u.st.Run.Old, err, u.st.Phase)}
}

func describe(exists bool, digest string) string {
	switch {
	case !exists:
		return "absent"
	case digest == "":
		return "without a digest"
	}
	return "on " + digest
}

// daemonRecover is the daemon's half of D13, run under the lock before its
// start reconcile. It returns the config to reconcile with (possibly just
// re-pinned) and whether HA's spec must skip the pull (D26): every daemon
// reconcile during a non-idle phase does. It never health-checks. A
// non-nil error means the daemon must not reconcile at all.
func daemonRecover(cli *docker.Client, cfg config.Config, sc snapctler, statePath string, out io.Writer) (config.Config, bool, error) {
	if statePath == "" {
		return cfg, false, nil
	}
	st, err := autoupdate.Load(statePath)
	if err != nil {
		fmt.Fprintf(out, "warning: auto-update state: %v\n", err)
		return cfg, false, nil
	}
	if st.Idle() {
		return cfg, false, nil
	}
	u := &updater{
		cli: cli, cfg: cfg, st: st, statePath: statePath, snapctl: sc, out: out, now: time.Now,
		health: func(healthPurpose) autoupdate.Report {
			panic("the daemon never health-checks (D13)")
		},
	}
	o := u.recover(actorDaemon)
	if u.unsafe != nil {
		return cfg, false, fmt.Errorf("auto-update: %s", o.message)
	}
	if f := u.failed; f != nil {
		// The one line for the journal and for status's "last run:".
		why := ""
		if f.removed {
			why = ", so /config may be incomplete"
		}
		msg := fmt.Sprintf("Home Assistant was not started: the rollback to %s failed at %s (%v)%s; the hourly auto-update tick retries the rollback, or run: sudo home-assistant.rollback",
			u.st.Run.Old, f.step, f.err, why)
		u.st.LastRun = &autoupdate.LastRun{At: u.now(), Result: autoupdate.ResultTransient, Message: msg}
		u.save()
		fmt.Fprintln(out, "auto-update: "+msg)
		return u.cfg, true, errHAHeld
	}
	if o.message != "" {
		u.progress("daemon: %s", o.message)
	}
	return u.cfg, true, nil
}
