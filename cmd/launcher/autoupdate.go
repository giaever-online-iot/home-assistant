package main

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/giaever-online-iot/home-assistant/internal/autoupdate"
	"github.com/giaever-online-iot/home-assistant/internal/backup"
	"github.com/giaever-online-iot/home-assistant/internal/config"
	"github.com/giaever-online-iot/home-assistant/internal/docker"
	"github.com/giaever-online-iot/home-assistant/internal/dockerargs"
	"github.com/giaever-online-iot/home-assistant/internal/reconcile"
)

// snapctler sets and unsets image.digest from an app. From an app this
// commits directly, with no configure hook and no daemon restart (V3), so
// the caller also updates its in-memory config.
type snapctler interface {
	Set(key, value string) error
	Unset(key string) error
}

type execSnapctl struct{}

func (execSnapctl) Set(key, value string) error {
	return exec.Command("snapctl", "set", key+"="+value).Run()
}
func (execSnapctl) Unset(key string) error { return exec.Command("snapctl", "unset", key).Run() }

// autoUpdateStatePath is $SNAP_COMMON/auto-update/state.json (D20), or ""
// outside a snap.
func autoUpdateStatePath() string {
	common := os.Getenv("SNAP_COMMON")
	if common == "" {
		return ""
	}
	return filepath.Join(common, "auto-update", "state.json")
}

type healthPurpose int

const (
	healthUpdate   healthPurpose = iota // after the update recreate
	healthRollback                      // after the rollback recreate
)

// runOpts are `auto-update run`'s rehearsal flags (D7).
type runOpts struct {
	AssumeRunning     string // decide sees this running digest
	SimulateUnhealthy bool   // the post-update check (only) reports unhealthy
}

// outcome is how a run ended: one auto-update: line (D21).
type outcome struct {
	result  autoupdate.Result
	message string
}

const (
	stopGraceSeconds = 120
	precheckSkip     = "Home Assistant isn't answering on 127.0.0.1:8123; the update could not be verified, so it was not attempted"
)

// updater is one auto-update run (or recovery) holding the launcher lock.
type updater struct {
	cli       *docker.Client
	cfg       config.Config
	st        autoupdate.State
	statePath string
	snapctl   snapctler
	out       io.Writer
	now       func() time.Time
	precheck  func() bool                           // D11
	health    func(healthPurpose) autoupdate.Report // D10
	opts      runOpts
	// unsafe is set when recovery cannot tell which HA container exists, or
	// could not re-pin: the daemon must not reconcile then (controller
	// ruling Q1 A, B).
	unsafe error
	// failed is set when the rollback path stopped: the daemon then
	// neither creates nor starts HA (controller ruling Q1 D).
	failed *rollbackFailure
}

// newUpdater wires the real probe, clock and snapctl.
func newUpdater(cli *docker.Client, cfg config.Config, st autoupdate.State, opts runOpts, out io.Writer) *updater {
	return &updater{
		cli: cli, cfg: cfg, st: st, statePath: autoUpdateStatePath(),
		snapctl: execSnapctl{}, out: out, now: time.Now, opts: opts,
		precheck: func() bool {
			return autoupdate.PreCheck(autoupdate.HTTPProbe, autoupdate.DefaultLimits.HostPort)
		},
		health: func(healthPurpose) autoupdate.Report {
			return autoupdate.CheckHealth(cli, autoupdate.HTTPProbe, autoupdate.RealClock{}, dockerargs.ContainerName, autoupdate.DefaultLimits)
		},
	}
}

func (u *updater) progress(format string, a ...any) {
	fmt.Fprintf(u.out, "auto-update progress: "+format+"\n", a...)
}

// save journals the state; a failed write is reported and the run goes on
// (only an interruption would need it).
func (u *updater) save() {
	if u.statePath == "" {
		return
	}
	if err := autoupdate.Save(u.statePath, u.st); err != nil {
		u.progress("warning: cannot write %s: %v", u.statePath, err)
	}
}

