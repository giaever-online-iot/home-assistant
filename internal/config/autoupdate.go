package config

import (
	"fmt"
	"regexp"
	"strconv"
)

// Namespaces are the snap config namespaces the launcher reads, one
// `snapctl get -d <ns>` each (W-15 adds ha-api; W-18 D2 adds auto-update).
var Namespaces = []string{"image", "docker", "ingress", "addons", "ha-api", "auto-update"}

// AutoUpdate is the auto-update.* namespace with defaults applied (D2).
type AutoUpdate struct {
	Enabled bool
	Window  string // HH:MM-HH:MM, local time, may wrap midnight
	Keep    int    // auto-update-* snapshots kept after a successful update
}

type rawAutoUpdate struct {
	Enabled *bool  `json:"enabled"`
	Window  string `json:"window"`
	Keep    *int   `json:"keep"`
}

const (
	defaultWindow = "03:00-05:00"
	defaultKeep   = 3
	minWindow     = 60 // minutes; an hourly tick must land inside (D2)
)

func (r rawAutoUpdate) toSpec() AutoUpdate {
	keep := defaultKeep
	if r.Keep != nil {
		keep = *r.Keep
	}
	return AutoUpdate{
		Enabled: boolOrDefault(r.Enabled, false),
		Window:  orDefault(r.Window, defaultWindow),
		Keep:    keep,
	}
}

// Window is a daily time-of-day window: Start minutes after local midnight,
// lasting Minutes (60..1439); it wraps midnight when Start+Minutes > 1440.
type Window struct {
	Start   int
	Minutes int
}

var windowRE = regexp.MustCompile(`^([01][0-9]|2[0-3]):([0-5][0-9])-([01][0-9]|2[0-3]):([0-5][0-9])$`)

// ParseWindow parses HH:MM-HH:MM (24-hour, two digits each) and rejects a
// window shorter than 60 minutes; equal ends are a 0-minute window.
func ParseWindow(s string) (Window, error) {
	m := windowRE.FindStringSubmatch(s)
	if m == nil {
		return Window{}, fmt.Errorf("want HH:MM-HH:MM in 24-hour local time, e.g. 03:00-05:00")
	}
	n := func(i int) int { v, _ := strconv.Atoi(m[i]); return v }
	start, end := n(1)*60+n(2), n(3)*60+n(4)
	minutes := (end - start + 1440) % 1440
	if minutes < minWindow {
		return Window{}, fmt.Errorf("the window must be at least 60 minutes long, so the hourly check lands in it")
	}
	return Window{Start: start, Minutes: minutes}, nil
}

func (w Window) String() string {
	end := (w.Start + w.Minutes) % 1440
	return fmt.Sprintf("%02d:%02d-%02d:%02d", w.Start/60, w.Start%60, end/60, end%60)
}

func (a AutoUpdate) validate() error {
	if _, err := ParseWindow(a.Window); err != nil {
		return fmt.Errorf("auto-update.window=%q: %w", a.Window, err)
	}
	if a.Keep < 1 {
		return fmt.Errorf("auto-update.keep=%d: keep at least 1 snapshot", a.Keep)
	}
	return nil
}
