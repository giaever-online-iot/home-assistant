package main

import (
	"bytes"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/giaever-online-iot/home-assistant/internal/config"
	"github.com/giaever-online-iot/home-assistant/internal/docker"
)

func TestResolveTarget(t *testing.T) {
	r, ok := resolveTarget("hacs")
	if !ok || r.Name != "hacs" || r.Dest != "/config/custom_components/hacs" {
		t.Errorf("resolveTarget(hacs) = %+v, %v", r, ok)
	}
	if _, ok := resolveTarget("nope"); ok {
		t.Error("resolveTarget(nope) should be !ok")
	}
}

func TestInstallTargets(t *testing.T) {
	if got := installTargets(); !reflect.DeepEqual(got, []string{"hacs", "hass-ingress"}) {
		t.Errorf("installTargets() = %v, want [hacs hass-ingress]", got)
	}
}

func TestParseInstallArgs(t *testing.T) {
	cases := []struct {
		args             []string
		target           string
		noRestart, force bool
		wantErr          bool
	}{
		{[]string{"hacs"}, "hacs", false, false, false},
		{[]string{"hacs", "--no-restart"}, "hacs", true, false, false},
		{[]string{"--force", "hacs"}, "hacs", false, true, false},
		{[]string{"hacs", "--no-restart", "--force"}, "hacs", true, true, false},
		{[]string{}, "", false, false, true},                  // no target
		{[]string{"--no-restart"}, "", false, false, true},    // flags only, no target
		{[]string{"hacs", "extra"}, "", false, false, true},   // two targets
		{[]string{"--bogus", "hacs"}, "", false, false, true}, // unknown flag
	}
	for _, tc := range cases {
		target, noRestart, force, err := parseInstallArgs(tc.args)
		if (err != nil) != tc.wantErr {
			t.Errorf("parseInstallArgs(%v) err=%v wantErr=%v", tc.args, err, tc.wantErr)
			continue
		}
		if tc.wantErr {
			continue
		}
		if target != tc.target || noRestart != tc.noRestart || force != tc.force {
			t.Errorf("parseInstallArgs(%v) = (%q,%v,%v), want (%q,%v,%v)",
				tc.args, target, noRestart, force, tc.target, tc.noRestart, tc.force)
		}
	}
}

func TestParseHAVersion(t *testing.T) {
	cases := []struct {
		raw         string
		year, month int
		ok          bool
	}{
		{"2026.11.0", 2026, 11, true},
		{"2026.11.1\n", 2026, 11, true},
		{"2026.12.0b1", 2026, 12, true},
		{"2026.12.0.dev20261110", 2026, 12, true},
		{"2026.11.0.dev20260915", 2026, 11, true},
		{"2026.10.3", 2026, 10, true},
		{"2026.1.0", 2026, 1, true},
		{"2027.1.0", 2027, 1, true},
		{"0.118.5", 0, 118, true},
		{"2026.11", 2026, 11, true},
		{"2026.11.1\r\n", 2026, 11, true}, // Review Focus 1
		{"  2026.10.3  ", 2026, 10, true}, // Review Focus 1
		{"", 0, 0, false},
		{"garbage", 0, 0, false},
		{"v2026.11.0", 0, 0, false},
		{"2026", 0, 0, false},
		{"2026.x.0", 0, 0, false},
		{".11.0", 0, 0, false},
		{"+2026.11.0", 0, 0, false}, // Review Focus 2: Atoi would accept the sign
		{"2026.-1.0", 0, 0, false},  // Review Focus 2
	}
	for _, tc := range cases {
		y, m, ok := parseHAVersion(tc.raw)
		if y != tc.year || m != tc.month || ok != tc.ok {
			t.Errorf("parseHAVersion(%q) = (%d, %d, %v), want (%d, %d, %v)",
				tc.raw, y, m, ok, tc.year, tc.month, tc.ok)
		}
	}
}

