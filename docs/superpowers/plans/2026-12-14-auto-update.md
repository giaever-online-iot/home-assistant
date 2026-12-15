# Opt-in automatic HA image updates (W-18): daily check, backup first, update, health check, auto-rollback — Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** When `auto-update.enabled=true`, HA follows its channel within a day of the tag moving, inside a night window. Every update is preceded by a consistent `/config` snapshot. An update that does not come up healthy is rolled back to that snapshot and the old image, without the registry. A failed digest is not retried. An interrupted run is finished within the hour, and every run leaves one `auto-update:` journal line.

**Architecture:** The pure parts live in a new package `internal/autoupdate`: the window, the state file, the two-stage decision, the health check, the retention selections and the D13 recovery table. A new package `internal/lock` holds the one cross-command `flock`. `internal/docker` gains digest-by-repository, `stop -t`, container state, logs with stderr merged (`CombinedOutput`), and the image listing and removal. `internal/reconcile` gains `NoPullIfPresent`. `internal/backup` writes snapshots atomically and can delete partials and named files. `cmd/launcher` gets the orchestration in three files. `autoupdate.go` holds the update and rollback sequence. `autoupdate_recover.go` holds recovery for the tick and the daemon. `autoupdate_cmd.go` holds the tick gating, `run`, `status` and the CLI lock. `main.go` gets the lock-first daemon, the manual `update`/`rollback` changes and the `tzdata` import. `snap/snapcraft.yaml` gains two apps.

**Tech Stack:** Go 1.23 module (local toolchain go1.27.4), stdlib only (`net/http`, `crypto/tls`, `syscall.Flock`, `time/tzdata`). Snap recipe YAML.

**Spec:** `docs/superpowers/specs/2026-12-14-auto-update-design.md` at 7f42018 (rev 3; D1–D26, T1–T20 with T6a, T7a, T10a, M1–M27, device steps S1–S13 = item steps S13–S25). Joachim approved exactly that commit. Read it before Task 1. This plan does not change it.

## Global Constraints

- Branch `feat/auto-update`, worktree `.worktrees/auto-update`, based on `main` fa9357b plus the spec commits. Commit there; **do not push**; never touch `main`. The controller arranges review, PR and merge.
- **Model A and every existing path stay byte-identical.** `NoPullIfPresent` defaults to false. Only auto-update's recreate, its rollback and the daemon's reconcile during a non-idle phase set it (D26). `TestGoldenModelA` must stay green untouched.
- **The user's pin always wins** (anti-goal). A non-empty `image.digest` that is not `state.autoPin` is never unset by auto-update (D9, D14).
- **Add-ons are never pulled, stopped or recreated by auto-update** (D16). The recreate is `reconcile.Reconcile` on HA's spec alone, never `reconcile.Set`.
- **Never `docker image rm -f`**, and never delete a `manual-*`, `pre-update-*` or `*.partial` file in retention (D18, D19).
- Auto-update calls `snapctl set/unset image.digest` and also sets `cfg.ImageDigest` in the loaded config every time. From an app, snapctl commits without the configure hook (V3).
- User-facing texts: the `auto-update:` prefix (D21), the D11 skip text, the D20 hint line and the D9 messages are copied verbatim from this plan. The tests pin them.
- `gofmt -l .` is empty on the base; run `gofmt -w` on the files a task touched before its commit.
- Tests: `go test ./<pkg>/ -run '<names>'` per task; the whole suite is `go test ./...` in the worktree (the cmd/launcher package takes about 6 s: one test exercises the real 3 s pull back-off twice). Heavy builds (`snapcraft`) are **not** run locally; CI builds the snap.
- Never touch lav918 before Task 19, and Task 19 runs only after Joachim's go for that deploy.

## Spec gaps and plan choices (flagged; each choice is marked so it can be reversed)

- **G1. A recovery tick does only the recovery.** The spec does not say whether a tick that recovered an unfinished run goes on to the night's scheduled check. **Choice:** it does not, and it never sets `windowDone`. The next tick inside the window does the check. Pinned by `TestTickRecoversWhenDisabledOutsideTheWindow`.
- **G2. Exit status.** The spec fixes only "suspended → non-zero" (D15). **Choice:** the tick exits 0 for every other result, so the timer unit is not marked failed every time docker is not yet ready. `auto-update run` also exits non-zero on a transient failure, for the person at the keyboard. A rollback exits 0, because it is a completed, correct result. Pinned by `TestFinishExitStatus`.
- **G3. D13 has no row for phase `checking` with the *old* container present** (only reachable if something else recreated HA). **Choice:** the same as `unpinned`/`recreating` with the old container: re-pin if we unpinned, go idle, report "interrupted", record nothing as bad. It never rolls back a healthy old HA. `RecoveryStep` returns `StepRepinIdle`.
- **G4. `bad` after a successful update.** **Choice:** cleared. The tag moved past it, and `status` would otherwise show a stale failure.
- **G5. The https fallback triggers on "plain HTTP did not answer 200", not only on an error.** The pre-check found that Go's TLS server (and HA behind any TLS terminator) answers a plain request with **400**, not a connection error. The https answer wins whenever https answered at all. A 503 from a plain HA that is still starting stays 503, because https to a plain port fails. This is still D10 ("fails at the TLS/protocol level"), stated precisely. Pinned by `TestHTTPProbeFallsBackToHTTPS`. M7 proves it bites.
- **G6. HA colours every log line.** `bootstrap.py` at 2026.12.2 installs colorlog's `ColoredFormatter` whenever colorlog imports (unless `--log-no-color`), TTY or not. The record counter therefore strips ANSI codes before matching `<date> <time> <LEVEL> (`. HA's default log level is WARNING, so "records scanned" counts warning-and-above lines. It is 0 on an install that logs no warning at start. lav918 logs the custom-integration warnings (HACS, hass_ingress) at every boot, so S5's "non-zero" holds there. If it reads 0, confirm with `docker logs` before failing the step.
- **G7. An unknown `docker.timezone`** (not validated today) makes the window fall back to the host's local time, silently. `status` prints the zone in use.
- **G8. Stage-1 "cannot compare" also covers a missing HA container** (its digest is unknown). Messages start with the spec's text and may add a hint.
- **G9. `auto-update run` when the lock is busy** says "try again when it has finished", not D17's "retrying next tick", which is untrue for a manual run.
- **G10. `docker.Client.ImageDigest` is removed.** Its one caller (`snapshot`) moves to `ContainerRepoDigest` (D8), and `TestImageDigest` is replaced by T19's tests.
- **G11. The rollback's recreate is the same HA-half as the update's**, so it also runs the warning-only `applyIngress`. The restored `/config` holds the same panels, so the sync does not restart HA.
- **G12. A failed state-file write during a run is reported as a progress line and the run goes on.** Only an interruption at that moment would need the lost phase.
- **G13. Lock with no `$SNAP_COMMON`** (a dev run outside the snap): `TryAcquire("")`/`Acquire("")` lock nothing and return a nil lock.
- **G14. A manual `update` or `rollback` ends an unfinished auto-update run** (plan review finding 1). The spec is silent. Both commands hold the lock and replace HA themselves, so they set the phase to idle, drop the run record and remove the run's `.partial` files (best effort). Otherwise HA is then on neither the run's old nor its candidate digest, so the next recovery (the daemon's within about 10 s, or the tick's) would take the rollback path. That would re-pin the old digest and restore the run's snapshot over `/config`, undoing the command, against D23 ("I want the latest now"). Pinned by `TestManualCommandsEndAnUnfinishedRun`, with mutations M28 and M28b.
- **G15. The state file is mode 0644** (plan review finding 2). `os.CreateTemp` makes 0600, so `Save` chmods the temp file before the rename, and `status` can read it without `sudo`. The running digest needs docker, and the snap settings may need root, so the README and Task 19 run `status` with `sudo`. The D17 busy text stays verbatim. Pinned by `TestSaveLoadRoundTrip`, with mutation S1.

**Pre-check (done while writing this plan, 2026-12-15):** every code block below was applied in task order to a scratch copy of 7f42018. After each task, `gofmt -l .` was empty and `go vet ./...` and `go test ./...` were green. With only its test files applied on the previous task's state, every task (1–16) failed as its "see it fail" step says. The final tree equals the one these blocks produce. Each mutation in Task 18 turned its named tests red, and each reverted clean. This is no substitute for Task 18. **Plan review fix wave (2e6dc66 → this revision):** the seven findings were fixed in the same scratch copy, each fix folded into its task. The whole replay (tests-only red, then green, after every task) ran again on the result, as did the new mutations (M14b, M15b, M19b, M28, M28b, R1, S1).

**Verified upstream while planning (spec "left to the builder"):** HA `stable` is 2026.12.2 (released 2026-12-10). `homeassistant/bootstrap.py` at that tag still has the four recovery-mode lines that V1 names. Line 380: `"Failed to parse configuration.yaml: %s. Activating recovery mode"` (error). Line 398: `"Unable to set up core integrations. Activating recovery mode"` (warning). Line 408: `"Detected that %s did not load. Activating recovery mode"` (warning). Line 524: `"… (storage version %s > %s); activating recovery mode; on-disk data …"` (error). Line 430 is `_LOGGER.info("Starting in recovery mode")`. HA's log format is `"%(asctime)s %(levelname)s (%(threadName)s) [%(name)s] %(message)s"`, and HA logs to stderr. `TestScanLog` carries the four lines.

## Review Focus

1. **HA serving TLS on 8123** (`http: ssl_certificate:`). A plain request gets a 400 or a broken connection. The pre-check and the post-update check must still see the 200 over https, or every update would be skipped or rolled back. Pinned by `TestHTTPProbeFallsBackToHTTPS` (Task 9, G5).
2. **HA's coloured log lines.** Both the recovery-mode marker and the record count must match through ANSI codes, or S5's proof and the recovery-mode rollback both fail silently. Pinned by the coloured rows of `TestScanLog` (Task 9, G6).
3. **A Docker Hub registry** (`image.registry=homeassistant/home-assistant` or `docker.io/homeassistant/home-assistant`). RepoDigests drop `docker.io/`, so a naive compare never finds the running digest, and every night would say "cannot compare". Pinned by `TestRepoDigestDockerHubNames` (Task 5).
4. **The DST nights in Europe/Oslo.** A window across 02:00–03:00 must still hold and name the same occurrence start, or a night is skipped or checked twice. Pinned by the 2026-03-29 and 2026-10-25 rows of `TestOccurrence` (Task 2).
5. **Someone runs `home-assistant.reconcile` (or the daemon restarts) during an update.** The command must fail fast with the holder's name and start, not wait or race the swap. Pinned by `TestTakeCLILockBusy` (Task 14) and `TestTryAcquireBusyNamesHolder` (Task 4). A dev run with no `$SNAP_COMMON` must not crash on the lock: `TestEmptyPathLocksNothing` (Task 4).

## File map

