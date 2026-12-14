# Opt-in automatic HA image updates: daily check, backup first, update, health check, auto-rollback

**Date:** 2026-12-14
**Wish:** W-18 (Chim). **Classification: bounded.** One new launcher subcommand (`auto-update`), two new snap apps, one new config namespace, a cross-command lock, and small changes to `update`, `rollback` and the daemon start. No new store-reviewed interface (`network` auto-connects).
**Status:** Draft for review.
**Builds on:** `2026-06-21-ha-docker-snap-design.md` (HA versions are decoupled from snap revisions: an HA update is a `docker pull` + recreate, never a snap refresh) and `2026-11-14-addons-followups-design.md` (W-13: `BeforeSwap`, `ingress.Decide`, the log cursor). main is at fa9357b.

## Why

W-17 (the orjson CVE) found lav918 on HA 2026.11.1 while `stable` had moved to 2026.12.2. Nothing in the snap ever looks for a newer image: an image is pulled only when the HA container is first created, when a `snap set` changes its spec hash, or when someone runs `home-assistant.update` by hand. Upstream's Container install never updates itself either (the Supervisor does that on HA OS, and we have none). Joachim asked «Why doesn't HA Upgrade by itself?» and, of three offered answers (notify only, manual, automatic), picked «Auto-update wish»: opt-in, daily, backup first, automatic rollback.

## Goals, non-goals, anti-goals

- **Goals:** when enabled, HA follows its configured channel within a day of the tag moving, during a configurable night window; every update is preceded by a consistent snapshot of `/config`; an update that does not come up healthy is rolled back to that snapshot and the old image without anyone at the keyboard; a digest that failed is not retried every night; every run leaves one journal line and a readable status.
- **Non-goals:** updating add-on images (D16); detecting integration-level regressions in an HA that does start (that needs an API token, W-15); a phone or HA notification (W-15, D22); changing what the manual `update`/`rollback` force-recreate (W-7); docker stderr and the boot-time docker wait (W-10).
- **Anti-goals (a failure even if it "works"):** an update without a backup; a rollback loop that restarts HA every night; auto-update silently overriding a version the user pinned; two launcher processes recreating the HA container at the same time; auto-update turned on by a snap refresh rather than by the user.

## Current behaviour (verified in code at fa9357b)

- `reconcile.Reconcile` pulls only on create (`internal/reconcile/reconcile.go:53`) or when `force` is set or the spec hash differs (`reconcile.go:66-69`). The spec hash covers the image *reference string*, not the digest behind it (`internal/dockerargs/dockerargs.go:83`), so `ghcr.io/home-assistant/home-assistant:stable` hashes the same whatever `stable` points at.
- `ImageRef` is `registry@digest` when `image.digest` is set, else `registry:channel` (`dockerargs.go:34`); the channel defaults to `stable` (`internal/config/config.go:65`).
- `update` = `snapshot("pre-update")` then `applyReconcile(force=true)` (`cmd/launcher/main.go:240-246`). Force applies to the whole set, so add-ons are pulled and recreated too (W-7).
- `snapshot` tars `/config` from a throwaway container of the HA image while HA keeps running, and records the running container's repo digest in `<name>.image` (`main.go:365-374`, `internal/backup/backup.go:14`). Snapshots are never pruned.
- `rollback` restores the *newest* snapshot of any prefix (`backup.go:69`), pins `image.digest` with `snapctl set` from the app (`main.go:396`) and force-reconciles the whole set (`main.go:376-405`).
- `Client.ImageDigest(container)` returns the first RepoDigest of the container's image (`internal/docker/docker.go:91-109`); `Client.Pull` streams `docker pull` with 3 attempts (`docker.go:111`, `194-206`).
- The daemon reconciles once at start, then follows HA's log (`main.go:411-437`). `followHALogs` returns when the container stops or is removed (`cmd/launcher/logs.go:81-89`), so the daemon exits and systemd restarts it after 10 s (`snap/snapcraft.yaml:69-79`); the new daemon reconciles with `force=false`, which **starts a stopped HA** and **creates (with a pull of the floating tag) a missing one**. Its SIGTERM handler stops HA (`main.go:433`).
- Every subcommand loads the config before anything else (`main.go:224`) from the namespaces `image docker ingress addons` (`main.go:48`).
- The configure hook validates, prunes and restarts the daemon on every `snap set` (`snap/hooks/configure:7-19`).
- No app has the `network` plug (`snapcraft.yaml:68-103`); every docker call goes through dockerd, which does the network I/O.
- `preSwapIngress` already handles a stopped HA with a note and leaves the write to after the swap (`cmd/launcher/ingress.go:168-176`); with unchanged panels `ingress.Decide` then neither writes nor restarts (W-13 D6).