func TestMarketplaceBuiltIn(t *testing.T) {
	cases := []struct {
		year, month int
		want        bool
	}{
		{2026, 10, false},
		{2026, 11, true},
		{2026, 12, true},
		{2025, 12, false},
		{2027, 1, true},
		{0, 118, false},
	}
	for _, tc := range cases {
		if got := marketplaceBuiltIn(tc.year, tc.month); got != tc.want {
			t.Errorf("marketplaceBuiltIn(%d, %d) = %v, want %v", tc.year, tc.month, got, tc.want)
		}
	}
}

// fakeRunner is a docker.Runner that answers from canned maps (keyed by the
// args joined with spaces) and records every call the same way.
type fakeRunner struct {
	outputs map[string]string
	errs    map[string]error
	checks  map[string]bool
	calls   []string
	stdin   map[string]string // the last stdin piped to each StreamIn key
	// W-18: Stream fails for a call starting with a key; CombinedOutput answers.
	streamErrs map[string]error
	combined   map[string]string
	hook       func(f *fakeRunner, call string) // after each recorded call (W-18: state that changes)
	failOnce   map[string]error                 // like streamErrs, for the first matching call only
}

func (f *fakeRunner) record(args []string) string {
	k := strings.Join(args, " ")
	f.calls = append(f.calls, k)
	if f.hook != nil {
		f.hook(f, k)
	}
	return k
}
func (f *fakeRunner) Output(args ...string) (string, error) {
	k := f.record(args)
	return f.outputs[k], f.errs[k]
}
func (f *fakeRunner) Stream(args ...string) error {
	k := f.record(args)
	for prefix, err := range f.streamErrs {
		if strings.HasPrefix(k, prefix) {
			return err
		}
	}
	for prefix, err := range f.failOnce {
		if strings.HasPrefix(k, prefix) {
			delete(f.failOnce, prefix)
			return err
		}
	}
	return nil
}

// CombinedOutput answers from combined (docker logs; W-18 D10).
func (f *fakeRunner) CombinedOutput(args ...string) (string, error) {
	k := f.record(args)
	return f.combined[k], f.errs[k]
}

// StreamIn records the call and its stdin. A `docker exec -i <c> sh -c 'cat >
// <path>'` write lands the file: later `cat` reads return it trimmed (as
// docker.Client.ReadFile does), and `test -e` finds it.
func (f *fakeRunner) StreamIn(stdin string, args ...string) error {
	k := f.record(args)
	if f.stdin == nil {
		f.stdin = map[string]string{}
	}
	f.stdin[k] = stdin
	if len(args) == 6 && args[0] == "exec" && args[1] == "-i" && args[3] == "sh" && args[4] == "-c" && strings.HasPrefix(args[5], "cat > ") {
		container, path := args[2], strings.TrimPrefix(args[5], "cat > ")
		if f.outputs == nil {
			f.outputs = map[string]string{}
		}
		if f.checks == nil {
			f.checks = map[string]bool{}
		}
		f.outputs["exec "+container+" cat "+path] = strings.TrimSpace(stdin)
		delete(f.errs, "exec "+container+" cat "+path)
		f.checks["exec "+container+" test -e "+path] = true
	}
	return nil
}
func (f *fakeRunner) Check(args ...string) (bool, error) {
	k := f.record(args)
	return f.checks[k], f.errs[k]
}

// count returns how many recorded calls start with prefix.
func (f *fakeRunner) count(prefix string) int {
	n := 0
	for _, c := range f.calls {
		if strings.HasPrefix(c, prefix) {
			n++
		}
	}
	return n
}

const (
	keyRunning           = "inspect -f {{.State.Running}} homeassistant"
	keyVersion           = "exec homeassistant cat /config/.HA_VERSION"
	prefixProbe          = "exec homeassistant test -d "
	prefixHACS           = "exec homeassistant bash -c wget -O - https://get.hacs.xyz | bash"
	prefixIngressInstall = "exec homeassistant bash -c set -eu"
	keyRestart           = "restart homeassistant"
)

