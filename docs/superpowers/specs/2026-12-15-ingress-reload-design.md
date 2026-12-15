# Opt-in panel reload without an HA restart (`ingress.reload` via an HA API token)

**Date:** 2026-12-15
**Wish:** W-15 (Chim). **Classification: bounded.** One new launcher package (`internal/haapi`: a token store and a loopback HA REST client), one new docker-free subcommand and snap app (`api-token`), one new config namespace (`ha-api`, one key), and one change in `applyIngress`: try `ingress.reload` before `docker restart`. It adds the `network` plug, which auto-connects, so no store review is needed.
**Status:** Revised (round 1) after the spec review of fdeac99. See «Review round 1» at the end for each finding, its D-number and the change.
**Builds on:** `2026-11-14-addons-followups-design.md` (W-13; "W-13 Dn" below), `2026-11-12-hass-ingress-pinned-design.md` (W-12), and W-18's approved spec `2026-12-14-auto-update-design.md` at 7f42018 on `feat/auto-update` ("W-18 Dn"). The branch is `feat/ingress-reload`, from local main fa9357b, where W-13 is merged.

## Why

Today every real panel change restarts Home Assistant: adding or removing an add-on that has a panel, an `ingress.*` edit, or an `ingress sync` that finds a change. On lav918 each restart cuts Z-Wave and the UI for 30–60 s. W-13 D9 deferred `ingress.reload` because it is an admin service and the launcher has no HA credential. Joachim answered W-13 Q1 on 2026-11-14 with «Yes, file it as a new opt-in wish».

## Goals, non-goals, anti-goals

- **Goals:** with a token stored, a panel change reaches the sidebar without an HA restart. Without one, or whenever the reload cannot be trusted or fails, the behaviour is exactly today's restart, with one log line that says why. The token storage and the HA client are generic, so W-18 can reuse them for notifications (D3).
- **Non-goals:** W-18's notifications themselves (W-18 D22 stays with that wish); reloading anything other than `ingress`; avoiding the restart after `install` (a new integration needs one); a token for a remote HA, or an HA URL that is not loopback; HA's websocket API; changing W-18's health probe (see Follow-ups).
- **Anti-goals (a failure even if the tests pass):** the token appears in `snap get`, the journal, an error message, a process argument list, the repository or a `/config` backup; a panel change that ends with neither a reload nor a restart, so the sidebar is silently stale; a token that HA rejects is retried until HA bans the loopback address; a reconcile that fails because of the token; the token is sent anywhere other than 127.0.0.1.

## Verified facts this design rests on

### This repository (fa9357b)

- `applyIngress` restarts HA whenever `syncIngressFiles` says a restart is needed: `return true, cli.Restart(dockerargs.ContainerName)` (`cmd/launcher/ingress.go:89`). The restart is needed when the file changed in more than its comments (`internal/ingress/derive.go:81-93`), when the include line was just added (`ingress.go:113-119`), or when `--force` was given (`ingress.go:102-107`).
- `applyIngress` has three callers. `reconcileSet` calls it after every reconcile (`cmd/launcher/main.go:330`), so it runs from the daemon (`main.go:413`), `reconcile`, `update` and `rollback` (`main.go:239-254`, `404`). `runIngress` calls it for `ingress sync` (`ingress.go:46`). `preSwapIngress` (`ingress.go:168-176`) only writes files and never restarts, and this design does not change it.
- Before the restart, `applyIngress` already warns when hass_ingress is missing or not in YAML mode (`ingress.go:68-76`, `cmd/launcher/ingressmode.go:15-18`, `internal/ingress/mode.go:26`).
- `runIngress` prints «panels unchanged; Home Assistant not restarted» whenever `applyIngress` returns `restarted=false` without an error (`ingress.go:47-48`). A two-state result therefore cannot express «reloaded».
- `reconcile.Set` reports each container's action: `none`, `started`, `created` or `recreated` (`internal/reconcile/reconcile.go:20-26`, `:101-117`). `reconcileSet` has HA's action in hand before it calls `applyIngress` (`main.go:319-330`).
- The configure hook runs `launcher validate` (a non-zero exit rejects the whole `snap set`), then `prune-config`, then restarts the daemon (`snap/hooks/configure:7,12,17-19`).
- `snapConfigJSON` reads only the namespaces `image`, `docker`, `ingress` and `addons` (`main.go:48`). A key in any other namespace is stored by snapd but never seen by the launcher, so today `snap set home-assistant ha.token=…` would be accepted silently.
- `run()` dispatches `validate` and `prune-config` before `requireDocker` (`main.go:221-233`). Every other command needs docker.
- Every app plugs `docker` only (`snap/snapcraft.yaml:79-103`). No app has `network`.
- Under model B, HA's port is published as `-p 8123:8123` (`internal/dockerargs/dockerargs.go:53`), and `addons.*.ports` may not take host port 8123 (`internal/config/addons.go:186-190`). Under model A, HA is on the host network.
- The hass_ingress pin is 1.4.0 (`cmd/launcher/hassingress.go:65`). Its manifest is read from `/config/custom_components/ingress/manifest.json` (`hassingress.go:137`) and parsed with `parsePluginVersion` (`hassingress.go:17`).
- The README says «hass_ingress reads its YAML only at startup, so Home Assistant restarts» (`README.md:25`). That holds today only because the launcher never calls the reload.

### hass_ingress 1.4.0 (the pinned zip, downloaded 2026-12-15: 61359 bytes, sha256 `7b2255fa…4cac`, equal to `hassIngressPinSize` and `hassIngressPinSHA256`)

