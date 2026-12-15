// cmd/launcher/main.go
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"
	_ "time/tzdata" // the auto-update window's zone, under strict confinement (W-18 D3)

	"github.com/charmbracelet/lipgloss"

	"github.com/giaever-online-iot/home-assistant/internal/autoupdate"
	"github.com/giaever-online-iot/home-assistant/internal/backup"
	"github.com/giaever-online-iot/home-assistant/internal/config"
	"github.com/giaever-online-iot/home-assistant/internal/docker"
	"github.com/giaever-online-iot/home-assistant/internal/dockerargs"
	"github.com/giaever-online-iot/home-assistant/internal/lock"
	"github.com/giaever-online-iot/home-assistant/internal/reconcile"
)

// The docker snap's docker-executables content slot exports its whole root
// (read: [.]); the docker CLI is at bin/docker, so under our mount target
// $SNAP/docker-snap it lands at $SNAP/docker-snap/bin/docker. It is statically
// linked and talks to the daemon at /var/run/docker.sock (granted by the docker
// interface), so no extra library/socket env is needed.
func dockerBin() string { return filepath.Join(os.Getenv("SNAP"), "docker-snap", "bin", "docker") }

func loadConfig() (config.Config, error) {
	data, err := snapConfigJSON()
	if err != nil {
		return config.Config{}, err
	}
	return config.Parse(data)
}

// snapConfigJSON is the snap's config as one JSON document, merged from the
// launcher's namespaces.
func snapConfigJSON() ([]byte, error) {
	// snapctl needs explicit key(s): a bare `snapctl get -d` exits non-zero on a
	// fresh install with no config set (seen on Ubuntu Core), which aborts the
	// configure hook and rolls back the whole install. Query each config namespace
	// and tolerate "unset" so an unconfigured install resolves to all-defaults.
	merged := map[string]json.RawMessage{}
	for _, ns := range config.Namespaces {
		out, err := exec.Command("snapctl", "get", "-d", ns).Output()
		if err != nil {
			continue // namespace not set on this install → defaults apply
		}
		var doc map[string]json.RawMessage
		if err := json.Unmarshal(out, &doc); err != nil {
			return nil, fmt.Errorf("parsing snap config %q: %w", ns, err)
		}
		for k, v := range doc {
			merged[k] = v
		}
	}
	data, err := json.Marshal(merged)
	if err != nil {
		return nil, fmt.Errorf("encoding snap config: %w", err)
	}
	return data, nil
}

// runPruneConfig unsets the empty maps snapd leaves behind when the last
// child key is unset, so `snap get -d` stays tidy (D15). Docker-free; the
// configure hook runs it after validate and ignores its exit status.
func runPruneConfig() error {
	data, err := snapConfigJSON()
	if err != nil {
		return err
	}
	var doc map[string]any
	if err := json.Unmarshal(data, &doc); err != nil {
		return fmt.Errorf("parsing snap config: %w", err)
	}
	paths := config.EmptyPaths(doc)
	if len(paths) == 0 {
		return nil
	}
	if err := exec.Command("snapctl", append([]string{"unset"}, paths...)...).Run(); err != nil {
		return fmt.Errorf("snapctl unset %s: %w", strings.Join(paths, " "), err)
	}
	fmt.Fprintln(os.Stderr, "pruned empty snap config:", strings.Join(paths, " "))
	return nil
}