// haFake is a running homeassistant container. version is the content of
// /config/.HA_VERSION ("" = the file is missing, so cat fails); dirs are the
// directories that `test -d` finds.
func haFake(version string, dirs ...string) *fakeRunner {
	f := &fakeRunner{
		outputs: map[string]string{keyRunning: "true"},
		errs:    map[string]error{},
		checks:  map[string]bool{},
	}
	if version == "" {
		f.errs[keyVersion] = errors.New("exit status 1")
	} else {
		f.outputs[keyVersion] = version
	}
	for _, d := range dirs {
		f.checks[prefixProbe+d] = true
	}
	return f
}

func runInstallFake(t *testing.T, f *fakeRunner, args ...string) (string, error) {
	t.Helper()
	var buf bytes.Buffer
	err := runInstall(docker.NewWithRunner(f), config.Config{}, args, &buf)
	return buf.String(), err
}

func TestRunInstallIngressFresh(t *testing.T) {
	f := haFake("2026.11.1")
	out, err := runInstallFake(t, f, "hass-ingress")
	if err != nil {
		t.Fatalf("runInstall: %v", err)
	}
	if n := f.count(prefixIngressInstall); n != 1 {
		t.Errorf("ingress install exec'd %d times, want 1; calls %q", n, f.calls)
	}
	if n := f.count(keyRestart); n != 1 {
		t.Errorf("restart called %d times, want 1", n)
	}
	if !strings.Contains(out, "Restarting Home Assistant to load hass-ingress") {
		t.Errorf("output lacks the restart line:\n%s", out)
	}
	if !strings.HasSuffix(out, installRegistry["hass-ingress"].Activation) {
		t.Errorf("output does not end with the Activation text:\n%s", out)
	}
}

func TestRunInstallIngressNoRestart(t *testing.T) {
	f := haFake("2026.11.1")
	out, err := runInstallFake(t, f, "hass-ingress", "--no-restart")
	if err != nil {
		t.Fatalf("runInstall: %v", err)
	}
	if n := f.count(prefixIngressInstall); n != 1 {
		t.Errorf("ingress install exec'd %d times, want 1", n)
	}
	if n := f.count(keyRestart); n != 0 {
		t.Errorf("restart called %d times, want 0", n)
	}
	if !strings.HasSuffix(out, installRegistry["hass-ingress"].Activation) {
		t.Errorf("output does not end with the Activation text:\n%s", out)
	}
}

func TestRunInstallIngressAlreadyInstalled(t *testing.T) {
	f := haFake("2026.11.1", "/config/custom_components/ingress")
	out, err := runInstallFake(t, f, "hass-ingress")
	if err != nil {
		t.Fatalf("runInstall: %v", err)
	}
	if n := f.count(prefixIngressInstall) + f.count(keyRestart); n != 0 {
		t.Errorf("install/restart ran %d times, want 0; calls %q", n, f.calls)
	}
	if !strings.Contains(out, "hass-ingress is already installed") {
		t.Errorf("output lacks the already-installed line:\n%s", out)
	}
}

func TestInstalledWording(t *testing.T) {
	want := map[string]string{
		"hacs":         "hacs is already installed. It updates from its own page in the Home Assistant UI, but gets no new releases. Use --force to reinstall.",
		"hass-ingress": wantIngressInstalled,
	}
	if len(want) != len(installRegistry) {
		t.Errorf("installRegistry has %d recipes, want map covers %d; add the new recipe's Installed text to want", len(installRegistry), len(want))
	}
	for name, r := range installRegistry {
		if r.Installed == "" {
			t.Errorf("%s: Installed is empty; every recipe must set it (D7)", name)
		}
		if r.Installed != want[name] {
			t.Errorf("%s Installed = %q, want %q", name, r.Installed, want[name])
		}
	}
}

