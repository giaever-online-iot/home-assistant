# Opt-in panel reload without an HA restart (W-15): `ingress.reload` via an HA API token — Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** With an HA API token stored root-only on the host, a panel change reaches the sidebar through hass_ingress's `ingress.reload` service instead of a 30–60 s Home Assistant restart. Without a token, or whenever the reload cannot be trusted or fails, the launcher restarts HA exactly as today and logs one line that says why.

**Architecture:** A new generic package `internal/haapi` holds the token store (`$SNAP_COMMON/ha-api/token`, 0600 in a 0700 dir, atomic), the D9 rejection marker, and a loopback-only REST client (no proxy, no redirects, unauthenticated scheme discovery, then `GET /api/config` and `POST /api/services/<domain>/<service>`). `internal/config` gains the `ha-api` namespace (`ha-api.port`; every other key is refused). In `cmd/launcher`, the pure D8 decision (`reloaddecision.go`) and its wiring (`reload.go`) replace `applyIngress`'s `cli.Restart` with `reloadOrRestart`; `applyIngress` returns a three-state result and receives HA's own reconcile result. A docker-free, root-only `api-token` subcommand and snap app (`set`, `unset`, `status`, `check`) is the only way to store the token. The apps that can reach `applyIngress`, and `api-token`, plug `network`.

**Tech Stack:** Go 1.23 module (local toolchain go1.27.4), stdlib `net/http` and `crypto/tls`, plus `github.com/charmbracelet/x/term` v0.2.1 (already in `go.mod` as indirect; becomes direct) for the no-echo prompt. POSIX sh only in tests (a fake `snapctl`). No snapcraft build locally: CI builds the snap on the PR.

**Spec:** `docs/superpowers/specs/2026-12-15-ingress-reload-design.md` at **e0bc408** on `feat/ingress-reload`, approved by Joachim at exactly that commit (D1–D12 with D2a–c, D8-result, D8a–c; T1–T7; M1–M22; S1–S8, which are card steps S9–S16). Read it before Task 1. The spec is frozen: if a task finds a defect in it, stop and report it on W-15.

## Global Constraints

- Branch `feat/ingress-reload`, worktree `.worktrees/ingress-reload`, based on e0bc408 (local main fa9357b + the spec). Push only this branch (`git push origin feat/ingress-reload`); never push or merge `main`.
- **The token never leaves the token file except into one `Authorization: Bearer` header to `127.0.0.1`** (D2c, D4, D6). It is never in snap config, an error, a log line, `status` output, an argument list, the repository or a test fixture that looks real. The tests use the fake JWT-shaped constants `goodToken`, `sentinel` and `w15Token`.
- **The fallback is today's restart** (D10): the same `docker restart`, the same "warning, never failure" for reconcile callers. `--force` always restarts without a reason line. Every other restart prints exactly one line, `<prefix>; restarting Home Assistant (<reason>)`, to the writer the ingress messages already use.
- The texts the spec fixes are copied verbatim: the D2a `check` results and `api-token needs root: run it with sudo`; the D2b refusal; every D8 reason; `Reloaded <n> ingress panel(s) without restarting Home Assistant.` Texts the spec leaves to the builder are listed under G5.
- No change to `preSwapIngress`, `syncIngressFiles`, `ensureInclude`, `warnIngressMode` or any test other than the one call site named in Task 5 (D8a, D8b, D12).
- Before every commit run `gofmt -w` on the Go files the task touched; `gofmt -l .` is empty on the base and after every task.
- Per-task tests run with `go test ./<pkg>/ -run '<names>'`; every task that touches `cmd/launcher` ends with `go vet ./... && go test ./...`. The whole suite takes about 2 s (the `internal/haapi` timeouts are 300 ms in tests).
- Do not touch lav918 before Task 10, and run Task 10 only after Joachim's own go for the deploy.

## Spec readings and gaps (reported on W-15; each choice is marked so it can be reversed)

