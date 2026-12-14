# Opt-in panel reload without an HA restart (`ingress.reload` via an HA API token)

**Date:** 2026-12-15
**Wish:** W-15 (Chim). **Classification: bounded.** One new launcher package (`internal/haapi`: a token store and a loopback HA REST client), one new docker-free subcommand and snap app (`api-token`), one new config namespace (`ha-api`, one key), and one change in `applyIngress`: try `ingress.reload` before `docker restart`. It adds the `network` plug, which auto-connects, so no store review is needed.
**Status:** Draft for review.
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
- Before the restart, `applyIngress` already warns when hass_ingress is missing or not in YAML mode (`ingress.go:68-76`, `cmd/launcher/ingressmode.go:11-14`, `internal/ingress/mode.go:26`).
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
- So in YAML mode a reload applies exactly what a restart would. In UI or agent mode it ignores the YAML, and so does a restart; the existing mode warning covers that case.

### Home Assistant 2026.12.2 (lav918's version; source read from the `2026.12.2` tag)

- `async_integration_yaml_config` re-reads the whole `configuration.yaml` from disk, `!include`s included (`helpers/reload.py:165-173`). **An include line added after boot is therefore picked up by a reload, provided the integration is already loaded.**
- `POST /api/services/{domain}/{service}` answers **400** when the service is not registered (`components/api/__init__.py:407-408`, `has_service` is checked before the call). It answers **401** when the caller is not an admin: `_async_admin_handler` raises `Unauthorized` (`helpers/service.py:1008-1013`), and the view wrapper maps that to `HTTPUnauthorized` (`helpers/http.py:106-107`). It also answers 401 for an invalid or revoked token (`helpers/http.py:62-80`), and **503** while HA is stopping (`helpers/http.py:57-58`). The call is `blocking=True` and shielded from a dropped connection (`api/__init__.py:443-456`).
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