func (u *updater) setPhase(p autoupdate.Phase) {
	u.st.Phase = p
	if p == autoupdate.PhaseIdle {
		u.st.Run = nil
	}
	u.save()
}

// haDigest reads the HA container that exists now: absent, or its digest of
// image.registry ("" for none). A docker error is returned, never read as
// "absent" or "no digest": cannot tell is not absent (D13; controller
// ruling Q1 A).
func (u *updater) haDigest() (exists bool, digest string, err error) {
	if exists, err = u.cli.Exists(dockerargs.ContainerName); err != nil || !exists {
		return false, "", err
	}
	if digest, err = u.cli.ContainerRepoDigest(dockerargs.ContainerName, u.cfg.ImageRegistry); err != nil {
		return false, "", err
	}
	return true, digest, nil
}

// checkHealth applies --simulate-unhealthy to the post-update check only
// (D7, T16).
func (u *updater) checkHealth(p healthPurpose) autoupdate.Report {
	if p == healthUpdate && u.opts.SimulateUnhealthy {
		return autoupdate.Report{Reason: "simulated by --simulate-unhealthy"}
	}
	return u.health(p)
}

// check is one run from stage-1 decide to the end (D9, D11, D12).
func (u *updater) check() outcome {
	_, running, err := u.haDigest()
	if err != nil {
		return outcome{autoupdate.ResultTransient, fmt.Sprintf("cannot inspect Home Assistant (%v); retrying next tick", err)}
	}
	in := autoupdate.Inputs{
		Suspended: u.st.Suspended, ConfigDigest: u.cfg.ImageDigest,
		AutoPin: u.st.AutoPin, Running: running, Bad: u.st.Bad,
	}
	if running != "" && u.opts.AssumeRunning != "" {
		in.Running = u.opts.AssumeRunning
	}
	if skip, msg := autoupdate.Stage1(in); skip {
		return outcome{autoupdate.ResultSkipped, msg}
	}
	tag := u.cfg.ImageRegistry + ":" + u.cfg.ImageChannel // never ImageRef: works under our pin (D8)
	if err := u.cli.Pull(tag); err != nil {
		return outcome{autoupdate.ResultTransient, fmt.Sprintf("pulling %s failed (%v); retrying next tick", tag, err)}
	}
	candidate, err := u.cli.RepoDigest(tag, u.cfg.ImageRegistry)
	if err != nil || candidate == "" {
		return outcome{autoupdate.ResultTransient, fmt.Sprintf("cannot read the digest of %s (%v); retrying next tick", tag, err)}
	}
	v := autoupdate.Stage2(in, candidate)
	if !v.Update {
		u.cleanupImages(candidate)
		if v.Message == fmt.Sprintf("up to date (%s)", candidate) {
			return outcome{autoupdate.ResultUpToDate, v.Message}
		}
		return outcome{autoupdate.ResultSkipped, v.Message}
	}
	if !u.precheck() {
		u.cleanupImages(candidate)
		return outcome{autoupdate.ResultSkipped, precheckSkip}
	}
	return u.update(running, candidate, v.Unpin)
}