- **G1. M1 cannot be caught by a proxy in the environment.** Go's `http.ProxyFromEnvironment` never proxies `localhost` or a loopback IP (`net/http/httpproxy`, `useProxy`: `if host == "localhost" … if ip.IsLoopback() { return false }`). The client only ever calls 127.0.0.1, so the T2 recording-proxy test passes with or without M1. **Plan choice:** keep the recording-proxy case (it pins the behaviour) and add a structural assertion in the same test, `Transport.Proxy == nil`, which is what goes red under M1.
- **G2. T2's TLS fixture cannot be `httptest.NewTLSServer`.** Go's own TLS server answers a plain-HTTP request with `400 Bad Request` (`net/http/server.go`, "Client sent an HTTP request to an HTTPS server."), which D6 must classify as `answered 400` and never try https. HA's aiohttp closes the connection instead. **Plan choice:** the fixture `newTLSHA` hides `*tls.Conn` from `net/http`'s server (`opaqueConn`), so a plain request just fails the handshake and the connection closes, as with aiohttp; a second fixture writes TLS alert bytes for the "malformed HTTP response" branch. Both lead to the https attempt.
- **G3. `check` writes the marker too.** D9 says "a 401 or a 403 writes a marker" without naming the path; D2a lists `check`'s answers. **Plan choice:** `check` writes `rejected` on 401 and `banned` on 403, like the automatic paths. `check` prints `valid (…)` to stdout and exits 0; every other answer is returned as the error (`error: rejected (401)` on stderr, exit 1), so scripts can test it.
- **G4. Discovery: a 403 is a ban, any other non-200 is not a token answer** (revised after the plan review). HA's ban middleware answers 403 to every request from a banned address before auth (`ban.py:84-88`), so the unauthenticated `GET /manifest.json` already sees the ban. Discovery maps 403 to `OutcomeBanned`; the change restarts with row 7's ban line (`HA has banned this address (403); remove it from /config/ip_bans.yaml and restart HA`), the `banned` marker is written, and `check` answers `banned (403: this address is in /config/ip_bans.yaml)`. A 401 or any other non-200 at discovery is `answered <code>` and writes no marker: discovery sends no token, so it cannot be a token rejection. This stays within D9 ("a 401 or a 403 writes a marker").
- **G5. Texts the spec leaves to the builder** ("Left to the builder"): an unreadable token file restarts with `the HA API token could not be read: <err>` (row 3's other branch); a marker that cannot be parsed counts as `rejected` at `an unknown date` (fail safe: never send again); a marker that cannot be written is appended to the one reason line (`; the marker could not be written: <err>`); `status` prints `marker: rejected (401) on <date>: …` or `marker: banned (403) on <date>: …`; `set` and `unset` print one confirmation line each; the model B port warning is `ha-api.port=<p> is ignored under docker.network="ha-addons": the snap publishes Home Assistant on 8123 and calls it there`; the port error never quotes the value (`ha-api.port must be a port number from 1 to 65535`), which also keeps a token mistakenly put in `ha-api.port` out of the error. Dates are local `2006-01-02 15:04`.
- **G6. Row 5 prints `version unknown` for a version that does not parse**, not the raw text, which comes from a file in `/config`. A parseable version below 1.4.0 is printed as written (`hass_ingress 1.3.2 has no verified reload; 1.4.0 or later does`). The floor is its own constant `reloadFloor`, not the pin, and the pin checklist gets the spec's line (Task 8).
- **G7. `State` parses `/api/config` within D6's 64 KiB read limit.** A larger answer, or one without `state`, gives `Home Assistant's /api/config has no state` and a restart. That is the safe side; lav918's answer is a few KiB.
- **G8. Removing the last panel reloads too** (Review Focus 5). `Render` writes `{}`, and a reload applies an empty panel map. If hass_ingress answered non-2xx to that, the D8 restart follows. Pinned in Task 5; not exercised on the device.
- **G9. S13 can be defeated by the W-10 stop race, which is not W-15's.** A `snap set` restarts the daemon, and the old daemon's SIGTERM handler runs `docker stop homeassistant` (`main.go` `runDaemon`). W-13 D4a recorded that the stop usually loses the race. When it wins, the new daemon finds HA stopped, the journal says `reconcile homeassistant: started`, and D8 row 2 restarts HA. That is correct by the spec (D8c), but S13's "StartedAt unchanged" cannot hold. Task 10 tells the two cases apart (`reconcile homeassistant: none` versus `started`, and `State.FinishedAt`) and repeats the change once before failing the step.
- **G10. S13 and S15 need the agent's own HA access (the HA-LAV918 MCP server).** On 2026-12-15 that server fails to connect: `getaddrinfo ENOTFOUND lav918.kgv14.dev`. The public name is `lav918-1.kgv14.dev`. Its URL must be fixed before Task 10. The ingress route check in Task 10 (`/api/ingress/w15test/` 302 or 404, from inside the container, without any token) is a second, token-free proof of the reload.
- **G11. A reconcile result list without HA** counts as an HA error, so the change restarts. It cannot happen today (HA is always the first spec). Pinned by `TestHAReconcileOfMissingHA` (M36).
- **G12. `api-token` is dispatched before `loadConfig`**, so `set`, `unset` and `status` work even when the snap config does not parse; only `check` loads it, for the port. Pinned by `TestRunAPITokenIsDockerFree`, whose fake `snapctl` prints config that does not parse (M38).
- **G13. `TestRunAPITokenIsDockerFree`'s red before Task 6 is a build failure.** If the dispatch is later moved after `requireDocker`, the test binary exits 1 from `requireDocker`'s `os.Exit` and prints the docker guidance: still red, but the whole package run stops there.

**Pre-check (done while writing this plan, 2026-12-15, and again after the plan review):** every code block below was applied in task order to a throwaway worktree of e0bc408 (`.worktrees/w15-replay`, removed afterwards). Each task's test failed as its "see it fail" step shows (the outputs are quoted from that run), then passed after the implementation step. After Task 8, `gofmt -l .` was empty and `go vet ./...`, `go build ./...` and `go test -count=1 ./...` were clean. Each of the 46 mutations in Task 9's script turned its named tests red, without a build error, and reverted clean. This pre-check is no substitute for Task 9.

## Plan review round 1 (684fc25 → this revision)

| # | Finding | Task | Change |
|---|---|---|---|
| 1 | A ban answers 403 to the unauthenticated discovery too, so the `banned` marker, row 7's ban line and `check`'s `banned (403: …)` were unreachable | 3, 5, 6 | `probe` maps 403 to `OutcomeBanned` (G4 rewritten); new `TestDiscoverBanned` (T2), `TestApplyIngressBannedAtDiscovery` (T4, production client), `TestAPITokenCheckBannedAtDiscovery` (T7, production client); mutations M31a, M31b |
| 2 | No test scanned docker argument lists or stdin for the token | 5 | helper `noTokenInDocker` over `fakeRunner.calls` and `fakeRunner.stdin`, called in `TestApplyIngressReloads`, every row of `TestApplyIngressFallsBackToRestart`, `TestApplyIngressIncludeOnlyReloads`, `TestApplyIngressRealClient`, `TestApplyIngressLastPanelRemovedReloads`; mutations M32, M33 |
| 3 | Nothing pinned the 5/5/30 s defaults | 3 | `Options.effective()` is the one place the defaults live, used by `probe`, `State` and `CallService`; new `TestDefaultTimeouts`; mutations M34, M35, M35s |
| 4 | `status` could print the token's length | 6 | `TestAPITokenStatusHidesToken` matches the whole output with an anchored regexp; mutation M37 |
| 5 | Task 8 expected ≥ 10 `api-token` lines; the README has 8 | 8 | the expectation is 8 |
| 6 | `noToken` was missing in five T2 tests | 3 | added to `TestClientRequests` (State and CallService), `TestClientNoRedirect`, `TestClientNoProxy`, `TestDiscoverTLS`, `TestDiscoverMalformedTriesHTTPS` |
| 7 | G11 and G12 had no test that fails when they break | 5, 6 | `TestHAReconcileOfMissingHA` (M36); `TestRunAPITokenIsDockerFree` now runs with a `snapctl` whose config does not parse (M38) |

## Review Focus

1. **A token pasted with surrounding whitespace or a CRLF line end** (`set < token.txt` from a Windows editor). It must be trimmed, not rejected and not stored with the `\r`. Pinned by the trimmed row of `TestReadTokenBounded` and `TestLoadToken` (Task 2).
2. **The token given as an argument** (`sudo home-assistant.api-token set eyJ…`). It must be refused with the usage line, which never echoes the argument. Pinned by `TestAPITokenStatusHidesToken` and M29 (Task 6).
3. **HA that accepts the connection and never answers**, during a daemon start. The launcher must give up after the D6 timeouts and restart, not hang the daemon. Pinned by the silent-listener case of `TestDiscoverNoHTTPS`, the slow-HA case of `TestClientUnreachable` and the production defaults in `TestDefaultTimeouts` (Task 3), and the `timeout` row of `TestApplyIngressFallsBackToRestart` (Task 5).
4. **A token put into the wrong key** (`snap set … ha-api.port=<token>`). The error must not quote it. Pinned by `TestValidateHAAPIPort`, whose messages are constant (Task 1).
5. **The last panel removed.** The change must still go through D8 (reload of `{}`), not silently do nothing. Pinned by `TestApplyIngressLastPanelRemovedReloads` (Task 5).

## Coverage

**Decisions → tasks.**

| D | What | Task(s) |
|---|---|---|
| D1 | one branch, one PR | all; Task 9 opens nothing itself (the controller arranges the PR) |
| D2 | `$SNAP_COMMON/ha-api/token`, 0600 in 0700, atomic, never in snap config | 2 |
| D2a | `api-token set/unset/status/check`, stdin only, 4097-byte read, JWT format, root only, EACCES ≠ not set | 2 (format, bounded read, store), 6 (command) |
| D2b | `validate` refuses every `ha-api.*` key but `port`, without the value | 1 |
| D2c | token never logged, never in errors or argv; sentinel scans | 3 (client), 5 (reason lines), 6 (status, usage) |
| D3 | generic `internal/haapi` (store, marker, client) | 2, 3 |
| D4 | only 127.0.0.1; `ha-api.port` under model A, 8123 under model B, warning | 1 (`HAPort`, warning), 3 (fixed host) |
| D5 | `network` plug on daemon, reconcile, update, rollback, ingress and `api-token`; `api-token` docker-free | 6 (dispatch), 7 (plugs) |
| D6 | unauthenticated discovery (a 403 there is a ban, G4), https only on not-HTTP, 5/5/30 s, no proxy, no redirect, loopback TLS unverified, 64 KiB | 3 |
| D7 | `ha-api.port` option, `ha-api` namespace read | 1 |
| D8 | rows 1–7 and their reasons | 4 (pure rows), 5 (wiring) |
| D8-result | three-state result; "panels unchanged" only for `ingressNone` | 5 |
| D8a | include-only change routed through `reloadOrRestart` | 5 |
| D8b | UI/agent mode: no special case; `warnIngressMode` unchanged | 5 (no code: nothing branches on the mode) |
| D8c | row 2 (just started, or HA error) and row 6 (RUNNING) | 4 (rows), 5 (HA result from `reconcileSet`) |
| D9 | marker on 401/403 (State and call; a 403 at discovery too, G4); no automatic send while marked; set/unset clear; check clears banned only | 2 (marker), 3 (discovery 403), 5 (write, stop), 6 (check) |
| D10 | fallback restart unchanged; reconcile callers warn | 5 |
| D11 | README section; `README.md:25` corrected | 8 |
| D12 | no notification wired | none (scope); nothing in this plan calls `persistent_notification` |

**Spec tests → tests.**

| Spec test | Task | Test(s) |
|---|---|---|
| T1 | 2 | `TestSaveTokenModes`, `TestSaveTokenAtomic`, `TestLoadToken`, `TestValidToken`, `TestReadTokenBounded`, `TestRemoveToken`, `TestSaveTokenClearsMarker`, `TestMarker` |
| T2 | 3 | `TestClientRequests`, `TestClientOutcomes`, `TestClientUnreachable`, `TestClientNoRedirect`, `TestClientNoProxy`, `TestDiscoverTLS`, `TestDiscoverMalformedTriesHTTPS`, `TestDiscoverNoHTTPS`, `TestDiscoverBanned`, `TestDefaultTimeouts`; the sentinel scan is `noToken`, called on every outcome of every test |
| T3 | 4 | `TestReloadDecision`, `TestReadyReason`, `TestOutcomeReason` |
| T4 | 5 | `TestApplyIngressReloads`, `TestApplyIngressNothingChanged`, `TestApplyIngressFallsBackToRestart`, `TestApplyIngressMarkerStopsRequests`, `TestApplyIngressIncludeOnlyReloads`, `TestReconcileSetCreatedHAIsNotReloaded`, `TestPreSwapIngressNeverReloads`, `TestApplyIngressRealClient`, `TestReconcileSetIngressErrorIsWarning`, `TestApplyIngressLastPanelRemovedReloads`, `TestApplyIngressBannedAtDiscovery`, `TestHAReconcileOfMissingHA`; `noTokenInDocker` scans every docker call and stdin |
| T5 | 1 | `TestHAPort`, `TestValidateHAAPIPort`, `TestValidateHAAPIPortModelB`, `TestValidateRejectsHAAPIToken`, `TestSnapConfigJSONReadsHAAPI` |
| T6 | 7 | `TestAppPlugs` |
| T7 | 6 | `TestAPITokenSetUnset`, `TestAPITokenSetFromTerminal`, `TestAPITokenStatusHidesToken`, `TestAPITokenNeedsRoot`, `TestAPITokenCheck`, `TestAPITokenCheckBannedAtDiscovery`, `TestRunAPITokenIsDockerFree` |

**Spec mutations → tests** (the exact mutations are in Task 9's script; M23–M38 are the plan's additions, M31–M38 from the plan review).

| M | Test(s) that must go red | Task |
|---|---|---|
| M1 | `TestClientNoProxy` (the `Proxy == nil` assertion, G1) | 3 |
| M2 | `TestClientNoRedirect` | 3 |
| M3 | `TestClientUnreachable` | 3 |
| M4 | `TestApplyIngressFallsBackToRestart`, `TestApplyIngressMarkerStopsRequests` | 5 |
| M5 | `TestReloadDecision`, `TestApplyIngressMarkerStopsRequests` | 4, 5 |
| M6 | `TestReloadDecision`, `TestApplyIngressFallsBackToRestart` | 4, 5 |
| M7 | `TestReloadDecision` | 4 |
| M8 | `TestClientOutcomes` (M8a), `TestApplyIngressFallsBackToRestart` (M8b) | 3, 5 |
| M9 | `TestApplyIngressFallsBackToRestart` | 5 |
| M10 | `TestSaveTokenModes` (M10a file, M10b dir) | 2 |
| M11 | `TestValidateRejectsHAAPIToken` | 1 |
| M12 | `TestDiscoverTLS`, `TestClientRequests` | 3 |
| M13 | `TestAPITokenStatusHidesToken` | 6 |
| M14 | `TestClientOutcomes` (M14a), `TestApplyIngressFallsBackToRestart`, `TestApplyIngressMarkerStopsRequests` (M14b) | 3, 5 |
| M15 | `TestApplyIngressReloads` | 5 |
| M16 | `TestAPITokenNeedsRoot` (M16a root check, M16b EACCES), `TestLoadToken` (M16c) | 2, 6 |
| M17 | `TestReloadDecision`, `TestApplyIngressFallsBackToRestart` | 4, 5 |
| M18 | `TestReadyReason`, `TestApplyIngressFallsBackToRestart` | 4, 5 |
| M19 | `TestDiscoverNoHTTPS` (M19a no timeout, M19b https after refused) | 3 |
| M20 | `TestAPITokenCheck` | 6 |
| M21 | `TestApplyIngressFallsBackToRestart`, `TestApplyIngressMarkerStopsRequests` | 5 |
| M22 | `TestReloadDecision`, `TestApplyIngressFallsBackToRestart` | 4, 5 |
| M23 | `TestReconcileSetCreatedHAIsNotReloaded` (reconcileSet passes `none` instead of HA's result) | 5 |
| M24 | `TestSnapConfigJSONReadsHAAPI` (the `ha-api` namespace is not read) | 1 |
| M25 | `TestHAPort` (model B uses `ha-api.port`) | 1 |
| M26 | `TestReadTokenBounded` (stdin read without the limit) | 2 |
| M27 | `TestApplyIngressIncludeOnlyReloads`, `TestApplyIngressReloads` (`applyIngress` restarts directly) | 5 |
| M28 | `TestReconcileSetIngressErrorIsWarning` (an ingress error fails the reconcile) | 5 |
| M29 | `TestAPITokenStatusHidesToken` (the usage error quotes the argument) | 6 |
| M30 | `TestApplyIngressFallsBackToRestart` (a reason line carries the token) | 5 |
| M31 | `TestDiscoverBanned` (M31a), `TestApplyIngressBannedAtDiscovery`, `TestAPITokenCheckBannedAtDiscovery` (M31b) (discovery's 403 is not a ban) | 3, 5, 6 |
| M32 | `TestApplyIngressFallsBackToRestart` (the token goes into a `docker exec` argument list on the not-ready path) | 5 |
| M33 | `TestApplyIngressReloads`, `TestApplyIngressRealClient`, `TestApplyIngressIncludeOnlyReloads`, `TestApplyIngressLastPanelRemovedReloads` (the token is written into the container before the `Reloaded` line) | 5 |
| M34, M35, M35s | `TestDefaultTimeouts` (the discovery, call and State defaults become hours) | 3 |
| M36 | `TestHAReconcileOfMissingHA` (a missing HA result is not an error) | 5 |
| M37 | `TestAPITokenStatusHidesToken` (status prints the token's length) | 6 |
| M38 | `TestRunAPITokenIsDockerFree` (the dispatch moves after `loadConfig`) | 6 |

**The mutations that matter most** (the brief's four groups; Task 9 runs them all):
- *The token never in logs, errors or argv:* M3, M12, M13, M29, M30, M11, M32, M33, M37, plus the sentinel scans in T2 and the output and docker scans in every T4 row.
- *The marker on 401/403, the readiness request included:* M4, M14b, M21, M5, M20, M31 (the 403 at discovery).
- *The reload-versus-restart table and the boot-race guards:* M6, M7, M8b, M9, M17, M18, M22, M23, M27, M36, and M34/M35 (a hung HA cannot hold the daemon past 45 s).
- *The fallback restart unchanged for reconcile callers:* M28, M23, and the existing `TestReconcileSetCreateFallsBackToRestart` and `TestIngressSyncCompareFirst`, which pass unchanged (they run with no token stored).

**Existing tests that change on purpose:** only the `applyIngress` call in `TestApplyIngressAutoSyncChecksMode` (Task 5), which gains the `haReconcile` argument. `TestIngressSyncCompareFirst`, `TestReconcileSetCreateFallsBackToRestart` and `TestReconcileSetWritesIngressBeforeSwap` pass unchanged: with no token, every restart line still starts with `Wrote 1 ingress panel(s); restarting Home Assistant` or `Added the ingress include; restarting Home Assistant`, the substrings they check.

## Risks

- **Shared files with W-18** (`feat/auto-update`, plan 2e6dc66). Whichever merges second adapts its own side and touches nothing else (user rule 7):
  - `cmd/launcher/main.go`, `run()`: W-15 adds one `if cmd == "api-token"` block right after `prune-config`; W-18 adds its `daemon` and `auto-update` blocks and the CLI lock at the same place. Keep every block. `api-token` stays **before** the lock and off `lockedCommand`'s list: it touches no container.
  - `cmd/launcher/main.go`, the usage line: both add a word. Keep both.
  - `cmd/launcher/main.go`, `snapConfigJSON`: W-15 adds `"ha-api"` to the literal list; W-18 replaces the list with `config.Namespaces`. If W-18 lands first, add `"ha-api"` to `config.Namespaces` and to W-18's `want` list in its namespace test.
  - `cmd/launcher/main.go`, `reconcileSet`: W-15 changes the one `applyIngress` call to pass `haReconcileOf(results)`; W-18 renames the body to `reconcileSetWith`. The call moves with it.
  - **`applyIngress`'s signature changes** (`ha haReconcile` before `w`; the result is `ingressResult`). W-18's updater calls `applyIngress(u.cli, u.cfg, false, u.out)` right after recreating HA (its Task 12). Whoever merges second must pass `haReconcile{Action: act, Err: err}` there, from W-18's own `reconcile.Reconcile` result. Never `haReconcile{Action: reconcile.ActionNone}` after a recreate: that would reload into a booting HA, the D8c race.
  - `snap/snapcraft.yaml`: both add `network` to existing apps and add apps after `ingress`. Keep W-15's `api-token` and W-18's two apps; the union of the plug lists is `[docker, network]` for daemon, reconcile, update, rollback and ingress. `TestAppPlugs` must still pass after the merge (W-18's new apps are not in its table).
  - `go.mod`: W-15 makes `charmbracelet/x/term` direct. Run `go mod tidy` after the merge.
  - `$SNAP_COMMON`: W-15 uses `ha-api/`; W-18 uses `auto-update/` and `launcher.lock`. No clash.
- **The W-10 stop race** (G9) can make S13 restart instead of reload. Correct behaviour, not a W-15 failure.
- **Loopback squatting, a future hass_ingress whose reload is a no-op, HA bound away from loopback, the 45 s worst case**: as in the spec's Risks; no plan-level mitigation beyond the tests.

---

### Task 1: the `ha-api` config namespace (D7, D2b, D4; T5)

**Files:**
- Create: `internal/config/haapi.go`, `internal/config/haapi_test.go`, `cmd/launcher/snapconfig_test.go`
- Modify: `internal/config/config.go` (two fields, the raw `ha-api` map, `Parse`, `Validate`), `cmd/launcher/main.go:48` (the namespace list)

**Interfaces:**
- Consumes: `validPort(string) bool` and `anyToString(any) string` (`internal/config/addons.go`), `addonsNetworkName`.
- Produces: `config.Config.HAAPIPort string` (as given; "" = unset), `config.Config.HAAPIKeys []string` (sorted names, never values), `func (c Config) HAPort() int` (8123 under model B; else a valid `ha-api.port`; else 8123). Tasks 5 and 6 call `cfg.HAPort()`.

- [ ] **Step 1: Write the failing tests.** Create `internal/config/haapi_test.go`:

```go
package config

import (
	"strings"
	"testing"
)

// T5 (W-15 D7, D4): ha-api.port parses numbers and strings, defaults to
// 8123, and model B always calls 8123.
func TestHAPort(t *testing.T) {
	cases := []struct {
		in   string
		want int
	}{
		{`{}`, 8123},
		{`{"ha-api":{"port":8124}}`, 8124},
		{`{"ha-api":{"port":"8125"}}`, 8125},
		{`{"ha-api":{"port":8124},"docker":{"network":"ha-addons"}}`, 8123},
	}
	for _, tc := range cases {
		c, err := Parse([]byte(tc.in))
		if err != nil {
			t.Fatalf("%s: %v", tc.in, err)
		}
		if got := c.HAPort(); got != tc.want {
			t.Errorf("%s: HAPort = %d, want %d", tc.in, got, tc.want)
		}
	}
}

// T5: out-of-range and non-numeric ports are fatal, without quoting the value.
func TestValidateHAAPIPort(t *testing.T) {
	for _, v := range []string{`0`, `65536`, `"abc"`, `-1`, `{"x":1}`} {
		c, err := Parse([]byte(`{"ha-api":{"port":` + v + `}}`))
		if err != nil {
			t.Fatalf("%s: %v", v, err)
		}
		_, err = c.Validate()
		if err == nil || err.Error() != "ha-api.port must be a port number from 1 to 65535" {
			t.Errorf("port %s: err = %v", v, err)
		}
	}
	c, _ := Parse([]byte(`{"ha-api":{"port":8124}}`))
	if w, err := c.Validate(); err != nil || len(w) != 0 {
		t.Errorf("port 8124 under model A: warnings %q, err %v; want neither", w, err)
	}
}

// T5 (D4): under model B a port other than 8123 is a warning, not an error.
func TestValidateHAAPIPortModelB(t *testing.T) {
	c, _ := Parse([]byte(`{"docker":{"network":"ha-addons"},"ha-api":{"port":8124}}`))
	w, err := c.Validate()
	if err != nil {
		t.Fatal(err)
	}
	want := `ha-api.port=8124 is ignored under docker.network="ha-addons": the snap publishes Home Assistant on 8123 and calls it there`
	found := false
	for _, s := range w {
		found = found || s == want
	}
	if !found {
		t.Errorf("warnings %q lack %q", w, want)
	}
	c, _ = Parse([]byte(`{"docker":{"network":"ha-addons"},"ha-api":{"port":8123}}`))
	w, _ = c.Validate()
	for _, s := range w {
		if strings.Contains(s, "ha-api.port") {
			t.Errorf("port 8123 under model B warned: %q", s)
		}
	}
}

// T5, M11 (D2b): any ha-api key but port is fatal, and the message names the
// key and the right command but never the value.
func TestValidateRejectsHAAPIToken(t *testing.T) {
	const secret = "eyJhbGciOiJIUzI1NiJ9.c2VjcmV0.c2VjcmV0"
	for _, key := range []string{"token", "access-token"} {
		c, err := Parse([]byte(`{"ha-api":{"` + key + `":"` + secret + `","port":8123}}`))
		if err != nil {
			t.Fatal(err)
		}
		_, err = c.Validate()
		want := "ha-api." + key + " is not a snap option; store the HA token with: sudo home-assistant.api-token set (see README)"
		if err == nil || err.Error() != want {
			t.Errorf("%s: err = %v, want %q", key, err, want)
		}
		if err != nil && strings.Contains(err.Error(), secret) {
			t.Errorf("%s: the error quotes the value", key)
		}
	}
}
```

Create `cmd/launcher/snapconfig_test.go` (a fake `snapctl` on `PATH` answers only the `ha-api` namespace):

```go
package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// T5 (W-15 D2b, D7): snapConfigJSON reads the ha-api namespace, so validate
// sees ha-api.port and can refuse ha-api.token.
func TestSnapConfigJSONReadsHAAPI(t *testing.T) {
	dir := t.TempDir()
	log := filepath.Join(dir, "calls")
	script := "#!/bin/sh\necho \"$*\" >> " + log + "\n" +
		"[ \"$3\" = ha-api ] && echo '{\"ha-api\":{\"port\":8124}}' && exit 0\nexit 1\n"
	if err := os.WriteFile(filepath.Join(dir, "snapctl"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	data, err := snapConfigJSON()
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != `{"ha-api":{"port":8124}}` {
		t.Errorf("snapConfigJSON = %s", data)
	}
	calls, _ := os.ReadFile(log)
	if !strings.Contains(string(calls), "get -d ha-api\n") {
		t.Errorf("snapctl calls %q lack get -d ha-api", calls)
	}
}
```

- [ ] **Step 2: Run them and see them fail.**

Run: `go test ./internal/config/ ./cmd/launcher/ -run 'TestHAPort|TestValidateHAAPI|TestValidateRejectsHAAPIToken|TestSnapConfigJSONReadsHAAPI'`
Expected: FAIL. The config package does not build, and the launcher test shows the missing namespace:

```
FAIL	github.com/giaever-online-iot/home-assistant/internal/config [build failed]
--- FAIL: TestSnapConfigJSONReadsHAAPI (0.00s)
    snapconfig_test.go:26: snapConfigJSON = {}
    snapconfig_test.go:30: snapctl calls "get -d image\nget -d docker\nget -d ingress\nget -d addons\n" lack get -d ha-api
FAIL
FAIL	github.com/giaever-online-iot/home-assistant/cmd/launcher	0.008s
FAIL
# github.com/giaever-online-iot/home-assistant/internal/config [github.com/giaever-online-iot/home-assistant/internal/config.test]
internal/config/haapi_test.go:25:15: c.HAPort undefined (type Config has no field or method HAPort)
```

- [ ] **Step 3: Implement.** Create `internal/config/haapi.go`:

```go
package config

import (
	"errors"
	"fmt"
	"strconv"
)

// haAPIDefaultPort is HA's default port and the one the snap publishes under
// model B (W-15 D4).
const haAPIDefaultPort = 8123

// HAPort is the port the launcher calls HA's API on, at 127.0.0.1: always
// 8123 under model B, else ha-api.port (default 8123) (W-15 D4, D7).
func (c Config) HAPort() int {
	if c.Network == addonsNetworkName {
		return haAPIDefaultPort
	}
	if n, err := strconv.Atoi(c.HAAPIPort); err == nil && n >= 1 && n <= 65535 {
		return n
	}
	return haAPIDefaultPort
}

// validateHAAPI rejects every ha-api.* key but port, without its value
// (W-15 D2b), checks the port, and warns when model B ignores it (D4).
func (c Config) validateHAAPI() (warnings []string, err error) {
	if len(c.HAAPIKeys) > 0 {
		return nil, fmt.Errorf("ha-api.%s is not a snap option; store the HA token with: sudo home-assistant.api-token set (see README)", c.HAAPIKeys[0])
	}
	if c.HAAPIPort == "" {
		return nil, nil
	}
	if !validPort(c.HAAPIPort) {
		return nil, errors.New("ha-api.port must be a port number from 1 to 65535")
	}
	if c.Network == addonsNetworkName && c.HAAPIPort != strconv.Itoa(haAPIDefaultPort) {
		warnings = append(warnings, fmt.Sprintf("ha-api.port=%s is ignored under docker.network=%q: the snap publishes Home Assistant on 8123 and calls it there", c.HAAPIPort, addonsNetworkName))
	}
	return warnings, nil
}
```

Then apply to `internal/config/config.go` and `cmd/launcher/main.go`:

```diff
diff --git a/cmd/launcher/main.go b/cmd/launcher/main.go
--- a/cmd/launcher/main.go
+++ b/cmd/launcher/main.go
@@ -45,7 +45,7 @@ func snapConfigJSON() ([]byte, error) {
 	// configure hook and rolls back the whole install. Query each config namespace
 	// and tolerate "unset" so an unconfigured install resolves to all-defaults.
 	merged := map[string]json.RawMessage{}
-	for _, ns := range []string{"image", "docker", "ingress", "addons"} {
+	for _, ns := range []string{"image", "docker", "ingress", "addons", "ha-api"} {
 		out, err := exec.Command("snapctl", "get", "-d", ns).Output()
 		if err != nil {
 			continue // namespace not set on this install → defaults apply
diff --git a/internal/config/config.go b/internal/config/config.go
--- a/internal/config/config.go
+++ b/internal/config/config.go
@@ -3,6 +3,7 @@ package config
 import (
 	"encoding/json"
 	"fmt"
+	"sort"
 	"strings"
 )
 
@@ -22,6 +23,8 @@ type Config struct {
 	ExtraArgs     string
 	Ingress       map[string]IngressSpec
 	Addons        map[string]AddonSpec
+	HAAPIPort     string   // ha-api.port as given; "" = unset (W-15 D7)
+	HAAPIKeys     []string // every other ha-api.* key, sorted; never values (D2b)
 }
 
 // IngressSpec is one hass_ingress sidebar panel that proxies to a backend URL.
@@ -58,6 +61,7 @@ type rawConfig struct {
 		RequireAdmin *bool  `json:"require-admin"`
 	} `json:"ingress"`
 	Addons map[string]rawAddon `json:"addons"`
+	HAAPI  map[string]any      `json:"ha-api"`
 }
 
 const (
@@ -98,6 +102,16 @@ func Parse(data []byte) (Config, error) {
 			addons[name] = a.toSpec()
 		}
 	}
+	var haPort string
+	var haKeys []string
+	for k, v := range raw.HAAPI {
+		if k == "port" {
+			haPort = anyToString(v)
+			continue
+		}
+		haKeys = append(haKeys, k)
+	}
+	sort.Strings(haKeys)
 	return Config{
 		ImageRegistry: orDefault(raw.Image.Registry, defaultRegistry),
 		ImageChannel:  orDefault(raw.Image.Channel, defaultChannel),
@@ -113,6 +127,8 @@ func Parse(data []byte) (Config, error) {
 		ExtraArgs:     raw.Docker.ExtraArgs,
 		Ingress:       ingress,
 		Addons:        addons,
+		HAAPIPort:     haPort,
+		HAAPIKeys:     haKeys,
 	}, nil
 }
 
@@ -168,5 +184,10 @@ func (c Config) Validate() (warnings []string, err error) {
 	if err := c.validateAddons(); err != nil {
 		return warnings, err
 	}
+	haWarnings, err := c.validateHAAPI()
+	warnings = append(warnings, haWarnings...)
+	if err != nil {
+		return warnings, err
+	}
 	return warnings, nil
 }
```

- [ ] **Step 4: Run them and see them pass.**

Run: `gofmt -w internal/config cmd/launcher && go test ./internal/config/ ./cmd/launcher/ -run 'TestHAPort|TestValidateHAAPI|TestValidateRejectsHAAPIToken|TestSnapConfigJSONReadsHAAPI' && go vet ./... && go test ./...`
Expected: `ok` for every package.

- [ ] **Step 5: Commit.**

```bash
git add internal/config/haapi.go internal/config/haapi_test.go internal/config/config.go cmd/launcher/main.go cmd/launcher/snapconfig_test.go
git commit -m "feat(config): ha-api namespace: ha-api.port, refuse any other ha-api key (W-15 D2b, D4, D7, T5)"
```

---

### Task 2: the token store and the marker (D2, D2a, D9; T1)

**Files:**
- Create: `internal/haapi/token.go`, `internal/haapi/token_test.go`

**Interfaces:**
- Produces (package `haapi`): `MaxTokenLen = 4096`; `ErrNotSet`; `ValidToken(tok string) error`; `ReadToken(r io.Reader) (string, error)` (reads at most 4097 bytes, trims, validates); `CheckAccess(dir string) error` (nil, or an `fs.ErrPermission` error); `SaveToken(dir, tok string) error` (validates, atomic, clears the marker); `LoadToken(dir string) (string, error)` (`ErrNotSet` for a missing file or `dir == ""`; a permission error stays distinct); `TokenStored(dir string) (time.Time, error)`; `RemoveToken(dir string) error` (token and marker, idempotent); `MarkerKind` with `MarkRejected`, `MarkBanned`; `MarkerInfo{Kind, Status, At}`; `Mark(dir, kind, status, at) error`; `Marker(dir) (MarkerInfo, bool)`; `ClearMarker(dir string, kinds ...MarkerKind) error` (no kinds = any).
- The package-level `rename = os.Rename` exists only so `TestSaveTokenAtomic` can fail the swap.

- [ ] **Step 1: Write the failing tests.** Create `internal/haapi/token_test.go`:

```go
package haapi

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// goodToken has HA's long-lived token shape (three base64url parts).
const goodToken = "eyJhbGciOiJIUzI1NiJ9.eyJpc3MiOiJ3MTUifQ.c2lnbmF0dXJlLXNlbnRpbmVs"

func mode(t *testing.T, path string) os.FileMode {
	t.Helper()
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return fi.Mode().Perm()
}

// T1, M10: the directory is 0700 and the file 0600, also when the directory
// already existed with a looser mode.
func TestSaveTokenModes(t *testing.T) {
	for _, pre := range []bool{false, true} {
		dir := filepath.Join(t.TempDir(), "ha-api")
		if pre {
			if err := os.Mkdir(dir, 0o755); err != nil {
				t.Fatal(err)
			}
		}
		if err := SaveToken(dir, goodToken); err != nil {
			t.Fatalf("SaveToken: %v", err)
		}
		if m := mode(t, dir); m != 0o700 {
			t.Errorf("pre-existing=%v: dir mode %o, want 700", pre, m)
		}
		if m := mode(t, filepath.Join(dir, "token")); m != 0o600 {
			t.Errorf("pre-existing=%v: token mode %o, want 600", pre, m)
		}
	}
}

// T1: a failed rename leaves the old token in place and no temp file behind.
func TestSaveTokenAtomic(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "ha-api")
	if err := SaveToken(dir, goodToken); err != nil {
		t.Fatal(err)
	}
	rename = func(string, string) error { return errors.New("injected rename failure") }
	t.Cleanup(func() { rename = os.Rename })
	if err := SaveToken(dir, "a.b.c"); err == nil {
		t.Fatal("SaveToken succeeded through a failed rename")
	}
	if got, err := LoadToken(dir); err != nil || got != goodToken {
		t.Errorf("after a failed save: LoadToken = %q, %v; want the old token", got, err)
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 {
		t.Errorf("dir holds %d entries after a failed save, want only the token", len(entries))
	}
}

// T1: round trip with trimming; ENOENT is ErrNotSet; EACCES is a distinct
// permission error, never ErrNotSet (M16's store half).
func TestLoadToken(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "ha-api")
	if _, err := LoadToken(dir); !errors.Is(err, ErrNotSet) {
		t.Errorf("missing: err = %v, want ErrNotSet", err)
	}
	if _, err := LoadToken(""); !errors.Is(err, ErrNotSet) {
		t.Errorf(`dir "": err = %v, want ErrNotSet`, err)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "token"), []byte("  "+goodToken+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := LoadToken(dir); err != nil || got != goodToken {
		t.Errorf("LoadToken = %q, %v; want the trimmed token", got, err)
	}
	if os.Geteuid() == 0 {
		t.Skip("root reads a 0000 file; the EACCES case needs a non-root run")
	}
	if err := os.Chmod(filepath.Join(dir, "token"), 0); err != nil {
		t.Fatal(err)
	}
	_, err := LoadToken(dir)
	if !errors.Is(err, fs.ErrPermission) || errors.Is(err, ErrNotSet) {
		t.Errorf("unreadable: err = %v, want a permission error that is not ErrNotSet", err)
	}
}

// T1: the format check, and no error quotes its input.
func TestValidToken(t *testing.T) {
	bad := map[string]string{
		"empty":        "",
		"two segments": "abc.def",
		"newline":      "abc.def\nX-Evil: 1.ghi",
		"space":        "abc.d ef.ghi",
		"non-ASCII":    "abc.dæf.ghi",
		"too long":     "a." + strings.Repeat("b", MaxTokenLen) + ".c",
	}
	for name, in := range bad {
		err := ValidToken(in)
		if err == nil {
			t.Errorf("%s: accepted", name)
			continue
		}
		if in != "" && strings.Contains(err.Error(), in) {
			t.Errorf("%s: error %q quotes the input", name, err)
		}
	}
	if err := ValidToken(goodToken); err != nil {
		t.Errorf("a well-formed token is rejected: %v", err)
	}
}

// huge stands in for `set < /dev/zero`: 1 MiB of 'a' (finite, so a
// mutant that reads to EOF fails instead of hanging), counting what it hands
// out.
type huge struct{ n int }

func (h *huge) Read(p []byte) (int, error) {
	if h.n >= 1<<20 {
		return 0, io.EOF
	}
	for i := range p {
		p[i] = 'a'
	}
	h.n += len(p)
	return len(p), nil
}

// T1: stdin is read through a 4097-byte limit, never to EOF.
func TestReadTokenBounded(t *testing.T) {
	r := &huge{}
	if _, err := ReadToken(r); err == nil {
		t.Fatal("1 MiB of input was accepted")
	}
	if r.n > MaxTokenLen+1 {
		t.Errorf("read %d bytes, want at most %d", r.n, MaxTokenLen+1)
	}
	got, err := ReadToken(strings.NewReader("\n  " + goodToken + "  \n"))
	if err != nil || got != goodToken {
		t.Errorf("ReadToken = %q, %v; want the trimmed token", got, err)
	}
}

// T1: RemoveToken is idempotent and takes the marker with it.
func TestRemoveToken(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "ha-api")
	if err := RemoveToken(dir); err != nil {
		t.Errorf("RemoveToken on nothing: %v", err)
	}
	if err := SaveToken(dir, goodToken); err != nil {
		t.Fatal(err)
	}
	if err := Mark(dir, MarkRejected, 401, time.Now()); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if err := RemoveToken(dir); err != nil {
			t.Errorf("RemoveToken #%d: %v", i+1, err)
		}
	}
	if _, err := LoadToken(dir); !errors.Is(err, ErrNotSet) {
		t.Errorf("after RemoveToken: err = %v, want ErrNotSet", err)
	}
	if _, ok := Marker(dir); ok {
		t.Error("the marker survived RemoveToken")
	}
}

// T1, D9: SaveToken clears either marker kind.
func TestSaveTokenClearsMarker(t *testing.T) {
	for _, kind := range []MarkerKind{MarkRejected, MarkBanned} {
		dir := filepath.Join(t.TempDir(), "ha-api")
		if err := Mark(dir, kind, 401, time.Now()); err != nil {
			t.Fatal(err)
		}
		if err := SaveToken(dir, goodToken); err != nil {
			t.Fatal(err)
		}
		if _, ok := Marker(dir); ok {
			t.Errorf("%s: marker kept after SaveToken", kind)
		}
	}
}

// D9: the marker round-trips with no token data, is 0600, clears by kind,
// and a damaged one still counts as rejected.
func TestMarker(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "ha-api")
	at := time.Date(2026, 12, 15, 10, 30, 0, 0, time.UTC)
	if err := Mark(dir, MarkBanned, 403, at); err != nil {
		t.Fatal(err)
	}
	if m := mode(t, filepath.Join(dir, "marker")); m != 0o600 {
		t.Errorf("marker mode %o, want 600", m)
	}
	m, ok := Marker(dir)
	if !ok || m.Kind != MarkBanned || m.Status != 403 || !m.At.Equal(at) {
		t.Errorf("Marker = %+v, %v", m, ok)
	}
	if err := ClearMarker(dir, MarkRejected); err != nil {
		t.Fatal(err)
	}
	if _, ok := Marker(dir); !ok {
		t.Error("ClearMarker(rejected) removed a banned marker")
	}
	if err := ClearMarker(dir, MarkBanned); err != nil {
		t.Fatal(err)
	}
	if _, ok := Marker(dir); ok {
		t.Error("ClearMarker(banned) kept a banned marker")
	}
	if err := os.WriteFile(filepath.Join(dir, "marker"), []byte("{garbage"), 0o600); err != nil {
		t.Fatal(err)
	}
	if m, ok := Marker(dir); !ok || m.Kind != MarkRejected {
		t.Errorf("damaged marker = %+v, %v; want rejected, present", m, ok)
	}
}
```

- [ ] **Step 2: Run them and see them fail.**

Run: `go test ./internal/haapi/`
Expected: FAIL, the package has no code yet:

```
FAIL	github.com/giaever-online-iot/home-assistant/internal/haapi [build failed]
FAIL
# github.com/giaever-online-iot/home-assistant/internal/haapi [github.com/giaever-online-iot/home-assistant/internal/haapi.test]
internal/haapi/token_test.go:36:13: undefined: SaveToken
internal/haapi/token_test.go:51:12: undefined: SaveToken
internal/haapi/token_test.go:54:2: undefined: rename
internal/haapi/token_test.go:55:21: undefined: rename
internal/haapi/token_test.go:56:12: undefined: SaveToken
internal/haapi/token_test.go:59:17: undefined: LoadToken
internal/haapi/token_test.go:72:15: undefined: LoadToken
internal/haapi/token_test.go:72:47: undefined: ErrNotSet
internal/haapi/token_test.go:75:15: undefined: LoadToken
```

- [ ] **Step 3: Implement.** Create `internal/haapi/token.go`. The directory is created 0700 and an existing one is tightened to 0700; the file goes through `os.CreateTemp` in the same directory, `Chmod(0o600)`, write, `Sync`, `Close`, then `rename`. No error text contains the input:

```go
// Package haapi is the launcher's access to Home Assistant's REST API: a
// root-only token store, a rejection marker and a loopback-only client
// (W-15 D3). Nothing in it is specific to ingress.
package haapi

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

const (
	tokenFile  = "token"
	markerFile = "marker"
	// MaxTokenLen bounds a token, and how much of stdin is ever read (D2a).
	MaxTokenLen = 4096
)

// ErrNotSet means no token is stored (the file does not exist).
var ErrNotSet = errors.New("no HA API token stored")

// tokenRE is a JWT, which is what HA's long-lived access tokens are (D2a).
var tokenRE = regexp.MustCompile(`^[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+$`)

// rename is os.Rename; a test replaces it to fail the atomic swap.
var rename = os.Rename

// ValidToken checks the D2a format. Its errors never quote the input.
func ValidToken(tok string) error {
	switch {
	case tok == "":
		return errors.New("the token is empty")
	case len(tok) > MaxTokenLen:
		return fmt.Errorf("the token is longer than %d bytes", MaxTokenLen)
	case !tokenRE.MatchString(tok):
		return errors.New("that is not a Home Assistant long-lived access token (three dot-separated parts of letters, digits, - and _)")
	}
	return nil
}

// ReadToken reads a token from r: at most MaxTokenLen+1 bytes are read, so an
// endless reader is cut off; surrounding whitespace is trimmed (D2a).
func ReadToken(r io.Reader) (string, error) {
	b, err := io.ReadAll(io.LimitReader(r, MaxTokenLen+1))
	if err != nil {
		return "", errors.New("reading the token from stdin failed")
	}
	if len(b) > MaxTokenLen {
		return "", fmt.Errorf("the token is longer than %d bytes", MaxTokenLen)
	}
	tok := strings.TrimSpace(string(b))
	if err := ValidToken(tok); err != nil {
		return "", err
	}
	return tok, nil
}

// CheckAccess reports whether dir can be listed: nil when it can or does not
// exist; an fs.ErrPermission error when the caller may not (D2a root rule).
func CheckAccess(dir string) error {
	if _, err := os.ReadDir(dir); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// SaveToken validates tok and stores it atomically in dir/token (0600, dir
// 0700), then clears any marker (D2, D9).
func SaveToken(dir, tok string) error {
	if err := ValidToken(tok); err != nil {
		return err
	}
	if err := writeAtomic(dir, tokenFile, []byte(tok)); err != nil {
		return err
	}
	return ClearMarker(dir)
}

// LoadToken returns the stored token. A missing file (or dir "") is
// ErrNotSet; any other read error is returned as is, so errors.Is(err,
// fs.ErrPermission) tells "not root" apart from "not set" (D2a).
func LoadToken(dir string) (string, error) {
	if dir == "" {
		return "", ErrNotSet
	}
	b, err := os.ReadFile(filepath.Join(dir, tokenFile))
	if errors.Is(err, fs.ErrNotExist) {
		return "", ErrNotSet
	}
	if err != nil {
		return "", err
	}
	tok := strings.TrimSpace(string(b))
	if ValidToken(tok) != nil {
		return "", errors.New("the stored HA API token is malformed; store it again with: sudo home-assistant.api-token set")
	}
	return tok, nil
}

// TokenStored returns when the token was stored (its file's mtime), or
// ErrNotSet.
func TokenStored(dir string) (time.Time, error) {
	if dir == "" {
		return time.Time{}, ErrNotSet
	}
	fi, err := os.Stat(filepath.Join(dir, tokenFile))
	if errors.Is(err, fs.ErrNotExist) {
		return time.Time{}, ErrNotSet
	}
	if err != nil {
		return time.Time{}, err
	}
	return fi.ModTime(), nil
}

// RemoveToken deletes the token and the marker. It is idempotent.
func RemoveToken(dir string) error {
	for _, name := range []string{tokenFile, markerFile} {
		if err := os.Remove(filepath.Join(dir, name)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	return nil
}

// MarkerKind says why the token is no longer sent automatically (D9).
type MarkerKind string

const (
	MarkRejected MarkerKind = "rejected" // HA answered 401
	MarkBanned   MarkerKind = "banned"   // HA answered 403: the address is banned
)

// MarkerInfo is the marker file's content: no token data.
type MarkerInfo struct {
	Kind   MarkerKind `json:"kind"`
	Status int        `json:"status"`
	At     time.Time  `json:"at"`
}

// Mark writes the marker atomically (D9).
func Mark(dir string, kind MarkerKind, status int, at time.Time) error {
	b, err := json.Marshal(MarkerInfo{Kind: kind, Status: status, At: at.UTC()})
	if err != nil {
		return err
	}
	return writeAtomic(dir, markerFile, b)
}

// Marker reads the marker. Any marker file that exists counts: one that
// cannot be parsed reads as rejected at an unknown time, so a damaged marker
// never lets the token be sent again.
func Marker(dir string) (MarkerInfo, bool) {
	if dir == "" {
		return MarkerInfo{}, false
	}
	b, err := os.ReadFile(filepath.Join(dir, markerFile))
	if errors.Is(err, fs.ErrNotExist) {
		return MarkerInfo{}, false
	}
	var m MarkerInfo
	if err != nil || json.Unmarshal(b, &m) != nil || (m.Kind != MarkRejected && m.Kind != MarkBanned) {
		return MarkerInfo{Kind: MarkRejected}, true
	}
	return m, true
}

// ClearMarker removes the marker: any kind when kinds is empty, else only a
// marker of one of kinds (a successful check clears banned only, D9).
func ClearMarker(dir string, kinds ...MarkerKind) error {
	if len(kinds) > 0 {
		m, ok := Marker(dir)
		if !ok {
			return nil
		}
		match := false
		for _, k := range kinds {
			match = match || m.Kind == k
		}
		if !match {
			return nil
		}
	}
	err := os.Remove(filepath.Join(dir, markerFile))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// writeAtomic writes dir/name with mode 0600 through a temp file, fsync and
// rename, creating dir with mode 0700 (and tightening an existing one).
func writeAtomic(dir, name string, data []byte) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, "."+name+"-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name()) // a no-op after the rename
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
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
	return rename(tmp.Name(), filepath.Join(dir, name))
}
```

- [ ] **Step 4: Run them and see them pass.**

Run: `gofmt -w internal/haapi && go test ./internal/haapi/ -v`
Expected: every test `PASS`. Run as a normal user: as root, the two EACCES cases skip themselves.

- [ ] **Step 5: Commit.**

```bash
git add internal/haapi/token.go internal/haapi/token_test.go
git commit -m "feat(haapi): root-only token store and rejection marker (W-15 D2, D2a, D9, T1)"
```

---

### Task 3: the loopback HA client (D3, D4, D6, D2c; T2)

**Files:**
- Create: `internal/haapi/client.go`, `internal/haapi/client_test.go`

**Interfaces:**
- Produces (package `haapi`): `OutcomeKind` with `OutcomeOK` (2xx), `OutcomeBadRequest` (400), `OutcomeUnauthorized` (401), `OutcomeBanned` (403), `OutcomeStopping` (503), `OutcomeUnreachable` (no HTTP answer), `OutcomeOther`; `Outcome{Kind, Status int, Detail string}` with `OK() bool` and `String() string` (`rejected (401)`, `banned (403)`, `Home Assistant is stopping`, `Home Assistant API not reachable (<detail>)`, `Home Assistant answered <code>`); `Options{DiscoverTimeout, StateTimeout, CallTimeout}` (zero = 5 s, 5 s, 30 s, through the unexported `Options.effective()`, the one place the defaults live); `NewClient(port int, token string, opts Options) *Client`; `(*Client).Discover(ctx) Outcome` (a 403 to `/manifest.json` is `OutcomeBanned`, G4; any other non-200 is `OutcomeOther`); `(*Client).State(ctx) (string, Outcome)`; `(*Client).CallService(ctx, domain, service string, data any) Outcome`. `State` and `CallService` discover first if needed.
- The unexported `attempts []string` records the schemes discovery tried, for the tests.

- [ ] **Step 1: Write the failing tests.** Create `internal/haapi/client_test.go`. The fixtures are G2's `newTLSHA` (TLS that closes on plain HTTP, like aiohttp) and a raw listener that writes TLS alert bytes:

```go
package haapi

import (
	"context"
	"crypto/tls"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// sentinel is the token every client test uses; T2's scan asserts it never
// appears in an outcome.
const sentinel = "SENTINEL.t0ken-w15.SENTINEL"

// short keeps the timeout cases fast.
var short = Options{DiscoverTimeout: 300 * time.Millisecond, StateTimeout: 300 * time.Millisecond, CallTimeout: 300 * time.Millisecond}

// hit is one request a fake HA saw.
type hit struct{ method, path, auth, ctype, body string }

// fakeHA records every request and answers /manifest.json with 200, then
// /api/config and /api/services/* from status and state.
type fakeHA struct {
	mu     sync.Mutex
	hits   []hit
	status int    // answer to the authenticated requests; 0 = 200
	state  string // /api/config's state; "" = RUNNING
	sleep  time.Duration
}

func (f *fakeHA) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	b := make([]byte, 1024)
	n, _ := r.Body.Read(b)
	f.mu.Lock()
	f.hits = append(f.hits, hit{r.Method, r.URL.Path, r.Header.Get("Authorization"), r.Header.Get("Content-Type"), string(b[:n])})
	f.mu.Unlock()
	if r.URL.Path == "/manifest.json" {
		w.WriteHeader(http.StatusOK)
		return
	}
	time.Sleep(f.sleep)
	if f.status != 0 && f.status != http.StatusOK {
		w.WriteHeader(f.status)
		return
	}
	if r.URL.Path == "/api/config" {
		st := f.state
		if st == "" {
			st = "RUNNING"
		}
		w.Write([]byte(`{"components":["ingress"],"state":"` + st + `","version":"2026.12.2"}`))
		return
	}
	w.Write([]byte("[]"))
}

func (f *fakeHA) all() []hit {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]hit(nil), f.hits...)
}

// portOf is the port of an httptest server's 127.0.0.1 listener.
func portOf(t *testing.T, rawURL string) int {
	t.Helper()
	u, err := url.Parse(rawURL)
	if err != nil {
		t.Fatal(err)
	}
	p, _ := strconv.Atoi(u.Port())
	return p
}

// noToken is T2's sentinel scan for one outcome.
func noToken(t *testing.T, name string, o Outcome) {
	t.Helper()
	if s := o.String() + " " + o.Detail; strings.Contains(s, sentinel) || strings.Contains(s, "Bearer") {
		t.Errorf("%s: outcome text %q carries the token", name, s)
	}
}

// closedPort is a port nothing listens on.
func closedPort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	p := ln.Addr().(*net.TCPAddr).Port
	ln.Close()
	return p
}

// T2: the request shapes.
func TestClientRequests(t *testing.T) {
	ha := &fakeHA{}
	srv := httptest.NewServer(ha)
	defer srv.Close()
	c := NewClient(portOf(t, srv.URL), sentinel, short)
	state, o := c.State(context.Background())
	if !o.OK() || state != "RUNNING" {
		t.Fatalf("State = %q, %v", state, o)
	}
	noToken(t, "State", o)
	o = c.CallService(context.Background(), "ingress", "reload", nil)
	if !o.OK() {
		t.Fatalf("CallService = %v", o)
	}
	noToken(t, "CallService", o)
	hits := ha.all()
	want := []hit{
		{"GET", "/manifest.json", "", "", ""},
		{"GET", "/api/config", "Bearer " + sentinel, "", ""},
		{"POST", "/api/services/ingress/reload", "Bearer " + sentinel, "application/json", ""},
	}
	if len(hits) != len(want) {
		t.Fatalf("hits %+v, want %+v", hits, want)
	}
	for i := range want {
		if hits[i] != want[i] {
			t.Errorf("hit %d = %+v, want %+v", i, hits[i], want[i])
		}
	}
	if o := c.CallService(context.Background(), "persistent_notification", "create", map[string]string{"message": "m"}); !o.OK() {
		t.Fatalf("CallService with data = %v", o)
	}
	if last := ha.all()[3]; last.body != `{"message":"m"}` {
		t.Errorf("data body = %q", last.body)
	}
}

// T2, M8, M14: each answer is classified; 403 is banned, not unauthorized.
func TestClientOutcomes(t *testing.T) {
	cases := []struct {
		status int
		kind   OutcomeKind
		text   string
	}{
		{200, OutcomeOK, "ok"},
		{400, OutcomeBadRequest, "Home Assistant answered 400"},
		{401, OutcomeUnauthorized, "rejected (401)"},
		{403, OutcomeBanned, "banned (403)"},
		{500, OutcomeOther, "Home Assistant answered 500"},
		{503, OutcomeStopping, "Home Assistant is stopping"},
	}
	for _, tc := range cases {
		srv := httptest.NewServer(&fakeHA{status: tc.status})
		o := NewClient(portOf(t, srv.URL), sentinel, short).CallService(context.Background(), "ingress", "reload", nil)
		srv.Close()
		if o.Kind != tc.kind || o.Status != tc.status || o.String() != tc.text {
			t.Errorf("%d: outcome %+v %q, want %s %q", tc.status, o, o.String(), tc.kind, tc.text)
		}
		noToken(t, strconv.Itoa(tc.status), o)
	}
}

// T2, M3: a slow HA and a refused port are unreachable, with a short error
// that carries neither the token nor the URL.
func TestClientUnreachable(t *testing.T) {
	srv := httptest.NewServer(&fakeHA{sleep: time.Second})
	defer srv.Close()
	start := time.Now()
	o := NewClient(portOf(t, srv.URL), sentinel, short).CallService(context.Background(), "ingress", "reload", nil)
	if o.Kind != OutcomeUnreachable || o.Detail != "timed out" {
		t.Errorf("slow HA: %+v, want unreachable (timed out)", o)
	}
	if d := time.Since(start); d > 900*time.Millisecond {
		t.Errorf("slow HA took %v, want about the 300 ms call timeout", d)
	}
	noToken(t, "timeout", o)
	o = NewClient(closedPort(t), sentinel, short).CallService(context.Background(), "ingress", "reload", nil)
	if o.Kind != OutcomeUnreachable || !strings.Contains(o.Detail, "connection refused") || strings.Contains(o.Detail, "http://") {
		t.Errorf("refused: %+v, want unreachable with a short connection-refused error", o)
	}
	noToken(t, "refused", o)
}

// T2, M2: a redirect is not followed and comes back as a non-2xx outcome.
func TestClientNoRedirect(t *testing.T) {
	target := &fakeHA{}
	tsrv := httptest.NewServer(target)
	defer tsrv.Close()
	mux := http.NewServeMux()
	mux.HandleFunc("/manifest.json", func(w http.ResponseWriter, r *http.Request) {})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, tsrv.URL+r.URL.Path, http.StatusFound)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	o := NewClient(portOf(t, srv.URL), sentinel, short).CallService(context.Background(), "ingress", "reload", nil)
	if o.OK() || o.Status != http.StatusFound {
		t.Errorf("outcome %+v, want the 302 itself", o)
	}
	noToken(t, "redirect", o)
	if n := len(target.all()); n != 0 {
		t.Errorf("the redirect target got %d request(s), want 0", n)
	}
}

// T2, M1: no proxy, ever. Go never proxies 127.0.0.1 from the environment,
// so the recording proxy alone cannot catch ProxyFromEnvironment; the
// transport's Proxy field must be nil.
func TestClientNoProxy(t *testing.T) {
	proxy := &fakeHA{}
	psrv := httptest.NewServer(proxy)
	defer psrv.Close()
	t.Setenv("HTTP_PROXY", psrv.URL)
	t.Setenv("HTTPS_PROXY", psrv.URL)
	srv := httptest.NewServer(&fakeHA{})
	defer srv.Close()
	c := NewClient(portOf(t, srv.URL), sentinel, short)
	o := c.CallService(context.Background(), "ingress", "reload", nil)
	if !o.OK() {
		t.Errorf("outcome %+v", o)
	}
	noToken(t, "proxy", o)
	if n := len(proxy.all()); n != 0 {
		t.Errorf("the proxy got %d request(s), want 0", n)
	}
	if tr := c.hc.Transport.(*http.Transport); tr.Proxy != nil {
		t.Error("the transport has a Proxy func; it must be nil (D6)")
	}
}

// opaqueConn hides *tls.Conn from net/http's server, which would otherwise
// answer a plain request with its own "400 Bad Request". Hidden, a plain
// request just fails the handshake and the connection closes, which is what
// HA's aiohttp TLS listener does.
type opaqueConn struct{ net.Conn }

type opaqueListener struct {
	net.Listener
	cfg *tls.Config
}

func (l opaqueListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	return opaqueConn{tls.Server(c, l.cfg)}, nil
}

// newTLSHA serves h over TLS with httptest's self-signed certificate, the
// way HA does with ssl_certificate set.
func newTLSHA(t *testing.T, h http.Handler) int {
	t.Helper()
	cert := httptest.NewTLSServer(h) // only for its certificate
	cfg := cert.TLS.Clone()
	cert.Close()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: h}
	go srv.Serve(opaqueListener{ln, cfg})
	t.Cleanup(func() { srv.Close() })
	return ln.Addr().(*net.TCPAddr).Port
}

// T2, M12: against TLS, plain fails as not-HTTP, https succeeds, and the
// token is sent only on the authenticated request after discovery.
func TestDiscoverTLS(t *testing.T) {
	ha := &fakeHA{}
	c := NewClient(newTLSHA(t, ha), sentinel, short)
	state, o := c.State(context.Background())
	if !o.OK() || state != "RUNNING" {
		t.Fatalf("State over TLS = %q, %+v", state, o)
	}
	noToken(t, "TLS", o)
	if strings.Join(c.attempts, ",") != "http,https" {
		t.Errorf("attempts %v, want [http https]", c.attempts)
	}
	for _, h := range ha.all() {
		if h.path == "/manifest.json" && h.auth != "" {
			t.Errorf("discovery sent Authorization %q", h.auth)
		}
	}
}

// T2: a listener that answers with TLS alert bytes (not HTTP) also leads to
// the https attempt.
func TestDiscoverMalformedTriesHTTPS(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			c.Write([]byte("\x15\x03\x01\x00\x02\x02\x50"))
			c.Close()
		}
	}()
	c := NewClient(ln.Addr().(*net.TCPAddr).Port, sentinel, short)
	o := c.Discover(context.Background())
	if o.OK() || strings.Join(c.attempts, ",") != "http,https" {
		t.Errorf("outcome %+v, attempts %v; want a failure after http and https", o, c.attempts)
	}
	noToken(t, "malformed", o)
}