// dockerSteps returns the ordered remediation commands for whichever docker
// prerequisites are missing, or nil when docker is fully available. It is pure
// (no I/O) so it can be unit-tested. execConn/sockConn report whether the
// docker-executables/docker interfaces are connected; binary reports whether the
// docker CLI is present in the content mount (which implies docker-executables is
// connected to an installed provider).
func dockerSteps(execConn, sockConn, binary bool) []string {
	if execConn && sockConn && binary {
		return nil
	}
	var steps []string
	// docker-executables provides the CLI; if it is unconnected AND the binary is
	// absent, the docker snap (the content provider) is likely not installed.
	if !execConn && !binary {
		steps = append(steps, "sudo snap install docker")
	}
	if !execConn {
		steps = append(steps, "sudo snap connect home-assistant:docker-executables docker:docker-executables")
	}
	if !sockConn {
		steps = append(steps, "sudo snap connect home-assistant:docker docker:docker-daemon")
	}
	// Connected but the CLI is still missing → the provider snap looks broken.
	if execConn && !binary {
		steps = append(steps, "sudo snap install docker")
	}
	return steps
}

// snapctlIsConnected reports whether the named plug is connected, via
// `snapctl is-connected <plug>` (exit 0 == connected). Works inside the snap.
func snapctlIsConnected(plug string) bool {
	return exec.Command("snapctl", "is-connected", plug).Run() == nil
}

func statOK(path string) bool { _, err := os.Stat(path); return err == nil }

// stderrIsTTY reports whether stderr is a terminal, so guidance is styled for a
// human at a prompt but stays plain text in the systemd journal.
func stderrIsTTY() bool {
	fi, _ := os.Stderr.Stat()
	return fi != nil && fi.Mode()&os.ModeCharDevice != 0
}

// renderGuidance formats a title plus ordered command steps: a lipgloss-styled
// box when stderr is a terminal, plain indented text otherwise.
func renderGuidance(title string, steps []string) string {
	if !stderrIsTTY() {
		var b strings.Builder
		fmt.Fprintln(&b, title)
		for _, s := range steps {
			fmt.Fprintln(&b, "  "+s)
		}
		return b.String()
	}
	titleStyle := lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("11"))
	cmdStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("14"))
	box := lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(lipgloss.Color("11")).
		Padding(0, 1)
	lines := []string{titleStyle.Render(title), ""}
	for _, s := range steps {
		lines = append(lines, cmdStyle.Render(s))
	}
	return box.Render(strings.Join(lines, "\n")) + "\n"
}

// requireDocker exits with targeted, dynamic guidance when docker is not fully
// available to the snap — printing only the steps that are actually missing, and
// nothing when docker is ready. Must be called before any subcommand that
// invokes docker.
func requireDocker() {
	steps := dockerSteps(
		snapctlIsConnected("docker-executables"),
		snapctlIsConnected("docker"),
		statOK(dockerBin()),
	)
	if steps == nil {
		return
	}
	fmt.Fprint(os.Stderr, renderGuidance("Docker isn't ready for Home Assistant yet. Run:", steps))
	os.Exit(1)
}