const wantGuidance2026_11_1 = "HACS is built into Home Assistant 2026.11 and later as the Marketplace (found 2026.11.1); nothing to install.\n" +
	"  1. Home Assistant → Settings → Marketplace (administrator accounts only).\n" +
	"  2. Accept the one-time risk notice. Until you do, nothing can be installed or updated.\n" +
	"An existing HACS install is migrated to the Marketplace automatically on the first start of 2026.11 or later."

const wantFrozen = "Note: HACS is frozen: it moved into Home Assistant core (the Marketplace) in 2026.11 and gets no further releases. Upgrading Home Assistant migrates it automatically."

const wantUnknownGarbage = `Could not read Home Assistant's version from /config/.HA_VERSION (got "garbage"); assuming 2026.11 or later.` + "\n" +
	"HACS is built into Home Assistant 2026.11 and later as the Marketplace; nothing to install.\n" +
	"  1. Home Assistant → Settings → Marketplace (administrator accounts only).\n" +
	"  2. Accept the one-time risk notice. Until you do, nothing can be installed or updated.\n" +
	"An existing HACS install is migrated to the Marketplace automatically on the first start of 2026.11 or later.\n" +
	`On an older Home Assistant, run the legacy installer by hand: docker exec homeassistant bash -c "wget -O - https://get.hacs.xyz | bash"`

func TestHACSGate(t *testing.T) {
	cases := []struct {
		version     string // "" = file missing
		proceed     bool
		notice      string // exact, when set
		noticeHasIn string // substring, when notice is unset
	}{
		{version: "2026.11.1", proceed: false, notice: wantGuidance2026_11_1},
		{version: "2027.1.0", proceed: false, noticeHasIn: "(found 2027.1.0); nothing to install."},
		{version: "2026.12.0b1", proceed: false, noticeHasIn: "(found 2026.12.0b1)"},
		{version: "2026.10.3", proceed: true, notice: wantFrozen},
		{version: "2026.9.0", proceed: true, notice: wantFrozen}, // Review Focus 3 / M6 (G2)
		{version: "2026.1.0", proceed: true, notice: wantFrozen},
		{version: "garbage", proceed: false, notice: wantUnknownGarbage},
		{version: "", proceed: false, noticeHasIn: `(got ""); assuming 2026.11 or later.`},
	}
	for _, tc := range cases {
		for _, force := range []bool{false, true} { // hacsGate ignores force (D6, W-5 D5)
			proceed, notice, err := hacsGate(docker.NewWithRunner(haFake(tc.version)), force)
			if err != nil {
				t.Errorf("hacsGate(%q, %v) err = %v", tc.version, force, err)
				continue
			}
			if proceed != tc.proceed {
				t.Errorf("hacsGate(%q, %v) proceed = %v, want %v", tc.version, force, proceed, tc.proceed)
			}
			if tc.notice != "" && notice != tc.notice {
				t.Errorf("hacsGate(%q, %v) notice =\n%s\nwant\n%s", tc.version, force, notice, tc.notice)
			}
			if tc.noticeHasIn != "" && !strings.Contains(notice, tc.noticeHasIn) {
				t.Errorf("hacsGate(%q, %v) notice lacks %q:\n%s", tc.version, force, tc.noticeHasIn, notice)
			}
		}
	}
}

// Cases a, b, c: on 2026.11+ nothing is probed, run or restarted, whatever
// --force says and whatever is left in custom_components/hacs.
func TestRunInstallHACSMarketplace(t *testing.T) {
	cases := []struct {
		name string
		args []string
		dirs []string
	}{
		{"a plain", []string{"hacs"}, nil},
		{"b --force", []string{"hacs", "--force"}, nil},
		{"c dir present", []string{"hacs"}, []string{"/config/custom_components/hacs"}},
	}
	for _, tc := range cases {
		f := haFake("2026.11.1", tc.dirs...)
		out, err := runInstallFake(t, f, tc.args...)
		if err != nil {
			t.Errorf("%s: runInstall: %v", tc.name, err)
			continue
		}
		if out != wantGuidance2026_11_1+"\n" {
			t.Errorf("%s: output =\n%s", tc.name, out)
		}
		if strings.Contains(out, "already installed") {
			t.Errorf("%s: says already installed", tc.name)
		}
		if n := f.count(prefixHACS) + f.count(keyRestart) + f.count(prefixProbe); n != 0 {
			t.Errorf("%s: exec/restart/probe ran %d times, want 0; calls %q", tc.name, n, f.calls)
		}
	}
}

