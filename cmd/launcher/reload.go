package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/giaever-online-iot/home-assistant/internal/config"
	"github.com/giaever-online-iot/home-assistant/internal/docker"
	"github.com/giaever-online-iot/home-assistant/internal/dockerargs"
	"github.com/giaever-online-iot/home-assistant/internal/haapi"
	"github.com/giaever-online-iot/home-assistant/internal/reconcile"
)

// ingressResult is applyIngress's three-state result (W-15 D8-result).
type ingressResult int

const (
	ingressNone      ingressResult = iota // nothing to apply
	ingressReloaded                       // applied through ingress.reload
	ingressRestarted                      // applied by restarting HA
)

// haReconcileOf picks HA's result out of a Set's results. A missing one
// counts as an error, so the panel change restarts (D8c).
func haReconcileOf(results []reconcile.Result) haReconcile {
	for _, r := range results {
		if r.Name == dockerargs.ContainerName {
			return haReconcile{Action: r.Action, Err: r.Err}
		}
	}
	return haReconcile{Action: reconcile.ActionNone, Err: errors.New("no reconcile result for Home Assistant")}
}

// haClient is what reloadOrRestart needs of *haapi.Client.
type haClient interface {
	State(ctx context.Context) (string, haapi.Outcome)
	CallService(ctx context.Context, domain, service string, data any) haapi.Outcome
}

// newHAClient builds the client; tests replace it with a fake.
var newHAClient = func(port int, token string) haClient {
	return haapi.NewClient(port, token, haapi.Options{})
}

// haAPIDir is $SNAP_COMMON/ha-api (D2), or "" outside a snap, where no token
// can be stored.
func haAPIDir() string {
	common := os.Getenv("SNAP_COMMON")
	if common == "" {
		return ""
	}
	return filepath.Join(common, "ha-api")
}

// markFor writes the D9 marker for a 401 or a 403; other outcomes write none.
func markFor(dir string, o haapi.Outcome, now time.Time) error {
	switch o.Kind {
	case haapi.OutcomeUnauthorized:
		return haapi.Mark(dir, haapi.MarkRejected, o.Status, now)
	case haapi.OutcomeBanned:
		return haapi.Mark(dir, haapi.MarkBanned, o.Status, now)
	}
	return nil
}

// installedIngressVersion is hass_ingress's manifest version, "" when it
// cannot be read or parsed.
func installedIngressVersion(cli *docker.Client) string {
	raw, err := cli.ReadFile(dockerargs.ContainerName, hassIngressManifestPath)
	if err != nil {
		return ""
	}
	var m struct {
		Version string `json:"version"`
	}
	if json.Unmarshal([]byte(raw), &m) != nil {
		return ""
	}
	return m.Version
}

// reloadOrRestart applies a panel change (W-15 D8): ingress.reload when every
// row holds, else `docker restart` as today with one reason line. prefix
// names the change ("Wrote 2 ingress panel(s)"); n is the panel count.
func reloadOrRestart(cli *docker.Client, cfg config.Config, force bool, ha haReconcile, n int, prefix string, w io.Writer) (ingressResult, error) {
	restart := func(reason string) (ingressResult, error) {
		if reason == "" {
			fmt.Fprintf(w, "%s; restarting Home Assistant…\n", prefix)
		} else {
			fmt.Fprintf(w, "%s; restarting Home Assistant (%s)\n", prefix, reason)
		}
		return ingressRestarted, cli.Restart(dockerargs.ContainerName)
	}
	dir := haAPIDir()
	token, tokenErr := haapi.LoadToken(dir)
	marker, marked := haapi.Marker(dir)
	reload, reason := reloadDecision(reloadInputs{
		Force: force, HA: ha, TokenErr: tokenErr, Marker: marker, Marked: marked,
		Manifest: func() string { return installedIngressVersion(cli) },
	})
	if !reload {
		return restart(reason)
	}
	client := newHAClient(cfg.HAPort(), token)
	ctx := context.Background()
	state, o := client.State(ctx)
	if ok, reason := readyReason(state, o); !ok {
		return restart(withMark(reason, markFor(dir, o, time.Now())))
	}
	if o := client.CallService(ctx, "ingress", "reload", nil); !o.OK() {
		return restart(withMark(outcomeReason(o), markFor(dir, o, time.Now())))
	}
	fmt.Fprintf(w, "Reloaded %d ingress panel(s) without restarting Home Assistant.\n", n)
	return ingressReloaded, nil
}

// withMark keeps the restart to one line when the marker cannot be written.
func withMark(reason string, err error) string {
	if err == nil {
		return reason
	}
	return reason + "; the marker could not be written: " + err.Error()
}
