package docker

import (
	"fmt"
	"strings"
	"time"
)

// normalizeRepo puts a repository name in the familiar form docker uses in
// RepoDigests: Docker Hub's docker.io/ and library/ prefixes dropped.
func normalizeRepo(r string) string {
	for _, p := range []string{"docker.io/", "index.docker.io/"} {
		r = strings.TrimPrefix(r, p)
	}
	return strings.TrimPrefix(r, "library/")
}

// RepoDigest is the digest ("sha256:…") under which repo knows the image
// ref (a tag, a repo@digest or an image ID), or "" when the image carries no
// digest of repo (D8). Other repositories' digests are ignored, so the
// order docker lists them in does not matter.
func (c *Client) RepoDigest(ref, repo string) (string, error) {
	out, err := c.r.Output("image", "inspect", "-f", "{{range .RepoDigests}}{{println .}}{{end}}", ref)
	if err != nil {
		return "", err
	}
	want := normalizeRepo(repo)
	for _, line := range strings.Split(out, "\n") {
		name, digest, ok := strings.Cut(strings.TrimSpace(line), "@")
		if ok && normalizeRepo(name) == want {
			return digest, nil
		}
	}
	return "", nil
}

// ContainerRepoDigest is RepoDigest of the named container's image.
func (c *Client) ContainerRepoDigest(name, repo string) (string, error) {
	id, err := c.r.Output("inspect", "-f", "{{.Image}}", name)
	if err != nil {
		return "", err
	}
	return c.RepoDigest(id, repo)
}

// StopTimeout is `docker stop -t <seconds>`, so HA can finish its shutdown
// and close the recorder before a snapshot (D12).
func (c *Client) StopTimeout(name string, seconds int) error {
	return c.r.Stream("stop", "-t", fmt.Sprint(seconds), name)
}

// ContainerState is the part of State the health check reads (D10).
type ContainerState struct {
	Running    bool
	Restarting bool
	StartedAt  time.Time
}

func (c *Client) ContainerState(name string) (ContainerState, error) {
	out, err := c.r.Output("inspect", "-f", "{{.State.Running}} {{.State.Restarting}} {{.State.StartedAt}}", name)
	if err != nil {
		return ContainerState{}, err
	}
	f := strings.Fields(out)
	if len(f) != 3 {
		return ContainerState{}, fmt.Errorf("unexpected container state %q", out)
	}
	started, err := time.Parse(time.RFC3339Nano, f[2])
	if err != nil {
		return ContainerState{}, err
	}
	return ContainerState{Running: f[0] == "true", Restarting: f[1] == "true", StartedAt: started}, nil
}

// LogsSince is the container's log from since on, stdout and stderr merged:
// HA logs to stderr (D10, re-review R2).
func (c *Client) LogsSince(name string, since time.Time) (string, error) {
	return c.r.CombinedOutput("logs", "--since", since.UTC().Format(time.RFC3339Nano), name)
}

// RepoImages maps each local image ID of repo to its digests (none for an
// image without one), for the D19 cleanup.
func (c *Client) RepoImages(repo string) (map[string][]string, error) {
	out, err := c.r.Output("images", "--digests", "--no-trunc", "--format", "{{.ID}} {{.Digest}}", repo)
	if err != nil {
		return nil, err
	}
	images := map[string][]string{}
	for _, line := range strings.Split(out, "\n") {
		id, digest, _ := strings.Cut(strings.TrimSpace(line), " ")
		if id == "" {
			continue
		}
		have := images[id]
		if strings.HasPrefix(digest, "sha256:") && !contains(have, digest) {
			have = append(have, digest)
		}
		images[id] = have
	}
	return images, nil
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// RemoveImage is `docker image rm <id>`, never forced: an image a container
// still uses fails harmlessly (D19).
func (c *Client) RemoveImage(id string) error {
	_, err := c.r.Output("image", "rm", id)
	return err
}