// T2, M19: a refused port and a plain 404 never try https; a listener that
// never answers is given up after the discovery timeout.
func TestDiscoverNoHTTPS(t *testing.T) {
	c := NewClient(closedPort(t), sentinel, short)
	if o := c.Discover(context.Background()); o.Kind != OutcomeUnreachable || len(c.attempts) != 1 {
		t.Errorf("refused: %+v after %v, want unreachable after http only", o, c.attempts)
	}

	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()
	c = NewClient(portOf(t, srv.URL), sentinel, short)
	if o := c.Discover(context.Background()); o.Kind != OutcomeOther || o.Status != 404 || len(c.attempts) != 1 {
		t.Errorf("404: %+v after %v, want answered 404 after http only", o, c.attempts)
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	var held []net.Conn
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			held = append(held, c) // accept, never answer
		}
	}()
	c = NewClient(ln.Addr().(*net.TCPAddr).Port, sentinel, short)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second) // bounds a mutant
	defer cancel()
	start := time.Now()
	o := c.Discover(ctx)
	if o.Kind != OutcomeUnreachable || len(c.attempts) != 1 {
		t.Errorf("silent: %+v after %v, want unreachable after http only", o, c.attempts)
	}
	if d := time.Since(start); d > 900*time.Millisecond {
		t.Errorf("silent listener held discovery %v, want about the 300 ms timeout", d)
	}
	noToken(t, "silent", o)
}

// T2, M31 (D9, ban.py:84-88): a banned address gets 403 on every request,
// the unauthenticated discovery included; that is banned, not "answered
// 403", and no https attempt follows.
func TestDiscoverBanned(t *testing.T) {
	ha := &fakeHA{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ha.ServeHTTP(httptest.NewRecorder(), r) // record the hit only
		w.WriteHeader(http.StatusForbidden)
	}))
	defer srv.Close()
	c := NewClient(portOf(t, srv.URL), sentinel, short)
	state, o := c.State(context.Background())
	if state != "" || o.Kind != OutcomeBanned || o.Status != 403 || o.String() != "banned (403)" {
		t.Errorf("State on a banned address = %q, %+v; want banned (403)", state, o)
	}
	if strings.Join(c.attempts, ",") != "http" {
		t.Errorf("attempts %v, want [http]", c.attempts)
	}
	for _, h := range ha.all() {
		if h.auth != "" || h.path != "/manifest.json" {
			t.Errorf("a banned discovery went on to %s %s (auth %q)", h.method, h.path, h.auth)
		}
	}
	noToken(t, "banned", o)
}

// D6, M34, M35: zero options mean 5 s per discovery attempt, 5 s for State
// and 30 s for a call (the 45 s worst case); a set field overrides only
// itself.
func TestDefaultTimeouts(t *testing.T) {
	d, s, c := Options{}.effective()
	if d != 5*time.Second || s != 5*time.Second || c != 30*time.Second {
		t.Errorf("Options{}.effective() = %v, %v, %v; want 5s, 5s, 30s", d, s, c)
	}
	d, s, c = Options{CallTimeout: time.Second}.effective()
	if d != 5*time.Second || s != 5*time.Second || c != time.Second {
		t.Errorf("CallTimeout 1s: %v, %v, %v; want 5s, 5s, 1s", d, s, c)
	}
}
```

- [ ] **Step 2: Run them and see them fail.**

Run: `go test ./internal/haapi/`
Expected: FAIL, the client does not exist:

```
FAIL	github.com/giaever-online-iot/home-assistant/internal/haapi [build failed]
FAIL
# github.com/giaever-online-iot/home-assistant/internal/haapi [github.com/giaever-online-iot/home-assistant/internal/haapi.test]
internal/haapi/client_test.go:22:13: undefined: Options
internal/haapi/client_test.go:81:43: undefined: Outcome
internal/haapi/client_test.go:105:7: undefined: NewClient
internal/haapi/client_test.go:142:10: undefined: OutcomeKind
internal/haapi/client_test.go:145:9: undefined: OutcomeOK
internal/haapi/client_test.go:146:9: undefined: OutcomeBadRequest
internal/haapi/client_test.go:147:9: undefined: OutcomeUnauthorized
internal/haapi/client_test.go:148:9: undefined: OutcomeBanned
internal/haapi/client_test.go:149:9: undefined: OutcomeOther
```

- [ ] **Step 3: Implement.** Create `internal/haapi/client.go`. The transport has `Proxy: nil`, `InsecureSkipVerify: true` (the host is always `127.0.0.1`) and keep-alives off; the `http.Client` has `CheckRedirect` returning `http.ErrUseLastResponse`. Discovery sends no `Authorization`, and maps a 403 to `OutcomeBanned` (G4); `notHTTP` is the D6 trigger for the https attempt (EOF, unexpected EOF, connection reset, "malformed HTTP"; never refused or timed out). `shortErr` strips `url.Error`'s method and URL:

```go
package haapi

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// host is the only address the client ever calls (D4).
const host = "127.0.0.1"

