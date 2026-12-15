// Package autoupdate holds the pure parts of the opt-in automatic HA image
// update (W-18): the window, the state file, the decision, the health check,
// the retention selections and the recovery table. The orchestration that
// calls docker lives in cmd/launcher/autoupdate*.go.
package autoupdate

import (
	"time"

	"github.com/giaever-online-iot/home-assistant/internal/config"
)

// Location is the zone the window is read in (D3): docker.timezone when it
// names a known zone, else the host's local time.
func Location(tz string) *time.Location {
	if tz == "" {
		return time.Local
	}
	loc, err := time.LoadLocation(tz)
	if err != nil {
		return time.Local
	}
	return loc
}

// startOn is the window's start on the calendar day of t in loc.
func startOn(w config.Window, t time.Time, loc *time.Location) time.Time {
	y, m, d := t.In(loc).Date()
	return time.Date(y, m, d, w.Start/60, w.Start%60, 0, 0, loc)
}

// end is the window's wall-clock end for an occurrence starting at start.
func end(w config.Window, start time.Time, loc *time.Location) time.Time {
	y, m, d := start.In(loc).Date()
	return time.Date(y, m, d, w.Start/60, w.Start%60+w.Minutes, 0, 0, loc)
}

// Occurrence reports whether now is inside the window and, if so, the start
// of that occurrence: today's start, or yesterday's for a window that wraps
// midnight (D3, D5).
func Occurrence(w config.Window, now time.Time, loc *time.Location) (start time.Time, in bool) {
	for _, s := range []time.Time{startOn(w, now, loc), startOn(w, now.In(loc).AddDate(0, 0, -1), loc)} {
		if !now.Before(s) && now.Before(end(w, s, loc)) {
			return s, true
		}
	}
	return time.Time{}, false
}

// NextStart is the first window start strictly after now (for status).
func NextStart(w config.Window, now time.Time, loc *time.Location) time.Time {
	s := startOn(w, now, loc)
	if s.After(now) {
		return s
	}
	return startOn(w, now.In(loc).AddDate(0, 0, 1), loc)
}
