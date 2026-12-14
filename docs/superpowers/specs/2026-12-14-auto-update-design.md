# Opt-in automatic HA image updates: daily check, backup first, update, health check, auto-rollback

**Date:** 2026-12-14 (rev 3, after the re-review of 3e0f4c0)
**Wish:** W-18 (Chim). **Classification: bounded.** One new launcher subcommand (`auto-update`), two new snap apps, one new config namespace, a cross-command lock, a no-pull option on the reconcile ladder, atomic snapshots, and small changes to `update`, `rollback` and the daemon start. No new store-reviewed interface (`network` auto-connects).
**Status:** Draft for review (rev 3).
**Builds on:** `2026-06-21-ha-docker-snap-design.md` (HA versions are decoupled from snap revisions: an HA update is a `docker pull` + recreate, never a snap refresh) and `2026-11-14-addons-followups-design.md` (W-13: `BeforeSwap`, `ingress.Decide`, the log cursor). main is at fa9357b.

## Why

W-17 (the orjson CVE) found lav918 on HA 2026.11.1 while `stable` had moved to 2026.12.2. Nothing in the snap ever looks for a newer image: an image is pulled only when the HA container is first created, when a `snap set` changes its spec hash, or when someone runs `home-assistant.update` by hand. Upstream's Container install never updates itself either (the Supervisor does that on HA OS, and we have none). Joachim asked «Why doesn't HA Upgrade by itself?» and, of three offered answers (notify only, manual, automatic), picked «Auto-update wish»: opt-in, daily, backup first, automatic rollback.

## Goals, non-goals, anti-goals

- **Goals:** when enabled, HA follows its configured channel within a day of the tag moving, during a configurable night window; every update is preceded by a consistent snapshot of `/config`; an update that does not come up healthy is rolled back to that snapshot and the old image without anyone at the keyboard and without needing the registry; a digest that failed is not retried every night; an interrupted run is finished within the hour, whatever the window; every run leaves one journal line and a readable status.
- **Non-goals:** updating add-on images (D16); detecting integration-level regressions in an HA that does start normally (needs an API token, W-15); a phone or HA notification (W-15, D22); changing what the manual `update`/`rollback` force-recreate (W-7); the boot-time docker wait and the daemon's SIGTERM handler (W-10).
- **Anti-goals (a failure even if it "works"):** an update without a complete backup; a rollback loop that restarts HA every night; auto-update silently overriding a version the user pinned; two launcher processes recreating the HA container at the same time; HA created from an unverified image on a half-restored `/config`; auto-update turned on by a snap refresh rather than by the user.

## Current behaviour (verified in code at fa9357b; confirmed by the review)

- `reconcile.Reconcile` pulls before every create (`internal/reconcile/reconcile.go:53`) and every recreate (`reconcile.go:66-69`), whether or not the image is already local. The spec hash covers the image *reference string*, not the digest behind it (`internal/dockerargs/dockerargs.go:83`), so `ghcr.io/home-assistant/home-assistant:stable` hashes the same whatever `stable` points at.
- `ImageRef` is `registry@digest` when `image.digest` is set, else `registry:channel` (`dockerargs.go:34`); the channel defaults to `stable` (`internal/config/config.go:65`).
- `update` = `snapshot("pre-update")` then `applyReconcile(force=true)` (`cmd/launcher/main.go:240-246`). Force applies to the whole set, so add-ons are pulled and recreated too (W-7).
- `snapshot` tars `/config` from a throwaway container of the HA image while HA keeps running, writing straight to the final name `<name>.tar.gz`, and records the running container's repo digest in `<name>.image` (`main.go:365-374`, `internal/backup/backup.go:14-25`). A failed or killed tar leaves a truncated `<name>.tar.gz`. Snapshots are never pruned.
- `rollback` restores the *newest* `.tar.gz` of any prefix (`backup.go:69`) by first running `find /config -mindepth 1 -delete`, pins `image.digest` with `snapctl set` from the app and updates the loaded config to match (`main.go:396-399`), then force-reconciles the whole set (`main.go:376-405`).
- `Client.ImageDigest(container)` returns the first RepoDigest of the container's image, of whatever repository (`internal/docker/docker.go:91-109`); `Client.Pull` streams `docker pull` (stdout and stderr pass through) with 3 attempts (`docker.go:29-33`, `111`, `194-206`); `Client.Stop` is `docker stop` with docker's default 10 s grace (`docker.go:114`).
- The daemon reconciles once at start, then follows HA's log (`main.go:411-437`). `followHALogs` returns when the container stops or is removed (`cmd/launcher/logs.go:81-89`), so the daemon exits and systemd restarts it after 10 s (`snap/snapcraft.yaml:69-79`); the new daemon reconciles with `force=false`, which **starts a stopped HA** and **creates (after a pull of the floating tag) a missing one**. Its SIGTERM handler stops HA (`main.go:433`).
- Every subcommand loads the config (`main.go:224`) from the namespaces `image docker ingress addons` (`main.go:48`), then calls `requireDocker`, which prints guidance and exits when docker is not connected (`main.go:233`).
- The configure hook validates, prunes and restarts the daemon on every `snap set` (`snap/hooks/configure:7-19`).
- No app has the `network` plug (`snapcraft.yaml:68-103`); every docker call goes through dockerd, which does the network I/O.
- `preSwapIngress` already handles a stopped HA with a note and leaves the write to after the swap (`cmd/launcher/ingress.go:168-176`); with unchanged panels `ingress.Decide` then neither writes nor restarts (W-13 D6).

## Verified outside this repository (rev 2)

The review left three points unverified. All three were checked in upstream source on 2026-12-14:

- **V1 — HA's recovery mode answers the probe: verified.** `homeassistant/bootstrap.py` at tag 2026.12.2: `DEFAULT_INTEGRATIONS_RECOVERY_MODE = {"backup", "cloud", "frontend"}` (around line 285–289). `frontend/__init__.py` at the same tag: `ManifestJSONView` has `requires_auth = False` and `url = "/manifest.json"` (lines 700–710). So an HA in recovery mode returns 200 on `/manifest.json` and would pass a probe-only check. Every path into recovery mode logs a line containing `activating recovery mode` (case varies): lines 380 (`Failed to parse configuration.yaml: … Activating recovery mode`, error), 398 (`Unable to set up core integrations. Activating recovery mode`, warning), 408 (`Detected that %s did not load. Activating recovery mode`, warning) and 524 (`… was created by a newer version …; activating recovery mode; …`, error). Line 430 also logs `Starting in recovery mode`, but at info level. The same strings are on `dev` at 2da8a19.
- **V2 — the timer unit's start timeout: verified.** snapd `wrappers/internal/service_unit_gen.go` (master da62d85, lines 186–188) writes `TimeoutStartSec=` only when the app sets `start-timeout`. systemd.service(5): `TimeoutStartSec=` "defaults to DefaultTimeoutStartSec= …, except when Type=oneshot is used, in which case the timeout is disabled by default". Without `start-timeout`, the oneshot timer unit would therefore have **no** start limit.
- **V3 — `snapctl set` from an app does not run the configure hook: verified.** snapd `overlord/hookstate/hookmgr.go` (master da62d85, line 282): a snapctl call from an app gets an *ephemeral* context with no task. `overlord/configstate/hooks.go` lines 184–202: `ContextTransaction` commits the transaction in the context's `OnDone`. `daemon/api_snapctl.go` lines 106–111: for an ephemeral context, `context.Done()` runs right after the command. The value is committed directly, with no configure-hook task, so no `validate`, no prune and no daemon restart. This applies to `snapctl unset` too.

## Approaches considered

| | Scheduling | Change detection | Verdict |
|---|---|---|---|
| **A** | snap `timer:` app (oneshot, hourly tick), window from config | `docker pull <registry>:<channel>` through dockerd, compare the pulled RepoDigest with the running container's | **chosen** |
| B | goroutine loop inside the `daemon` | same as A | rejected: the daemon exits whenever HA stops (logs.go:81) and is restarted by every `snap set`, so a long-running update inside it would kill itself mid-swap; a crash in the updater would also take log following down |
| C | as A | registry `HEAD /v2/<repo>/manifests/<tag>` from Go (token dance per registry) | rejected: needs per-registry auth code (ghcr, Docker Hub, others) for a saving that does not exist: a `docker pull` of an unchanged tag transfers only the manifest, exactly what C fetches, and a changed tag must be pulled anyway. The RepoDigest is the index digest under both the classic and the containerd image store, so multi-arch needs no special handling |

Notify-only and manual were offered to Joachim and not picked.

## Design in one picture

```
hourly timer tick (gating reads only snapctl + the state file; no docker call)
   │
   ├─ state.phase ≠ idle?  → recover the unfinished run (D13)  — always, whatever enabled/window
   ├─ enabled? in window? not done this window?                (no → exit 0, silent)
   ├─ requireDocker, lock (non-blocking)                       (busy/not ready → one line, transient)
   ├─ decide, stage 1: suspended / user pin / unknown running digest → skip (no pull)
   ├─ pull <registry>:<channel> → candidate digest             (fail → transient, retry next tick)
   ├─ decide, stage 2: bad digest / up to date → skip
   ├─ pre-check: old HA healthy? (probe works on this box)     (no → skip "cannot verify")
   ├─ docker stop -t 120 homeassistant → snapshot auto-update-<ts> (atomic)
   │                                                           (fail → docker start, abort, transient)
   ├─ unpin if the pin is ours (snapctl + in-memory cfg)
   ├─ recreate HA only, no pull (local :channel = candidate) → verify running digest = candidate
   │       failure before rm → docker start, transient;  failure after rm → rollback
   ├─ health check (≤ 15 min to first 200, 2 min settle, no recovery-mode line)
   │     healthy   → success, prune auto-update snapshots (D18)
   │     unhealthy → rollback: pin image.digest=<old> first, remove HA, restore this snapshot,
   │                 recreate HA from the local old image (no pull), health check again,
   │                 remember the bad digest
   └─ remove unused HA images (keep running, candidate, previous; D19),
      phase idle, release lock, write status
```

## Decisions

### Shape and scheduling

**D1. Bounded, one branch (`feat/auto-update`), one PR.** *Reason:* everything lives in the launcher and the snap recipe; the parts (lock, state, decision, health, orchestration) are only testable and useful together.

**D2. Config namespace `auto-update`, three keys, off by default:**

| Key | Default | Meaning |
|---|---|---|
| `auto-update.enabled` | `false` | master switch |
| `auto-update.window` | `03:00-05:00` | local `HH:MM-HH:MM`, may wrap midnight, at least 60 minutes long |
| `auto-update.keep` | `3` | how many `auto-update-*` snapshots to keep (≥ 1) |

`auto-update` joins the namespace list in `snapConfigJSON` (`main.go:48`) and `config.Parse`; `Validate` rejects a malformed or shorter-than-60-minute window and `keep < 1`, so a bad `snap set` is refused atomically by the configure hook as today. *Reason:* he asked for opt-in; the window keeps the restart out of the day, and the 60-minute floor guarantees an hourly tick lands in it. No `schedule` key beyond the window: once a day is what he picked.

**D3. The window is evaluated in `docker.timezone` when set, else the host's local time (`time.Local`); the binary embeds `time/tzdata`.** *Reason:* `docker.timezone` is what HA itself runs in and what he reads on screen; embedding tzdata removes any dependency on zoneinfo being visible inside strict confinement.