// maxBody bounds how much of any answer is read (D6).
const maxBody = 64 << 10

// OutcomeKind classifies one exchange with HA (D8 row 7).
type OutcomeKind string

const (
	OutcomeOK           OutcomeKind = "ok"           // 2xx
	OutcomeBadRequest   OutcomeKind = "bad_request"  // 400: e.g. the service is not registered
	OutcomeUnauthorized OutcomeKind = "unauthorized" // 401: token invalid, revoked or not admin
	OutcomeBanned       OutcomeKind = "banned"       // 403: the caller's address is banned
	OutcomeStopping     OutcomeKind = "stopping"     // 503: HA is stopping
	OutcomeUnreachable  OutcomeKind = "unreachable"  // no HTTP answer: refused, timeout, not HTTP
	OutcomeOther        OutcomeKind = "other"        // any other answer
)

// Outcome is what one exchange came to. Detail is a short transport error
// (unreachable) or a note (other); it never holds request data.
type Outcome struct {
	Kind   OutcomeKind
	Status int
	Detail string
}

// OK reports a 2xx answer.
func (o Outcome) OK() bool { return o.Kind == OutcomeOK }

// String is a short human text for the outcome.
func (o Outcome) String() string {
	switch o.Kind {
	case OutcomeOK:
		return "ok"
	case OutcomeUnauthorized:
		return "rejected (401)"
	case OutcomeBanned:
		return "banned (403)"
	case OutcomeStopping:
		return "Home Assistant is stopping"
	case OutcomeUnreachable:
		return "Home Assistant API not reachable (" + o.Detail + ")"
	}
	if o.Detail != "" {
		return o.Detail
	}
	return "Home Assistant answered " + strconv.Itoa(o.Status)
}

func classify(status int) Outcome {
	o := Outcome{Status: status}
	switch {
	case status >= 200 && status < 300:
		o.Kind = OutcomeOK
	case status == http.StatusBadRequest:
		o.Kind = OutcomeBadRequest
	case status == http.StatusUnauthorized:
		o.Kind = OutcomeUnauthorized
	case status == http.StatusForbidden:
		o.Kind = OutcomeBanned
	case status == http.StatusServiceUnavailable:
		o.Kind = OutcomeStopping
	default:
		o.Kind = OutcomeOther
	}
	return o
}

// Options are the per-request timeouts; zero means the D6 default.
type Options struct {
	DiscoverTimeout time.Duration // per discovery attempt; default 5 s
	StateTimeout    time.Duration // GET /api/config; default 5 s
	CallTimeout     time.Duration // POST /api/services/...; default 30 s
}

func orDefault(d, def time.Duration) time.Duration {
	if d <= 0 {
		return def
	}
	return d
}

// effective is the timeouts in use: the D6 defaults (5 s per discovery
// attempt, 5 s for State, 30 s for a service call) for every zero field, so
// a hung HA delays a fallback restart by at most 45 s.
func (o Options) effective() (discover, state, call time.Duration) {
	return orDefault(o.DiscoverTimeout, 5*time.Second),
		orDefault(o.StateTimeout, 5*time.Second),
		orDefault(o.CallTimeout, 30*time.Second)
}

// Client talks to HA on 127.0.0.1:port. It never uses a proxy, never follows
// a redirect and sends the token only after discovery found HA (D6).
type Client struct {
	port     int
	token    string
	opts     Options
	hc       *http.Client
	scheme   string   // "" until Discover succeeds
	attempts []string // the schemes discovery tried, in order (tests)
}

// NewClient returns a client for HA's API on 127.0.0.1:port.
func NewClient(port int, token string, opts Options) *Client {
	tr := &http.Transport{
		Proxy: nil, // D6: a proxy from the environment would carry the token off the box
		// HA's certificate names a domain, never 127.0.0.1, and the
		// connection never leaves the host (D6).
		TLSClientConfig:   &tls.Config{InsecureSkipVerify: true}, //nolint:gosec
		DisableKeepAlives: true,
	}
	return &Client{
		port:  port,
		token: token,
		opts:  opts,
		hc: &http.Client{
			Transport:     tr,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}
}

func (c *Client) url(scheme, path string) string {
	return scheme + "://" + net.JoinHostPort(host, strconv.Itoa(c.port)) + path
}

// Discover finds the scheme with an unauthenticated GET /manifest.json: plain
// HTTP first, https only when the plain attempt was accepted but not answered
// in HTTP (D6). The first 200 fixes the scheme for this client. A 403 is a
// ban (OutcomeBanned); any other non-200 is OutcomeOther.
func (c *Client) Discover(ctx context.Context) Outcome {
	if c.scheme != "" {
		return Outcome{Kind: OutcomeOK, Status: http.StatusOK}
	}
	o, err := c.probe(ctx, "http")
	if err != nil && notHTTP(err) {
		o, _ = c.probe(ctx, "https")
	}
	return o
}

func (c *Client) probe(ctx context.Context, scheme string) (Outcome, error) {
	c.attempts = append(c.attempts, scheme)
	discover, _, _ := c.opts.effective()
	ctx, cancel := context.WithTimeout(ctx, discover)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.url(scheme, "/manifest.json"), nil)
	if err != nil {
		return Outcome{Kind: OutcomeUnreachable, Detail: "bad request"}, err
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return Outcome{Kind: OutcomeUnreachable, Detail: shortErr(err)}, err
	}
	io.Copy(io.Discard, io.LimitReader(resp.Body, maxBody))
	resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusForbidden:
		// HA's ban middleware answers 403 to every request from a banned
		// address, before auth, so discovery sees the ban too (D9).
		return Outcome{Kind: OutcomeBanned, Status: http.StatusForbidden}, nil
	default:
		// Unauthenticated: a 401 here is not a token rejection (G4).
		return Outcome{Kind: OutcomeOther, Status: resp.StatusCode}, nil
	}
	c.scheme = scheme
	return Outcome{Kind: OutcomeOK, Status: resp.StatusCode}, nil
}

// notHTTP reports a connection that was accepted but did not answer in HTTP,
// which is what a TLS listener does to a plain request (D6). Refused and
// timed-out connections are not.
func notHTTP(err error) bool {
	var ne net.Error
	if errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &ne) && ne.Timeout()) {
		return false
	}
	return errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.Is(err, syscall.ECONNRESET) || strings.Contains(err.Error(), "malformed HTTP")
}

// shortErr is the Go error without the method and URL of url.Error.
func shortErr(err error) string {
	var ue *url.Error
	if errors.As(err, &ue) {
		err = ue.Err
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "timed out"
	}
	return err.Error()
}