- `ingress.reload` is registered in `_async_init` with `async_register_admin_service` (`__init__.py:308-320`). `_async_init` runs from both `async_setup` (`__init__.py:107-109`) and `async_setup_entry` (`__init__.py:121-122`). **The service exists only once the integration is loaded**: when `ingress:` was in `configuration.yaml` at boot, or a config entry exists.
- `reload_config` (`__init__.py:308-318`) picks its source by the entry's mode. In UI mode it uses the UI panels (`:311-312`). With an agent client it uses the remote config (`:313-314`). Otherwise (YAML mode, or no entry) it calls `async_integration_yaml_config(hass, DOMAIN)` (`:316`). It then calls `setup_domain` (`:317`), which removes every panel it registered, clears the ingress routes and registers the new set (`:262-279`). Finally it fires `event_ingress_reloaded` (`:318`).
- `async_setup_entry` registers the service first (`_async_init`, `__init__.py:122`) and reads the YAML only afterwards (`:128-131`), then calls `setup_domain`. While HA is booting, the service can therefore already exist while the integration's own setup is still running. A reload in that window can be overtaken by the setup's older read: HA answers 200 and the sidebar is stale (review finding 9, from code). D8c closes that window.
- So in YAML mode a reload applies exactly what a restart would. In UI or agent mode it ignores the YAML, and so does a restart; the existing mode warning covers that case.

### Home Assistant 2026.12.2 (lav918's version; source read from the `2026.12.2` tag)

- `async_integration_yaml_config` re-reads the whole `configuration.yaml` from disk, `!include`s included (`helpers/reload.py:165-173`). **An include line added after boot is therefore picked up by a reload, provided the integration is already loaded.**
- `POST /api/services/{domain}/{service}` answers **400** when the service is not registered (`components/api/__init__.py:407-408`, `has_service` is checked before the call). It answers **401** when the caller is not an admin: `_async_admin_handler` raises `Unauthorized` (`helpers/service.py:1008-1013`), and the view wrapper maps that to `HTTPUnauthorized` (`helpers/http.py:106-107`). It also answers 401 for an invalid or revoked token (`helpers/http.py:62-80`), and **503** while HA is stopping (`helpers/http.py:57-58`). The call is `blocking=True` and shielded from a dropped connection (`api/__init__.py:443-456`).
- **A 403 means the caller's address is banned, not that the token is bad.** `ban_middleware` raises `HTTPForbidden` for any request from an address in its ban list, before auth is even looked at (`components/http/ban.py:84-88`). The list is persisted in `/config/ip_bans.yaml` (`ban.py:46,227`).
- `GET /api/config` (any authenticated user) returns `hass.config.as_dict()` (`components/api/__init__.py:204-206`), which carries `"state": hass.state.value` (`core_config.py:714`). The states are `NOT_RUNNING`, `STARTING`, `RUNNING`, `STOPPING`, `FINAL_WRITE` and `STOPPED` (`core.py:431-439`).
- **Every 401 counts as a failed login.** `ban_middleware` catches `HTTPUnauthorized` and calls `process_wrong_login` (`components/http/ban.py:72-93`). That logs a warning and raises a «Login attempt failed» persistent notification every time. When the user has set `http: login_attempts_threshold`, it also bans the source IP once the threshold is reached (`ban.py:114-185`). The threshold is off by default (`components/http/__init__.py:101-103`).

## Approaches considered

