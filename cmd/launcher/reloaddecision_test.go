package main

import (
	"errors"
	"testing"
	"time"

	"github.com/giaever-online-iot/home-assistant/internal/haapi"
	"github.com/giaever-online-iot/home-assistant/internal/reconcile"
)

// T3, M5, M7, M17, M22: D8 rows 1–5, in order, with their reasons.
func TestReloadDecision(t *testing.T) {
	at := time.Date(2026, 12, 15, 10, 30, 0, 0, time.Local)
	ok := reloadInputs{HA: haReconcile{Action: reconcile.ActionNone}, Manifest: func() string { return "1.4.0" }}
	with := func(f func(*reloadInputs)) reloadInputs { in := ok; f(&in); return in }
	cases := []struct {
		name   string
		in     reloadInputs
		reload bool
		reason string
	}{
		{"all rows hold", ok, true, ""},
		{"force", with(func(in *reloadInputs) { in.Force = true }), false, ""},
		{"HA created", with(func(in *reloadInputs) { in.HA.Action = reconcile.ActionCreated }), false, "it was just started; a reload could race its own setup"},
		{"HA recreated", with(func(in *reloadInputs) { in.HA.Action = reconcile.ActionRecreated }), false, "it was just started; a reload could race its own setup"},
		{"HA started", with(func(in *reloadInputs) { in.HA.Action = reconcile.ActionStarted }), false, "it was just started; a reload could race its own setup"},
		{"HA reconcile errored", with(func(in *reloadInputs) { in.HA.Err = errors.New("boom") }), false, "it was just started; a reload could race its own setup"},
		{"no token", with(func(in *reloadInputs) { in.TokenErr = haapi.ErrNotSet }), false, `no HA API token: see "Panel changes without a restart" in the README`},
		{"token unreadable", with(func(in *reloadInputs) { in.TokenErr = errors.New("x") }), false, "the HA API token could not be read: x"},
		{"rejected marker", with(func(in *reloadInputs) {
			in.Marked, in.Marker = true, haapi.MarkerInfo{Kind: haapi.MarkRejected, Status: 401, At: at}
		}), false, "the HA API token was rejected on 2026-12-15 10:30; store a new one with: sudo home-assistant.api-token set"},
		{"banned marker", with(func(in *reloadInputs) {
			in.Marked, in.Marker = true, haapi.MarkerInfo{Kind: haapi.MarkBanned, Status: 403, At: at}
		}), false, "HA banned this address on 2026-12-15 10:30: remove it from /config/ip_bans.yaml, restart HA, then run: sudo home-assistant.api-token check"},
		{"1.3.2", with(func(in *reloadInputs) { in.Manifest = func() string { return "1.3.2" } }), false, "hass_ingress 1.3.2 has no verified reload; 1.4.0 or later does"},
		{"1.5.0b1", with(func(in *reloadInputs) { in.Manifest = func() string { return "1.5.0b1" } }), true, ""},
		{"unreadable", with(func(in *reloadInputs) { in.Manifest = func() string { return "" } }), false, "hass_ingress version unknown has no verified reload; 1.4.0 or later does"},
		{"garbage", with(func(in *reloadInputs) { in.Manifest = func() string { return "x.y" } }), false, "hass_ingress version unknown has no verified reload; 1.4.0 or later does"},
	}
	for _, tc := range cases {
		reload, reason := reloadDecision(tc.in)
		if reload != tc.reload || reason != tc.reason {
			t.Errorf("%s: (%v, %q), want (%v, %q)", tc.name, reload, reason, tc.reload, tc.reason)
		}
	}
	// Rows 1–4 decide without reading the manifest (a docker exec).
	read := false
	reloadDecision(reloadInputs{Force: true, Manifest: func() string { read = true; return "1.4.0" }})
	if read {
		t.Error("--force read the hass_ingress manifest")
	}
}

// T3, M18: D8 row 6 — only RUNNING is ready; a failed request gives its
// row-7 reason.
func TestReadyReason(t *testing.T) {
	okOutcome := haapi.Outcome{Kind: haapi.OutcomeOK, Status: 200}
	cases := []struct {
		state  string
		o      haapi.Outcome
		ok     bool
		reason string
	}{
		{"RUNNING", okOutcome, true, ""},
		{"STARTING", okOutcome, false, "Home Assistant is STARTING, not RUNNING"},
		{"STOPPING", okOutcome, false, "Home Assistant is STOPPING, not RUNNING"},
		{"NOT_RUNNING", okOutcome, false, "Home Assistant is NOT_RUNNING, not RUNNING"},
		{"", haapi.Outcome{Kind: haapi.OutcomeUnauthorized, Status: 401}, false, "the HA API token was rejected (401); store a new one with: sudo home-assistant.api-token set"},
	}
	for _, tc := range cases {
		ok, reason := readyReason(tc.state, tc.o)
		if ok != tc.ok || reason != tc.reason {
			t.Errorf("%s/%v: (%v, %q), want (%v, %q)", tc.state, tc.o.Kind, ok, reason, tc.ok, tc.reason)
		}
	}
}

// T4: D8 row 7's reasons by outcome.
func TestOutcomeReason(t *testing.T) {
	cases := map[haapi.Outcome]string{
		{Kind: haapi.OutcomeBadRequest, Status: 400}:          "ingress.reload is not available yet (hass_ingress not loaded)",
		{Kind: haapi.OutcomeUnauthorized, Status: 401}:        "the HA API token was rejected (401); store a new one with: sudo home-assistant.api-token set",
		{Kind: haapi.OutcomeBanned, Status: 403}:              "HA has banned this address (403); remove it from /config/ip_bans.yaml and restart HA",
		{Kind: haapi.OutcomeStopping, Status: 503}:            "Home Assistant is stopping",
		{Kind: haapi.OutcomeUnreachable, Detail: "timed out"}: "Home Assistant API not reachable (timed out)",
		{Kind: haapi.OutcomeOther, Status: 500}:               "Home Assistant answered 500",
	}
	for o, want := range cases {
		if got := outcomeReason(o); got != want {
			t.Errorf("%+v: %q, want %q", o, got, want)
		}
	}
}