**D4. Two new apps.** `auto-update` (a command: `run`, `status`) and `auto-update-timer` (`command: bin/launcher auto-update tick`, `daemon: oneshot`, `timer: 00:00-24:00/24`, `start-timeout: 90m`). Both plug `docker` and `network`. *Reason:* a snap `timer:` is baked into `snap.yaml` and cannot follow `snap set`, so the timer only ticks hourly and the launcher decides; a separate command app gives a clean `home-assistant.auto-update status` without relying on /snap/bin wrappers for service apps. A gated-out tick costs five `snapctl get` calls and one state-file read, and exits. `start-timeout: 90m` is set on purpose. Without it the oneshot unit has no start limit at all (V2), so a wedged docker call would hold the lock for days and block every manual command. 90 minutes is twice the longest run after the pull: an update followed by a rollback, about 45 minutes under D10's bounds. The image pull before it is not bounded and can be slow on cabin Wi-Fi. A kill during the pull is harmless: no phase has been written yet (phase idle), nothing was stopped, and the next tick in the window retries. If the timeout kills a later step, D13 recovers it. `network` (auto-connected) is needed only for the health probe (D10).

**D5. Tick gating happens before `requireDocker` and before the lock, and reads only snapctl and the state file.** Order: (1) `state.phase ≠ idle` → recovery (D13), regardless of `enabled`, window and `windowDone`; (2) disabled → clear `suspended` (D15), exit 0 silently; (3) outside the window, or `windowDone` = the current window occurrence's start → exit 0 silently; (4) `requireDocker` — not ready → one `auto-update:` line, transient; (5) take the lock. `windowDone` is set only when a run *completed* (up to date, skipped by rule, updated, rolled back); a transient failure (docker not ready, pull failed, lock busy, snapshot failed) leaves it unset, so the next hourly tick inside the same window retries. *Reason:* bounded retries (window hours per night) without a retry loop; a Pi that is off during the window simply misses that night; an unconnected box prints nothing hourly (D21); an interrupted run is never left waiting for the next night.

**D6. `home-assistant.auto-update run` runs one check now, ignoring the window, `windowDone` and `enabled`, and does not set `windowDone`; `status` prints the state (D20).** *Reason:* explicit by the person at the keyboard, needed for acceptance, and a manual run must not consume the night's scheduled check.

**D7. Two rehearsal flags on `run`, documented as testing aids: `--assume-running <digest>` (treat the running digest as this in `decide`, so an up-to-date box takes the update path and recreates HA on the same image) and `--simulate-unhealthy` (the post-update health check reports unhealthy without probing; never affects the pre-check or the post-rollback check).** *Reason:* lav918 is on the newest `stable`, and every way to put it behind by hand (`snap set image.digest`, `image.channel=<tag>`) triggers an immediate configure-hook recreate; without these flags the update and rollback paths could only be tested when upstream next moves.

### Change detection

**D8. Detection = `docker pull <registry>:<channel>` (the existing `Client.Pull`, 3 attempts), then candidate = the RepoDigest *of `image.registry`* of that local tag; compared with the running container's RepoDigest of `image.registry`.** A new `Client.RepoDigest(imageOrContainer, repo)` filters the RepoDigests by repository; `snapshot` records the same filtered digest. The pull always uses `registry:channel`, never `ImageRef`, so it works while an auto pin (D14) is in place. *Reason:* see approach C. Filtering by repository avoids comparing against a digest of another repository the same image ID happens to carry (`docker.go:100-107` takes the first of any). Cost is one registry token plus one manifest GET per night against ghcr. The image download happens only when the tag moved, and before HA is stopped, which keeps the outage short.

**D9. `decide` runs in two stages so a run that will skip never pulls.** Stage 1 (no network): suspended (D15) → "suspended after a failed rollback"; `image.digest` set and not our auto pin → "pinned by image.digest, auto-update leaves it"; running digest of `image.registry` unknown (locally built image) → "cannot compare". Stage 2 (after the pull): candidate = remembered bad digest → "<digest> failed on <date>; waiting for a newer one"; candidate = running → "up to date". Otherwise → update (unpinning first when the pin is ours, D14). Beta, dev and a fixed version tag need no special case: a fixed tag never moves, and dev/beta move as often as the user chose by picking them. *Reason:* the user's pin always wins (anti-goal); a pinned or suspended install must not download a >1 GB image every time `stable` moves that is never used or cleaned (review finding 4); everything else falls out of comparing digests.

### Health

**D10. "Healthy" = all of:** the container is running and not restarting; `GET http://127.0.0.1:8123/manifest.json` answers 200 within **15 minutes** of the new container's start (poll every 10 s; if the plain-HTTP attempt fails at the TLS/protocol level, `https://` with certificate verification off, since it carries no credentials); then a **120-second settle** in which the container stays up with an unchanged `State.StartedAt` (a crash under `--restart=unless-stopped` changes it), ending in a second 200; and **`docker logs --since <start>` of the new container holds no line containing `activating recovery mode` (case-insensitive)**. That marker is shared by all four warning/error paths into recovery mode at HA 2026.12.2 (V1). It is kept as one constant, with a fixture test built from those four lines. **The log is read with stdout and stderr merged**, through a new runner method `CombinedOutput` behind `Client.LogsSince(name, since)`. HA logs to stderr: `bootstrap.py` calls `logging.basicConfig()`, whose handler writes to `sys.stderr`; the image's s6 run script execs python with no redirect; and the container has no TTY (`BuildRunArgs` passes no `-t`). So `docker logs` emits HA's lines on *its* stderr, and the existing `Output` (`docker.go:24-27`) would return none of them (re-review R2). The health result reports how many HA log records it scanned, meaning lines in HA's format `<date> <time> <LEVEL> (<thread>) [<logger>] …`, so the device check (S5) can see that the reader really receives HA's output. Probed from the host netns: under model A HA is on the host network, under model B 8123 is published on all addresses. *Reason:* rollback is for "HA does not come up, crash-loops, or comes up only in recovery mode", and this catches all three without a token. Recovery mode serves the frontend and therefore a 200 (V1), yet it is exactly the breaking-change failure an automatic upgrade can cause. A log scan catches it without a token. A changed log string upstream can only make the check miss recovery mode; it can never cause a false rollback. `/manifest.json` is served by HA's own frontend without auth; 15 minutes covers a first boot that runs recorder migrations on a Pi; the settle catches a crash a minute after start. An HA that starts normally but has a broken integration passes, by design (non-goal; W-15).