// do sends one authenticated request after discovery and classifies it.
func (c *Client) do(ctx context.Context, timeout time.Duration, method, path string, body []byte) ([]byte, Outcome) {
	if o := c.Discover(ctx); !o.OK() {
		return nil, o
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var rd io.Reader
	if method == http.MethodPost {
		rd = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.url(c.scheme, path), rd)
	if err != nil {
		return nil, Outcome{Kind: OutcomeUnreachable, Detail: "bad request"}
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	if method == http.MethodPost {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return nil, Outcome{Kind: OutcomeUnreachable, Detail: shortErr(err)}
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	return b, classify(resp.StatusCode)
}

// State is GET /api/config's "state": RUNNING once integration setup is done
// (D8c).
func (c *Client) State(ctx context.Context) (string, Outcome) {
	_, timeout, _ := c.opts.effective()
	b, o := c.do(ctx, timeout, http.MethodGet, "/api/config", nil)
	if !o.OK() {
		return "", o
	}
	var doc struct {
		State string `json:"state"`
	}
	if json.Unmarshal(b, &doc) != nil || doc.State == "" {
		return "", Outcome{Kind: OutcomeOther, Status: o.Status, Detail: "Home Assistant's /api/config has no state"}
	}
	return doc.State, o
}

// CallService is POST /api/services/<domain>/<service> with data as JSON
// (an empty body when data is nil).
func (c *Client) CallService(ctx context.Context, domain, service string, data any) Outcome {
	var body []byte
	if data != nil {
		b, err := json.Marshal(data)
		if err != nil {
			return Outcome{Kind: OutcomeOther, Detail: fmt.Sprintf("encoding the %s.%s data failed", domain, service)}
		}
		body = b
	}
	path := "/api/services/" + url.PathEscape(domain) + "/" + url.PathEscape(service)
	_, _, timeout := c.opts.effective()
	_, o := c.do(ctx, timeout, http.MethodPost, path, body)
	return o
}
```

- [ ] **Step 4: Run them and see them pass.**

Run: `gofmt -w internal/haapi && go vet ./internal/haapi/ && go test ./internal/haapi/ -v -run 'TestClient|TestDiscover|TestDefaultTimeouts'`
Expected: every test `PASS`, the package in about 1.3 s.

- [ ] **Step 5: Commit.**

```bash
git add internal/haapi/client.go internal/haapi/client_test.go
git commit -m "feat(haapi): loopback HA client: unauthenticated discovery, no proxy, no redirects (W-15 D3, D4, D6, D2c, T2)"
```

---

### Task 4: the D8 decision, pure (D8 rows 1–7, D8c; T3)

**Files:**
- Create: `cmd/launcher/reloaddecision.go`, `cmd/launcher/reloaddecision_test.go`

**Interfaces:**
- Consumes: `parsePluginVersion`, `comparePluginVersion` (`cmd/launcher/hassingress.go`); `haapi.ErrNotSet`, `haapi.MarkerInfo`, `haapi.MarkBanned`, `haapi.Outcome*` (Tasks 2, 3).
- Produces: `haReconcile{Action reconcile.Action; Err error}`; `reloadFloor = "1.4.0"`; `markerDate` and `markerWhen(time.Time) string`; `reloadInputs{Force; HA haReconcile; TokenErr error; Marker haapi.MarkerInfo; Marked bool; Manifest func() string}`; `reloadDecision(reloadInputs) (reload bool, reason string)` (rows 1–5 in order; `Manifest` is called only when rows 1–4 pass); `readyReason(state string, o haapi.Outcome) (bool, string)` (row 6); `outcomeReason(haapi.Outcome) string` (row 7). Task 5 wires them; Task 6 uses `markerWhen` and `markerDate`.

- [ ] **Step 1: Write the failing tests.** Create `cmd/launcher/reloaddecision_test.go`:

```go
package main

import (
	"errors"
	"testing"
	"time"

	"github.com/giaever-online-iot/home-assistant/internal/haapi"
	"github.com/giaever-online-iot/home-assistant/internal/reconcile"
)

// T3, M5, M7, M17, M22: D8 rows 1–5, in order, with their reasons.
func TestReloadDecision(t *testing.T) {
	at := time.Date(2026, 12, 15, 10, 30, 0, 0, time.Local)
	ok := reloadInputs{HA: haReconcile{Action: reconcile.ActionNone}, Manifest: func() string { return "1.4.0" }}
	with := func(f func(*reloadInputs)) reloadInputs { in := ok; f(&in); return in }
	cases := []struct {
		name   string
		in     reloadInputs
		reload bool
		reason string
	}{
		{"all rows hold", ok, true, ""},
		{"force", with(func(in *reloadInputs) { in.Force = true }), false, ""},
		{"HA created", with(func(in *reloadInputs) { in.HA.Action = reconcile.ActionCreated }), false, "it was just started; a reload could race its own setup"},
		{"HA recreated", with(func(in *reloadInputs) { in.HA.Action = reconcile.ActionRecreated }), false, "it was just started; a reload could race its own setup"},
		{"HA started", with(func(in *reloadInputs) { in.HA.Action = reconcile.ActionStarted }), false, "it was just started; a reload could race its own setup"},
		{"HA reconcile errored", with(func(in *reloadInputs) { in.HA.Err = errors.New("boom") }), false, "it was just started; a reload could race its own setup"},
		{"no token", with(func(in *reloadInputs) { in.TokenErr = haapi.ErrNotSet }), false, `no HA API token: see "Panel changes without a restart" in the README`},
		{"rejected marker", with(func(in *reloadInputs) {
			in.Marked, in.Marker = true, haapi.MarkerInfo{Kind: haapi.MarkRejected, Status: 401, At: at}
		}), false, "the HA API token was rejected on 2026-12-15 10:30; store a new one with: sudo home-assistant.api-token set"},
		{"banned marker", with(func(in *reloadInputs) {
			in.Marked, in.Marker = true, haapi.MarkerInfo{Kind: haapi.MarkBanned, Status: 403, At: at}
		}), false, "HA banned this address on 2026-12-15 10:30: remove it from /config/ip_bans.yaml, restart HA, then run: sudo home-assistant.api-token check"},
		{"1.3.2", with(func(in *reloadInputs) { in.Manifest = func() string { return "1.3.2" } }), false, "hass_ingress 1.3.2 has no verified reload; 1.4.0 or later does"},
		{"1.5.0b1", with(func(in *reloadInputs) { in.Manifest = func() string { return "1.5.0b1" } }), true, ""},
		{"unreadable", with(func(in *reloadInputs) { in.Manifest = func() string { return "" } }), false, "hass_ingress version unknown has no verified reload; 1.4.0 or later does"},
		{"garbage", with(func(in *reloadInputs) { in.Manifest = func() string { return "x.y" } }), false, "hass_ingress version unknown has no verified reload; 1.4.0 or later does"},
	}
	for _, tc := range cases {
		reload, reason := reloadDecision(tc.in)
		if reload != tc.reload || reason != tc.reason {
			t.Errorf("%s: (%v, %q), want (%v, %q)", tc.name, reload, reason, tc.reload, tc.reason)
		}
	}
	// Rows 1–4 decide without reading the manifest (a docker exec).
	read := false
	reloadDecision(reloadInputs{Force: true, Manifest: func() string { read = true; return "1.4.0" }})
	if read {
		t.Error("--force read the hass_ingress manifest")
	}
}

// T3, M18: D8 row 6 — only RUNNING is ready; a failed request gives its
// row-7 reason.
func TestReadyReason(t *testing.T) {
	okOutcome := haapi.Outcome{Kind: haapi.OutcomeOK, Status: 200}
	cases := []struct {
		state  string
		o      haapi.Outcome
		ok     bool
		reason string
	}{
		{"RUNNING", okOutcome, true, ""},
		{"STARTING", okOutcome, false, "Home Assistant is STARTING, not RUNNING"},
		{"STOPPING", okOutcome, false, "Home Assistant is STOPPING, not RUNNING"},
		{"NOT_RUNNING", okOutcome, false, "Home Assistant is NOT_RUNNING, not RUNNING"},
		{"", haapi.Outcome{Kind: haapi.OutcomeUnauthorized, Status: 401}, false, "the HA API token was rejected (401); store a new one with: sudo home-assistant.api-token set"},
	}
	for _, tc := range cases {
		ok, reason := readyReason(tc.state, tc.o)
		if ok != tc.ok || reason != tc.reason {
			t.Errorf("%s/%v: (%v, %q), want (%v, %q)", tc.state, tc.o.Kind, ok, reason, tc.ok, tc.reason)
		}
	}
}

// T4: D8 row 7's reasons by outcome.
func TestOutcomeReason(t *testing.T) {
	cases := map[haapi.Outcome]string{
		{Kind: haapi.OutcomeBadRequest, Status: 400}:          "ingress.reload is not available yet (hass_ingress not loaded)",
		{Kind: haapi.OutcomeUnauthorized, Status: 401}:        "the HA API token was rejected (401); store a new one with: sudo home-assistant.api-token set",
		{Kind: haapi.OutcomeBanned, Status: 403}:              "HA has banned this address (403); remove it from /config/ip_bans.yaml and restart HA",
		{Kind: haapi.OutcomeStopping, Status: 503}:            "Home Assistant is stopping",
		{Kind: haapi.OutcomeUnreachable, Detail: "timed out"}: "Home Assistant API not reachable (timed out)",
		{Kind: haapi.OutcomeOther, Status: 500}:               "Home Assistant answered 500",
	}
	for o, want := range cases {
		if got := outcomeReason(o); got != want {
			t.Errorf("%+v: %q, want %q", o, got, want)
		}
	}
}
```

- [ ] **Step 2: Run them and see them fail.**

Run: `go test ./cmd/launcher/ -run 'TestReloadDecision|TestReadyReason|TestOutcomeReason'`
Expected: FAIL:

```
FAIL	github.com/giaever-online-iot/home-assistant/cmd/launcher [build failed]
FAIL
# github.com/giaever-online-iot/home-assistant/cmd/launcher [github.com/giaever-online-iot/home-assistant/cmd/launcher.test]
cmd/launcher/reloaddecision_test.go:15:8: undefined: reloadInputs
cmd/launcher/reloaddecision_test.go:15:25: undefined: haReconcile
cmd/launcher/reloaddecision_test.go:16:23: undefined: reloadInputs
cmd/launcher/reloaddecision_test.go:19:10: undefined: reloadInputs
cmd/launcher/reloaddecision_test.go:24:27: undefined: reloadInputs
cmd/launcher/reloaddecision_test.go:25:32: undefined: reloadInputs
cmd/launcher/reloaddecision_test.go:26:34: undefined: reloadInputs
cmd/launcher/reloaddecision_test.go:27:32: undefined: reloadInputs
cmd/launcher/reloaddecision_test.go:28:42: undefined: reloadInputs
```

- [ ] **Step 3: Implement.** Create `cmd/launcher/reloaddecision.go`. The reasons are the D8 table's, verbatim, without the `…; restarting Home Assistant (` frame, which Task 5 adds:

```go
package main

import (
	"errors"
	"strings"
	"time"

	"github.com/giaever-online-iot/home-assistant/internal/haapi"
	"github.com/giaever-online-iot/home-assistant/internal/reconcile"
)

// haReconcile is HA's own result from this reconcile, for D8 row 2.
// `ingress sync` passes the zero value with Action none.
type haReconcile struct {
	Action reconcile.Action
	Err    error
}

// reloadFloor is the oldest hass_ingress whose reload_config was read (D8
// row 5). It is not the pin: raise it only after re-reading reload_config.
const reloadFloor = "1.4.0"

const markerDate = "2006-01-02 15:04"

func markerWhen(at time.Time) string {
	if at.IsZero() {
		return "an unknown date"
	}
	return at.Local().Format(markerDate)
}

// reloadInputs are D8 rows 1–5's facts. Manifest is read lazily, only when
// rows 1–4 pass.
type reloadInputs struct {
	Force    bool
	HA       haReconcile
	TokenErr error // nil: a token is stored; haapi.ErrNotSet: none
	Marker   haapi.MarkerInfo
	Marked   bool
	Manifest func() string // hass_ingress's manifest version, "" if unreadable
}

// reloadDecision is D8 rows 1–5, in order. reason is the restart's reason
// ("" for --force, which restarts without one).
func reloadDecision(in reloadInputs) (reload bool, reason string) {
	switch {
	case in.Force:
		return false, ""
	case in.HA.Err != nil || in.HA.Action != reconcile.ActionNone:
		return false, "it was just started; a reload could race its own setup"
	case errors.Is(in.TokenErr, haapi.ErrNotSet):
		return false, `no HA API token: see "Panel changes without a restart" in the README`
	case in.TokenErr != nil:
		return false, "the HA API token could not be read: " + in.TokenErr.Error()
	case in.Marked && in.Marker.Kind == haapi.MarkBanned:
		return false, "HA banned this address on " + markerWhen(in.Marker.At) + ": remove it from /config/ip_bans.yaml, restart HA, then run: sudo home-assistant.api-token check"
	case in.Marked:
		return false, "the HA API token was rejected on " + markerWhen(in.Marker.At) + "; store a new one with: sudo home-assistant.api-token set"
	}
	raw := strings.TrimSpace(in.Manifest())
	v, ok := parsePluginVersion(raw)
	floor, _ := parsePluginVersion(reloadFloor)
	if !ok {
		return false, "hass_ingress version unknown has no verified reload; " + reloadFloor + " or later does"
	}
	if comparePluginVersion(v, floor) < 0 {
		return false, "hass_ingress " + raw + " has no verified reload; " + reloadFloor + " or later does"
	}
	return true, ""
}

// readyReason is D8 row 6: the readiness request must succeed with RUNNING.
func readyReason(state string, o haapi.Outcome) (ok bool, reason string) {
	if !o.OK() {
		return false, outcomeReason(o)
	}
	if state != "RUNNING" {
		return false, "Home Assistant is " + state + ", not RUNNING"
	}
	return true, ""
}

// outcomeReason is D8 row 7's reason for a failed request.
func outcomeReason(o haapi.Outcome) string {
	switch o.Kind {
	case haapi.OutcomeBadRequest:
		return "ingress.reload is not available yet (hass_ingress not loaded)"
	case haapi.OutcomeUnauthorized:
		return "the HA API token was rejected (401); store a new one with: sudo home-assistant.api-token set"
	case haapi.OutcomeBanned:
		return "HA has banned this address (403); remove it from /config/ip_bans.yaml and restart HA"
	}
	return o.String()
}
```

- [ ] **Step 4: Run them and see them pass.**

Run: `gofmt -w cmd/launcher && go test ./cmd/launcher/ -run 'TestReloadDecision|TestReadyReason|TestOutcomeReason' -v`
Expected: three `PASS`.

- [ ] **Step 5: Commit.**

```bash
git add cmd/launcher/reloaddecision.go cmd/launcher/reloaddecision_test.go
git commit -m "feat(ingress): the D8 reload-or-restart decision, pure (W-15 D8, D8c, T3)"
```

---

### Task 5: `applyIngress` reloads or restarts (D8, D8-result, D8a, D9, D10, D2c; T4)

**Files:**
- Create: `cmd/launcher/reload.go`, `cmd/launcher/reload_test.go`
- Modify: `cmd/launcher/ingress.go` (`runIngress`, `applyIngress`), `cmd/launcher/main.go` (`reconcileSet`'s one call), `cmd/launcher/ingressmode_test.go` (one call site)

**Interfaces:**
- Consumes: Task 1's `cfg.HAPort()`; Task 2's `LoadToken`, `Marker`, `Mark`, `SaveToken`; Task 3's `NewClient`, `Options`; Task 4's decision functions; `hassIngressManifestPath`; the test helpers `syncFake`, `withManifest`, `manifestJSON`, `zwaveCfg`, `includeYAMLLine`, `unchangedMsg`, `keyRestart`, `keyWriteIngress`, `keyCatIngres`, `keyRunning`, `keyExistsHA`, `keyHashHA`, `mustParse`, `modelBNodeRED` (existing test files).
- Produces: `ingressResult` with `ingressNone`, `ingressReloaded`, `ingressRestarted`; `applyIngress(cli *docker.Client, cfg config.Config, force bool, ha haReconcile, w io.Writer) (ingressResult, error)`; `haReconcileOf([]reconcile.Result) haReconcile`; `haClient` interface (`State`, `CallService`); `var newHAClient func(port int, token string) haClient` (tests swap it); `haAPIDir() string` (`$SNAP_COMMON/ha-api`, "" outside a snap); `markFor(dir string, o haapi.Outcome, now time.Time) error`; `reloadOrRestart(...)`. The test helpers `fakeHAClient`, `useFakeHA`, `haOK`, `haNone`, `w15Token` are reused by Task 6; `noTokenInDocker(t, name, *fakeRunner)` fails when any docker argument list or piped stdin carries the token.

- [ ] **Step 1: Write the failing tests.** Create `cmd/launcher/reload_test.go`. Every case stores the token under a temp `$SNAP_COMMON` (`useFakeHA`) and swaps `newHAClient`; `TestApplyIngressRealClient` and `TestApplyIngressBannedAtDiscovery` keep the production client and point `ha-api.port` at an `httptest` server on 127.0.0.1:

```go
package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/giaever-online-iot/home-assistant/internal/config"
	"github.com/giaever-online-iot/home-assistant/internal/docker"
	"github.com/giaever-online-iot/home-assistant/internal/dockerargs"
	"github.com/giaever-online-iot/home-assistant/internal/haapi"
	"github.com/giaever-online-iot/home-assistant/internal/ingress"
	"github.com/giaever-online-iot/home-assistant/internal/reconcile"
)

const w15Token = "eyJhbGciOiJIUzI1NiJ9.eyJpc3MiOiJ3MTUifQ.c2lnbmF0dXJlLXNlbnRpbmVs"

// fakeHAClient stands in for *haapi.Client in the wiring tests.
type fakeHAClient struct {
	state           string
	stateOut        haapi.Outcome
	callOut         haapi.Outcome
	states, calls   int
	port            int
	token           string
	domain, service string
}

func (f *fakeHAClient) State(context.Context) (string, haapi.Outcome) {
	f.states++
	return f.state, f.stateOut
}

func (f *fakeHAClient) CallService(_ context.Context, domain, service string, _ any) haapi.Outcome {
	f.calls++
	f.domain, f.service = domain, service
	return f.callOut
}

var haOK = haapi.Outcome{Kind: haapi.OutcomeOK, Status: 200}

// useFakeHA installs f as the client and stores a token under a temp
// $SNAP_COMMON; it returns the ha-api dir.
func useFakeHA(t *testing.T, f *fakeHAClient, storeToken bool) string {
	t.Helper()
	t.Setenv("SNAP_COMMON", t.TempDir())
	dir := haAPIDir()
	if storeToken {
		if err := haapi.SaveToken(dir, w15Token); err != nil {
			t.Fatal(err)
		}
	}
	old := newHAClient
	newHAClient = func(port int, token string) haClient {
		f.port, f.token = port, token
		return f
	}
	t.Cleanup(func() { newHAClient = old })
	return dir
}

// changedFake is a running HA with hass_ingress (manifest version) holding
// an older panel file, so applyIngress has a real change to apply.
func changedFake(version string) *fakeRunner {
	f := syncFake("old:\n  url: \"http://x\"", "default_config:\n"+includeYAMLLine)
	withManifest(f, manifestJSON(version))
	return f
}

var haNone = haReconcile{Action: reconcile.ActionNone}

// T4, M15: a reload does not restart, says so, and `ingress sync` does not
// claim "panels unchanged".
// noTokenInDocker fails when the token reached docker: an argument list or a
// file written into a container (D2c, M32, M33).
func noTokenInDocker(t *testing.T, name string, f *fakeRunner) {
	t.Helper()
	for _, c := range f.calls {
		if strings.Contains(c, w15Token) {
			t.Errorf("%s: a docker call carries the token: %q", name, c)
		}
	}
	for k, v := range f.stdin {
		if strings.Contains(v, w15Token) {
			t.Errorf("%s: the stdin of %q carries the token", name, k)
		}
	}
}

func TestApplyIngressReloads(t *testing.T) {
	ha := &fakeHAClient{state: "RUNNING", stateOut: haOK, callOut: haOK}
	useFakeHA(t, ha, true)
	f := changedFake("1.4.0")
	var stdout, stderr bytes.Buffer
	if err := runIngress(docker.NewWithRunner(f), zwaveCfg, []string{"sync"}, &stdout, &stderr); err != nil {
		t.Fatal(err)
	}
	if n := f.count(keyRestart); n != 0 {
		t.Errorf("restart called %d times, want 0", n)
	}
	noTokenInDocker(t, "reload", f)
	if ha.domain != "ingress" || ha.service != "reload" || ha.token != w15Token || ha.port != 8123 {
		t.Errorf("client got %s.%s on port %d", ha.domain, ha.service, ha.port)
	}
	if want := "Reloaded 1 ingress panel(s) without restarting Home Assistant.\n"; !strings.HasSuffix(stderr.String(), want) {
		t.Errorf("stderr %q lacks %q", stderr.String(), want)
	}
	if stdout.Len() != 0 {
		t.Errorf("stdout %q, want nothing (no panels-unchanged line after a reload)", stdout.String())
	}
	res, err := applyIngress(docker.NewWithRunner(changedFake("1.4.0")), zwaveCfg, false, haNone, io.Discard)
	if err != nil || res != ingressReloaded {
		t.Errorf("applyIngress = %v, %v; want ingressReloaded", res, err)
	}
}

// T4: nothing changed → ingressNone, no client, and the unchanged line.
func TestApplyIngressNothingChanged(t *testing.T) {
	ha := &fakeHAClient{state: "RUNNING", stateOut: haOK, callOut: haOK}
	useFakeHA(t, ha, true)
	f := syncFake(ingress.Render(ingress.MergedEntries(zwaveCfg)), "default_config:\n"+includeYAMLLine)
	var stdout bytes.Buffer
	if err := runIngress(docker.NewWithRunner(f), zwaveCfg, []string{"sync"}, &stdout, io.Discard); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(stdout.String(), unchangedMsg) || ha.states+ha.calls != 0 {
		t.Errorf("stdout %q, %d request(s); want the unchanged line and none", stdout.String(), ha.states+ha.calls)
	}
}

// T4, M4, M6, M8, M9, M14, M17, M18, M21, M22: every failure row restarts
// exactly once with exactly one reason line, and writes the D9 marker on a
// 401 or 403, from State or from the call.
func TestApplyIngressFallsBackToRestart(t *testing.T) {
	stateFail := func(o haapi.Outcome) *fakeHAClient { return &fakeHAClient{stateOut: o, callOut: haOK} }
	callFail := func(o haapi.Outcome) *fakeHAClient {
		return &fakeHAClient{state: "RUNNING", stateOut: haOK, callOut: o}
	}
	cases := []struct {
		name          string
		ha            *fakeHAClient
		token         bool
		force         bool
		haRes         haReconcile
		version       string
		reason        string
		states, calls int
		marker        haapi.MarkerKind // "" = haNone
	}{
		{"--force", callFail(haOK), true, true, haNone, "1.4.0", "restarting Home Assistant…", 0, 0, ""},
		{"HA created", callFail(haOK), true, false, haReconcile{Action: reconcile.ActionCreated}, "1.4.0", "(it was just started; a reload could race its own setup)", 0, 0, ""},
		{"HA reconcile error", callFail(haOK), true, false, haReconcile{Action: reconcile.ActionNone, Err: errors.New("x")}, "1.4.0", "(it was just started; a reload could race its own setup)", 0, 0, ""},
		{"no token", callFail(haOK), false, false, haNone, "1.4.0", "(no HA API token: ", 0, 0, ""},
		{"hass_ingress 1.3.2", callFail(haOK), true, false, haNone, "1.3.2", "(hass_ingress 1.3.2 has no verified reload; 1.4.0 or later does)", 0, 0, ""},
		{"STARTING", &fakeHAClient{state: "STARTING", stateOut: haOK, callOut: haOK}, true, false, haNone, "1.4.0", "(Home Assistant is STARTING, not RUNNING)", 1, 0, ""},
		{"State 401", stateFail(haapi.Outcome{Kind: haapi.OutcomeUnauthorized, Status: 401}), true, false, haNone, "1.4.0", "(the HA API token was rejected (401); ", 1, 0, haapi.MarkRejected},
		{"State 403", stateFail(haapi.Outcome{Kind: haapi.OutcomeBanned, Status: 403}), true, false, haNone, "1.4.0", "(HA has banned this address (403); remove it from /config/ip_bans.yaml", 1, 0, haapi.MarkBanned},
		{"State unreachable", stateFail(haapi.Outcome{Kind: haapi.OutcomeUnreachable, Detail: "timed out"}), true, false, haNone, "1.4.0", "(Home Assistant API not reachable (timed out))", 1, 0, ""},
		{"400", callFail(haapi.Outcome{Kind: haapi.OutcomeBadRequest, Status: 400}), true, false, haNone, "1.4.0", "(ingress.reload is not available yet (hass_ingress not loaded))", 1, 1, ""},
		{"401", callFail(haapi.Outcome{Kind: haapi.OutcomeUnauthorized, Status: 401}), true, false, haNone, "1.4.0", "(the HA API token was rejected (401); ", 1, 1, haapi.MarkRejected},
		{"403", callFail(haapi.Outcome{Kind: haapi.OutcomeBanned, Status: 403}), true, false, haNone, "1.4.0", "(HA has banned this address (403); ", 1, 1, haapi.MarkBanned},
		{"503", callFail(haapi.Outcome{Kind: haapi.OutcomeStopping, Status: 503}), true, false, haNone, "1.4.0", "(Home Assistant is stopping)", 1, 1, ""},
		{"timeout", callFail(haapi.Outcome{Kind: haapi.OutcomeUnreachable, Detail: "timed out"}), true, false, haNone, "1.4.0", "(Home Assistant API not reachable (timed out))", 1, 1, ""},
		{"500", callFail(haapi.Outcome{Kind: haapi.OutcomeOther, Status: 500}), true, false, haNone, "1.4.0", "(Home Assistant answered 500)", 1, 1, ""},
	}
	for _, tc := range cases {
		dir := useFakeHA(t, tc.ha, tc.token)
		f := changedFake(tc.version)
		var buf bytes.Buffer
		res, err := applyIngress(docker.NewWithRunner(f), zwaveCfg, tc.force, tc.haRes, &buf)
		if err != nil || res != ingressRestarted {
			t.Errorf("%s: applyIngress = %v, %v; want ingressRestarted", tc.name, res, err)
		}
		if n := f.count(keyRestart); n != 1 {
			t.Errorf("%s: restart called %d times, want 1", tc.name, n)
		}
		if lines := strings.Count(buf.String(), "\n"); lines != 1 || !strings.Contains(buf.String(), tc.reason) {
			t.Errorf("%s: output %q, want one line with %q", tc.name, buf.String(), tc.reason)
		}
		if tc.ha.states != tc.states || tc.ha.calls != tc.calls {
			t.Errorf("%s: %d State and %d CallService, want %d and %d", tc.name, tc.ha.states, tc.ha.calls, tc.states, tc.calls)
		}
		m, marked := haapi.Marker(dir)
		if (tc.marker == "") == marked || (marked && m.Kind != tc.marker) {
			t.Errorf("%s: marker %+v (present %v), want %q", tc.name, m, marked, tc.marker)
		}
		if strings.Contains(buf.String(), w15Token) {
			t.Errorf("%s: the output carries the token", tc.name)
		}
		noTokenInDocker(t, tc.name, f)
	}
}

// T4, M4, M5, M21: after a 401 or 403 (on State or on the call) the next
// panel change sends no request at all and restarts with the marker's line.
func TestApplyIngressMarkerStopsRequests(t *testing.T) {
	for _, tc := range []struct {
		name string
		ha   *fakeHAClient
		next string
	}{
		{"call 401", &fakeHAClient{state: "RUNNING", stateOut: haOK, callOut: haapi.Outcome{Kind: haapi.OutcomeUnauthorized, Status: 401}}, "(the HA API token was rejected on "},
		{"call 403", &fakeHAClient{state: "RUNNING", stateOut: haOK, callOut: haapi.Outcome{Kind: haapi.OutcomeBanned, Status: 403}}, "(HA banned this address on "},
		{"State 401", &fakeHAClient{stateOut: haapi.Outcome{Kind: haapi.OutcomeUnauthorized, Status: 401}}, "(the HA API token was rejected on "},
		{"State 403", &fakeHAClient{stateOut: haapi.Outcome{Kind: haapi.OutcomeBanned, Status: 403}}, "(HA banned this address on "},
	} {
		useFakeHA(t, tc.ha, true)
		if _, err := applyIngress(docker.NewWithRunner(changedFake("1.4.0")), zwaveCfg, false, haNone, io.Discard); err != nil {
			t.Fatal(err)
		}
		before := tc.ha.states + tc.ha.calls
		var buf bytes.Buffer
		f := changedFake("1.4.0")
		if _, err := applyIngress(docker.NewWithRunner(f), zwaveCfg, false, haNone, &buf); err != nil {
			t.Fatal(err)
		}
		if n := tc.ha.states + tc.ha.calls - before; n != 0 {
			t.Errorf("%s: the second change sent %d request(s), want 0", tc.name, n)
		}
		if !strings.Contains(buf.String(), tc.next) || f.count(keyRestart) != 1 {
			t.Errorf("%s: second change %q (restarts %d), want one restart with %q", tc.name, buf.String(), f.count(keyRestart), tc.next)
		}
	}
}

// T4 (D8a): the include-only change goes through reloadOrRestart too.
func TestApplyIngressIncludeOnlyReloads(t *testing.T) {
	ha := &fakeHAClient{state: "RUNNING", stateOut: haOK, callOut: haOK}
	useFakeHA(t, ha, true)
	f := syncFake(ingress.Render(ingress.MergedEntries(zwaveCfg)), "default_config:")
	withManifest(f, manifestJSON("1.4.0"))
	var buf bytes.Buffer
	res, err := applyIngress(docker.NewWithRunner(f), zwaveCfg, false, haNone, &buf)
	if err != nil || res != ingressReloaded || ha.calls != 1 || f.count(keyRestart) != 0 {
		t.Errorf("include-only: %v, %v, %d call(s), %d restart(s); want a reload; output %q", res, err, ha.calls, f.count(keyRestart), buf.String())
	}
	noTokenInDocker(t, "include-only", f)
}

// T4, M23: reconcileSet hands HA's own action to applyIngress, so a
// just-created HA restarts without any request (D8 row 2).
func TestReconcileSetCreatedHAIsNotReloaded(t *testing.T) {
	ha := &fakeHAClient{state: "RUNNING", stateOut: haOK, callOut: haOK}
	useFakeHA(t, ha, true)
	f := syncFake("", "default_config:\n"+includeYAMLLine)
	withManifest(f, manifestJSON("1.4.0"))
	f.errs[keyCatIngres] = errors.New("exit status 1")
	if _, err := reconcileSet(docker.NewWithRunner(f), mustParse(t, modelBNodeRED), false); err != nil {
		t.Fatal(err)
	}
	if n := f.count(keyRestart); n != 1 || ha.states+ha.calls != 0 {
		t.Errorf("restarts %d, requests %d; want one restart and no request", n, ha.states+ha.calls)
	}
}

// T4: preSwapIngress never calls the client, even with a change and a token.
func TestPreSwapIngressNeverReloads(t *testing.T) {
	ha := &fakeHAClient{state: "RUNNING", stateOut: haOK, callOut: haOK}
	useFakeHA(t, ha, true)
	preSwapIngress(docker.NewWithRunner(changedFake("1.4.0")), zwaveCfg, io.Discard)
	if ha.states+ha.calls != 0 {
		t.Errorf("preSwapIngress sent %d request(s), want 0", ha.states+ha.calls)
	}
}

// T4: the production client, end to end against a fake HA on 127.0.0.1 at
// ha-api.port (model A).
func TestApplyIngressRealClient(t *testing.T) {
	t.Setenv("SNAP_COMMON", t.TempDir())
	if err := haapi.SaveToken(haAPIDir(), w15Token); err != nil {
		t.Fatal(err)
	}
	var reloads int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/manifest.json":
		case r.Header.Get("Authorization") != "Bearer "+w15Token:
			w.WriteHeader(http.StatusUnauthorized)
		case r.URL.Path == "/api/config":
			fmt.Fprint(w, `{"state":"RUNNING"}`)
		case r.Method == http.MethodPost && r.URL.Path == "/api/services/ingress/reload":
			reloads++
			fmt.Fprint(w, "[]")
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	u, _ := url.Parse(srv.URL)
	port, _ := strconv.Atoi(u.Port())
	cfg := zwaveCfg
	cfg.HAAPIPort = strconv.Itoa(port)
	f := changedFake("1.4.0")
	res, err := applyIngress(docker.NewWithRunner(f), cfg, false, haNone, io.Discard)
	if err != nil || res != ingressReloaded || reloads != 1 || f.count(keyRestart) != 0 {
		t.Errorf("res %v, err %v, reloads %d, restarts %d; want one reload and no restart", res, err, reloads, f.count(keyRestart))
	}
	noTokenInDocker(t, "real client", f)
}

// T4, M31 (D9, ban.py:84-88): a banned address gets 403 even on the
// unauthenticated /manifest.json. The production client reports the ban,
// the change restarts with the ban line, the banned marker is written, and
// the next change sends nothing.
func TestApplyIngressBannedAtDiscovery(t *testing.T) {
	t.Setenv("SNAP_COMMON", t.TempDir())
	if err := haapi.SaveToken(haAPIDir(), w15Token); err != nil {
		t.Fatal(err)
	}
	var hits int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		w.WriteHeader(http.StatusForbidden)
	}))
	defer srv.Close()
	u, _ := url.Parse(srv.URL)
	cfg := zwaveCfg
	cfg.HAAPIPort = u.Port()
	var buf bytes.Buffer
	f := changedFake("1.4.0")
	res, err := applyIngress(docker.NewWithRunner(f), cfg, false, haNone, &buf)
	want := "Wrote 1 ingress panel(s); restarting Home Assistant (HA has banned this address (403); remove it from /config/ip_bans.yaml and restart HA)\n"
	if err != nil || res != ingressRestarted || f.count(keyRestart) != 1 || buf.String() != want {
		t.Errorf("banned: %v, %v, %d restart(s), output %q; want one restart with %q", res, err, f.count(keyRestart), buf.String(), want)
	}
	if m, ok := haapi.Marker(haAPIDir()); !ok || m.Kind != haapi.MarkBanned {
		t.Errorf("marker %+v (present %v), want banned", m, ok)
	}
	before := hits
	buf.Reset()
	if _, err := applyIngress(docker.NewWithRunner(changedFake("1.4.0")), cfg, false, haNone, &buf); err != nil {
		t.Fatal(err)
	}
	if hits != before || !strings.Contains(buf.String(), "(HA banned this address on ") {
		t.Errorf("second change: %d request(s), output %q; want none and the marker line", hits-before, buf.String())
	}
}

// G11, M36: a reconcile without a result for HA counts as an HA error, so
// the change restarts (D8 row 2) and never reloads.
func TestHAReconcileOfMissingHA(t *testing.T) {
	for name, results := range map[string][]reconcile.Result{
		"none":       nil,
		"addon only": {{Name: "zwave-js-ui", Action: reconcile.ActionNone}},
	} {
		got := haReconcileOf(results)
		if got.Err == nil {
			t.Errorf("%s: haReconcileOf = %+v, want an error", name, got)
		}
		if ok, reason := reloadDecision(reloadInputs{HA: got}); ok || reason != "it was just started; a reload could race its own setup" {
			t.Errorf("%s: decision %v %q, want a restart", name, ok, reason)
		}
	}
	if got := haReconcileOf([]reconcile.Result{{Name: dockerargs.ContainerName, Action: reconcile.ActionNone}}); got.Err != nil || got.Action != reconcile.ActionNone {
		t.Errorf("with HA: %+v, want its own result", got)
	}
}

// D10, M28: for reconcile callers an ingress failure stays a warning; here
// HA never comes up, so applyIngress's preflight fails after the reconcile.
func TestReconcileSetIngressErrorIsWarning(t *testing.T) {
	useFakeHA(t, &fakeHAClient{state: "RUNNING", stateOut: haOK, callOut: haOK}, true)
	f := syncFake("", "default_config:\n"+includeYAMLLine)
	f.outputs[keyRunning] = "false"
	f.outputs[keyExistsHA] = "homeassistant"
	f.outputs[keyHashHA] = "stale"
	if _, err := reconcileSet(docker.NewWithRunner(f), mustParse(t, modelBNodeRED), false); err != nil {
		t.Errorf("reconcileSet = %v; an ingress failure must stay a warning", err)
	}
}

// Review Focus 5: removing the last panel writes `{}` and reloads like any
// other change ("Reloaded 0 ingress panel(s)"); a non-2xx answer would
// restart through the same D8 path.
func TestApplyIngressLastPanelRemovedReloads(t *testing.T) {
	ha := &fakeHAClient{state: "RUNNING", stateOut: haOK, callOut: haOK}
	useFakeHA(t, ha, true)
	f := changedFake("1.4.0")
	var buf bytes.Buffer
	res, err := applyIngress(docker.NewWithRunner(f), config.Config{}, false, haNone, &buf)
	if err != nil || res != ingressReloaded || ha.calls != 1 || f.count(keyRestart) != 0 {
		t.Errorf("last panel removed: %v, %v, %d call(s), %d restart(s); output %q", res, err, ha.calls, f.count(keyRestart), buf.String())
	}
	if !strings.Contains(f.stdin[keyWriteIngress], "{}") || buf.String() != "Reloaded 0 ingress panel(s) without restarting Home Assistant.\n" {
		t.Errorf("wrote %q, output %q", f.stdin[keyWriteIngress], buf.String())
	}
	noTokenInDocker(t, "last panel", f)
}
```

- [ ] **Step 2: Run them and see them fail.**

Run: `go test ./cmd/launcher/`
Expected: FAIL, nothing of the wiring exists:

```
FAIL	github.com/giaever-online-iot/home-assistant/cmd/launcher [build failed]
FAIL
# github.com/giaever-online-iot/home-assistant/cmd/launcher [github.com/giaever-online-iot/home-assistant/cmd/launcher.test]
cmd/launcher/reload_test.go:55:9: undefined: haAPIDir
cmd/launcher/reload_test.go:61:9: undefined: newHAClient
cmd/launcher/reload_test.go:62:2: undefined: newHAClient
cmd/launcher/reload_test.go:62:45: undefined: haClient
cmd/launcher/reload_test.go:66:21: undefined: newHAClient
cmd/launcher/reload_test.go:119:96: too many arguments in call to applyIngress
	have (*docker.Client, config.Config, bool, haReconcile, io.Writer)
	want (*docker.Client, config.Config, bool, io.Writer)
cmd/launcher/reload_test.go:120:26: undefined: ingressReloaded
```

- [ ] **Step 3: Implement.** Create `cmd/launcher/reload.go`. The token and the marker are read once per change; the manifest only when rows 1–4 pass; a 401/403 from `State` or from the call writes the marker before the restart; the one line is `<prefix>; restarting Home Assistant (<reason>)`, or today's `<prefix>; restarting Home Assistant…` for `--force`:

```go
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/giaever-online-iot/home-assistant/internal/config"
	"github.com/giaever-online-iot/home-assistant/internal/docker"
	"github.com/giaever-online-iot/home-assistant/internal/dockerargs"
	"github.com/giaever-online-iot/home-assistant/internal/haapi"
	"github.com/giaever-online-iot/home-assistant/internal/reconcile"
)

// ingressResult is applyIngress's three-state result (W-15 D8-result).
type ingressResult int

const (
	ingressNone      ingressResult = iota // nothing to apply
	ingressReloaded                       // applied through ingress.reload
	ingressRestarted                      // applied by restarting HA
)