// Case d: below 2026.11 the legacy path runs, with the frozen notice first.
func TestRunInstallHACSLegacy(t *testing.T) {
	f := haFake("2026.10.3")
	out, err := runInstallFake(t, f, "hacs")
	if err != nil {
		t.Fatalf("runInstall: %v", err)
	}
	if !strings.HasPrefix(out, wantFrozen+"\n") {
		t.Errorf("output does not start with the frozen notice:\n%s", out)
	}
	if n := f.count(prefixHACS); n != 1 {
		t.Errorf("get.hacs.xyz exec'd %d times, want 1; calls %q", n, f.calls)
	}
	if n := f.count(keyRestart); n != 1 {
		t.Errorf("restart called %d times, want 1", n)
	}
	if !strings.HasSuffix(out, installRegistry["hacs"].Activation) {
		t.Errorf("output does not end with the Activation text:\n%s", out)
	}
}

// Case e: --no-restart still works on the legacy path.
func TestRunInstallHACSLegacyNoRestart(t *testing.T) {
	f := haFake("2026.10.3")
	if _, err := runInstallFake(t, f, "hacs", "--no-restart"); err != nil {
		t.Fatalf("runInstall: %v", err)
	}
	if n := f.count(prefixHACS); n != 1 {
		t.Errorf("get.hacs.xyz exec'd %d times, want 1", n)
	}
	if n := f.count(keyRestart); n != 0 {
		t.Errorf("restart called %d times, want 0", n)
	}
}

// Below 2026.11 with HACS already present: frozen notice, then the hacs text.
func TestRunInstallHACSLegacyAlreadyInstalled(t *testing.T) {
	f := haFake("2026.10.3", "/config/custom_components/hacs")
	out, err := runInstallFake(t, f, "hacs")
	if err != nil {
		t.Fatalf("runInstall: %v", err)
	}
	if want := wantFrozen + "\n" + installRegistry["hacs"].Installed + "\n"; out != want {
		t.Errorf("output = %q, want %q", out, want)
	}
	if n := f.count(prefixHACS) + f.count(keyRestart); n != 0 {
		t.Errorf("exec/restart ran %d times, want 0", n)
	}
}

// Case f: a missing .HA_VERSION counts as 2026.11+ (D3).
func TestRunInstallHACSUnknownVersion(t *testing.T) {
	f := haFake("")
	out, err := runInstallFake(t, f, "hacs")
	if err != nil {
		t.Fatalf("runInstall: %v", err)
	}
	if !strings.HasPrefix(out, `Could not read Home Assistant's version from /config/.HA_VERSION (got ""); assuming 2026.11 or later.`+"\n") {
		t.Errorf("output lacks the could-not-read line:\n%s", out)
	}
	if n := f.count(prefixHACS) + f.count(keyRestart) + f.count(prefixProbe); n != 0 {
		t.Errorf("exec/restart/probe ran %d times, want 0; calls %q", n, f.calls)
	}
}

// Review Focus 5: a gate error is returned and nothing runs after it.
func TestRunInstallGateError(t *testing.T) {
	installRegistry["gate-err"] = Recipe{
		Name: "gate-err", Dest: "/config/custom_components/x", Installed: "x is already installed.",
		Gate: func(*docker.Client, bool) (bool, string, error) { return false, "", errors.New("boom") },
		Install: func(*docker.Client) error {
			t.Error("Install ran after a gate error")
			return nil
		},
	}
	t.Cleanup(func() { delete(installRegistry, "gate-err") })
	f := haFake("2026.11.1")
	if _, err := runInstallFake(t, f, "gate-err"); err == nil || err.Error() != "boom" {
		t.Errorf("err = %v, want boom", err)
	}
	if n := f.count(prefixProbe) + f.count(keyRestart); n != 0 {
		t.Errorf("probe/restart ran %d times, want 0", n)
	}
}