**D11. Pre-check: the old HA must answer the probe (one 200, no settle) before anything is stopped; if not, skip with "Home Assistant isn't answering on 127.0.0.1:8123; the update could not be verified, so it was not attempted".** *Reason:* it proves the probe works on this install (a custom `server_port` or a broken HA would otherwise make every update roll back) and never updates an already-broken HA. No port/URL key: lav918 uses 8123, and the skip message says why; a key can come later if someone needs it.

### Sequence

**D12. Order: stage-1 decide → pull → stage-2 decide → pre-check → record the running digest → `docker stop -t 120 homeassistant` → snapshot `auto-update-<ts>` (D25, digest = the recorded one) → unpin if ours (D14) → recreate HA only, without a pull (D26) → verify the new container's RepoDigest = candidate → health (D10).** Failure handling:
- snapshot fails → `docker start homeassistant`, delete the partial, abort without updating, transient;
- recreate fails *before* `rm` (`BeforeSwap` or anything before removal) → `docker start homeassistant`, re-pin if we unpinned, transient;
- recreate fails *after* `rm` (`run` failed), or the running digest ≠ candidate → treated as unhealthy → rollback (D14).

Recreate = `reconcile.Reconcile(cli, haSpec, force=true)` on the HA spec from `buildContainerSpecs`, with its `BeforeSwap` as `reconcileSet` wires it, preceded by `EnsureNetwork` under model B and followed by `applyIngress` (warning-only) — the HA half of `reconcileSet`, not `reconcile.Set`. *Reason:* backup first is his requirement; stopping HA cleanly (120 s grace, not docker's 10 s, so HA finishes its shutdown and the recorder closes the database) makes the tar consistent, and the only time this snapshot is used is a rollback, which must yield a working database; the extra outage falls in the night window. Calling `Reconcile` on the HA spec alone keeps add-ons untouched (D16) without changing `Set`, so W-7 stays its own change. `preSwapIngress` already notes a stopped HA and defers the write (ingress.go:168), and unchanged panels cause no extra restart. Verifying the digest after the recreate guarantees that what is health-checked, and possibly recorded as `bad`, is the candidate.

**D13. Each run journals its phase to the state file before each step (`stopped`, `snapshotted`, `unpinned`, `recreating`, `checking`, `rolling-back`, `rollback-checking`), with the run record (old digest, candidate, snapshot name, whether we unpinned). The phase is idle only between runs. An unfinished run is finished by whoever next holds the lock, and only after re-reading the phase under the lock.** A live `run` holds the lock with phase ≠ idle, so a tick that cannot take the lock treats the run as live, not unfinished: it logs nothing and retries next hour (R3). What recovery does depends on the phase and on **the HA container that actually exists**, read as its RepoDigest of `image.registry` (D8):

| Phase | HA container now | Daemon (start, under the lock, before its reconcile) | Tick (hourly, D5 step 1) |
|---|---|---|---|
| `stopped`, `snapshotted` | old (stopped) | reconcile; the stopped HA is started | delete the run's `.partial` files; re-pin if we unpinned; "interrupted before the update"; phase idle |
| `unpinned`, `recreating` | old (never swapped) | re-pin if we unpinned (snapctl + loaded cfg) **before** the reconcile, so the spec hash matches the old container and nothing is pulled or recreated; phase idle | as the daemon, if the daemon has not run yet; "interrupted before the update" |
| `unpinned`, `recreating`, `checking` | candidate | reconcile (start it if stopped); leave the phase | health check (D10, full bounds): healthy → success; unhealthy → rollback |
| `unpinned`, `recreating`, `checking` | absent, or a digest that is neither old nor candidate | rollback path (below) | rollback path |
| `rolling-back` | any | rollback path | rollback path (if the daemon has not run yet) |
| `rollback-checking` | old | reconcile (start it if stopped); leave the phase | health check; unhealthy → suspend (D15) |

The **rollback path**: make sure `image.digest` = old digest (snapctl and the loaded cfg), `rm -f -v homeassistant` (absent is fine), restore the recorded snapshot again, recreate HA from the pinned, local old image without a pull (D26), phase `rollback-checking`. Every daemon reconcile during a non-idle phase sets `NoPullIfPresent` on the HA spec (D26). The daemon never health-checks, because it must not hold up log following for up to 17 minutes.

Remove, restore and pin are idempotent, so redoing them is safe. *Reason:* a snap refresh stops the timer's unit with SIGTERM mid-run, and a power cut on the cabin Pi is a known event. The kernel frees the `flock` when the process dies, and 10 s later the daemon reconciles. Without this, the daemon would create HA from the floating tag (the unverified candidate) on a half-restored `/config` (review finding 1). Branching on the container that exists, and not on the phase alone, closes two more holes (re-review R1). First, after a kill between the unpin and the `rm`, a plain reconcile would see a changed spec hash and pull the floating tag. Second, the tick would roll back a healthy *old* HA (losing data back to the snapshot) and record a candidate that never ran as `bad`. The daemon only makes the box safe (right image, whole config); the tick, which may take its time, decides health within the hour.

### Rollback and loop prevention

**D14. Rollback = phase `rolling-back` → `snapctl set image.digest=<old digest>` and set `cfg.ImageDigest` in memory → `rm -f -v homeassistant` → `RestoreArgs` with *this run's* snapshot (not "newest") → recreate HA from the local old image without a pull (D26) → phase `rollback-checking` → health check (D10, without the rehearsal flag).** The state records `autoPin = <old digest>` and `bad = {digest: candidate, at}`. On a later run, a config digest equal to `autoPin` counts as ours: in stage 2, when the candidate differs from `bad`, the run proceeds and **unpins only just before the recreate** (after stop and snapshot): `snapctl unset image.digest` *and* `cfg.ImageDigest = ""` in the loaded config, as `runRollback` does for its pin (`main.go:399`); when it equals `bad`, it skips. *Reason:* pinning is how the manual rollback already holds the old image across reboots and `snap set`s, and without a pin the next daemon recreate would pull the floating tag straight back to the bad image; pinning *before* removing HA means an interruption at any later point leaves the daemon pointed at the old image; unpinning late means an aborted run never leaves an unpinned box whose next recreate takes an unverified tag without a backup; clearing the in-memory digest is what makes the recreate use `registry:channel` at all (review finding 6); tracking the pin's owner stops a single failure from disabling auto-update for good, and `snap get home-assistant image` shows plainly what is running.

**D15. A rollback that is itself unhealthy suspends auto-update** (`suspended = true`, error line, exit non-zero) and does nothing further. Cleared by a manual `update` or `rollback`, or by turning auto-update off and on again (a tick that finds `enabled=false` clears `suspended`; it makes no docker call). *Reason:* at that point something other than the image is wrong; more automatic recreates would only make it worse.

**D16. Scope: the HA container only.** Add-ons keep their own images; auto-update never pulls or recreates them. *Reason:* add-on images are arbitrary, have no health definition here and their data volumes are not in the snapshot, so they cannot be rolled back; aligns with W-7.

### Concurrency, snapshots, disk

**D17. One lock, `$SNAP_COMMON/launcher.lock` (`flock`), taken before the config is loaded; the holder writes `<command> <pid> <start RFC3339>` into the file after acquiring.**
- Auto-update `tick`/`run`: non-blocking; busy → "`<holder>` has been running since HH:MM; retrying next tick" (transient).
- The mutating CLI commands `reconcile`, `update`, `backup`, `rollback`, `install`, `ingress sync`: non-blocking; busy → fail with "`<holder>` is running since HH:MM (see `home-assistant.auto-update status`); try again when it has finished".
- The daemon: **blocking** before its start reconcile and D13 recovery, logging once what it waits for; it **releases the lock right after the start reconcile**, before `followHALogs`.
- `check-config`, `cli`, `status`, `validate`, `prune-config`: no lock.

*Reason:* without it, the daemon — restarted 10 s after auto-update stops or removes HA (logs.go:81) — would start HA in the middle of the snapshot or create it from the floating tag in the middle of a rollback. Taking the lock before `loadConfig` makes the daemon reconcile against the `image.digest` a rollback just pinned. Releasing it before following logs is what lets any other command run at all (the daemon follows logs for days); naming the holder keeps the message true when it is the daemon's first-create pull rather than an auto-update. `$SNAP_COMMON` is shared by old and new revisions during a refresh; a dead holder's `flock` is released by the kernel.

**D18. Snapshot retention: after a successful update, delete `auto-update-*` snapshots (`.tar.gz` and `.image`) beyond the newest `auto-update.keep`; `manual-*`, `pre-update-*` and anything ending in `.partial` are never touched by retention.** The selection is a pure function over the `ls` output. *Reason:* each update writes a full `/config` tarball (recorder database included) to the backups volume on a Pi; at HA's release pace (~5 stable moves a month) that grows without bound. The user's own snapshots are not ours to delete; partials are D25's.

**D19. Image retention, after every completed run that pulled (up to date, skipped in stage 2 or by the pre-check, updated, rolled back): keep the local images of `image.registry` whose digest is in {the running digest, the candidate just pulled, `state.previous`}, and remove every other image of that repository (`docker image rm <id>`, never `-f`; an in-use image fails harmlessly).** `state.previous` is the digest replaced by the last successful update, or the old digest of a rollback. A run skipped in stage 1 pulls nothing and removes nothing. *Reason:*
- Each HA image is over 1 GB on a Pi.
- An image pulled and then not used (a bad candidate, a skipped update, the losing side of a rollback) would otherwise stay on disk for good.
- The latest candidate is kept so the next night's stage-2 pull of an unchanged bad tag is a manifest-only no-op, not another 1 GB download.
- `previous` is kept so the automatic rollback needs no registry (D26). A manual `rollback` still pulls by digest as today (D26 does not change it). With the image local, that pull fetches only the manifest, but it does need the network.
- Anything older can still be pulled by digest.

This caps the repository at three images. Today the manual `update` also leaks one image per run; that stays as is (out of scope).

**D25. Snapshots are written atomically, for every caller (auto-update, `update`, `backup`):** the script writes `<name>.image.partial` and `<name>.tar.gz.partial`, then renames the `.image` and, last, the `.tar.gz`; on a failed `docker run` the launcher deletes `<name>.*.partial`; D13 deletes a killed run's partials. `ParseLatest` already keys on the `.tar.gz` suffix, so a `.partial` is never picked. *Reason:* a truncated `<name>.tar.gz` (disk full, which the risks anticipate, or a kill mid-tar) would be picked as the newest by a later manual `rollback`, which deletes `/config` before the tar fails (review finding 3). The change is in shared code because the manual commands have the same hole, and fixing it for one caller only would leave the trap in place.

**D26. The reconcile ladder gets a per-spec `NoPullIfPresent bool`: when set and `docker image inspect <image>` succeeds, `Reconcile` skips the pull on create and recreate; otherwise it pulls as today.** Auto-update sets it on the HA spec for the update recreate (the local `registry:channel` is the candidate it just pulled), the rollback recreate (`registry@<old>`, kept local by D19), and the daemon's D13 recovery reconcile. No other caller sets it. *Reason:* `Reconcile` pulls before every create and recreate (reconcile.go:53, :69); a rollback that needs the registry fails exactly when the cabin's Wi-Fi or ghcr is down, leaving HA absent and the daemon looping on the same pull (review finding 2); a re-pull of the tag during the update could also fetch an image newer than the candidate if the tag moved again in between. Default off keeps every existing path byte-identical.

### Visibility

**D20. State file `$SNAP_COMMON/auto-update/state.json`** (written atomically: temp + rename): `lastRun` {at, result, message}, `windowDone`, `phase` + run record (old digest, candidate, snapshot name, whether we unpinned), `autoPin`, `bad`, `previous` (D19), `suspended`. `home-assistant.auto-update status` prints it as a few human lines: enabled, window and next occurrence, last result, running digest, any pin/bad/suspended, and — when an auto pin is in place — "HA is held at <digest> after a failed update; `sudo home-assistant.update` returns to <channel>". *Reason:* readable over SSH or by an agent without a token; `$SNAP_COMMON` so a snap revert does not resurrect stale state.

**D21. Every tick that passes gating writes exactly one summary line starting `auto-update:` to stdout (the journal: `snap logs home-assistant.auto-update-timer`), plus progress lines during an update; a gated-out tick logs nothing.** *Reason:* a greppable line per night without hourly noise.

**D22. No HA or phone notification in this wish.** Once W-15 provides a token, a result other than "up to date" should raise an HA persistent notification; this is to be put on W-15 when that wish is planned. *Reason:* both need an HA token, which W-15 owns; the brief asks to stay token-free unless justified.

### Interaction with the manual commands

**D23. Manual `update` clears `bad`, `suspended`, and an auto pin (unsets `image.digest` and clears `cfg.ImageDigest` when it equals `autoPin`) before its snapshot; manual `rollback` clears `autoPin` (its pin is the user's) and `suspended`.** Both keep their current behaviour otherwise (whole-set force, W-7). *Reason:* `update` by hand means "I want the latest now", which must not be blocked by the auto-update's memory; a manual rollback is a user decision and its pin must not be silently lifted.

**D24. Enabling auto-update costs one HA restart**, because every `snap set` restarts the daemon and its SIGTERM handler stops HA (main.go:433). **Disabling it leaves an auto pin in place** (HA stays on the old digest until `home-assistant.update`), stated in the README and by `status` (D20). Neither is changed here. *Reason:* the restart is W-10's handler; clearing the pin on disable would make the next daemon recreate take an unverified tag without a backup, which is worse than a visible, documented hold.

## Test cases (for the plan's TDD tasks)

- **T1** Config: defaults (`enabled=false`, window `03:00-05:00`, keep 3); `auto-update` in the namespace list; `Validate` rejects `25:00-03:00`, `03:00-03:30`, `abc`, `keep=0`; accepts `23:30-01:00` (wrap).
- **T2** Window: `inWindow` and `windowStart` for a plain and a wrapping window, at the edges, in `Europe/Oslo` across a DST change; `docker.timezone` empty → `time.Local`.
- **T3** Tick gating: phase idle + disabled → no docker call, no `requireDocker`, no output, `suspended` cleared; outside window → same (minus the clear); `windowDone` = current window start → no-op; phase ≠ idle + disabled + outside window → recovery runs; a transient result leaves `windowDone` unset; `run` never sets `windowDone`.
- **T4** `decide`: each D9 row in order; stage-1 skips make no pull call (recorded calls); auto pin + new candidate → update; auto pin + bad candidate → skip; user pin with `autoPin` set to another digest → skip.
- **T5** Health (fake clock, fake inspector, `httptest` servers, fake logs): 200 at once + stable 120 s + clean log → healthy; never 200 → unhealthy at 15 min; 200 then `StartedAt` changes during settle → unhealthy; container not running → unhealthy immediately; plain HTTP fails at TLS level + https 200 → healthy; 200 + stable + the recovery-mode line in the log → unhealthy.
- **T6** Orchestration order (fake runner records calls): pull → probe old → `stop -t 120` → snapshot (digest = old) → unpin (when ours) → `rm -f -v homeassistant` → `run` (no `pull` between unpin and `run`) → digest check → probe new; no call names an add-on container; no `pull` of an add-on image.
- **T6a** Unpin: with an auto pin, `snapctl unset image.digest` is issued after the snapshot and the `run` args end in `registry:channel`, not `registry@<pin>`.
- **T7** Snapshot fails → `start homeassistant`, partial deleted, no `rm`, result transient.
- **T7a** Recreate failure before `rm` → `start homeassistant`, re-pin, transient; `run` failure after `rm` → rollback; digest after recreate ≠ candidate → rollback.
- **T8** Unhealthy → `snapctl set image.digest=<old>` *before* `rm`, restore of *this* snapshot name (not the newest, with a newer `manual-*` present), recreate without `pull` while `image inspect` succeeds, probe; state has `autoPin`, `bad`.
- **T9** Unhealthy rollback → `suspended`, non-zero exit, no further docker calls.
- **T10** Tick recovery, one case per D13 table row: `stopped` → partial deleted, no rollback, re-pin when unpinned; `unpinned` + old container present → re-pin, no health check, no rollback, no `bad` recorded, phase idle; `recreating` + candidate present + unhealthy → rollback to the recorded snapshot; `checking` + candidate + healthy → success; `checking` + absent → rollback path; `rolling-back` → pin, restore repeated; `rollback-checking` + unhealthy → suspended. A tick that cannot take the lock while phase ≠ idle does nothing (a live run).
- **T10a** Daemon recovery: phase `rolling-back` (and `recreating` with HA absent) → pin set and cfg updated, `rm`, restore, create from `registry@<old>` with **no `pull` call** and no create from `registry:channel`; phase `unpinned` + old container present → `snapctl set image.digest=<old>` before the reconcile, the reconcile issues **no `pull`, no `rm`, no `run`**, phase idle; phase `checking` + candidate → reconcile, no health check, phase unchanged.
- **T11** Retention selection: keep newest N `auto-update-*` by timestamp, pairs `.tar.gz` and `.image`, never `manual-*`/`pre-update-*`/`*.partial`; image-cleanup selection keeps {running, candidate, previous} and only touches `image.registry`. It runs after an update, a stage-2 skip, a pre-check skip and a rollback, and never after a stage-1 skip.
- **T12** Lock: a second non-blocking acquire fails while held and its message names the holder and start time from the file; a blocking acquire returns after release; the daemon acquires before `loadConfig` and **releases before `followHALogs`** (call order recorded).
- **T13** Manual `update` with `autoPin` = config digest → `snapctl unset image.digest`, `cfg.ImageDigest` cleared (the reconcile uses `registry:channel`), `bad` cleared; with a user pin → no unset. Manual `rollback` clears `autoPin`.
- **T14** State file: round trip; atomic write (temp file renamed); missing file → zero state (phase idle).
- **T15** `snapcraft_test.go`: `auto-update-timer` has `daemon: oneshot`, `timer: 00:00-24:00/24`, `start-timeout: 90m`, plugs `docker` and `network`; `auto-update` exists.
- **T16** `--assume-running` changes only the running digest used by `decide`; `--simulate-unhealthy` fails only the post-update check, never the pre-check or the post-rollback check.
- **T17** `SnapshotArgs` script writes `.partial` names and renames the `.tar.gz` last; `ParseLatest` ignores `x.tar.gz.partial`.
- **T18** `Reconcile` with `NoPullIfPresent`: image present → no `pull` on create and on recreate; image absent → `pull` as today; flag unset → `pull` exactly as today (existing tests unchanged).
- **T20** Log reading at the runner level: the real `execRunner.CombinedOutput` on a command that writes the recovery-mode marker to **stderr** (e.g. `sh -c 'echo … >&2'`) returns it, and the health check fed through it reports unhealthy; through `Output` it would not (M27).
- **T19** `RepoDigest` filtering: an image with RepoDigests of two repositories returns the one of `image.registry`; none of it → "".

## Mutation targets (each must turn a test red)

- **M1** Pull `ImageRef` instead of `registry:channel` → T4/T6 (auto pin case never updates).
- **M2** Skip the user-pin check → T4.
- **M3** Ignore `bad` → T4.
- **M4** Snapshot before `docker stop` → T6.
- **M5** Restore the newest snapshot instead of this run's → T8.
- **M6** Drop the settle period → T5 (crash during settle).
- **M7** Drop the https fallback → T5.
- **M8** Force the whole set (`reconcile.Set(..., true)`) → T6 (add-on calls appear).
- **M9** Set `windowDone` on a transient failure → T3.
- **M10** Daemon loads config before taking the lock → T12.
- **M11** Retention deletes a `manual-*` → T11.
- **M12** Skip the pre-check → T6/T16.
- **M13** Tick recovery treats `stopped` as needing rollback → T10.
- **M14** Gate recovery behind `enabled`/window → T3.
- **M15** Daemon ignores phase `rolling-back` (plain reconcile) → T10a (a create from `registry:channel` with a `pull` appears).
- **M25** Recovery branches on the phase only (ignores the container's digest) → T10/T10a (the old-container rows roll back or pull).
- **M26** Tick recovery runs without taking the lock → T10 (the live-run case acts).
- **M27** Read the container log with stdout only (`Output`) → T20.
- **M16** Pin after `rm` instead of before → T8.
- **M17** Keep `cfg.ImageDigest` after the unpin → T6a/T13.
- **M18** Pull before stage-1 decide → T4.
- **M19** Ignore `NoPullIfPresent` → T18/T10a.
- **M20** Write the final `.tar.gz` name directly → T17.
- **M21** Daemon keeps the lock through `followHALogs` → T12.
- **M22** Drop the recovery-mode log check → T5.
- **M23** `RepoDigest` returns the first of any repository → T19.
- **M24** Run image cleanup only after a successful update → T11 (the bad candidate of an older night survives a rollback run).

## Device acceptance on lav918

Agent steps; the worker that runs them takes an SSH master per the device notes and touches only the home-assistant snap. Before starting: record HA `StartedAt`, the add-on containers' `StartedAt`, `snap get -d home-assistant`, the backups volume listing and `docker images`. Restore `auto-update.*` to his chosen setting at the end.

- **S1** Agent: after refresh to the branch build, `snap get home-assistant auto-update` is empty, `home-assistant.auto-update status` says disabled, and a timer tick (`snap restart home-assistant.auto-update-timer`) logs nothing and starts no container; `systemctl show -p TimeoutStartUSec snap.home-assistant.auto-update-timer.service` shows 1h 30min.
- **S2** Agent: `snap set home-assistant auto-update.window=25:00-03:00` is refused with the validation message; `auto-update.enabled=true` with a valid window is accepted (one HA restart, D24).
- **S3** Agent: `sudo home-assistant.auto-update run` on the newest `stable` → one `auto-update: up to date (<digest>)` line, no snapshot added, HA `StartedAt` unchanged.
- **S4** Agent: `curl -s -o /dev/null -w '%{http_code}' http://127.0.0.1:8123/manifest.json` on the host → 200 (confirms D10's endpoint on HA 2026.12).
- **S5** Agent: `run --assume-running sha256:<zeros>` → snapshot `auto-update-<ts>` created while HA was stopped (journal order), no `.partial` left, HA recreated once with no image download, health passed in a recorded number of seconds with a non-zero count of HA log records scanned (R2: the reader receives HA's stderr), add-on `StartedAt` unchanged, `status` shows success.
- **S6** Agent: during S5, `sudo home-assistant.reconcile` fails with a message naming the auto-update holder and its start time, and `snap restart home-assistant.daemon` makes the daemon wait (journal) and follow logs after the run; afterwards `home-assistant.reconcile` succeeds while the daemon is following logs (the lock was released).
- **S7** Agent: `run --assume-running sha256:<zeros> --simulate-unhealthy` → rollback: `image.digest` set to the running digest, this run's snapshot restored, HA recreated without a pull, healthy after rollback; `status` shows `bad` = current stable digest and the auto-pin hint.
- **S8** Agent: `run` again → `auto-update: <digest> failed on <date>; waiting for a newer one`, no pull, no container touched.
- **S9** Agent: `sudo home-assistant.update` → `image.digest` unset, `bad` cleared, HA on `stable`.
- **S10** Agent: after four rehearsed updates, exactly `keep`=3 `auto-update-*` snapshots remain and every `manual-*`/`pre-update-*` is still there.
- **S11** Agent: right before this step, set `auto-update.window` to one starting at the next full hour (≥ 60 min); the timer fires at that hour and logs one `auto-update:` line; `snap restart home-assistant.auto-update-timer` later in the same window logs nothing.
- **S12** Agent (interruption): start `run --assume-running sha256:<zeros> --simulate-unhealthy`, and once `home-assistant.auto-update status` (or the run's own terminal output) shows phase `rolling-back`, stop that process by its PID; within 10 s the daemon logs the recovery, HA comes up on the old digest without a pull and with a complete `/config`, and the next timer tick (`snap restart home-assistant.auto-update-timer`) finishes with a health check; then `sudo home-assistant.update` to clean up.
- **S13** Agent (when upstream next moves `stable`, if it does during acceptance): lav918 updates itself in the window; the journal shows the update and health lines and `status` the new digest.

## Risks

- **`/manifest.json` semantics** may change upstream; S4 pins it to what HA 2026.12 serves, and the pre-check (D11) turns a changed endpoint into "skipped", never into a rollback.
- **The recovery-mode string** may change between HA versions. A changed string makes D10 miss recovery mode; it can never cause a false rollback. The string is verified at 2026.12.2 (V1).
- **Long first boot** (a large recorder migration on a Pi) could exceed 15 minutes and trigger a needless rollback; the rollback is safe (pinned, data restored, no registry needed) and S5 records the real start time on lav918 to check the margin.
- **Data written between snapshot and rollback** (minutes) is lost on rollback, as with the manual rollback today.
- **Disk:** a snapshot needs room for a full `/config` tarball; a full disk fails the snapshot, which aborts the update (D12) and leaves no truncated snapshot (D25).
- **`snapctl set`/`unset` from the app** commits directly, without the configure hook (V3). So the pin is not validated and the daemon is not restarted by it. That is what D13/D14 assume: the run itself updates the in-memory config and recreates HA. The digest written is one docker itself returned, so skipping validation loses nothing.
- **`docker.go` `Output` drops stderr** (`docker.go:24-27`, W-10) for inspect-style calls; pulls and runs stream both streams and are unaffected.

## Left to the builder

- File placement and names (a `internal/autoupdate` package for the pure parts — window, decide, health, retention, state, recovery — is the natural home), the exact log wording beyond the `auto-update:` prefix, and the poll interval inside D10's bounds.
- Verify with `snapcraft pack`/lint that `daemon: oneshot` + `timer:` + `start-timeout:` are accepted for core26 before relying on them.
- Re-check V1's marker against `bootstrap.py` of the stable that is current when the plan is written, and record the lines in the plan.

## Changes from rev 1 (review of 72702e0)

| Finding | Change |
|---|---|
| 1 recovery gated, daemon not | D5 (recovery before gating), D13 (daemon recovery under the lock), D14 (pin before rm); T3, T10a; M14, M15, M16; S12 |
| 2 rollback needs the registry; recreate failure; tag drift | D26 (`NoPullIfPresent`), D12 (failure split, digest check); T7a, T18; M19 |
| 3 partial snapshots | D25; D18 ignores partials; T17; M20 |
| 4 pull before decide | D9 two stages; T4; M18 |
| 5 lock release, holder, gating before requireDocker | D17, D5; T12; M21; S6 |
| 6 unpin not in cfg, unpin timing | D14, D23; T6a, T13; M17 |
| 7 recovery mode | D10 log scan, risk; T5; M22 |
| 8 stop grace | D12 `stop -t 120`; T6 |
| 9 S11 window, run and windowDone | D6; S11 rewritten |
| 10 RepoDigest of any repo | D8 `RepoDigest(…, repo)`; T19; M23 |
| 11 pin after disable | D24, D20 status hint |
| 12 start timeout | D4 `start-timeout: 90m`; T15; S1 |
| 13 stderr wording, snapctl count | Risks, D4 |
| brief: clean up a pulled, unused image | D19 keep-set after every run that pulled; T11; M24 |
| unverified: recovery mode answers the probe | V1 verified (yes) → D10 marker fixed |
| unverified: oneshot start timeout | V2 verified (none by default) → D4 explicit 90m |
| unverified: `snapctl set` from an app and the configure hook | V3 verified (no hook) → Risks, D14 |

## Changes from rev 2 (re-review of 3e0f4c0)

| Re-review point | Change |
|---|---|
| R1 recovery of `unpinned`/`recreating` with the old container present | D13 now branches on the container that exists (table); T10, T10a rows; M25 |
| R2 recovery-mode scan reads stdout only, but HA logs to stderr | D10: `CombinedOutput` / `LogsSince`, a count of HA records scanned; T20; M27; S5 |
| R3 tick recovery vs. a live run | D13: lock first, phase re-read under it; T10 live-run case; M26 |
| R4 manual rollback and D26 | D19 reworded (manual rollback still pulls by digest) |
| R5 S12 watched the journal | S12 uses `status` or the run's output |
| R6 90m leaves out the pull | D4 reason amended |

## Open questions (for Joachim)

None. Every point in the brief has a decision above with its reason; the defaults (off, 03:00–05:00, keep 3) are his to change with `snap set`.
