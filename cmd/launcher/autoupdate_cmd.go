package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/giaever-online-iot/home-assistant/internal/autoupdate"
	"github.com/giaever-online-iot/home-assistant/internal/config"
	"github.com/giaever-online-iot/home-assistant/internal/docker"
	"github.com/giaever-online-iot/home-assistant/internal/dockerargs"
	"github.com/giaever-online-iot/home-assistant/internal/lock"
)

const autoUpdateUsage = "usage: home-assistant.auto-update <run [--assume-running sha256:<64 hex>] [--simulate-unhealthy] | status>"

// runAutoUpdate dispatches `launcher auto-update <tick|run|status>`. It
// takes the lock itself: the tick only after its gating (D5).
func runAutoUpdate(args []string) error {
	if len(args) == 0 {
		return errors.New(autoUpdateUsage)
	}
	switch args[0] {
	case "tick":
		return runTick(realTickDeps())
	case "run":
		opts, err := parseRunArgs(args[1:])
		if err != nil {
			return err
		}
		return runManual(opts)
	case "status":
		return runStatus(os.Stdout)
	}
	return errors.New(autoUpdateUsage)
}

var digestRE = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

// parseRunArgs reads D7's rehearsal flags; anything else is a usage error
// before any docker call.
func parseRunArgs(args []string) (runOpts, error) {
	var o runOpts
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--simulate-unhealthy":
			o.SimulateUnhealthy = true
		case "--assume-running":
			if i+1 >= len(args) || !digestRE.MatchString(args[i+1]) {
				return runOpts{}, fmt.Errorf("--assume-running needs a digest, sha256:<64 hex>\n%s", autoUpdateUsage)
			}
			i++
			o.AssumeRunning = args[i]
		default:
			return runOpts{}, fmt.Errorf("unknown option %q\n%s", args[i], autoUpdateUsage)
		}
	}
	return o, nil
}

// runOnce recovers an unfinished run, or checks once.
func (u *updater) runOnce() outcome {
	if !u.st.Idle() {
		return u.recover(actorTick)
	}
	return u.check()
}

// finish records the run and prints its one auto-update: line (D21). The
// tick exits non-zero only when suspended (D15); `run` also on a
// transient failure, for the person at the keyboard.
func (u *updater) finish(o outcome, strict bool) error {
	u.st.LastRun = &autoupdate.LastRun{At: u.now(), Result: o.result, Message: o.message}
	u.save()
	fmt.Fprintln(u.out, "auto-update: "+o.message)
	if o.result == autoupdate.ResultSuspended || (strict && o.result == autoupdate.ResultTransient) {
		return fmt.Errorf("auto-update %s", o.result)
	}
	return nil
}

// tickDeps are the tick's inputs, injectable for T3.
type tickDeps struct {
	loadConfig  func() (config.Config, error)
	statePath   string
	now         func() time.Time
	dockerSteps func() []string // nil when docker is ready
	tryLock     func() (release func(), holder lock.Holder, err error)
	newUpdater  func(cfg config.Config, st autoupdate.State) *updater
	out         io.Writer
}

func realTickDeps() tickDeps {
	return tickDeps{
		loadConfig: loadConfig,
		statePath:  autoUpdateStatePath(),
		now:        time.Now,
		dockerSteps: func() []string {
			return dockerSteps(snapctlIsConnected("docker-executables"), snapctlIsConnected("docker"), statOK(dockerBin()))
		},
		tryLock: func() (func(), lock.Holder, error) {
			l, h, err := lock.TryAcquire(lockPath(), "auto-update tick", time.Now())
			return func() { l.Release() }, h, err
		},
		newUpdater: func(cfg config.Config, st autoupdate.State) *updater {
			return newUpdater(docker.New(dockerBin()), cfg, st, runOpts{}, os.Stdout)
		},
		out: os.Stdout,
	}
}

func busyLine(h lock.Holder) string {
	return fmt.Sprintf("%s has been running since %s", h, h.Since.Local().Format("15:04"))
}

// runTick is D5: gating reads only snapctl and the state file; recovery
// first, whatever enabled and the window say; then disabled, window and
// windowDone; then docker; then the lock. A gated-out tick prints nothing.
func runTick(d tickDeps) error {
	cfg, err := d.loadConfig()
	if err != nil {
		return err
	}
	st, err := autoupdate.Load(d.statePath)
	if err != nil {
		return err
	}
	var start time.Time
	if st.Idle() {
		if !cfg.AutoUpdate.Enabled {
			if st.Suspended { // turning it off clears suspended (D15)
				st.Suspended = false
				return autoupdate.Save(d.statePath, st)
			}
			return nil
		}
		w, err := config.ParseWindow(cfg.AutoUpdate.Window)
		if err != nil {
			return err
		}
		var in bool
		start, in = autoupdate.Occurrence(w, d.now(), autoupdate.Location(cfg.Timezone))
		if !in || (st.WindowDone != nil && st.WindowDone.Equal(start)) {
			return nil
		}
	}
	if steps := d.dockerSteps(); steps != nil {
		fmt.Fprintf(d.out, "auto-update: docker isn't ready (%s); retrying next tick\n", strings.Join(steps, "; "))
		return nil
	}
	release, holder, err := d.tryLock()
	if errors.Is(err, lock.ErrBusy) {
		if !st.Idle() {
			return nil // a live run holds it with phase ≠ idle: not unfinished (R3)
		}
		fmt.Fprintf(d.out, "auto-update: %s; retrying next tick\n", busyLine(holder))
		return nil
	}
	if err != nil {
		return err
	}
	defer release()
	// Re-read both under the lock: another holder may have pinned or
	// finished meanwhile (D13, D17).
	if cfg, err = d.loadConfig(); err != nil {
		return err
	}
	wasIdle := st.Idle()
	if st, err = autoupdate.Load(d.statePath); err != nil {
		return err
	}
	if !wasIdle && st.Idle() {
		return nil // the unfinished run was finished by someone else
	}
	u := d.newUpdater(cfg, st)
	scheduled := st.Idle() && wasIdle
	o := u.runOnce()
	if scheduled && o.result.Completes() {
		u.st.WindowDone = &start
	}
	return u.finish(o, false)
}