| | Where the call runs | Token storage | Verdict |
|---|---|---|---|
| **A** | The launcher, in Go, over loopback TCP from the host network namespace | a root-only file under `$SNAP_COMMON`, written by a dedicated command | **chosen** |
| B | `docker exec -i homeassistant python3 -` with the token on stdin, calling 127.0.0.1 inside HA's own namespace | as A | rejected: about 1–2 s of Python start-up per call on a Pi; a script embedded in a Go string that the Go tests cannot exercise; not reusable by W-18, whose probe already runs from the host (W-18 D10); and it does not solve a custom port either |
| C | as A | snap config key `ha.token` (the wish's first idea) | rejected (D2): `snap get -d` prints it, and that output gets pasted into issues and agent chats |
| D | as A, over the websocket API | as A | rejected: needs a websocket library and a message loop for one call that REST already offers |

## Decisions

**D1. Bounded, one branch (`feat/ingress-reload`), one PR.** *Reason:* the token store, the client and the `applyIngress` change are only useful together, and they share fakes in the tests.

### Token storage and exposure

**D2. The token lives in `$SNAP_COMMON/ha-api/token` (on a device: `/var/snap/home-assistant/common/ha-api/token`), mode 0600, in a directory with mode 0700, owned by root and written atomically (temp file, fsync, rename). It is never stored in snap config.** *Reason:* snap config is shown by `snap get -d`, which the README and agents use as the first debugging step, so the token would leak into pasted output. A root-only file is no less private than snap config (root reads both) and is never printed by snapd. Why `$SNAP_COMMON` and not `$SNAP_DATA`: snapd keeps a copy of `$SNAP_DATA` for each retained revision. Rotating or unsetting the token would then leave stale copies on disk, and a `snap revert` would bring back a revoked token. `$SNAP_COMMON` holds one copy, so `unset` removes the only one. This matches where W-18 keeps its state (W-18 D17, D20).

**D2a. Only one command writes the token: `sudo home-assistant.api-token set`, which reads it from stdin.** When stdin is a terminal it prompts with echo off (`charmbracelet/x/term`, already an indirect dependency in `go.mod`). Otherwise it reads stdin through a 4097-byte `io.LimitReader` (`… set < file`); more than 4096 bytes is rejected, never read to EOF (review 11). Surrounding whitespace is trimmed. The token must match `^[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+$` (a JWT, which is what HA's long-lived tokens are) and be at most 4096 bytes. A token that fails is rejected with a message that never quotes the input. A token that passes is stored, and any marker is cleared (D9). The other subcommands:
- `unset` deletes the token and the marker. It is idempotent.
- `status` prints `not set`, or `set (stored <date>)`, plus the marker if there is one. It prints no part of the token: no prefix, suffix, length or hash.
- `check` sends one authenticated `GET /api/config` (D6) and reports one of:
  - `valid (state <STATE>; admin rights not checked: the first reload proves them)`;
  - `rejected (401)`;
  - `banned (403: this address is in /config/ip_bans.yaml)`;
  - `unreachable (<reason>)`.

  A success clears a `banned` marker, but never a `rejected` one (D9). `check` is the one path that still sends the token while a `rejected` marker is set: it is the user's explicit test, and each such check against a token HA rejects is one more failed login in HA's log and counter (D11).

**All four subcommands require root (review 3).** Each one first tests access to `$SNAP_COMMON/ha-api`. When the effective uid is not 0, or the access test fails with EACCES/EPERM, the command fails with `api-token needs root: run it with sudo` and exits 1. It never prints `not set` because it could not read the file. Only `ENOENT` means «not set».

*Reason:*
- Stdin keeps the token out of argv, shell history and `ps`.
- The bounded read keeps a mistaken `set < /dev/zero` from hanging.
- Validating the format catches a wrong paste, and blocks a value with a newline in it, before the value reaches an HTTP header.
- A non-root `status` that answered «not set» would be a false statement about the box.
- `GET /api/` answers 200 to a non-admin token too (review 8). `check` therefore says plainly what it did not prove. Probing an admin-only call has a side effect or a large answer on every endpoint I found (`/api/error_log` returns the whole log); the first reload's 401 proves it instead, at the cost of one marker (D9).

**D2b. The launcher refuses a token in snap config.** `snapConfigJSON` also reads the `ha-api` namespace (D7). `validate` rejects every `ha-api.*` key other than `ha-api.port`, with: `ha-api.<key> is not a snap option; store the HA token with: sudo home-assistant.api-token set (see README)`. The message never contains the value. Because the configure hook runs `validate` first, snapd rejects the `snap set` and **does not commit the value to the snap's configuration**.

Verified in snapd's source (`overlord/configstate/hooks.go`, master on 2026-12-15): the configure hook's config transaction is committed only in the hook context's `OnDone` callback (`:194-202`). `hookstate/hookmgr.go:510-537` shows that a failed hook returns before `context.Done()`, so the commit never runs; `configureHandler.Error` does nothing (`hooks.go:110-112`). So `snap get` never shows a rejected value.

The value is still exposed elsewhere, as the review said (finding 5). It sits in the command line and shell history of whoever typed it. It also sits in the configure task's `patch` data (`configstate.go:125`) in `/var/lib/snapd/state.json` (root-only) until snapd prunes the change. The README therefore says: if you ever put the token in `snap set`, revoke it in HA and create a new one (D11).

*Reason:* the wish's original idea was `snap set … ha.token=…`, and people will try it. Rejecting it keeps the value out of the snap's configuration and out of `snap get`. The residue in history and `state.json` is the user's own action, which the README answers with revocation. (A key in a namespace the launcher does not read, such as `ha.token`, cannot be caught. The README names the right command and says not to do that.)

**D2c. The token is never logged and never placed in an argument list.** It is read only by `haapi.LoadToken` and used only in the `Authorization: Bearer` header of D6's requests. The client's errors are built from the HTTP status or the Go error. Go's `url.Error` carries the method and URL and never the headers. The client never formats the request. A test sends every outcome of D8 with a sentinel token and asserts that the sentinel appears in no error, log line or status output (T2, M3).

### A reusable facility for W-18

**D3. The token store and the HA client form a generic "HA API access" facility in a new package `internal/haapi`. W-15 uses one call from it.** The package offers:
- `LoadToken(dir)`, `SaveToken(dir, tok)` and `RemoveToken(dir)`.
- `Mark(dir, kind, status, at)` with kind `rejected` or `banned`, `Marker(dir)`, and the marker clearing (D9).
- `NewClient(port, token, opts)`, with `Discover(ctx)` (D6), `State(ctx) (string, Outcome)` (`GET /api/config`, D8c) and `CallService(ctx, domain, service string, data any) Outcome`.

Nothing in it is specific to ingress. *Reason:* W-18 D22 plans to raise an HA persistent notification after an auto-update result other than «up to date» once a token exists. `persistent_notification.create` is an ordinary service, reached by the same `CallService`, the same token and the same marker. Building the facility generically now costs nothing extra. Who wires that notification is D12's controller ruling: not W-15.

### Where to call

**D4. The client calls only `127.0.0.1`, from the host network namespace, on HA's port: under model A `ha-api.port` (default 8123); under model B always 8123, the port the snap publishes.** Any port other than 8123 under model B gets a `validate` warning that it is ignored there. *Reason:* the token never leaves the host, whatever the user sets. Under model A HA shares the host network, so a custom `http: server_port` is reachable at `127.0.0.1:<port>`. The snap cannot know that port without parsing the user's YAML (possibly split over `!include` files and packages), so an explicit option with the HA default is simpler and testable. Under model B the snap itself publishes `8123:8123` (`dockerargs.go:53`), so HA is on host 8123 or not reachable from the host at all. An HA bound to a non-loopback `server_host` does not answer on 127.0.0.1. The call then fails and D8 falls back to the restart, which is correct but costs one restart per change (README, Risks).

**D5. `network` is added to the plugs of every app that can reach `applyIngress` (daemon, reconcile, update, rollback, ingress) and of the new `api-token` app.** `api-token` plugs `network` only: it needs no docker, and `run()` dispatches it before `requireDocker`, as it does `validate`. *Reason:* strict confinement denies TCP without the plug. `network` auto-connects, so this adds nothing to the store review (W-18 D4 relies on the same). `install`, `backup`, `check-config` and `cli` never reload and keep `docker` only.

**D6. Scheme discovery uses no credentials. TLS is accepted without verification on loopback only. Redirects are never followed and proxies are never used.** `Discover` sends an unauthenticated `GET /manifest.json` over `http://`, with a **5 s timeout** per attempt. It tries `https://` only when the plain attempt failed in a way a TLS listener causes: the connection was accepted, but the answer was not HTTP. That means Go's «malformed HTTP response», an unexpected EOF, or a connection reset after connect. It does not try https when:
- the connection was refused (nothing listens) or timed out: the outcome is `unreachable`;
- the plain attempt got any HTTP answer other than 200: the outcome is `answered <code>`.

The first 200 fixes the scheme for this run. The authenticated `State` request (D8c) then gets a 5 s timeout, and `CallService` gets 30 s. The worst case before a fallback restart is therefore 5 + 5 + 5 + 30 = 45 s (review 7). That bounds how long a daemon start or a `snap set` can wait on the reload. `CallService` is a `POST /api/services/<domain>/<service>` with `Content-Type: application/json` and the JSON body (empty when `data` is nil). The client's transport has:
- `Proxy: nil`;
- `CheckRedirect` returning `http.ErrUseLastResponse`, so a 3xx becomes a non-2xx outcome;
- for https, `InsecureSkipVerify: true` with the host fixed to `127.0.0.1`.

The response body is read up to 64 KiB and dropped.

*Reason:* the scheme is found the same way as W-18 D10, but the credential is never sent until a plain request has shown what is listening. HA's certificate is issued for a domain name and never for 127.0.0.1, so verification would always fail, and the connection never leaves the host. A proxy from `HTTP(S)_PROXY` in the environment would carry the token off the box, and a redirect could send it to another origin. Both are closed by construction, and tests pin both (M1, M2).

**D7. One new snap option: `ha-api.port`** (integer 1–65535, default 8123, used only under model A). `snapConfigJSON` reads `ha-api` alongside the other four namespaces. *Reason:* the port is not secret, so it belongs in snap config with the rest. The namespace is named after the facility, not after ingress, so W-18 reads the same key.

### When a reload is enough and when a restart is still needed

**D8. In `applyIngress`, `cli.Restart` becomes `reloadOrRestart`. It reloads when every condition below holds, and otherwise restarts as today, printing exactly one line with the reason:**

| # | Condition (checked in this order) | If it fails |
|---|---|---|
| 1 | not `ingress sync --force` | restart, without a reason line (the user asked for it) |
| 2 | this reconcile did not create, recreate or start HA's container, and HA's own reconcile did not error (D8c) | `…; restarting Home Assistant (it was just started; a reload could race its own setup)` |
| 3 | a token is stored | `…; restarting Home Assistant (no HA API token: see "Panel changes without a restart" in the README)` |
| 4 | no marker (D9) | rejected: `…; restarting Home Assistant (the HA API token was rejected on <date>; store a new one with: sudo home-assistant.api-token set)`. Banned: `…; restarting Home Assistant (HA banned this address on <date>: remove it from /config/ip_bans.yaml, restart HA, then run: sudo home-assistant.api-token check)` |
| 5 | the installed hass_ingress manifest version parses and is ≥ 1.4.0 | `…; restarting Home Assistant (hass_ingress <v or "version unknown"> has no verified reload; 1.4.0 or later does)` |
| 6 | `Discover` and `State` succeed and the state is `RUNNING` (D8c) | `…; restarting Home Assistant (Home Assistant is <STATE>, not RUNNING)`, or the row-7 reason for the outcome of these requests. **The markers are written here exactly as in row 7:** a 401 on `State` writes `rejected` and a 403 writes `banned`, so a wrong or revoked token is caught by the readiness request before the service call is ever sent |
| 7 | `CallService("ingress", "reload")` answers 2xx | the reason by outcome: <br>• 400 → `ingress.reload is not available yet (hass_ingress not loaded)` <br>• 401 → `the HA API token was rejected (401); store a new one with: sudo home-assistant.api-token set`, and a `rejected` marker is written <br>• 403 → `HA has banned this address (403); remove it from /config/ip_bans.yaml and restart HA`, and a `banned` marker is written <br>• 503 → `Home Assistant is stopping` <br>• timeout, refused or not-HTTP → `Home Assistant API not reachable (<short Go error>)` <br>• anything else → `Home Assistant answered <code>` |

**D8-result. `applyIngress` returns a three-state result, `ingressNone`, `ingressReloaded` or `ingressRestarted` (review 4).** It replaces `restarted bool`. On success it prints `Reloaded <n> ingress panel(s) without restarting Home Assistant.` and returns `ingressReloaded`. `runIngress` prints «panels unchanged; Home Assistant not restarted» only for `ingressNone` (today `ingress.go:47-48` prints it for every false). `reconcileSet` takes no new action on the result: the reload or restart message has already been printed. HA's reconcile result from `reconcile.Set` (its action and its error) is passed into `applyIngress` for row 2. `ingress sync` passes `none`, since it does not reconcile.

*Reason:* each row is a case the facts above show a reload cannot be trusted to handle:
- Row 1: `--force` is the repair hatch (W-13 D7), for when the sidebar does not match the file, possibly because a reload did not take. It must stay a real restart.
- Rows 2 and 6: see D8c.
- Row 4: see D9.
- Row 5: 1.4.0 is the only version whose `reload_config` was read. An older version, or a manifest that cannot be read, falls back to the behaviour known to work. Newer versions (the Marketplace) are trusted to keep the service's contract, with row 7 and `--force` as the safety net.
- Row 7, 400: the integration is not loaded. That is the first-panel case: the include line was just added, and no config entry exists yet. Only a restart loads it.
- Row 7, 401 vs 403: they need different repairs. A new token fixes a 401, but not a 403: a ban blocks every request from the address, whatever the token (`ban.py:84-88`).

**D8a. The include line needs no special case.** A reload re-reads `configuration.yaml` from disk (fact above). When hass_ingress is already loaded (through its config entry), a freshly added `ingress: !include snap-ingress.yaml` is applied by the reload. When it is not loaded, the service is missing and row 7 (400) restarts. The «Added the ingress include» path therefore goes through `reloadOrRestart` like a panel change. *Reason:* `has_service` is the exact test for «is the integration loaded», answered by HA itself and without a separate probe. Guessing from files (config entry present? key present at boot?) could go wrong where HA does not.

**D8b. UI and agent mode are not special cases either.** A reload in those modes ignores the YAML, and so does a restart. The existing mode warning (`ingressmode.go`) already tells the user, and the reload at least spares them a useless restart. *Reason:* same outcome as today, minus the outage.

**D8c. Reload only into a settled HA; otherwise restart. No retry, no wait.** Two guards close the boot race (review 9, from code). Each one alone would leave a gap:
- **Row 2.** When this same reconcile created, recreated or started HA's container, the launcher restarts as today, without calling HA. This happens when the pre-swap write failed or HA was stopped. **An HA reconcile that returned an error counts as «just started» too** (review round 2): the container may be half-created or restarting, so the panel change restarts.
- **Row 6.** Before the reload, an authenticated `GET /api/config` must report `state: RUNNING`. Every other state restarts. This covers an HA that docker's restart policy brought up at boot while the daemon was reconciling (reconcile then reports `none`), and an `ingress sync` typed during a boot.

`RUNNING` comes after integration setup, verified in HA 2026.12.2:
- `runner.py` runs `bootstrap.async_setup_hass` (integration setup) before `hass.async_run()` (`runner.py:248-256`).
- `async_start` then sets `STARTING`, waits for the tracked tasks and startup jobs (with timeouts), and only then sets `RUNNING` (`core.py:568-626`).

So hass_ingress's `async_setup_entry` has had its turn by then. The residual case is a setup that HA's bootstrap timed out and left running in the background. It would need a hass_ingress setup slower than HA's setup timeouts, which this YAML-only setup does not come near.

There is one attempt and no retry loop: any failure restarts.

*Reason:*
- A restart is always correct, so «not sure» goes to the restart.
- Row 2 is free and deterministic, because `reconcileSet` already holds HA's action.
- Row 6 costs one small request, which also proves the token before the admin call.
- A retry loop would delay the daemon's start and add timing to the tests for little gain.

The race is not reproduced on a device. The design is safe whether or not it happens (the brief's option).

### Rejection, fallback and HA's ban counter

**D9. A 401 or a 403 writes a marker (`$SNAP_COMMON/ha-api/marker`: the kind (`rejected` for 401, `banned` for 403), the status and the time; no token data). While it exists, no automatic path (reconcile, daemon, `ingress sync`) sends the token; only a user's explicit `api-token check` does.** `api-token set` and `unset` clear either kind. A successful `api-token check` clears `banned` only. The user runs it after removing the ban, as row 4's line says. It cannot clear `rejected`: `GET /api/config` succeeds for a non-admin token, and clearing on it would allow a second 401 per token. *Reason:* a 403 is a ban, which a new token does not lift (review 2). The marker still stops the launcher from sending requests into a ban on every panel change, and the user gets the right repair. For a 401: every 401 raises HA's «Login attempt failed» notification. With `login_attempts_threshold` set, HA bans the caller's address: 127.0.0.1 under model A, the docker bridge gateway under model B. A revoked token tried on every panel change would end in a ban that also locks out W-18's health probe and anything else local. The marker limits each stored token to one failed attempt. A non-admin token also gets 401 (fact above) and is handled the same way. The README says to create the token as an admin user.

**D10. A fallback restart behaves exactly as today:** the same `docker restart`, the same error handling, and the same «warning, never failure» for reconcile callers (`main.go:328-332`). The added reason line goes to the same writer as the other ingress messages: the journal for the daemon, stderr for the CLI. *Reason:* the wish's own words: opt-in, with today's behaviour as the fallback.

### Documentation

**D11. A README section «Panel changes without a restart (optional HA API token)»** covering:
- What it does, with today's restart as the default.
- How to set it up:
  - Create a dedicated HA user with admin rights. This is recommended, so the token can be revoked and recognised in HA's logbook on its own.
  - Create a long-lived access token on that user's Profile → Security page.
  - Run `sudo home-assistant.api-token set`, then `sudo home-assistant.api-token check`. Every `api-token` subcommand needs sudo (D2a). `check` cannot prove admin rights; the first panel change does.
- `ha-api.port` for a custom `server_port` under model A.
- **The security trade-off.** An admin token gives full control of HA: its configuration, its users, every entity, and anything an admin can trigger. It is stored root-only on the host, and root there already controls HA's `/config` and docker. What the token adds is reach:
  - It is in `snap save` snapshots and in any backup of `/var/snap/home-assistant/common`.
  - It is in the **automatic snapshot snapd takes on `snap remove`**, which snapd keeps for its automatic-snapshot retention (31 days by default) unless the user runs `snap remove --purge` (review 10).
  - It is valid until revoked in HA.
  - It is sent over loopback without TLS verification.
- How to revoke it: delete the token in HA, then run `sudo home-assistant.api-token unset`.
- Never put it in `snap set`. The launcher rejects it (D2b), but the value has then already been in your shell history and in snapd's change data. If you ever did, revoke that token in HA and create a new one.
- What the two markers mean and how to clear them:
  - `rejected`: run `api-token set` with a valid admin token.
  - `banned`: remove the address from `/config/ip_bans.yaml`, restart HA, then run `sudo home-assistant.api-token check`.
  - `check` still sends the token while a `rejected` marker is set. Each check with a token HA rejects counts as one more failed login (and one more «Login attempt failed» notification), so do not loop it.

`README.md:25` is corrected: HA restarts on panel changes unless a token is set. *Reason:* the trade-off is Joachim's call per box, and the README is where a user makes it.

### Scope

**D12. Not in W-15 (controller ruling on review finding 1, 2026-12-15).** W-15 builds only the reusable HA API facility (the token store and the client, D3) and the ingress reload. It does **not** wire any notification.

Wiring W-18's result notification on top of this facility is a follow-up tracked on W-18. It is done after both W-15 and W-18 are merged. W-18's approved spec stays as it is.

Also not in W-15:
- Pointing W-18's health probe at `ha-api.port` (for the same W-18 follow-up).
- A reload after `install` (an integration install needs a restart).
- Any change to `preSwapIngress`.

*Reason:* the controller's ruling. W-15 cannot wire a notification while W-18 is unmerged, and the brief's scope is the reload.

## Test cases (for the plan's TDD tasks)

- **T1 Token store** (`internal/haapi`, temp dir):
  - `SaveToken` creates the directory with mode 0700 and the file with 0600, and writes atomically. A failed write leaves the old token intact (fake rename failure).
  - `LoadToken` round-trips and trims. It reports ENOENT as «not set» and EACCES as a distinct permission error.
  - The format check rejects empty input, two segments, a newline, a space, non-ASCII and more than 4096 bytes. None of those error strings contains the input.
  - Reading stdin stops at 4097 bytes: a fake reader that never ends is cut off and rejected.
  - `RemoveToken` is idempotent.
  - `SaveToken` clears either marker kind.
- **T2 Client** (`httptest`):
  - The service call is `POST /api/services/ingress/reload` with `Authorization: Bearer <tok>` and JSON content type. `State` is `GET /api/config` and parses `state`.
  - The outcome is classified for 200, 400, 401, **403 (banned, distinct from 401)**, 500 and 503, for a server that sleeps past the timeout, and for a refused port.
  - A 302 is not followed (the target server records no hit).
  - With `HTTP_PROXY`/`HTTPS_PROXY` pointed at a recording server, that server receives nothing.
  - Discovery:
    - Against a TLS server with a self-signed certificate: plain fails as not-HTTP, https succeeds, and only then is the token sent (the plain-HTTP server sees no `Authorization`).
    - A refused port does **not** try https.
    - A plain answer of 404 does **not** try https.
    - A server that accepts the connection and never answers is abandoned after the 5 s discovery timeout (fake clock or a short injected timeout).
  - **Sentinel scan:** across every case, the token string is absent from every error and outcome text.
- **T3 Decision** (pure). `reloadDecision(force, haAction, tokenState, marker, manifestVersion)` is checked for:
  - force;
  - HA action `created`, `recreated` and `started` (restart), an HA reconcile error (restart) versus `none` without error (go on);
  - no token;
  - each marker kind;
  - version 1.3.2, 1.4.0, 1.5.0b1, `""` and garbage.

  Each case gives the reload or the restart, with the D8 reason text. A second table, for the HA state after `State`, covers `RUNNING` (reload) and `STARTING`, `STOPPING`, `NOT_RUNNING` (restart).
- **T4 Wiring** (`applyIngress` with a fake docker runner and a fake HA client):
  - Success → no `docker restart`, the success line, result `ingressReloaded`, and `runIngress` prints **no** «panels unchanged» line.
  - Nothing changed → result `ingressNone` and the «panels unchanged» line.
  - Each failure row → exactly one `docker restart`, exactly one reason line, and result `ingressRestarted`.
  - 401 → a `rejected` marker, and the next call sends no request.
  - 403 → a `banned` marker with the ip_bans line, and the next call sends no request.
  - `State` answers `STARTING` → restart, and no service call is sent.
  - `State` answers 401 → restart, a `rejected` marker is written and no service call is sent; the next call sends no request at all. `State` answers 403 → the same with a `banned` marker.
  - HA action `created`, or HA's reconcile errored → restart, and no request is sent at all.
  - `--force` → restart, and the client is not called.
  - The include-only path is routed through `reloadOrRestart`.
  - `preSwapIngress` never calls the client.
- **T5 Config:**
  - `ha-api.port` parses numbers and strings, rejects 0, 65536 and `abc`, and defaults to 8123.
  - Under model B with a port other than 8123, `validate` warns.
  - `ha-api.token` (and any other `ha-api.*` key) makes `validate` fail with the D2b text, which does not contain the value.
  - `snapConfigJSON` asks for the `ha-api` namespace.
- **T6 Snap recipe** (`snapcraft_test.go`):
  - daemon, reconcile, update, rollback and ingress plug `network` and `docker`.
  - `api-token` plugs `network` only.
  - install, backup, check-config and cli have no `network`.
- **T7 `api-token` command:**
  - `set` from a pipe stores the token.
  - `status` output contains no byte sequence of four or more characters from the token.
  - `unset` then `status` gives `not set`.
  - Every subcommand run with a non-zero effective uid, or against a 0700 directory it cannot enter, fails with `api-token needs root: run it with sudo` and exit 1. In particular `status` never prints `not set` in that case.
  - `check` prints `valid (… admin rights not checked …)` on 200. It clears a `banned` marker and keeps a `rejected` one.
  - The command runs without docker connected.

## Mutation targets (each must turn a test red)

- **M1** The transport uses `http.ProxyFromEnvironment` → T2 proxy case.
- **M2** Redirects are followed → T2 302 case.
- **M3** An error wraps the request or the header (`fmt.Errorf("%v", req)`) → T2 sentinel scan.
- **M4** A 401 does not write the marker → T4.
- **M5** A marker present is ignored → T3, T4.
- **M6** `--force` tries the reload → T4.
- **M7** The version gate uses `>` instead of `>=` (1.4.0 refused) → T3.
- **M8** 400 is treated as success → T2, T4 (stale sidebar: an anti-goal).
- **M9** A timeout does not restart → T4.
- **M10** The token file is written with 0644, or the directory with 0755 → T1.
- **M11** `validate` accepts `ha-api.token` → T5.
- **M12** The token is sent during discovery → T2 TLS case.
- **M13** `status` prints the token's last four characters → T7.
- **M14** 403 is classified as `rejected` (or its line tells the user to store a new token) → T2, T4.
- **M15** `runIngress` prints «panels unchanged» for `ingressReloaded` (the old `!restarted` test) → T4.
- **M16** `status` maps EACCES to `not set`, or the root check is dropped → T7.
- **M17** HA action `created`/`started` does not force the restart → T3, T4.
- **M18** `STARTING` is accepted as ready → T3, T4.
- **M19** Discovery has no timeout, or tries https after a refused connection → T2.
- **M20** `check` clears a `rejected` marker on 200 → T7.
- **M21** A 401 or 403 on the `State` request restarts without writing the marker → T4 (S7 depends on it).
- **M22** An HA reconcile error is treated as «not started» → T3, T4.

## Device acceptance on lav918

The agent runs the steps tagged Agent, as root through `sudo` where a command needs it. No step prints the token. Where a step reads a root-only file, the whole command runs under `sudo sh -c '…'`, so the redirect happens as root too. HA's panels and entity states are read with the agent's **own** HA access (the HA-LAV918 MCP server), never with the stored token.

lav918's network model is not assumed (the review could not verify it, and this spec does not SSH). S1 reads it first, and the steps that depend on it say both cases.

- **S1** Agent:
  - Record `sudo snap get home-assistant docker.network`: unset or `host` = model A; `ha-addons` = model B.
  - With no token stored, add a test panel: `sudo snap set home-assistant ingress.w15test.url=http://localhost:8091 ingress.w15test.title=W15`.
  - HA's `State.StartedAt` changes (a restart, as today), and the daemon journal shows the D8 line `(no HA API token: …)`.
  - `sudo snap get -d home-assistant` contains no `ha-api` key.
- **S2** Agent: `sudo snap set home-assistant ha-api.token=not-a-real-token` fails, with an error naming `home-assistant.api-token set` and not containing `not-a-real-token`. `sudo snap get home-assistant ha-api` then answers that the option is not set.
- **S3** Him: in HA on lav918, create a dedicated admin user (or use an existing admin), create a long-lived access token on its Profile → Security page, and store it over SSH with `sudo home-assistant.api-token set` (hidden prompt). This needs his HA login and his YubiKey touch for SSH.
- **S4** Agent:
  - `sudo home-assistant.api-token status` says `set`, and `sudo home-assistant.api-token check` says `valid (state RUNNING; admin rights not checked …)`.
  - `home-assistant.api-token status` **without** sudo fails with `api-token needs root`.
  - `sudo stat -c '%a %U' /var/snap/home-assistant/common/ha-api /var/snap/home-assistant/common/ha-api/token` gives `700 root` and `600 root`.
  - `sudo sh -c 'journalctl -u snap.home-assistant.daemon --since "<S3 time>" | grep -cF -f /var/snap/home-assistant/common/ha-api/token'` prints `0`, and so does `sudo sh -c 'snap get -d home-assistant | grep -cF -f /var/snap/home-assistant/common/ha-api/token'`. A count of 0 makes grep exit 1, which is expected here.
- **S5** Agent: remove the test panel (`sudo snap unset home-assistant ingress.w15test`), then add it back as in S1.
  - Both times the daemon journal shows `Reloaded … without restarting Home Assistant`, and `StartedAt` is unchanged.
  - Through the agent's own HA access, the sidebar panel `w15test` is present after the add and absent after the remove (websocket `get_panels`, or the frontend panel list).
  - A Z-Wave entity is never `unavailable` across both changes (the agent's own HA access, the entity's history).
- **S6** Agent: `sudo home-assistant.ingress sync --force` still restarts HA (`StartedAt` changes).
- **S7** Agent: test the rejected-token path.
  - Copy the token aside as root: `sudo cp -p /var/snap/home-assistant/common/ha-api/token /root/w15-token.bak` (no output).
  - Store a well-formed but wrong token: `printf 'aaa.bbb.ccc' | sudo home-assistant.api-token set`. Then change a panel.
  - Expect exactly one restart and one journal line with `rejected (401)`. `sudo home-assistant.api-token status` shows the `rejected` marker.
  - A second panel change restarts with the «was rejected» line.
  - HA's log since the step began holds exactly **one** new `Login attempt or request with invalid authentication from` line. Its source address is `127.0.0.1` under model A, or the `ha-addons` bridge gateway under model B (`docker network inspect ha-addons -f '{{(index .IPAM.Config 0).Gateway}}'`).
  - Restore: `sudo sh -c 'home-assistant.api-token set < /root/w15-token.bak && rm /root/w15-token.bak'`. Then dismiss HA's «Login attempt failed» notification with the agent's own HA access.
  - `sudo home-assistant.api-token check` says `valid`.
- **S8** Agent:
  - Copy the token aside as in S7, then run `sudo home-assistant.api-token unset`.
  - The next panel change restarts with the «no HA API token» line.
  - Restore the token as in S7, unless Joachim has asked for it removed (then delete the copy with `sudo rm /root/w15-token.bak`).
  - Remove the test panel. The last change reloads if the token is restored, and restarts if not.

## Risks

- **Token at rest.** Root can read the token, and so can `snap save` snapshots, the automatic snapshot on `snap remove`, and host backups of `/var/snap` (lav918's device backups included). *Mitigation:* the README trade-off (D11), a dedicated revocable user, `unset`. Backups are already secret material (they hold HA's `/config`).
- **Loopback squatting.** Under model A, a local non-root process that binds 127.0.0.1:<port> while HA is down could receive the token. *Mitigation:* the call is made only after `preflightContainer` found HA's container running and the unauthenticated discovery answered. A squatter that answers 200 to `/manifest.json` still gets the token. Accepted: a local process on the box is inside the trust boundary of a single-user Pi, and HA's own default (plain HTTP on 8123) has the same exposure for every login.
- **The boot race (review 9).** Closed by D8c's two guards, and not reproduced on a device. The residual case, a hass_ingress setup that outlives HA's bootstrap timeouts, gives a stale sidebar until the next change or `ingress sync --force`.
- **A future hass_ingress changes what `reload` does** (still 200, YAML not re-read). The sidebar goes stale with no error. *Mitigation:* `ingress sync --force`. On a pin bump, step 4 of the pin checklist (`hassingress.go:56-63`) gets a line: re-read `reload_config` before raising the version gate's floor.
- **HA bound to a non-loopback `server_host`**, or a model B box with a custom port. The call always fails and the box restarts as today. Correct, but no gain. README note.
- **The daemon's worst-case delay** grows by up to 45 s (D6) when HA hangs instead of refusing. That happens only with a token stored and a real panel change.
- **Merge with W-18** (`feat/auto-update`). Both add `network` to `snapcraft.yaml` and a command to `run()`'s dispatch, and both read `$SNAP_COMMON`. Whichever merges second adapts its side (user rule 7). If W-18 lands first, `ingress sync` and `api-token set` fall under its lock (W-18 D17). `api-token` is docker-free and should be added to W-18's no-lock list.

## Left to the builder

The names inside `internal/haapi`; the exact wording of the lines (each must carry the reason given in D8); how the HA client is injected for T4 (an interface on `applyIngress` or a package-level var); the no-echo prompt helper.

## Open questions

None for Joachim. D12 records the controller's ruling on review finding 1.

## Review round 1 (spec review of fdeac99, slot 2: approve with changes)

| # | Finding | D-number | Change |
|---|---|---|---|
| 1 | Neither W-15 nor W-18 owns the HA notification | D3, D12 | Controller ruling recorded in D12: W-15 wires none; the wiring is a W-18 follow-up after both merge; W-18's spec is unchanged |
| 2 | A 403 is a banned IP, not a bad token | D8 rows 4 and 7, D9, D11 | Its own `banned` marker and line naming `/config/ip_bans.yaml`; `check` clears it after an unban; T2, T4, T7; M14 |
| 3 | `status`/`check` without sudo would lie | D2a, D11 | All subcommands require root; EACCES is distinct from ENOENT; S4 uses sudo and checks the non-root failure; T1, T7; M16 |
| 4 | A reload would print «panels unchanged; not restarted» | D8-result | Three-state result; `runIngress` prints the line only for `ingressNone`; T4; M15 |
| 5 | The rejected `snap set` value still leaks to history and state.json | D2b, D11 | Verified in snapd source: no commit on hook failure, but the patch stays in the task; README: revoke the token if you did this |
| 6 | S7 checks the notification title; the redirect runs as non-root; the source IP depends on the model | S1, S7, S8 | Log line text, the source per model, `sudo sh -c` for every root-only read |
| 7 | Discovery has no timeout and an undefined https trigger | D6 | 5 s per attempt, https only for accepted-but-not-HTTP; worst case 45 s; T2; M19 |
| 8 | `check` says «valid» for a non-admin token | D2a, D9 | It says «admin rights not checked»; a 200 never clears `rejected`; M20 |
| 9 | A reload races hass_ingress's own setup at boot | D8 rows 2 and 6, D8c | Restart when this reconcile created or started HA, and reload only when `/api/config` says RUNNING (cited from HA source); T3, T4; M17, M18 |
| 10 | The `snap remove` auto-snapshot holds the token | D11, Risks | README and Risks name it |
| 11 | Unbounded stdin read; wrong ingressmode.go lines | D2a, facts | 4097-byte LimitReader (T1); cites `ingressmode.go:15-18` |
| U1 | lav918 model A or B not verified | S1, S7 | Not assumed: S1 reads `docker.network`; S7 says both source addresses |
| U2 | snapd keeping a rejected set | D2b | Verified in snapd source (`hooks.go:194-202`, `hookmgr.go:510-537`, `configstate.go:125`) |
| U3 | HA's listen timing during boot | D8c | Made safe regardless (two guards); RUNNING's ordering verified in `runner.py`/`core.py` |
| A | S5's checks must use the agent's own HA access | acceptance preamble, S5 | Via the HA-LAV918 MCP server, never the stored token |

## Review round 2 (re-review of 9e0cf53, slot 2: approve with changes)

| Item | Change |
|---|---|
| A: a 401/403 on the readiness request must write the marker | D8 row 6 writes `rejected`/`banned` exactly as row 7; T4 case; M21 |
| B: the card's acceptance steps are stale | The spec's S1–S8 were reported to the card again (report of this round) |
| Nit: an HA reconcile that errored | Counts as «just started» (D8 row 2, D8c); T3/T4; M22 |
| Nit: README on `check` with a rejected marker | D2a and D11 say `check` still sends the token then, one failed login each |
