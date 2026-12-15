package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"time"

	"github.com/charmbracelet/x/term"

	"github.com/giaever-online-iot/home-assistant/internal/haapi"
)

const (
	apiTokenUsage     = "usage: home-assistant.api-token <set|unset|status|check> (set reads the token from stdin)"
	apiTokenNeedsRoot = "api-token needs root: run it with sudo"
)

// apiTokenEnv is what runAPIToken touches, so tests can fake every part.
type apiTokenEnv struct {
	dir        string // $SNAP_COMMON/ha-api
	euid       int
	stdin      io.Reader
	stdinTTY   bool
	readHidden func() ([]byte, error) // no-echo read, used when stdinTTY
	stdout     io.Writer
	stderr     io.Writer
	port       func() (int, error) // HA's API port from snap config (D4)
	client     func(port int, token string) haClient
	now        func() time.Time
}

func defaultAPITokenEnv() apiTokenEnv {
	return apiTokenEnv{
		dir:        haAPIDir(),
		euid:       os.Geteuid(),
		stdin:      os.Stdin,
		stdinTTY:   term.IsTerminal(os.Stdin.Fd()),
		readHidden: func() ([]byte, error) { return term.ReadPassword(os.Stdin.Fd()) },
		stdout:     os.Stdout,
		stderr:     os.Stderr,
		port: func() (int, error) {
			cfg, err := loadConfig()
			if err != nil {
				return 0, err
			}
			return cfg.HAPort(), nil
		},
		client: func(port int, token string) haClient { return newHAClient(port, token) },
		now:    time.Now,
	}
}

// runAPIToken is `home-assistant.api-token` (W-15 D2a): set, unset, status
// and check, all root-only and docker-free. Nothing it prints or returns
// contains the token or its arguments.
func runAPIToken(args []string, env apiTokenEnv) error {
	if len(args) != 1 {
		return errors.New(apiTokenUsage)
	}
	sub := args[0]
	switch sub {
	case "set", "unset", "status", "check":
	default:
		return errors.New(apiTokenUsage)
	}
	if env.dir == "" {
		return errors.New("api-token runs only inside the snap ($SNAP_COMMON is not set)")
	}
	if env.euid != 0 {
		return errors.New(apiTokenNeedsRoot)
	}
	if err := haapi.CheckAccess(env.dir); err != nil {
		if errors.Is(err, fs.ErrPermission) {
			return errors.New(apiTokenNeedsRoot)
		}
		return err
	}
	switch sub {
	case "set":
		return apiTokenSet(env)
	case "unset":
		if err := haapi.RemoveToken(env.dir); err != nil {
			return err
		}
		fmt.Fprintln(env.stdout, "HA API token removed; panel changes restart Home Assistant again. Delete the token in Home Assistant too (Profile → Security).")
		return nil
	case "status":
		return apiTokenStatus(env)
	default:
		return apiTokenCheck(env)
	}
}

func apiTokenSet(env apiTokenEnv) error {
	in := env.stdin
	if env.stdinTTY {
		fmt.Fprint(env.stderr, "Home Assistant long-lived access token (input hidden): ")
		b, err := env.readHidden()
		fmt.Fprintln(env.stderr)
		if err != nil {
			return errors.New("reading the token failed")
		}
		in = bytes.NewReader(b)
	}
	tok, err := haapi.ReadToken(in)
	if err != nil {
		return err
	}
	if err := haapi.SaveToken(env.dir, tok); err != nil {
		return err
	}
	fmt.Fprintln(env.stdout, "HA API token stored. Test it with: sudo home-assistant.api-token check")
	return nil
}

func apiTokenStatus(env apiTokenEnv) error {
	stored, err := haapi.TokenStored(env.dir)
	switch {
	case errors.Is(err, haapi.ErrNotSet):
		fmt.Fprintln(env.stdout, "not set")
	case errors.Is(err, fs.ErrPermission):
		return errors.New(apiTokenNeedsRoot)
	case err != nil:
		return err
	default:
		fmt.Fprintf(env.stdout, "set (stored %s)\n", stored.Local().Format(markerDate))
	}
	if m, ok := haapi.Marker(env.dir); ok {
		fmt.Fprintln(env.stdout, markerLine(m))
	}
	return nil
}

// markerLine is status's line for a D9 marker.
func markerLine(m haapi.MarkerInfo) string {
	if m.Kind == haapi.MarkBanned {
		return "marker: banned (403) on " + markerWhen(m.At) + ": remove this address from /config/ip_bans.yaml, restart HA, then run: sudo home-assistant.api-token check"
	}
	return "marker: rejected (401) on " + markerWhen(m.At) + ": store a new token with: sudo home-assistant.api-token set"
}

// apiTokenCheck sends one GET /api/config (D2a). It is the one path that
// sends the token while a rejected marker is set; a 200 clears only banned.
func apiTokenCheck(env apiTokenEnv) error {
	tok, err := haapi.LoadToken(env.dir)
	if errors.Is(err, haapi.ErrNotSet) {
		return errors.New("not set: store a token with: sudo home-assistant.api-token set")
	}
	if err != nil {
		return err
	}
	port, err := env.port()
	if err != nil {
		return err
	}
	state, o := env.client(port, tok).State(context.Background())
	switch o.Kind {
	case haapi.OutcomeOK:
		if err := haapi.ClearMarker(env.dir, haapi.MarkBanned); err != nil {
			return err
		}
		fmt.Fprintf(env.stdout, "valid (state %s; admin rights not checked: the first reload proves them)\n", state)
		return nil
	case haapi.OutcomeUnauthorized:
		return withMarkErr(errors.New("rejected (401)"), markFor(env.dir, o, env.now()))
	case haapi.OutcomeBanned:
		return withMarkErr(errors.New("banned (403: this address is in /config/ip_bans.yaml)"), markFor(env.dir, o, env.now()))
	case haapi.OutcomeUnreachable:
		return fmt.Errorf("unreachable (%s)", o.Detail)
	}
	return fmt.Errorf("unreachable (%s)", o.String())
}

// withMarkErr keeps check's verdict and adds that the marker was not written.
func withMarkErr(verdict, markErr error) error {
	if markErr == nil {
		return verdict
	}
	return errors.Join(verdict, fmt.Errorf("the marker could not be written: %w", markErr))
}