// preflightContainer returns a clear error explaining which rung is missing
// (docker ready → image present → container running) before a command execs into
// the running container, instead of docker's raw "No such container: …".
func preflightContainer(cli *docker.Client, cfg config.Config) error {
	running, err := cli.Running(dockerargs.ContainerName)
	if err != nil {
		return err
	}
	if running {
		return nil
	}
	exists, err := cli.Exists(dockerargs.ContainerName)
	if err != nil {
		return err
	}
	if exists {
		return fmt.Errorf("Home Assistant is not running yet — it may still be starting; the daemon will bring it up. Try again shortly, or run `home-assistant.reconcile`")
	}
	present, err := cli.ImageExists(dockerargs.ImageRef(cfg))
	if err != nil {
		return err
	}
	if !present {
		return fmt.Errorf("Home Assistant's image is still downloading — run `home-assistant.reconcile` to watch the progress, or wait for the daemon to finish")
	}
	return fmt.Errorf("Home Assistant's container hasn't been created yet — run `home-assistant.reconcile` (or wait for the daemon) to start it")
}

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: launcher <daemon|reconcile|update|backup|rollback|check-config|cli|install|ingress|api-token|auto-update|validate|prune-config>")
		os.Exit(2)
	}
	if err := run(os.Args[1]); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func run(cmd string) error {
	// "prune-config" works on the raw config document, not the parsed one.
	if cmd == "prune-config" {
		return runPruneConfig()
	}
	// "api-token" is root-only and docker-free; it reads snap config only
	// for `check` (W-15 D2a, D5).
	if cmd == "api-token" {
		return runAPIToken(os.Args[2:], defaultAPITokenEnv())
	}
	// The daemon takes the lock before it loads the config (D17).
	if cmd == "daemon" {
		return runDaemon()
	}
	// auto-update gates first and takes the lock itself (D5).
	if cmd == "auto-update" {
		return runAutoUpdate(os.Args[2:])
	}
	if lockedCommand(cmd, os.Args[2:]) {
		l, err := takeCLILock(cmd)
		if err != nil {
			return err
		}
		defer l.Release()
	}
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	// "validate" is docker-free: it only checks the snap config and exits.
	if cmd == "validate" {
		return runValidate(cfg)
	}
	// All other subcommands require the docker CLI to be connected.
	requireDocker()
	cli := docker.New(dockerBin())
	switch cmd {
	case "reconcile":
		return applyReconcile(cli, cfg, false)
	case "update":
		return runUpdate(cli, cfg, execSnapctl{}, autoUpdateStatePath())
	case "backup":
		name, err := snapshot(cli, cfg, "manual")
		if err == nil {
			fmt.Println("snapshot:", name)
		}
		return err
	case "rollback":
		return runRollback(cli, cfg, execSnapctl{}, autoUpdateStatePath())
	case "check-config":
		if err := preflightContainer(cli, cfg); err != nil {
			return err
		}
		return cli.Exec(dockerargs.ContainerName, "python", "-m", "homeassistant", "--script", "check_config", "--config", "/config")
	case "cli":
		if err := preflightContainer(cli, cfg); err != nil {
			return err
		}
		return cli.Exec(dockerargs.ContainerName, "/bin/bash")
	case "install":
		// runInstall validates the target FIRST (cheap), then preflights — so a
		// usage error fails instantly instead of paying for slow docker calls.
		return runInstall(cli, cfg, os.Args[2:], os.Stdout)
	case "ingress":
		return runIngress(cli, cfg, os.Args[2:], os.Stdout, os.Stderr)
	default:
		return fmt.Errorf("unknown command %q", cmd)
	}
}

// runValidate loads the snap config, prints any warnings, and exits non-zero
// on a fatal validation error. It does NOT invoke docker.
func runValidate(cfg config.Config) error {
	warnings, err := cfg.Validate()
	for _, w := range warnings {
		fmt.Fprintln(os.Stderr, "warning:", w)
	}
	if err != nil {
		return err
	}
	fmt.Println("config ok")
	return nil
}

// reconcileSet validates cfg (printing warnings), ensures the add-ons bridge
// exists when needed, converges the container set, and auto-syncs ingress
// (warning-only — panels never fail a reconcile). A non-nil error is fatal
// (bad config or a network we couldn't create) and means no container was
// even attempted; per-container outcomes are otherwise returned in results
// for the caller to interpret (CLI: join into one error; daemon: HA-only).
func reconcileSet(cli *docker.Client, cfg config.Config, force bool) ([]reconcile.Result, error) {
	return reconcileSetWith(cli, cfg, force, false, false)
}