| File | Task | Responsibility |
|---|---|---|
| `internal/config/autoupdate.go` (+test) | 1 | `auto-update.*` keys, defaults, `ParseWindow`, validation, `Namespaces` |
| `internal/autoupdate/window.go` (+test) | 2 | `Location`, `Occurrence`, `NextStart` |
| `internal/autoupdate/state.go` (+test) | 3 | `State`, `Phase`, `Result`, atomic `Load`/`Save` |
| `internal/lock/lock.go` (+test) | 4 | `flock` with a holder line; `TryAcquire`, `Acquire`, `Release` |
| `internal/docker/autoupdate.go` (+test) | 5 | `RepoDigest`, `ContainerRepoDigest`, `StopTimeout`, `ContainerState`, `LogsSince`, `RepoImages`, `RemoveImage` |
| `internal/reconcile/reconcile.go` | 6 | `NoPullIfPresent` |
| `internal/backup/backup.go`, `cmd/launcher/main.go` (`snapshotAs`) | 7, 10 | atomic snapshots, `RemovePartialArgs`, `DeleteArgs` |
| `internal/autoupdate/decide.go` (+test) | 8 | `Stage1`, `Stage2` |
| `internal/autoupdate/health.go` (+test) | 9 | `CheckHealth`, `PreCheck`, `HTTPProbe`, `ScanLog` |
| `internal/autoupdate/retention.go` (+test) | 10 | `SnapshotsToPrune`, `ImagesToRemove` |
| `internal/autoupdate/recovery.go` (+test) | 11 | `RecoveryStep` (D13's table) |
| `cmd/launcher/autoupdate.go` (+test) | 12 | `updater`: check, update, abort, rollback, retention calls |
| `cmd/launcher/autoupdate_recover.go` (+test), `main.go` | 13 | `recover` (tick/daemon), `daemonRecover`, `daemonSequence` |
| `cmd/launcher/autoupdate_cmd.go` (+test), `main.go` | 14 | tick gating, `run`, `status`, CLI lock |
| `cmd/launcher/main.go` (+`manual_test.go`) | 15 | manual `update`/`rollback` vs the auto-update memory |
| `snap/snapcraft.yaml`, `main.go` | 16 | the two apps, `time/tzdata` |
| `README.md` | 17 | "Automatic updates" |

## Spec tests → tasks

| Spec test | Task | Test(s) |
|---|---|---|
| T1 | 1 | `TestParseAutoUpdateDefaults`, `TestValidateAutoUpdate`, `TestNamespacesIncludeAutoUpdate` (+ `TestParseAutoUpdateOverrides`, `TestParseWindow`) |
| T2 | 2 | `TestOccurrence`, `TestLocation` (+ `TestNextStart`) |
| T3 | 14 | `TestTickDisabledClearsSuspended`, `TestTickGatedOut`, `TestTickRecoversWhenDisabledOutsideTheWindow`, `TestTickWindowDone`, `TestTickTransientGates`, `TestRunNeverSetsWindowDone` |
| T4 | 8 (12) | `TestStage1`, `TestStage2`; no pull on a stage-1 skip: the "user pin" row of `TestCleanupCallSites` |
| T5 | 9 | `TestCheckHealth`, `TestCheckHealthBounds`, `TestHTTPProbeFallsBackToHTTPS` (+ `TestHTTPProbePlain`, `TestPreCheck`, `TestScanLog`) |
| T6 | 12 | `TestUpdateOrder` |
| T6a | 12 | `TestUpdateUnpinsOurPin` |
| T7 | 12 | `TestUpdateSnapshotFailure` (+ `TestSnapshotFailureRemovesPartials`, Task 7) |
| T7a | 12 | `TestUpdateRecreateFailures` |
| T8 | 12 | `TestUnhealthyRollsBack` |
| T9 | 12 | `TestUnhealthyRollbackSuspends` |
| T10 | 11, 12, 13, 14 | `TestRecoveryStep`, `TestTickRecovery`, `TestTickLeavesALiveRunAlone`, `TestTickRereadsTheStateUnderTheLock` (R3), `TestRollbackLineFollowsTheSavedPhase` (S24) |
| T10a | 13 | `TestDaemonRecoveryRollsBackWithoutPull`, `TestDaemonRecoveryRepinsOldContainer`, `TestDaemonRecoveryLeavesCheckToTheTick`, `TestDaemonReconcileCreatesWithoutPull` |
| T11 | 10, 12 | `TestSnapshotsToPrune`, `TestImagesToRemove`, `TestCleanupCallSites`, `TestUpdatePrunesSnapshots` |
| T12 | 4, 13, 14 | `TestTryAcquireBusyNamesHolder`, `TestAcquireBlocksUntilRelease`, `TestReleaseFreesTheLock`, `TestDaemonLockOrder`, `TestTakeCLILockBusy` |
| T13 | 15 | `TestManualUpdateClearsAutoPin`, `TestManualUpdateKeepsUserPin`, `TestManualRollbackClearsAutoPin`, `TestManualCommandsEndAnUnfinishedRun` (G14) |
| T14 | 3 | `TestLoadMissingIsZero`, `TestSaveLoadRoundTrip` (also the 0644 mode, G15) |
| T15 | 16 | `TestAutoUpdateApps` |
| T16 | 12, 14 | `TestAssumeRunning`, `TestSimulateUnhealthy`, `TestParseRunArgs` |
| T17 | 7 | `TestSnapshotIsAtomic`, `TestSnapshotArgs`, `TestParseLatestIgnoresPartials` |
| T18 | 6, 13, 15 | `TestNoPullIfPresent`, `TestPullsWithoutTheFlag`; at launcher level, the default-off flag: the `pull registry:stable` in `TestManualUpdateClearsAutoPin`; the daemon's flag: `TestDaemonReconcileCreatesWithoutPull` |
| T19 | 5 | `TestRepoDigestFiltersByRepository`, `TestContainerRepoDigest` |
| T20 | 5, 9 | `TestExecRunnerCombinedOutputReadsStderr`, `TestCheckHealthReadsStderrThroughRealRunner` |
| reviewer note 1 (rehearsal: old == candidate) | 11, 13 | the "rehearsal" rows of `TestRecoveryStep` and `TestTickRecovery` |
| reviewer note 2 (HA missing after a rollback) | 11, 13 | `rollback-checking` + absent rows of `TestRecoveryStep` and `TestTickRecovery` |

**Existing tests that change on purpose.**
- `TestImageDigest` (`internal/docker/docker_test.go`) is deleted in Task 5. `ImageDigest` is removed (G10), and T19's tests replace it.
- `TestSnapshotArgs` (`internal/backup/backup_test.go`) asserts the `.partial` names in Task 7 (D25). The old assertion pinned the non-atomic write that D25 removes.
- The shared `fakeRunner` in `cmd/launcher/install_test.go` gains `CombinedOutput`, `streamErrs` and `combined` in Task 5, and `hook` and `failOnce` in Task 12. Existing tests set none of them and are unaffected. The fake in `internal/docker/docker_test.go` gains `CombinedOutput`/`combined` in Task 5. The reconcile `fakeDocker` gains `ImageExists` in Task 6.
- `runDaemon(cli, cfg)` becomes `runDaemon()` (Task 13). `runRollback` gains `snapctler` and state-path parameters, and `snapctlSet` is removed (Task 15). No test called them.

---

### Task 1: the `auto-update` config namespace (D2, T1)

**Files:**
- Create: `internal/config/autoupdate.go`, `internal/config/autoupdate_test.go`
- Modify: `internal/config/config.go` (Config, rawConfig, Parse, Validate), `cmd/launcher/main.go` (`snapConfigJSON` reads `config.Namespaces`)

**Interfaces:**
- Produces: `config.AutoUpdate{Enabled bool; Window string; Keep int}` as `Config.AutoUpdate`; `config.Window{Start, Minutes int}` with `String()`; `config.ParseWindow(s string) (config.Window, error)`; `config.Namespaces []string`.

- [ ] **Step 1: Write the failing test.** Create `internal/config/autoupdate_test.go`:

```go
package config

import (
	"strings"
	"testing"
)

// T1 (D2): auto-update is off by default, with a 03:00-05:00 window and
// three snapshots kept.
func TestParseAutoUpdateDefaults(t *testing.T) {
	c, err := Parse([]byte(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	want := AutoUpdate{Enabled: false, Window: "03:00-05:00", Keep: 3}
	if c.AutoUpdate != want {
		t.Errorf("AutoUpdate = %+v, want %+v", c.AutoUpdate, want)
	}
	if _, err := c.Validate(); err != nil {
		t.Errorf("defaults must validate: %v", err)
	}
}

func TestParseAutoUpdateOverrides(t *testing.T) {
	c, err := Parse([]byte(`{"auto-update":{"enabled":true,"window":"23:30-01:00","keep":5}}`))
	if err != nil {
		t.Fatal(err)
	}
	want := AutoUpdate{Enabled: true, Window: "23:30-01:00", Keep: 5}
	if c.AutoUpdate != want {
		t.Errorf("AutoUpdate = %+v, want %+v", c.AutoUpdate, want)
	}
}

// T1 (D2): a malformed or short window and keep < 1 are refused, so the
// configure hook rejects the `snap set`; a window that wraps midnight is fine.
func TestValidateAutoUpdate(t *testing.T) {
	cases := []struct {
		in      string
		wantErr string // "" = valid
	}{
		{`{"auto-update":{"window":"25:00-03:00"}}`, `auto-update.window="25:00-03:00"`},
		{`{"auto-update":{"window":"03:00-03:30"}}`, `at least 60 minutes`},
		{`{"auto-update":{"window":"abc"}}`, `auto-update.window="abc"`},
		{`{"auto-update":{"window":"03:00-03:00"}}`, `at least 60 minutes`},
		{`{"auto-update":{"window":"3:00-05:00"}}`, `auto-update.window="3:00-05:00"`},
		{`{"auto-update":{"keep":0}}`, `auto-update.keep=0`},
		{`{"auto-update":{"keep":-1}}`, `auto-update.keep=-1`},
		{`{"auto-update":{"window":"23:30-01:00"}}`, ``},
		{`{"auto-update":{"window":"03:00-04:00","keep":1}}`, ``},
	}
	for _, tc := range cases {
		c, err := Parse([]byte(tc.in))
		if err != nil {
			t.Fatalf("%s: Parse: %v", tc.in, err)
		}
		_, err = c.Validate()
		switch {
		case tc.wantErr == "" && err != nil:
			t.Errorf("%s: unexpected error %v", tc.in, err)
		case tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)):
			t.Errorf("%s: error %v, want one containing %q", tc.in, err, tc.wantErr)
		}
	}
}

func TestParseWindow(t *testing.T) {
	w, err := ParseWindow("23:30-01:00")
	if err != nil {
		t.Fatal(err)
	}
	if w.Start != 23*60+30 || w.Minutes != 90 {
		t.Errorf("ParseWindow(23:30-01:00) = %+v, want Start 1410, Minutes 90", w)
	}
	if w.String() != "23:30-01:00" {
		t.Errorf("String() = %q", w.String())
	}
}

// D2: auto-update joins the namespaces the launcher reads from snapctl.
// Containment, not equality: W-15 adds "ha-api" to the same list.
func TestNamespacesIncludeAutoUpdate(t *testing.T) {
	have := map[string]bool{}
	for _, ns := range Namespaces {
		have[ns] = true
	}
	for _, ns := range []string{"image", "docker", "ingress", "addons", "auto-update"} {
		if !have[ns] {
			t.Errorf("Namespaces = %v, missing %q", Namespaces, ns)
		}
	}
}
```

- [ ] **Step 2: Run it and see it fail.**

Run: `go test ./internal/config/ -run 'AutoUpdate|ParseWindow|Namespaces'`
Expected: build failure, `undefined: AutoUpdate` and `c.AutoUpdate undefined (type Config has no field or method AutoUpdate)`.

- [ ] **Step 3: Implement.** Create `internal/config/autoupdate.go`:

```go
package config

import (
	"fmt"
	"regexp"
	"strconv"
)

// Namespaces are the snap config namespaces the launcher reads, one
// `snapctl get -d <ns>` each (D2 adds auto-update).
var Namespaces = []string{"image", "docker", "ingress", "addons", "auto-update"}

// AutoUpdate is the auto-update.* namespace with defaults applied (D2).
type AutoUpdate struct {
	Enabled bool
	Window  string // HH:MM-HH:MM, local time, may wrap midnight
	Keep    int    // auto-update-* snapshots kept after a successful update
}

type rawAutoUpdate struct {
	Enabled *bool  `json:"enabled"`
	Window  string `json:"window"`
	Keep    *int   `json:"keep"`
}

const (
	defaultWindow = "03:00-05:00"
	defaultKeep   = 3
	minWindow     = 60 // minutes; an hourly tick must land inside (D2)
)

func (r rawAutoUpdate) toSpec() AutoUpdate {
	keep := defaultKeep
	if r.Keep != nil {
		keep = *r.Keep
	}
	return AutoUpdate{
		Enabled: boolOrDefault(r.Enabled, false),
		Window:  orDefault(r.Window, defaultWindow),
		Keep:    keep,
	}
}

// Window is a daily time-of-day window: Start minutes after local midnight,
// lasting Minutes (60..1439); it wraps midnight when Start+Minutes > 1440.
type Window struct {
	Start   int
	Minutes int
}

var windowRE = regexp.MustCompile(`^([01][0-9]|2[0-3]):([0-5][0-9])-([01][0-9]|2[0-3]):([0-5][0-9])$`)

// ParseWindow parses HH:MM-HH:MM (24-hour, two digits each) and rejects a
// window shorter than 60 minutes; equal ends are a 0-minute window.
func ParseWindow(s string) (Window, error) {
	m := windowRE.FindStringSubmatch(s)
	if m == nil {
		return Window{}, fmt.Errorf("want HH:MM-HH:MM in 24-hour local time, e.g. 03:00-05:00")
	}
	n := func(i int) int { v, _ := strconv.Atoi(m[i]); return v }
	start, end := n(1)*60+n(2), n(3)*60+n(4)
	minutes := (end - start + 1440) % 1440
	if minutes < minWindow {
		return Window{}, fmt.Errorf("the window must be at least 60 minutes long, so the hourly check lands in it")
	}
	return Window{Start: start, Minutes: minutes}, nil
}

func (w Window) String() string {
	end := (w.Start + w.Minutes) % 1440
	return fmt.Sprintf("%02d:%02d-%02d:%02d", w.Start/60, w.Start%60, end/60, end%60)
}

func (a AutoUpdate) validate() error {
	if _, err := ParseWindow(a.Window); err != nil {
		return fmt.Errorf("auto-update.window=%q: %w", a.Window, err)
	}
	if a.Keep < 1 {
		return fmt.Errorf("auto-update.keep=%d: keep at least 1 snapshot", a.Keep)
	}
	return nil
}
```

Wire it in (`internal/config/config.go`, `cmd/launcher/main.go`):

```diff
--- a/cmd/launcher/main.go
+++ b/cmd/launcher/main.go
@@ -45,7 +45,7 @@ func snapConfigJSON() ([]byte, error) {
 	// configure hook and rolls back the whole install. Query each config namespace
 	// and tolerate "unset" so an unconfigured install resolves to all-defaults.
 	merged := map[string]json.RawMessage{}
-	for _, ns := range []string{"image", "docker", "ingress", "addons"} {
+	for _, ns := range config.Namespaces {
 		out, err := exec.Command("snapctl", "get", "-d", ns).Output()
 		if err != nil {
 			continue // namespace not set on this install → defaults apply
--- a/internal/config/config.go
+++ b/internal/config/config.go
@@ -22,6 +22,7 @@ type Config struct {
 	ExtraArgs     string
 	Ingress       map[string]IngressSpec
 	Addons        map[string]AddonSpec
+	AutoUpdate    AutoUpdate
 }
 
 // IngressSpec is one hass_ingress sidebar panel that proxies to a backend URL.
@@ -57,7 +58,8 @@ type rawConfig struct {
 		WorkMode     string `json:"work-mode"`
 		RequireAdmin *bool  `json:"require-admin"`
 	} `json:"ingress"`
-	Addons map[string]rawAddon `json:"addons"`
+	Addons     map[string]rawAddon `json:"addons"`
+	AutoUpdate rawAutoUpdate       `json:"auto-update"`
 }
 
 const (
@@ -113,6 +115,7 @@ func Parse(data []byte) (Config, error) {
 		ExtraArgs:     raw.Docker.ExtraArgs,
 		Ingress:       ingress,
 		Addons:        addons,
+		AutoUpdate:    raw.AutoUpdate.toSpec(),
 	}, nil
 }
 
@@ -168,5 +171,8 @@ func (c Config) Validate() (warnings []string, err error) {
 	if err := c.validateAddons(); err != nil {
 		return warnings, err
 	}
+	if err := c.AutoUpdate.validate(); err != nil {
+		return warnings, err
+	}
 	return warnings, nil
 }
```

- [ ] **Step 4: Run the package tests and see them pass.**

Run: `gofmt -w internal/config cmd/launcher && go test ./internal/config/ ./cmd/launcher/`
Expected: `ok` for both.

- [ ] **Step 5: Commit.**

```bash
git add internal/config/autoupdate.go internal/config/autoupdate_test.go internal/config/config.go cmd/launcher/main.go
git commit -m "feat(config): auto-update.{enabled,window,keep}, validated (W-18 D2, T1)"
```

---

### Task 2: the window in local time (D3, T2)

**Files:**
- Create: `internal/autoupdate/window.go`, `internal/autoupdate/window_test.go`

**Interfaces:**
- Consumes: `config.Window`, `config.ParseWindow` (Task 1).
- Produces: `autoupdate.Location(tz string) *time.Location`; `autoupdate.Occurrence(w config.Window, now time.Time, loc *time.Location) (start time.Time, in bool)`; `autoupdate.NextStart(w, now, loc) time.Time`.

- [ ] **Step 1: Write the failing test.** Create `internal/autoupdate/window_test.go`:

```go
package autoupdate

import (
	"testing"
	"time"

	"github.com/giaever-online-iot/home-assistant/internal/config"
)

func mustWindow(t *testing.T, s string) config.Window {
	t.Helper()
	w, err := config.ParseWindow(s)
	if err != nil {
		t.Fatal(err)
	}
	return w
}

// T2 (D3): the window holds [start, start+length) in local wall-clock time,
// and the occurrence start names the night (windowDone compares it).
func TestOccurrence(t *testing.T) {
	oslo, err := time.LoadLocation("Europe/Oslo")
	if err != nil {
		t.Fatal(err)
	}
	at := func(s string) time.Time {
		v, err := time.ParseInLocation("2006-01-02 15:04", s, oslo)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	cases := []struct {
		window, now string
		in          bool
		start       string // when in
	}{
		{"03:00-05:00", "2026-12-15 02:59", false, ""},
		{"03:00-05:00", "2026-12-15 03:00", true, "2026-12-15 03:00"},
		{"03:00-05:00", "2026-12-15 04:59", true, "2026-12-15 03:00"},
		{"03:00-05:00", "2026-12-15 05:00", false, ""},
		{"23:30-01:00", "2026-12-15 23:29", false, ""},
		{"23:30-01:00", "2026-12-15 23:30", true, "2026-12-15 23:30"},
		{"23:30-01:00", "2026-12-16 00:30", true, "2026-12-15 23:30"},
		{"23:30-01:00", "2026-12-16 01:00", false, ""},
		// DST starts 2026-03-29 02:00 CET → 03:00 CEST: 03:30 is in a
		// 01:00-04:00 window that began at 01:00 CET.
		{"01:00-04:00", "2026-03-29 03:30", true, "2026-03-29 01:00"},
		// DST ends 2026-10-25 03:00 CEST → 02:00 CET; 02:30 is inside.
		{"01:00-04:00", "2026-10-25 02:30", true, "2026-10-25 01:00"},
	}
	for _, tc := range cases {
		start, in := Occurrence(mustWindow(t, tc.window), at(tc.now), oslo)
		if in != tc.in {
			t.Errorf("%s at %s: in = %v, want %v", tc.window, tc.now, in, tc.in)
			continue
		}
		if in && !start.Equal(at(tc.start)) {
			t.Errorf("%s at %s: start = %v, want %s", tc.window, tc.now, start, tc.start)
		}
	}
}

func TestNextStart(t *testing.T) {
	utc := time.UTC
	now := time.Date(2026, 12, 15, 4, 0, 0, 0, utc)
	got := NextStart(mustWindow(t, "03:00-05:00"), now, utc)
	if want := time.Date(2026, 12, 16, 3, 0, 0, 0, utc); !got.Equal(want) {
		t.Errorf("NextStart = %v, want %v", got, want)
	}
	got = NextStart(mustWindow(t, "03:00-05:00"), time.Date(2026, 12, 15, 2, 0, 0, 0, utc), utc)
	if want := time.Date(2026, 12, 15, 3, 0, 0, 0, utc); !got.Equal(want) {
		t.Errorf("NextStart = %v, want %v", got, want)
	}
}

// T2 (D3): docker.timezone picks the zone; empty or unknown falls back to
// the host's local time.
func TestLocation(t *testing.T) {
	if got := Location(""); got != time.Local {
		t.Errorf("Location(\"\") = %v, want time.Local", got)
	}
	if got := Location("Europe/Oslo"); got.String() != "Europe/Oslo" {
		t.Errorf("Location(Europe/Oslo) = %v", got)
	}
	if got := Location("Not/AZone"); got != time.Local {
		t.Errorf("Location(Not/AZone) = %v, want time.Local", got)
	}
}
```

- [ ] **Step 2: Run it and see it fail.**

Run: `go test ./internal/autoupdate/ -run 'TestOccurrence|TestNextStart|TestLocation'`
Expected: build failure, `undefined: Occurrence`, `undefined: NextStart`.

- [ ] **Step 3: Implement.** Create `internal/autoupdate/window.go` (the package doc lives here):

```go
// Package autoupdate holds the pure parts of the opt-in automatic HA image
// update (W-18): the window, the state file, the decision, the health check,
// the retention selections and the recovery table. The orchestration that
// calls docker lives in cmd/launcher/autoupdate*.go.
package autoupdate

import (
	"time"

	"github.com/giaever-online-iot/home-assistant/internal/config"
)

// Location is the zone the window is read in (D3): docker.timezone when it
// names a known zone, else the host's local time.
func Location(tz string) *time.Location {
	if tz == "" {
		return time.Local
	}
	loc, err := time.LoadLocation(tz)
	if err != nil {
		return time.Local
	}
	return loc
}

// startOn is the window's start on the calendar day of t in loc.
func startOn(w config.Window, t time.Time, loc *time.Location) time.Time {
	y, m, d := t.In(loc).Date()
	return time.Date(y, m, d, w.Start/60, w.Start%60, 0, 0, loc)
}

// end is the window's wall-clock end for an occurrence starting at start.
func end(w config.Window, start time.Time, loc *time.Location) time.Time {
	y, m, d := start.In(loc).Date()
	return time.Date(y, m, d, w.Start/60, w.Start%60+w.Minutes, 0, 0, loc)
}

// Occurrence reports whether now is inside the window and, if so, the start
// of that occurrence: today's start, or yesterday's for a window that wraps
// midnight (D3, D5).
func Occurrence(w config.Window, now time.Time, loc *time.Location) (start time.Time, in bool) {
	for _, s := range []time.Time{startOn(w, now, loc), startOn(w, now.In(loc).AddDate(0, 0, -1), loc)} {
		if !now.Before(s) && now.Before(end(w, s, loc)) {
			return s, true
		}
	}
	return time.Time{}, false
}

// NextStart is the first window start strictly after now (for status).
func NextStart(w config.Window, now time.Time, loc *time.Location) time.Time {
	s := startOn(w, now, loc)
	if s.After(now) {
		return s
	}
	return startOn(w, now.In(loc).AddDate(0, 0, 1), loc)
}
```

- [ ] **Step 4: Run and see it pass.**

Run: `go test ./internal/autoupdate/ -run 'TestOccurrence|TestNextStart|TestLocation' -v`
Expected: three `--- PASS`.

- [ ] **Step 5: Commit.**

```bash
git add internal/autoupdate/window.go internal/autoupdate/window_test.go
git commit -m "feat(autoupdate): window occurrence in docker.timezone or local time (W-18 D3, T2)"
```

---

### Task 3: the state file (D20, D13 run record, T14)

**Files:**
- Create: `internal/autoupdate/state.go`, `internal/autoupdate/state_test.go`

**Interfaces:**
- Produces: `autoupdate.Phase` with `PhaseIdle` (""), `PhaseStopped`, `PhaseSnapshotted`, `PhaseUnpinned`, `PhaseRecreating`, `PhaseChecking`, `PhaseRollingBack`, `PhaseRollbackChecking`; `autoupdate.Result` with `ResultUpToDate`, `ResultSkipped`, `ResultUpdated`, `ResultRolledBack`, `ResultSuspended`, `ResultInterrupted`, `ResultTransient` and `(Result).Completes() bool`; `RunRecord{Old, Candidate, Snapshot string; Unpinned bool}`; `LastRun{At; Result; Message}`; `BadDigest{Digest; At}`; `State{LastRun *LastRun; WindowDone *time.Time; Phase; Run *RunRecord; AutoPin string; Bad *BadDigest; Previous string; Suspended bool}` with `Idle() bool`; `Load(path) (State, error)`; `Save(path, State) error`, which writes mode 0644 (G15).

- [ ] **Step 1: Write the failing test.** Create `internal/autoupdate/state_test.go`:

```go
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
```

- [ ] **Step 2: Run it and see it fail.**

Run: `go test ./internal/autoupdate/ -run 'TestLoad|TestSave'`
Expected: build failure, `undefined: Load`, `undefined: State`.

- [ ] **Step 3: Implement.** Create `internal/autoupdate/state.go`:

```go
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
	return os.Rename(tmp.Name(), path)
}
```

- [ ] **Step 4: Run and see it pass.**

Run: `go test ./internal/autoupdate/`
Expected: `ok`.

- [ ] **Step 5: Commit.**

```bash
git add internal/autoupdate/state.go internal/autoupdate/state_test.go
git commit -m "feat(autoupdate): atomic state file with phase and run record (W-18 D13, D20, T14)"
```

---

### Task 4: the launcher lock (D17 mechanics, T12)

**Files:**
- Create: `internal/lock/lock.go`, `internal/lock/lock_test.go`

**Interfaces:**
- Produces: `lock.ErrBusy`; `lock.Holder{Command string; PID int; Since time.Time}` with `String()` → `home-assistant.<command> (pid N)`; `lock.ParseHolder(s) (Holder, bool)`; `lock.TryAcquire(path, command string, now time.Time) (*lock.Lock, lock.Holder, error)`; `lock.Acquire(path, command string, now time.Time, waiting func(lock.Holder)) (*lock.Lock, error)`; `(*lock.Lock).Release() error` (nil-safe). An empty path locks nothing (G13).

- [ ] **Step 1: Write the failing test.** Create `internal/lock/lock_test.go`:

```go
package lock

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

var t0 = time.Date(2026, 12, 15, 3, 7, 0, 0, time.UTC)

// T12 (D17): while one holder has the lock, a non-blocking acquire fails
// with ErrBusy and names the holder and its start time from the file.
func TestTryAcquireBusyNamesHolder(t *testing.T) {
	path := filepath.Join(t.TempDir(), "launcher.lock")
	l, _, err := TryAcquire(path, "auto-update run", t0)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Release()
	_, h, err := TryAcquire(path, "reconcile", t0.Add(time.Minute))
	if !errors.Is(err, ErrBusy) {
		t.Fatalf("second TryAcquire err = %v, want ErrBusy", err)
	}
	if h.Command != "auto-update run" || h.PID != os.Getpid() || !h.Since.Equal(t0) {
		t.Errorf("holder = %+v, want auto-update run, pid %d, since %v", h, os.Getpid(), t0)
	}
	if !strings.Contains(h.String(), "auto-update run") {
		t.Errorf("Holder.String() = %q", h.String())
	}
}

// T12 (D17): Release frees the lock for the next holder and clears the
// holder line.
func TestReleaseFreesTheLock(t *testing.T) {
	path := filepath.Join(t.TempDir(), "launcher.lock")
	l, _, err := TryAcquire(path, "update", t0)
	if err != nil {
		t.Fatal(err)
	}
	if err := l.Release(); err != nil {
		t.Fatal(err)
	}
	if raw, _ := os.ReadFile(path); len(raw) != 0 {
		t.Errorf("lock file after release = %q, want empty", raw)
	}
	l2, _, err := TryAcquire(path, "reconcile", t0)
	if err != nil {
		t.Fatalf("TryAcquire after release: %v", err)
	}
	l2.Release()
}

// T12 (D17): a blocking acquire reports the holder once, then returns as
// soon as the holder releases.
func TestAcquireBlocksUntilRelease(t *testing.T) {
	path := filepath.Join(t.TempDir(), "launcher.lock")
	held, _, err := TryAcquire(path, "auto-update tick", t0)
	if err != nil {
		t.Fatal(err)
	}
	var waited []Holder
	got := make(chan *Lock, 1)
	go func() {
		l, err := Acquire(path, "daemon", t0, func(h Holder) { waited = append(waited, h) })
		if err != nil {
			t.Error(err)
		}
		got <- l
	}()
	select {
	case <-got:
		t.Fatal("Acquire returned while the lock was held")
	case <-time.After(100 * time.Millisecond):
	}
	held.Release()
	select {
	case l := <-got:
		l.Release()
	case <-time.After(5 * time.Second):
		t.Fatal("Acquire did not return after the release")
	}
	if len(waited) != 1 || waited[0].Command != "auto-update tick" {
		t.Errorf("waiting callback got %+v, want one call naming auto-update tick", waited)
	}
}

func TestParseHolder(t *testing.T) {
	h, ok := ParseHolder("auto-update tick 4242 2026-12-15T03:07:00Z\n")
	if !ok || h.Command != "auto-update tick" || h.PID != 4242 || !h.Since.Equal(t0) {
		t.Errorf("ParseHolder = %+v, %v", h, ok)
	}
	if _, ok := ParseHolder(""); ok {
		t.Error("ParseHolder(\"\") ok")
	}
}

// No $SNAP_COMMON (a dev run): an empty path locks nothing, and the nil
// lock releases as a no-op.
func TestEmptyPathLocksNothing(t *testing.T) {
	l, _, err := TryAcquire("", "reconcile", t0)
	if err != nil || l != nil {
		t.Fatalf("TryAcquire(\"\") = %v, %v; want nil, nil", l, err)
	}
	if l2, err := Acquire("", "daemon", t0, nil); err != nil || l2 != nil {
		t.Errorf("Acquire(\"\") = %v, %v", l2, err)
	}
	if err := l.Release(); err != nil {
		t.Error(err)
	}
}
```

- [ ] **Step 2: Run it and see it fail.**

Run: `go test ./internal/lock/`
Expected: build failure, `undefined: TryAcquire`, `undefined: ErrBusy`.

- [ ] **Step 3: Implement.** Create `internal/lock/lock.go`:

```go
// Package lock is the launcher's one cross-command lock (W-18 D17): an
// flock on $SNAP_COMMON/launcher.lock whose holder writes
// "<command> <pid> <start RFC3339>" into the file. The kernel frees the
// flock when the holder dies, so a killed holder never wedges the box.
package lock

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// ErrBusy means another process holds the lock.
var ErrBusy = errors.New("the launcher lock is held")

type Lock struct{ f *os.File }

// Holder is who holds the lock, as its file says.
type Holder struct {
	Command string
	PID     int
	Since   time.Time
}

func (h Holder) String() string {
	if h.Command == "" {
		return "another home-assistant command"
	}
	return fmt.Sprintf("home-assistant.%s (pid %d)", h.Command, h.PID)
}

// ParseHolder reads "<command…> <pid> <RFC3339>"; the command may hold
// spaces ("auto-update tick").
func ParseHolder(s string) (Holder, bool) {
	f := strings.Fields(s)
	if len(f) < 3 {
		return Holder{}, false
	}
	pid, err := strconv.Atoi(f[len(f)-2])
	if err != nil {
		return Holder{}, false
	}
	since, err := time.Parse(time.RFC3339, f[len(f)-1])
	if err != nil {
		return Holder{}, false
	}
	return Holder{Command: strings.Join(f[:len(f)-2], " "), PID: pid, Since: since}, true
}

func open(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o644)
}

func readHolder(f *os.File) Holder {
	raw, _ := io.ReadAll(io.NewSectionReader(f, 0, 4096))
	h, _ := ParseHolder(string(raw))
	return h
}

func (l *Lock) claim(command string, now time.Time) error {
	if err := l.f.Truncate(0); err != nil {
		return err
	}
	_, err := l.f.WriteAt([]byte(fmt.Sprintf("%s %d %s\n", command, os.Getpid(), now.UTC().Format(time.RFC3339))), 0)
	return err
}

// TryAcquire takes the lock without waiting. When it is held it returns
// ErrBusy and the holder read from the file. An empty path (outside a snap)
// locks nothing and returns a nil *Lock.
func TryAcquire(path, command string, now time.Time) (*Lock, Holder, error) {
	if path == "" {
		return nil, Holder{}, nil
	}
	f, err := open(path)
	if err != nil {
		return nil, Holder{}, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		h := readHolder(f)
		f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, h, ErrBusy
		}
		return nil, Holder{}, err
	}
	l := &Lock{f: f}
	if err := l.claim(command, now); err != nil {
		l.Release()
		return nil, Holder{}, err
	}
	return l, Holder{}, nil
}

// Acquire takes the lock, waiting as long as it takes. When it has to wait,
// it calls waiting once with the holder first (the daemon logs it, D17).
func Acquire(path, command string, now time.Time, waiting func(Holder)) (*Lock, error) {
	l, h, err := TryAcquire(path, command, now)
	if !errors.Is(err, ErrBusy) {
		return l, err
	}
	if waiting != nil {
		waiting(h)
	}
	f, err := open(path)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		f.Close()
		return nil, err
	}
	l = &Lock{f: f}
	if err := l.claim(command, time.Now()); err != nil {
		l.Release()
		return nil, err
	}
	return l, nil
}

// Release clears the holder line and frees the lock. A nil lock is a no-op.
func (l *Lock) Release() error {
	if l == nil || l.f == nil {
		return nil
	}
	_ = l.f.Truncate(0)
	err := l.f.Close() // closing the last descriptor drops the flock
	l.f = nil
	return err
}
```

- [ ] **Step 4: Run and see it pass, with the race detector.**

Run: `go test -race -count=1 ./internal/lock/`
Expected: `ok`.

- [ ] **Step 5: Commit.**

```bash
git add internal/lock
git commit -m "feat(lock): one launcher flock that names its holder (W-18 D17, T12)"
```

---

### Task 5: docker: digest by repository, stop grace, state, logs with stderr, images (D8, D10, D12, D19, T19, T20)

**Files:**
- Create: `internal/docker/autoupdate.go`, `internal/docker/autoupdate_test.go`
- Modify: `internal/docker/docker.go` (`Runner.CombinedOutput`, `execRunner.CombinedOutput`; delete `ImageDigest`), `internal/docker/docker_test.go` (fake `CombinedOutput`; delete `TestImageDigest`), `cmd/launcher/install_test.go` (fake `CombinedOutput`, `streamErrs`, `combined`), `cmd/launcher/main.go` (`snapshot` records `ContainerRepoDigest`)

**Interfaces:**
- Produces on `*docker.Client`: `RepoDigest(ref, repo string) (string, error)`; `ContainerRepoDigest(name, repo string) (string, error)`; `StopTimeout(name string, seconds int) error`; `ContainerState(name string) (docker.ContainerState, error)` with `docker.ContainerState{Running, Restarting bool; StartedAt time.Time}`; `LogsSince(name string, since time.Time) (string, error)`; `RepoImages(repo string) (map[string][]string, error)` (image ID → digests); `RemoveImage(id string) error`. `docker.Runner` gains `CombinedOutput(args ...string) (string, error)`.
- The launcher fake gains `streamErrs map[string]error`: `Stream` fails for a call that starts with a key. It also gains `combined map[string]string`, which `CombinedOutput` answers from.

- [ ] **Step 1: Write the failing tests.** Create `internal/docker/autoupdate_test.go`:

```go
package docker

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

const (
	haRepo   = "ghcr.io/home-assistant/home-assistant"
	keyImgID = "inspect -f {{.Image}} homeassistant"
)

func repoDigestsKey(ref string) string {
	return "image inspect -f {{range .RepoDigests}}{{println .}}{{end}} " + ref
}

// T19 (D8): an image carrying RepoDigests of two repositories yields the one
// of image.registry, whatever the order; none of it gives "".
func TestRepoDigestFiltersByRepository(t *testing.T) {
	f := &fakeRunner{outputs: map[string]string{
		repoDigestsKey("ghcr.io/home-assistant/home-assistant:stable"): "homeassistant/home-assistant@sha256:hub\n" + haRepo + "@sha256:ghcr\n",
		repoDigestsKey("local:dev"):                                    "other/repo@sha256:x\n",
	}}
	c := NewWithRunner(f)
	if got, err := c.RepoDigest(haRepo+":stable", haRepo); err != nil || got != "sha256:ghcr" {
		t.Errorf("RepoDigest = %q, %v; want sha256:ghcr", got, err)
	}
	if got, err := c.RepoDigest("local:dev", haRepo); err != nil || got != "" {
		t.Errorf("RepoDigest(no digest of the repo) = %q, %v; want \"\"", got, err)
	}
}

// D8: Docker Hub names compare in their familiar form (RepoDigests drop
// docker.io/ and library/).
func TestRepoDigestDockerHubNames(t *testing.T) {
	f := &fakeRunner{outputs: map[string]string{
		repoDigestsKey("docker.io/homeassistant/home-assistant:stable"): "homeassistant/home-assistant@sha256:hub\n",
	}}
	got, _ := NewWithRunner(f).RepoDigest("docker.io/homeassistant/home-assistant:stable", "docker.io/homeassistant/home-assistant")
	if got != "sha256:hub" {
		t.Errorf("RepoDigest = %q, want sha256:hub", got)
	}
}

func TestContainerRepoDigest(t *testing.T) {
	f := &fakeRunner{outputs: map[string]string{
		keyImgID:                       "sha256:imgid",
		repoDigestsKey("sha256:imgid"): "other/repo@sha256:first\n" + haRepo + "@sha256:mine\n",
	}}
	if got, err := NewWithRunner(f).ContainerRepoDigest("homeassistant", haRepo); err != nil || got != "sha256:mine" {
		t.Errorf("ContainerRepoDigest = %q, %v; want sha256:mine (M23: not the first of any repo)", got, err)
	}
}

// D12: auto-update stops HA with a 120 s grace, not docker's 10 s.
func TestStopTimeout(t *testing.T) {
	f := &fakeRunner{}
	if err := NewWithRunner(f).StopTimeout("homeassistant", 120); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(f.calls[0], " "); got != "stop -t 120 homeassistant" {
		t.Errorf("call = %q", got)
	}
}

// D10: running, restarting and StartedAt in one inspect.
func TestContainerState(t *testing.T) {
	f := &fakeRunner{outputs: map[string]string{
		"inspect -f {{.State.Running}} {{.State.Restarting}} {{.State.StartedAt}} homeassistant": "true false 2026-12-15T03:10:00.5Z",
	}}
	st, err := NewWithRunner(f).ContainerState("homeassistant")
	want := ContainerState{Running: true, Restarting: false, StartedAt: time.Date(2026, 12, 15, 3, 10, 0, 500000000, time.UTC)}
	if err != nil || st != want {
		t.Errorf("ContainerState = %+v, %v; want %+v", st, err, want)
	}
}

// D10/R2: the log is read through CombinedOutput (stdout and stderr merged).
func TestLogsSinceUsesCombinedOutput(t *testing.T) {
	since := time.Date(2026, 12, 15, 3, 10, 0, 0, time.UTC)
	f := &fakeRunner{combined: map[string]string{
		"logs --since 2026-12-15T03:10:00Z homeassistant": "line on stderr",
	}}
	got, err := NewWithRunner(f).LogsSince("homeassistant", since)
	if err != nil || got != "line on stderr" {
		t.Errorf("LogsSince = %q, %v", got, err)
	}
}

// T20 (R2, M27): HA logs to stderr; the real runner's CombinedOutput returns
// it, where Output would return nothing.
func TestExecRunnerCombinedOutputReadsStderr(t *testing.T) {
	script := filepath.Join(t.TempDir(), "fake-docker")
	body := "#!/bin/sh\necho 'Activating recovery mode' >&2\n"
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	got, err := New(script).LogsSince("homeassistant", time.Now())
	if err != nil || !strings.Contains(got, "Activating recovery mode") {
		t.Errorf("LogsSince via the real runner = %q, %v; want the stderr line", got, err)
	}
	if out, _ := (execRunner{bin: script}).Output("logs"); out != "" {
		t.Errorf("Output = %q; the test assumes Output drops stderr", out)
	}
}

// D19: images of one repository, grouped by ID with their digests.
func TestRepoImages(t *testing.T) {
	f := &fakeRunner{outputs: map[string]string{
		"images --digests --no-trunc --format {{.ID}} {{.Digest}} " + haRepo: "sha256:a sha256:da\nsha256:b sha256:db\nsha256:a sha256:da\nsha256:c <none>",
	}}
	got, err := NewWithRunner(f).RepoImages(haRepo)
	want := map[string][]string{"sha256:a": {"sha256:da"}, "sha256:b": {"sha256:db"}, "sha256:c": nil}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("RepoImages = %v, %v; want %v", got, err, want)
	}
}

// D19: never -f; an in-use image fails harmlessly.
func TestRemoveImage(t *testing.T) {
	f := &fakeRunner{}
	_ = NewWithRunner(f).RemoveImage("sha256:a")
	if got := strings.Join(f.calls[0], " "); got != "image rm sha256:a" {
		t.Errorf("call = %q, want image rm sha256:a", got)
	}
}
```

Teach both fakes `CombinedOutput`, and delete `TestImageDigest`:

```diff
--- a/cmd/launcher/install_test.go
+++ b/cmd/launcher/install_test.go
@@ -122,6 +122,9 @@ type fakeRunner struct {
 	checks  map[string]bool
 	calls   []string
 	stdin   map[string]string // the last stdin piped to each StreamIn key
+	// W-18: Stream fails for a call starting with a key; CombinedOutput answers.
+	streamErrs map[string]error
+	combined   map[string]string
 }
 
 func (f *fakeRunner) record(args []string) string {
@@ -133,7 +136,21 @@ func (f *fakeRunner) Output(args ...string) (string, error) {
 	k := f.record(args)
 	return f.outputs[k], f.errs[k]
 }
-func (f *fakeRunner) Stream(args ...string) error { f.record(args); return nil }
+func (f *fakeRunner) Stream(args ...string) error {
+	k := f.record(args)
+	for prefix, err := range f.streamErrs {
+		if strings.HasPrefix(k, prefix) {
+			return err
+		}
+	}
+	return nil
+}
+
+// CombinedOutput answers from combined (docker logs; W-18 D10).
+func (f *fakeRunner) CombinedOutput(args ...string) (string, error) {
+	k := f.record(args)
+	return f.combined[k], f.errs[k]
+}
 
 // StreamIn records the call and its stdin. A `docker exec -i <c> sh -c 'cat >
 // <path>'` write lands the file: later `cat` reads return it trimmed (as
--- a/internal/docker/docker_test.go
+++ b/internal/docker/docker_test.go
@@ -12,8 +12,9 @@ type fakeRunner struct {
 	errs       map[string]error
 	checks     map[string]bool // Check exit-0 results by joined-args key
 	calls      [][]string
-	streamErrs []error // returned in order for successive Stream calls
-	lastStdin  string  // stdin from the most recent StreamIn call
+	streamErrs []error           // returned in order for successive Stream calls
+	lastStdin  string            // stdin from the most recent StreamIn call
+	combined   map[string]string // CombinedOutput results by joined-args key
 }
 
 func (f *fakeRunner) Output(args ...string) (string, error) {
@@ -21,6 +22,11 @@ func (f *fakeRunner) Output(args ...string) (string, error) {
 	f.calls = append(f.calls, args)
 	return f.outputs[key], f.errs[key]
 }
+func (f *fakeRunner) CombinedOutput(args ...string) (string, error) {
+	key := strings.Join(args, " ")
+	f.calls = append(f.calls, args)
+	return f.combined[key], f.errs[key]
+}
 func (f *fakeRunner) Stream(args ...string) error {
 	f.calls = append(f.calls, args)
 	if len(f.streamErrs) > 0 {
@@ -55,18 +61,6 @@ func TestExistsAndRunning(t *testing.T) {
 	}
 }
 
-func TestImageDigest(t *testing.T) {
-	f := &fakeRunner{outputs: map[string]string{
-		"inspect -f {{.Image}} homeassistant":                                "sha256:imgid",
-		"inspect -f {{range .RepoDigests}}{{println .}}{{end}} sha256:imgid": "ghcr.io/home-assistant/home-assistant@sha256:deadbeef\n",
-	}}
-	c := NewWithRunner(f)
-	got, _ := c.ImageDigest("homeassistant")
-	if got != "sha256:deadbeef" {
-		t.Errorf("ImageDigest = %q, want sha256:deadbeef", got)
-	}
-}
-
 func TestRunAndCapturePassThrough(t *testing.T) {
 	f := &fakeRunner{outputs: map[string]string{"x y": "out"}}
 	c := NewWithRunner(f)
```

- [ ] **Step 2: Run them and see them fail.**

Run: `go test ./internal/docker/`
Expected: build failure, `c.RepoDigest undefined (type *Client has no field or method RepoDigest)`.

- [ ] **Step 3: Implement.** Create `internal/docker/autoupdate.go`:

```go
package docker

import (
	"fmt"
	"strings"
	"time"
)

// normalizeRepo puts a repository name in the familiar form docker uses in
// RepoDigests: Docker Hub's docker.io/ and library/ prefixes dropped.
func normalizeRepo(r string) string {
	for _, p := range []string{"docker.io/", "index.docker.io/"} {
		r = strings.TrimPrefix(r, p)
	}
	return strings.TrimPrefix(r, "library/")
}

// RepoDigest is the digest ("sha256:…") under which repo knows the image
// ref (a tag, a repo@digest or an image ID), or "" when the image carries no
// digest of repo (D8). Other repositories' digests are ignored, so the
// order docker lists them in does not matter.
func (c *Client) RepoDigest(ref, repo string) (string, error) {
	out, err := c.r.Output("image", "inspect", "-f", "{{range .RepoDigests}}{{println .}}{{end}}", ref)
	if err != nil {
		return "", err
	}
	want := normalizeRepo(repo)
	for _, line := range strings.Split(out, "\n") {
		name, digest, ok := strings.Cut(strings.TrimSpace(line), "@")
		if ok && normalizeRepo(name) == want {
			return digest, nil
		}
	}
	return "", nil
}

// ContainerRepoDigest is RepoDigest of the named container's image.
func (c *Client) ContainerRepoDigest(name, repo string) (string, error) {
	id, err := c.r.Output("inspect", "-f", "{{.Image}}", name)
	if err != nil {
		return "", err
	}
	return c.RepoDigest(id, repo)
}

// StopTimeout is `docker stop -t <seconds>`, so HA can finish its shutdown
// and close the recorder before a snapshot (D12).
func (c *Client) StopTimeout(name string, seconds int) error {
	return c.r.Stream("stop", "-t", fmt.Sprint(seconds), name)
}

// ContainerState is the part of State the health check reads (D10).
type ContainerState struct {
	Running    bool
	Restarting bool
	StartedAt  time.Time
}

func (c *Client) ContainerState(name string) (ContainerState, error) {
	out, err := c.r.Output("inspect", "-f", "{{.State.Running}} {{.State.Restarting}} {{.State.StartedAt}}", name)
	if err != nil {
		return ContainerState{}, err
	}
	f := strings.Fields(out)
	if len(f) != 3 {
		return ContainerState{}, fmt.Errorf("unexpected container state %q", out)
	}
	started, err := time.Parse(time.RFC3339Nano, f[2])
	if err != nil {
		return ContainerState{}, err
	}
	return ContainerState{Running: f[0] == "true", Restarting: f[1] == "true", StartedAt: started}, nil
}

// LogsSince is the container's log from since on, stdout and stderr merged:
// HA logs to stderr (D10, re-review R2).
func (c *Client) LogsSince(name string, since time.Time) (string, error) {
	return c.r.CombinedOutput("logs", "--since", since.UTC().Format(time.RFC3339Nano), name)
}

// RepoImages maps each local image ID of repo to its digests (none for an
// image without one), for the D19 cleanup.
func (c *Client) RepoImages(repo string) (map[string][]string, error) {
	out, err := c.r.Output("images", "--digests", "--no-trunc", "--format", "{{.ID}} {{.Digest}}", repo)
	if err != nil {
		return nil, err
	}
	images := map[string][]string{}
	for _, line := range strings.Split(out, "\n") {
		id, digest, _ := strings.Cut(strings.TrimSpace(line), " ")
		if id == "" {
			continue
		}
		have := images[id]
		if strings.HasPrefix(digest, "sha256:") && !contains(have, digest) {
			have = append(have, digest)
		}
		images[id] = have
	}
	return images, nil
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// RemoveImage is `docker image rm <id>`, never forced: an image a container
// still uses fails harmlessly (D19).
func (c *Client) RemoveImage(id string) error {
	_, err := c.r.Output("image", "rm", id)
	return err
}
```

Add `CombinedOutput` to the runner, delete `ImageDigest`, and move `snapshot` to the filtered digest:

```diff
--- a/cmd/launcher/main.go
+++ b/cmd/launcher/main.go
@@ -365,7 +365,7 @@ func applyReconcile(cli *docker.Client, cfg config.Config, force bool) error {
 func snapshot(cli *docker.Client, cfg config.Config, prefix string) (string, error) {
 	src := dockerargs.ConfigSource(cfg)
 	image := dockerargs.ImageRef(cfg)
-	digest, _ := cli.ImageDigest(dockerargs.ContainerName) // best-effort
+	digest, _ := cli.ContainerRepoDigest(dockerargs.ContainerName, cfg.ImageRegistry) // best-effort
 	name := prefix + "-" + time.Now().Format("20060102-150405")
 	if err := cli.Run(backup.SnapshotArgs(src, image, name, digest)); err != nil {
 		return "", fmt.Errorf("snapshot: %w", err)
--- a/internal/docker/docker.go
+++ b/internal/docker/docker.go
@@ -14,6 +14,8 @@ import (
 // Runner executes docker commands; abstracted for testing.
 type Runner interface {
 	Output(args ...string) (string, error)
+	// CombinedOutput is Output with stderr merged in (logs; D10).
+	CombinedOutput(args ...string) (string, error)
 	Stream(args ...string) error
 	StreamIn(stdin string, args ...string) error
 	Check(args ...string) (bool, error)
@@ -26,6 +28,11 @@ func (r execRunner) Output(args ...string) (string, error) {
 	return strings.TrimSpace(string(out)), err
 }
 
+func (r execRunner) CombinedOutput(args ...string) (string, error) {
+	out, err := exec.Command(r.bin, args...).CombinedOutput()
+	return strings.TrimSpace(string(out)), err
+}
+
 func (r execRunner) Stream(args ...string) error {
 	cmd := exec.Command(r.bin, args...)
 	cmd.Stdout, cmd.Stderr, cmd.Stdin = os.Stdout, os.Stderr, os.Stdin
@@ -86,28 +93,6 @@ func (c *Client) SpecHash(name, label string) (string, error) {
 	return c.r.Output("inspect", "-f", fmt.Sprintf("{{ index .Config.Labels %q }}", label), name)
 }
 
-// ImageDigest returns the repo digest ("sha256:…") of the named container's
-// image, or "" if no repo digest is available (e.g. a locally-built image).
-func (c *Client) ImageDigest(name string) (string, error) {
-	imageID, err := c.r.Output("inspect", "-f", "{{.Image}}", name)
-	if err != nil {
-		return "", err
-	}
-	repo, err := c.r.Output("inspect", "-f", "{{range .RepoDigests}}{{println .}}{{end}}", imageID)
-	if err != nil {
-		return "", nil
-	}
-	first := strings.TrimSpace(repo)
-	if first == "" {
-		return "", nil
-	}
-	first = strings.SplitN(first, "\n", 2)[0]
-	if at := strings.Index(first, "@"); at >= 0 {
-		return first[at+1:], nil
-	}
-	return "", nil
-}
-
 func (c *Client) Pull(image string) error  { return c.pull(image, pullAttempts, pullBackoff) }
 func (c *Client) Remove(name string) error { return c.r.Stream("rm", "-f", "-v", name) }
 func (c *Client) Start(name string) error  { return c.r.Stream("start", name) }
```

- [ ] **Step 4: Run and see it pass.**

Run: `gofmt -w internal/docker cmd/launcher && go vet ./... && go test ./internal/docker/ ./cmd/launcher/`
Expected: `ok` for both. `TestExecRunnerCombinedOutputReadsStderr` runs a real `/bin/sh` script.

- [ ] **Step 5: Commit.**

```bash
git add internal/docker cmd/launcher/install_test.go cmd/launcher/main.go
git commit -m "feat(docker): RepoDigest by repository, stop -t, state, logs with stderr, image cleanup (W-18 D8, D10, D12, D19, T19, T20)"
```

---

### Task 6: `NoPullIfPresent` on the reconcile ladder (D26, T18)

**Files:**
- Modify: `internal/reconcile/reconcile.go`, `internal/reconcile/reconcile_test.go`

**Interfaces:**
- Produces: `reconcile.ContainerSpec.NoPullIfPresent bool`; `reconcile.Docker` gains `ImageExists(image string) (bool, error)` (`*docker.Client` already has it).

- [ ] **Step 1: Write the failing tests** (the fake learns `ImageExists`, recording that it was asked):

```diff
--- a/internal/reconcile/reconcile_test.go
+++ b/internal/reconcile/reconcile_test.go
@@ -16,7 +16,9 @@ type fakeDocker struct {
 	removedNames []string         // every Remove call, in order
 	runErrs      map[string]error // fail Run when args contain this substring
 	pullErr      error
-	order        []string // "pull", "remove", "run" and the test's "hook", in call order
+	order        []string        // "pull", "remove", "run" and the test's "hook", in call order
+	images       map[string]bool // ImageExists answers (D26)
+	inspected    bool            // ImageExists was asked
 }
 
 func (f *fakeDocker) Exists(string) (bool, error)             { return f.exists, nil }
@@ -52,6 +54,11 @@ func (f *fakeDocker) Run(args []string) error {
 
 func (f *fakeDocker) ListByLabel(string) ([]string, error) { return f.labeled, nil }
 
+func (f *fakeDocker) ImageExists(image string) (bool, error) {
+	f.inspected = true
+	return f.images[image], nil
+}
+
 func spec() ContainerSpec {
 	return ContainerSpec{Name: "homeassistant", Image: "img:tag", WantHash: "want", RunArgs: []string{"run"}}
 }
@@ -177,3 +184,40 @@ func TestBeforeSwapOnlyOnRecreate(t *testing.T) {
 		t.Errorf("nil hook: act=%v err=%v, want a plain recreate", act, err)
 	}
 }
+
+// T18 (D26): with NoPullIfPresent and the image local, neither the create
+// nor the recreate pulls; with the image absent both pull as before.
+func TestNoPullIfPresent(t *testing.T) {
+	cases := []struct {
+		name     string
+		f        *fakeDocker
+		wantPull bool
+		wantAct  Action
+	}{
+		{"create, image present", &fakeDocker{exists: false, images: map[string]bool{"img:tag": true}}, false, ActionCreated},
+		{"recreate, image present", &fakeDocker{exists: true, hash: "stale", images: map[string]bool{"img:tag": true}}, false, ActionRecreated},
+		{"create, image absent", &fakeDocker{exists: false}, true, ActionCreated},
+		{"recreate, image absent", &fakeDocker{exists: true, hash: "stale"}, true, ActionRecreated},
+	}
+	for _, tc := range cases {
+		s := spec()
+		s.NoPullIfPresent = true
+		act, err := Reconcile(tc.f, s, false)
+		if err != nil || act != tc.wantAct || tc.f.pulled != tc.wantPull {
+			t.Errorf("%s: act=%v err=%v pulled=%v; want %v, pulled=%v", tc.name, act, err, tc.f.pulled, tc.wantAct, tc.wantPull)
+		}
+	}
+}
+
+// T18 (D26): the flag unset pulls exactly as today, even with the image
+// local, and never asks whether it is.
+func TestPullsWithoutTheFlag(t *testing.T) {
+	for _, f := range []*fakeDocker{
+		{exists: false, images: map[string]bool{"img:tag": true}},
+		{exists: true, hash: "stale", images: map[string]bool{"img:tag": true}},
+	} {
+		if _, err := Reconcile(f, spec(), false); err != nil || !f.pulled || f.inspected {
+			t.Errorf("pulled=%v inspected=%v err=%v; want a pull and no image inspect", f.pulled, f.inspected, err)
+		}
+	}
+}
```

- [ ] **Step 2: Run them and see them fail.**

Run: `go test ./internal/reconcile/`
Expected: build failure, `s.NoPullIfPresent undefined (type ContainerSpec has no field or method NoPullIfPresent)`.

- [ ] **Step 3: Implement.**

```diff
--- a/internal/reconcile/reconcile.go
+++ b/internal/reconcile/reconcile.go
@@ -15,6 +15,7 @@ type Docker interface {
 	Start(name string) error
 	Pull(image string) error
 	ListByLabel(label string) ([]string, error)
+	ImageExists(image string) (bool, error)
 }
 
 type Action string
@@ -37,6 +38,20 @@ type ContainerSpec struct {
 	// succeeded and before the old container is removed, while it is still
 	// running. It returns nothing; the ladder ignores what it does (D4).
 	BeforeSwap func()
+	// NoPullIfPresent skips the pull on create and recreate when Image is
+	// already local (W-18 D26): auto-update's recreate and rollback must not
+	// need the registry, nor re-pull a tag that may have moved again.
+	NoPullIfPresent bool
+}
+
+// ensureImage pulls s.Image unless NoPullIfPresent is set and it is local.
+func ensureImage(d Docker, s ContainerSpec) error {
+	if s.NoPullIfPresent {
+		if ok, err := d.ImageExists(s.Image); err == nil && ok {
+			return nil
+		}
+	}
+	return d.Pull(s.Image)
 }
 
 // Reconcile ensures the container matches s. When force is true the
@@ -50,7 +65,7 @@ func Reconcile(d Docker, s ContainerSpec, force bool) (Action, error) {
 		// Pull explicitly (visible progress + bounded retry) BEFORE `docker run`,
 		// rather than relying on run's silent implicit pull, which can wedge for
 		// many minutes with no feedback and no retry.
-		if err := d.Pull(s.Image); err != nil {
+		if err := ensureImage(d, s); err != nil {
 			return ActionNone, err
 		}
 		if err := d.Run(s.RunArgs); err != nil {
@@ -66,7 +81,7 @@ func Reconcile(d Docker, s ContainerSpec, force bool) (Action, error) {
 	if force || have != s.WantHash {
 		// Pull the (possibly new) image before tearing down the running container,
 		// so the swap is quick and the old container stays up while it downloads.
-		if err := d.Pull(s.Image); err != nil {
+		if err := ensureImage(d, s); err != nil {
 			return ActionNone, err
 		}
 		if s.BeforeSwap != nil {
```

- [ ] **Step 4: Run and see it pass; the existing ladder tests are unchanged.**

Run: `go test ./internal/reconcile/ ./cmd/launcher/ ./internal/dockerargs/`
Expected: `ok` for all three (`TestGoldenModelA` included).

- [ ] **Step 5: Commit.**

```bash
git add internal/reconcile
git commit -m "feat(reconcile): NoPullIfPresent skips the pull when the image is local (W-18 D26, T18)"
```

---

### Task 7: atomic snapshots for every caller (D25, D8, T17)

**Files:**
- Modify: `internal/backup/backup.go` (`SnapshotArgs` writes `.partial` then renames; `RemovePartialArgs`), `internal/backup/backup_test.go`, `cmd/launcher/main.go` (`snapshot` → `snapshotAs`, which deletes partials on failure)
- Create: `cmd/launcher/snapshot_test.go`

**Interfaces:**
- Produces: `backup.RemovePartialArgs(image, name string) []string`; `snapshotAs(cli *docker.Client, cfg config.Config, name, digest string) error` (cmd/launcher); `snapshot(cli, cfg, prefix)` keeps its signature. The test constants `haRegistry`, `keyHAImageID`, `prefixSnap` and the helper `keyRepoDigests(ref)` in `snapshot_test.go` are reused by Tasks 12–15.

- [ ] **Step 1: Write the failing tests.** In `internal/backup/backup_test.go`, `TestSnapshotArgs` now asserts the partial names. The new tests run the real script with `sh` against temp dirs:

```diff
--- a/internal/backup/backup_test.go
+++ b/internal/backup/backup_test.go
@@ -2,6 +2,9 @@
 package backup
 
 import (
+	"os"
+	"os/exec"
+	"path/filepath"
 	"strings"
 	"testing"
 )
@@ -16,8 +19,8 @@ func TestSnapshotArgs(t *testing.T) {
 		"-v homeassistant-backups:/backups",
 		"--entrypoint sh",
 		"img:tag",
-		"tar czf /backups/pre-update-20260622-100000.tar.gz -C /config .",
-		"/backups/pre-update-20260622-100000.image",
+		"tar czf /backups/pre-update-20260622-100000.tar.gz.partial -C /config .",
+		"/backups/pre-update-20260622-100000.image.partial",
 	} {
 		if !strings.Contains(got, want) {
 			t.Errorf("missing %q\n got: %s", want, got)
@@ -25,6 +28,75 @@ func TestSnapshotArgs(t *testing.T) {
 	}
 }
 
+// script is the sh -c argument of a docker run built by this package.
+func script(args []string) string { return args[len(args)-1] }
+
+// runScript runs a snapshot/restore script on the host with /config and
+// /backups pointed at temp dirs, so the test sees what the files end up as.
+func runScript(t *testing.T, s, config, backups string) error {
+	t.Helper()
+	s = strings.ReplaceAll(s, "/backups", backups)
+	s = strings.ReplaceAll(s, "/config", config)
+	return exec.Command("sh", "-c", s).Run()
+}
+
+// T17 (D25): the script writes .partial names and renames the .image, then
+// the .tar.gz last; a failed tar leaves no final name behind.
+func TestSnapshotIsAtomic(t *testing.T) {
+	s := script(SnapshotArgs("homeassistant-config", "img:tag", "auto-update-20261215-030000", "sha256:abc"))
+	img := strings.Index(s, "mv /backups/auto-update-20261215-030000.image.partial /backups/auto-update-20261215-030000.image")
+	tgz := strings.Index(s, "mv /backups/auto-update-20261215-030000.tar.gz.partial /backups/auto-update-20261215-030000.tar.gz")
+	if img < 0 || tgz < 0 || img > tgz {
+		t.Errorf("want the .image renamed, then the .tar.gz last (%d, %d):\n%s", img, tgz, s)
+	}
+
+	dir := t.TempDir()
+	config, backups := filepath.Join(dir, "config"), filepath.Join(dir, "backups")
+	os.MkdirAll(backups, 0o755)
+	if err := runScript(t, s, config, backups); err == nil { // config dir missing: tar fails
+		t.Fatal("the script succeeded without a /config")
+	}
+	for _, final := range []string{"auto-update-20261215-030000.tar.gz", "auto-update-20261215-030000.image"} {
+		if _, err := os.Stat(filepath.Join(backups, final)); err == nil {
+			t.Errorf("%s exists after a failed tar", final)
+		}
+	}
+
+	os.MkdirAll(config, 0o755)
+	os.WriteFile(filepath.Join(config, "configuration.yaml"), []byte("x"), 0o644)
+	if err := runScript(t, s, config, backups); err != nil {
+		t.Fatalf("snapshot script: %v", err)
+	}
+	ls, _ := os.ReadDir(backups)
+	var names []string
+	for _, e := range ls {
+		names = append(names, e.Name())
+	}
+	if got := strings.Join(names, " "); got != "auto-update-20261215-030000.image auto-update-20261215-030000.tar.gz" {
+		t.Errorf("backups = %s, want the two final files only", got)
+	}
+	if raw, _ := os.ReadFile(filepath.Join(backups, "auto-update-20261215-030000.image")); string(raw) != "sha256:abc" {
+		t.Errorf(".image = %q", raw)
+	}
+}
+
+// D25: the launcher deletes a failed run's partials.
+func TestRemovePartialArgs(t *testing.T) {
+	got := join(RemovePartialArgs("img:tag", "manual-20261215-030000"))
+	want := "rm -f /backups/manual-20261215-030000.tar.gz.partial /backups/manual-20261215-030000.image.partial"
+	if !strings.Contains(got, want) || !strings.Contains(got, "-v homeassistant-backups:/backups") {
+		t.Errorf("RemovePartialArgs = %s", got)
+	}
+}
+
+// T17 (D25): a .partial is never the newest snapshot.
+func TestParseLatestIgnoresPartials(t *testing.T) {
+	ls := "manual-20260601-090000.tar.gz\nauto-update-20261215-030000.tar.gz.partial\nauto-update-20261215-030000.image.partial\n"
+	if got := ParseLatest(ls); got != "manual-20260601-090000" {
+		t.Errorf("ParseLatest = %q, want manual-20260601-090000", got)
+	}
+}
+
 func TestRestoreArgsWritable(t *testing.T) {
 	got := join(RestoreArgs("/srv/ha", "img:tag", "manual-1"))
 	if !strings.Contains(got, "-v /srv/ha:/config") || strings.Contains(got, "/srv/ha:/config:ro") {
```

Create `cmd/launcher/snapshot_test.go`:

```go
package main

import (
	"errors"
	"strings"
	"testing"

	"github.com/giaever-online-iot/home-assistant/internal/backup"
	"github.com/giaever-online-iot/home-assistant/internal/config"
	"github.com/giaever-online-iot/home-assistant/internal/docker"
)

const (
	haRegistry   = "ghcr.io/home-assistant/home-assistant"
	keyHAImageID = "inspect -f {{.Image}} homeassistant"
	prefixSnap   = "run --rm -v homeassistant-config:/config:ro -v homeassistant-backups:/backups"
)

func keyRepoDigests(ref string) string {
	return "image inspect -f {{range .RepoDigests}}{{println .}}{{end}} " + ref
}

// D25: a failed snapshot run deletes its .partial files, for every caller.
func TestSnapshotFailureRemovesPartials(t *testing.T) {
	f := &fakeRunner{streamErrs: map[string]error{prefixSnap: errors.New("disk full")}}
	cfg, _ := config.Parse([]byte(`{}`))
	if err := snapshotAs(docker.NewWithRunner(f), cfg, "manual-20261215-030000", "sha256:d"); err == nil {
		t.Fatal("snapshotAs returned no error")
	}
	want := strings.Join(backup.RemovePartialArgs(haRegistry+":stable", "manual-20261215-030000"), " ")
	if f.count(want) != 1 {
		t.Errorf("partials not removed; calls %q", f.calls)
	}
}

// D8: the snapshot records HA's digest of image.registry, not the first
// RepoDigest of any repository.
func TestSnapshotRecordsRepoDigest(t *testing.T) {
	f := &fakeRunner{outputs: map[string]string{
		keyHAImageID:                   "sha256:imgid",
		keyRepoDigests("sha256:imgid"): "other/repo@sha256:first\n" + haRegistry + "@sha256:mine",
	}}
	cfg, _ := config.Parse([]byte(`{}`))
	name, err := snapshot(docker.NewWithRunner(f), cfg, "manual")
	if err != nil || !strings.HasPrefix(name, "manual-") {
		t.Fatalf("snapshot = %q, %v", name, err)
	}
	if i := indexOfCall(f.calls, prefixSnap); i < 0 || !strings.Contains(f.calls[i], `"sha256:mine"`) {
		t.Errorf("snapshot call does not record sha256:mine; calls %q", f.calls)
	}
}
```

- [ ] **Step 2: Run them and see them fail.**

Run: `go test ./internal/backup/ ./cmd/launcher/ -run 'Snapshot|Partial'`
Expected: build failure, `undefined: RemovePartialArgs`, `undefined: snapshotAs`.

- [ ] **Step 3: Implement.**

```diff
--- a/cmd/launcher/main.go
+++ b/cmd/launcher/main.go
@@ -363,14 +363,20 @@ func applyReconcile(cli *docker.Client, cfg config.Config, force bool) error {
 
 // snapshot tars the current config and records the running image digest.
 func snapshot(cli *docker.Client, cfg config.Config, prefix string) (string, error) {
-	src := dockerargs.ConfigSource(cfg)
-	image := dockerargs.ImageRef(cfg)
 	digest, _ := cli.ContainerRepoDigest(dockerargs.ContainerName, cfg.ImageRegistry) // best-effort
 	name := prefix + "-" + time.Now().Format("20060102-150405")
-	if err := cli.Run(backup.SnapshotArgs(src, image, name, digest)); err != nil {
-		return "", fmt.Errorf("snapshot: %w", err)
+	return name, snapshotAs(cli, cfg, name, digest)
+}
+
+// snapshotAs writes snapshot name recording digest; on failure it deletes
+// the .partial files, so no truncated snapshot is ever left (D25).
+func snapshotAs(cli *docker.Client, cfg config.Config, name, digest string) error {
+	image := dockerargs.ImageRef(cfg)
+	if err := cli.Run(backup.SnapshotArgs(dockerargs.ConfigSource(cfg), image, name, digest)); err != nil {
+		_ = cli.Run(backup.RemovePartialArgs(image, name))
+		return fmt.Errorf("snapshot: %w", err)
 	}
-	return name, nil
+	return nil
 }
 
 func runRollback(cli *docker.Client, cfg config.Config) error {
--- a/internal/backup/backup.go
+++ b/internal/backup/backup.go
@@ -10,11 +10,16 @@ import (
 const BackupsVolume = "homeassistant-backups"
 
 // SnapshotArgs builds `docker run --rm` args that tar /config into the backups
-// volume as <name>.tar.gz and write the image digest to <name>.image.
+// volume as <name>.tar.gz and write the image digest to <name>.image. Both
+// are written as .partial first and renamed when complete, the .tar.gz last,
+// so a killed or failed tar never leaves a final name behind (W-18 D25).
 func SnapshotArgs(source, image, name, digest string) []string {
 	script := fmt.Sprintf(
-		"set -e; tar czf /backups/%s.tar.gz -C /config .; printf '%%s' %q > /backups/%s.image",
-		name, digest, name)
+		"set -e; printf '%%s' %q > /backups/%[2]s.image.partial; "+
+			"tar czf /backups/%[2]s.tar.gz.partial -C /config .; "+
+			"mv /backups/%[2]s.image.partial /backups/%[2]s.image; "+
+			"mv /backups/%[2]s.tar.gz.partial /backups/%[2]s.tar.gz",
+		digest, name)
 	return []string{
 		"run", "--rm",
 		"-v", source + ":/config:ro",
@@ -24,6 +29,16 @@ func SnapshotArgs(source, image, name, digest string) []string {
 	}
 }
 
+// RemovePartialArgs builds args that delete a snapshot's .partial files.
+func RemovePartialArgs(image, name string) []string {
+	return []string{
+		"run", "--rm",
+		"-v", BackupsVolume + ":/backups",
+		"--entrypoint", "sh",
+		image, "-c", fmt.Sprintf("rm -f /backups/%s.tar.gz.partial /backups/%s.image.partial", name, name),
+	}
+}
+
 // RestoreArgs builds `docker run --rm` args that clear /config and untar the
 // named snapshot back into it. /config is mounted writable here.
 func RestoreArgs(source, image, name string) []string {
```

- [ ] **Step 4: Run and see it pass.**

Run: `gofmt -w internal/backup cmd/launcher && go test ./internal/backup/ ./cmd/launcher/`
Expected: `ok` for both.

- [ ] **Step 5: Commit.**

```bash
git add internal/backup cmd/launcher/main.go cmd/launcher/snapshot_test.go
git commit -m "fix(backup): write snapshots as .partial and rename, delete partials on failure (W-18 D25, D8, T17)"
```

---

### Task 8: the two-stage decision (D9, D14 unpin rule, T4)

**Files:**
- Create: `internal/autoupdate/decide.go`, `internal/autoupdate/decide_test.go`

**Interfaces:**
- Consumes: `BadDigest` (Task 3).
- Produces: `autoupdate.Inputs{Suspended bool; ConfigDigest, AutoPin, Running string; Bad *BadDigest}`; `autoupdate.Stage1(Inputs) (skip bool, message string)`; `autoupdate.Verdict{Update, Unpin bool; Message string}`; `autoupdate.Stage2(Inputs, candidate string) Verdict`.

- [ ] **Step 1: Write the failing test.** Create `internal/autoupdate/decide_test.go`:

```go
package autoupdate

import (
	"strings"
	"testing"
	"time"
)

var night = time.Date(2026, 12, 14, 3, 5, 0, 0, time.UTC)

// T4 (D9): stage 1 skips, in order, without any network: suspended, a user
// pin, an unknown running digest. Our own auto pin passes.
func TestStage1(t *testing.T) {
	cases := []struct {
		name string
		in   Inputs
		skip string // "" = go on to the pull
	}{
		{"suspended first", Inputs{Suspended: true, ConfigDigest: "sha256:user", Running: ""}, "suspended after a failed rollback"},
		{"user pin", Inputs{ConfigDigest: "sha256:user", Running: "sha256:run"}, "pinned by image.digest, auto-update leaves it"},
		{"user pin, autoPin is another digest", Inputs{ConfigDigest: "sha256:user", AutoPin: "sha256:old", Running: "sha256:run"}, "pinned by image.digest"},
		{"unknown running digest", Inputs{Running: ""}, "cannot compare"},
		{"auto pin passes", Inputs{ConfigDigest: "sha256:old", AutoPin: "sha256:old", Running: "sha256:old"}, ""},
		{"unpinned passes", Inputs{Running: "sha256:run"}, ""},
	}
	for _, tc := range cases {
		skip, msg := Stage1(tc.in)
		if tc.skip == "" {
			if skip {
				t.Errorf("%s: skipped with %q, want to go on", tc.name, msg)
			}
			continue
		}
		if !skip || !strings.HasPrefix(msg, tc.skip) {
			t.Errorf("%s: skip=%v %q, want a skip starting %q", tc.name, skip, msg, tc.skip)
		}
	}
}

// T4 (D9, D14): stage 2 after the pull: bad, then up to date, else update;
// an update unpins only our own pin.
func TestStage2(t *testing.T) {
	bad := &BadDigest{Digest: "sha256:bad", At: night}
	cases := []struct {
		name      string
		in        Inputs
		candidate string
		want      Verdict
	}{
		{"bad candidate", Inputs{Running: "sha256:old", ConfigDigest: "sha256:old", AutoPin: "sha256:old", Bad: bad}, "sha256:bad",
			Verdict{Update: false, Message: "sha256:bad failed on 2026-12-14; waiting for a newer one"}},
		{"up to date", Inputs{Running: "sha256:cur"}, "sha256:cur",
			Verdict{Update: false, Message: "up to date (sha256:cur)"}},
		{"newer, unpinned", Inputs{Running: "sha256:old"}, "sha256:new",
			Verdict{Update: true, Message: "update sha256:old → sha256:new"}},
		{"auto pin + newer than bad", Inputs{Running: "sha256:old", ConfigDigest: "sha256:old", AutoPin: "sha256:old", Bad: bad}, "sha256:newer",
			Verdict{Update: true, Unpin: true, Message: "update sha256:old → sha256:newer"}},
	}
	for _, tc := range cases {
		if got := Stage2(tc.in, tc.candidate); got != tc.want {
			t.Errorf("%s: Stage2 = %+v, want %+v", tc.name, got, tc.want)
		}
	}
}
```

- [ ] **Step 2: Run it and see it fail.**

Run: `go test ./internal/autoupdate/ -run 'TestStage'`
Expected: build failure, `undefined: Inputs`.

- [ ] **Step 3: Implement.** Create `internal/autoupdate/decide.go`:

```go
package autoupdate

import "fmt"

// Inputs is what decide reads (D9). Running is the running container's
// digest of image.registry ("" when unknown), or --assume-running's (D7).
type Inputs struct {
	Suspended    bool
	ConfigDigest string // image.digest
	AutoPin      string // state.autoPin
	Running      string
	Bad          *BadDigest
}

// Stage1 is the network-free part of the decision: a run that skips here
// never pulls (D9, review finding 4).
func Stage1(in Inputs) (skip bool, message string) {
	switch {
	case in.Suspended:
		return true, "suspended after a failed rollback; `sudo home-assistant.update`, or turning auto-update off and on, clears it"
	case in.ConfigDigest != "" && in.ConfigDigest != in.AutoPin:
		return true, "pinned by image.digest, auto-update leaves it"
	case in.Running == "":
		return true, "cannot compare: Home Assistant's image has no digest of image.registry (missing container or a locally built image)"
	}
	return false, ""
}

// Verdict is stage 2's outcome. Unpin: the config digest is our auto pin,
// to be unset just before the recreate (D14).
type Verdict struct {
	Update  bool
	Unpin   bool
	Message string
}

// Stage2 runs after the pull of registry:channel with its digest.
func Stage2(in Inputs, candidate string) Verdict {
	switch {
	case in.Bad != nil && candidate == in.Bad.Digest:
		return Verdict{Message: fmt.Sprintf("%s failed on %s; waiting for a newer one", candidate, in.Bad.At.Format("2006-01-02"))}
	case candidate == in.Running:
		return Verdict{Message: fmt.Sprintf("up to date (%s)", candidate)}
	}
	return Verdict{
		Update:  true,
		Unpin:   in.ConfigDigest != "" && in.ConfigDigest == in.AutoPin,
		Message: fmt.Sprintf("update %s → %s", in.Running, candidate),
	}
}
```

- [ ] **Step 4: Run and see it pass.**

Run: `go test ./internal/autoupdate/`
Expected: `ok`.

- [ ] **Step 5: Commit.**

```bash
git add internal/autoupdate/decide.go internal/autoupdate/decide_test.go
git commit -m "feat(autoupdate): two-stage decide, the user's pin wins (W-18 D9, D14, T4)"
```

---

### Task 9: the health check and the pre-check (D10, D11, T5, T20)

**Files:**
- Create: `internal/autoupdate/health.go`, `internal/autoupdate/health_test.go`

**Interfaces:**
- Consumes: `docker.ContainerState`, `(*docker.Client).LogsSince` (Task 5).
- Produces: `autoupdate.RecoveryMarker`; `autoupdate.Inspector` (`ContainerState`, `LogsSince`; `*docker.Client` satisfies it); `autoupdate.Clock` and `RealClock`; `autoupdate.Probe func(hostport string) (int, error)`; `autoupdate.Limits{FirstOK, Settle, Poll time.Duration; HostPort string}` with `DefaultLimits` = {15m, 120s, 10s, "127.0.0.1:8123"}; `autoupdate.Report{Healthy bool; Reason string; Records int; Took time.Duration}`; `CheckHealth(ins, probe, clk, name, lim) Report`; `PreCheck(probe, hostport) bool`; `HTTPProbe(hostport) (int, error)`; `ScanLog(log) (records int, recovery string)`.

- [ ] **Step 1: Write the failing test.** Create `internal/autoupdate/health_test.go`. The four V1 lines are in `TestScanLog`. `TestCheckHealthReadsStderrThroughRealRunner` is T20's health half:

```go
package autoupdate

import (
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/giaever-online-iot/home-assistant/internal/docker"
)

var started = time.Date(2026, 12, 15, 3, 10, 0, 0, time.UTC)

type fakeClock struct{ now time.Time }

func (c *fakeClock) Now() time.Time        { return c.now }
func (c *fakeClock) Sleep(d time.Duration) { c.now = c.now.Add(d) }

// fakeInspector is HA's container as the health check sees it over time.
type fakeInspector struct {
	clk        *fakeClock
	running    bool
	restartAt  time.Time // StartedAt moves here (a crash under unless-stopped)
	log        string
	logsSince  []time.Time
	logsReader func(name string, since time.Time) (string, error)
}

func (f *fakeInspector) ContainerState(string) (docker.ContainerState, error) {
	s := docker.ContainerState{Running: f.running, StartedAt: started}
	if !f.restartAt.IsZero() && !f.clk.now.Before(f.restartAt) {
		s.StartedAt = f.restartAt
	}
	return s, nil
}

func (f *fakeInspector) LogsSince(name string, since time.Time) (string, error) {
	f.logsSince = append(f.logsSince, since)
	if f.logsReader != nil {
		return f.logsReader(name, since)
	}
	return f.log, nil
}

// okAfter answers 200 from d after the container's start, else refuses.
func okAfter(clk *fakeClock, d time.Duration) Probe {
	return func(string) (int, error) {
		if clk.now.Before(started.Add(d)) {
			return 0, errors.New("connection refused")
		}
		return 200, nil
	}
}

const (
	haLine       = "\x1b[33m2026-12-15 03:10:41.123 WARNING (MainThread) [homeassistant.loader] We found a custom integration hacs which has not been tested by Home Assistant\x1b[0m"
	recoveryLine = "\x1b[31m2026-12-15 03:10:30.000 ERROR (MainThread) [homeassistant.bootstrap] Failed to parse configuration.yaml: bad indentation. Activating recovery mode\x1b[0m"
)

// T5 (D10): the health table.
func TestCheckHealth(t *testing.T) {
	cases := []struct {
		name      string
		running   bool
		okAfter   time.Duration
		restartAt time.Duration // 0 = never
		log       string
		healthy   bool
		reason    string
	}{
		{"200 at once, stable, clean log", true, 0, 0, haLine, true, ""},
		{"200 after 14 min", true, 14 * time.Minute, 0, haLine, true, ""},
		{"never 200", true, 99 * time.Hour, 0, haLine, false, "no 200 from /manifest.json within 15m0s"},
		{"crash during settle", true, 0, 60 * time.Second, haLine, false, "restarted"},
		{"not running", false, 0, 0, haLine, false, "not running"},
		{"recovery mode", true, 0, 0, haLine + "\n" + recoveryLine, false, "recovery mode"},
	}
	for _, tc := range cases {
		clk := &fakeClock{now: started}
		ins := &fakeInspector{clk: clk, running: tc.running, log: tc.log}
		if tc.restartAt != 0 {
			ins.restartAt = started.Add(tc.restartAt)
		}
		r := CheckHealth(ins, okAfter(clk, tc.okAfter), clk, "homeassistant", DefaultLimits)
		if r.Healthy != tc.healthy || !strings.Contains(r.Reason, tc.reason) {
			t.Errorf("%s: %+v, want healthy=%v with a reason containing %q", tc.name, r, tc.healthy, tc.reason)
		}
	}
}

// T5 (D10): unhealthy at 15 minutes, not later; healthy only after the
// whole 120 s settle; the log is read from the container's start.
func TestCheckHealthBounds(t *testing.T) {
	clk := &fakeClock{now: started}
	ins := &fakeInspector{clk: clk, running: true, log: haLine}
	r := CheckHealth(ins, okAfter(clk, time.Hour), clk, "homeassistant", DefaultLimits)
	if r.Healthy || clk.now.After(started.Add(15*time.Minute+DefaultLimits.Poll)) {
		t.Errorf("gave up at %v after start, want 15m", clk.now.Sub(started))
	}

	clk = &fakeClock{now: started}
	ins = &fakeInspector{clk: clk, running: true, log: haLine}
	r = CheckHealth(ins, okAfter(clk, 30*time.Second), clk, "homeassistant", DefaultLimits)
	if !r.Healthy || clk.now.Before(started.Add(30*time.Second+120*time.Second)) {
		t.Errorf("healthy=%v at %v after start; want healthy no earlier than 2m30s", r.Healthy, clk.now.Sub(started))
	}
	if r.Records != 1 || r.Took != 30*time.Second {
		t.Errorf("Records=%d Took=%v, want 1 record and 30s to the first 200", r.Records, r.Took)
	}
	if len(ins.logsSince) != 1 || !ins.logsSince[0].Equal(started) {
		t.Errorf("logs read since %v, want the container's start %v", ins.logsSince, started)
	}
}

// T5 (D10, M7): plain HTTP fails at the TLS level, https (verification off)
// answers 200 → healthy.
func TestHTTPProbeFallsBackToHTTPS(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/manifest.json" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	hostport := strings.TrimPrefix(srv.URL, "https://")
	code, err := HTTPProbe(hostport)
	if err != nil || code != 200 {
		t.Fatalf("HTTPProbe(TLS server) = %d, %v; want 200 via https", code, err)
	}
	clk := &fakeClock{now: started}
	lim := DefaultLimits
	lim.HostPort = hostport
	r := CheckHealth(&fakeInspector{clk: clk, running: true, log: haLine}, HTTPProbe, clk, "homeassistant", lim)
	if !r.Healthy {
		t.Errorf("CheckHealth over TLS = %+v, want healthy", r)
	}
}

func TestHTTPProbePlain(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) }))
	defer srv.Close()
	if code, err := HTTPProbe(strings.TrimPrefix(srv.URL, "http://")); err != nil || code != 200 {
		t.Errorf("HTTPProbe(plain) = %d, %v", code, err)
	}
	l, _ := net.Listen("tcp", "127.0.0.1:0")
	addr := l.Addr().String()
	l.Close()
	if code, err := HTTPProbe(addr); err == nil {
		t.Errorf("HTTPProbe(closed port) = %d, nil; want an error", code)
	}
}

// D11: one 200 is enough for the pre-check; anything else fails it.
func TestPreCheck(t *testing.T) {
	if !PreCheck(func(string) (int, error) { return 200, nil }, "x") {
		t.Error("PreCheck(200) = false")
	}
	if PreCheck(func(string) (int, error) { return 503, nil }, "x") {
		t.Error("PreCheck(503) = true")
	}
	if PreCheck(func(string) (int, error) { return 0, errors.New("refused") }, "x") {
		t.Error("PreCheck(refused) = true")
	}
}

// D10 (V1): every path into recovery mode at HA 2026.12.2 carries the
// marker, colour codes and case aside; Records counts lines in HA's format.
func TestScanLog(t *testing.T) {
	v1 := []string{
		"2026-12-15 03:10:30.000 ERROR (MainThread) [homeassistant.bootstrap] Failed to parse configuration.yaml: x. Activating recovery mode",
		"2026-12-15 03:10:30.000 WARNING (MainThread) [homeassistant.bootstrap] Unable to set up core integrations. Activating recovery mode",
		"2026-12-15 03:10:30.000 WARNING (MainThread) [homeassistant.bootstrap] Detected that frontend did not load. Activating recovery mode",
		"2026-12-15 03:10:30.000 ERROR (MainThread) [homeassistant.bootstrap] Storage file core.config was created by a newer version of Home Assistant (storage version 2 > 1); activating recovery mode; on-disk data is preserved; upgrade Home Assistant or restore from a backup",
	}
	for _, line := range v1 {
		for _, l := range []string{line, "\x1b[31m" + line + "\x1b[0m"} {
			if n, rec := ScanLog(haLine + "\n" + l); rec == "" || n != 2 {
				t.Errorf("ScanLog missed %q: records=%d recovery=%q", l, n, rec)
			}
		}
	}
	if n, rec := ScanLog(haLine + "\nnot an HA record\n"); rec != "" || n != 1 {
		t.Errorf("clean log: records=%d recovery=%q, want 1 and none", n, rec)
	}
}

// T20 (R2, M27): the health check fed through the real runner sees the
// recovery-mode line HA writes to stderr.
func TestCheckHealthReadsStderrThroughRealRunner(t *testing.T) {
	script := filepath.Join(t.TempDir(), "fake-docker")
	body := "#!/bin/sh\necho '" + strings.ReplaceAll(recoveryLine, "\x1b", "") + "' >&2\n"
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	clk := &fakeClock{now: started}
	ins := &fakeInspector{clk: clk, running: true, logsReader: docker.New(script).LogsSince}
	r := CheckHealth(ins, okAfter(clk, 0), clk, "homeassistant", DefaultLimits)
	if r.Healthy || !strings.Contains(r.Reason, "recovery mode") {
		t.Errorf("CheckHealth = %+v, want unhealthy for recovery mode", r)
	}
}
```

- [ ] **Step 2: Run it and see it fail.**

Run: `go test ./internal/autoupdate/ -run 'Health|Probe|PreCheck|ScanLog'`
Expected: build failure, `undefined: Probe`, `undefined: CheckHealth`.

- [ ] **Step 3: Implement.** Create `internal/autoupdate/health.go`. Mind G5: falling back to https only on an error leaves `TestHTTPProbeFallsBackToHTTPS` red with `= 400`:

```go
package autoupdate

import (
	"crypto/tls"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/giaever-online-iot/home-assistant/internal/docker"
)

// RecoveryMarker is in every warning/error line on HA's paths into recovery
// mode (V1, bootstrap.py at 2026.12.2 lines 380, 398, 408, 524). Matched
// case-insensitively. A changed string upstream can only make the check
// miss recovery mode, never cause a false rollback.
const RecoveryMarker = "activating recovery mode"

// Inspector is the docker side of the health check (*docker.Client).
type Inspector interface {
	ContainerState(name string) (docker.ContainerState, error)
	LogsSince(name string, since time.Time) (string, error)
}

type Clock interface {
	Now() time.Time
	Sleep(time.Duration)
}

// RealClock is the wall clock.
type RealClock struct{}

func (RealClock) Now() time.Time        { return time.Now() }
func (RealClock) Sleep(d time.Duration) { time.Sleep(d) }

// Probe GETs /manifest.json on hostport and returns the status code.
type Probe func(hostport string) (int, error)

// Limits are D10's bounds.
type Limits struct {
	FirstOK  time.Duration // from the container's start to the first 200
	Settle   time.Duration // up, same StartedAt, after the first 200
	Poll     time.Duration
	HostPort string
}

var DefaultLimits = Limits{FirstOK: 15 * time.Minute, Settle: 120 * time.Second, Poll: 10 * time.Second, HostPort: "127.0.0.1:8123"}

// Report is a health check's outcome. Records counts HA log records read
// (S5: proof the reader gets HA's stderr); Took is start → first 200.
type Report struct {
	Healthy bool
	Reason  string
	Records int
	Took    time.Duration
}

func probeClient(insecure bool) *http.Client {
	return &http.Client{
		Timeout: 5 * time.Second,
		Transport: &http.Transport{
			Proxy:           nil, // the probe is local; never through a proxy
			TLSClientConfig: &tls.Config{InsecureSkipVerify: insecure},
		},
	}
}

// HTTPProbe tries http://, then https:// with verification off when plain
// HTTP does not answer 200: HA serving TLS on 8123 either breaks the plain
// request or answers it with a 400 (Go's TLS server does), so "not 200" is
// the protocol-level failure here. The https result wins when https
// answered at all. The probe carries no credentials, so skipping
// verification exposes nothing.
func HTTPProbe(hostport string) (int, error) {
	code, err := get(probeClient(false), "http://"+hostport+"/manifest.json")
	if err == nil && code == http.StatusOK {
		return code, nil
	}
	if scode, serr := get(probeClient(true), "https://"+hostport+"/manifest.json"); serr == nil {
		return scode, nil
	}
	return code, err
}

func get(c *http.Client, url string) (int, error) {
	resp, err := c.Get(url)
	if err != nil {
		return 0, err
	}
	resp.Body.Close()
	return resp.StatusCode, nil
}

// PreCheck is D11: the HA about to be replaced answers 200 once.
func PreCheck(probe Probe, hostport string) bool {
	code, err := probe(hostport)
	return err == nil && code == http.StatusOK
}

var (
	ansiRE     = regexp.MustCompile("\x1b\\[[0-9;]*m")
	haRecordRE = regexp.MustCompile(`^\d{4}-\d{2}-\d{2} \d{2}:\d{2}:\d{2}(\.\d+)? (DEBUG|INFO|WARNING|ERROR|CRITICAL) \(`)
)

// ScanLog counts HA log records (colorlog's ANSI codes stripped: HA colours
// its lines even without a TTY) and returns the first line carrying
// RecoveryMarker, or "".
func ScanLog(log string) (records int, recovery string) {
	for _, line := range strings.Split(log, "\n") {
		line = ansiRE.ReplaceAllString(strings.TrimRight(line, "\r"), "")
		if haRecordRE.MatchString(line) {
			records++
		}
		if recovery == "" && strings.Contains(strings.ToLower(line), RecoveryMarker) {
			recovery = line
		}
	}
	return records, recovery
}

func unhealthy(format string, a ...any) Report {
	return Report{Reason: fmt.Sprintf(format, a...)}
}

// CheckHealth is D10: running and not restarting; a 200 within FirstOK of
// the container's start; Settle with the same StartedAt, ending in a second
// 200; no recovery-mode line in the log since the start.
func CheckHealth(ins Inspector, probe Probe, clk Clock, name string, lim Limits) Report {
	st, err := ins.ContainerState(name)
	if err != nil {
		return unhealthy("cannot inspect %s: %v", name, err)
	}
	start := st.StartedAt
	alive := func() (Report, bool) {
		s, err := ins.ContainerState(name)
		switch {
		case err != nil:
			return unhealthy("cannot inspect %s: %v", name, err), false
		case !s.Running || s.Restarting:
			return unhealthy("Home Assistant is not running (running=%t, restarting=%t)", s.Running, s.Restarting), false
		case !s.StartedAt.Equal(start):
			return unhealthy("Home Assistant restarted at %s", s.StartedAt.Format(time.RFC3339)), false
		}
		return Report{}, true
	}
	var took time.Duration
	for {
		if r, ok := alive(); !ok {
			return r
		}
		if code, err := probe(lim.HostPort); err == nil && code == http.StatusOK {
			took = clk.Now().Sub(start)
			break
		}
		if !clk.Now().Before(start.Add(lim.FirstOK)) {
			return unhealthy("no 200 from /manifest.json within %s of the start", lim.FirstOK)
		}
		clk.Sleep(lim.Poll)
	}
	for settleEnd := clk.Now().Add(lim.Settle); clk.Now().Before(settleEnd); {
		clk.Sleep(lim.Poll)
		if r, ok := alive(); !ok {
			return r
		}
	}
	if code, err := probe(lim.HostPort); err != nil || code != http.StatusOK {
		return unhealthy("/manifest.json stopped answering 200 after the settle (code %d, %v)", code, err)
	}
	log, err := ins.LogsSince(name, start)
	if err != nil {
		return unhealthy("cannot read the log: %v", err)
	}
	records, rec := ScanLog(log)
	if rec != "" {
		return Report{Reason: "Home Assistant started in recovery mode: " + rec, Records: records, Took: took}
	}
	return Report{Healthy: true, Records: records, Took: took}
}
```

- [ ] **Step 4: Run and see it pass.**

Run: `go test -count=1 ./internal/autoupdate/`
Expected: `ok`. A `http: TLS handshake error … client sent an HTTP request to an HTTPS server` log line from `httptest` is expected noise.

- [ ] **Step 5: Commit.**

```bash
git add internal/autoupdate/health.go internal/autoupdate/health_test.go
git commit -m "feat(autoupdate): health = 200 within 15 min, 2 min settle, no recovery-mode line (W-18 D10, D11, T5, T20)"
```

---

### Task 10: retention selections (D18, D19, T11)

**Files:**
- Create: `internal/autoupdate/retention.go`, `internal/autoupdate/retention_test.go`
- Modify: `internal/backup/backup.go` (`DeleteArgs`), `internal/backup/backup_test.go`

**Interfaces:**
- Produces: `autoupdate.SnapshotsToPrune(lsOutput string, keep int) []string` (file names, newest first, `.tar.gz` before `.image`); `autoupdate.ImagesToRemove(images map[string][]string, keep ...string) []string` (sorted IDs); `backup.DeleteArgs(image string, files []string) []string`.

- [ ] **Step 1: Write the failing tests.** Create `internal/autoupdate/retention_test.go`:

```go
package autoupdate

import (
	"reflect"
	"testing"
)

// T11 (D18): keep the newest N auto-update-* snapshots by timestamp, both
// files of a pair; never a manual-*, pre-update-* or *.partial.
func TestSnapshotsToPrune(t *testing.T) {
	ls := `auto-update-20261201-030000.tar.gz
auto-update-20261201-030000.image
auto-update-20261210-030000.tar.gz
auto-update-20261210-030000.image
auto-update-20261205-030000.tar.gz
auto-update-20261205-030000.image
auto-update-20261212-030000.tar.gz
auto-update-20261212-030000.image
auto-update-20261130-030000.image
auto-update-20261213-030000.tar.gz.partial
auto-update-20261213-030000.image.partial
manual-20261101-120000.tar.gz
manual-20261101-120000.image
pre-update-20261102-120000.tar.gz
pre-update-20261102-120000.image
lost+found`
	got := SnapshotsToPrune(ls, 2)
	want := []string{
		"auto-update-20261205-030000.tar.gz", "auto-update-20261205-030000.image",
		"auto-update-20261201-030000.tar.gz", "auto-update-20261201-030000.image",
		"auto-update-20261130-030000.image",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("SnapshotsToPrune(keep 2) =\n %q\nwant\n %q", got, want)
	}
	if got := SnapshotsToPrune(ls, 10); len(got) != 0 {
		t.Errorf("keep 10 prunes %q, want nothing", got)
	}
}

// T11 (D19): keep the images whose digest is running, the candidate or
// previous; remove every other image of the repository.
func TestImagesToRemove(t *testing.T) {
	images := map[string][]string{
		"sha256:run":   {"sha256:drun"},
		"sha256:cand":  {"sha256:dcand"},
		"sha256:prev":  {"sha256:dprev"},
		"sha256:old1":  {"sha256:dold1"},
		"sha256:multi": {"sha256:dx", "sha256:dprev"},
		"sha256:none":  nil,
	}
	got := ImagesToRemove(images, "sha256:drun", "sha256:dcand", "sha256:dprev")
	want := []string{"sha256:none", "sha256:old1"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("ImagesToRemove = %q, want %q", got, want)
	}
	// An empty keep digest keeps nothing extra and never matches "no digest".
	if got := ImagesToRemove(map[string][]string{"sha256:none": nil}, "", "", ""); !reflect.DeepEqual(got, []string{"sha256:none"}) {
		t.Errorf("ImagesToRemove(no keeps) = %q", got)
	}
}
```

and in `internal/backup/backup_test.go`:

```diff
--- a/internal/backup/backup_test.go
+++ b/internal/backup/backup_test.go
@@ -127,3 +127,12 @@ func TestParseLatestMixedPrefixes(t *testing.T) {
 		t.Errorf("ParseLatest mixed-prefix = %q, want manual-20260622-235959", got)
 	}
 }
+
+// D18: retention deletes named files only, through the backups volume.
+func TestDeleteArgs(t *testing.T) {
+	got := join(DeleteArgs("img:tag", []string{"auto-update-20261201-030000.tar.gz", "auto-update-20261201-030000.image"}))
+	want := "rm -f -- /backups/auto-update-20261201-030000.tar.gz /backups/auto-update-20261201-030000.image"
+	if !strings.Contains(got, want) {
+		t.Errorf("DeleteArgs = %s", got)
+	}
+}
```

- [ ] **Step 2: Run them and see them fail.**

Run: `go test ./internal/autoupdate/ ./internal/backup/`
Expected: build failure, `undefined: SnapshotsToPrune`, `undefined: DeleteArgs`.

- [ ] **Step 3: Implement.** Create `internal/autoupdate/retention.go`:

```go
package autoupdate

import (
	"regexp"
	"sort"
	"strings"
)

// autoSnapshotRE matches exactly the final files of our snapshots: never
// manual-*, pre-update-* or a .partial (D18, D25).
var autoSnapshotRE = regexp.MustCompile(`^(auto-update-\d{8}-\d{6})\.(tar\.gz|image)$`)

// SnapshotsToPrune returns the backups-volume file names to delete so that
// only the newest keep auto-update-* snapshots remain (D18), newest first,
// .tar.gz before .image within a snapshot. Pure: lsOutput is `ls -1`.
func SnapshotsToPrune(lsOutput string, keep int) []string {
	files := map[string][]string{}
	for _, line := range strings.Split(lsOutput, "\n") {
		m := autoSnapshotRE.FindStringSubmatch(strings.TrimSpace(line))
		if m != nil {
			files[m[1]] = append(files[m[1]], m[0])
		}
	}
	bases := make([]string, 0, len(files))
	for b := range files {
		bases = append(bases, b)
	}
	// Same prefix and a fixed-width timestamp: name order is time order.
	sort.Sort(sort.Reverse(sort.StringSlice(bases)))
	var prune []string
	for i, b := range bases {
		if i < keep {
			continue
		}
		fs := files[b]
		sort.Slice(fs, func(i, j int) bool {
			return strings.HasSuffix(fs[i], ".tar.gz") && !strings.HasSuffix(fs[j], ".tar.gz")
		})
		prune = append(prune, fs...)
	}
	return prune
}

// ImagesToRemove returns, sorted, the IDs of images (ID → digests, from
// RepoImages) that carry none of the keep digests (D19).
func ImagesToRemove(images map[string][]string, keep ...string) []string {
	want := map[string]bool{}
	for _, k := range keep {
		if k != "" {
			want[k] = true
		}
	}
	var out []string
	for id, digests := range images {
		kept := false
		for _, d := range digests {
			kept = kept || want[d]
		}
		if !kept {
			out = append(out, id)
		}
	}
	sort.Strings(out)
	return out
}
```

and `DeleteArgs`:

```diff
--- a/internal/backup/backup.go
+++ b/internal/backup/backup.go
@@ -102,3 +102,19 @@ func ParseLatest(lsOutput string) string {
 	}
 	return best
 }
+
+// DeleteArgs builds args that delete the named files of the backups volume
+// (D18 retention; the names come from autoupdate.SnapshotsToPrune, which
+// only ever returns auto-update-<ts>.tar.gz|.image).
+func DeleteArgs(image string, files []string) []string {
+	paths := make([]string, len(files))
+	for i, f := range files {
+		paths[i] = "/backups/" + f
+	}
+	return []string{
+		"run", "--rm",
+		"-v", BackupsVolume + ":/backups",
+		"--entrypoint", "sh",
+		image, "-c", "rm -f -- " + strings.Join(paths, " "),
+	}
+}
```

- [ ] **Step 4: Run and see it pass.**

Run: `gofmt -w internal && go test ./internal/autoupdate/ ./internal/backup/`
Expected: `ok` for both.

- [ ] **Step 5: Commit.**

```bash
git add internal/autoupdate/retention.go internal/autoupdate/retention_test.go internal/backup
git commit -m "feat(autoupdate): keep N auto-update snapshots and {running, candidate, previous} images (W-18 D18, D19, T11)"
```

---

### Task 11: the D13 recovery table (D13, T10/T10a table rows, reviewer notes 1 and 2)

**Files:**
- Create: `internal/autoupdate/recovery.go`, `internal/autoupdate/recovery_test.go`

**Interfaces:**
- Consumes: `Phase`, `RunRecord` (Task 3).
- Produces: `autoupdate.Step` with `StepInterrupted`, `StepRepinIdle`, `StepCheckUpdate`, `StepRollback`, `StepCheckRollback` (and `String()`); `autoupdate.RecoveryStep(phase Phase, exists bool, digest string, rec RunRecord) Step`.

How the two reviewer notes are settled:
- **Note 1:** in a rehearsal run (`--assume-running`), old equals the candidate, so the old and candidate rows both match. In `unpinned`/`recreating`/`checking`, the candidate test comes first, so the row that health-checks wins. If the swap had not happened, the health check judges the same image, which is harmless. In `rollback-checking` the old test decides, and it also health-checks.
- **Note 2:** `rollback-checking` with HA absent, or on any digest other than old, takes the rollback path. That path recreates HA from the pinned, local old image.

- [ ] **Step 1: Write the failing test.** Create `internal/autoupdate/recovery_test.go`:

```go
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
```

- [ ] **Step 2: Run it and see it fail.**

Run: `go test ./internal/autoupdate/ -run TestRecoveryStep`
Expected: build failure, `undefined: Step`, `undefined: StepInterrupted`.

- [ ] **Step 3: Implement.** Create `internal/autoupdate/recovery.go`:

```go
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
```

- [ ] **Step 4: Run and see it pass.**

Run: `go test ./internal/autoupdate/`
Expected: `ok`.

- [ ] **Step 5: Commit.**

```bash
git add internal/autoupdate/recovery.go internal/autoupdate/recovery_test.go
git commit -m "feat(autoupdate): D13 recovery table by phase and the container that exists (W-18 D13)"
```

---

### Task 12: the update and the rollback (D7, D9, D11, D12, D14, D15, D16, D18, D19, D26; T4, T6, T6a, T7, T7a, T8, T9, T11, T16)

**Files:**
- Create: `cmd/launcher/autoupdate.go`, `cmd/launcher/autoupdate_test.go`
- Modify: `cmd/launcher/install_test.go`. The fake gains `hook func(f *fakeRunner, call string)`, which runs after each recorded call so tests can model a container that changes. It also gains `failOnce map[string]error`.

**Interfaces:**
- Consumes: everything from Tasks 3–10; `snapshotAs` (Task 7); `buildContainerSpecs`, `preSwapIngress`, `applyIngress` (existing).
- Produces (package main):
  - `snapctler` interface {`Set(key, value string) error`; `Unset(key string) error`} and `execSnapctl{}`.
  - `autoUpdateStatePath() string` returns `$SNAP_COMMON/auto-update/state.json`, or "" outside a snap.
  - `healthPurpose` (`healthUpdate`, `healthRollback`); `runOpts{AssumeRunning string; SimulateUnhealthy bool}`; `outcome{result autoupdate.Result; message string}`.
  - `updater{cli; cfg; st; statePath; snapctl; out io.Writer; now func() time.Time; precheck func() bool; health func(healthPurpose) autoupdate.Report; opts runOpts}`, built by `newUpdater(cli, cfg, st, opts, out)`.
  - `updater` methods: `check() outcome`, `update(old, candidate string, unpin bool) outcome`, `afterUpdateCheck() outcome`, `abort(why) outcome`, `repin()`, `recreateHA(force bool) (removed bool, err error)`, `rollback(reason) outcome`, `rollbackPath(reason) (outcome, bool)`, `afterRollbackCheck(reason) outcome`, `pruneSnapshots()`, `cleanupImages(candidate)`, `setPhase(autoupdate.Phase)`, `save()`, `progress(format, ...)`, `runningDigest() string` and `checkHealth(healthPurpose) autoupdate.Report`.
  - Progress lines start `auto-update progress: `, never `auto-update: ` (D21).
- Test helpers reused by Tasks 13–15: `auBox(newDigest)`, `newTestUpdater(t, f, cfgJSON, st, healthy)`, `fakeSnapctl`, `inOrder`, `lastIndexOfCall`, `allHealthy`, `snapName`, `auNow`, `keyPullStable`, `keyStopHA`, `keyImagesHA`. Precheck, health checks and snapctl calls are recorded in `f.calls` as `<precheck>`, `<health update|rollback>`, `<snapctl set k=v>` and `<snapctl unset k>`.

Sequence (D12). After the stop, `update` writes each phase to the state file *before* its step:
`stopped` → `stop -t 120` → snapshot → `snapshotted` → (`unpinned`: `snapctl unset` + `cfg.ImageDigest=""`) → `recreating` → `recreateHA(force)` → digest check → `checking` → health.
The `removeWatch` wrapper tells a failure before the `rm` from one after it. A failure before the rm aborts: start HA, re-pin, transient. A failure after it, or a wrong digest, rolls back.
`rollbackPath` saves phase `rolling-back` *before* it prints `rolling back to …`, so stopping the run on that line (device step S24) leaves a state that recovery rolls back from. `TestRollbackLineFollowsTheSavedPhase` pins this. The rollback path pins `image.digest=<old>` *before* the `rm`. It restores `RunRecord.Snapshot` (this run's), never the newest, and recreates with `NoPullIfPresent`.

- [ ] **Step 1: Write the failing tests.** Extend the fake:

```diff
--- a/cmd/launcher/install_test.go
+++ b/cmd/launcher/install_test.go
@@ -125,11 +125,16 @@ type fakeRunner struct {
 	// W-18: Stream fails for a call starting with a key; CombinedOutput answers.
 	streamErrs map[string]error
 	combined   map[string]string
+	hook       func(f *fakeRunner, call string) // after each recorded call (W-18: state that changes)
+	failOnce   map[string]error                 // like streamErrs, for the first matching call only
 }
 
 func (f *fakeRunner) record(args []string) string {
 	k := strings.Join(args, " ")
 	f.calls = append(f.calls, k)
+	if f.hook != nil {
+		f.hook(f, k)
+	}
 	return k
 }
 func (f *fakeRunner) Output(args ...string) (string, error) {
@@ -143,6 +148,12 @@ func (f *fakeRunner) Stream(args ...string) error {
 			return err
 		}
 	}
+	for prefix, err := range f.failOnce {
+		if strings.HasPrefix(k, prefix) {
+			delete(f.failOnce, prefix)
+			return err
+		}
+	}
 	return nil
 }
 
```

Create `cmd/launcher/autoupdate_test.go`:

```go
package main

import (
	"bytes"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/giaever-online-iot/home-assistant/internal/autoupdate"
	"github.com/giaever-online-iot/home-assistant/internal/backup"
	"github.com/giaever-online-iot/home-assistant/internal/docker"
)

const (
	keyPullStable = "pull " + haRegistry + ":stable"
	keyStopHA     = "stop -t 120 homeassistant"
	keyImagesHA   = "images --digests --no-trunc --format {{.ID}} {{.Digest}} " + haRegistry
	snapName      = "auto-update-20261215-031500"
)

var auNow = time.Date(2026, 12, 15, 3, 15, 0, 0, time.UTC)

// fakeSnapctl records snapctl set/unset as "<snapctl …>" markers in the
// docker fake's call list, so tests can order them against docker calls.
type fakeSnapctl struct{ f *fakeRunner }

func (s fakeSnapctl) Set(k, v string) error {
	s.f.calls = append(s.f.calls, "<snapctl set "+k+"="+v+">")
	return nil
}
func (s fakeSnapctl) Unset(k string) error {
	s.f.calls = append(s.f.calls, "<snapctl unset "+k+">")
	return nil
}

// auBox is a host with HA running image sha256:old while
// registry:stable now points at newDigest. Creating HA from a reference
// makes the container report that reference's digest and the run's spec
// hash; rm makes it absent.
func auBox(newDigest string) *fakeRunner {
	f := &fakeRunner{
		outputs: map[string]string{
			keyExistsHA:                            "homeassistant",
			keyHashHA:                              "stale",
			keyHAImageID:                           "sha256:img-old",
			keyRepoDigests("sha256:img-old"):       haRegistry + "@sha256:old",
			keyRepoDigests("sha256:img-cand"):      haRegistry + "@" + newDigest,
			keyRepoDigests(haRegistry + ":stable"): haRegistry + "@" + newDigest,
			keyImagesHA:                            "sha256:img-old sha256:old\nsha256:img-cand " + newDigest + "\nsha256:img-ancient sha256:ancient",
		},
		errs:   map[string]error{},
		checks: map[string]bool{},
	}
	f.hook = func(f *fakeRunner, call string) {
		switch {
		case call == keyRemoveHA:
			f.outputs[keyExistsHA] = ""
			f.errs[keyHAImageID] = errors.New("No such object: homeassistant")
		case strings.HasPrefix(call, prefixRunHA):
			f.outputs[keyExistsHA] = "homeassistant"
			delete(f.errs, keyHAImageID)
			if _, rest, ok := strings.Cut(call, "spec-hash="); ok {
				f.outputs[keyHashHA], _, _ = strings.Cut(rest, " ")
			}
			if strings.HasSuffix(call, ":stable") {
				f.outputs[keyHAImageID] = "sha256:img-cand"
			} else {
				f.outputs[keyHAImageID] = "sha256:img-old"
			}
		}
	}
	return f
}

// newTestUpdater wires an updater to the fake; precheck and the health
// checks leave markers in the call list and answer from healthy.
func newTestUpdater(t *testing.T, f *fakeRunner, cfgJSON string, st autoupdate.State, healthy map[healthPurpose]bool) (*updater, *bytes.Buffer) {
	t.Helper()
	var out bytes.Buffer
	u := &updater{
		cli: docker.NewWithRunner(f), cfg: mustParse(t, cfgJSON), st: st,
		statePath: filepath.Join(t.TempDir(), "state.json"),
		snapctl:   fakeSnapctl{f}, out: &out, now: func() time.Time { return auNow },
		precheck: func() bool { f.calls = append(f.calls, "<precheck>"); return true },
		health: func(p healthPurpose) autoupdate.Report {
			name := map[healthPurpose]string{healthUpdate: "update", healthRollback: "rollback"}[p]
			f.calls = append(f.calls, "<health "+name+">")
			if healthy[p] {
				return autoupdate.Report{Healthy: true, Records: 7, Took: 42 * time.Second}
			}
			return autoupdate.Report{Reason: "no 200 from /manifest.json within 15m0s of the start"}
		},
	}
	return u, &out
}

var allHealthy = map[healthPurpose]bool{healthUpdate: true, healthRollback: true}

// lastIndexOfCall is the last call starting with prefix, or -1.
func lastIndexOfCall(calls []string, prefix string) int {
	for i := len(calls) - 1; i >= 0; i-- {
		if strings.HasPrefix(calls[i], prefix) {
			return i
		}
	}
	return -1
}

// inOrder fails the test unless each prefix first appears after the one
// before it.
func inOrder(t *testing.T, calls []string, prefixes ...string) {
	t.Helper()
	last := -1
	for _, p := range prefixes {
		i := indexOfCall(calls[last+1:], p)
		if i < 0 {
			t.Fatalf("%q missing after call %d; calls:\n%s", p, last, strings.Join(calls, "\n"))
		}
		last += 1 + i
	}
}

const withAddon = `{"addons":{"nodered":{"image":"nodered/node-red:4","ports":{"ui":1880}}}}`

// T6 (D12, D16): pull → pre-check → stop -t 120 → snapshot of the old
// digest → rm → run from registry:stable, no pull after the stop, health;
// no add-on is touched.
func TestUpdateOrder(t *testing.T) {
	f := auBox("sha256:new")
	u, _ := newTestUpdater(t, f, withAddon, autoupdate.State{}, allHealthy)
	got := u.check()
	if got.result != autoupdate.ResultUpdated {
		t.Fatalf("result %v %q, want updated; calls:\n%s", got.result, got.message, strings.Join(f.calls, "\n"))
	}
	inOrder(t, f.calls, keyPullStable, "<precheck>", keyStopHA, prefixSnap, keyRemoveHA, prefixRunHA, "<health update>")
	if !strings.Contains(f.calls[indexOfCall(f.calls, prefixSnap)], `"sha256:old"`) {
		t.Errorf("the snapshot does not record the old digest")
	}
	if run := f.calls[indexOfCall(f.calls, prefixRunHA)]; !strings.HasSuffix(run, haRegistry+":stable") {
		t.Errorf("HA created from %q, want registry:stable", run)
	}
	stop := indexOfCall(f.calls, keyStopHA)
	if i := indexOfCall(f.calls[stop:], "pull "); i >= 0 {
		t.Errorf("a pull after the stop: %q", f.calls[stop+i])
	}
	for _, c := range f.calls {
		if strings.Contains(c, "ha-addon") || strings.Contains(c, "nodered") {
			t.Errorf("an add-on call: %q (D16)", c)
		}
	}
	if u.st.Previous != "sha256:old" || !u.st.Idle() || u.st.AutoPin != "" {
		t.Errorf("state %+v, want previous sha256:old, idle, no pin", u.st)
	}
}

// T6a (D14): with our auto pin, image.digest is unset after the snapshot
// and HA is created from registry:channel, not registry@pin.
func TestUpdateUnpinsOurPin(t *testing.T) {
	f := auBox("sha256:newer")
	st := autoupdate.State{AutoPin: "sha256:old", Bad: &autoupdate.BadDigest{Digest: "sha256:bad", At: auNow}}
	u, _ := newTestUpdater(t, f, `{"image":{"digest":"sha256:old"}}`, st, allHealthy)
	if got := u.check(); got.result != autoupdate.ResultUpdated {
		t.Fatalf("result %v %q, want updated", got.result, got.message)
	}
	inOrder(t, f.calls, keyPullStable, prefixSnap, "<snapctl unset image.digest>", keyRemoveHA, prefixRunHA)
	if run := f.calls[indexOfCall(f.calls, prefixRunHA)]; !strings.HasSuffix(run, haRegistry+":stable") {
		t.Errorf("HA created from %q, want registry:stable (M17)", run)
	}
}

// T7 (D12, D25): a failed snapshot starts HA again, deletes the partials,
// never removes HA, and is transient.
func TestUpdateSnapshotFailure(t *testing.T) {
	f := auBox("sha256:new")
	f.streamErrs = map[string]error{prefixSnap: errors.New("no space left on device")}
	u, _ := newTestUpdater(t, f, `{}`, autoupdate.State{}, allHealthy)
	got := u.check()
	if got.result != autoupdate.ResultTransient {
		t.Fatalf("result %v, want transient", got.result)
	}
	inOrder(t, f.calls, keyStopHA, prefixSnap, strings.Join(backup.RemovePartialArgs(haRegistry+":stable", snapName), " "), keyStartHA)
	if f.count(keyRemoveHA) != 0 {
		t.Errorf("HA was removed after a failed snapshot")
	}
	if !u.st.Idle() {
		t.Errorf("phase %q, want idle", u.st.Phase)
	}
}

// T7a (D12): a recreate failure before the rm starts HA and re-pins; one
// after the rm, or a wrong digest after the recreate, rolls back.
func TestUpdateRecreateFailures(t *testing.T) {
	pinned := autoupdate.State{AutoPin: "sha256:old"}
	t.Run("before rm", func(t *testing.T) {
		f := auBox("sha256:new")
		f.errs[keyHashHA] = errors.New("inspect failed")
		u, _ := newTestUpdater(t, f, `{"image":{"digest":"sha256:old"}}`, pinned, allHealthy)
		if got := u.check(); got.result != autoupdate.ResultTransient {
			t.Fatalf("result %v %q, want transient", got.result, got.message)
		}
		inOrder(t, f.calls, "<snapctl unset image.digest>", keyStartHA, "<snapctl set image.digest=sha256:old>")
		if f.count(keyRemoveHA) != 0 || u.cfg.ImageDigest != "sha256:old" {
			t.Errorf("rm calls %d, cfg digest %q; want no rm and the pin back", f.count(keyRemoveHA), u.cfg.ImageDigest)
		}
	})
	t.Run("run fails after rm", func(t *testing.T) {
		f := auBox("sha256:new")
		f.failOnce = map[string]error{prefixRunHA: errors.New("port in use")}
		u, _ := newTestUpdater(t, f, `{}`, autoupdate.State{}, allHealthy)
		if got := u.check(); got.result != autoupdate.ResultRolledBack {
			t.Fatalf("result %v %q, want rolled back", got.result, got.message)
		}
	})
	t.Run("wrong digest after recreate", func(t *testing.T) {
		f := auBox("sha256:new")
		f.outputs[keyRepoDigests("sha256:img-cand")] = haRegistry + "@sha256:other"
		u, _ := newTestUpdater(t, f, `{}`, autoupdate.State{}, allHealthy)
		if got := u.check(); got.result != autoupdate.ResultRolledBack {
			t.Fatalf("result %v %q, want rolled back", got.result, got.message)
		}
		if n := strings.Count(strings.Join(f.calls, "\n"), "<health update>"); n != 0 {
			t.Errorf("the wrong image was health-checked")
		}
	})
}

// T8 (D14, D26): unhealthy → pin before rm, restore this run's snapshot
// (not the newest), create from registry@old with no pull; bad recorded.
func TestUnhealthyRollsBack(t *testing.T) {
	f := auBox("sha256:new")
	f.outputs[strings.Join(backup.ListArgs(haRegistry+"@sha256:old"), " ")] = snapName + ".tar.gz\nmanual-20261215-040000.tar.gz\n"
	u, _ := newTestUpdater(t, f, `{}`, autoupdate.State{}, map[healthPurpose]bool{healthRollback: true})
	got := u.check()
	if got.result != autoupdate.ResultRolledBack {
		t.Fatalf("result %v %q, want rolled back", got.result, got.message)
	}
	pin := indexOfCall(f.calls, "<snapctl set image.digest=sha256:old>")
	rm := lastIndexOfCall(f.calls, keyRemoveHA)
	if pin < 0 || pin > rm {
		t.Errorf("pin at %d, last rm at %d: the pin must come first (M16)", pin, rm)
	}
	restore := strings.Join(backup.RestoreArgs("homeassistant-config", haRegistry+"@sha256:old", snapName), " ")
	inOrder(t, f.calls, "<health update>", "<snapctl set image.digest=sha256:old>", restore, prefixRunHA, "<health rollback>")
	if run := f.calls[lastIndexOfCall(f.calls, prefixRunHA)]; !strings.HasSuffix(run, haRegistry+"@sha256:old") {
		t.Errorf("rollback created HA from %q, want registry@sha256:old", run)
	}
	stop := indexOfCall(f.calls, keyStopHA)
	if i := indexOfCall(f.calls[stop:], "pull "); i >= 0 {
		t.Errorf("a pull during the rollback: %q", f.calls[stop+i])
	}
	if u.st.AutoPin != "sha256:old" || u.st.Bad == nil || u.st.Bad.Digest != "sha256:new" || !u.st.Idle() {
		t.Errorf("state %+v, want autoPin old, bad new, idle", u.st)
	}
}

// phaseAtLine records the saved phase when a progress line containing
// marker is written.
type phaseAtLine struct {
	marker, path string
	seen         autoupdate.Phase
	hit          bool
}

func (w *phaseAtLine) Write(p []byte) (int, error) {
	if !w.hit && bytes.Contains(p, []byte(w.marker)) {
		st, _ := autoupdate.Load(w.path)
		w.seen, w.hit = st.Phase, true
	}
	return len(p), nil
}

// D13, device step S24: "rolling back to" is printed only once phase
// rolling-back is saved, so stopping the run on that line leaves a state
// recovery rolls back from.
func TestRollbackLineFollowsTheSavedPhase(t *testing.T) {
	f := auBox("sha256:new")
	u, _ := newTestUpdater(t, f, `{}`, autoupdate.State{}, map[healthPurpose]bool{healthRollback: true})
	w := &phaseAtLine{marker: "rolling back to", path: u.statePath}
	u.out = w
	u.check()
	if !w.hit || w.seen != autoupdate.PhaseRollingBack {
		t.Errorf("at the \"rolling back to\" line the saved phase is %q (printed %v), want rolling-back", w.seen, w.hit)
	}
}

// T9 (D15): an unhealthy rollback suspends, with no docker call after it.
func TestUnhealthyRollbackSuspends(t *testing.T) {
	f := auBox("sha256:new")
	u, _ := newTestUpdater(t, f, `{}`, autoupdate.State{}, nil)
	got := u.check()
	if got.result != autoupdate.ResultSuspended || !u.st.Suspended {
		t.Fatalf("result %v, suspended %v; want suspended", got.result, u.st.Suspended)
	}
	if last := f.calls[len(f.calls)-1]; last != "<health rollback>" {
		t.Errorf("calls after the failed rollback check, last %q", last)
	}
}

// T11 (D19, M24): image cleanup after every run that pulled, never after a
// stage-1 skip; snapshot retention after a successful update only.
func TestCleanupCallSites(t *testing.T) {
	cases := []struct {
		name      string
		candidate string
		cfg       string
		st        autoupdate.State
		precheck  bool
		healthy   map[healthPurpose]bool
		result    autoupdate.Result
		cleanup   bool
	}{
		{"up to date", "sha256:old", `{}`, autoupdate.State{}, true, allHealthy, autoupdate.ResultUpToDate, true},
		{"bad candidate", "sha256:new", `{}`, autoupdate.State{Bad: &autoupdate.BadDigest{Digest: "sha256:new"}}, true, allHealthy, autoupdate.ResultSkipped, true},
		{"pre-check fails", "sha256:new", `{}`, autoupdate.State{}, false, allHealthy, autoupdate.ResultSkipped, true},
		{"updated", "sha256:new", `{}`, autoupdate.State{}, true, allHealthy, autoupdate.ResultUpdated, true},
		{"rolled back", "sha256:new", `{}`, autoupdate.State{}, true, map[healthPurpose]bool{healthRollback: true}, autoupdate.ResultRolledBack, true},
		{"user pin (stage 1)", "sha256:new", `{"image":{"digest":"sha256:user"}}`, autoupdate.State{}, true, allHealthy, autoupdate.ResultSkipped, false},
	}
	for _, tc := range cases {
		f := auBox(tc.candidate)
		u, _ := newTestUpdater(t, f, tc.cfg, tc.st, tc.healthy)
		pre := tc.precheck
		u.precheck = func() bool { return pre }
		got := u.check()
		if got.result != tc.result {
			t.Errorf("%s: result %v %q, want %v", tc.name, got.result, got.message, tc.result)
			continue
		}
		listed := f.count(keyImagesHA) > 0
		if listed != tc.cleanup {
			t.Errorf("%s: image cleanup ran = %v, want %v", tc.name, listed, tc.cleanup)
		}
		if tc.cleanup && f.count("image rm sha256:img-ancient") != 1 {
			t.Errorf("%s: the image outside {running, candidate, previous} was not removed", tc.name)
		}
		if f.count("image rm sha256:img-old") != 0 && tc.result != autoupdate.ResultUpdated {
			t.Errorf("%s: removed the running image", tc.name)
		}
		if !tc.cleanup && f.count("pull ") != 0 {
			t.Errorf("%s: pulled after a stage-1 skip", tc.name)
		}
	}
}

// T11 (D18): after a successful update, auto-update-* beyond keep are
// deleted; manual-*, pre-update-* and partials stay.
func TestUpdatePrunesSnapshots(t *testing.T) {
	f := auBox("sha256:new")
	f.outputs[strings.Join(backup.ListArgs(haRegistry+":stable"), " ")] = strings.Join([]string{
		"auto-update-20261201-030000.tar.gz", "auto-update-20261201-030000.image",
		"auto-update-20261205-030000.tar.gz", "auto-update-20261205-030000.image",
		"auto-update-20261210-030000.tar.gz", "auto-update-20261210-030000.image",
		snapName + ".tar.gz", snapName + ".image",
		"manual-20261101-120000.tar.gz", "pre-update-20261102-120000.tar.gz",
	}, "\n")
	u, _ := newTestUpdater(t, f, `{}`, autoupdate.State{}, allHealthy)
	if got := u.check(); got.result != autoupdate.ResultUpdated {
		t.Fatalf("result %v", got.result)
	}
	want := strings.Join(backup.DeleteArgs(haRegistry+":stable", []string{"auto-update-20261201-030000.tar.gz", "auto-update-20261201-030000.image"}), " ")
	if f.count(want) != 1 {
		t.Errorf("want exactly the oldest auto-update snapshot deleted; calls:\n%s", strings.Join(f.calls, "\n"))
	}
}

// T16 (D7): --assume-running changes only decide's running digest: the
// snapshot and the rollback pin use the real one.
func TestAssumeRunning(t *testing.T) {
	f := auBox("sha256:old") // stable == running: up to date without the flag
	u, _ := newTestUpdater(t, f, `{}`, autoupdate.State{}, map[healthPurpose]bool{healthRollback: true})
	u.opts = runOpts{AssumeRunning: "sha256:0000000000000000000000000000000000000000000000000000000000000000"}
	got := u.check()
	if got.result != autoupdate.ResultRolledBack {
		t.Fatalf("result %v %q, want the update path (rolled back here)", got.result, got.message)
	}
	if !strings.Contains(f.calls[indexOfCall(f.calls, prefixSnap)], `"sha256:old"`) || u.st.AutoPin != "sha256:old" {
		t.Errorf("snapshot/pin must use the real running digest sha256:old; autoPin %q", u.st.AutoPin)
	}
}

// T16 (D7): --simulate-unhealthy fails only the post-update check: the
// pre-check runs, and the rollback is checked for real.
func TestSimulateUnhealthy(t *testing.T) {
	f := auBox("sha256:new")
	u, _ := newTestUpdater(t, f, `{}`, autoupdate.State{}, allHealthy)
	u.opts = runOpts{SimulateUnhealthy: true}
	got := u.check()
	if got.result != autoupdate.ResultRolledBack {
		t.Fatalf("result %v %q, want rolled back", got.result, got.message)
	}
	if f.count("<precheck>") != 1 || f.count("<health update>") != 0 || f.count("<health rollback>") != 1 {
		t.Errorf("precheck %d, update check %d, rollback check %d; want 1, 0 (simulated), 1",
			f.count("<precheck>"), f.count("<health update>"), f.count("<health rollback>"))
	}
}
```

- [ ] **Step 2: Run them and see them fail.**

Run: `go test ./cmd/launcher/ -run 'Update|Rollback|Cleanup|Assume|Simulate'`
Expected: build failure, `undefined: healthPurpose`, `undefined: updater`.

- [ ] **Step 3: Implement.** Create `cmd/launcher/autoupdate.go`:

```go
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

func (u *updater) runningDigest() string {
	d, err := u.cli.ContainerRepoDigest(dockerargs.ContainerName, u.cfg.ImageRegistry)
	if err != nil {
		return ""
	}
	return d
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
	running := u.runningDigest()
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
	if err := snapshotAs(u.cli, u.cfg, name, old); err != nil {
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
	if got := u.runningDigest(); got != candidate {
		return u.rollback(fmt.Sprintf("the new container runs %q, not the candidate %s", got, candidate))
	}
	u.setPhase(autoupdate.PhaseChecking)
	return u.afterUpdateCheck()
}

// afterUpdateCheck health-checks the candidate: success, or rollback.
func (u *updater) afterUpdateCheck() outcome {
	u.progress("health check (up to 15 min to the first 200, then a 2 min settle)")
	rep := u.checkHealth(healthUpdate)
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
		u.repin()
	}
	u.setPhase(autoupdate.PhaseIdle)
	return outcome{autoupdate.ResultTransient, why + "; Home Assistant was started again on the old image; retrying next tick"}
}

// repin sets image.digest back to the run's old digest, in snapd and in
// the loaded config.
func (u *updater) repin() {
	old := u.st.Run.Old
	if err := u.snapctl.Set("image.digest", old); err != nil {
		u.progress("warning: snapctl set image.digest=%s failed: %v", old, err)
	}
	u.cfg.ImageDigest = old
	u.st.AutoPin = old
	u.save()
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
	if _, err := applyIngress(u.cli, u.cfg, false, u.out); err != nil {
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
	u.repin()
	if exists, _ := u.cli.Exists(dockerargs.ContainerName); exists {
		if err := u.cli.Remove(dockerargs.ContainerName); err != nil {
			return u.rollbackFailed("removing Home Assistant", err), false
		}
	}
	oldImage := u.cfg.ImageRegistry + "@" + rec.Old
	if err := u.cli.Run(backup.RestoreArgs(dockerargs.ConfigSource(u.cfg), oldImage, rec.Snapshot)); err != nil {
		return u.rollbackFailed("restoring "+rec.Snapshot, err), false
	}
	if _, err := u.recreateHA(false); err != nil {
		return u.rollbackFailed("creating Home Assistant from "+oldImage, err), false
	}
	u.setPhase(autoupdate.PhaseRollbackChecking)
	return outcome{}, true
}

// rollbackFailed leaves the phase at rolling-back: the daemon or the next
// tick redoes the (idempotent) rollback path (D13).
func (u *updater) rollbackFailed(step string, err error) outcome {
	return outcome{autoupdate.ResultTransient, fmt.Sprintf("rollback: %s failed (%v); the rollback is retried by the daemon or the next tick", step, err)}
}

// afterRollbackCheck is the post-rollback health check (never simulated):
// rolled back, or suspended (D15) with no further docker call.
func (u *updater) afterRollbackCheck(reason string) outcome {
	rec := *u.st.Run
	rep := u.checkHealth(healthRollback)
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
func (u *updater) cleanupImages(candidate string) {
	images, err := u.cli.RepoImages(u.cfg.ImageRegistry)
	if err != nil {
		u.progress("warning: listing images: %v", err)
		return
	}
	for _, id := range autoupdate.ImagesToRemove(images, u.runningDigest(), candidate, u.st.Previous) {
		if err := u.cli.RemoveImage(id); err != nil {
			u.progress("note: image %s not removed: %v", id, err)
		}
	}
}
```

- [ ] **Step 4: Run and see it pass.**

Run: `gofmt -w cmd/launcher && go vet ./cmd/launcher/ && go test ./cmd/launcher/`
Expected: `ok`.

- [ ] **Step 5: Commit.**

```bash
git add cmd/launcher/autoupdate.go cmd/launcher/autoupdate_test.go cmd/launcher/install_test.go
git commit -m "feat(launcher): auto-update run: backup first, HA-only recreate, health, rollback (W-18 D7, D9, D11, D12, D14–D16, D18, D19, D26)"
```

---

### Task 13: recovery for the tick and the daemon; the daemon takes the lock first (D13, D17, T10, T10a, T12)

**Files:**
- Create: `cmd/launcher/autoupdate_recover.go`, `cmd/launcher/autoupdate_recover_test.go`
- Modify: `cmd/launcher/main.go`. It gets `reconcileSetWith(cli, cfg, force, haNoPull)`, and `reconcileSet` delegates to it. It gets `daemonDeps` + `daemonSequence`, and `runDaemon()` takes no parameters and is dispatched *before* `loadConfig`. It gets `lockPath()` and imports `internal/lock`.

**Interfaces:**
- Consumes: Tasks 4, 11, 12.
- Produces: `actor` (`actorTick`, `actorDaemon`); `(*updater).recover(actor) outcome`; `(*updater).startIfStopped()`; `daemonRecover(cli, cfg, sc snapctler, statePath string, out io.Writer) (config.Config, bool)`, whose bool is "HA spec skips the pull"; `reconcileSetWith(cli, cfg, force, haNoPull bool) ([]reconcile.Result, error)`; `daemonDeps{acquire, loadConfig, prepare, reconcile, follow}`; `daemonSequence(daemonDeps) error`; `lockPath() string`. Test helpers reused by Task 14: `recRun`, `inPhase(phase, rec)`, `haIs(f, which)`.

What each side does per `Step` (D13). The daemon never health-checks: its updater's `health` panics, so a test would catch it.

| Step | Tick | Daemon |
|---|---|---|
| Interrupted | rm partials, re-pin if unpinned, idle, "interrupted" | nothing; its reconcile starts the stopped HA |
| RepinIdle | re-pin if unpinned, idle | the same, before its reconcile |
| CheckUpdate | start if stopped, phase checking, health → success / rollback | nothing; its reconcile starts it |
| Rollback | rollback path, then the post-rollback check | rollback path only (phase rollback-checking) |
| CheckRollback | start if stopped, health → rolled back / suspended | nothing |

- [ ] **Step 1: Write the failing tests.** Create `cmd/launcher/autoupdate_recover_test.go`:

```go
package main

import (
	"bytes"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/giaever-online-iot/home-assistant/internal/autoupdate"
	"github.com/giaever-online-iot/home-assistant/internal/backup"
	"github.com/giaever-online-iot/home-assistant/internal/config"
	"github.com/giaever-online-iot/home-assistant/internal/docker"
	"github.com/giaever-online-iot/home-assistant/internal/dockerargs"
)

var recRun = autoupdate.RunRecord{Old: "sha256:old", Candidate: "sha256:new", Snapshot: snapName}

func inPhase(p autoupdate.Phase, rec autoupdate.RunRecord) autoupdate.State {
	r := rec
	return autoupdate.State{Phase: p, Run: &r}
}

// haIs puts the fake's HA container on the candidate, or makes it absent;
// auBox starts it on the old image.
func haIs(f *fakeRunner, which string) {
	switch which {
	case "candidate":
		f.outputs[keyHAImageID] = "sha256:img-cand"
	case "absent":
		f.outputs[keyExistsHA] = ""
		f.errs[keyHAImageID] = errors.New("No such object: homeassistant")
	}
}

// T10 (D13): tick recovery, one case per table row.
func TestTickRecovery(t *testing.T) {
	restore := strings.Join(backup.RestoreArgs("homeassistant-config", haRegistry+"@sha256:old", snapName), " ")
	unpinned := recRun
	unpinned.Unpinned = true
	same := autoupdate.RunRecord{Old: "sha256:old", Candidate: "sha256:old", Snapshot: snapName}
	cases := []struct {
		name    string
		st      autoupdate.State
		ha      string // old, candidate, absent
		healthy map[healthPurpose]bool
		result  autoupdate.Result
		has     []string // calls that must appear, in order
		hasNot  []string
	}{
		{"stopped: partials deleted, no rollback", inPhase(autoupdate.PhaseStopped, recRun), "old", allHealthy, autoupdate.ResultInterrupted,
			[]string{strings.Join(backup.RemovePartialArgs(haRegistry+":stable", snapName), " ")}, []string{keyRemoveHA, "<health"}},
		{"snapshotted + unpinned: re-pin", inPhase(autoupdate.PhaseSnapshotted, unpinned), "old", allHealthy, autoupdate.ResultInterrupted,
			[]string{"<snapctl set image.digest=sha256:old>"}, []string{keyRemoveHA, "<health"}},
		{"unpinned + old present: re-pin, nothing else", inPhase(autoupdate.PhaseUnpinned, unpinned), "old", allHealthy, autoupdate.ResultInterrupted,
			[]string{"<snapctl set image.digest=sha256:old>"}, []string{keyRemoveHA, "<health", restore}},
		{"recreating + candidate + unhealthy: rollback to the recorded snapshot", inPhase(autoupdate.PhaseRecreating, recRun), "candidate", map[healthPurpose]bool{healthRollback: true}, autoupdate.ResultRolledBack,
			[]string{"<health update>", "<snapctl set image.digest=sha256:old>", keyRemoveHA, restore, "<health rollback>"}, nil},
		{"checking + candidate + healthy: success", inPhase(autoupdate.PhaseChecking, recRun), "candidate", allHealthy, autoupdate.ResultUpdated,
			[]string{"<health update>"}, []string{keyRemoveHA}},
		{"checking + absent: rollback path", inPhase(autoupdate.PhaseChecking, recRun), "absent", allHealthy, autoupdate.ResultRolledBack,
			[]string{"<snapctl set image.digest=sha256:old>", restore, prefixRunHA, "<health rollback>"}, []string{"<health update>"}},
		{"rolling-back: pin and restore again", inPhase(autoupdate.PhaseRollingBack, recRun), "candidate", allHealthy, autoupdate.ResultRolledBack,
			[]string{"<snapctl set image.digest=sha256:old>", keyRemoveHA, restore, prefixRunHA, "<health rollback>"}, []string{"<health update>"}},
		{"rollback-checking + unhealthy: suspend", inPhase(autoupdate.PhaseRollbackChecking, recRun), "old", nil, autoupdate.ResultSuspended,
			[]string{"<health rollback>"}, []string{keyRemoveHA}},
		{"rollback-checking + absent: rollback path again (reviewer note 2)", inPhase(autoupdate.PhaseRollbackChecking, recRun), "absent", allHealthy, autoupdate.ResultRolledBack,
			[]string{"<snapctl set image.digest=sha256:old>", restore, prefixRunHA, "<health rollback>"}, nil},
		{"rehearsal old == candidate: the health check runs (reviewer note 1)", inPhase(autoupdate.PhaseRecreating, same), "old", allHealthy, autoupdate.ResultUpdated,
			[]string{"<health update>"}, []string{keyRemoveHA}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := auBox("sha256:new")
			haIs(f, tc.ha)
			u, _ := newTestUpdater(t, f, `{}`, tc.st, tc.healthy)
			got := u.recover(actorTick)
			if got.result != tc.result {
				t.Fatalf("result %v %q, want %v; calls:\n%s", got.result, got.message, tc.result, strings.Join(f.calls, "\n"))
			}
			if len(tc.has) > 0 {
				inOrder(t, f.calls, tc.has...)
			}
			for _, c := range tc.hasNot {
				if indexOfCall(f.calls, c) >= 0 {
					t.Errorf("unexpected %q; calls:\n%s", c, strings.Join(f.calls, "\n"))
				}
			}
			if f.count("pull ") != 0 {
				t.Errorf("recovery pulled")
			}
			if !u.st.Idle() {
				t.Errorf("phase %q after recovery, want idle", u.st.Phase)
			}
			if tc.name == "unpinned + old present: re-pin, nothing else" && u.st.Bad != nil {
				t.Errorf("a candidate that never ran was recorded as bad")
			}
		})
	}
}

// daemonBox is auBox with a state file in the given phase; it returns the
// fake, the state path and the daemon's start config.
func daemonBox(t *testing.T, st autoupdate.State, ha string, cfgJSON string) (*fakeRunner, string, config.Config) {
	t.Helper()
	f := auBox("sha256:new")
	haIs(f, ha)
	path := filepath.Join(t.TempDir(), "state.json")
	if err := autoupdate.Save(path, st); err != nil {
		t.Fatal(err)
	}
	return f, path, mustParse(t, cfgJSON)
}

// daemonStart is the daemon's D13 recovery followed by its start reconcile.
func daemonStart(t *testing.T, f *fakeRunner, path string, cfg config.Config) config.Config {
	t.Helper()
	cli := docker.NewWithRunner(f)
	var out bytes.Buffer
	cfg, noPull := daemonRecover(cli, cfg, fakeSnapctl{f}, path, &out)
	if _, err := reconcileSetWith(cli, cfg, false, noPull); err != nil {
		t.Fatal(err)
	}
	return cfg
}

// T10a (D13, D26): the daemon on phase rolling-back, or recreating with HA
// absent: pin, rm, restore, create from registry@old, never a pull and
// never a create from registry:channel.
func TestDaemonRecoveryRollsBackWithoutPull(t *testing.T) {
	for _, tc := range []struct {
		phase autoupdate.Phase
		ha    string
	}{{autoupdate.PhaseRollingBack, "candidate"}, {autoupdate.PhaseRecreating, "absent"}} {
		f, path, cfg := daemonBox(t, inPhase(tc.phase, recRun), tc.ha, `{}`)
		cfg = daemonStart(t, f, path, cfg)
		if cfg.ImageDigest != "sha256:old" {
			t.Errorf("%s: cfg digest %q, want sha256:old", tc.phase, cfg.ImageDigest)
		}
		inOrder(t, f.calls, "<snapctl set image.digest=sha256:old>", strings.Join(backup.RestoreArgs("homeassistant-config", haRegistry+"@sha256:old", snapName), " "), prefixRunHA)
		if f.count("pull ") != 0 {
			t.Errorf("%s: the daemon pulled (M15/M19)", tc.phase)
		}
		for _, c := range f.calls {
			if strings.HasPrefix(c, prefixRunHA) && strings.HasSuffix(c, ":stable") {
				t.Errorf("%s: HA created from the floating tag", tc.phase)
			}
		}
		st, _ := autoupdate.Load(path)
		if st.Phase != autoupdate.PhaseRollbackChecking {
			t.Errorf("%s: phase %q, want rollback-checking (the tick checks)", tc.phase, st.Phase)
		}
	}
}

// T10a (D26, M15b): the daemon's own reconcile creates HA without a pull.
// The restore fails once, so the rollback path stops with HA removed; the
// daemon's start reconcile must then create HA from the local
// registry@old, not pull it (the registry may be what is broken).
func TestDaemonReconcileCreatesWithoutPull(t *testing.T) {
	f, path, cfg := daemonBox(t, inPhase(autoupdate.PhaseRollingBack, recRun), "candidate", `{}`)
	restore := strings.Join(backup.RestoreArgs("homeassistant-config", haRegistry+"@sha256:old", snapName), " ")
	f.failOnce = map[string]error{restore: errors.New("no space left on device")}
	daemonStart(t, f, path, cfg)
	if n := f.count(prefixRunHA); n != 1 {
		t.Fatalf("HA created %d times, want once by the daemon's reconcile; calls:\n%s", n, strings.Join(f.calls, "\n"))
	}
	if run := f.calls[indexOfCall(f.calls, prefixRunHA)]; !strings.HasSuffix(run, haRegistry+"@sha256:old") {
		t.Errorf("HA created from %q, want registry@sha256:old", run)
	}
	if f.count("pull ") != 0 {
		t.Errorf("the daemon's reconcile pulled; calls:\n%s", strings.Join(f.calls, "\n"))
	}
	if st, _ := autoupdate.Load(path); st.Phase != autoupdate.PhaseRollingBack {
		t.Errorf("phase %q, want rolling-back (the tick redoes the rollback)", st.Phase)
	}
}

// T10a (R1, M25): phase unpinned with the old container present → re-pin
// before the reconcile, which then pulls, removes and runs nothing.
func TestDaemonRecoveryRepinsOldContainer(t *testing.T) {
	unpinned := recRun
	unpinned.Unpinned = true
	f, path, cfg := daemonBox(t, inPhase(autoupdate.PhaseUnpinned, unpinned), "old", `{}`)
	pinned := cfg
	pinned.ImageDigest = "sha256:old"
	f.outputs[keyHashHA] = dockerargs.SpecHash(pinned) // the old container was created pinned
	f.outputs["inspect -f {{.State.Running}} homeassistant"] = "true"
	daemonStart(t, f, path, cfg)
	if indexOfCall(f.calls, "<snapctl set image.digest=sha256:old>") < 0 {
		t.Fatal("no re-pin")
	}
	for _, p := range []string{"pull ", keyRemoveHA, prefixRunHA} {
		if n := f.count(p); n != 0 {
			t.Errorf("%q called %d times, want 0; calls:\n%s", p, n, strings.Join(f.calls, "\n"))
		}
	}
	if st, _ := autoupdate.Load(path); !st.Idle() {
		t.Errorf("phase %q, want idle", st.Phase)
	}
}

// T10a (D13): phase checking with the candidate running → a plain
// reconcile, no health check (daemonRecover's would panic), phase kept.
func TestDaemonRecoveryLeavesCheckToTheTick(t *testing.T) {
	f, path, cfg := daemonBox(t, inPhase(autoupdate.PhaseChecking, recRun), "candidate", `{}`)
	f.outputs[keyHashHA] = dockerargs.SpecHash(cfg)
	daemonStart(t, f, path, cfg)
	if f.count(keyRemoveHA) != 0 || f.count("pull ") != 0 {
		t.Errorf("the daemon touched the candidate; calls:\n%s", strings.Join(f.calls, "\n"))
	}
	if st, _ := autoupdate.Load(path); st.Phase != autoupdate.PhaseChecking {
		t.Errorf("phase %q, want checking", st.Phase)
	}
}

// T12 (D17, M10, M21): the daemon takes the lock before loading the config
// and releases it before following the logs.
func TestDaemonLockOrder(t *testing.T) {
	var order []string
	step := func(s string) { order = append(order, s) }
	err := daemonSequence(daemonDeps{
		acquire:    func() (func(), error) { step("acquire"); return func() { step("release") }, nil },
		loadConfig: func() (config.Config, error) { step("load"); return config.Config{}, nil },
		prepare:    func(c config.Config) (config.Config, bool) { step("prepare"); return c, false },
		reconcile:  func(config.Config, bool) error { step("reconcile"); return nil },
		follow:     func() error { step("follow"); return nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(order, ","); got != "acquire,load,prepare,reconcile,release,follow" {
		t.Errorf("order %s, want acquire,load,prepare,reconcile,release,follow", got)
	}
}

// D17: a failed start reconcile still releases the lock (systemd restarts
// the daemon; the lock must not outlive it in the meantime).
func TestDaemonReleasesOnError(t *testing.T) {
	released := false
	_ = daemonSequence(daemonDeps{
		acquire:    func() (func(), error) { return func() { released = true }, nil },
		loadConfig: func() (config.Config, error) { return config.Config{}, nil },
		prepare:    func(c config.Config) (config.Config, bool) { return c, false },
		reconcile:  func(config.Config, bool) error { return errors.New("HA failed") },
		follow:     func() error { t.Error("followed logs after a failed reconcile"); return nil },
	})
	if !released {
		t.Error("lock not released after a failed reconcile")
	}
}
```

- [ ] **Step 2: Run them and see them fail.**

Run: `go test ./cmd/launcher/ -run 'Recovery|Daemon'`
Expected: build failure, `u.recover undefined (type *updater has no field or method recover)`, `undefined: actorTick`.

- [ ] **Step 3: Implement.** Create `cmd/launcher/autoupdate_recover.go`:

```go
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
	exists, _ := u.cli.Exists(dockerargs.ContainerName)
	digest := ""
	if exists {
		digest = u.runningDigest()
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
			u.repin()
		}
		u.setPhase(autoupdate.PhaseIdle)
		return outcome{autoupdate.ResultInterrupted, fmt.Sprintf(interruptedMsg, rec.Old)}
	case autoupdate.StepRepinIdle:
		if rec.Unpinned {
			u.repin() // before any reconcile: the spec hash then matches the old container (R1)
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
// reconcile during a non-idle phase does. It never health-checks.
func daemonRecover(cli *docker.Client, cfg config.Config, sc snapctler, statePath string, out io.Writer) (config.Config, bool) {
	if statePath == "" {
		return cfg, false
	}
	st, err := autoupdate.Load(statePath)
	if err != nil {
		fmt.Fprintf(out, "warning: auto-update state: %v\n", err)
		return cfg, false
	}
	if st.Idle() {
		return cfg, false
	}
	u := &updater{
		cli: cli, cfg: cfg, st: st, statePath: statePath, snapctl: sc, out: out, now: time.Now,
		health: func(healthPurpose) autoupdate.Report {
			panic("the daemon never health-checks (D13)")
		},
	}
	if o := u.recover(actorDaemon); o.message != "" {
		u.progress("daemon: %s", o.message)
	}
	return u.cfg, true
}
```

Then `main.go`:

```diff
--- a/cmd/launcher/main.go
+++ b/cmd/launcher/main.go
@@ -19,6 +19,7 @@ import (
 	"github.com/giaever-online-iot/home-assistant/internal/config"
 	"github.com/giaever-online-iot/home-assistant/internal/docker"
 	"github.com/giaever-online-iot/home-assistant/internal/dockerargs"
+	"github.com/giaever-online-iot/home-assistant/internal/lock"
 	"github.com/giaever-online-iot/home-assistant/internal/reconcile"
 )
 
@@ -221,6 +222,10 @@ func run(cmd string) error {
 	if cmd == "prune-config" {
 		return runPruneConfig()
 	}
+	// The daemon takes the lock before it loads the config (D17).
+	if cmd == "daemon" {
+		return runDaemon()
+	}
 	cfg, err := loadConfig()
 	if err != nil {
 		return err
@@ -233,8 +238,6 @@ func run(cmd string) error {
 	requireDocker()
 	cli := docker.New(dockerBin())
 	switch cmd {
-	case "daemon":
-		return runDaemon(cli, cfg)
 	case "reconcile":
 		return applyReconcile(cli, cfg, false)
 	case "update":
@@ -294,6 +297,12 @@ func runValidate(cfg config.Config) error {
 // even attempted; per-container outcomes are otherwise returned in results
 // for the caller to interpret (CLI: join into one error; daemon: HA-only).
 func reconcileSet(cli *docker.Client, cfg config.Config, force bool) ([]reconcile.Result, error) {
+	return reconcileSetWith(cli, cfg, force, false)
+}
+
+// reconcileSetWith is reconcileSet with HA's NoPullIfPresent (W-18 D26):
+// the daemon sets it while an auto-update run is unfinished.
+func reconcileSetWith(cli *docker.Client, cfg config.Config, force, haNoPull bool) ([]reconcile.Result, error) {
 	warnings, err := cfg.Validate()
 	for _, w := range warnings {
 		fmt.Fprintln(os.Stderr, "warning:", w)
@@ -314,6 +323,7 @@ func reconcileSet(cli *docker.Client, cfg config.Config, force bool) ([]reconcil
 	for i := range specs {
 		if specs[i].Name == dockerargs.ContainerName {
 			specs[i].BeforeSwap = func() { preSwapIngress(cli, cfg, os.Stderr) }
+			specs[i].NoPullIfPresent = haNoPull
 		}
 	}
 	results := reconcile.Set(cli, specs, force)
@@ -410,34 +420,102 @@ func runRollback(cli *docker.Client, cfg config.Config) error {
 	return applyReconcile(cli, cfg, true)
 }
 
-// runDaemon must not crash-loop over a broken add-on: only a fatal reconcile
-// error or HA's own container error is returned. Add-on-only failures are
-// logged and left for the next reconcile — a broken add-on image can never
-// block HA or stop log-following (systemd would otherwise flap the service).
-func runDaemon(cli *docker.Client, cfg config.Config) error {
-	daemonStart := time.Now()
-	results, err := reconcileSet(cli, cfg, false)
+// daemonDeps are the daemon's start steps, injectable so the order is
+// testable (W-18 T12).
+type daemonDeps struct {
+	acquire    func() (release func(), err error)
+	loadConfig func() (config.Config, error)
+	prepare    func(cfg config.Config) (config.Config, bool) // docker check + D13 recovery
+	reconcile  func(cfg config.Config, haNoPull bool) error
+	follow     func() error
+}
+
+// daemonSequence takes the lock (blocking) before it loads the config, so
+// it reconciles against a digest a rollback just pinned; it releases the
+// lock right after the start reconcile, before following logs for days
+// (D17).
+func daemonSequence(d daemonDeps) error {
+	release, err := d.acquire()
 	if err != nil {
 		return err
 	}
-	if err := haResultErr(results); err != nil {
+	released := false
+	defer func() {
+		if !released {
+			release()
+		}
+	}()
+	cfg, err := d.loadConfig()
+	if err != nil {
 		return err
 	}
-	for _, r := range results {
-		if r.Err != nil && r.Name != dockerargs.ContainerName {
-			fmt.Fprintf(os.Stderr, "warning: reconcile %s: %v — will retry on next reconcile\n", r.Name, r.Err)
-		}
+	cfg, noPull := d.prepare(cfg)
+	if err := d.reconcile(cfg, noPull); err != nil {
+		return err
 	}
-	cursor := logsCursorPath()
-	sigs := make(chan os.Signal, 1)
-	signal.Notify(sigs, syscall.SIGTERM, syscall.SIGINT)
-	go func() {
-		<-sigs
-		// First, before anything that can be slow or lose the exit race
-		// (D16; W-10 owns the rest of this handler and keeps this line first).
-		writeCursor(cursor, time.Now())
-		_ = cli.Stop(dockerargs.ContainerName)
-		os.Exit(0)
-	}()
-	return followHALogs(cli, cursor, daemonStart, time.Now)
+	release()
+	released = true
+	return d.follow()
+}
+
+// runDaemon must not crash-loop over a broken add-on: only a fatal reconcile
+// error or HA's own container error is returned. Add-on-only failures are
+// logged and left for the next reconcile — a broken add-on image can never
+// block HA or stop log-following (systemd would otherwise flap the service).
+func runDaemon() error {
+	daemonStart := time.Now()
+	var cli *docker.Client
+	return daemonSequence(daemonDeps{
+		acquire: func() (func(), error) {
+			l, err := lock.Acquire(lockPath(), "daemon", time.Now(), func(h lock.Holder) {
+				fmt.Fprintf(os.Stderr, "daemon: waiting for %s (running since %s) before reconciling\n", h, h.Since.Local().Format("15:04"))
+			})
+			return func() { l.Release() }, err
+		},
+		loadConfig: loadConfig,
+		prepare: func(cfg config.Config) (config.Config, bool) {
+			requireDocker()
+			cli = docker.New(dockerBin())
+			return daemonRecover(cli, cfg, execSnapctl{}, autoUpdateStatePath(), os.Stdout)
+		},
+		reconcile: func(cfg config.Config, haNoPull bool) error {
+			results, err := reconcileSetWith(cli, cfg, false, haNoPull)
+			if err != nil {
+				return err
+			}
+			if err := haResultErr(results); err != nil {
+				return err
+			}
+			for _, r := range results {
+				if r.Err != nil && r.Name != dockerargs.ContainerName {
+					fmt.Fprintf(os.Stderr, "warning: reconcile %s: %v — will retry on next reconcile\n", r.Name, r.Err)
+				}
+			}
+			return nil
+		},
+		follow: func() error {
+			cursor := logsCursorPath()
+			sigs := make(chan os.Signal, 1)
+			signal.Notify(sigs, syscall.SIGTERM, syscall.SIGINT)
+			go func() {
+				<-sigs
+				// First, before anything that can be slow or lose the exit race
+				// (D16; W-10 owns the rest of this handler and keeps this line first).
+				writeCursor(cursor, time.Now())
+				_ = cli.Stop(dockerargs.ContainerName)
+				os.Exit(0)
+			}()
+			return followHALogs(cli, cursor, daemonStart, time.Now)
+		},
+	})
+}
+
+// lockPath is $SNAP_COMMON/launcher.lock (D17), or "" outside a snap, where
+// commands run unlocked.
+func lockPath() string {
+	common := os.Getenv("SNAP_COMMON")
+	if common == "" {
+		return ""
+	}
+	return filepath.Join(common, "launcher.lock")
 }
```

- [ ] **Step 4: Run and see it pass.**

Run: `gofmt -w cmd/launcher && go vet ./cmd/launcher/ && go test ./cmd/launcher/`
Expected: `ok`.

- [ ] **Step 5: Commit.**

```bash
git add cmd/launcher/autoupdate_recover.go cmd/launcher/autoupdate_recover_test.go cmd/launcher/main.go
git commit -m "feat(launcher): finish interrupted runs; daemon locks before config, releases before logs (W-18 D13, D17, T10, T10a, T12)"
```

---

### Task 14: the tick, `run`, `status` and the CLI lock (D5, D6, D7, D17, D20, D21; T3, T12, T16)

**Files:**
- Create: `cmd/launcher/autoupdate_cmd.go`, `cmd/launcher/autoupdate_cmd_test.go`
- Modify: `cmd/launcher/main.go`. `run()` dispatches `auto-update` before `loadConfig`. The mutating commands take the lock before `loadConfig`. The usage line names `auto-update`.

**Interfaces:**
- Consumes: Tasks 2, 3, 4, 12, 13.
- Produces: `runAutoUpdate(args []string) error`; `parseRunArgs(args) (runOpts, error)`; `(*updater).runOnce() outcome`; `(*updater).finish(o outcome, strict bool) error`; `tickDeps{loadConfig; statePath; now; dockerSteps func() []string; tryLock func() (func(), lock.Holder, error); newUpdater func(config.Config, autoupdate.State) *updater; out io.Writer}`; `runTick(tickDeps) error`; `runManual(runOpts) error`; `statusLines(cfg, st, running string, now) []string`; `runStatus(io.Writer) error`; `lockedCommand(cmd string, args []string) bool`; `takeCLILock(cmd string) (*lock.Lock, error)`.

Gating order (D5): (1) phase ≠ idle → recovery, whatever enabled, the window and windowDone say. (2) Disabled → clear `suspended`, silent. (3) Outside the window, or `windowDone` = this occurrence's start → silent. (4) Docker not ready → one line. (5) `TryAcquire`. When it is busy and phase ≠ idle, it is a live run: say nothing (R3). Under the lock, re-load the config and re-read the state. Only a scheduled run that completes sets `windowDone`.

- [ ] **Step 1: Write the failing tests.** Create `cmd/launcher/autoupdate_cmd_test.go`:

```go
package main

import (
	"bytes"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/giaever-online-iot/home-assistant/internal/autoupdate"
	"github.com/giaever-online-iot/home-assistant/internal/config"
	"github.com/giaever-online-iot/home-assistant/internal/lock"
)

const enabledUTC = `{"docker":{"timezone":"UTC"},"auto-update":{"enabled":true,"window":"03:00-05:00"}}`

var (
	inWindow  = time.Date(2026, 12, 15, 3, 15, 0, 0, time.UTC)
	outWindow = time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
)

// tickRig counts what a tick touches.
type tickRig struct {
	deps                          tickDeps
	f                             *fakeRunner
	out                           bytes.Buffer
	path                          string
	dockerChecks, locks, updaters int
	busy                          bool
}

func newTickRig(t *testing.T, cfgJSON string, st autoupdate.State, now time.Time, candidate string) *tickRig {
	t.Helper()
	r := &tickRig{f: auBox(candidate), path: filepath.Join(t.TempDir(), "state.json")}
	if err := autoupdate.Save(r.path, st); err != nil {
		t.Fatal(err)
	}
	r.deps = tickDeps{
		loadConfig:  func() (config.Config, error) { return config.Parse([]byte(cfgJSON)) },
		statePath:   r.path,
		now:         func() time.Time { return now },
		dockerSteps: func() []string { r.dockerChecks++; return nil },
		tryLock: func() (func(), lock.Holder, error) {
			r.locks++
			if r.busy {
				return nil, lock.Holder{Command: "auto-update run", PID: 7, Since: inWindow}, lock.ErrBusy
			}
			return func() {}, lock.Holder{}, nil
		},
		newUpdater: func(cfg config.Config, st autoupdate.State) *updater {
			r.updaters++
			u, _ := newTestUpdater(t, r.f, cfgJSON, st, allHealthy)
			u.cfg, u.statePath, u.out, u.now = cfg, r.path, &r.out, func() time.Time { return now }
			return u
		},
		out: &r.out,
	}
	return r
}

func (r *tickRig) state(t *testing.T) autoupdate.State {
	st, err := autoupdate.Load(r.path)
	if err != nil {
		t.Fatal(err)
	}
	return st
}

// summaryLines are the auto-update: lines (D21: exactly one per tick that
// passes gating; progress lines start "auto-update progress:").
func (r *tickRig) summaryLines() []string {
	var s []string
	for _, l := range strings.Split(r.out.String(), "\n") {
		if strings.HasPrefix(l, "auto-update: ") {
			s = append(s, l)
		}
	}
	return s
}

// T3 (D5, D15): idle + disabled → no docker check, no lock, no output, and
// suspended is cleared.
func TestTickDisabledClearsSuspended(t *testing.T) {
	r := newTickRig(t, `{}`, autoupdate.State{Suspended: true}, inWindow, "sha256:new")
	if err := runTick(r.deps); err != nil {
		t.Fatal(err)
	}
	if r.dockerChecks+r.locks+r.updaters != 0 || r.out.Len() != 0 || len(r.f.calls) != 0 {
		t.Errorf("docker checks %d, locks %d, updaters %d, output %q, calls %q; want none",
			r.dockerChecks, r.locks, r.updaters, r.out.String(), r.f.calls)
	}
	if r.state(t).Suspended {
		t.Error("suspended not cleared")
	}
}

// T3 (D5): outside the window, or the night already done → silent no-op;
// suspended stays.
func TestTickGatedOut(t *testing.T) {
	done := time.Date(2026, 12, 15, 3, 0, 0, 0, time.UTC)
	for name, tc := range map[string]struct {
		st  autoupdate.State
		now time.Time
	}{
		"outside the window": {autoupdate.State{Suspended: true}, outWindow},
		"windowDone":         {autoupdate.State{WindowDone: &done}, inWindow},
	} {
		r := newTickRig(t, enabledUTC, tc.st, tc.now, "sha256:new")
		if err := runTick(r.deps); err != nil {
			t.Fatal(err)
		}
		if r.dockerChecks+r.locks+r.updaters != 0 || r.out.Len() != 0 {
			t.Errorf("%s: docker checks %d, locks %d, updaters %d, output %q; want none", name, r.dockerChecks, r.locks, r.updaters, r.out.String())
		}
		if name == "outside the window" && !r.state(t).Suspended {
			t.Errorf("%s: suspended cleared by an enabled tick", name)
		}
	}
}

// T3 (D5, M14): an unfinished run is recovered whatever enabled, the window
// and windowDone say, under the lock, with one summary line.
func TestTickRecoversWhenDisabledOutsideTheWindow(t *testing.T) {
	r := newTickRig(t, `{}`, inPhase(autoupdate.PhaseStopped, recRun), outWindow, "sha256:new")
	if err := runTick(r.deps); err != nil {
		t.Fatal(err)
	}
	if r.locks != 1 || r.updaters != 1 {
		t.Fatalf("locks %d, updaters %d; want the recovery under the lock", r.locks, r.updaters)
	}
	if l := r.summaryLines(); len(l) != 1 || !strings.Contains(l[0], "interrupted before the update") {
		t.Errorf("summary lines %q", l)
	}
	if st := r.state(t); !st.Idle() || st.WindowDone != nil {
		t.Errorf("state %+v, want idle and no windowDone", st)
	}
}

// T10 (R3, M26): while a live run holds the lock with phase ≠ idle, the
// tick does nothing at all.
func TestTickLeavesALiveRunAlone(t *testing.T) {
	r := newTickRig(t, enabledUTC, inPhase(autoupdate.PhaseChecking, recRun), inWindow, "sha256:new")
	r.busy = true
	if err := runTick(r.deps); err != nil {
		t.Fatal(err)
	}
	if r.updaters != 0 || r.out.Len() != 0 || len(r.f.calls) != 0 {
		t.Errorf("updaters %d, output %q, calls %q; want nothing", r.updaters, r.out.String(), r.f.calls)
	}
}

// T10 (D13 R3, M14b): an unfinished run that someone else finished while
// the tick waited for the lock: the state re-read under the lock is idle,
// so the tick does nothing; with auto-update off and outside the window
// it must not fall through to a check.
func TestTickRereadsTheStateUnderTheLock(t *testing.T) {
	r := newTickRig(t, `{"docker":{"timezone":"UTC"}}`, inPhase(autoupdate.PhaseChecking, recRun), outWindow, "sha256:new")
	lockOnly := r.deps.tryLock
	r.deps.tryLock = func() (func(), lock.Holder, error) {
		if err := autoupdate.Save(r.path, autoupdate.State{}); err != nil { // the other holder finished
			t.Fatal(err)
		}
		return lockOnly()
	}
	if err := runTick(r.deps); err != nil {
		t.Fatal(err)
	}
	if r.updaters != 0 || r.out.Len() != 0 || len(r.f.calls) != 0 {
		t.Errorf("updaters %d, output %q, calls %q; want nothing", r.updaters, r.out.String(), r.f.calls)
	}
}

// T3 (D5, D21, M9): a completed run sets windowDone to the occurrence
// start; a transient one does not; each prints exactly one summary line.
func TestTickWindowDone(t *testing.T) {
	start := time.Date(2026, 12, 15, 3, 0, 0, 0, time.UTC)
	r := newTickRig(t, enabledUTC, autoupdate.State{}, inWindow, "sha256:old") // up to date
	if err := runTick(r.deps); err != nil {
		t.Fatal(err)
	}
	if st := r.state(t); st.WindowDone == nil || !st.WindowDone.Equal(start) || st.LastRun.Result != autoupdate.ResultUpToDate {
		t.Errorf("up to date: state %+v, want windowDone %v", st, start)
	}
	if l := r.summaryLines(); len(l) != 1 || l[0] != "auto-update: up to date (sha256:old)" {
		t.Errorf("summary lines %q", l)
	}

	r = newTickRig(t, enabledUTC, autoupdate.State{}, inWindow, "sha256:new")
	r.f.streamErrs = map[string]error{keyPullStable: errors.New("ghcr.io: no route to host")}
	if err := runTick(r.deps); err != nil {
		t.Fatal(err)
	}
	if st := r.state(t); st.WindowDone != nil || st.LastRun.Result != autoupdate.ResultTransient {
		t.Errorf("transient: state %+v, want no windowDone", st)
	}
	if l := r.summaryLines(); len(l) != 1 {
		t.Errorf("summary lines %q, want one", l)
	}
}

// T3 (D5, D17): docker not ready, or the lock busy, inside the window →
// one line, transient, windowDone unset.
func TestTickTransientGates(t *testing.T) {
	r := newTickRig(t, enabledUTC, autoupdate.State{}, inWindow, "sha256:new")
	r.deps.dockerSteps = func() []string { return []string{"sudo snap connect home-assistant:docker docker:docker-daemon"} }
	if err := runTick(r.deps); err != nil {
		t.Fatal(err)
	}
	if l := r.summaryLines(); len(l) != 1 || !strings.Contains(l[0], "docker isn't ready") || r.locks != 0 {
		t.Errorf("docker not ready: lines %q, locks %d", l, r.locks)
	}

	r = newTickRig(t, enabledUTC, autoupdate.State{}, inWindow, "sha256:new")
	r.busy = true
	if err := runTick(r.deps); err != nil {
		t.Fatal(err)
	}
	l := r.summaryLines()
	if len(l) != 1 || !strings.Contains(l[0], "home-assistant.auto-update run (pid 7) has been running since") || !strings.Contains(l[0], "retrying next tick") {
		t.Errorf("busy: lines %q", l)
	}
	if r.state(t).WindowDone != nil || r.updaters != 0 {
		t.Error("busy tick set windowDone or ran")
	}
}

// T3 (D6): `run` never sets windowDone.
func TestRunNeverSetsWindowDone(t *testing.T) {
	f := auBox("sha256:old")
	u, out := newTestUpdater(t, f, enabledUTC, autoupdate.State{}, allHealthy)
	if err := u.finish(u.runOnce(), true); err != nil {
		t.Fatal(err)
	}
	if u.st.WindowDone != nil || !strings.HasPrefix(out.String(), "auto-update: up to date") {
		t.Errorf("windowDone %v, output %q", u.st.WindowDone, out.String())
	}
}

// D15: suspended exits non-zero; `run` also on a transient failure.
func TestFinishExitStatus(t *testing.T) {
	u, _ := newTestUpdater(t, auBox("sha256:old"), `{}`, autoupdate.State{}, allHealthy)
	if err := u.finish(outcome{autoupdate.ResultSuspended, "x"}, false); err == nil {
		t.Error("suspended returned nil")
	}
	if err := u.finish(outcome{autoupdate.ResultTransient, "x"}, false); err != nil {
		t.Error("a transient tick returned an error")
	}
	if err := u.finish(outcome{autoupdate.ResultTransient, "x"}, true); err == nil {
		t.Error("a transient run returned nil")
	}
}

// T16 (D7): the rehearsal flags parse; anything else is a usage error.
func TestParseRunArgs(t *testing.T) {
	zeros := "sha256:" + strings.Repeat("0", 64)
	o, err := parseRunArgs([]string{"--assume-running", zeros, "--simulate-unhealthy"})
	if err != nil || o.AssumeRunning != zeros || !o.SimulateUnhealthy {
		t.Errorf("parseRunArgs = %+v, %v", o, err)
	}
	for _, bad := range [][]string{{"--assume-running"}, {"--assume-running", "sha256:zz"}, {"--force"}} {
		if _, err := parseRunArgs(bad); err == nil {
			t.Errorf("parseRunArgs(%q) accepted", bad)
		}
	}
}

// D20: status names the pin, its cause and the way back.
func TestStatusLines(t *testing.T) {
	cfg := mustParse(t, `{"image":{"digest":"sha256:old"},"docker":{"timezone":"UTC"},"auto-update":{"enabled":true}}`)
	st := autoupdate.State{
		AutoPin: "sha256:old", Bad: &autoupdate.BadDigest{Digest: "sha256:new", At: inWindow},
		LastRun: &autoupdate.LastRun{At: inWindow, Result: autoupdate.ResultRolledBack, Message: "rolled back"},
	}
	got := strings.Join(statusLines(cfg, st, "sha256:old", outWindow), "\n")
	for _, want := range []string{
		"auto-update: enabled",
		"window: 03:00-05:00 (UTC), next 2026-12-16 03:00",
		"last run: 2026-12-15 03:15 rolled-back: rolled back",
		"running: sha256:old (ghcr.io/home-assistant/home-assistant:stable)",
		"bad: sha256:new failed on 2026-12-15",
		"HA is held at sha256:old after a failed update; `sudo home-assistant.update` returns to stable",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("status lacks %q:\n%s", want, got)
		}
	}
	if strings.Contains(strings.Join(statusLines(mustParse(t, `{}`), autoupdate.State{}, "", outWindow), "\n"), "held at") {
		t.Error("the hint shows without an auto pin")
	}
}

// D17: the mutating commands lock; reads and the auto-update/daemon paths
// (which lock themselves) do not.
func TestLockedCommand(t *testing.T) {
	for _, c := range []struct {
		cmd  string
		args []string
		want bool
	}{
		{"reconcile", nil, true}, {"update", nil, true}, {"backup", nil, true}, {"rollback", nil, true},
		{"install", []string{"hacs"}, true}, {"ingress", []string{"sync"}, true}, {"ingress", nil, false},
		{"check-config", nil, false}, {"cli", nil, false}, {"validate", nil, false}, {"prune-config", nil, false},
		{"daemon", nil, false}, {"auto-update", []string{"status"}, false},
	} {
		if got := lockedCommand(c.cmd, c.args); got != c.want {
			t.Errorf("lockedCommand(%s %v) = %v, want %v", c.cmd, c.args, got, c.want)
		}
	}
}

// T12 (D17): a busy CLI command fails naming the holder and the status
// command.
func TestTakeCLILockBusy(t *testing.T) {
	t.Setenv("SNAP_COMMON", t.TempDir())
	held, _, err := lock.TryAcquire(lockPath(), "auto-update run", inWindow)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Release()
	_, err = takeCLILock("reconcile")
	if err == nil || !strings.Contains(err.Error(), "home-assistant.auto-update run (pid ") || !strings.Contains(err.Error(), "see `home-assistant.auto-update status`") {
		t.Errorf("takeCLILock = %v", err)
	}
}
```

- [ ] **Step 2: Run them and see them fail.**

Run: `go test ./cmd/launcher/ -run 'Tick|RunNever|Finish|ParseRunArgs|Status|Lock'`
Expected: build failure, `undefined: tickDeps`, `undefined: runTick`.

- [ ] **Step 3: Implement.** Create `cmd/launcher/autoupdate_cmd.go`:

```go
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
	if st.Bad != nil {
		lines = append(lines, fmt.Sprintf("bad: %s failed on %s", st.Bad.Digest, st.Bad.At.In(loc).Format("2006-01-02")))
	}
	if st.Suspended {
		lines = append(lines, "suspended: yes; `sudo home-assistant.update`, or turning auto-update off and on, clears it")
	}
	if st.AutoPin != "" && cfg.ImageDigest == st.AutoPin {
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
		return len(args) > 0 && args[0] == "sync"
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
```

Then `main.go`:

```diff
--- a/cmd/launcher/main.go
+++ b/cmd/launcher/main.go
@@ -208,7 +208,7 @@ func preflightContainer(cli *docker.Client, cfg config.Config) error {
 
 func main() {
 	if len(os.Args) < 2 {
-		fmt.Fprintln(os.Stderr, "usage: launcher <daemon|reconcile|update|backup|rollback|check-config|cli|install|ingress|validate|prune-config>")
+		fmt.Fprintln(os.Stderr, "usage: launcher <daemon|reconcile|update|backup|rollback|check-config|cli|install|ingress|auto-update|validate|prune-config>")
 		os.Exit(2)
 	}
 	if err := run(os.Args[1]); err != nil {
@@ -226,6 +226,17 @@ func run(cmd string) error {
 	if cmd == "daemon" {
 		return runDaemon()
 	}
+	// auto-update gates first and takes the lock itself (D5).
+	if cmd == "auto-update" {
+		return runAutoUpdate(os.Args[2:])
+	}
+	if lockedCommand(cmd, os.Args[2:]) {
+		l, err := takeCLILock(cmd)
+		if err != nil {
+			return err
+		}
+		defer l.Release()
+	}
 	cfg, err := loadConfig()
 	if err != nil {
 		return err
```

- [ ] **Step 4: Run and see it pass.**

Run: `gofmt -w cmd/launcher && go vet ./cmd/launcher/ && go test ./cmd/launcher/`
Expected: `ok` (about 6 s: `TestTickWindowDone` waits through the real pull back-off).

- [ ] **Step 5: Commit.**

```bash
git add cmd/launcher/autoupdate_cmd.go cmd/launcher/autoupdate_cmd_test.go cmd/launcher/main.go
git commit -m "feat(launcher): auto-update tick/run/status; mutating commands take the lock (W-18 D5–D7, D17, D20, D21, T3, T12, T16)"
```

---

### Task 15: manual `update` and `rollback` versus the auto-update memory (D23, T13)

**Files:**
- Create: `cmd/launcher/manual_test.go`
- Modify: `cmd/launcher/main.go`. It gets `runUpdate`, `runRollback` takes `snapctler` and the state path, and `snapctlSet` is deleted.

**Interfaces:**
- Produces: `runUpdate(cli *docker.Client, cfg config.Config, sc snapctler, statePath string) error`; `runRollback(cli *docker.Client, cfg config.Config, sc snapctler, statePath string) error`; `forgetRun(cli *docker.Client, cfg config.Config, st *autoupdate.State)`, which ends an unfinished run (G14).
- Consumes: `recRun`, `inPhase` (Task 13), `daemonRecover` (Task 13), `auBox`, `fakeSnapctl`, `keyPullStable` (Task 12).

- [ ] **Step 1: Write the failing tests.** Create `cmd/launcher/manual_test.go`:

```go
package main

import (
	"bytes"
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
		if tc.name == "update" && indexOfCall(f.calls, partials) < 0 {
			t.Errorf("%s: the run's partial snapshot files were not removed", tc.name)
		}
		// The daemon's next start finds nothing to recover.
		before := len(f.calls)
		if _, noPull := daemonRecover(docker.NewWithRunner(f), mustParse(t, `{}`), fakeSnapctl{f}, path, &bytes.Buffer{}); noPull || len(f.calls) != before {
			t.Errorf("%s: the daemon recovered after the manual command: %q", tc.name, f.calls[before:])
		}
	}
}
```

- [ ] **Step 2: Run them and see them fail.**

Run: `go test ./cmd/launcher/ -run Manual`
Expected: build failure, `undefined: runUpdate`.

- [ ] **Step 3: Implement.**

```diff
--- a/cmd/launcher/main.go
+++ b/cmd/launcher/main.go
@@ -15,6 +15,7 @@ import (
 
 	"github.com/charmbracelet/lipgloss"
 
+	"github.com/giaever-online-iot/home-assistant/internal/autoupdate"
 	"github.com/giaever-online-iot/home-assistant/internal/backup"
 	"github.com/giaever-online-iot/home-assistant/internal/config"
 	"github.com/giaever-online-iot/home-assistant/internal/docker"
@@ -89,10 +90,6 @@ func runPruneConfig() error {
 	return nil
 }
 
-func snapctlSet(key, value string) error {
-	return exec.Command("snapctl", "set", key+"="+value).Run()
-}
-
 // dockerSteps returns the ordered remediation commands for whichever docker
 // prerequisites are missing, or nil when docker is fully available. It is pure
 // (no I/O) so it can be unit-tested. execConn/sockConn report whether the
@@ -252,12 +249,7 @@ func run(cmd string) error {
 	case "reconcile":
 		return applyReconcile(cli, cfg, false)
 	case "update":
-		if _, err := snapshot(cli, cfg, "pre-update"); err != nil {
-			return err
-		}
-		// applyReconcile(force=true) pulls (streamed progress + bounded retry)
-		// before recreating the container, so no separate pull is needed here.
-		return applyReconcile(cli, cfg, true)
+		return runUpdate(cli, cfg, execSnapctl{}, autoUpdateStatePath())
 	case "backup":
 		name, err := snapshot(cli, cfg, "manual")
 		if err == nil {
@@ -265,7 +257,7 @@ func run(cmd string) error {
 		}
 		return err
 	case "rollback":
-		return runRollback(cli, cfg)
+		return runRollback(cli, cfg, execSnapctl{}, autoUpdateStatePath())
 	case "check-config":
 		if err := preflightContainer(cli, cfg); err != nil {
 			return err
@@ -400,7 +392,47 @@ func snapshotAs(cli *docker.Client, cfg config.Config, name, digest string) erro
 	return nil
 }
 
-func runRollback(cli *docker.Client, cfg config.Config) error {
+// runUpdate is the manual update: "I want the latest now" (D23). It first
+// clears the auto-update memory (bad, suspended) and lifts an auto pin, in
+// snapd and in the loaded config, then snapshots and force-reconciles.
+// forgetRun ends an unfinished auto-update run. A manual update or
+// rollback holds the lock and replaces HA itself, so no recovery may redo
+// or undo anything after it (W-18 D23; plan G14). The run's partial
+// snapshot files are removed, best effort.
+func forgetRun(cli *docker.Client, cfg config.Config, st *autoupdate.State) {
+	if st.Run != nil {
+		_ = cli.Run(backup.RemovePartialArgs(dockerargs.ImageRef(cfg), st.Run.Snapshot))
+	}
+	st.Phase, st.Run = autoupdate.PhaseIdle, nil
+}
+
+func runUpdate(cli *docker.Client, cfg config.Config, sc snapctler, statePath string) error {
+	st, err := autoupdate.Load(statePath)
+	if err != nil {
+		return err
+	}
+	forgetRun(cli, cfg, &st)
+	if st.AutoPin != "" && cfg.ImageDigest == st.AutoPin {
+		if err := sc.Unset("image.digest"); err != nil {
+			return fmt.Errorf("snapctl unset image.digest: %w", err)
+		}
+		cfg.ImageDigest = ""
+	}
+	st.AutoPin, st.Bad, st.Suspended = "", nil, false
+	if statePath != "" {
+		if err := autoupdate.Save(statePath, st); err != nil {
+			return err
+		}
+	}
+	if _, err := snapshot(cli, cfg, "pre-update"); err != nil {
+		return err
+	}
+	// applyReconcile(force=true) pulls (streamed progress + bounded retry)
+	// before recreating the container, so no separate pull is needed here.
+	return applyReconcile(cli, cfg, true)
+}
+
+func runRollback(cli *docker.Client, cfg config.Config, sc snapctler, statePath string) error {
 	image := dockerargs.ImageRef(cfg)
 	lsout, err := cli.Capture(backup.ListArgs(image))
 	if err != nil {
@@ -420,13 +452,21 @@ func runRollback(cli *docker.Client, cfg config.Config) error {
 		return err
 	}
 	if digest != "" {
-		if err := snapctlSet("image.digest", digest); err != nil {
+		if err := sc.Set("image.digest", digest); err != nil {
 			return err
 		}
 		cfg.ImageDigest = digest
 	} else {
 		fmt.Fprintln(os.Stderr, "warning: snapshot has no recorded image digest; restoring config without pinning the image")
 	}
+	// The pin is now the user's, not auto-update's (D23).
+	if st, err := autoupdate.Load(statePath); err == nil && statePath != "" {
+		st.AutoPin, st.Suspended = "", false
+		forgetRun(cli, cfg, &st)
+		if err := autoupdate.Save(statePath, st); err != nil {
+			fmt.Fprintln(os.Stderr, "warning: auto-update state:", err)
+		}
+	}
 	fmt.Println("rolled back to:", name)
 	return applyReconcile(cli, cfg, true)
 }
```

- [ ] **Step 4: Run and see it pass.**

Run: `gofmt -w cmd/launcher && go vet ./cmd/launcher/ && go test ./cmd/launcher/`
Expected: `ok`.

- [ ] **Step 5: Commit.**

```bash
git add cmd/launcher/main.go cmd/launcher/manual_test.go
git commit -m "feat(launcher): manual update lifts an auto pin and clears bad/suspended; rollback's pin is the user's (W-18 D23, T13)"
```

---

### Task 16: the snap apps and the embedded zone database (D4, D3, T15)

**Files:**
- Modify: `cmd/launcher/snapcraft_test.go`, `snap/snapcraft.yaml`, `cmd/launcher/main.go` (`_ "time/tzdata"`)

**Interfaces:**
- Produces: apps `auto-update` (`bin/launcher auto-update`, a command) and `auto-update-timer` (`bin/launcher auto-update tick`, `daemon: oneshot`, `timer: 00:00-24:00/24`, `start-timeout: 90m`), both `plugs: [docker, network]`.

- [ ] **Step 1: Write the failing tests:**

```diff
--- a/cmd/launcher/snapcraft_test.go
+++ b/cmd/launcher/snapcraft_test.go
@@ -71,3 +71,40 @@ func TestConfigureHookPrunesAfterValidate(t *testing.T) {
 		t.Errorf("order is validate %d, prune-config %d, restart %d; want validate < prune-config < restart", validate, prune, restart)
 	}
 }
+
+// T15 (D4): the hourly oneshot timer app, with an explicit start timeout
+// (a oneshot has none by default, V2), and the command app; both plug
+// docker and network (the health probe).
+func TestAutoUpdateApps(t *testing.T) {
+	timer := snapcraftApp(t, "auto-update-timer")
+	for k, want := range map[string]string{
+		"command":       "bin/launcher auto-update tick",
+		"daemon":        "oneshot",
+		"timer":         "00:00-24:00/24",
+		"start-timeout": "90m",
+		"plugs":         "[docker, network]",
+	} {
+		if got := timer[k]; got != want {
+			t.Errorf("auto-update-timer %s = %q, want %q", k, got, want)
+		}
+	}
+	cmd := snapcraftApp(t, "auto-update")
+	if cmd["command"] != "bin/launcher auto-update" || cmd["plugs"] != "[docker, network]" {
+		t.Errorf("auto-update app = %v", cmd)
+	}
+	if _, ok := cmd["daemon"]; ok {
+		t.Error("auto-update must be a command, not a service")
+	}
+}
+
+// D3: the binary embeds the zone database (strict confinement may not see
+// the host's zoneinfo).
+func TestEmbedsTZData(t *testing.T) {
+	raw, err := os.ReadFile("main.go")
+	if err != nil {
+		t.Fatal(err)
+	}
+	if !strings.Contains(string(raw), "\t_ \"time/tzdata\"") {
+		t.Error(`main.go does not import _ "time/tzdata"`)
+	}
+}
```

- [ ] **Step 2: Run them and see them fail.**

Run: `go test ./cmd/launcher/ -run 'TestAutoUpdateApps|TestEmbedsTZData'`
Expected: `--- FAIL: TestAutoUpdateApps` (`app "auto-update-timer" not found under apps:`) and `--- FAIL: TestEmbedsTZData`.

- [ ] **Step 3: Implement.**

```diff
--- a/cmd/launcher/main.go
+++ b/cmd/launcher/main.go
@@ -12,6 +12,7 @@ import (
 	"strings"
 	"syscall"
 	"time"
+	_ "time/tzdata" // the auto-update window's zone, under strict confinement (W-18 D3)
 
 	"github.com/charmbracelet/lipgloss"
 
--- a/snap/snapcraft.yaml
+++ b/snap/snapcraft.yaml
@@ -101,6 +101,18 @@ apps:
   ingress:
     command: bin/launcher ingress
     plugs: [docker]
+  # W-18: opt-in automatic HA image updates (snap set auto-update.enabled=true).
+  auto-update:
+    command: bin/launcher auto-update
+    plugs: [docker, network]
+  # Ticks hourly; the launcher decides (window, once a night). A oneshot has
+  # no start limit unless set: 90m bounds a wedged docker call (D4, V2).
+  auto-update-timer:
+    command: bin/launcher auto-update tick
+    daemon: oneshot
+    timer: 00:00-24:00/24
+    start-timeout: 90m
+    plugs: [docker, network]
 
 parts:
   launcher:
```

- [ ] **Step 4: Run and see it pass.**

Run: `gofmt -w cmd/launcher && go test ./cmd/launcher/`
Expected: `ok`. Whether snapcraft accepts `daemon: oneshot` + `timer:` + `start-timeout:` for core26 is verified by the CI build of the PR (Task 18, step 4). It is not built locally.

- [ ] **Step 5: Commit.**

```bash
git add snap/snapcraft.yaml cmd/launcher/snapcraft_test.go cmd/launcher/main.go
git commit -m "feat(snap): auto-update command and hourly oneshot timer with a 90m start limit (W-18 D3, D4, T15)"
```

---

### Task 17: README "Automatic updates" (D2, D6, D7, D15, D20, D22, D24)

**Files:**
- Modify: `README.md` (a new section before "## Add-ons")

- [ ] **Step 1: Add the section:**

```diff
--- a/README.md
+++ b/README.md
@@ -3,6 +3,29 @@
 
 Open source home automation that puts local control and privacy first. Powered by a worldwide community of tinkerers and DIY enthusiasts.
 
+## Automatic updates
+
+Home Assistant's image is never updated by a snap refresh. Updating is opt-in:
+
+    sudo snap set home-assistant auto-update.enabled=true
+
+| Key | Default | Meaning |
+|---|---|---|
+| `auto-update.enabled` | `false` | master switch |
+| `auto-update.window` | `03:00-05:00` | local `HH:MM-HH:MM` (in `docker.timezone` when set), may wrap midnight, at least 60 minutes long |
+| `auto-update.keep` | `3` | how many `auto-update-*` snapshots to keep |
+
+Once a night, inside the window, the snap pulls `image.registry:image.channel` and compares its digest with the running one. When the tag has moved, it stops Home Assistant (up to 120 s), takes a snapshot `auto-update-<timestamp>` of `/config`, recreates Home Assistant on the new image and checks its health: `/manifest.json` must answer 200 within 15 minutes and keep answering through a 2-minute settle, the container must not restart, and the log must not show recovery mode. An unhealthy update is rolled back to that snapshot and the previous image, without the registry. The failed digest is remembered and not retried until the tag moves again. Add-on containers are never touched.
+
+- **Enabling or disabling costs one Home Assistant restart**, like any `snap set`.
+- **A version you pinned wins:** with `image.digest` set by you, auto-update does nothing.
+- **After a rollback, Home Assistant is held** at the previous digest (`image.digest` is set). It stays held when you turn auto-update off; `sudo home-assistant.update` returns to the channel and clears the auto-update memory.
+- **A rollback that is itself unhealthy suspends auto-update.** `sudo home-assistant.update`, or turning auto-update off and on, resumes it.
+- `sudo home-assistant.auto-update status` shows the setting, the next window, the last result, the running digest and any hold (without `sudo` it may lack the running digest). Each night leaves one `auto-update:` line in `snap logs home-assistant.auto-update-timer`.
+- `sudo home-assistant.auto-update run` checks now, ignoring the window. For testing only: `--assume-running sha256:<64 hex>` takes the update path on an up-to-date box, and `--simulate-unhealthy` makes the post-update check fail, so the rollback runs.
+- There is no notification in Home Assistant or on the phone yet.
+- While an update runs, `reconcile`, `update`, `backup`, `rollback`, `install` and `ingress sync` refuse with the name of the running command; try again when it has finished.
+
 ## Add-ons
 
 Run add-on containers (network-only) beside Home Assistant, with an optional sidebar panel (requires `home-assistant.install hass-ingress`):
```

- [ ] **Step 2: Verify that every required item is there.**

Run:
```bash
for s in 'auto-update.enabled=true' 'auto-update.window' 'auto-update.keep' 'one Home Assistant restart' 'A version you pinned wins' 'is held' 'suspends auto-update' 'auto-update status' '--assume-running' '--simulate-unhealthy' 'no notification' 'refuse with the name'; do printf '%s: ' "$s"; grep -c -F -- "$s" README.md; done
```
Expected: every line ends in `1`.

- [ ] **Step 3: Commit.**

```bash
git add README.md
git commit -m "docs(readme): automatic updates (W-18 D2, D6, D7, D15, D20, D22, D24)"
```

---

### Task 18: final verification and the mutations

- [ ] **Step 1: Static checks.**

Run: `test -z "$(gofmt -l .)" && go vet ./... && go build ./... && echo OK`
Expected: `OK`.

- [ ] **Step 2: Full suite.**

Run: `go test -count=1 ./...`
Expected: every package `ok` (nine packages, `internal/autoupdate` and `internal/lock` new).

- [ ] **Step 3: Mutations.** Save this helper in the session scratchpad (not in the repo) as `mut.sh`. It applies one exact edit, runs the named tests, prints the result line and reverts with `git checkout`:

```bash
#!/bin/bash
# usage: mut.sh <file> <old text> <new text> "<pkgs>" '<test regex>'
f=$1; old=$2; new=$3; pkg=$4; re=$5
python3 - "$f" "$old" "$new" <<'PY'
import sys
p,o,n=sys.argv[1:4]; s=open(p).read()
if s.count(o)!=1: print("MUTATION ANCHOR COUNT", s.count(o)); sys.exit(3)
open(p,'w').write(s.replace(o,n,1))
PY
rc=$?
if [ $rc -ne 0 ]; then git checkout -q -- "$f"; exit $rc; fi
out=$(go test -count=1 $pkg -run "$re" 2>&1)
git checkout -q -- "$f"
echo "$out" | grep -E "^(--- FAIL|ok|FAIL)" | sed 's/ (.*//' | sort -u | tr '\n' ' '; echo
```

Apply each edit below, run the named tests, and see **each named test** reported as `--- FAIL`. "→" means "replace the first text with the second". The mutations the brief singles out are marked ★: the recovery table, the decide stages, the health and recovery-mode scan, retention never touching `manual-*`/`pre-update-*`/`.partial`, and the lock release.

| M | File | Edit | Must go red |
|---|---|---|---|
| M1 | `cmd/launcher/autoupdate.go` | `tag := u.cfg.ImageRegistry + ":" + u.cfg.ImageChannel` → `tag := dockerargs.ImageRef(u.cfg)` | `TestUpdateUnpinsOurPin` |
| M2 ★ | `internal/autoupdate/decide.go` | `case in.ConfigDigest != "" && in.ConfigDigest != in.AutoPin:` → `case false:` | `TestStage1`, `TestCleanupCallSites` |
| M3 ★ | `internal/autoupdate/decide.go` | `case in.Bad != nil && candidate == in.Bad.Digest:` → `case false && in.Bad != nil:` | `TestStage2`, `TestCleanupCallSites` |
| M4 | `cmd/launcher/autoupdate.go` | in `update`, move the `snapshotAs(…)` block above the `StopTimeout(…)` block | `TestUpdateOrder` |
| M5 | `cmd/launcher/autoupdate.go` | in `rollbackPath`, `oldImage, rec.Snapshot)); err != nil {` → `oldImage, func() string { ls, _ := u.cli.Capture(backup.ListArgs(oldImage)); return backup.ParseLatest(ls) }())); err != nil {` | `TestUnhealthyRollsBack` |
| M6 ★ | `internal/autoupdate/health.go` | `for settleEnd := clk.Now().Add(lim.Settle);` → `for settleEnd := clk.Now();` | `TestCheckHealth`, `TestCheckHealthBounds` |
| M7 ★ | `internal/autoupdate/health.go` | delete the `if scode, serr := get(probeClient(true), …); serr == nil { return scode, nil }` block | `TestHTTPProbeFallsBackToHTTPS` |
| M8 | `cmd/launcher/autoupdate.go` | in `recreateHA`, `act, err := reconcile.Reconcile(w, spec, force)` → `specs := buildContainerSpecs(u.cfg); specs[0] = spec; res := reconcile.Set(w, specs, force); act, err := res[0].Action, res[0].Err` | `TestUpdateOrder` (add-on calls appear) |
| M9 | `cmd/launcher/autoupdate_cmd.go` | `if scheduled && o.result.Completes() {` → `if scheduled {` | `TestTickWindowDone` |
| M10 ★ | `cmd/launcher/main.go` | in `daemonSequence`, move `cfg, err := d.loadConfig()` (and its check) above `d.acquire()` | `TestDaemonLockOrder` |
| M11 ★ | `internal/autoupdate/retention.go` | `` `^(auto-update-\d{8}-\d{6})\.(tar\.gz\|image)$` `` → `` `^([a-z-]+-\d{8}-\d{6})\.(tar\.gz\|image)$` `` (any prefix) | `TestSnapshotsToPrune`, `TestUpdatePrunesSnapshots` |
| M11b ★ | `internal/autoupdate/retention.go` | drop the trailing `$` of the same pattern (a `.partial` then matches) | `TestSnapshotsToPrune` |
| M12 | `cmd/launcher/autoupdate.go` | `if !u.precheck() {` → `if false {` | `TestUpdateOrder`, `TestSimulateUnhealthy` |
| M13 ★ | `internal/autoupdate/recovery.go` | `case PhaseStopped, PhaseSnapshotted: return StepInterrupted` → `… return StepRollback` | `TestRecoveryStep`, `TestTickRecovery` |
| M14 | `cmd/launcher/autoupdate_cmd.go` | in `runTick`, the gating `if st.Idle() {` (the one around `if !cfg.AutoUpdate.Enabled {`) → `if true {` | `TestTickRecoversWhenDisabledOutsideTheWindow` |
| M15 ★ | `cmd/launcher/autoupdate_recover.go` | in `daemonRecover`, `if st.Idle() {` → `if true {` | `TestDaemonRecoveryRollsBackWithoutPull`, `TestDaemonRecoveryRepinsOldContainer` |
| M16 | `cmd/launcher/autoupdate.go` | in `rollbackPath`, move `u.repin()` below the `Exists`/`Remove` block | `TestUnhealthyRollsBack` |
| M17 | `cmd/launcher/autoupdate.go` | `u.cfg.ImageDigest = "" // so` → `_ = "" // so` | `TestUpdateUnpinsOurPin` |
| M17m | `cmd/launcher/main.go` | in `runUpdate`, delete `cfg.ImageDigest = ""` | `TestManualUpdateClearsAutoPin` |
| M18 | `cmd/launcher/autoupdate.go` | in `check`, move the `Stage1` skip below the `Pull` | `TestCleanupCallSites` (a pull on a stage-1 skip) |
| M19 | `internal/reconcile/reconcile.go` | `if s.NoPullIfPresent {` → `if false {` | `TestNoPullIfPresent`, `TestDaemonRecoveryRollsBackWithoutPull`, `TestUnhealthyRollsBack`, `TestUpdateOrder` |
| M20 | `internal/backup/backup.go` | `"tar czf /backups/%[2]s.tar.gz.partial -C /config .; "+` → `"tar czf /backups/%[2]s.tar.gz -C /config .; "+` | `TestSnapshotIsAtomic`, `TestSnapshotArgs` |
| M21 ★ | `cmd/launcher/main.go` | in `daemonSequence`, the last three lines `release()` / `released = true` / `return d.follow()` → `err = d.follow()` / `release()` / `released = true` / `return err` | `TestDaemonLockOrder` |
| M22 ★ | `internal/autoupdate/health.go` | `if rec != "" {` → `if false && rec != "" {` | `TestCheckHealth`, `TestCheckHealthReadsStderrThroughRealRunner` |
| M23 | `internal/docker/autoupdate.go` | `if ok && normalizeRepo(name) == want {` → `if ok && (name != "" \|\| want == "") {` | `TestRepoDigestFiltersByRepository`, `TestContainerRepoDigest` |
| M24 | `cmd/launcher/autoupdate.go` | in `check`, delete the `u.cleanupImages(candidate)` directly under `if !v.Update {` | `TestCleanupCallSites` |
| M25 ★ | `internal/autoupdate/recovery.go` | replace the inner `switch { case isCand: … case isOld: … }` + `return StepRollback` of the `unpinned/recreating/checking` case with `_ = isCand; return StepRollback` (phase only) | `TestRecoveryStep`, `TestTickRecovery`, `TestDaemonRecoveryRepinsOldContainer`, `TestDaemonRecoveryLeavesCheckToTheTick` |
| M26 | `cmd/launcher/autoupdate_cmd.go` | after `release, holder, err := d.tryLock()`, insert `if !st.Idle() { release, err = func() {}, nil }` | `TestTickLeavesALiveRunAlone` |
| M27 ★ | `internal/docker/autoupdate.go` | `c.r.CombinedOutput("logs", …)` → `c.r.Output("logs", …)` | `TestExecRunnerCombinedOutputReadsStderr`, `TestLogsSinceUsesCombinedOutput`, `TestCheckHealthReadsStderrThroughRealRunner` |
| N1 ★ | `internal/autoupdate/recovery.go` | swap the `case isCand:` and `case isOld:` arms (old first) | `TestRecoveryStep`, `TestTickRecovery` (reviewer note 1) |
| N2 ★ | `internal/autoupdate/recovery.go` | in `PhaseRollbackChecking`, `if isOld { return StepCheckRollback }; return StepRollback` → `return StepCheckRollback` | `TestRecoveryStep`, `TestTickRecovery` (reviewer note 2) |
| L1 ★ | `internal/lock/lock.go` | in `Release`, `err := l.f.Close()` → `err := error(nil)` | `TestReleaseFreesTheLock`, `TestAcquireBlocksUntilRelease` |
| L2 | `internal/lock/lock.go` | in `TryAcquire`, `h := readHolder(f)` → `h := Holder{}` | `TestTryAcquireBusyNamesHolder` |
| M14b ★ | `cmd/launcher/autoupdate_cmd.go` | `if !wasIdle && st.Idle() {` → `if false && !wasIdle && st.Idle() {` | `TestTickRereadsTheStateUnderTheLock` |
| M15b | `cmd/launcher/autoupdate_recover.go` | in `daemonRecover`, the last `return u.cfg, true` → `return u.cfg, false` | `TestDaemonReconcileCreatesWithoutPull` |
| M19b | `cmd/launcher/main.go` | in `reconcileSet`, `reconcileSetWith(cli, cfg, force, false)` → `reconcileSetWith(cli, cfg, force, true)` | `TestManualUpdateClearsAutoPin` |
| M28 ★ | `cmd/launcher/main.go` | in `runUpdate`, delete `forgetRun(cli, cfg, &st)` | `TestManualCommandsEndAnUnfinishedRun` |
| M28b ★ | `cmd/launcher/main.go` | in `runRollback`, delete `forgetRun(cli, cfg, &st)` | `TestManualCommandsEndAnUnfinishedRun` |
| R1 | `cmd/launcher/autoupdate.go` | in `rollbackPath`, move `u.progress("rolling back to %s: %s", rec.Old, reason)` above `u.setPhase(autoupdate.PhaseRollingBack)` | `TestRollbackLineFollowsTheSavedPhase` |
| S1 | `internal/autoupdate/state.go` | `if err := tmp.Chmod(0o644); err != nil {` → `if err := error(nil); err != nil {` | `TestSaveLoadRoundTrip` |

Expected: all 40 red, and `git status --porcelain` empty afterwards.

- [ ] **Step 4: CI build.** The snap build is CI's: the PR build workflow publishes `latest/edge/pr<N>` per architecture. It is the check that core26's snapcraft accepts `daemon: oneshot` + `timer:` + `start-timeout:` (spec "left to the builder"). If the arm64 leg fails with a Launchpad digest mismatch (`snaps=0`), rerun the failed jobs: `gh run rerun --failed <run-id>`.

- [ ] **Step 5: Report.** Give the controller the SHAs, the suite output and the mutation table with its results. Nothing to commit unless a fix was needed. A fix gets its own commit, and Steps 1–3 run again.

---

### Task 19: device acceptance on lav918 (item steps S13–S25 = spec S1–S13)

Run this only after Joachim's go for the deploy, by the acceptance worker. Use an SSH master per the device notes, and check the existing `~/.ssh/cm` sockets first. Touch only the `home-assistant` snap. The Pi host has no `curl` and no `python3`: use `sudo docker exec homeassistant …`. Under model A, HA is on the host network, so `127.0.0.1:8123` inside the container is the host's. `$SNAP_COMMON` is `/var/snap/home-assistant/common`.

**Build and channel.** The PR's CI build publishes to `latest/edge/pr<N>` (N = this PR's number). Switch lav918 with `sudo snap refresh home-assistant --channel=latest/edge/pr<N>`. The refresh restarts the daemon. With the image unchanged, HA is not recreated. After Joachim merges, release-on-merge promotes the same revisions to `latest/candidate` and `latest/edge`. Then switch lav918 back with `sudo snap refresh home-assistant --channel=latest/candidate`: the same revision, nothing downloaded. The branch channel expires 30 days after its first upload.

**Baseline, before the refresh.** Record each of these:
- `sudo docker inspect -f '{{.State.StartedAt}}' homeassistant`, and the same for every `ha-addon-*` container (`sudo docker ps -a --format '{{.Names}}'`).
- `sudo snap get -d home-assistant`, including `docker.network`. Under model A (unset), HA shares the host's network, so S16's `curl` inside the container reaches the host's `127.0.0.1:8123`. Under model B, run S16's check from the host side instead, against the published `:8123`. Note which model lav918 runs.
- The backups volume: `sudo docker run --rm -v homeassistant-backups:/backups --entrypoint ls ghcr.io/home-assistant/home-assistant:stable -1 /backups`.
- `sudo docker images --digests ghcr.io/home-assistant/home-assistant`.

At the end, restore `auto-update.*` to Joachim's chosen setting. Ask him on the item first: keep it enabled with the default window (recommended), or disable it.

Order and the output that proves each step:

1. **S13 (S1).** Refresh to `latest/edge/pr<N>`.
   - `sudo snap get -d home-assistant` shows no `auto-update` key.
   - `sudo home-assistant.auto-update status` prints `auto-update: disabled`. Also run it once *without* `sudo` and record what it prints (G15; snapctl as non-root is unverified). If that prints `disabled` after S14, or fails, record it as a `followUp`; it fails no step.
   - `sudo snap restart home-assistant.auto-update-timer`, then `snap logs home-assistant.auto-update-timer -n 20` shows no `auto-update:` line, and `sudo docker ps` shows no new container.
   - `systemctl show -p TimeoutStartUSec snap.home-assistant.auto-update-timer.service` prints `TimeoutStartUSec=1h 30min`.
   - `systemctl list-timers 'snap.home-assistant.*'` lists the timer.
2. **S14 (S2).**
   - `sudo snap set home-assistant auto-update.window=25:00-03:00` fails with `auto-update.window="25:00-03:00": want HH:MM-HH:MM in 24-hour local time, e.g. 03:00-05:00`.
   - `sudo snap set home-assistant auto-update.enabled=true` succeeds. HA's `StartedAt` changes exactly once (D24).
   - `sudo home-assistant.auto-update status` prints `auto-update: enabled` and the next window.
3. **S15 (S3).** `sudo home-assistant.auto-update run` prints exactly one line `auto-update: up to date (sha256:…)`. The backups listing is unchanged, and so is HA's `StartedAt`.
4. **S16 (S4).** `sudo docker exec homeassistant curl -s -o /dev/null -w '%{http_code}' http://127.0.0.1:8123/manifest.json` prints `200`.
5. **S17 + S18 (S5, S6), together.** Use two SSH sessions.
   - Session A: `sudo home-assistant.auto-update run --assume-running sha256:0000000000000000000000000000000000000000000000000000000000000000 2>&1 | tee ~/au-s17.log`.
   - Session B, once A prints `auto-update progress: stopping Home Assistant`: run `sudo home-assistant.reconcile`. It fails with `home-assistant.auto-update run (pid <n>) is running since HH:MM (see `home-assistant.auto-update status`); try again when it has finished`.
   - Still in session B: run `sudo snap restart home-assistant.daemon`, then `snap logs home-assistant.daemon -n 20`. The journal shows `daemon: waiting for home-assistant.auto-update run (pid <n>) (running since HH:MM) before reconciling`.
   - After A ends:
     - `au-s17.log` shows `stopping Home Assistant` before `snapshot auto-update-<ts>`, then `recreating`, then one `auto-update: updated sha256:X → sha256:X; healthy, first 200 after <s>s, <n> HA log records scanned`, with n > 0 (G6).
     - No `pull` progress follows the stop.
     - The backups listing has `auto-update-<ts>.tar.gz` and `.image`, and no `.partial`.
     - HA's `StartedAt` changed once, and every add-on's `StartedAt` is unchanged.
     - `sudo home-assistant.auto-update status` shows `last run: … updated: …`.
     - The daemon journal shows it reconciled and followed logs after the run.
     - Then `sudo home-assistant.reconcile` succeeds while the daemon follows logs: the lock was released.
   - Record the first-200 seconds (spec risk "long first boot").
6. **S19 (S7).** `sudo home-assistant.auto-update run --assume-running sha256:000…000 --simulate-unhealthy` (64 zeros).
   - The output shows `rolling back to sha256:<running>: simulated by --simulate-unhealthy`, then one `auto-update: sha256:<stable> was unhealthy (simulated by --simulate-unhealthy); rolled back to sha256:<running> and snapshot auto-update-<ts>; …`.
   - `snap get home-assistant image.digest` = the running digest.
   - No pull follows the stop.
   - `sudo home-assistant.auto-update status` shows `bad: sha256:<stable> failed on <today>` and the line `HA is held at sha256:<running> after a failed update; `sudo home-assistant.update` returns to stable`.
7. **S20 (S8).** `sudo home-assistant.auto-update run` prints one line `auto-update: sha256:<stable> failed on <date>; waiting for a newer one`. It does a manifest-only pull and touches no container: HA's `StartedAt` is unchanged.
8. **S21 (S9).** `sudo home-assistant.update`.
   - `snap get home-assistant image.digest` → unset.
   - `sudo home-assistant.auto-update status` shows no `bad:` and no `held at` line.
   - HA runs `:stable` (`sudo docker inspect -f '{{.Config.Image}}' homeassistant` ends in `:stable`).
9. **S22 (S10).** Repeat the step-5 rehearsal (without the session B part) until four rehearsed updates have succeeded in total (step 5 counts as one).
   - After the last one, the backups listing holds exactly 3 `auto-update-*.tar.gz` (and their `.image`s), no `.partial`, and every baseline `manual-*`/`pre-update-*` file.
   - `sudo docker images --digests ghcr.io/home-assistant/home-assistant` shows at most 3 images.
10. **S23 (S11).** At HH:MM, set `sudo snap set home-assistant auto-update.window=<HH+1>:00-<HH+2>:00`, a window that starts at the next full hour. That `snap set` costs one HA restart (D24).
    - After `<HH+1>:00`, `snap logs home-assistant.auto-update-timer` has exactly one `auto-update:` line from inside the window.
    - Then `sudo snap restart home-assistant.auto-update-timer`, still inside the window, logs nothing new: `windowDone`.
11. **S24 (S12), the interruption.**
    - Session A: `sudo home-assistant.auto-update run --assume-running sha256:000…000 --simulate-unhealthy 2>&1 | tee ~/au-s24.log`.
    - Session B: `tail -f ~/au-s24.log | grep -m1 'rolling back to'`. The run prints that line only after it has saved phase `rolling-back` (Task 12). Before the kill, confirm it: `sudo grep '"phase"' /var/snap/home-assistant/common/auto-update/state.json` prints `"phase": "rolling-back",`. Then `cat /var/snap/home-assistant/common/launcher.lock` gives the holder's PID. Run `sudo kill <pid>` (SIGTERM, as a snap refresh would send).
    - The daemon has been waiting for the lock since the run stopped HA (its log follow ended, and systemd restarted it). Within 10 s of the kill, `snap logs home-assistant.daemon` shows `auto-update progress: recovering an interrupted run: phase rolling-back, …`.
    - HA comes up on the old digest with no pull. `sudo docker exec homeassistant ls /config` shows a complete config (`configuration.yaml`, `.storage`).
    - `sudo home-assistant.auto-update status` shows `phase: rollback-checking`.
    - Then `sudo snap restart home-assistant.auto-update-timer`. Its journal ends in one `auto-update: … rolled back to …` line, and `sudo home-assistant.auto-update status` shows no `phase:` line (idle).
    - Clean up with `sudo home-assistant.update`.
12. **S25 (S13), opportunistic.** If upstream moves `stable` during acceptance, lav918 updates itself in the window. The timer journal shows the progress lines and `auto-update: updated sha256:<old> → sha256:<new>; healthy, …`, and `sudo home-assistant.auto-update status` shows the new running digest. Otherwise leave the step open on the item with that reason.

Record anything noticed as a `followUp` on the item before passing the last step. The HA persistent notification follow-up (D22, via W-15's facility after both merge) is already on the item as F1.

---

## Merging with W-15 (`feat/ingress-reload`)

W-15 is specified (spec `2026-12-15-ingress-reload-design.md` on its branch) but not built. Whichever branch merges second adapts to these lines. Each item gives the W-18 side and the W-15 side.

1. **Config namespaces.** W-18 Task 1 moves `snapConfigJSON`'s namespace list into `config.Namespaces` (`internal/config/autoupdate.go`). W-15 D7 adds `ha-api` to that list (`main.go:48` on main). On merge, `ha-api` goes into `config.Namespaces`. `TestNamespacesIncludeAutoUpdate` checks containment, so it stays green.
2. **`applyIngress`'s signature.** W-18 Task 12's `recreateHA` is a new caller: `if _, err := applyIngress(u.cli, u.cfg, false, u.out); err != nil` (`cmd/launcher/autoupdate.go`). W-15 D8 changes `applyIngress` to a three-state result (`ingressNone`/`ingressReloaded`/`ingressRestarted`) and gives it HA's reconcile action. On merge, `recreateHA` passes the `act` it already holds from `reconcile.Reconcile` and keeps ignoring the result (warning-only, D12).
3. **`reconcileSet` → `reconcileSetWith`.** W-18 Task 13 moves `reconcileSet`'s body into `reconcileSetWith(cli, cfg, force, haNoPull)`. W-15 changes the `applyIngress` call in that body. On merge, the change goes into `reconcileSetWith`; `reconcileSet` stays a one-line wrapper.
4. **The head of `run()`.** W-18 Tasks 13–14 dispatch `daemon` and `auto-update` before `loadConfig`, then take the CLI lock for `lockedCommand`s. W-15 D5 dispatches `api-token` before `requireDocker`, as `validate` is. On merge, `api-token` stays outside `lockedCommand`: it touches no container.
5. **`snap/snapcraft.yaml` and `cmd/launcher/snapcraft_test.go`.** W-18 Task 16 appends two apps that plug `docker` and `network`. W-15 D5 adds `network` to the daemon, reconcile, update, rollback and ingress apps, and appends an `api-token` app. Both only add lines next to each other; `TestAutoUpdateApps` checks only W-18's apps.
6. **README.** Each adds its own section; no shared lines.

## Decision coverage (D1–D26)

| D | What | Task(s) |
|---|---|---|
| D1 | one branch, one PR | Global Constraints; Task 18 |
| D2 | `auto-update.{enabled,window,keep}`, validated | 1, 17 |
| D3 | window in `docker.timezone` or local; `time/tzdata` | 2, 16 |
| D4 | `auto-update` and `auto-update-timer` apps, `start-timeout: 90m`, `network` | 16 |
| D5 | tick gating order; recovery first; `windowDone` only on completion | 14 |
| D6 | `run` ignores the window and never sets `windowDone`; `status` | 14, 17 |
| D7 | `--assume-running`, `--simulate-unhealthy` | 12, 14, 17 |
| D8 | pull `registry:channel`; `RepoDigest` filtered by repository; snapshot records it | 5, 7, 12 |
| D9 | two-stage decide | 8, 12 |
| D10 | health: running, 200 ≤ 15 min, 120 s settle, no recovery-mode line, stderr merged | 5, 9 |
| D11 | pre-check of the old HA | 9, 12 |
| D12 | order: stop -t 120 → snapshot → unpin → HA-only recreate without pull → digest check → health; failure split | 5, 12 |
| D13 | phase journal; recovery by phase × container; tick and daemon | 3, 11, 13, 14 |
| D14 | rollback: pin before rm, this run's snapshot, local old image; autoPin/bad; late unpin | 8, 12 |
| D15 | unhealthy rollback suspends; cleared by update/rollback or off-and-on | 12, 14, 15, 17 |
| D16 | HA only | 12 |
| D17 | one lock; non-blocking CLI and tick; blocking daemon that releases before logs | 4, 13, 14 |
| D18 | keep `auto-update.keep` snapshots; never manual/pre-update/partial | 10, 12 |
| D19 | image cleanup after every run that pulled | 5, 10, 12 |
| D20 | state file (mode 0644, G15); `status` lines and the hold hint | 3, 14, 17 |
| D21 | one `auto-update:` line per tick past gating; progress lines otherwise | 12, 14 |
| D22 | no notification (README); follow-up after W-15 per the controller's 2026-12-15 ruling | 17, 19 |
| D23 | manual update/rollback vs the auto-update memory; they end an unfinished run (G14) | 15 |
| D24 | enabling costs one restart; disabling keeps the pin (README, status) | 14, 17 |
| D25 | atomic snapshots for every caller | 7 |
| D26 | `NoPullIfPresent` | 6, 12, 13 |

Mutations M1–M27 → Task 18, with the plan's extra M11b, M14b, M15b, M17m, M19b, M28, M28b, N1, N2, R1, S1, L1 and L2.
