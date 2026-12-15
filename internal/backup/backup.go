// internal/backup/backup.go
package backup

import (
	"fmt"
	"strings"
)

// BackupsVolume is the docker named volume holding snapshots.
const BackupsVolume = "homeassistant-backups"

// HelperLabel marks every helper container that writes /config or a
// snapshot (W-18 F5). Its launcher holds the lock while it runs, so one
// found under the lock is a leftover of a killed launcher.
const HelperLabel = "io.giaever.home-assistant.helper=config"

// HelperName is the one fixed name of every helper that writes /config or
// a snapshot (W-18 F8): docker refuses a second container of that name, so
// a docker CLI orphaned by a killed launcher can never create a helper
// beside a newer one. Snapshot and restore share it, so they never coexist.
const HelperName = "home-assistant-config-helper"

// SnapshotArgs builds `docker run --rm` args that tar /config into the backups
// volume as <name>.tar.gz and write the image digest to <name>.image. Both
// are written as .partial first and renamed when complete, the .tar.gz last,
// so a killed or failed tar never leaves a final name behind (W-18 D25).
func SnapshotArgs(source, image, name, digest string) []string {
	script := fmt.Sprintf(
		"set -e; printf '%%s' %q > /backups/%[2]s.image.partial; "+
			"tar czf /backups/%[2]s.tar.gz.partial -C /config .; "+
			"mv /backups/%[2]s.image.partial /backups/%[2]s.image; "+
			"mv /backups/%[2]s.tar.gz.partial /backups/%[2]s.tar.gz",
		digest, name)
	return []string{
		"run", "--rm",
		"-v", source + ":/config:ro",
		"-v", BackupsVolume + ":/backups",
		"--label", HelperLabel,
		"--name", HelperName,
		"--entrypoint", "sh",
		image, "-c", script,
	}
}

// RemovePartialArgs builds args that delete a snapshot's .partial files.
func RemovePartialArgs(image, name string) []string {
	return []string{
		"run", "--rm",
		"-v", BackupsVolume + ":/backups",
		"--entrypoint", "sh",
		image, "-c", fmt.Sprintf("rm -f /backups/%s.tar.gz.partial /backups/%s.image.partial", name, name),
	}
}

// RestoreArgs builds `docker run --rm` args that clear /config and untar the
// named snapshot back into it. /config is mounted writable here.
func RestoreArgs(source, image, name string) []string {
	script := fmt.Sprintf(
		"set -e; find /config -mindepth 1 -delete; tar xzf /backups/%s.tar.gz -C /config",
		name)
	return []string{
		"run", "--rm",
		"-v", source + ":/config",
		"-v", BackupsVolume + ":/backups",
		"--label", HelperLabel,
		"--name", HelperName,
		"--entrypoint", "sh",
		image, "-c", script,
	}
}

// ListArgs builds args that list the backups volume contents (one per line).
func ListArgs(image string) []string {
	return []string{
		"run", "--rm",
		"-v", BackupsVolume + ":/backups",
		"--entrypoint", "sh",
		image, "-c", "ls -1 /backups 2>/dev/null || true",
	}
}

// ReadMetaArgs builds args that print the recorded image digest for a snapshot.
func ReadMetaArgs(image, name string) []string {
	return []string{
		"run", "--rm",
		"-v", BackupsVolume + ":/backups",
		"--entrypoint", "sh",
		image, "-c", fmt.Sprintf("cat /backups/%s.image 2>/dev/null || true", name),
	}
}

// ParseLatest returns the snapshot base name whose embedded trailing timestamp
// (YYYYMMDD-HHMMSS — the last 15 characters of the base name) is the most
// recent, regardless of prefix. It returns "" when there are no .tar.gz
// entries. Snapshots are written with two prefixes by the launcher:
// "pre-update-<timestamp>" (from update) and "manual-<timestamp>" (from
// backup); sorting by the full base name would incorrectly favour any
// "pre-update-*" entry over a newer "manual-*" entry ('m' < 'p').
func ParseLatest(lsOutput string) string {
	const tsLen = 15 // "YYYYMMDD-HHMMSS"
	best := ""
	bestTS := ""
	for _, line := range strings.Split(lsOutput, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasSuffix(line, ".tar.gz") {
			continue
		}
		base := strings.TrimSuffix(line, ".tar.gz")
		if len(base) < tsLen {
			continue
		}
		ts := base[len(base)-tsLen:]
		if ts > bestTS {
			bestTS = ts
			best = base
		}
	}
	return best
}

// DeleteArgs builds args that delete the named files of the backups volume
// (D18 retention; the names come from autoupdate.SnapshotsToPrune, which
// only ever returns auto-update-<ts>.tar.gz|.image).
func DeleteArgs(image string, files []string) []string {
	paths := make([]string, len(files))
	for i, f := range files {
		paths[i] = "/backups/" + f
	}
	return []string{
		"run", "--rm",
		"-v", BackupsVolume + ":/backups",
		"--entrypoint", "sh",
		image, "-c", "rm -f -- " + strings.Join(paths, " "),
	}
}
