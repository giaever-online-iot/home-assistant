package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// snapcraftApp returns the indented key/value lines of one app in
// snap/snapcraft.yaml. The recipe is plain two-space-indented YAML, so a line
// scan is enough and avoids adding a YAML dependency for a single guard.
func snapcraftApp(t *testing.T, app string) map[string]string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "snap", "snapcraft.yaml"))
	if err != nil {
		t.Fatalf("read snapcraft.yaml: %v", err)
	}
	inApps, inApp := false, false
	fields := map[string]string{}
	for _, line := range strings.Split(string(raw), "\n") {
		switch {
		case strings.HasPrefix(line, "apps:"):
			inApps = true
		case inApps && strings.HasPrefix(line, "  "+app+":"):
			inApp = true
		case inApp && strings.HasPrefix(line, "    "):
			k, v, _ := strings.Cut(strings.TrimSpace(line), ":")
			fields[k] = strings.TrimSpace(v)
		case inApp:
			return fields // first line not indented under the app ends it
		}
	}
	if !inApp {
		t.Fatalf("app %q not found under apps: in snapcraft.yaml", app)
	}
	return fields
}

// The daemon starts as soon as network.target is reached, before dockerd has
// its socket up, and its docker calls exit 1 until then. With systemd's
// default 100 ms restart delay that burns StartLimitBurst (5 in 10 s) and the
// unit is left failed for the whole boot. A restart delay keeps the retries
// below the limit so the daemon comes up once docker is ready.
func TestDaemonAppRestartsWithDelay(t *testing.T) {
	daemon := snapcraftApp(t, "daemon")
	if got := daemon["restart-condition"]; got != "always" {
		t.Errorf("daemon restart-condition = %q, want %q", got, "always")
	}
	if got := daemon["restart-delay"]; got != "10s" {
		t.Errorf("daemon restart-delay = %q, want %q", got, "10s")
	}
}

// T15 (D15): the configure hook prunes empty maps only after validate has
// accepted the config, before the daemon restart, and never lets pruning
// reject a `snap set`.
func TestConfigureHookPrunesAfterValidate(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "snap", "hooks", "configure"))
	if err != nil {
		t.Fatalf("read the configure hook: %v", err)
	}
	hook := string(raw)
	validate := strings.Index(hook, "\n\"$SNAP/bin/launcher\" validate\n")
	prune := strings.Index(hook, "\n\"$SNAP/bin/launcher\" prune-config || true\n")
	restart := strings.Index(hook, "snapctl restart")
	if validate < 0 || prune < 0 || restart < 0 {
		t.Fatalf("hook lacks a validate line, a guarded prune-config line or the restart (%d, %d, %d):\n%s", validate, prune, restart, hook)
	}
	if !(validate < prune && prune < restart) {
		t.Errorf("order is validate %d, prune-config %d, restart %d; want validate < prune-config < restart", validate, prune, restart)
	}
}

// T15 (D4): the hourly oneshot timer app, with an explicit start timeout
// (a oneshot has none by default, V2), and the command app; both plug
// docker and network (the health probe).
func TestAutoUpdateApps(t *testing.T) {
	timer := snapcraftApp(t, "auto-update-timer")
	for k, want := range map[string]string{
		"command":       "bin/launcher auto-update tick",
		"daemon":        "oneshot",
		"timer":         "00:00-24:00/24",
		"start-timeout": "90m",
		"plugs":         "[docker, network]",
	} {
		if got := timer[k]; got != want {
			t.Errorf("auto-update-timer %s = %q, want %q", k, got, want)
		}
	}
	cmd := snapcraftApp(t, "auto-update")
	if cmd["command"] != "bin/launcher auto-update" || cmd["plugs"] != "[docker, network]" {
		t.Errorf("auto-update app = %v", cmd)
	}
	if _, ok := cmd["daemon"]; ok {
		t.Error("auto-update must be a command, not a service")
	}
}

// D3: the binary embeds the zone database (strict confinement may not see
// the host's zoneinfo).
func TestEmbedsTZData(t *testing.T) {
	raw, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "\t_ \"time/tzdata\"") {
		t.Error(`main.go does not import _ "time/tzdata"`)
	}
}

// T6 (W-15 D5): every app that can reach applyIngress plugs network for the
// loopback reload; api-token plugs network only (docker-free); the others
// keep docker only.
func TestAppPlugs(t *testing.T) {
	want := map[string]string{
		"daemon":       "[docker, network]",
		"reconcile":    "[docker, network]",
		"update":       "[docker, network]",
		"rollback":     "[docker, network]",
		"ingress":      "[docker, network]",
		"api-token":    "[network]",
		"install":      "[docker]",
		"backup":       "[docker]",
		"check-config": "[docker]",
		"cli":          "[docker]",
	}
	for app, plugs := range want {
		if got := snapcraftApp(t, app)["plugs"]; got != plugs {
			t.Errorf("%s plugs = %q, want %q", app, got, plugs)
		}
	}
	if got := snapcraftApp(t, "api-token")["command"]; got != "bin/launcher api-token" {
		t.Errorf("api-token command = %q", got)
	}
}