// update is D12 from the stop on. old is the real running digest (never
// --assume-running's): it is what the snapshot records and a rollback pins.
func (u *updater) update(old, candidate string, unpin bool) outcome {
	name := "auto-update-" + u.now().Format("20060102-150405")
	u.st.Run = &autoupdate.RunRecord{Old: old, Candidate: candidate, Snapshot: name}
	u.setPhase(autoupdate.PhaseStopped)
	u.progress("stopping Home Assistant (up to %d s) for a consistent snapshot", stopGraceSeconds)
	if err := u.cli.StopTimeout(dockerargs.ContainerName, stopGraceSeconds); err != nil {
		return u.abort(fmt.Sprintf("stopping Home Assistant failed (%v)", err))
	}
	u.progress("snapshot %s", name)
	if err := snapshotAsTo(u.cli, u.cfg, name, old, u.out); err != nil {
		return u.abort(fmt.Sprintf("%v", err))
	}
	u.setPhase(autoupdate.PhaseSnapshotted)
	if unpin {
		u.st.Run.Unpinned = true
		u.setPhase(autoupdate.PhaseUnpinned)
		if err := u.snapctl.Unset("image.digest"); err != nil {
			u.st.Run.Unpinned = false
			return u.abort(fmt.Sprintf("snapctl unset image.digest failed (%v)", err))
		}
		u.cfg.ImageDigest = "" // so the recreate uses registry:channel (D14)
	}
	u.setPhase(autoupdate.PhaseRecreating)
	u.progress("recreating Home Assistant on %s without a pull", candidate)
	removed, err := u.recreateHA(true)
	if err != nil && !removed {
		return u.abort(fmt.Sprintf("recreating Home Assistant failed before the swap (%v)", err))
	}
	if err != nil {
		return u.rollback(fmt.Sprintf("recreating Home Assistant failed (%v)", err))
	}
	_, got, err := u.haDigest()
	if err != nil { // phase recreating stays: recovery reads the real container
		return outcome{autoupdate.ResultTransient, fmt.Sprintf("cannot read the new container's digest (%v); recovery checks it within the hour", err)}
	}
	if got != candidate {
		return u.rollback(fmt.Sprintf("the new container runs %q, not the candidate %s", got, candidate))
	}
	u.setPhase(autoupdate.PhaseChecking)
	return u.afterUpdateCheck()
}

// afterUpdateCheck health-checks the candidate: success, or rollback. A
// docker error is "cannot tell": phase checking stays saved and the next
// tick's recovery checks again (D10, D13; controller ruling b).
func (u *updater) afterUpdateCheck() outcome {
	u.progress("health check (up to 15 min to the first 200, then a 2 min settle)")
	rep := u.checkHealth(healthUpdate)
	if rep.DockerErr != nil {
		return healthUnknown(rep)
	}
	if !rep.Healthy {
		return u.rollback(rep.Reason)
	}
	rec := *u.st.Run
	u.st.Previous = rec.Old
	u.st.AutoPin = ""
	u.st.Bad = nil
	u.setPhase(autoupdate.PhaseIdle)
	u.pruneSnapshots()
	u.cleanupImages(rec.Candidate)
	return outcome{autoupdate.ResultUpdated, fmt.Sprintf("updated %s → %s; healthy, first 200 after %ds, %d HA log records scanned",
		rec.Old, rec.Candidate, int(rep.Took.Seconds()), rep.Records)}
}

// abort undoes a run that failed before HA was removed: HA is started
// again, our pin restored, the phase idle. Transient: the next tick retries.
func (u *updater) abort(why string) outcome {
	_ = u.cli.Start(dockerargs.ContainerName)
	if u.st.Run != nil && u.st.Run.Unpinned {
		if err := u.repin(); err != nil { // never idle on an unpinned box: recovery re-pins (controller ruling Q1 B)
			u.setPhase(autoupdate.PhaseUnpinned)
			return outcome{autoupdate.ResultTransient, fmt.Sprintf("%s; Home Assistant was started again on the old image; image.digest could not be set back to %s (%v); recovery retries the pin",
				why, u.st.Run.Old, err)}
		}
	}
	u.setPhase(autoupdate.PhaseIdle)
	return outcome{autoupdate.ResultTransient, why + "; Home Assistant was started again on the old image; retrying next tick"}
}

// repin sets image.digest back to the run's old digest, in snapd and in
// the loaded config. When snapctl fails nothing changes: could not pin is
// never pinned (controller ruling Q1 B).
func (u *updater) repin() error {
	old := u.st.Run.Old
	if err := u.snapctl.Set("image.digest", old); err != nil {
		return err
	}
	u.cfg.ImageDigest = old
	u.st.AutoPin = old
	u.save()
	return nil
}

