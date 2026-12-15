package autoupdate

import (
	"testing"
	"time"

	"github.com/giaever-online-iot/home-assistant/internal/config"
)

func mustWindow(t *testing.T, s string) config.Window {
	t.Helper()
	w, err := config.ParseWindow(s)
	if err != nil {
		t.Fatal(err)
	}
	return w
}

// T2 (D3): the window holds [start, start+length) in local wall-clock time,
// and the occurrence start names the night (windowDone compares it).
func TestOccurrence(t *testing.T) {
	oslo, err := time.LoadLocation("Europe/Oslo")
	if err != nil {
		t.Fatal(err)
	}
	at := func(s string) time.Time {
		v, err := time.ParseInLocation("2006-01-02 15:04", s, oslo)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	cases := []struct {
		window, now string
		in          bool
		start       string // when in
	}{
		{"03:00-05:00", "2026-12-15 02:59", false, ""},
		{"03:00-05:00", "2026-12-15 03:00", true, "2026-12-15 03:00"},
		{"03:00-05:00", "2026-12-15 04:59", true, "2026-12-15 03:00"},
		{"03:00-05:00", "2026-12-15 05:00", false, ""},
		{"23:30-01:00", "2026-12-15 23:29", false, ""},
		{"23:30-01:00", "2026-12-15 23:30", true, "2026-12-15 23:30"},
		{"23:30-01:00", "2026-12-16 00:30", true, "2026-12-15 23:30"},
		{"23:30-01:00", "2026-12-16 01:00", false, ""},
		// DST starts 2026-03-29 02:00 CET → 03:00 CEST: 03:30 is in a
		// 01:00-04:00 window that began at 01:00 CET.
		{"01:00-04:00", "2026-03-29 03:30", true, "2026-03-29 01:00"},
		// DST ends 2026-10-25 03:00 CEST → 02:00 CET; 02:30 is inside.
		{"01:00-04:00", "2026-10-25 02:30", true, "2026-10-25 01:00"},
		// The end is wall-clock 04:00 on both DST nights, not start+3h: a
		// duration-based end would close at 05:00 CEST in March (an hour
		// late) and at 03:00 CET in October (an hour early).
		{"01:00-04:00", "2026-03-29 03:59", true, "2026-03-29 01:00"},
		{"01:00-04:00", "2026-03-29 04:00", false, ""},
		{"01:00-04:00", "2026-10-25 03:59", true, "2026-10-25 01:00"},
		{"01:00-04:00", "2026-10-25 04:00", false, ""},
	}
	for _, tc := range cases {
		start, in := Occurrence(mustWindow(t, tc.window), at(tc.now), oslo)
		if in != tc.in {
			t.Errorf("%s at %s: in = %v, want %v", tc.window, tc.now, in, tc.in)
			continue
		}
		if in && !start.Equal(at(tc.start)) {
			t.Errorf("%s at %s: start = %v, want %s", tc.window, tc.now, start, tc.start)
		}
	}
}

func TestNextStart(t *testing.T) {
	utc := time.UTC
	now := time.Date(2026, 12, 15, 4, 0, 0, 0, utc)
	got := NextStart(mustWindow(t, "03:00-05:00"), now, utc)
	if want := time.Date(2026, 12, 16, 3, 0, 0, 0, utc); !got.Equal(want) {
		t.Errorf("NextStart = %v, want %v", got, want)
	}
	got = NextStart(mustWindow(t, "03:00-05:00"), time.Date(2026, 12, 15, 2, 0, 0, 0, utc), utc)
	if want := time.Date(2026, 12, 15, 3, 0, 0, 0, utc); !got.Equal(want) {
		t.Errorf("NextStart = %v, want %v", got, want)
	}
}

// T2 (D3): docker.timezone picks the zone; empty or unknown falls back to
// the host's local time.
func TestLocation(t *testing.T) {
	if got := Location(""); got != time.Local {
		t.Errorf("Location(\"\") = %v, want time.Local", got)
	}
	if got := Location("Europe/Oslo"); got.String() != "Europe/Oslo" {
		t.Errorf("Location(Europe/Oslo) = %v", got)
	}
	if got := Location("Not/AZone"); got != time.Local {
		t.Errorf("Location(Not/AZone) = %v, want time.Local", got)
	}
}