// reconcileSetWith is reconcileSet with HA's NoPullIfPresent (W-18 D26):
// the daemon sets it while an auto-update run is unfinished. withoutHA
// reconciles the add-ons only: the daemon after a failed rollback path
// neither creates nor starts HA (W-18 controller ruling Q1 D).
func reconcileSetWith(cli *docker.Client, cfg config.Config, force, haNoPull, withoutHA bool) ([]reconcile.Result, error) {
	warnings, err := cfg.Validate()
	for _, w := range warnings {
		fmt.Fprintln(os.Stderr, "warning:", w)
	}
	if err != nil {
		return nil, err
	}
	// The bridge must exist before anything that joins it — add-ons always,
	// HA too under model B (docker.network=ha-addons).
	if len(cfg.Addons) > 0 || cfg.Network == dockerargs.AddonNetwork {
		if err := cli.EnsureNetwork(dockerargs.AddonNetwork); err != nil {
			return nil, fmt.Errorf("ensuring the %s network: %w", dockerargs.AddonNetwork, err)
		}
	}
	specs := buildContainerSpecs(cfg)
	if withoutHA {
		specs = specs[1:] // HA is always first
	}
	// D4: on a recreate, HA's replacement boots with the final ingress files,
	// so a config change costs one HA start instead of a start and a restart.
	for i := range specs {
		if specs[i].Name == dockerargs.ContainerName {
			specs[i].BeforeSwap = func() { preSwapIngress(cli, cfg, os.Stderr) }
			specs[i].NoPullIfPresent = haNoPull
		}
	}
	results := reconcile.Set(cli, specs, force)
	for _, r := range results {
		if r.Err != nil {
			fmt.Fprintf(os.Stderr, "reconcile %s: error: %v\n", r.Name, r.Err)
			continue
		}
		fmt.Printf("reconcile %s: %s\n", r.Name, r.Action)
	}
	warnUncoveredVolumes(cli, cfg, results, os.Stderr)
	if withoutHA {
		return results, nil // no HA to sync panels into
	}
	// Panels are cosmetic, containers are the substance: ingress problems
	// must never fail (or flap) the reconcile.
	if _, err := applyIngress(cli, cfg, false, haReconcileOf(results), os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, "warning: ingress sync:", err)
	}
	return results, nil
}

// haResultErr returns HA's own reconcile error, if any, out of a Set's
// results — add-on failures are deliberately excluded (a broken add-on must
// not be treated as fatal). Pure: no I/O.
func haResultErr(results []reconcile.Result) error {
	for _, r := range results {
		if r.Name == dockerargs.ContainerName {
			return r.Err
		}
	}
	return nil
}

// applyReconcile is the CLI entry point (reconcile/update/rollback): any
// container error — HA or add-on — makes the command exit non-zero.
func applyReconcile(cli *docker.Client, cfg config.Config, force bool) error {
	results, fatal := reconcileSet(cli, cfg, force)
	if fatal != nil {
		return fatal
	}
	var errs []error
	for _, r := range results {
		if r.Err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", r.Name, r.Err))
		}
	}
	return errors.Join(errs...)
}

// snapshot tars the current config and records the running image digest.
func snapshot(cli *docker.Client, cfg config.Config, prefix string) (string, error) {
	digest, _ := cli.ContainerRepoDigest(dockerargs.ContainerName, cfg.ImageRegistry) // best-effort
	name := prefix + "-" + time.Now().Format("20060102-150405")
	err := snapshotAs(cli, cfg, name, digest)
	if errors.Is(err, errHelperBusy) { // the manual backup and update
		err = fmt.Errorf("%w; run the command again", err)
	}
	return name, err
}

// snapshotAs writes snapshot name recording digest; on failure it deletes
// the .partial files, so no truncated snapshot is ever left (D25).
func snapshotAs(cli *docker.Client, cfg config.Config, name, digest string) error {
	return snapshotAsTo(cli, cfg, name, digest, os.Stderr)
}

func snapshotAsTo(cli *docker.Client, cfg config.Config, name, digest string, log io.Writer) error {
	if err := clearHelpers(cli, log); err != nil {
		return fmt.Errorf("snapshot: %w", err)
	}
	image := dockerargs.ImageRef(cfg)
	if err := runHelper(cli, backup.SnapshotArgs(dockerargs.ConfigSource(cfg), image, name, digest)); err != nil {
		if errors.Is(err, errHelperBusy) {
			return fmt.Errorf("snapshot: %w", err) // ours never ran: no partials of ours
		}
		_ = cli.Run(backup.RemovePartialArgs(image, name))
		return fmt.Errorf("snapshot: %w", err)
	}
	return nil
}

