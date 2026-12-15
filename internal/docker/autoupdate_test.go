package docker

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

const (
	haRepo   = "ghcr.io/home-assistant/home-assistant"
	keyImgID = "inspect -f {{.Image}} homeassistant"
)

func repoDigestsKey(ref string) string {
	return "image inspect -f {{range .RepoDigests}}{{println .}}{{end}} " + ref
}

// T19 (D8): an image carrying RepoDigests of two repositories yields the one
// of image.registry, whatever the order; none of it gives "".
func TestRepoDigestFiltersByRepository(t *testing.T) {
	f := &fakeRunner{outputs: map[string]string{
		repoDigestsKey("ghcr.io/home-assistant/home-assistant:stable"): "homeassistant/home-assistant@sha256:hub\n" + haRepo + "@sha256:ghcr\n",
		repoDigestsKey("local:dev"):                                    "other/repo@sha256:x\n",
	}}
	c := NewWithRunner(f)
	if got, err := c.RepoDigest(haRepo+":stable", haRepo); err != nil || got != "sha256:ghcr" {
		t.Errorf("RepoDigest = %q, %v; want sha256:ghcr", got, err)
	}
	if got, err := c.RepoDigest("local:dev", haRepo); err != nil || got != "" {
		t.Errorf("RepoDigest(no digest of the repo) = %q, %v; want \"\"", got, err)
	}
}

// D8: Docker Hub names compare in their familiar form (RepoDigests drop
// docker.io/ and library/).
func TestRepoDigestDockerHubNames(t *testing.T) {
	f := &fakeRunner{outputs: map[string]string{
		repoDigestsKey("docker.io/homeassistant/home-assistant:stable"): "homeassistant/home-assistant@sha256:hub\n",
	}}
	got, _ := NewWithRunner(f).RepoDigest("docker.io/homeassistant/home-assistant:stable", "docker.io/homeassistant/home-assistant")
	if got != "sha256:hub" {
		t.Errorf("RepoDigest = %q, want sha256:hub", got)
	}
}

func TestContainerRepoDigest(t *testing.T) {
	f := &fakeRunner{outputs: map[string]string{
		keyImgID:                       "sha256:imgid",
		repoDigestsKey("sha256:imgid"): "other/repo@sha256:first\n" + haRepo + "@sha256:mine\n",
	}}
	if got, err := NewWithRunner(f).ContainerRepoDigest("homeassistant", haRepo); err != nil || got != "sha256:mine" {
		t.Errorf("ContainerRepoDigest = %q, %v; want sha256:mine (M23: not the first of any repo)", got, err)
	}
}

// D12: auto-update stops HA with a 120 s grace, not docker's 10 s.
func TestStopTimeout(t *testing.T) {
	f := &fakeRunner{}
	if err := NewWithRunner(f).StopTimeout("homeassistant", 120); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(f.calls[0], " "); got != "stop -t 120 homeassistant" {
		t.Errorf("call = %q", got)
	}
}

// D10: running, restarting and StartedAt in one inspect.
func TestContainerState(t *testing.T) {
	f := &fakeRunner{outputs: map[string]string{
		"inspect -f {{.State.Running}} {{.State.Restarting}} {{.State.StartedAt}} homeassistant": "true false 2026-12-15T03:10:00.5Z",
	}}
	st, err := NewWithRunner(f).ContainerState("homeassistant")
	want := ContainerState{Running: true, Restarting: false, StartedAt: time.Date(2026, 12, 15, 3, 10, 0, 500000000, time.UTC)}
	if err != nil || st != want {
		t.Errorf("ContainerState = %+v, %v; want %+v", st, err, want)
	}
}

// D10/R2: the log is read through CombinedOutput (stdout and stderr merged).
func TestLogsSinceUsesCombinedOutput(t *testing.T) {
	since := time.Date(2026, 12, 15, 3, 10, 0, 0, time.UTC)
	f := &fakeRunner{combined: map[string]string{
		"logs --since 2026-12-15T03:10:00Z homeassistant": "line on stderr",
	}}
	got, err := NewWithRunner(f).LogsSince("homeassistant", since)
	if err != nil || got != "line on stderr" {
		t.Errorf("LogsSince = %q, %v", got, err)
	}
}

// T20 (R2, M27): HA logs to stderr; the real runner's CombinedOutput returns
// it, where Output would return nothing.
func TestExecRunnerCombinedOutputReadsStderr(t *testing.T) {
	script := filepath.Join(t.TempDir(), "fake-docker")
	body := "#!/bin/sh\necho 'Activating recovery mode' >&2\n"
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	got, err := New(script).LogsSince("homeassistant", time.Now())
	if err != nil || !strings.Contains(got, "Activating recovery mode") {
		t.Errorf("LogsSince via the real runner = %q, %v; want the stderr line", got, err)
	}
	if out, _ := (execRunner{bin: script}).Output("logs"); out != "" {
		t.Errorf("Output = %q; the test assumes Output drops stderr", out)
	}
}

// D19: images of one repository, grouped by ID with their digests.
func TestRepoImages(t *testing.T) {
	f := &fakeRunner{outputs: map[string]string{
		"images --digests --no-trunc --format {{.ID}} {{.Digest}} " + haRepo: "sha256:a sha256:da\nsha256:b sha256:db\nsha256:a sha256:da\nsha256:c <none>",
	}}
	got, err := NewWithRunner(f).RepoImages(haRepo)
	want := map[string][]string{"sha256:a": {"sha256:da"}, "sha256:b": {"sha256:db"}, "sha256:c": nil}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("RepoImages = %v, %v; want %v", got, err, want)
	}
}

// D19: never -f; an in-use image fails harmlessly.
func TestRemoveImage(t *testing.T) {
	f := &fakeRunner{}
	_ = NewWithRunner(f).RemoveImage("sha256:a")
	if got := strings.Join(f.calls[0], " "); got != "image rm sha256:a" {
		t.Errorf("call = %q, want image rm sha256:a", got)
	}
}