// runManual is `auto-update run` (D6): no gating, no windowDone.
func runManual(opts runOpts) error {
	requireDocker()
	l, h, err := lock.TryAcquire(lockPath(), "auto-update run", time.Now())
	if errors.Is(err, lock.ErrBusy) {
		return fmt.Errorf("%s; try again when it has finished", busyLine(h))
	}
	if err != nil {
		return err
	}
	defer l.Release()
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	st, err := autoupdate.Load(autoUpdateStatePath())
	if err != nil {
		return err
	}
	u := newUpdater(docker.New(dockerBin()), cfg, st, opts, os.Stdout)
	return u.finish(u.runOnce(), true)
}

// statusLines is D20's human summary. running is HA's digest of
// image.registry ("" unknown).
func statusLines(cfg config.Config, st autoupdate.State, running string, now time.Time) []string {
	onOff := "disabled"
	if cfg.AutoUpdate.Enabled {
		onOff = "enabled"
	}
	loc := autoupdate.Location(cfg.Timezone)
	lines := []string{"auto-update: " + onOff}
	if w, err := config.ParseWindow(cfg.AutoUpdate.Window); err == nil {
		lines = append(lines, fmt.Sprintf("window: %s (%s), next %s", w, loc, autoupdate.NextStart(w, now, loc).Format("2006-01-02 15:04")))
	}
	if st.LastRun != nil {
		lines = append(lines, fmt.Sprintf("last run: %s %s: %s", st.LastRun.At.In(loc).Format("2006-01-02 15:04"), st.LastRun.Result, st.LastRun.Message))
	} else {
		lines = append(lines, "last run: never")
	}
	if running == "" {
		running = "unknown"
	}
	lines = append(lines, fmt.Sprintf("running: %s (%s:%s)", running, cfg.ImageRegistry, cfg.ImageChannel))
	if !st.Idle() && st.Run != nil {
		lines = append(lines, fmt.Sprintf("phase: %s (snapshot %s, old %s, candidate %s)", st.Phase, st.Run.Snapshot, st.Run.Old, st.Run.Candidate))
	}
	// While the rollback is unfinished only the rollback is advised: an
	// `update` would create HA on a possibly half-restored /config.
	rollingBack := st.Phase == autoupdate.PhaseRollingBack
	if rollingBack {
		lines = append(lines, "Home Assistant is not started until the rollback completes; the hourly tick retries it, or run: `sudo home-assistant.rollback`")
	}
	if st.Bad != nil {
		lines = append(lines, fmt.Sprintf("bad: %s failed on %s", st.Bad.Digest, st.Bad.At.In(loc).Format("2006-01-02")))
	}
	if st.Suspended {
		lines = append(lines, "suspended: yes; `sudo home-assistant.update`, or turning auto-update off and on, clears it")
	}
	if st.AutoPin != "" && cfg.ImageDigest == st.AutoPin && !rollingBack {
		lines = append(lines, fmt.Sprintf("HA is held at %s after a failed update; `sudo home-assistant.update` returns to %s", st.AutoPin, cfg.ImageChannel))
	}
	return lines
}

// runStatus prints statusLines; no lock (D17), and docker is optional.
func runStatus(w io.Writer) error {
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	st, err := autoupdate.Load(autoUpdateStatePath())
	if err != nil {
		return err
	}
	running := ""
	if dockerSteps(snapctlIsConnected("docker-executables"), snapctlIsConnected("docker"), statOK(dockerBin())) == nil {
		running, _ = docker.New(dockerBin()).ContainerRepoDigest(dockerargs.ContainerName, cfg.ImageRegistry)
	}
	for _, l := range statusLines(cfg, st, running, time.Now()) {
		fmt.Fprintln(w, l)
	}
	return nil
}

// lockedCommand reports whether a CLI command mutates containers and so
// takes the lock, non-blocking, before it loads the config (D17).
func lockedCommand(cmd string, args []string) bool {
	switch cmd {
	case "reconcile", "update", "backup", "rollback", "install":
		return true
	case "ingress":
		// Bare `ingress` is sync, which may restart HA or call the HA API
		// (W-15 D8): during an auto-update health check that could read as
		// unhealthy. Only `show` is read-only.
		return len(args) == 0 || args[0] != "show"
	}
	return false
}

// takeCLILock is D17 for the mutating commands: busy fails with the holder.
func takeCLILock(cmd string) (*lock.Lock, error) {
	l, h, err := lock.TryAcquire(lockPath(), cmd, time.Now())
	if errors.Is(err, lock.ErrBusy) {
		return nil, fmt.Errorf("%s is running since %s (see `home-assistant.auto-update status`); try again when it has finished",
			h, h.Since.Local().Format("15:04"))
	}
	return l, err
}