// removeWatch tells a failure before the rm from one after it (D12).
type removeWatch struct {
	reconcile.Docker
	removed bool
}

func (w *removeWatch) Remove(name string) error {
	w.removed = true
	return w.Docker.Remove(name)
}

// recreateHA is the HA half of reconcileSet (D12): the network under model
// B, Reconcile on HA's spec alone (add-ons untouched, D16) with its
// BeforeSwap and NoPullIfPresent (D26), then a warning-only ingress sync.
func (u *updater) recreateHA(force bool) (removed bool, err error) {
	if u.cfg.Network == dockerargs.AddonNetwork {
		if err := u.cli.EnsureNetwork(dockerargs.AddonNetwork); err != nil {
			return false, err
		}
	}
	spec := buildContainerSpecs(u.cfg)[0]
	spec.NoPullIfPresent = true
	spec.BeforeSwap = func() { preSwapIngress(u.cli, u.cfg, u.out) }
	w := &removeWatch{Docker: u.cli}
	act, err := reconcile.Reconcile(w, spec, force)
	if err != nil {
		return w.removed, err
	}
	u.progress("reconcile %s: %s", spec.Name, act)
	// W-15 D8: the panel step learns what this reconcile did to HA.
	if _, err := applyIngress(u.cli, u.cfg, false, haReconcile{Action: act}, u.out); err != nil {
		u.progress("warning: ingress sync: %v", err)
	}
	return w.removed, nil
}

// rollback is D14 from phase rolling-back: the rollback path, then the
// post-rollback health check.
func (u *updater) rollback(reason string) outcome {
	if o, ok := u.rollbackPath(reason); !ok {
		return o
	}
	return u.afterRollbackCheck(reason)
}

// rollbackPath pins first, then removes HA, restores this run's snapshot
// and creates HA from the local old image (D13, D14, D26). It is
// idempotent, so recovery may redo it. ok=false carries the failure.
func (u *updater) rollbackPath(reason string) (outcome, bool) {
	rec := *u.st.Run
	u.setPhase(autoupdate.PhaseRollingBack)
	// After the save: device step S24 stops the run on this line, and
	// recovery must then find phase rolling-back.
	u.progress("rolling back to %s: %s", rec.Old, reason)
	if err := u.repin(); err != nil {
		return u.rollbackFailed("pinning image.digest="+rec.Old, err, false), false
	}
	// One writer on /config (W-18 F5): a killed run's restore may still run.
	if err := clearHelpers(u.cli, u.out); err != nil {
		return u.rollbackFailed("clearing leftover backup helpers", err, false), false
	}
	exists, err := u.cli.Exists(dockerargs.ContainerName)
	if err != nil { // never restore /config under an HA that may still run (controller ruling Q1 C)
		return u.rollbackFailed("checking for Home Assistant", err, false), false
	}
	if exists {
		if err := u.cli.Remove(dockerargs.ContainerName); err != nil {
			return u.rollbackFailed("removing Home Assistant", err, false), false
		}
	}
	oldImage := u.cfg.ImageRegistry + "@" + rec.Old
	if err := runHelper(u.cli, backup.RestoreArgs(dockerargs.ConfigSource(u.cfg), oldImage, rec.Snapshot)); err != nil {
		return u.rollbackFailed("restoring "+rec.Snapshot, err, true), false
	}
	if _, err := u.recreateHA(false); err != nil {
		return u.rollbackFailed("creating Home Assistant from "+oldImage, err, true), false
	}
	u.setPhase(autoupdate.PhaseRollbackChecking)
	return outcome{}, true
}

