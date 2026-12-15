package main

import (
	"errors"
	"strings"
	"time"

	"github.com/giaever-online-iot/home-assistant/internal/haapi"
	"github.com/giaever-online-iot/home-assistant/internal/reconcile"
)

// haReconcile is HA's own result from this reconcile, for D8 row 2.
// `ingress sync` passes the zero value with Action none.
type haReconcile struct {
	Action reconcile.Action
	Err    error
}

// reloadFloor is the oldest hass_ingress whose reload_config was read (D8
// row 5). It is not the pin: raise it only after re-reading reload_config.
const reloadFloor = "1.4.0"

const markerDate = "2006-01-02 15:04"

func markerWhen(at time.Time) string {
	if at.IsZero() {
		return "an unknown date"
	}
	return at.Local().Format(markerDate)
}

// reloadInputs are D8 rows 1–5's facts. Manifest is read lazily, only when
// rows 1–4 pass.
type reloadInputs struct {
	Force    bool
	HA       haReconcile
	TokenErr error // nil: a token is stored; haapi.ErrNotSet: none
	Marker   haapi.MarkerInfo
	Marked   bool
	Manifest func() string // hass_ingress's manifest version, "" if unreadable
}

// reloadDecision is D8 rows 1–5, in order. reason is the restart's reason
// ("" for --force, which restarts without one).
func reloadDecision(in reloadInputs) (reload bool, reason string) {
	switch {
	case in.Force:
		return false, ""
	case in.HA.Err != nil || in.HA.Action != reconcile.ActionNone:
		return false, "it was just started; a reload could race its own setup"
	case errors.Is(in.TokenErr, haapi.ErrNotSet):
		return false, `no HA API token: see "Panel changes without a restart" in the README`
	case in.TokenErr != nil:
		return false, "the HA API token could not be read: " + in.TokenErr.Error()
	case in.Marked && in.Marker.Kind == haapi.MarkBanned:
		return false, "HA banned this address on " + markerWhen(in.Marker.At) + ": remove it from /config/ip_bans.yaml, restart HA, then run: sudo home-assistant.api-token check"
	case in.Marked:
		return false, "the HA API token was rejected on " + markerWhen(in.Marker.At) + "; store a new one with: sudo home-assistant.api-token set"
	}
	raw := strings.TrimSpace(in.Manifest())
	v, ok := parsePluginVersion(raw)
	floor, _ := parsePluginVersion(reloadFloor)
	if !ok {
		return false, "hass_ingress version unknown has no verified reload; " + reloadFloor + " or later does"
	}
	if comparePluginVersion(v, floor) < 0 {
		return false, "hass_ingress " + raw + " has no verified reload; " + reloadFloor + " or later does"
	}
	return true, ""
}

// readyReason is D8 row 6: the readiness request must succeed with RUNNING.
func readyReason(state string, o haapi.Outcome) (ok bool, reason string) {
	if !o.OK() {
		return false, outcomeReason(o)
	}
	if state != "RUNNING" {
		return false, "Home Assistant is " + state + ", not RUNNING"
	}
	return true, ""
}

// outcomeReason is D8 row 7's reason for a failed request.
func outcomeReason(o haapi.Outcome) string {
	switch o.Kind {
	case haapi.OutcomeBadRequest:
		return "ingress.reload is not available yet (hass_ingress not loaded)"
	case haapi.OutcomeUnauthorized:
		return "the HA API token was rejected (401); store a new one with: sudo home-assistant.api-token set"
	case haapi.OutcomeBanned:
		return "HA has banned this address (403); remove it from /config/ip_bans.yaml and restart HA"
	}
	return o.String()
}