// D6: runInstall hands --force to the gate.
func TestRunInstallPassesForceToGate(t *testing.T) {
	var got []bool
	installRegistry["gate-force"] = Recipe{
		Name: "gate-force", Dest: "/config/custom_components/x", Installed: "x is already installed.",
		Gate: func(_ *docker.Client, force bool) (bool, string, error) {
			got = append(got, force)
			return false, "", nil
		},
		Install: func(*docker.Client) error {
			t.Error("Install ran after the gate said no")
			return nil
		},
	}
	t.Cleanup(func() { delete(installRegistry, "gate-force") })
	for _, args := range [][]string{{"gate-force"}, {"gate-force", "--force"}} {
		if _, err := runInstallFake(t, haFake("2026.11.1"), args...); err != nil {
			t.Fatalf("runInstall(%v): %v", args, err)
		}
	}
	if want := []bool{false, true}; !reflect.DeepEqual(got, want) {
		t.Errorf("gate saw force = %v, want %v", got, want)
	}
}

func TestHACSActivationWording(t *testing.T) {
	a := installRegistry["hacs"].Activation
	for _, keep := range []string{
		"  1. Home Assistant → Settings → Devices & services → Add integration → HACS.\n",
		"  2. Acknowledge the prompts, then complete the GitHub device authorization.\n",
	} {
		if !strings.Contains(a, keep) {
			t.Errorf("Activation lost step %q", keep)
		}
	}
	want := "HACS gets no further releases; upgrading Home Assistant to 2026.11 or later moves it to the built-in Marketplace.\n"
	if !strings.HasSuffix(a, want) || strings.Contains(a, "updates itself") {
		t.Errorf("Activation = %q, want it to end with %q", a, want)
	}
}

const (
	wantIngressInstalled = `hass-ingress is already installed, but its version could not be read. Run "home-assistant.install hass-ingress --force" to replace it with the pinned 1.4.0.`
	ingressRestartLine   = "Restarting Home Assistant to load hass-ingress …\n"
	ingressDir           = "/config/custom_components/ingress"
)

