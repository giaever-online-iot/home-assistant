package main

import (
	"errors"
	"strings"
	"testing"

	"github.com/giaever-online-iot/home-assistant/internal/backup"
	"github.com/giaever-online-iot/home-assistant/internal/config"
	"github.com/giaever-online-iot/home-assistant/internal/docker"
)

const (
	haRegistry   = "ghcr.io/home-assistant/home-assistant"
	keyHAImageID = "inspect -f {{.Image}} homeassistant"
	prefixSnap   = "run --rm -v homeassistant-config:/config:ro -v homeassistant-backups:/backups"
)

func keyRepoDigests(ref string) string {
	return "image inspect -f {{range .RepoDigests}}{{println .}}{{end}} " + ref
}

// D25: a failed snapshot run deletes its .partial files, for every caller.
func TestSnapshotFailureRemovesPartials(t *testing.T) {
	f := &fakeRunner{streamErrs: map[string]error{prefixSnap: errors.New("disk full")}}
	cfg, _ := config.Parse([]byte(`{}`))
	if err := snapshotAs(docker.NewWithRunner(f), cfg, "manual-20261215-030000", "sha256:d"); err == nil {
		t.Fatal("snapshotAs returned no error")
	}
	want := strings.Join(backup.RemovePartialArgs(haRegistry+":stable", "manual-20261215-030000"), " ")
	if f.count(want) != 1 {
		t.Errorf("partials not removed; calls %q", f.calls)
	}
}

// D8: the snapshot records HA's digest of image.registry, not the first
// RepoDigest of any repository.
func TestSnapshotRecordsRepoDigest(t *testing.T) {
	f := &fakeRunner{outputs: map[string]string{
		keyHAImageID:                   "sha256:imgid",
		keyRepoDigests("sha256:imgid"): "other/repo@sha256:first\n" + haRegistry + "@sha256:mine",
	}}
	cfg, _ := config.Parse([]byte(`{}`))
	name, err := snapshot(docker.NewWithRunner(f), cfg, "manual")
	if err != nil || !strings.HasPrefix(name, "manual-") {
		t.Fatalf("snapshot = %q, %v", name, err)
	}
	if i := indexOfCall(f.calls, prefixSnap); i < 0 || !strings.Contains(f.calls[i], `"sha256:mine"`) {
		t.Errorf("snapshot call does not record sha256:mine; calls %q", f.calls)
	}
}
