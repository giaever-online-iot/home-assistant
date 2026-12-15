// internal/backup/backup_test.go
package backup

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func join(a []string) string { return strings.Join(a, " ") }

func TestSnapshotArgs(t *testing.T) {
	got := join(SnapshotArgs("homeassistant-config", "img:tag", "pre-update-20260622-100000", "sha256:abc"))
	for _, want := range []string{
		"run --rm",
		"-v homeassistant-config:/config:ro",
		"-v homeassistant-backups:/backups",
		"--entrypoint sh",
		"img:tag",
		"tar czf /backups/pre-update-20260622-100000.tar.gz.partial -C /config .",
		"/backups/pre-update-20260622-100000.image.partial",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q\n got: %s", want, got)
		}
	}
}

// script is the sh -c argument of a docker run built by this package.
func script(args []string) string { return args[len(args)-1] }

// runScript runs a snapshot/restore script on the host with /config and
// /backups pointed at temp dirs, so the test sees what the files end up as.
func runScript(t *testing.T, s, config, backups string) error {
	t.Helper()
	s = strings.ReplaceAll(s, "/backups", backups)
	s = strings.ReplaceAll(s, "/config", config)
	return exec.Command("sh", "-c", s).Run()
}

// T17 (D25): the script writes .partial names and renames the .image, then
// the .tar.gz last; a failed tar leaves no final name behind.
func TestSnapshotIsAtomic(t *testing.T) {
	s := script(SnapshotArgs("homeassistant-config", "img:tag", "auto-update-20261215-030000", "sha256:abc"))
	img := strings.Index(s, "mv /backups/auto-update-20261215-030000.image.partial /backups/auto-update-20261215-030000.image")
	tgz := strings.Index(s, "mv /backups/auto-update-20261215-030000.tar.gz.partial /backups/auto-update-20261215-030000.tar.gz")
	if img < 0 || tgz < 0 || img > tgz {
		t.Errorf("want the .image renamed, then the .tar.gz last (%d, %d):\n%s", img, tgz, s)
	}

	dir := t.TempDir()
	config, backups := filepath.Join(dir, "config"), filepath.Join(dir, "backups")
	os.MkdirAll(backups, 0o755)
	if err := runScript(t, s, config, backups); err == nil { // config dir missing: tar fails
		t.Fatal("the script succeeded without a /config")
	}
	for _, final := range []string{"auto-update-20261215-030000.tar.gz", "auto-update-20261215-030000.image"} {
		if _, err := os.Stat(filepath.Join(backups, final)); err == nil {
			t.Errorf("%s exists after a failed tar", final)
		}
	}

	os.MkdirAll(config, 0o755)
	os.WriteFile(filepath.Join(config, "configuration.yaml"), []byte("x"), 0o644)
	if err := runScript(t, s, config, backups); err != nil {
		t.Fatalf("snapshot script: %v", err)
	}
	ls, _ := os.ReadDir(backups)
	var names []string
	for _, e := range ls {
		names = append(names, e.Name())
	}
	if got := strings.Join(names, " "); got != "auto-update-20261215-030000.image auto-update-20261215-030000.tar.gz" {
		t.Errorf("backups = %s, want the two final files only", got)
	}
	if raw, _ := os.ReadFile(filepath.Join(backups, "auto-update-20261215-030000.image")); string(raw) != "sha256:abc" {
		t.Errorf(".image = %q", raw)
	}
}

// D25: the launcher deletes a failed run's partials.
func TestRemovePartialArgs(t *testing.T) {
	got := join(RemovePartialArgs("img:tag", "manual-20261215-030000"))
	want := "rm -f /backups/manual-20261215-030000.tar.gz.partial /backups/manual-20261215-030000.image.partial"
	if !strings.Contains(got, want) || !strings.Contains(got, "-v homeassistant-backups:/backups") {
		t.Errorf("RemovePartialArgs = %s", got)
	}
}

// T17 (D25): a .partial is never the newest snapshot.
func TestParseLatestIgnoresPartials(t *testing.T) {
	ls := "manual-20260601-090000.tar.gz\nauto-update-20261215-030000.tar.gz.partial\nauto-update-20261215-030000.image.partial\n"
	if got := ParseLatest(ls); got != "manual-20260601-090000" {
		t.Errorf("ParseLatest = %q, want manual-20260601-090000", got)
	}
}

func TestRestoreArgsWritable(t *testing.T) {
	got := join(RestoreArgs("/srv/ha", "img:tag", "manual-1"))
	if !strings.Contains(got, "-v /srv/ha:/config") || strings.Contains(got, "/srv/ha:/config:ro") {
		t.Errorf("restore source must be writable: %s", got)
	}
	if !strings.Contains(got, "tar xzf /backups/manual-1.tar.gz -C /config") {
		t.Errorf("missing untar: %s", got)
	}
}

func TestParseLatest(t *testing.T) {
	// same-prefix ordering: pre-update timestamps must still sort correctly
	ls := "manual-20260601-090000.tar.gz\nmanual-20260601-090000.image\npre-update-20260622-100000.tar.gz\npre-update-20260622-100000.image\n"
	if got := ParseLatest(ls); got != "pre-update-20260622-100000" {
		t.Errorf("ParseLatest same-prefix = %q, want pre-update-20260622-100000", got)
	}
	if got := ParseLatest("nothing\n"); got != "" {
		t.Errorf("ParseLatest empty = %q", got)
	}
}

func TestParseLatestMixedPrefixes(t *testing.T) {
	// regression: pre-update-* sorts after manual-* lexically ('m' < 'p'),
	// so a naive full-name sort would wrongly pick the older pre-update
	// snapshot when a newer manual snapshot exists.
	ls := "pre-update-20260101-000000.tar.gz\npre-update-20260101-000000.image\nmanual-20260622-235959.tar.gz\nmanual-20260622-235959.image\n"
	if got := ParseLatest(ls); got != "manual-20260622-235959" {
		t.Errorf("ParseLatest mixed-prefix = %q, want manual-20260622-235959", got)
	}
}

// D18: retention deletes named files only, through the backups volume.
func TestDeleteArgs(t *testing.T) {
	got := join(DeleteArgs("img:tag", []string{"auto-update-20261201-030000.tar.gz", "auto-update-20261201-030000.image"}))
	want := "rm -f -- /backups/auto-update-20261201-030000.tar.gz /backups/auto-update-20261201-030000.image"
	if !strings.Contains(got, want) {
		t.Errorf("DeleteArgs = %s", got)
	}
}

// W-18 F5: the helpers that write /config or a snapshot carry one fixed
// label, so a leftover one (its launcher killed) can be found and removed
// before another starts: never two writers on /config.
func TestConfigHelpersCarryTheLabel(t *testing.T) {
	if HelperLabel != "io.giaever.home-assistant.helper=config" {
		t.Errorf("HelperLabel = %q", HelperLabel)
	}
	for name, args := range map[string][]string{
		"snapshot": SnapshotArgs("homeassistant-config", "img:tag", "auto-update-20261215-030000", "sha256:abc"),
		"restore":  RestoreArgs("homeassistant-config", "img:tag", "auto-update-20261215-030000"),
	} {
		if !strings.Contains(join(args), "--label "+HelperLabel+" ") {
			t.Errorf("%s args carry no --label %s: %s", name, HelperLabel, join(args))
		}
		// W-18 F8: one fixed name, so docker refuses a second helper.
		if HelperName != "home-assistant-config-helper" || !strings.Contains(join(args), "--name "+HelperName+" ") {
			t.Errorf("%s args carry no --name %s: %s", name, HelperName, join(args))
		}
	}
}