// haReconcileOf picks HA's result out of a Set's results. A missing one
// counts as an error, so the panel change restarts (D8c).
func haReconcileOf(results []reconcile.Result) haReconcile {
	for _, r := range results {
		if r.Name == dockerargs.ContainerName {
			return haReconcile{Action: r.Action, Err: r.Err}
		}
	}
	return haReconcile{Action: reconcile.ActionNone, Err: errors.New("no reconcile result for Home Assistant")}
}

// haClient is what reloadOrRestart needs of *haapi.Client.
type haClient interface {
	State(ctx context.Context) (string, haapi.Outcome)
	CallService(ctx context.Context, domain, service string, data any) haapi.Outcome
}

// newHAClient builds the client; tests replace it with a fake.
var newHAClient = func(port int, token string) haClient {
	return haapi.NewClient(port, token, haapi.Options{})
}

// haAPIDir is $SNAP_COMMON/ha-api (D2), or "" outside a snap, where no token
// can be stored.
func haAPIDir() string {
	common := os.Getenv("SNAP_COMMON")
	if common == "" {
		return ""
	}
	return filepath.Join(common, "ha-api")
}

// markFor writes the D9 marker for a 401 or a 403; other outcomes write none.
func markFor(dir string, o haapi.Outcome, now time.Time) error {
	switch o.Kind {
	case haapi.OutcomeUnauthorized:
		return haapi.Mark(dir, haapi.MarkRejected, o.Status, now)
	case haapi.OutcomeBanned:
		return haapi.Mark(dir, haapi.MarkBanned, o.Status, now)
	}
	return nil
}

// installedIngressVersion is hass_ingress's manifest version, "" when it
// cannot be read or parsed.
func installedIngressVersion(cli *docker.Client) string {
	raw, err := cli.ReadFile(dockerargs.ContainerName, hassIngressManifestPath)
	if err != nil {
		return ""
	}
	var m struct {
		Version string `json:"version"`
	}
	if json.Unmarshal([]byte(raw), &m) != nil {
		return ""
	}
	return m.Version
}

// reloadOrRestart applies a panel change (W-15 D8): ingress.reload when every
// row holds, else `docker restart` as today with one reason line. prefix
// names the change ("Wrote 2 ingress panel(s)"); n is the panel count.
func reloadOrRestart(cli *docker.Client, cfg config.Config, force bool, ha haReconcile, n int, prefix string, w io.Writer) (ingressResult, error) {
	restart := func(reason string) (ingressResult, error) {
		if reason == "" {
			fmt.Fprintf(w, "%s; restarting Home Assistant…\n", prefix)
		} else {
			fmt.Fprintf(w, "%s; restarting Home Assistant (%s)\n", prefix, reason)
		}
		return ingressRestarted, cli.Restart(dockerargs.ContainerName)
	}
	dir := haAPIDir()
	token, tokenErr := haapi.LoadToken(dir)
	marker, marked := haapi.Marker(dir)
	reload, reason := reloadDecision(reloadInputs{
		Force: force, HA: ha, TokenErr: tokenErr, Marker: marker, Marked: marked,
		Manifest: func() string { return installedIngressVersion(cli) },
	})
	if !reload {
		return restart(reason)
	}
	client := newHAClient(cfg.HAPort(), token)
	ctx := context.Background()
	state, o := client.State(ctx)
	if ok, reason := readyReason(state, o); !ok {
		return restart(withMark(reason, markFor(dir, o, time.Now())))
	}
	if o := client.CallService(ctx, "ingress", "reload", nil); !o.OK() {
		return restart(withMark(outcomeReason(o), markFor(dir, o, time.Now())))
	}
	fmt.Fprintf(w, "Reloaded %d ingress panel(s) without restarting Home Assistant.\n", n)
	return ingressReloaded, nil
}

// withMark keeps the restart to one line when the marker cannot be written.
func withMark(reason string, err error) string {
	if err == nil {
		return reason
	}
	return reason + "; the marker could not be written: " + err.Error()
}
```

Then apply to `cmd/launcher/ingress.go`, `cmd/launcher/main.go` and `cmd/launcher/ingressmode_test.go`:

```diff
diff --git a/cmd/launcher/ingress.go b/cmd/launcher/ingress.go
--- a/cmd/launcher/ingress.go
+++ b/cmd/launcher/ingress.go
@@ -9,6 +9,7 @@ import (
 	"github.com/giaever-online-iot/home-assistant/internal/docker"
 	"github.com/giaever-online-iot/home-assistant/internal/dockerargs"
 	"github.com/giaever-online-iot/home-assistant/internal/ingress"
+	"github.com/giaever-online-iot/home-assistant/internal/reconcile"
 )
 
 const (
@@ -43,8 +44,8 @@ func runIngress(cli *docker.Client, cfg config.Config, args []string, stdout, st
 			}
 			force = true
 		}
-		restarted, err := applyIngress(cli, cfg, force, stderr)
-		if err == nil && !restarted {
+		res, err := applyIngress(cli, cfg, force, haReconcile{Action: reconcile.ActionNone}, stderr)
+		if err == nil && res == ingressNone {
 			fmt.Fprintln(stdout, "ingress: panels unchanged; Home Assistant not restarted (use --force to restart anyway)")
 		}
 		return err
@@ -53,17 +54,18 @@ func runIngress(cli *docker.Client, cfg config.Config, args []string, stdout, st
 	}
 }
 