**D2a. Only one command writes the token: `sudo home-assistant.api-token set`, which reads it from stdin.** When stdin is a terminal it prompts with echo off (`charmbracelet/x/term`, already an indirect dependency in `go.mod`). Otherwise it reads stdin to EOF (`… set < file`). Surrounding whitespace is trimmed. The token must match `^[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+$` (a JWT, which is what HA's long-lived tokens are) and be at most 4096 bytes. A token that fails is rejected with a message that never quotes the input. A token that passes is stored, and any rejected marker is cleared (D9). The other subcommands:
- `unset` deletes the token and the marker. It is idempotent.
- `status` prints `not set`, or `set (stored <date>)`, plus the rejected marker if there is one. It prints no part of the token: no prefix, suffix, length or hash.
- `check` sends one authenticated `GET /api/` (D6) and reports `valid`, `rejected (401)` or `unreachable (<reason>)`.
*Reason:* stdin keeps the token out of argv, shell history and `ps`. Validating the format catches a wrong paste, and blocks a value with a newline in it, before the value reaches an HTTP header.

**D2b. The launcher refuses a token in snap config.** `snapConfigJSON` also reads the `ha-api` namespace (D7). `validate` rejects every `ha-api.*` key other than `ha-api.port`, with: `ha-api.<key> is not a snap option; store the HA token with: sudo home-assistant.api-token set (see README)`. The message never contains the value. Because the configure hook runs `validate` first, snapd rejects the whole `snap set` and stores nothing. *Reason:* the wish's original idea was `snap set … ha.token=…`, and people will try it. Rejecting it in the hook means the token never lands in snapd's state. (A key in a namespace the launcher does not read, such as `ha.token`, cannot be caught. The README names the right command and says not to do that.)

**D2c. The token is never logged and never placed in an argument list.** It is read only by `haapi.LoadToken` and used only in the `Authorization: Bearer` header of D6's requests. The client's errors are built from the HTTP status or the Go error. Go's `url.Error` carries the method and URL and never the headers. The client never formats the request. A test sends every outcome of D8 with a sentinel token and asserts that the sentinel appears in no error, log line or status output (T2, M3).

### A reusable facility for W-18

**D3. The token store and the HA client form a generic "HA API access" facility in a new package `internal/haapi`. W-15 uses one call from it.** The package offers:
- `LoadToken(dir)`, `SaveToken(dir, tok)` and `RemoveToken(dir)`.
- `MarkRejected(dir, status, at)`, `Rejected(dir)` and the marker clearing.
- `NewClient(port, token, opts)`, with `Discover(ctx)` (D6) and `CallService(ctx, domain, service string, data any) Outcome`.

Nothing in it is specific to ingress. *Reason:* W-18 D22 plans to raise an HA persistent notification after an auto-update result other than «up to date» once a token exists. `persistent_notification.create` is an ordinary service, reached by the same `CallService`, the same token and the same rejected marker. Building the facility generically now costs nothing extra. W-15 delivers only the ingress reload; W-18 (or its follow-up) wires the notification.

### Where to call

**D4. The client calls only `127.0.0.1`, from the host network namespace, on HA's port: under model A `ha-api.port` (default 8123); under model B always 8123, the port the snap publishes.** Any port other than 8123 under model B gets a `validate` warning that it is ignored there. *Reason:* the token never leaves the host, whatever the user sets. Under model A HA shares the host network, so a custom `http: server_port` is reachable at `127.0.0.1:<port>`. The snap cannot know that port without parsing the user's YAML (possibly split over `!include` files and packages), so an explicit option with the HA default is simpler and testable. Under model B the snap itself publishes `8123:8123` (`dockerargs.go:53`), so HA is on host 8123 or not reachable from the host at all. An HA bound to a non-loopback `server_host` does not answer on 127.0.0.1. The call then fails and D8 falls back to the restart, which is correct but costs one restart per change (README, Risks).

**D5. `network` is added to the plugs of every app that can reach `applyIngress` (daemon, reconcile, update, rollback, ingress) and of the new `api-token` app.** `api-token` plugs `network` only: it needs no docker, and `run()` dispatches it before `requireDocker`, as it does `validate`. *Reason:* strict confinement denies TCP without the plug. `network` auto-connects, so this adds nothing to the store review (W-18 D4 relies on the same). `install`, `backup`, `check-config` and `cli` never reload and keep `docker` only.

**D6. Scheme discovery uses no credentials. TLS is accepted without verification on loopback only. Redirects are never followed and proxies are never used.** `Discover` sends an unauthenticated `GET /manifest.json` over `http://`. If that fails at the TLS/protocol level, it tries `https://`. The first answer of 200 fixes the scheme for the call. Only then is the authenticated request sent, with a 30 s timeout. `CallService` is a `POST /api/services/<domain>/<service>` with `Content-Type: application/json` and the JSON body (empty when `data` is nil). The client's transport has:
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
| 2 | a token is stored | `…; restarting Home Assistant (no HA API token: see "Panel changes without a restart" in the README)` |
| 3 | no rejected marker (D9) | `…; restarting Home Assistant (the HA API token was rejected on <date>; store a new one with: sudo home-assistant.api-token set)` |
| 4 | the installed hass_ingress manifest version parses and is ≥ 1.4.0 | `…; restarting Home Assistant (hass_ingress <v or "version unknown"> has no verified reload; 1.4.0 or later does)` |
| 5 | `CallService("ingress", "reload")` answers 2xx | the reason by outcome: 400 → `ingress.reload is not available yet (hass_ingress not loaded)`; 401/403 → `the HA API token was rejected (401)` and the marker is written; 503 → `Home Assistant is stopping`; timeout, refused or TLS failure → `Home Assistant API not reachable (<short Go error>)`; anything else → `Home Assistant answered <code>` |

On success it prints `Reloaded <n> ingress panel(s) without restarting Home Assistant.` and `applyIngress` returns `restarted=false`. `ingress sync` then prints nothing more: the existing «panels unchanged» line is printed only when neither a reload nor a restart happened. *Reason:* each row is a case the facts above show a reload cannot be trusted to handle:
- Row 1: `--force` is the repair hatch (W-13 D7), for when the sidebar does not match the file, possibly because a reload did not take. It must stay a real restart.
- Row 4: 1.4.0 is the only version whose `reload_config` was read. An older version, or a manifest that cannot be read, falls back to the behaviour known to work. Newer versions (the Marketplace) are trusted to keep the service's contract, with row 5 and `--force` as the safety net.
- Row 5, 400: the integration is not loaded. That is the first-panel case: the include line was just added, and no config entry exists yet. Only a restart loads it.

**D8a. The include line needs no special case.** A reload re-reads `configuration.yaml` from disk (fact above). When hass_ingress is already loaded (through its config entry), a freshly added `ingress: !include snap-ingress.yaml` is applied by the reload. When it is not loaded, the service is missing and row 5 (400) restarts. The «Added the ingress include» path therefore goes through `reloadOrRestart` like a panel change. *Reason:* `has_service` is the exact test for «is the integration loaded», answered by HA itself and without a separate probe. Guessing from files (config entry present? key present at boot?) could go wrong where HA does not.

**D8b. UI and agent mode are not special cases either.** A reload in those modes ignores the YAML, and so does a restart. The existing mode warning (`ingressmode.go`) already tells the user, and the reload at least spares them a useless restart. *Reason:* same outcome as today, minus the outage.

**D8c. No retry, no wait.** One attempt; any failure restarts. *Reason:* an HA that is not answering at this moment (still booting after a recreate whose pre-swap write failed, or stopping) is exactly the case today's restart handles. A retry loop would delay the daemon's start and add timing to the tests for little gain.

### Rejection, fallback and HA's ban counter

**D9. A 401 or 403 writes a rejected marker (`$SNAP_COMMON/ha-api/rejected`: the status and the time, no token data). While it exists, no client sends the token.** Only `api-token set` and `unset` clear it. *Reason:* every 401 raises HA's «Login attempt failed» notification. With `login_attempts_threshold` set, HA bans the caller's address: 127.0.0.1 under model A, the docker bridge gateway under model B. A revoked token tried on every panel change would end in a ban that also locks out W-18's health probe and anything else local. The marker limits each stored token to one failed attempt. A non-admin token also gets 401 (fact above) and is handled the same way. The README says to create the token as an admin user.

**D10. A fallback restart behaves exactly as today:** the same `docker restart`, the same error handling, and the same «warning, never failure» for reconcile callers (`main.go:328-332`). The added reason line goes to the same writer as the other ingress messages: the journal for the daemon, stderr for the CLI. *Reason:* the wish's own words: opt-in, with today's behaviour as the fallback.

### Documentation

**D11. A README section «Panel changes without a restart (optional HA API token)»** covering:
- What it does, with today's restart as the default.
- How to set it up: create a dedicated HA user with admin rights (recommended, so the token can be revoked and recognised in HA's logbook on its own), create a long-lived access token on that user's Profile → Security page, then `sudo home-assistant.api-token set` and `home-assistant.api-token check`.
- `ha-api.port` for a custom `server_port` under model A.
- **The security trade-off.** An admin token gives full control of HA: its configuration, its users, every entity, and anything an admin can trigger. It is stored root-only on the host, and root there already controls HA's `/config` and docker. What the token adds is reach: it is in `snap save` snapshots and in any backup of `/var/snap/home-assistant/common`; it is valid until revoked in HA; and it is sent over loopback without TLS verification.
- How to revoke it: delete the token in HA, then run `sudo home-assistant.api-token unset`.
- Never put it in `snap set`.

`README.md:25` is corrected: HA restarts on panel changes unless a token is set. *Reason:* the trade-off is Joachim's call per box, and the README is where a user makes it.

### Scope

**D12. Not in W-15:**
- W-18's notification (D3 makes it possible).
- Pointing W-18's health probe at `ha-api.port` (follow-up for W-18).
- A reload after `install` (an integration install needs a restart).
- Any change to `preSwapIngress`.

*Reason:* the brief's scope is the reload.

## Test cases (for the plan's TDD tasks)

- **T1 Token store** (`internal/haapi`, temp dir): `SaveToken` creates the directory with mode 0700 and the file with 0600 and writes atomically. A failed write leaves the old token intact (fake rename failure). `LoadToken` round-trips and trims. The format check rejects empty input, two segments, a newline, a space, non-ASCII and more than 4096 bytes, and none of those error strings contains the input. `RemoveToken` is idempotent. `SaveToken` clears the rejected marker.
- **T2 Client** (`httptest`):
  - The request is `POST /api/services/ingress/reload` with `Authorization: Bearer <tok>` and JSON content type.
  - The outcome is classified for 200, 400, 401, 403, 500 and 503, for a server that sleeps past the timeout, and for a refused port.
  - A 302 is not followed (the target server records no hit).
  - With `HTTP_PROXY`/`HTTPS_PROXY` pointed at a recording server, that server receives nothing.
  - Discovery against a TLS server with a self-signed certificate: plain fails, https succeeds, and only then is the token sent (the plain-HTTP server sees no `Authorization`).
  - **Sentinel scan:** across every case, the token string is absent from every error and outcome text.
- **T3 Decision** (pure): `reloadDecision(force, tokenState, markerState, manifestVersion)` for force; no token; marker present; version 1.3.2, 1.4.0, 1.5.0b1, `""`, and garbage. Each case gives the reload or the restart, with the D8 reason text.
- **T4 Wiring** (`applyIngress` with a fake docker runner and a fake reloader):
  - Success → no `docker restart`, the success line, `restarted=false`.
  - Each failure row → exactly one `docker restart` and exactly one reason line.
  - 401 → marker written, and the next call sends no request.
  - `--force` → restart, and the reloader is not called.
  - The include-only path is routed through `reloadOrRestart`.
  - `preSwapIngress` never calls the reloader.
- **T5 Config:** `ha-api.port` parses numbers and strings, rejects 0, 65536 and `abc`, and defaults to 8123. Under model B with a port other than 8123, `validate` warns. `ha-api.token` (and any other `ha-api.*` key) makes `validate` fail with the D2b text, which does not contain the value. `snapConfigJSON` asks for the `ha-api` namespace.
- **T6 Snap recipe** (`snapcraft_test.go`): daemon, reconcile, update, rollback and ingress plug `network` and `docker`. `api-token` plugs `network` only. install, backup, check-config and cli have no `network`.
- **T7 `api-token` command:**
  - `set` from a pipe stores the token.
  - `status` output contains no byte sequence of four or more characters from the token.
  - `unset` then `status` gives `not set`.
  - `set` as a non-root user (an unwritable directory) fails with a «run with sudo» message.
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

## Device acceptance on lav918

The agent runs the steps tagged Agent. No step prints the token. When a step must compare against it, it reads the file as root and prints only a count.

- **S1** Agent: with no token stored, add a test panel (`snap set home-assistant ingress.w15test.url=http://localhost:8091 ingress.w15test.title=W15`). HA's `State.StartedAt` changes (a restart, as today). The journal shows the D8 line `(no HA API token: …)`. `snap get -d home-assistant` contains no `ha-api` token key.
- **S2** Agent: `sudo snap set home-assistant ha-api.token=not-a-real-token` fails, with an error naming `home-assistant.api-token set` and not containing `not-a-real-token`. `snap get home-assistant ha-api` then shows no `token` key.
- **S3** Him: in HA on lav918, create a dedicated admin user (or use an existing admin), create a long-lived access token on its Profile → Security page, and store it over SSH with `sudo home-assistant.api-token set` (hidden prompt). This needs his HA login and his YubiKey touch for SSH.
- **S4** Agent:
  - `home-assistant.api-token status` says `set` and `check` says `valid`.
  - `stat` of the token file shows `0600 root` and of its directory `0700`.
  - `sudo grep -cF -f /var/snap/home-assistant/common/ha-api/token` over `journalctl -u snap.home-assistant.daemon --since <S3>` and over `snap get -d home-assistant` gives 0 for both.
- **S5** Agent: remove the test panel (`snap unset home-assistant ingress.w15test`), then add it back.
  - Both times the journal shows `Reloaded … without restarting Home Assistant` and `StartedAt` is unchanged.
  - HA's websocket `get_panels` lists `w15test` after the add and not after the remove.
  - A Z-Wave entity's `last_changed` shows no `unavailable` across both changes.
- **S6** Agent: `sudo home-assistant.ingress sync --force` still restarts HA (`StartedAt` changes).
- **S7** Agent: test the rejected-token path:
  - Copy the token file aside as root (`cp -p`, no output). Store a well-formed but wrong token with `api-token set`, then change a panel.
  - Exactly one restart, and one journal line with `rejected (401)`. `status` shows the marker.
  - A second panel change restarts with the «was rejected» line, and HA's log holds exactly one new «Login attempt failed» from 127.0.0.1.
  - Restore the copy with `cp -p` and `api-token set < copy`, then remove the copy and dismiss the HA notification. `check` says `valid`.
- **S8** Agent: `sudo home-assistant.api-token unset`; the next panel change restarts with the «no HA API token» line. Re-store the token as in S7's restore step if Joachim wants it kept, then remove the test panel.

## Risks

- **Token at rest.** Root, `snap save` snapshots and host backups of `/var/snap` (lav918's device backups included) can read the token. *Mitigation:* README trade-off (D11), a dedicated revocable user, `unset`. Backups are already secret material (they hold HA's `/config`).
- **Loopback squatting.** Under model A, a local non-root process that binds 127.0.0.1:<port> while HA is down could receive the token. *Mitigation:* the call is made only after `preflightContainer` found HA's container running. Discovery sends no credential, but a squatter that answers 200 to `/manifest.json` passes it. Accepted: a local process on the box is inside the trust boundary of a single-user Pi, and HA's own default (plain HTTP on 8123) has the same exposure for every login.
- **A future hass_ingress changes what `reload` does** (still 200, YAML not re-read). The sidebar goes stale with no error. *Mitigation:* `ingress sync --force`. On a pin bump, step 4 of the pin checklist (`hassingress.go:56-63`) gets a line: re-read `reload_config` before raising the version gate's floor.
- **HA bound to a non-loopback `server_host`**, or a model B box with a custom port. The call always fails and the box restarts as today. Correct, but no gain. README note.
- **Merge with W-18** (`feat/auto-update`). Both add `network` to `snapcraft.yaml` and a command to `run()`'s dispatch, and both read `$SNAP_COMMON`. Whichever merges second adapts its side (user rule 7). If W-18 lands first, `ingress sync` and `api-token set` fall under its lock (W-18 D17). `api-token` is docker-free and should be added to W-18's no-lock list.

## Left to the builder

The names inside `internal/haapi`; the exact wording of the lines (each must carry the reason given in D8); how `reloadOrRestart` is injected for T4 (an interface on `applyIngress` or a package-level var); the no-echo prompt helper.

## Open questions

None for Joachim. Every choice above is a default the wish's own words and the facts settle. He can overrule any D in review.
