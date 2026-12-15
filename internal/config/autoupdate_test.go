package config

import (
	"strings"
	"testing"
)

// T1 (D2): auto-update is off by default, with a 03:00-05:00 window and
// three snapshots kept.
func TestParseAutoUpdateDefaults(t *testing.T) {
	c, err := Parse([]byte(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	want := AutoUpdate{Enabled: false, Window: "03:00-05:00", Keep: 3}
	if c.AutoUpdate != want {
		t.Errorf("AutoUpdate = %+v, want %+v", c.AutoUpdate, want)
	}
	if _, err := c.Validate(); err != nil {
		t.Errorf("defaults must validate: %v", err)
	}
}

func TestParseAutoUpdateOverrides(t *testing.T) {
	c, err := Parse([]byte(`{"auto-update":{"enabled":true,"window":"23:30-01:00","keep":5}}`))
	if err != nil {
		t.Fatal(err)
	}
	want := AutoUpdate{Enabled: true, Window: "23:30-01:00", Keep: 5}
	if c.AutoUpdate != want {
		t.Errorf("AutoUpdate = %+v, want %+v", c.AutoUpdate, want)
	}
}

// T1 (D2): a malformed or short window and keep < 1 are refused, so the
// configure hook rejects the `snap set`; a window that wraps midnight is fine.
func TestValidateAutoUpdate(t *testing.T) {
	cases := []struct {
		in      string
		wantErr string // "" = valid
	}{
		{`{"auto-update":{"window":"25:00-03:00"}}`, `auto-update.window="25:00-03:00"`},
		{`{"auto-update":{"window":"03:00-03:30"}}`, `at least 60 minutes`},
		{`{"auto-update":{"window":"abc"}}`, `auto-update.window="abc"`},
		{`{"auto-update":{"window":"03:00-03:00"}}`, `at least 60 minutes`},
		{`{"auto-update":{"window":"3:00-05:00"}}`, `auto-update.window="3:00-05:00"`},
		{`{"auto-update":{"keep":0}}`, `auto-update.keep=0`},
		{`{"auto-update":{"keep":-1}}`, `auto-update.keep=-1`},
		{`{"auto-update":{"window":"23:30-01:00"}}`, ``},
		{`{"auto-update":{"window":"03:00-04:00","keep":1}}`, ``},
	}
	for _, tc := range cases {
		c, err := Parse([]byte(tc.in))
		if err != nil {
			t.Fatalf("%s: Parse: %v", tc.in, err)
		}
		_, err = c.Validate()
		switch {
		case tc.wantErr == "" && err != nil:
			t.Errorf("%s: unexpected error %v", tc.in, err)
		case tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)):
			t.Errorf("%s: error %v, want one containing %q", tc.in, err, tc.wantErr)
		}
	}
}

func TestParseWindow(t *testing.T) {
	w, err := ParseWindow("23:30-01:00")
	if err != nil {
		t.Fatal(err)
	}
	if w.Start != 23*60+30 || w.Minutes != 90 {
		t.Errorf("ParseWindow(23:30-01:00) = %+v, want Start 1410, Minutes 90", w)
	}
	if w.String() != "23:30-01:00" {
		t.Errorf("String() = %q", w.String())
	}
}

// D2: auto-update joins the namespaces the launcher reads from snapctl.
// Containment, not equality. W-15 added "ha-api" to the same list; both
// must be read (merge of main into W-18).
func TestNamespacesIncludeAutoUpdate(t *testing.T) {
	have := map[string]bool{}
	for _, ns := range Namespaces {
		have[ns] = true
	}
	for _, ns := range []string{"image", "docker", "ingress", "addons", "ha-api", "auto-update"} {
		if !have[ns] {
			t.Errorf("Namespaces = %v, missing %q", Namespaces, ns)
		}
	}
}