// errHelperBusy marks a helper run that failed while a container of the
// helper's fixed name exists: a leftover whose launcher was killed after
// exec'ing docker run (W-18 F8). It is "cannot tell", never a failure of
// the snapshot or restore itself.
var errHelperBusy = errors.New("leftover backup helper " + backup.HelperName + " exists (a killed launcher's); it is removed on the next try")

// clearHelpers force-removes leftover snapshot/restore helpers (W-18 F5).
// Every command that starts one holds the lock, so a helper found under
// the lock belongs to a killed launcher (a snap refresh, the start
// timeout, an OOM kill): its `docker run --rm` keeps running, and a second
// restore or snapshot beside it would make two writers on /config or on a
// snapshot. A docker error here is "cannot tell": the caller starts no
// helper and returns the error (transient; nothing is marked bad).
func clearHelpers(cli *docker.Client, log io.Writer) error {
	names, err := cli.ListByLabel(backup.HelperLabel)
	if err != nil {
		return fmt.Errorf("listing leftover backup helpers: %w", err)
	}
	// And by the fixed name (F8), once.
	named, err := cli.Exists(backup.HelperName)
	if err != nil {
		return fmt.Errorf("listing leftover backup helpers: %w", err)
	}
	if named && !slices.Contains(names, backup.HelperName) {
		names = append(names, backup.HelperName)
	}
	for _, n := range names {
		if err := cli.Remove(n); err != nil {
			return fmt.Errorf("removing leftover backup helper %s: %w", n, err)
		}
	}
	if len(names) > 0 {
		fmt.Fprintf(log, "removed %d leftover backup helper container(s) (%s) before starting a new one\n", len(names), strings.Join(names, ", "))
	}
	return nil
}

// runHelper runs a snapshot or restore helper. When it fails while a
// container of the helper's fixed name exists, docker refused ours by name:
// a killed launcher's orphaned docker CLI created its helper after the
// clear (W-18 F8). Ours ran --rm, so that container is never ours.
func runHelper(cli *docker.Client, args []string) error {
	err := cli.Run(args)
	if err == nil {
		return nil
	}
	if exists, xerr := cli.Exists(backup.HelperName); xerr == nil && exists {
		return fmt.Errorf("%w (%v)", errHelperBusy, err)
	}
	return err
}

// forgetRun ends an unfinished auto-update run. A manual update or
// rollback holds the lock and replaces HA itself, so no recovery may redo
// or undo anything after it (W-18 D23; plan G14). The run's partial
// snapshot files are removed, best effort.
func forgetRun(cli *docker.Client, cfg config.Config, st *autoupdate.State) {
	if st.Run != nil {
		_ = cli.Run(backup.RemovePartialArgs(dockerargs.ImageRef(cfg), st.Run.Snapshot))
	}
	st.Phase, st.Run = autoupdate.PhaseIdle, nil
}

// runUpdate is the manual update: "I want the latest now" (D23). It first
// clears the auto-update memory (bad, suspended) and lifts an auto pin, in
// snapd and in the loaded config, then snapshots and force-reconciles. An
// unfinished auto-update run is ended only after the recreate succeeds
// (controller ruling): a failed update keeps the record for recovery.
func runUpdate(cli *docker.Client, cfg config.Config, sc snapctler, statePath string) error {
	st, err := autoupdate.Load(statePath)
	if err != nil {
		return err
	}
	// The run's snapshot was taken under the image ref as configured now,
	// before the auto pin is lifted; forgetRun removes partials under it.
	loaded := cfg
	if st.AutoPin != "" && cfg.ImageDigest == st.AutoPin {
		if err := sc.Unset("image.digest"); err != nil {
			return fmt.Errorf("snapctl unset image.digest: %w", err)
		}
		cfg.ImageDigest = ""
	}
	st.AutoPin, st.Bad, st.Suspended = "", nil, false
	if statePath != "" {
		if err := autoupdate.Save(statePath, st); err != nil {
			return err
		}
	}
	if _, err := snapshot(cli, cfg, "pre-update"); err != nil {
		return err
	}
	// applyReconcile(force=true) pulls (streamed progress + bounded retry)
	// before recreating the container, so no separate pull is needed here.
	if err := applyReconcile(cli, cfg, true); err != nil {
		return err
	}
	forgetRun(cli, loaded, &st)
	if statePath != "" {
		return autoupdate.Save(statePath, st)
	}
	return nil
}