// rollbackFailed leaves the phase at rolling-back: the daemon or the next
// tick redoes the (idempotent) rollback path (D13). removed: HA was
// already removed, so it is not running until the rollback completes. The
// daemon then holds HA back (controller ruling Q1 D).
func (u *updater) rollbackFailed(step string, err error, removed bool) outcome {
	u.failed = &rollbackFailure{step: step, err: err, removed: removed}
	if removed {
		return outcome{autoupdate.ResultTransient, fmt.Sprintf("rollback: %s failed (%v); Home Assistant is not running until the rollback completes: the next tick retries it, or run: sudo home-assistant.rollback", step, err)}
	}
	return outcome{autoupdate.ResultTransient, fmt.Sprintf("rollback: %s failed (%v); the rollback is retried by the daemon or the next tick", step, err)}
}

// rollbackFailure is where the rollback path stopped.
type rollbackFailure struct {
	step    string
	err     error
	removed bool
}

// healthUnknown is the transient for a health check that docker could not
// finish: no rollback, no bad, no suspend; the saved phase stays.
func healthUnknown(rep autoupdate.Report) outcome {
	return outcome{autoupdate.ResultTransient, fmt.Sprintf("cannot check Home Assistant's health (%s); the check is retried by the next tick", rep.Reason)}
}

// afterRollbackCheck is the post-rollback health check (never simulated):
// rolled back, or suspended (D15) with no further docker call. A docker
// error leaves phase rollback-checking and bad untouched (controller
// ruling b).
func (u *updater) afterRollbackCheck(reason string) outcome {
	rec := *u.st.Run
	rep := u.checkHealth(healthRollback)
	if rep.DockerErr != nil {
		return healthUnknown(rep)
	}
	u.st.Bad = &autoupdate.BadDigest{Digest: rec.Candidate, At: u.now()}
	u.st.Previous = rec.Old
	if !rep.Healthy {
		u.st.Suspended = true
		u.setPhase(autoupdate.PhaseIdle)
		return outcome{autoupdate.ResultSuspended, fmt.Sprintf("the rollback to %s is unhealthy too (%s); auto-update is suspended", rec.Old, rep.Reason)}
	}
	u.setPhase(autoupdate.PhaseIdle)
	u.cleanupImages(rec.Candidate)
	return outcome{autoupdate.ResultRolledBack, fmt.Sprintf("%s was unhealthy (%s); rolled back to %s and snapshot %s; Home Assistant is held at %s",
		rec.Candidate, reason, rec.Old, rec.Snapshot, rec.Old)}
}

// pruneSnapshots keeps the newest auto-update.keep auto-update-* (D18).
func (u *updater) pruneSnapshots() {
	image := dockerargs.ImageRef(u.cfg)
	ls, err := u.cli.Capture(backup.ListArgs(image))
	if err != nil {
		u.progress("warning: listing snapshots: %v", err)
		return
	}
	if files := autoupdate.SnapshotsToPrune(ls, u.cfg.AutoUpdate.Keep); len(files) > 0 {
		if err := u.cli.Run(backup.DeleteArgs(image, files)); err != nil {
			u.progress("warning: deleting old snapshots: %v", err)
		}
	}
}

// cleanupImages removes the images of image.registry outside {running,
// candidate, previous} (D19). Never forced; failures are only reported.
// Without the running digest there is no removal list at all.
func (u *updater) cleanupImages(candidate string) {
	running, err := u.cli.ContainerRepoDigest(dockerargs.ContainerName, u.cfg.ImageRegistry)
	if err != nil || running == "" {
		why := "no digest of " + u.cfg.ImageRegistry
		if err != nil {
			why = err.Error()
		}
		u.progress("note: image cleanup skipped: Home Assistant's running digest cannot be read (%s)", why)
		return
	}
	images, err := u.cli.RepoImages(u.cfg.ImageRegistry)
	if err != nil {
		u.progress("warning: listing images: %v", err)
		return
	}
	for _, id := range autoupdate.ImagesToRemove(images, running, candidate, u.st.Previous) {
		if err := u.cli.RemoveImage(id); err != nil {
			u.progress("note: image %s not removed: %v", id, err)
		}
	}
}