## Approaches considered

| | Scheduling | Change detection | Verdict |
|---|---|---|---|
| **A** | snap `timer:` app (oneshot, hourly tick), window from config | `docker pull <registry>:<channel>` through dockerd, compare the pulled RepoDigest with the running container's | **chosen** |
| B | goroutine loop inside the `daemon` | same as A | rejected: the daemon exits whenever HA stops (logs.go:81) and is restarted by every `snap set`, so a long-running update inside it would kill itself mid-swap; a crash in the updater would also take log following down |
| C | as A | registry `HEAD /v2/<repo>/manifests/<tag>` from Go (token dance per registry) | rejected: needs per-registry auth code (ghcr, Docker Hub, others) for a saving that does not exist: a `docker pull` of an unchanged tag transfers only the manifest, exactly what C fetches, and a changed tag must be pulled anyway |

Notify-only and manual were offered to Joachim and not picked.

## Design in one picture

```
hourly timer tick ──► enabled? in window? not done this window? lock free?   (no → exit 0, one line)
   │
   ├─ recover an unfinished earlier run (D13)
   ├─ pull <registry>:<channel>  → candidate digest          (fail → transient, retry next tick)
   ├─ decide(state, config, running digest, candidate)       (skip / up to date / update)
   ├─ pre-check: old HA healthy? (probe works on this box)   (no → skip "cannot verify")
   ├─ docker stop homeassistant → snapshot auto-update-<ts>  (fail → start HA again, abort)
   ├─ recreate HA only (Reconcile force on the HA spec)      (BeforeSwap, post-swap ingress sync)
   ├─ health check (≤ 15 min to first 200, then 2 min settle)
   │     healthy  → record success, prune snapshots and old HA images
   │     unhealthy→ rollback: remove HA, restore snapshot, pin image.digest=<old> (auto pin),
   │                recreate HA, health check again, remember the bad digest
   └─ release lock, write status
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

**D4. Two new apps.** `auto-update` (a command: `run`, `status`) and `auto-update-timer` (`command: bin/launcher auto-update tick`, `daemon: oneshot`, `timer: 00:00-24:00/24`). Both plug `docker` and `network`. *Reason:* a snap `timer:` is baked into `snap.yaml` and cannot follow `snap set`, so the timer only ticks hourly and the launcher decides; a separate command app gives a clean `home-assistant.auto-update status` without relying on /snap/bin wrappers for service apps. A disabled tick costs four `snapctl get` calls and exits. Timer apps are plain systemd timers, supported under strict confinement on Ubuntu Core. `network` (auto-connected) is needed only for the health probe (D10).

**D5. A tick does real work at most once per window occurrence.** State records `windowDone` = the start time of the window occurrence in which a run *completed* (up to date, skipped by rule, updated, rolled back). A transient failure (docker not ready, pull failed, lock busy) does not set it, so the next hourly tick inside the same window retries; outside the window nothing happens. *Reason:* bounded retries (window hours per night) without a retry loop, and a Pi that is off during the window simply misses that night.

**D6. `home-assistant.auto-update run` runs one check now, ignoring the window, `windowDone` and `enabled`; `status` prints the state (D20).** *Reason:* explicit by the person at the keyboard, and needed for acceptance.

**D7. Two rehearsal flags on `run`, documented as testing aids: `--assume-running <digest>` (treat the running digest as this, so an up-to-date box takes the update path and recreates HA on the same image) and `--simulate-unhealthy` (the post-update health check reports unhealthy without probing).** *Reason:* lav918 is on the newest `stable`, and every way to put it behind by hand (`snap set image.digest`, `image.channel=<tag>`) triggers an immediate configure-hook recreate; without these flags the update and rollback paths could only be tested when upstream next moves.

### Change detection

**D8. Detection = `docker pull <registry>:<channel>` (the existing `Client.Pull`, 3 attempts), then the candidate digest = the first RepoDigest of that local tag; compared with `Client.ImageDigest(homeassistant)`.** Equal → "up to date", done for the window. The pull always uses `registry:channel`, never `ImageRef`, so it works while an auto pin (D14) is in place. *Reason:* see approach C. Cost is one registry token plus one manifest GET per night against ghcr (no rate limit at this volume; Docker Hub counts a manifest GET as a pull, 1/day is far under its limit). The image download happens only when the tag moved, and that download is needed for the update anyway. Downloading before stopping HA keeps the outage short.

**D9. `decide` (pure) skips, in this order:** suspended (D15) → "suspended after a failed rollback"; `image.digest` set and not our auto pin → "pinned by image.digest, auto-update leaves it"; running digest unknown (locally built image) → "cannot compare"; candidate == remembered bad digest → "<digest> failed on <date>; waiting for a newer one"; candidate == running → "up to date". Otherwise → update (and, when the pin is ours, unpin first). Beta, dev and a fixed version tag need no special case: a fixed tag never moves, and dev/beta move as often as the user chose by picking them. *Reason:* the user's pin always wins (anti-goal); everything else falls out of comparing digests.

### Health

**D10. "Healthy" = all of:** the container is running and not restarting; `GET http://127.0.0.1:8123/manifest.json` answers 200 within **15 minutes** of the new container's start (poll every 10 s; if the plain-HTTP attempt fails at the TLS/protocol level, `https://` with certificate verification off, since it carries no credentials); then a **120-second settle** in which the container stays up with an unchanged `State.StartedAt` (a crash under `--restart=unless-stopped` changes it), ending in a second 200. Probed from the host netns: under model A HA is on the host network, under model B 8123 is published on all addresses (`dockerargs.go`, model B `-p 8123:8123`). *Reason:* rollback is for "HA does not come up or crash-loops", which this catches without a token; `/manifest.json` is served by HA's own frontend without auth; 15 minutes covers a first boot that runs recorder migrations on a Pi; the settle catches a crash a minute after start. An HA that starts but has a broken integration passes, by design (non-goal; W-15).