func runRollback(cli *docker.Client, cfg config.Config, sc snapctler, statePath string) error {
	loaded := cfg // forgetRun removes the run's partials under the ref it was taken with
	image := dockerargs.ImageRef(cfg)
	lsout, err := cli.Capture(backup.ListArgs(image))
	if err != nil {
		return err
	}
	name := backup.ParseLatest(lsout)
	if name == "" {
		return fmt.Errorf("no snapshots found to roll back to")
	}
	meta, _ := cli.Capture(backup.ReadMetaArgs(image, name))
	digest := strings.TrimSpace(meta)

	if err := clearHelpers(cli, os.Stderr); err != nil {
		return err // before HA is removed: a docker error leaves HA and /config as they are
	}
	if err := cli.Remove(dockerargs.ContainerName); err != nil {
		return err
	}
	if err := runHelper(cli, backup.RestoreArgs(dockerargs.ConfigSource(cfg), image, name)); err != nil {
		if errors.Is(err, errHelperBusy) {
			return fmt.Errorf("%w; run the command again", err)
		}
		return err
	}
	if digest != "" {
		if err := sc.Set("image.digest", digest); err != nil {
			return err
		}
		cfg.ImageDigest = digest
	} else {
		fmt.Fprintln(os.Stderr, "warning: snapshot has no recorded image digest; restoring config without pinning the image")
	}
	// The pin is now the user's, not auto-update's (D23).
	st, loadErr := autoupdate.Load(statePath)
	if loadErr == nil && statePath != "" {
		st.AutoPin, st.Suspended = "", false
		if err := autoupdate.Save(statePath, st); err != nil {
			fmt.Fprintln(os.Stderr, "warning: auto-update state:", err)
		}
	}
	fmt.Println("rolled back to:", name)
	if err := applyReconcile(cli, cfg, true); err != nil {
		return err
	}
	// The run ends only after the recreate succeeded (controller ruling).
	if loadErr == nil && statePath != "" {
		forgetRun(cli, loaded, &st)
		if err := autoupdate.Save(statePath, st); err != nil {
			fmt.Fprintln(os.Stderr, "warning: auto-update state:", err)
		}
	}
	return nil
}

// daemonDeps are the daemon's start steps, injectable so the order is
// testable (W-18 T12).
type daemonDeps struct {
	acquire    func() (release func(), err error)
	loadConfig func() (config.Config, error)
	prepare    func(cfg config.Config) (config.Config, bool, error) // docker check + D13 recovery
	reconcile  func(cfg config.Config, haNoPull, withoutHA bool) error
	follow     func() error
	wait       func() error // instead of follow while HA is held back (errHAHeld)
}

// errHAHeld is prepare's answer when the rollback path failed: HA stays
// absent until the rollback completes, so the daemon reconciles the add-ons
// only and waits instead of following HA's logs (controller ruling Q1 D).
var errHAHeld = errors.New("Home Assistant is held back until the rollback completes")