-// applyIngress lands the merged panel map in /config and restarts HA when
-// that is needed for it to take effect; restarted says whether it did. It
-// checks the hass_ingress install and mode first (W-12 D11, D12). force
-// (`ingress sync --force`) writes and restarts unconditionally; otherwise it
-// is change-driven (D6–D8), so a boot-time reconcile is a true no-op. Its
-// messages go to w. Callers treat auto-sync errors as warnings: panels are
-// cosmetic, containers are the substance.
-func applyIngress(cli *docker.Client, cfg config.Config, force bool, w io.Writer) (restarted bool, err error) {
+// applyIngress lands the merged panel map in /config and, when that is
+// needed for it to take effect, reloads or restarts HA (W-15 D8); the result
+// says which. It checks the hass_ingress install and mode first (W-12 D11,
+// D12). force (`ingress sync --force`) writes and restarts unconditionally;
+// otherwise it is change-driven (D6–D8), so a boot-time reconcile is a true
+// no-op. ha is HA's result from this reconcile (D8 row 2). Its messages go to
+// w. Callers treat auto-sync errors as warnings: panels are cosmetic,
+// containers are the substance.
+func applyIngress(cli *docker.Client, cfg config.Config, force bool, ha haReconcile, w io.Writer) (ingressResult, error) {
 	entries := ingress.MergedEntries(cfg)
 	if err := preflightContainer(cli, cfg); err != nil {
-		return false, err
+		return ingressNone, err
 	}
 	if len(entries) > 0 {
 		installed, err := cli.ExecCheck(dockerargs.ContainerName, "test", "-d", "/config/custom_components/ingress")
@@ -76,17 +78,16 @@ func applyIngress(cli *docker.Client, cfg config.Config, force bool, w io.Writer
 	}
 	restart, wrote, err := syncIngressFiles(cli, cfg, force, w)
 	if err != nil {
-		return false, err
+		return ingressNone, err
 	}
 	if !restart {
-		return false, nil
+		return ingressNone, nil
 	}
+	prefix := "Added the ingress include" // D8a: routed like a panel change
 	if wrote {
-		fmt.Fprintf(w, "Wrote %d ingress panel(s); restarting Home Assistant…\n", len(entries))
-	} else {
-		fmt.Fprintln(w, "Added the ingress include; restarting Home Assistant…")
+		prefix = fmt.Sprintf("Wrote %d ingress panel(s)", len(entries))
 	}
-	return true, cli.Restart(dockerargs.ContainerName)
+	return reloadOrRestart(cli, cfg, force, ha, len(entries), prefix, w)
 }
 
 // syncIngressFiles brings snap-ingress.yaml and configuration.yaml's include
diff --git a/cmd/launcher/ingressmode_test.go b/cmd/launcher/ingressmode_test.go
--- a/cmd/launcher/ingressmode_test.go
+++ b/cmd/launcher/ingressmode_test.go
@@ -10,6 +10,7 @@ import (
 	"github.com/giaever-online-iot/home-assistant/internal/config"
 	"github.com/giaever-online-iot/home-assistant/internal/docker"
 	"github.com/giaever-online-iot/home-assistant/internal/ingress"
+	"github.com/giaever-online-iot/home-assistant/internal/reconcile"
 )
 
 const (
@@ -125,7 +126,7 @@ func TestApplyIngressAutoSyncChecksMode(t *testing.T) {
 		f := haFake("2026.11.1", dirs...)
 		f.outputs[keyStorage] = storageUI
 		f.outputs["exec homeassistant cat "+ingressFilePath] = ingress.Render(ingress.MergedEntries(cfg))
-		if _, err := applyIngress(docker.NewWithRunner(f), cfg, false, io.Discard); err != nil {
+		if _, err := applyIngress(docker.NewWithRunner(f), cfg, false, haReconcile{Action: reconcile.ActionNone}, io.Discard); err != nil {
 			t.Errorf("%s: applyIngress: %v", tc.name, err)
 			continue
 		}
diff --git a/cmd/launcher/main.go b/cmd/launcher/main.go
--- a/cmd/launcher/main.go
+++ b/cmd/launcher/main.go
@@ -327,7 +327,7 @@ func reconcileSet(cli *docker.Client, cfg config.Config, force bool) ([]reconcil
 	warnUncoveredVolumes(cli, cfg, results, os.Stderr)
 	// Panels are cosmetic, containers are the substance: ingress problems
 	// must never fail (or flap) the reconcile.
-	if _, err := applyIngress(cli, cfg, false, os.Stderr); err != nil {
+	if _, err := applyIngress(cli, cfg, false, haReconcileOf(results), os.Stderr); err != nil {
 		fmt.Fprintln(os.Stderr, "warning: ingress sync:", err)
 	}
 	return results, nil
```

- [ ] **Step 4: Run them and see them pass.**

Run: `gofmt -w cmd/launcher && go vet ./... && go test ./cmd/launcher/ -v -run 'TestApplyIngress|TestReconcileSet|TestPreSwap|TestIngressSync|TestHAReconcileOf' && go test ./...`
Expected: every listed test `PASS` (the new ones and the unchanged `TestIngressSyncCompareFirst`, `TestReconcileSetWritesIngressBeforeSwap`, `TestReconcileSetCreateFallsBackToRestart`, `TestPreSwapIngressStoppedHA`), then `ok` for every package.

- [ ] **Step 5: Commit.**

```bash
git add cmd/launcher/reload.go cmd/launcher/reload_test.go cmd/launcher/ingress.go cmd/launcher/main.go cmd/launcher/ingressmode_test.go
git commit -m "feat(ingress): reload panels through ingress.reload when a token is stored, else restart as today (W-15 D8, D8a, D9, D10, T4)"
```

---

### Task 6: `home-assistant.api-token` (D2a, D9, D5 dispatch; T7)

**Files:**
- Create: `cmd/launcher/apitoken.go`, `cmd/launcher/apitoken_test.go`
- Modify: `cmd/launcher/main.go` (`run()` dispatch before `loadConfig`, the usage line), `go.mod` (`go mod tidy` makes `charmbracelet/x/term` direct)

**Interfaces:**
- Consumes: Task 2's store and marker; Task 5's `haClient`, `newHAClient`, `haAPIDir`, `markFor`, and the test helpers `fakeHAClient`, `haOK`, `w15Token`; Task 4's `markerWhen`, `markerDate`; `loadConfig` and `cfg.HAPort()`.
- Produces: `apiTokenUsage`, `apiTokenNeedsRoot = "api-token needs root: run it with sudo"`; `apiTokenEnv{dir, euid, stdin, stdinTTY, readHidden, stdout, stderr, port, client, now}`; `defaultAPITokenEnv() apiTokenEnv`; `runAPIToken(args []string, env apiTokenEnv) error`; `markerLine(haapi.MarkerInfo) string`. `run("api-token")` calls `runAPIToken(os.Args[2:], defaultAPITokenEnv())` before `loadConfig` and `requireDocker`.

- [ ] **Step 1: Write the failing tests.** Create `cmd/launcher/apitoken_test.go`. `status` is matched as a whole (no length, prefix, suffix or hash can hide in it); the dispatch test runs with a `snapctl` whose config does not parse:

```go
package main

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/giaever-online-iot/home-assistant/internal/haapi"
)

// tokenEnv is a root api-token run against a temp ha-api dir, with stdin
// and the HA client faked.
func tokenEnv(t *testing.T, stdin string, ha *fakeHAClient) (apiTokenEnv, *bytes.Buffer) {
	t.Helper()
	out := &bytes.Buffer{}
	return apiTokenEnv{
		dir:    filepath.Join(t.TempDir(), "ha-api"),
		euid:   0,
		stdin:  strings.NewReader(stdin),
		stdout: out,
		stderr: out,
		port:   func() (int, error) { return 8123, nil },
		client: func(int, string) haClient { return ha },
		now:    func() time.Time { return time.Date(2026, 12, 15, 10, 30, 0, 0, time.Local) },
	}, out
}

// T7: set from a pipe stores the token; unset then status gives "not set".
func TestAPITokenSetUnset(t *testing.T) {
	env, out := tokenEnv(t, w15Token+"\n", nil)
	if err := runAPIToken([]string{"set"}, env); err != nil {
		t.Fatal(err)
	}
	if got, err := haapi.LoadToken(env.dir); err != nil || got != w15Token {
		t.Errorf("stored %q, %v", got, err)
	}
	if err := runAPIToken([]string{"unset"}, env); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if err := runAPIToken([]string{"status"}, env); err != nil || out.String() != "not set\n" {
		t.Errorf("status after unset: %q, %v", out.String(), err)
	}
}

// T7: the hidden prompt is used when stdin is a terminal.
func TestAPITokenSetFromTerminal(t *testing.T) {
	env, _ := tokenEnv(t, "", nil)
	env.stdinTTY = true
	env.readHidden = func() ([]byte, error) { return []byte(w15Token), nil }
	if err := runAPIToken([]string{"set"}, env); err != nil {
		t.Fatal(err)
	}
	if got, _ := haapi.LoadToken(env.dir); got != w15Token {
		t.Errorf("stored %q", got)
	}
}

// T7, M13: status shows the date and the marker, and no 4-byte run of the
// token; a bad set and a token given as an argument are not echoed either.
func TestAPITokenStatusHidesToken(t *testing.T) {
	env, out := tokenEnv(t, w15Token, nil)
	if err := runAPIToken([]string{"set"}, env); err != nil {
		t.Fatal(err)
	}
	if err := haapi.Mark(env.dir, haapi.MarkRejected, 401, env.now()); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if err := runAPIToken([]string{"status"}, env); err != nil {
		t.Fatal(err)
	}
	s := out.String()
	// The whole output, so a length, prefix, suffix or hash cannot hide in it (D2a, M37).
	want := regexp.MustCompile(`^set \(stored \d{4}-\d{2}-\d{2} \d{2}:\d{2}\)\n` +
		`marker: rejected \(401\) on 2026-12-15 10:30: store a new token with: sudo home-assistant\.api-token set\n$`)
	if !want.MatchString(s) {
		t.Errorf("status = %q, want exactly the stored line and the marker line", s)
	}
	for i := 0; i+4 <= len(w15Token); i++ {
		if strings.Contains(s, w15Token[i:i+4]) {
			t.Fatalf("status %q contains %q from the token", s, w15Token[i:i+4])
		}
	}
	err := runAPIToken([]string{"set", w15Token}, env)
	if err == nil || strings.Contains(err.Error(), w15Token) {
		t.Errorf("set with an argument: err = %v; want a usage error without the argument", err)
	}
	env.stdin = strings.NewReader("not a token at all")
	err = runAPIToken([]string{"set"}, env)
	if err == nil || strings.Contains(err.Error(), "not a token") {
		t.Errorf("bad set: err = %v; want a format error that does not quote the input", err)
	}
}

// T7, M16: without root, every subcommand fails with the root message, and
// status never says "not set".
func TestAPITokenNeedsRoot(t *testing.T) {
	for _, sub := range []string{"set", "unset", "status", "check"} {
		env, out := tokenEnv(t, w15Token, &fakeHAClient{stateOut: haOK})
		env.euid = 1000
		err := runAPIToken([]string{sub}, env)
		if err == nil || err.Error() != apiTokenNeedsRoot || strings.Contains(out.String(), "not set") {
			t.Errorf("%s as uid 1000: err %v, output %q", sub, err, out.String())
		}
	}
	if os.Geteuid() == 0 {
		t.Skip("root enters a 0000 directory; the EACCES case needs a non-root run")
	}
	for _, sub := range []string{"set", "unset", "status", "check"} {
		env, out := tokenEnv(t, w15Token, &fakeHAClient{stateOut: haOK})
		if err := os.MkdirAll(env.dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(env.dir, 0); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.Chmod(env.dir, 0o700) })
		err := runAPIToken([]string{sub}, env)
		if err == nil || err.Error() != apiTokenNeedsRoot || strings.Contains(out.String(), "not set") {
			t.Errorf("%s on an unreadable dir: err %v, output %q", sub, err, out.String())
		}
	}
}

// T7, M20: check says valid on 200, clears banned, keeps rejected; 401 and
// 403 write their markers and fail.
func TestAPITokenCheck(t *testing.T) {
	for _, tc := range []struct {
		kind haapi.MarkerKind
		kept bool
	}{{haapi.MarkBanned, false}, {haapi.MarkRejected, true}} {
		env, out := tokenEnv(t, w15Token, &fakeHAClient{state: "RUNNING", stateOut: haOK})
		if err := runAPIToken([]string{"set"}, env); err != nil {
			t.Fatal(err)
		}
		if err := haapi.Mark(env.dir, tc.kind, 0, env.now()); err != nil {
			t.Fatal(err)
		}
		out.Reset()
		if err := runAPIToken([]string{"check"}, env); err != nil {
			t.Fatal(err)
		}
		if want := "valid (state RUNNING; admin rights not checked: the first reload proves them)\n"; out.String() != want {
			t.Errorf("check = %q, want %q", out.String(), want)
		}
		if _, ok := haapi.Marker(env.dir); ok != tc.kept {
			t.Errorf("%s marker after a valid check: present %v, want %v", tc.kind, ok, tc.kept)
		}
	}
	for _, tc := range []struct {
		o    haapi.Outcome
		err  string
		mark haapi.MarkerKind
	}{
		{haapi.Outcome{Kind: haapi.OutcomeUnauthorized, Status: 401}, "rejected (401)", haapi.MarkRejected},
		{haapi.Outcome{Kind: haapi.OutcomeBanned, Status: 403}, "banned (403: this address is in /config/ip_bans.yaml)", haapi.MarkBanned},
		{haapi.Outcome{Kind: haapi.OutcomeUnreachable, Detail: "connect: connection refused"}, "unreachable (connect: connection refused)", ""},
	} {
		env, _ := tokenEnv(t, w15Token, &fakeHAClient{stateOut: tc.o})
		if err := runAPIToken([]string{"set"}, env); err != nil {
			t.Fatal(err)
		}
		err := runAPIToken([]string{"check"}, env)
		if err == nil || err.Error() != tc.err {
			t.Errorf("%v: err = %v, want %q", tc.o.Kind, err, tc.err)
		}
		m, ok := haapi.Marker(env.dir)
		if (tc.mark != "") != ok || (ok && m.Kind != tc.mark) {
			t.Errorf("%v: marker %+v present %v, want %q", tc.o.Kind, m, ok, tc.mark)
		}
	}
}

// T7: the dispatch reaches runAPIToken before loadConfig and requireDocker,
// so it runs with a broken snap config and no docker (requireDocker would
// os.Exit).
func TestRunAPITokenIsDockerFree(t *testing.T) {
	// No docker, and a snapctl whose config does not parse, so loadConfig
	// fails: api-token must not need it (G12, M38).
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "snapctl"), []byte("#!/bin/sh\necho 'not json'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	t.Setenv("SNAP_COMMON", t.TempDir())
	old := os.Args
	os.Args = []string{"launcher", "api-token", "status"}
	t.Cleanup(func() { os.Args = old })
	err := run("api-token")
	if os.Geteuid() != 0 && (err == nil || err.Error() != apiTokenNeedsRoot) {
		t.Errorf("run(api-token) as non-root = %v, want %q", err, apiTokenNeedsRoot)
	}
	if os.Geteuid() == 0 && err != nil {
		t.Errorf("run(api-token) as root = %v", err)
	}
}

// T7, M31: check against a banned address, through the production client:
// HA answers 403 to the unauthenticated discovery already.
func TestAPITokenCheckBannedAtDiscovery(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
	}))
	defer srv.Close()
	u, _ := url.Parse(srv.URL)
	port, _ := strconv.Atoi(u.Port())
	env, _ := tokenEnv(t, w15Token, nil)
	env.port = func() (int, error) { return port, nil }
	env.client = func(p int, tok string) haClient { return haapi.NewClient(p, tok, haapi.Options{}) }
	if err := runAPIToken([]string{"set"}, env); err != nil {
		t.Fatal(err)
	}
	err := runAPIToken([]string{"check"}, env)
	if want := "banned (403: this address is in /config/ip_bans.yaml)"; err == nil || err.Error() != want {
		t.Errorf("check = %v, want %q", err, want)
	}
	if m, ok := haapi.Marker(env.dir); !ok || m.Kind != haapi.MarkBanned {
		t.Errorf("marker %+v (present %v), want banned", m, ok)
	}
}
```

- [ ] **Step 2: Run them and see them fail.**

Run: `go test ./cmd/launcher/ -run 'TestAPIToken|TestRunAPIToken'`
Expected: FAIL:

```
FAIL	github.com/giaever-online-iot/home-assistant/cmd/launcher [build failed]
FAIL
# github.com/giaever-online-iot/home-assistant/cmd/launcher [github.com/giaever-online-iot/home-assistant/cmd/launcher.test]
cmd/launcher/apitoken_test.go:21:62: undefined: apiTokenEnv
cmd/launcher/apitoken_test.go:24:9: undefined: apiTokenEnv
cmd/launcher/apitoken_test.go:39:12: undefined: runAPIToken
cmd/launcher/apitoken_test.go:45:12: undefined: runAPIToken
cmd/launcher/apitoken_test.go:49:12: undefined: runAPIToken
cmd/launcher/apitoken_test.go:59:12: undefined: runAPIToken
cmd/launcher/apitoken_test.go:71:12: undefined: runAPIToken
cmd/launcher/apitoken_test.go:78:12: undefined: runAPIToken
cmd/launcher/apitoken_test.go:93:9: undefined: runAPIToken
```

- [ ] **Step 3: Implement.** Create `cmd/launcher/apitoken.go`. Order of checks: usage (exactly one known subcommand, so a token given as an argument is refused without echo), then `$SNAP_COMMON`, then the effective uid, then `CheckAccess` (EACCES/EPERM → the root message). A terminal gets the hidden prompt; anything else is read through `haapi.ReadToken`:

```go
package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"time"

	"github.com/charmbracelet/x/term"

	"github.com/giaever-online-iot/home-assistant/internal/haapi"
)

const (
	apiTokenUsage     = "usage: home-assistant.api-token <set|unset|status|check> (set reads the token from stdin)"
	apiTokenNeedsRoot = "api-token needs root: run it with sudo"
)

// apiTokenEnv is what runAPIToken touches, so tests can fake every part.
type apiTokenEnv struct {
	dir        string // $SNAP_COMMON/ha-api
	euid       int
	stdin      io.Reader
	stdinTTY   bool
	readHidden func() ([]byte, error) // no-echo read, used when stdinTTY
	stdout     io.Writer
	stderr     io.Writer
	port       func() (int, error) // HA's API port from snap config (D4)
	client     func(port int, token string) haClient
	now        func() time.Time
}

func defaultAPITokenEnv() apiTokenEnv {
	return apiTokenEnv{
		dir:        haAPIDir(),
		euid:       os.Geteuid(),
		stdin:      os.Stdin,
		stdinTTY:   term.IsTerminal(os.Stdin.Fd()),
		readHidden: func() ([]byte, error) { return term.ReadPassword(os.Stdin.Fd()) },
		stdout:     os.Stdout,
		stderr:     os.Stderr,
		port: func() (int, error) {
			cfg, err := loadConfig()
			if err != nil {
				return 0, err
			}
			return cfg.HAPort(), nil
		},
		client: func(port int, token string) haClient { return newHAClient(port, token) },
		now:    time.Now,
	}
}

// runAPIToken is `home-assistant.api-token` (W-15 D2a): set, unset, status
// and check, all root-only and docker-free. Nothing it prints or returns
// contains the token or its arguments.
func runAPIToken(args []string, env apiTokenEnv) error {
	if len(args) != 1 {
		return errors.New(apiTokenUsage)
	}
	sub := args[0]
	switch sub {
	case "set", "unset", "status", "check":
	default:
		return errors.New(apiTokenUsage)
	}
	if env.dir == "" {
		return errors.New("api-token runs only inside the snap ($SNAP_COMMON is not set)")
	}
	if env.euid != 0 {
		return errors.New(apiTokenNeedsRoot)
	}
	if err := haapi.CheckAccess(env.dir); err != nil {
		if errors.Is(err, fs.ErrPermission) {
			return errors.New(apiTokenNeedsRoot)
		}
		return err
	}
	switch sub {
	case "set":
		return apiTokenSet(env)
	case "unset":
		if err := haapi.RemoveToken(env.dir); err != nil {
			return err
		}
		fmt.Fprintln(env.stdout, "HA API token removed; panel changes restart Home Assistant again. Delete the token in Home Assistant too (Profile → Security).")
		return nil
	case "status":
		return apiTokenStatus(env)
	default:
		return apiTokenCheck(env)
	}
}

func apiTokenSet(env apiTokenEnv) error {
	in := env.stdin
	if env.stdinTTY {
		fmt.Fprint(env.stderr, "Home Assistant long-lived access token (input hidden): ")
		b, err := env.readHidden()
		fmt.Fprintln(env.stderr)
		if err != nil {
			return errors.New("reading the token failed")
		}
		in = bytes.NewReader(b)
	}
	tok, err := haapi.ReadToken(in)
	if err != nil {
		return err
	}
	if err := haapi.SaveToken(env.dir, tok); err != nil {
		return err
	}
	fmt.Fprintln(env.stdout, "HA API token stored. Test it with: sudo home-assistant.api-token check")
	return nil
}

func apiTokenStatus(env apiTokenEnv) error {
	stored, err := haapi.TokenStored(env.dir)
	switch {
	case errors.Is(err, haapi.ErrNotSet):
		fmt.Fprintln(env.stdout, "not set")
	case errors.Is(err, fs.ErrPermission):
		return errors.New(apiTokenNeedsRoot)
	case err != nil:
		return err
	default:
		fmt.Fprintf(env.stdout, "set (stored %s)\n", stored.Local().Format(markerDate))
	}
	if m, ok := haapi.Marker(env.dir); ok {
		fmt.Fprintln(env.stdout, markerLine(m))
	}
	return nil
}

// markerLine is status's line for a D9 marker.
func markerLine(m haapi.MarkerInfo) string {
	if m.Kind == haapi.MarkBanned {
		return "marker: banned (403) on " + markerWhen(m.At) + ": remove this address from /config/ip_bans.yaml, restart HA, then run: sudo home-assistant.api-token check"
	}
	return "marker: rejected (401) on " + markerWhen(m.At) + ": store a new token with: sudo home-assistant.api-token set"
}

// apiTokenCheck sends one GET /api/config (D2a). It is the one path that
// sends the token while a rejected marker is set; a 200 clears only banned.
func apiTokenCheck(env apiTokenEnv) error {
	tok, err := haapi.LoadToken(env.dir)
	if errors.Is(err, haapi.ErrNotSet) {
		return errors.New("not set: store a token with: sudo home-assistant.api-token set")
	}
	if err != nil {
		return err
	}
	port, err := env.port()
	if err != nil {
		return err
	}
	state, o := env.client(port, tok).State(context.Background())
	switch o.Kind {
	case haapi.OutcomeOK:
		if err := haapi.ClearMarker(env.dir, haapi.MarkBanned); err != nil {
			return err
		}
		fmt.Fprintf(env.stdout, "valid (state %s; admin rights not checked: the first reload proves them)\n", state)
		return nil
	case haapi.OutcomeUnauthorized:
		_ = markFor(env.dir, o, env.now())
		return errors.New("rejected (401)")
	case haapi.OutcomeBanned:
		_ = markFor(env.dir, o, env.now())
		return errors.New("banned (403: this address is in /config/ip_bans.yaml)")
	case haapi.OutcomeUnreachable:
		return fmt.Errorf("unreachable (%s)", o.Detail)
	}
	return fmt.Errorf("unreachable (%s)", o.String())
}
```

Then apply to `cmd/launcher/main.go`:

```diff
diff --git a/cmd/launcher/main.go b/cmd/launcher/main.go
--- a/cmd/launcher/main.go
+++ b/cmd/launcher/main.go
@@ -207,7 +207,7 @@ func preflightContainer(cli *docker.Client, cfg config.Config) error {
 
 func main() {
 	if len(os.Args) < 2 {
-		fmt.Fprintln(os.Stderr, "usage: launcher <daemon|reconcile|update|backup|rollback|check-config|cli|install|ingress|validate|prune-config>")
+		fmt.Fprintln(os.Stderr, "usage: launcher <daemon|reconcile|update|backup|rollback|check-config|cli|install|ingress|api-token|validate|prune-config>")
 		os.Exit(2)
 	}
 	if err := run(os.Args[1]); err != nil {
@@ -221,6 +221,11 @@ func run(cmd string) error {
 	if cmd == "prune-config" {
 		return runPruneConfig()
 	}
+	// "api-token" is root-only and docker-free; it reads snap config only
+	// for `check` (W-15 D2a, D5).
+	if cmd == "api-token" {
+		return runAPIToken(os.Args[2:], defaultAPITokenEnv())
+	}
 	cfg, err := loadConfig()
 	if err != nil {
 		return err
```

Then make the dependency direct:

Run: `go mod tidy && git diff go.mod go.sum`
Expected: only `go.mod` changes; `go.sum` is unchanged:

```diff
diff --git a/go.mod b/go.mod
--- a/go.mod
+++ b/go.mod
@@ -2,14 +2,16 @@ module github.com/giaever-online-iot/home-assistant
 
 go 1.23
 
-require github.com/charmbracelet/lipgloss v1.1.0
+require (
+	github.com/charmbracelet/lipgloss v1.1.0
+	github.com/charmbracelet/x/term v0.2.1
+)
 
 require (
 	github.com/aymanbagabas/go-osc52/v2 v2.0.1 // indirect
 	github.com/charmbracelet/colorprofile v0.2.3-0.20250311203215-f60798e515dc // indirect
 	github.com/charmbracelet/x/ansi v0.8.0 // indirect
 	github.com/charmbracelet/x/cellbuf v0.0.13-0.20250311204145-2c3ea96c31dd // indirect
-	github.com/charmbracelet/x/term v0.2.1 // indirect
 	github.com/lucasb-eyer/go-colorful v1.2.0 // indirect
 	github.com/mattn/go-isatty v0.0.20 // indirect
 	github.com/mattn/go-runewidth v0.0.16 // indirect
```

- [ ] **Step 4: Run them and see them pass.**

Run: `gofmt -w cmd/launcher && go vet ./... && go test ./cmd/launcher/ -v -run 'TestAPIToken|TestRunAPIToken' && go test ./...`
Expected: every test `PASS` (as a normal user; as root the EACCES half of `TestAPITokenNeedsRoot` skips), then `ok` for every package.

- [ ] **Step 5: Commit.**

```bash
git add cmd/launcher/apitoken.go cmd/launcher/apitoken_test.go cmd/launcher/main.go go.mod
git commit -m "feat(launcher): root-only, docker-free api-token set/unset/status/check (W-15 D2a, D5, D9, T7)"
```

---

### Task 7: the `network` plug and the `api-token` app (D5; T6)

**Files:**
- Modify: `snap/snapcraft.yaml` (apps), `cmd/launcher/snapcraft_test.go` (append `TestAppPlugs`)

**Interfaces:**
- Consumes: `snapcraftApp(t, app) map[string]string` (existing helper).
- Produces: `daemon`, `reconcile`, `update`, `rollback`, `ingress` with `plugs: [docker, network]`; a new app `api-token` (`command: bin/launcher api-token`, `plugs: [network]`); `install`, `backup`, `check-config`, `cli` unchanged with `plugs: [docker]`.

- [ ] **Step 1: Write the failing test.** Append to `cmd/launcher/snapcraft_test.go`:

```diff
diff --git a/cmd/launcher/snapcraft_test.go b/cmd/launcher/snapcraft_test.go
--- a/cmd/launcher/snapcraft_test.go
+++ b/cmd/launcher/snapcraft_test.go
@@ -71,3 +71,29 @@ func TestConfigureHookPrunesAfterValidate(t *testing.T) {
 		t.Errorf("order is validate %d, prune-config %d, restart %d; want validate < prune-config < restart", validate, prune, restart)
 	}
 }
+
+// T6 (W-15 D5): every app that can reach applyIngress plugs network for the
+// loopback reload; api-token plugs network only (docker-free); the others
+// keep docker only.
+func TestAppPlugs(t *testing.T) {
+	want := map[string]string{
+		"daemon":       "[docker, network]",
+		"reconcile":    "[docker, network]",
+		"update":       "[docker, network]",
+		"rollback":     "[docker, network]",
+		"ingress":      "[docker, network]",
+		"api-token":    "[network]",
+		"install":      "[docker]",
+		"backup":       "[docker]",
+		"check-config": "[docker]",
+		"cli":          "[docker]",
+	}
+	for app, plugs := range want {
+		if got := snapcraftApp(t, app)["plugs"]; got != plugs {
+			t.Errorf("%s plugs = %q, want %q", app, got, plugs)
+		}
+	}
+	if got := snapcraftApp(t, "api-token")["command"]; got != "bin/launcher api-token" {
+		t.Errorf("api-token command = %q", got)
+	}
+}
```

- [ ] **Step 2: Run it and see it fail.**

Run: `go test ./cmd/launcher/ -run TestAppPlugs`
Expected: FAIL:

```
--- FAIL: TestAppPlugs (0.00s)
    snapcraft_test.go:93: rollback plugs = "[docker]", want "[docker, network]"
    snapcraft_test.go:93: ingress plugs = "[docker]", want "[docker, network]"
    snapcraft_test.go:93: daemon plugs = "[docker]", want "[docker, network]"
    snapcraft_test.go:93: reconcile plugs = "[docker]", want "[docker, network]"
    snapcraft_test.go:92: app "api-token" not found under apps: in snapcraft.yaml
FAIL
FAIL	github.com/giaever-online-iot/home-assistant/cmd/launcher	0.004s
FAIL
```

- [ ] **Step 3: Implement.** Apply to `snap/snapcraft.yaml`:

```diff
diff --git a/snap/snapcraft.yaml b/snap/snapcraft.yaml
--- a/snap/snapcraft.yaml
+++ b/snap/snapcraft.yaml
@@ -76,19 +76,19 @@ apps:
     # leaves the unit failed for the whole boot; 10 s keeps retries below
     # the limit so the daemon comes up on its own once docker is ready.
     restart-delay: 10s
-    plugs: [docker]
+    plugs: [docker, network]
   reconcile:
     command: bin/launcher reconcile
-    plugs: [docker]
+    plugs: [docker, network]
   update:
     command: bin/launcher update
-    plugs: [docker]
+    plugs: [docker, network]
   backup:
     command: bin/launcher backup
     plugs: [docker]
   rollback:
     command: bin/launcher rollback
-    plugs: [docker]
+    plugs: [docker, network]
   check-config:
     command: bin/launcher check-config
     plugs: [docker]
@@ -100,7 +100,12 @@ apps:
     plugs: [docker]
   ingress:
     command: bin/launcher ingress
-    plugs: [docker]
+    plugs: [docker, network]
+  # W-15: the optional HA API token (root-only, docker-free). network is
+  # for `check`; the apps that can reach applyIngress plug it for the reload.
+  api-token:
+    command: bin/launcher api-token
+    plugs: [network]
 
 parts:
   launcher:
```

- [ ] **Step 4: Run it and see it pass.**

Run: `go test ./cmd/launcher/ -run 'TestAppPlugs|TestDaemonAppRestartsWithDelay' -v && go test ./...`
Expected: both `PASS`, then `ok` for every package. (`network` auto-connects; no store request is needed, D5.)

- [ ] **Step 5: Commit.**

```bash
git add snap/snapcraft.yaml cmd/launcher/snapcraft_test.go
git commit -m "feat(snap): network plug for the apps that reload, and the api-token app (W-15 D5, T6)"
```

---

### Task 8: README and the pin checklist (D11; spec Risks)

**Files:**
- Modify: `README.md` (the Restarts note at line 25; a new section before "Bridge mode (model B)"), `cmd/launcher/hassingress.go` (step 4 of the pin checklist)

No test: documentation and a comment. The section carries every D11 point in the spec's order: what it does and the default; setup (dedicated admin user, Profile → Security, `set`, `check`, admin rights unproven by `check`); sudo for every subcommand; `ha-api.port` under model A and 8123 under model B; the security trade-off with all four reach items, the `snap remove` auto-snapshot and `--purge` included; revocation; never `snap set` (history, change data, revoke); both markers and their repairs; `check` with a rejected marker counts as a failed login.

- [ ] **Step 1: Apply.**

```diff
diff --git a/README.md b/README.md
--- a/README.md
+++ b/README.md
@@ -22,11 +22,44 @@ Ports bind to 127.0.0.1 by default (reachable through the sidebar only); publish
 - **Environment variables**: Uppercase names require the JSON-document form: `sudo snap set home-assistant addons.x.environment='{"TZ":"Europe/Oslo"}'`
 - **Panels**: An add-on gets a sidebar panel when it has at least one `ingress.*` key, e.g. `addons.nodered.ingress.title="Node-RED"`. An empty map counts as unset, at every level.
 - **Include line**: The snap adds `ingress: !include snap-ingress.yaml` to `configuration.yaml` only when `configuration.yaml` exists and is not empty; it never creates it. Until it has content, every reconcile with panels prints a warning and the panels are not loaded.
-- **Restarts**: hass_ingress reads its YAML only at startup, so Home Assistant restarts (30–60 s) whenever the panels change. Several add-ons set in **one** `snap set` cost one restart; separate `snap set` calls cost one each. `home-assistant.ingress sync` restarts only when the panels changed or the include line had to be added; `home-assistant.ingress sync --force` always writes the panel file and restarts.
+- **Restarts**: Home Assistant restarts (30–60 s) whenever the panels change, unless an HA API token is stored (see [Panel changes without a restart](#panel-changes-without-a-restart-optional-ha-api-token)). Several add-ons set in **one** `snap set` cost one restart; separate `snap set` calls cost one each. `home-assistant.ingress sync` restarts only when the panels changed or the include line had to be added; `home-assistant.ingress sync --force` always writes the panel file and restarts.
 - **Anonymous volumes**: Recreating or removing an add-on deletes its anonymous volumes (`docker rm -v`). Named volumes (`ha-addon-<name>-data`, `homeassistant-config`) and bind mounts are never deleted. An image `VOLUME` that neither `data-dir` nor a `volumes.*` entry covers at exactly that path is anonymous: the reconcile warns about it, and its content is discarded on the next recreate or removal. The same goes for an anonymous `-v /path` in `docker.extra-args`. Volumes orphaned by earlier releases are not cleaned up: list them with `docker volume ls -qf dangling=true`, check each with `docker volume inspect`, and remove only the ones you recognise.
 - **Devices**: The `devices.*` namespace is reserved for a later release.
 - **Backups**: Add-on volumes are not included in `backup` or `rollback` snapshots.
 
+### Panel changes without a restart (optional HA API token)
+
+By default a panel change restarts Home Assistant (30–60 s). With an HA API token stored, the snap calls hass_ingress's `ingress.reload` service instead (hass_ingress 1.4.0 or later), and the sidebar changes without a restart. Whenever the reload cannot be trusted or fails, the snap restarts Home Assistant as before and logs one line that says why (`snap logs home-assistant.daemon`). A Home Assistant that the same reconcile just started is always restarted, and `home-assistant.ingress sync --force` always restarts.
+
+To set it up:
+
+1. In Home Assistant, create a dedicated user with admin rights. `ingress.reload` is an admin-only service. A dedicated user lets you revoke its token on its own and recognise its actions in the logbook.
+2. On that user's Profile → Security page, create a long-lived access token.
+3. Store it with `sudo home-assistant.api-token set`, and paste it at the hidden prompt (or pipe it in: `sudo home-assistant.api-token set < file`).
+4. Run `sudo home-assistant.api-token check`. `valid` means Home Assistant accepts the token; it cannot prove admin rights. The first panel change does.
+
+Every `home-assistant.api-token` subcommand (`set`, `unset`, `status`, `check`) needs `sudo`.
+
+The snap calls only `127.0.0.1`. Under model A it uses `ha-api.port` (default 8123); set it when Home Assistant's `http: server_port` is different, e.g. `sudo snap set home-assistant ha-api.port=8124`. Under model B it always uses 8123, the port the snap publishes. A Home Assistant served over https is detected; its certificate is not verified, because the connection never leaves the host. If Home Assistant does not answer on `127.0.0.1` (e.g. `http: server_host` is another address), every reload fails and Home Assistant restarts as before.
+
+**The security trade-off.** An admin token gives full control of Home Assistant: its configuration, its users, every entity, and anything an admin can trigger. The snap stores it in `/var/snap/home-assistant/common/ha-api/token`, readable by root only, and root on the host already controls Home Assistant's `/config` and docker. What the token adds is reach:
+
+- It is in `snap save` snapshots and in any backup of `/var/snap/home-assistant/common`.
+- It is in the automatic snapshot snapd takes on `snap remove`, which snapd keeps for its automatic-snapshot retention (31 days by default) unless you remove the snap with `snap remove --purge`.
+- It stays valid until you revoke it in Home Assistant.
+- It is sent over loopback without TLS verification.
+
+To revoke it, delete the token in Home Assistant (Profile → Security), then run `sudo home-assistant.api-token unset`.
+
+Never put the token in `snap set`. The snap rejects `ha-api.token` (and every `ha-api.*` key except `ha-api.port`), but by then the value has already been in your shell history and in snapd's change data. If you ever did that, revoke the token in Home Assistant and create a new one. A key in another namespace, such as `ha.token`, is not seen by the snap at all and stays in `snap get`.
+
+**Markers.** When Home Assistant refuses the token, the snap stops sending it, so a revoked token cannot pile up failed logins. Each failed login raises a "Login attempt failed" notification, and with `http: login_attempts_threshold` set, Home Assistant bans the address. `sudo home-assistant.api-token status` shows the marker:
+
+- `rejected` (401): the token is invalid, revoked, or not an admin's. Store a valid admin token with `sudo home-assistant.api-token set`.
+- `banned` (403): Home Assistant has banned the address. Remove it from `/config/ip_bans.yaml`, restart Home Assistant, then run `sudo home-assistant.api-token check`.
+
+`check` still sends the token while a `rejected` marker is set. Each check with a token Home Assistant rejects counts as one more failed login (and one more notification), so do not run it in a loop.
+
 ### Bridge mode (model B)
 
 `docker.network=ha-addons` moves Home Assistant onto the ha-addons bridge. Panels switch to container-name URLs and `:8123` is auto-published, but discovery, mDNS and Bluetooth degrade. Home Assistant's `localhost` is now its own container:
diff --git a/cmd/launcher/hassingress.go b/cmd/launcher/hassingress.go
--- a/cmd/launcher/hassingress.go
+++ b/cmd/launcher/hassingress.go
@@ -58,6 +58,7 @@ func comparePluginVersion(a, b [3]int) int {
 //  2. Download the asset yourself; sha256sum and wc -c must match the API's digest and size.
 //  3. unzip -l: manifest.json at the root, with "version": "<v>".
 //  4. Diff the release's CONFIG_SCHEMA against what ingress.Render emits; check the README's minimum HA version.
+//     Re-read reload_config (W-15) before raising reloadFloor in reloaddecision.go.
 //  5. Update these four constants. The texts are built from hassIngressPinVersion, so only test expectations change.
 //  6. HASS_INGRESS_PIN_ONLINE=1 go test ./cmd/launcher -run TestHassIngressPinOnline
 //  7. Run the device acceptance (A1-A5) on one box.
```

- [ ] **Step 2: Check.**

Run: `grep -c 'api-token' README.md && grep -n 'Panel changes without a restart' README.md && gofmt -l . && go build ./...`
Expected: a count of `8` (lines); line 25 (the Restarts note, with the anchor link) and the section heading; `gofmt -l .` prints nothing; the build is clean. Render the README on GitHub after the push and click the Restarts note's link: it must land on the section.

- [ ] **Step 3: Commit.**

```bash
git add README.md cmd/launcher/hassingress.go
git commit -m "docs: panel changes without a restart, the token's security trade-off and markers (W-15 D11)"
```

---

### Task 9: final verification, the mutations, push

**Files:** none changed. The mutation script lives in the session scratchpad, never in the repository.

- [ ] **Step 1: The whole suite, clean.**

Run: `gofmt -l . ; go vet ./... && go build ./... && go test -count=1 ./...`
Expected: no `gofmt` output; `ok` for `cmd/launcher`, `internal/backup`, `internal/config`, `internal/docker`, `internal/dockerargs`, `internal/haapi`, `internal/ingress`, `internal/reconcile`.

- [ ] **Step 2: No secret-looking value in the diff.** The only JWT-shaped strings are the three fakes.

Run: `git diff e0bc408 -- . ':!docs' | grep -oE '[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}' | sort -u`
Expected: exactly the three fake test tokens and nothing else:

```
eyJhbGciOiJIUzI1NiJ9.c2VjcmV0.c2VjcmV0
eyJhbGciOiJIUzI1NiJ9.eyJpc3MiOiJ3MTUifQ.c2lnbmF0dXJlLXNlbnRpbmVs
SENTINEL.t0ken-w15.SENTINEL
```

- [ ] **Step 3: Run every mutation.** Save this script as `<scratchpad>/w15-mutate.py` and run `python3 <scratchpad>/w15-mutate.py "$PWD"`. Each entry replaces exactly one text (a second pair for M5), runs the named tests with a 60 s timeout, prints RED or GREEN (SURVIVED), and restores the file. Every line must say RED; a GREEN line or a build error is a failed task. Afterwards `git status --short` must be empty.

```python
import subprocess, sys, os
os.chdir(sys.argv[1])
H='internal/haapi/'; L='cmd/launcher/'; C='internal/config/'
M = [
 ("M1", H+"client.go", "Proxy: nil,", "Proxy: http.ProxyFromEnvironment,", "./internal/haapi/", "TestClientNoProxy"),
 ("M2", H+"client.go", "CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },", "", "./internal/haapi/", "TestClientNoRedirect"),
 ("M3", H+"client.go", "return nil, Outcome{Kind: OutcomeUnreachable, Detail: shortErr(err)}", "return nil, Outcome{Kind: OutcomeUnreachable, Detail: fmt.Sprintf(\"%v: %v\", req, shortErr(err))}", "./internal/haapi/", "TestClientUnreachable"),
 ("M4", L+"reload.go", "return haapi.Mark(dir, haapi.MarkRejected, o.Status, now)", "return nil", "./cmd/launcher/", "TestApplyIngressFallsBackToRestart|TestApplyIngressMarkerStopsRequests"),
 ("M5", L+"reloaddecision.go", "\tcase in.Marked && in.Marker.Kind == haapi.MarkBanned:", "\tcase false && in.Marked && in.Marker.Kind == haapi.MarkBanned:", "./cmd/launcher/", "TestReloadDecision|TestApplyIngressMarkerStopsRequests", ("\tcase in.Marked:\n", "\tcase false && in.Marked:\n")),
 ("M6", L+"reloaddecision.go", "\tcase in.Force:\n\t\treturn false, \"\"\n", "", "./cmd/launcher/", "TestReloadDecision|TestApplyIngressFallsBackToRestart"),
 ("M7", L+"reloaddecision.go", "if comparePluginVersion(v, floor) < 0 {", "if comparePluginVersion(v, floor) <= 0 {", "./cmd/launcher/", "TestReloadDecision"),
 ("M8a", H+"client.go", "case status >= 200 && status < 300:", "case status >= 200 && status < 300 || status == 400:", "./internal/haapi/", "TestClientOutcomes"),
 ("M8b", L+"reload.go", "if o := client.CallService(ctx, \"ingress\", \"reload\", nil); !o.OK() {", "if o := client.CallService(ctx, \"ingress\", \"reload\", nil); !o.OK() && o.Kind != haapi.OutcomeBadRequest {", "./cmd/launcher/", "TestApplyIngressFallsBackToRestart"),
 ("M9", L+"reload.go", "if o := client.CallService(ctx, \"ingress\", \"reload\", nil); !o.OK() {", "if o := client.CallService(ctx, \"ingress\", \"reload\", nil); !o.OK() && o.Kind != haapi.OutcomeUnreachable {", "./cmd/launcher/", "TestApplyIngressFallsBackToRestart"),
 ("M10a", H+"token.go", "if err := tmp.Chmod(0o600); err != nil {", "if err := tmp.Chmod(0o644); err != nil {", "./internal/haapi/", "TestSaveTokenModes"),
 ("M10b", H+"token.go", "if err := os.Chmod(dir, 0o700); err != nil {", "if err := os.Chmod(dir, 0o755); err != nil {", "./internal/haapi/", "TestSaveTokenModes"),
 ("M11", C+"haapi.go", "if len(c.HAAPIKeys) > 0 {", "if false && len(c.HAAPIKeys) > 0 {", "./internal/config/", "TestValidateRejectsHAAPIToken"),
 ("M12", H+"client.go", "\tresp, err := c.hc.Do(req)\n\tif err != nil {\n\t\treturn Outcome{", "\treq.Header.Set(\"Authorization\", \"Bearer \"+c.token)\n\tresp, err := c.hc.Do(req)\n\tif err != nil {\n\t\treturn Outcome{", "./internal/haapi/", "TestDiscoverTLS|TestClientRequests"),
 ("M13", L+"apitoken.go", "fmt.Fprintf(env.stdout, \"set (stored %s)\\n\", stored.Local().Format(markerDate))", "tok, _ := haapi.LoadToken(env.dir)\n\t\tfmt.Fprintf(env.stdout, \"set (stored %s, ...%s)\\n\", stored.Local().Format(markerDate), tok[len(tok)-4:])", "./cmd/launcher/", "TestAPITokenStatusHidesToken"),
 ("M14a", H+"client.go", "\t\to.Kind = OutcomeBanned\n", "\t\to.Kind = OutcomeUnauthorized\n", "./internal/haapi/", "TestClientOutcomes"),
 ("M14b", L+"reload.go", "return haapi.Mark(dir, haapi.MarkBanned, o.Status, now)", "return haapi.Mark(dir, haapi.MarkRejected, o.Status, now)", "./cmd/launcher/", "TestApplyIngressFallsBackToRestart|TestApplyIngressMarkerStopsRequests"),
 ("M15", L+"ingress.go", "if err == nil && res == ingressNone {", "if err == nil && res != ingressRestarted {", "./cmd/launcher/", "TestApplyIngressReloads"),
 ("M16a", L+"apitoken.go", "if env.euid != 0 {", "if false && env.euid != 0 {", "./cmd/launcher/", "TestAPITokenNeedsRoot"),
 ("M16b", L+"apitoken.go", "\t\tif errors.Is(err, fs.ErrPermission) {\n\t\t\treturn errors.New(apiTokenNeedsRoot)\n\t\t}\n\t\treturn err\n\t}\n\tswitch sub {", "\t\treturn err\n\t}\n\tswitch sub {", "./cmd/launcher/", "TestAPITokenNeedsRoot"),
 ("M16c", H+"token.go", "\tb, err := os.ReadFile(filepath.Join(dir, tokenFile))\n\tif errors.Is(err, fs.ErrNotExist) {", "\tb, err := os.ReadFile(filepath.Join(dir, tokenFile))\n\tif err != nil {", "./internal/haapi/", "TestLoadToken"),
 ("M17", L+"reloaddecision.go", "case in.HA.Err != nil || in.HA.Action != reconcile.ActionNone:", "case in.HA.Err != nil:", "./cmd/launcher/", "TestReloadDecision|TestApplyIngressFallsBackToRestart"),
 ("M18", L+"reloaddecision.go", "if state != \"RUNNING\" {", "if state != \"RUNNING\" && state != \"STARTING\" {", "./cmd/launcher/", "TestReadyReason|TestApplyIngressFallsBackToRestart"),
 ("M19a", H+"client.go", "ctx, cancel := context.WithTimeout(ctx, discover)", "_ = discover\n\tctx, cancel := context.WithCancel(ctx)", "./internal/haapi/", "TestDiscoverNoHTTPS"),
 ("M19b", H+"client.go", "if err != nil && notHTTP(err) {", "if err != nil {", "./internal/haapi/", "TestDiscoverNoHTTPS"),
 ("M20", L+"apitoken.go", "haapi.ClearMarker(env.dir, haapi.MarkBanned)", "haapi.ClearMarker(env.dir)", "./cmd/launcher/", "TestAPITokenCheck"),
 ("M21", L+"reload.go", "return restart(withMark(reason, markFor(dir, o, time.Now())))", "return restart(reason)", "./cmd/launcher/", "TestApplyIngressFallsBackToRestart|TestApplyIngressMarkerStopsRequests"),
 ("M22", L+"reloaddecision.go", "case in.HA.Err != nil || in.HA.Action != reconcile.ActionNone:", "case in.HA.Action != reconcile.ActionNone:", "./cmd/launcher/", "TestReloadDecision|TestApplyIngressFallsBackToRestart"),
 ("M23", L+"main.go", "applyIngress(cli, cfg, false, haReconcileOf(results), os.Stderr)", "applyIngress(cli, cfg, false, haReconcile{Action: reconcile.ActionNone}, os.Stderr)", "./cmd/launcher/", "TestReconcileSetCreatedHAIsNotReloaded"),
 ("M24", L+"main.go", "\"ingress\", \"addons\", \"ha-api\"}", "\"ingress\", \"addons\"}", "./cmd/launcher/", "TestSnapConfigJSONReadsHAAPI"),
 ("M25", C+"haapi.go", "\tif c.Network == addonsNetworkName {\n\t\treturn haAPIDefaultPort\n\t}\n", "", "./internal/config/", "TestHAPort"),
 ("M26", H+"token.go", "b, err := io.ReadAll(io.LimitReader(r, MaxTokenLen+1))", "b, err := io.ReadAll(r)", "./internal/haapi/", "TestReadTokenBounded"),
 ("M27", L+"ingress.go", "return reloadOrRestart(cli, cfg, force, ha, len(entries), prefix, w)", "fmt.Fprintf(w, \"%s; restarting Home Assistant…\\n\", prefix)\n\treturn ingressRestarted, cli.Restart(dockerargs.ContainerName)", "./cmd/launcher/", "TestApplyIngressIncludeOnlyReloads|TestApplyIngressReloads"),
 ("M28", L+"main.go", "\t\tfmt.Fprintln(os.Stderr, \"warning: ingress sync:\", err)\n", "\t\treturn results, err\n", "./cmd/launcher/", "TestReconcileSetIngressErrorIsWarning"),
 ("M29", L+"apitoken.go", "\tif len(args) != 1 {\n\t\treturn errors.New(apiTokenUsage)\n\t}\n", "\tif len(args) > 1 {\n\t\treturn fmt.Errorf(\"%s: unexpected %q\", apiTokenUsage, args[1])\n\t}\n\tif len(args) != 1 {\n\t\treturn errors.New(apiTokenUsage)\n\t}\n", "./cmd/launcher/", "TestAPITokenStatusHidesToken"),
 ("M30", L+"reload.go", "return restart(withMark(outcomeReason(o), markFor(dir, o, time.Now())))", "return restart(withMark(outcomeReason(o)+\" with token \"+token, markFor(dir, o, time.Now())))", "./cmd/launcher/", "TestApplyIngressFallsBackToRestart"),
 # Plan review of 684fc25 (findings 1, 2, 3, 4, 7):
 ("M31a", H+"client.go", "\tcase http.StatusForbidden:\n", "\tcase -1:\n", "./internal/haapi/", "TestDiscoverBanned"),
 ("M31b", H+"client.go", "\tcase http.StatusForbidden:\n", "\tcase -1:\n", "./cmd/launcher/", "TestApplyIngressBannedAtDiscovery|TestAPITokenCheckBannedAtDiscovery"),
 ("M32", L+"reload.go", "\tif ok, reason := readyReason(state, o); !ok {\n", "\tif ok, reason := readyReason(state, o); !ok {\n\t\tcli.ExecCheck(dockerargs.ContainerName, \"true\", token)\n", "./cmd/launcher/", "TestApplyIngressFallsBackToRestart"),
 ("M33", L+"reload.go", "\tfmt.Fprintf(w, \"Reloaded %d", "\tcli.WriteFile(dockerargs.ContainerName, \"/config/x\", token)\n\tfmt.Fprintf(w, \"Reloaded %d", "./cmd/launcher/", "TestApplyIngressReloads|TestApplyIngressRealClient|TestApplyIngressIncludeOnlyReloads|TestApplyIngressLastPanelRemovedReloads"),
 ("M34", H+"client.go", "orDefault(o.DiscoverTimeout, 5*time.Second)", "orDefault(o.DiscoverTimeout, 5*time.Hour)", "./internal/haapi/", "TestDefaultTimeouts"),
 ("M35", H+"client.go", "orDefault(o.CallTimeout, 30*time.Second)", "orDefault(o.CallTimeout, 30*time.Hour)", "./internal/haapi/", "TestDefaultTimeouts"),
 ("M35s", H+"client.go", "orDefault(o.StateTimeout, 5*time.Second)", "orDefault(o.StateTimeout, 5*time.Hour)", "./internal/haapi/", "TestDefaultTimeouts"),
 ("M36", L+"reload.go", "return haReconcile{Action: reconcile.ActionNone, Err: errors.New(\"no reconcile result for Home Assistant\")}", "_ = errors.New\n\treturn haReconcile{Action: reconcile.ActionNone}", "./cmd/launcher/", "TestHAReconcileOfMissingHA"),
 ("M37", L+"apitoken.go", "fmt.Fprintf(env.stdout, \"set (stored %s)\\n\", stored.Local().Format(markerDate))", "tok, _ := haapi.LoadToken(env.dir)\n\t\tfmt.Fprintf(env.stdout, \"set (stored %s, %d bytes)\\n\", stored.Local().Format(markerDate), len(tok))", "./cmd/launcher/", "TestAPITokenStatusHidesToken"),
 ("M38", L+"main.go", "\tif cmd == \"api-token\" {\n\t\treturn runAPIToken(os.Args[2:], defaultAPITokenEnv())\n\t}\n\tcfg, err := loadConfig()\n\tif err != nil {\n\t\treturn err\n\t}\n", "\tcfg, err := loadConfig()\n\tif err != nil {\n\t\treturn err\n\t}\n\tif cmd == \"api-token\" {\n\t\treturn runAPIToken(os.Args[2:], defaultAPITokenEnv())\n\t}\n", "./cmd/launcher/", "TestRunAPITokenIsDockerFree"),
]
only = sys.argv[2:]
for m in M:
    name, path, old, new, pkg, tests = m[:6]
    extra = m[6] if len(m) > 6 else None
    if only and name not in only: continue
    src = open(path).read()
    if src.count(old) != 1:
        print(name, "SKIP: old text found", src.count(old), "times"); continue
    mut = src.replace(old, new)
    if extra:
        assert mut.count(extra[0]) == 1, (name, "extra")
        mut = mut.replace(extra[0], extra[1])
    open(path, "w").write(mut)
    try:
        r = subprocess.run(["go", "test", "-count=1", "-timeout", "60s", pkg, "-run", "^(" + tests + ")$"], capture_output=True, text=True)
        out = r.stdout + r.stderr
        fails = sorted(set(l.split()[2] for l in out.splitlines() if l.startswith("--- FAIL")))
        build = "build failed" in out or "[setup failed]" in out
        print(f"{name}: {'RED' if r.returncode else 'GREEN (SURVIVED)'}{' BUILD-ERROR' if build else ''} {fails}")
        if build: print(out[-600:])
    finally:
        open(path, "w").write(src)
```

The pre-check printed RED for all 46 entries (M1–M38 with M8a/b, M10a/b, M14a/b, M16a–c, M19a/b, M31a/b, M35s), each with the test names in the coverage table.

- [ ] **Step 4: Push the branch.**

Run: `git status --short && git log --oneline e0bc408..HEAD && git push origin feat/ingress-reload`
Expected: a clean tree, the eight task commits (plus the plan commits), and the push. Report the head commit on W-15. The controller arranges the branch review and the PR; CI builds the snap for every arch and publishes it to `latest/edge/pr<N>`.

---

### Task 10: device acceptance on lav918 (card steps S9–S16 = spec S1–S8)

Run this only after Joachim's own go for the deploy, by the acceptance worker. Steps tagged «yours» are his. Inside the card texts, «as in S1» means S9, «<S3 time>» means S11's time, and «as in S7» means S15.

**Before you start.**
- The HA-LAV918 MCP server must connect (G10: point it at `lav918-1.kgv14.dev`). S13 and S15 need it; never use the stored token for those reads.
- SSH to lav918 per the device notes: check the existing `~/.ssh/cm` sockets first, else open one master with `ControlPersist` sized to the session. The host has no `curl` and no `python3`: use `sudo docker exec homeassistant …`. `$SNAP_COMMON` is `/var/snap/home-assistant/common`.
- Touch only the `home-assistant` snap, the test panel `w15test`, the token, and HA's one «Login attempt failed» notification from S15.

**Build and channel.** The PR's CI build publishes to `latest/edge/pr<N>` (N = this PR's number). Switch lav918 with `sudo snap refresh home-assistant --channel=latest/edge/pr<N>`. The refresh restarts the daemon; with the image unchanged, HA is not recreated. After Joachim merges, release-on-merge promotes the same revisions to `latest/candidate` and `latest/edge`; then `sudo snap refresh home-assistant --channel=latest/candidate` switches back to the same revision without a download. The branch channel expires 30 days after its first upload.

**Baseline, before the refresh.** Record:
- `sudo snap list home-assistant` (revision and channel);
- `sudo snap get -d home-assistant`;
- `sudo docker inspect -f '{{.State.StartedAt}} {{.State.FinishedAt}}' homeassistant`;
- `sudo docker exec homeassistant cat /config/custom_components/ingress/manifest.json` (expect `"version": "1.4.0"`);
- `sudo ls /var/snap/home-assistant/common/ha-api 2>&1` (expect "No such file").

After the refresh: `snap connections home-assistant | grep network` shows the `network` plug connected (it auto-connects), `snap info home-assistant | grep api-token` lists `home-assistant.api-token`, and the daemon journal since the refresh has no hass_ingress mode warning.

Helper used below (prints HA's start time):

```bash
started() { sudo docker inspect -f '{{.State.StartedAt}}' homeassistant; }
route() { sudo docker exec homeassistant curl -s -o /dev/null -w '%{http_code}\n' http://127.0.0.1:8123/api/ingress/w15test/; }
```

`route` runs inside HA's own container, so `127.0.0.1:8123` is HA under both models. It sends no token: it prints `302` when hass_ingress has registered the panel's route, and `404` when it has not (W-13 A3 used the same check).

Order, and the output that proves each step:

1. **S9 (S1).**
   - `sudo snap get home-assistant docker.network`: unset or `host` = model A; `ha-addons` = model B. Record it; S15 depends on it.
   - `B=$(started); T9=$(date '+%F %T'); sudo snap set home-assistant ingress.w15test.url=http://localhost:8091 ingress.w15test.title=W15`.
   - Within 2 min: `sudo journalctl -u snap.home-assistant.daemon --since "$T9" | grep -F 'restarting Home Assistant (no HA API token: see "Panel changes without a restart" in the README)'` prints one line, and `started` differs from `$B`.
   - `sudo snap get -d home-assistant | grep -c ha-api` prints `0`.
   - `route` prints `302` once HA is up.
2. **S10 (S2).** `sudo snap set home-assistant ha-api.token=not-a-real-token` fails; its output contains `ha-api.token is not a snap option; store the HA token with: sudo home-assistant.api-token set (see README)` and does not contain `not-a-real-token`. Then `sudo snap get home-assistant ha-api` fails with snapd's "no such option" error (the rejected value was never committed, D2b).
3. **S11 (S3) «yours».** Ask Joachim on the item. He creates a dedicated admin user in HA on lav918 (or uses an existing admin), creates a long-lived access token on its Profile → Security page, and over SSH runs `sudo home-assistant.api-token set` at the hidden prompt (his HA login and his YubiKey touch). The command prints `HA API token stored. Test it with: sudo home-assistant.api-token check`. Record the time: `T11=$(sudo stat -c '%y' /var/snap/home-assistant/common/ha-api/token | cut -d. -f1)`.
4. **S12 (S4).**
   - `sudo home-assistant.api-token status` prints `set (stored <date>)` and no marker line.
   - `sudo home-assistant.api-token check` prints `valid (state RUNNING; admin rights not checked: the first reload proves them)`.
   - `home-assistant.api-token status` without sudo prints `error: api-token needs root: run it with sudo` and exits 1.
   - `sudo stat -c '%a %U' /var/snap/home-assistant/common/ha-api /var/snap/home-assistant/common/ha-api/token` prints `700 root` and `600 root`.
   - `sudo sh -c 'journalctl -u snap.home-assistant.daemon --since "'"$T11"'" | grep -cF -f /var/snap/home-assistant/common/ha-api/token'` prints `0`, and so does `sudo sh -c 'snap get -d home-assistant | grep -cF -f /var/snap/home-assistant/common/ha-api/token'`. grep exits 1 on a count of 0; that is expected.
5. **S13 (S5).** For the remove, then the add:
   - `B=$(started); T=$(date '+%F %T'); sudo snap unset home-assistant ingress.w15test` (then, for the add, the S9 `snap set` line).
   - Within 2 min: `sudo journalctl -u snap.home-assistant.daemon --since "$T" | grep -E 'reconcile homeassistant:|Reloaded [0-9]+ ingress panel\(s\) without restarting Home Assistant\.'` shows `reconcile homeassistant: none` and the `Reloaded …` line, and `started` equals `$B`.
   - `route` prints `404` after the remove and `302` after the add.
   - Through the HA-LAV918 MCP server: the sidebar panel `w15test` is absent after the remove and present after the add; one Z-Wave entity's history over both changes has no `unavailable` state.
   - **If the journal says `reconcile homeassistant: started`** and a `(it was just started; …)` line instead: the old daemon's SIGTERM `docker stop` won the race (G9, W-10). `sudo docker inspect -f '{{.State.FinishedAt}}' homeassistant` shows a stop at `$T`. Repeat the change once. If it happens again, fail S13 with that evidence and record a follow-up for W-10; do not count it as a W-15 defect. The same check applies to every `snap set` in S15 and S16: a `started` there means no request was sent, so repeat that change before judging the step.
6. **S14 (S6).** `B=$(started); sudo home-assistant.ingress sync --force` prints `Wrote <n> ingress panel(s); restarting Home Assistant…` on stderr, and `started` differs from `$B`.
7. **S15 (S7).**
   - `T15=$(date -u '+%Y-%m-%dT%H:%M:%SZ'); sudo cp -p /var/snap/home-assistant/common/ha-api/token /root/w15-token.bak` (no output).
   - `printf 'aaa.bbb.ccc' | sudo home-assistant.api-token set`.
   - Change a panel: `B=$(started); T=$(date '+%F %T'); sudo snap set home-assistant ingress.w15test.title=W15b`. Exactly one restart (`started` differs from `$B`), and the journal since `$T` has exactly one line with `restarting Home Assistant (the HA API token was rejected (401); store a new one with: sudo home-assistant.api-token set)`.
   - `sudo home-assistant.api-token status` shows `marker: rejected (401) on <date>: store a new token with: sudo home-assistant.api-token set`.
   - Second change: `sudo snap set home-assistant ingress.w15test.title=W15c`. The journal shows `restarting Home Assistant (the HA API token was rejected on <date>; store a new one with: sudo home-assistant.api-token set)`.
   - `sudo docker logs --since "$T15" homeassistant 2>&1 | grep -c 'Login attempt or request with invalid authentication from'` prints `1`. The line's address is `127.0.0.1` under model A, or under model B the gateway that `sudo docker network inspect ha-addons -f '{{(index .IPAM.Config 0).Gateway}}'` prints.
   - Restore: `sudo sh -c 'home-assistant.api-token set < /root/w15-token.bak && rm /root/w15-token.bak'`. Dismiss HA's «Login attempt failed» notification through the HA-LAV918 MCP server (`persistent_notification.dismiss`, `notification_id: http-login`).
   - `sudo home-assistant.api-token check` prints `valid (…)`, and `status` shows no marker.
8. **S16 (S8).**
   - `sudo cp -p /var/snap/home-assistant/common/ha-api/token /root/w15-token.bak`, then `sudo home-assistant.api-token unset`.
   - `sudo snap set home-assistant ingress.w15test.title=W15d`: the journal shows `restarting Home Assistant (no HA API token: see "Panel changes without a restart" in the README)`.
   - Restore as in S15, unless Joachim asked on the item for the token to be removed (then `sudo rm /root/w15-token.bak`).
   - `sudo snap unset home-assistant ingress.w15test`: with the token restored, the journal shows `Reloaded … without restarting Home Assistant.` and `route` prints `404`; without it, the `no HA API token` restart.

**End state.** No `w15test` panel; `sudo snap get -d home-assistant` equals the baseline; the token stored (or removed, as Joachim chose); no `/root/w15-token.bak`; no «Login attempt failed» notification. Record each step's output as the mark's evidence on W-15, and anything else noticed as a follow-up before the last step passes.