// T3 a-j, l: what runInstall prints and runs for each installed version.
func TestRunInstallHassIngressPinned(t *testing.T) {
	act := installRegistry["hass-ingress"].Activation
	cases := []struct {
		name                  string
		ha, manifest          string // "" = the file is missing
		dir                   bool   // custom_components/ingress exists
		args                  []string
		out                   string // exact output
		probe, exec, restarts int
	}{
		{"a fresh", "2026.11.1", "", false, []string{"hass-ingress"}, wantPointer + "\n" + ingressRestartLine + act, 1, 1, 1},
		{"b older", "2026.11.1", manifestJSON("1.3.2"), true, []string{"hass-ingress"}, wantOlder132 + "\n" + wantPointer + "\n", 0, 0, 0},
		{"c older --force", "2026.11.1", manifestJSON("1.3.2"), true, []string{"hass-ingress", "--force"}, wantPointer + "\n" + ingressRestartLine + act, 0, 1, 1},
		{"d equal", "2026.11.1", manifestJSON("1.4.0"), true, []string{"hass-ingress"}, wantEqual + "\n" + wantPointer + "\n", 0, 0, 0},
		{"e equal --force", "2026.11.1", manifestJSON("1.4.0"), true, []string{"hass-ingress", "--force"}, wantPointer + "\n" + ingressRestartLine + act, 0, 1, 1},
		{"f newer", "2026.11.1", manifestJSON("1.4.2"), true, []string{"hass-ingress"}, wantNewer142 + "\n" + wantPointer + "\n", 0, 0, 0},
		{"g newer --force", "2026.11.1", manifestJSON("1.4.2"), true, []string{"hass-ingress", "--force"}, wantRefuse142 + "\n" + wantPointer + "\n", 0, 0, 0},
		{"h dir without manifest", "2026.11.1", "", true, []string{"hass-ingress"}, wantPointer + "\n" + wantIngressInstalled + "\n", 1, 0, 0},
		{"i fresh on 2026.10", "2026.10.3", "", false, []string{"hass-ingress"}, ingressRestartLine + act, 1, 1, 1},
		{"j fresh, HA version unknown", "", "", false, []string{"hass-ingress"}, wantPointer + "\n" + ingressRestartLine + act, 1, 1, 1},
		{"l older --force --no-restart", "2026.11.1", manifestJSON("1.3.2"), true, []string{"hass-ingress", "--force", "--no-restart"}, wantPointer + "\n" + act, 0, 1, 0}, // Review Focus 5
	}
	for _, tc := range cases {
		var dirs []string
		if tc.dir {
			dirs = []string{ingressDir}
		}
		f := withManifest(haFake(tc.ha, dirs...), tc.manifest)
		out, err := runInstallFake(t, f, tc.args...)
		if err != nil {
			t.Errorf("%s: runInstall: %v", tc.name, err)
			continue
		}
		if out != tc.out {
			t.Errorf("%s: output =\n%q\nwant\n%q", tc.name, out, tc.out)
		}
		if tc.ha == "2026.10.3" && strings.Contains(out, "Marketplace") {
			t.Errorf("%s: mentions the Marketplace below 2026.11", tc.name)
		}
		if p, e, r := f.count(prefixProbe), f.count(prefixIngressInstall), f.count(keyRestart); p != tc.probe || e != tc.exec || r != tc.restarts {
			t.Errorf("%s: probe/exec/restart = %d/%d/%d, want %d/%d/%d; calls %q", tc.name, p, e, r, tc.probe, tc.exec, tc.restarts, f.calls)
		}
	}
}

// T3 k: the exec'd script is the pinned one, and verifies before it names /config (D2).
func TestRunInstallHassIngressScriptOrder(t *testing.T) {
	f := haFake("2026.11.1")
	if _, err := runInstallFake(t, f, "hass-ingress"); err != nil {
		t.Fatalf("runInstall: %v", err)
	}
	const execPrefix = "exec homeassistant bash -c "
	var script string
	for _, c := range f.calls {
		if strings.HasPrefix(c, prefixIngressInstall) {
			script = strings.TrimPrefix(c, execPrefix)
		}
	}
	if script != hassIngressScript("/config", "/tmp") {
		t.Fatalf("exec'd script is not hassIngressScript(\"/config\", \"/tmp\"):\n%s", script)
	}
	for _, want := range []string{hassIngressPinURL, hassIngressPinSHA256} {
		if !strings.Contains(script, want) {
			t.Errorf("script lacks %q", want)
		}
	}
	sha, cfg := strings.Index(script, "sha256sum -c"), strings.Index(script, "/config")
	if sha < 0 || cfg < 0 || sha > cfg {
		t.Errorf("sha256sum -c at %d, first /config at %d: the check must come first", sha, cfg)
	}
}

func TestHassIngressActivationWording(t *testing.T) {
	want := "\nhass_ingress 1.4.0 installed (pinned release, sha256 verified). Next:\n" +
		"  1. Define panels:  snap set home-assistant ingress.<name>.url=http://localhost:<port> ingress.<name>.title=\"<Title>\"\n" +
		"  2. Apply:          home-assistant.ingress sync\n" +
		"Each panel then appears in the Home Assistant sidebar.\n"
	if got := installRegistry["hass-ingress"].Activation; got != want {
		t.Errorf("Activation =\n%q\nwant\n%q", got, want)
	}
}