// daemonSequence takes the lock (blocking) before it loads the config, so
// it reconciles against a digest a rollback just pinned; it releases the
// lock right after the start reconcile, before following logs for days
// (D17).
func daemonSequence(d daemonDeps) error {
	release, err := d.acquire()
	if err != nil {
		return err
	}
	released := false
	defer func() {
		if !released {
			release()
		}
	}()
	cfg, err := d.loadConfig()
	if err != nil {
		return err
	}
	cfg, noPull, err := d.prepare(cfg)
	held := errors.Is(err, errHAHeld)
	if err != nil && !held {
		return err // no reconcile; systemd restarts the daemon (restart-delay)
	}
	if err := d.reconcile(cfg, noPull, held); err != nil {
		if !held {
			return err
		}
		// An add-on problem must not restart the daemon into the restore again.
		fmt.Fprintln(os.Stderr, "warning: reconcile:", err)
	}
	release()
	released = true
	if held {
		return d.wait()
	}
	return d.follow()
}

// rollbackPollInterval is how often the held-back daemon reads the state.
const rollbackPollInterval = 60 * time.Second

// waitForRollback polls the state file until the phase is no longer
// rolling-back (the hourly tick or a manual rollback finished it), then
// returns, so systemd restarts the daemon into its normal start. It never
// redoes the restore itself; an unreadable state file keeps it waiting.
// SIGTERM ends it (Go's default). Controller ruling Q1 D.
func waitForRollback(statePath string, sleep func()) error {
	for {
		sleep()
		if st, err := autoupdate.Load(statePath); err == nil && st.Phase != autoupdate.PhaseRollingBack {
			return nil
		}
	}
}

// runDaemon must not crash-loop over a broken add-on: only a fatal reconcile
// error or HA's own container error is returned. Add-on-only failures are
// logged and left for the next reconcile — a broken add-on image can never
// block HA or stop log-following (systemd would otherwise flap the service).
func runDaemon() error {
	daemonStart := time.Now()
	var cli *docker.Client
	return daemonSequence(daemonDeps{
		acquire: func() (func(), error) {
			l, err := lock.Acquire(lockPath(), "daemon", time.Now(), func(h lock.Holder) {
				fmt.Fprintf(os.Stderr, "daemon: waiting for %s (running since %s) before reconciling\n", h, h.Since.Local().Format("15:04"))
			})
			return func() { l.Release() }, err
		},
		loadConfig: loadConfig,
		prepare: func(cfg config.Config) (config.Config, bool, error) {
			requireDocker()
			cli = docker.New(dockerBin())
			return daemonRecover(cli, cfg, execSnapctl{}, autoUpdateStatePath(), os.Stdout)
		},
		reconcile: func(cfg config.Config, haNoPull, withoutHA bool) error {
			results, err := reconcileSetWith(cli, cfg, false, haNoPull, withoutHA)
			if err != nil {
				return err
			}
			if err := haResultErr(results); err != nil {
				return err
			}
			for _, r := range results {
				if r.Err != nil && r.Name != dockerargs.ContainerName {
					fmt.Fprintf(os.Stderr, "warning: reconcile %s: %v — will retry on next reconcile\n", r.Name, r.Err)
				}
			}
			return nil
		},
		follow: func() error {
			cursor := logsCursorPath()
			sigs := make(chan os.Signal, 1)
			signal.Notify(sigs, syscall.SIGTERM, syscall.SIGINT)
			go func() {
				<-sigs
				// First, before anything that can be slow or lose the exit race
				// (D16; W-10 owns the rest of this handler and keeps this line first).
				writeCursor(cursor, time.Now())
				_ = cli.Stop(dockerargs.ContainerName)
				os.Exit(0)
			}()
			return followHALogs(cli, cursor, daemonStart, time.Now)
		},
		wait: func() error {
			return waitForRollback(autoUpdateStatePath(), func() { time.Sleep(rollbackPollInterval) })
		},
	})
}

// lockPath is $SNAP_COMMON/launcher.lock (D17), or "" outside a snap, where
// commands run unlocked.
func lockPath() string {
	common := os.Getenv("SNAP_COMMON")
	if common == "" {
		return ""
	}
	return filepath.Join(common, "launcher.lock")
}