**D11. Pre-check: the old HA must pass the same probe (one 200, no settle) before anything is stopped; if not, skip with "Home Assistant isn't answering on 127.0.0.1:8123; the update could not be verified, so it was not attempted".** *Reason:* it proves the probe works on this install (a custom `server_port` or a broken HA would otherwise make every update roll back) and never updates an already-broken HA. No port/URL key: lav918 uses 8123, and the skip message says why; a key can come later if someone needs it.

### Sequence

**D12. Order: pull (D8) → decide (D9) → pre-check (D11) → record the running digest → `docker stop homeassistant` → snapshot `auto-update-<ts>` (existing `SnapshotArgs`, digest = the recorded one) → recreate HA only → health (D10).** If the snapshot fails: `docker start homeassistant`, log, abort without updating, transient (retry next tick). Recreate = `reconcile.Reconcile(cli, haSpec, force=true)` on the HA spec from `buildContainerSpecs`, with its `BeforeSwap` as `reconcileSet` wires it, preceded by `EnsureNetwork` under model B and followed by `applyIngress` (warning-only) — the HA half of `reconcileSet`, not `reconcile.Set`. *Reason:* backup first is his requirement; stopping HA makes the tar consistent (the recorder's SQLite file and WAL, and `.storage`), and the only time this snapshot is used is a rollback, which must yield a working database; the extra outage (the tar time) falls in the night window. Calling `Reconcile` on the HA spec alone keeps add-ons untouched (D16) without changing `Set`, so W-7 stays its own change. `preSwapIngress` already notes a stopped HA and defers the write (ingress.go:168), and unchanged panels cause no extra restart.

**D13. Each run journals its phase to the state file before each step (`pulling`, `stopped`, `snapshotted`, `recreated`, `checking`, `rolling-back`, `rolled-back`), and a tick first finishes an unfinished run:** phase ≤ `snapshotted` → HA was never swapped (the daemon has restarted it, D17), record "interrupted before the update", continue normally; phase `recreated`/`checking` → run the health check on what is running, roll back to the recorded snapshot if unhealthy; phase `rolling-back` → redo the rollback (remove, restore, pin, recreate are idempotent). *Reason:* a snap refresh stops the timer's unit with SIGTERM mid-run, and a power cut on the cabin Pi is a known event; a half-restored `/config` must not be left behind.

### Rollback and loop prevention

**D14. Rollback = remove HA → `RestoreArgs` with *this run's* snapshot (not "newest") → `snapctl set image.digest=<old digest>` → recreate HA only → health check.** The state records `autoPin = <old digest>` and `bad = {digest: candidate, at}`. On a later run, a config digest equal to `autoPin` counts as ours: when the candidate differs from `bad`, the run unsets `image.digest` (`snapctl unset`) and takes the update path; when it equals `bad`, it skips. *Reason:* pinning is how the manual rollback already holds the old image across reboots and `snap set`s (main.go:396), and without a pin the next daemon recreate would pull the floating tag straight back to the bad image; tracking the pin's owner stops a single failure from disabling auto-update for good, and `snap get home-assistant image` shows plainly what is running.

**D15. A rollback that is itself unhealthy suspends auto-update** (`suspended = true`, error line, exit non-zero) and does nothing further. Cleared by a manual `update` or `rollback`, or by turning auto-update off and on again (a tick that finds `enabled=false` clears `suspended`; it makes no docker call). *Reason:* at that point something other than the image is wrong; more automatic recreates would only make it worse.

**D16. Scope: the HA container only.** Add-ons keep their own images; auto-update never pulls or recreates them. *Reason:* add-on images are arbitrary, have no health definition here and their data volumes are not in the snapshot, so they cannot be rolled back; aligns with W-7.

### Concurrency, retention, disk

**D17. One lock, `$SNAP_COMMON/launcher.lock` (`flock`), taken before the config is loaded.** Auto-update `tick`/`run`: non-blocking; busy → "another launcher command is running; retrying next tick" (transient). The mutating CLI commands `reconcile`, `update`, `backup`, `rollback`, `install`, `ingress sync`: non-blocking; busy → fail with "an automatic update is running (since HH:MM); try again when `home-assistant.auto-update status` shows it finished". The daemon: **blocking** before its start reconcile, logging once that it waits. `check-config`, `cli`, `status`, `validate`, `prune-config`: no lock. *Reason:* without it, the daemon — restarted 10 s after auto-update stops or removes HA (logs.go:81) — would start HA in the middle of the snapshot or create it from the floating tag in the middle of a rollback. Taking the lock before `loadConfig` makes the daemon reconcile against the `image.digest` a rollback just pinned. `$SNAP_COMMON` is shared by old and new revisions during a refresh; a dead holder's `flock` is released by the kernel.

**D18. Snapshot retention: after a successful update, delete `auto-update-*` snapshots (`.tar.gz` and `.image`) beyond the newest `auto-update.keep`; `manual-*` and `pre-update-*` are never touched.** The selection is a pure function over the `ls` output. *Reason:* each update writes a full `/config` tarball (recorder database included) to the backups volume on a Pi; at HA's release pace (~5 stable moves a month) that grows without bound. The user's own snapshots are not ours to delete.

**D19. Image retention: after a successful update, remove local images of `image.registry` other than the new one and the one it replaced (`docker image rm <id>`, never `-f`; an in-use image fails harmlessly).** *Reason:* each HA image is over 1 GB on disk; the replaced image is kept for an immediate rollback, and older snapshots' digests can still be pulled by digest. Today the manual `update` leaks one image per run too; that stays as is (out of scope).

### Visibility

**D20. State file `$SNAP_COMMON/auto-update/state.json`** (written atomically: temp + rename): `lastRun` {at, result, message}, `windowDone`, `phase` + run record (old digest, candidate, snapshot name), `autoPin`, `bad`, `suspended`. `home-assistant.auto-update status` prints it as a few human lines (enabled, window and next occurrence, last result, running digest, any pin/bad/suspended). *Reason:* readable over SSH or by an agent without a token; `$SNAP_COMMON` so a snap revert does not resurrect stale state.

**D21. Every tick that is in the window writes exactly one summary line starting `auto-update:` to stdout (the journal: `snap logs home-assistant.auto-update-timer`), plus progress lines during an update; a tick outside the window or when disabled logs nothing.** *Reason:* a greppable line per night without hourly noise.

**D22. No HA or phone notification in this wish.** Recorded as a follow-up on W-15 (the token wish): once a token exists, a result other than "up to date" should create an HA persistent notification. *Reason:* both need an HA token, which W-15 owns; the brief asks to stay token-free unless justified.

### Interaction with the manual commands

**D23. Manual `update` clears `bad`, `suspended`, and an auto pin (unsets `image.digest` when it equals `autoPin`) before its snapshot; manual `rollback` clears `autoPin` (its pin is the user's) and `suspended`.** Both keep their current behaviour otherwise (whole-set force, W-7). *Reason:* `update` by hand means "I want the latest now", which must not be blocked by the auto-update's memory; a manual rollback is a user decision and its pin must not be silently lifted.

**D24. Enabling auto-update costs one HA restart**, because every `snap set` restarts the daemon and its SIGTERM handler stops HA (main.go:433). Documented in the README; not fixed here (W-10 owns that handler). *Reason:* out of scope, and a one-time cost.

## Test cases (for the plan's TDD tasks)

- **T1** Config: defaults (`enabled=false`, window `03:00-05:00`, keep 3); `auto-update` in the namespace list; `Validate` rejects `25:00-03:00`, `03:00-03:30`, `abc`, `keep=0`; accepts `23:30-01:00` (wrap).
- **T2** Window: `inWindow` and `windowStart` for a plain and a wrapping window, at the edges, in `Europe/Oslo` across a DST change; `docker.timezone` empty → `time.Local`.
- **T3** Tick gating: disabled → no docker call, no output; outside window → same; `windowDone` = current window start → no-op; a transient result leaves `windowDone` unset.
- **T4** `decide` table: each D9 row in order, plus auto pin + new candidate → update with unpin; auto pin + bad candidate → skip; user pin with `autoPin` set to another digest → skip.
- **T5** Health (fake clock, fake inspector, `httptest` servers): 200 at once + stable 120 s → healthy; never 200 → unhealthy at 15 min; 200 then `StartedAt` changes during settle → unhealthy; container not running → unhealthy immediately; plain HTTP refused at TLS level + https 200 → healthy.
- **T6** Orchestration order (fake runner records calls): pull → probe old → stop → snapshot (digest = old) → `rm -f -v homeassistant` → `run` → probe new; no call names an add-on container; no `pull` of an add-on image.
- **T7** Snapshot fails → `start homeassistant`, no `rm`, result transient.
- **T8** Unhealthy → `rm`, restore of *this* snapshot name (not the newest, with a newer `manual-*` present), `snapctl set image.digest=<old>`, recreate, probe; state has `autoPin`, `bad`.
- **T9** Unhealthy rollback → `suspended`, non-zero exit, no further docker calls.
- **T10** Recovery per phase (D13): `stopped` → no rollback; `checking` + unhealthy → rollback to the recorded snapshot; `rolling-back` → restore repeated.
- **T11** Retention selection: keep newest N `auto-update-*` by timestamp, pairs `.tar.gz` and `.image`, never `manual-*`/`pre-update-*`; image-cleanup selection keeps new + replaced, only `image.registry`.
- **T12** Lock: a second non-blocking acquire fails while held; a blocking acquire returns after release; the daemon path acquires before `loadConfig` (call order recorded).
- **T13** Manual `update` with `autoPin` = config digest → `snapctl unset image.digest`, `bad` cleared; with a user pin → no unset. Manual `rollback` clears `autoPin`.
- **T14** State file: round trip; atomic write (temp file renamed); missing file → zero state.
- **T15** `snapcraft_test.go`: `auto-update-timer` has `daemon: oneshot`, `timer: 00:00-24:00/24`, plugs `docker` and `network`; `auto-update` exists.
- **T16** `--assume-running` changes only the running digest used by `decide`; `--simulate-unhealthy` makes the post-update check fail without probing and never affects the pre-check.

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
- **M13** Recovery treats `stopped` as needing rollback → T10.

## Device acceptance on lav918

Agent steps; the worker that runs them takes an SSH master per the device notes and touches only the home-assistant snap. Before starting: record HA `StartedAt`, the add-on containers' `StartedAt`, `snap get -d home-assistant`, the backups volume listing and `docker images`. Restore `auto-update.*` to his chosen setting at the end.

- **S1** Agent: after refresh to the branch build, `snap get home-assistant auto-update` is empty, `home-assistant.auto-update status` says disabled, and a timer tick (`snap restart home-assistant.auto-update-timer` or waiting for the hour) logs nothing and starts no container.
- **S2** Agent: `snap set home-assistant auto-update.window=25:00-03:00` is refused with the validation message; `auto-update.enabled=true auto-update.window=<now+0:05 .. +1:05>` is accepted (one HA restart, D24).
- **S3** Agent: `sudo home-assistant.auto-update run` on the newest `stable` → one `auto-update: up to date (<digest>)` line, no snapshot added, HA `StartedAt` unchanged.
- **S4** Agent: `curl -s -o /dev/null -w '%{http_code}' http://127.0.0.1:8123/manifest.json` on the host → 200 (confirms D10's endpoint on HA 2026.12).
- **S5** Agent: `run --assume-running sha256:<zeros>` → snapshot `auto-update-<ts>` created while HA was stopped (journal order), HA recreated once, health passed in a recorded number of seconds, add-on `StartedAt` unchanged, `status` shows success.
- **S6** Agent: during S5, `sudo home-assistant.reconcile` fails with the "automatic update is running" message, and `snap restart home-assistant.daemon` makes the daemon wait (journal) and follow logs after the run.
- **S7** Agent: `run --assume-running sha256:<zeros> --simulate-unhealthy` → rollback: this run's snapshot restored, `image.digest` set to the running digest, HA healthy after rollback, `status` shows `bad` = current stable digest and the auto pin.
- **S8** Agent: `run` again → `auto-update: <digest> failed on <date>; waiting for a newer one`, no container touched.
- **S9** Agent: `sudo home-assistant.update` → `image.digest` unset, `bad` cleared, HA on `stable`.
- **S10** Agent: after four rehearsed updates, exactly `keep`=3 `auto-update-*` snapshots remain and every `manual-*`/`pre-update-*` is still there.
- **S11** Agent: the timer fires inside the window set in S2 and logs one `auto-update:` line; a later tick in the same window logs nothing.
- **S12** Agent (when upstream next moves `stable`, if it does during acceptance): lav918 updates itself in the window; the journal shows the update and health lines and `status` the new digest.

## Risks

- **`/manifest.json` semantics** may change upstream; S4 pins it to what HA 2026.12 serves, and the pre-check (D11) turns a changed endpoint into "skipped", never into a rollback.
- **Long first boot** (a large recorder migration on a Pi) could exceed 15 minutes and trigger a needless rollback; the rollback is safe (pinned, data restored) and S5 records the real start time on lav918 to check the margin.
- **Data written between snapshot and rollback** (minutes) is lost on rollback, as with the manual rollback today.
- **Disk:** a snapshot needs room for a full `/config` tarball; a full disk fails the snapshot, which aborts the update (D12), never an update without backup.
- **`snapctl set` from the app** is relied on as the manual rollback already relies on it; whether it fires the configure hook is covered by D17 either way (the restarted daemon waits on the lock).
- **docker stderr is dropped** (`docker.go:24-27`, W-10), so a failed pull logs an opaque exit status until W-10 lands.

## Left to the builder

- File placement and names (a `internal/autoupdate` package for the pure parts — window, decide, health, retention, state — is the natural home), the exact log wording beyond the `auto-update:` prefix, and the poll interval inside D10's bounds.
- Verify with `snapcraft pack`/lint that `daemon: oneshot` + `timer:` is accepted for core26 before relying on it.

## Open questions (for Joachim)

None. Every point in the brief has a decision above with its reason; the defaults (off, 03:00–05:00, keep 3) are his to change with `snap set`.
