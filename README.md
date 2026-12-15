# Home Assistant
[![PR Build Snap](https://github.com/giaever-online-iot/home-assistant/actions/workflows/pr-build-snap.yml/badge.svg?branch=main)](https://github.com/giaever-online-iot/home-assistant/actions/workflows/pr-build-snap.yml)

Open source home automation that puts local control and privacy first. Powered by a worldwide community of tinkerers and DIY enthusiasts.

## Automatic updates

Home Assistant's image is never updated by a snap refresh. Updating is opt-in:

    sudo snap set home-assistant auto-update.enabled=true

| Key | Default | Meaning |
|---|---|---|
| `auto-update.enabled` | `false` | master switch |
| `auto-update.window` | `03:00-05:00` | local `HH:MM-HH:MM` (in `docker.timezone` when set), may wrap midnight, at least 60 minutes long |
| `auto-update.keep` | `3` | how many `auto-update-*` snapshots to keep |

Once a night, inside the window, the snap pulls `image.registry:image.channel` and compares its digest with the running one. When the tag has moved, it stops Home Assistant (up to 120 s), takes a snapshot `auto-update-<timestamp>` of `/config`, recreates Home Assistant on the new image and checks its health: `/manifest.json` must answer 200 within 15 minutes and keep answering through a 2-minute settle, the container must not restart, and the log must not show recovery mode. An unhealthy update is rolled back to that snapshot and the previous image, without the registry. The failed digest is remembered and not retried until the tag moves again. Add-on containers are never touched.

- **Enabling or disabling costs one Home Assistant restart**, like any `snap set`.
- **A version you pinned wins:** with `image.digest` set by you, auto-update does nothing.
- **After a rollback, Home Assistant is held** at the previous digest (`image.digest` is set). It stays held when you turn auto-update off; `sudo home-assistant.update` returns to the channel and clears the auto-update memory.
- **A rollback that is itself unhealthy suspends auto-update.** `sudo home-assistant.update`, or turning auto-update off and on, resumes it.
- **If status shows an unfinished rollback** (Home Assistant is not started until the rollback completes), run `sudo home-assistant.rollback` and nothing else: `update`, `reconcile`, `install` or `ingress sync` would start Home Assistant on a `/config` that may be only partly restored.
- `sudo home-assistant.auto-update status` shows the setting, the next window, the last result, the running digest and any hold (without `sudo` it may lack the running digest). Each night leaves one `auto-update:` line in `snap logs home-assistant.auto-update-timer`.
- `sudo home-assistant.auto-update run` checks now, ignoring the window. For testing only: `--assume-running sha256:<64 hex>` takes the update path on an up-to-date box, and `--simulate-unhealthy` makes the post-update check fail, so the rollback runs.
- There is no notification in Home Assistant or on the phone yet.
- While an update runs, `reconcile`, `update`, `backup`, `rollback`, `install` and `ingress sync` refuse with the name of the running command; try again when it has finished.

## Add-ons

Run add-on containers (network-only) beside Home Assistant, with an optional sidebar panel (requires `home-assistant.install hass-ingress`):

```bash
snap set home-assistant \
  addons.nodered.image=nodered/node-red:latest \
  addons.nodered.ports.ui=1880 \
  addons.nodered.data-dir=/data \
  addons.nodered.ingress.title="Node-RED"
```

Ports bind to 127.0.0.1 by default (reachable through the sidebar only); publish LAN-wide with an explicit ip, e.g. `addons.mqtt.ports.broker=0.0.0.0:1883:1883`. Unsetting an add-on removes its container but keeps its data volume (`ha-addon-<name>-data`).

### Notes

- **Environment variables**: Uppercase names require the JSON-document form: `sudo snap set home-assistant addons.x.environment='{"TZ":"Europe/Oslo"}'`
- **Panels**: An add-on gets a sidebar panel when it has at least one `ingress.*` key, e.g. `addons.nodered.ingress.title="Node-RED"`. An empty map counts as unset, at every level.
- **Include line**: The snap adds `ingress: !include snap-ingress.yaml` to `configuration.yaml` only when `configuration.yaml` exists and is not empty; it never creates it. Until it has content, every reconcile with panels prints a warning and the panels are not loaded.
- **Restarts**: Home Assistant restarts (30–60 s) whenever the panels change, unless an HA API token is stored (see [Panel changes without a restart](#panel-changes-without-a-restart-optional-ha-api-token)). Several add-ons set in **one** `snap set` cost one restart; separate `snap set` calls cost one each. `home-assistant.ingress sync` restarts only when the panels changed or the include line had to be added; `home-assistant.ingress sync --force` always writes the panel file and restarts.
- **Anonymous volumes**: Recreating or removing an add-on deletes its anonymous volumes (`docker rm -v`). Named volumes (`ha-addon-<name>-data`, `homeassistant-config`) and bind mounts are never deleted. An image `VOLUME` that neither `data-dir` nor a `volumes.*` entry covers at exactly that path is anonymous: the reconcile warns about it, and its content is discarded on the next recreate or removal. The same goes for an anonymous `-v /path` in `docker.extra-args`. Volumes orphaned by earlier releases are not cleaned up: list them with `docker volume ls -qf dangling=true`, check each with `docker volume inspect`, and remove only the ones you recognise.
- **Devices**: The `devices.*` namespace is reserved for a later release.
- **Backups**: Add-on volumes are not included in `backup` or `rollback` snapshots.

### Panel changes without a restart (optional HA API token)

By default a panel change restarts Home Assistant (30–60 s). With an HA API token stored, the snap calls hass_ingress's `ingress.reload` service instead (hass_ingress 1.4.0 or later), and the sidebar changes without a restart. Whenever the reload cannot be trusted or fails, the snap restarts Home Assistant as before and logs one line that says why (`snap logs home-assistant.daemon`). A Home Assistant that the same reconcile just started is always restarted, and `home-assistant.ingress sync --force` always restarts.

To set it up:

1. In Home Assistant, create a dedicated user with admin rights. `ingress.reload` is an admin-only service. A dedicated user lets you revoke its token on its own and recognise its actions in the logbook.
2. On that user's Profile → Security page, create a long-lived access token.
3. Store it with `sudo home-assistant.api-token set`, and paste it at the hidden prompt (or pipe it in: `sudo home-assistant.api-token set < file`).
4. Run `sudo home-assistant.api-token check`. `valid` means Home Assistant accepts the token; it cannot prove admin rights. The first panel change does.

Every `home-assistant.api-token` subcommand (`set`, `unset`, `status`, `check`) needs `sudo`.

The snap calls only `127.0.0.1`. Under model A it uses `ha-api.port` (default 8123); set it when Home Assistant's `http: server_port` is different, e.g. `sudo snap set home-assistant ha-api.port=8124`. Under model B it always uses 8123, the port the snap publishes. A Home Assistant served over https is detected; its certificate is not verified, because the connection never leaves the host. If Home Assistant does not answer on `127.0.0.1` (e.g. `http: server_host` is another address), every reload fails and Home Assistant restarts as before.

**The security trade-off.** An admin token gives full control of Home Assistant: its configuration, its users, every entity, and anything an admin can trigger. The snap stores it in `/var/snap/home-assistant/common/ha-api/token`, readable by root only, and root on the host already controls Home Assistant's `/config` and docker. What the token adds is reach:

- It is in `snap save` snapshots and in any backup of `/var/snap/home-assistant/common`.
- It is in the automatic snapshot snapd takes on `snap remove`, which snapd keeps for its automatic-snapshot retention (31 days by default) unless you remove the snap with `snap remove --purge`.
- It stays valid until you revoke it in Home Assistant.
- It is sent over loopback without TLS verification.

To revoke it, delete the token in Home Assistant (Profile → Security), then run `sudo home-assistant.api-token unset`.

Never put the token in `snap set`. The snap rejects `ha-api.token` (and every `ha-api.*` key except `ha-api.port`), but by then the value has already been in your shell history and in snapd's change data. If you ever did that, revoke the token in Home Assistant and create a new one. A key in another namespace, such as `ha.token`, is not seen by the snap at all and stays in `snap get`.

**Markers.** When Home Assistant refuses the token, the snap stops sending it, so a revoked token cannot pile up failed logins. Each failed login raises a "Login attempt failed" notification, and with `http: login_attempts_threshold` set, Home Assistant bans the address. `sudo home-assistant.api-token status` shows the marker:

- `rejected` (401): the token is invalid, revoked, or not an admin's. Store a valid admin token with `sudo home-assistant.api-token set`.
- `banned` (403): Home Assistant has banned the address. Remove it from `/config/ip_bans.yaml`, restart Home Assistant, then run `sudo home-assistant.api-token check`.

`check` still sends the token while a `rejected` marker is set. Each check with a token Home Assistant rejects counts as one more failed login (and one more notification), so do not run it in a loop.

### Bridge mode (model B)

`docker.network=ha-addons` moves Home Assistant onto the ha-addons bridge. Panels switch to container-name URLs and `:8123` is auto-published, but discovery, mDNS and Bluetooth degrade. Home Assistant's `localhost` is now its own container:

- Explicit panels whose URL host is `localhost`, `127.0.0.1` or `[::1]` are rendered with `host.docker.internal` instead. Home Assistant runs with `--add-host=host.docker.internal:host-gateway` (Docker 20.10 or later). Snap config is not changed, so switching back to `docker.network=host` restores the original URL. The host service must listen beyond `127.0.0.1` for the panel to work.
- Integrations set up with localhost URLs (e.g. zwave_js `ws://localhost:3000`) lose their connection. The snap cannot change them; point them at `host.docker.internal` in Home Assistant.
- A reverse proxy on the host (e.g. cloudflared) may reach Home Assistant from the bridge gateway (e.g. 172.18.0.1) instead of 127.0.0.1. If Home Assistant answers 400, add the ha-addons subnet to `http.trusted_proxies`. Find the subnet with `docker network inspect ha-addons -f '{{(index .IPAM.Config 0).Subnet}}'`.

### Firewall (ufw) on Ubuntu Core

Reported behaviour, not reproduced in this repository: with the `ufw` snap enabled, ufw uses legacy iptables with a FORWARD policy of DROP, while docker's rules live in nf_tables. Packets have to pass both, so bridge add-ons lose outbound traffic and their published ports. Allow routed traffic with `sudo ufw default allow routed`, or more narrowly with `sudo ufw route allow in on br-<id>` and `sudo ufw route allow out on br-<id>`, where `<id>` is the first 12 characters of `docker network inspect ha-addons -f '{{.Id}}'`.

Under model B, ufw's default `deny (incoming)` also blocks Home Assistant from reaching host services through `host.docker.internal`, because those packets arrive from the bridge subnet and pass ufw's INPUT chain. Seen on a Pi with ufw enabled: zwave-js-ui listened on `0.0.0.0:8091`, yet `http://host.docker.internal:8091` timed out from the Home Assistant container. Allow each host port that a rewritten panel or a re-pointed integration uses, from the bridge subnet only, e.g. `sudo ufw allow from 172.18.0.0/16 to any port 8091 proto tcp` (and `3000` for zwave_js). Find the subnet with `docker network inspect ha-addons -f '{{(index .IPAM.Config 0).Subnet}}'`.

The `docker.network` warnings (and the per-panel rewrite lines) are printed by the daemon, so read them with `snap logs home-assistant.daemon`; `snap set` itself does not show them.
