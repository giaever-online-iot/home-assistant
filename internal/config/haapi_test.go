package config

import (
	"strings"
	"testing"
)

// T5 (W-15 D7, D4): ha-api.port parses numbers and strings, defaults to
// 8123, and model B always calls 8123.
func TestHAPort(t *testing.T) {
	cases := []struct {
		in   string
		want int
	}{
		{`{}`, 8123},
		{`{"ha-api":{"port":8124}}`, 8124},
		{`{"ha-api":{"port":"8125"}}`, 8125},
		{`{"ha-api":{"port":8124},"docker":{"network":"ha-addons"}}`, 8123},
	}
	for _, tc := range cases {
		c, err := Parse([]byte(tc.in))
		if err != nil {
			t.Fatalf("%s: %v", tc.in, err)
		}
		if got := c.HAPort(); got != tc.want {
			t.Errorf("%s: HAPort = %d, want %d", tc.in, got, tc.want)
		}
	}
}

// T5: out-of-range and non-numeric ports are fatal, without quoting the value.
func TestValidateHAAPIPort(t *testing.T) {
	for _, v := range []string{`0`, `65536`, `"abc"`, `-1`, `{"x":1}`} {
		c, err := Parse([]byte(`{"ha-api":{"port":` + v + `}}`))
		if err != nil {
			t.Fatalf("%s: %v", v, err)
		}
		_, err = c.Validate()
		if err == nil || err.Error() != "ha-api.port must be a port number from 1 to 65535" {
			t.Errorf("port %s: err = %v", v, err)
		}
	}
	c, _ := Parse([]byte(`{"ha-api":{"port":8124}}`))
	if w, err := c.Validate(); err != nil || len(w) != 0 {
		t.Errorf("port 8124 under model A: warnings %q, err %v; want neither", w, err)
	}
}

// T5 (D4): under model B a port other than 8123 is a warning, not an error.
func TestValidateHAAPIPortModelB(t *testing.T) {
	c, _ := Parse([]byte(`{"docker":{"network":"ha-addons"},"ha-api":{"port":8124}}`))
	w, err := c.Validate()
	if err != nil {
		t.Fatal(err)
	}
	want := `ha-api.port=8124 is ignored under docker.network="ha-addons": the snap publishes Home Assistant on 8123 and calls it there`
	found := false
	for _, s := range w {
		found = found || s == want
	}
	if !found {
		t.Errorf("warnings %q lack %q", w, want)
	}
	c, _ = Parse([]byte(`{"docker":{"network":"ha-addons"},"ha-api":{"port":8123}}`))
	w, _ = c.Validate()
	for _, s := range w {
		if strings.Contains(s, "ha-api.port") {
			t.Errorf("port 8123 under model B warned: %q", s)
		}
	}
}

// T5, M11 (D2b): any ha-api key but port is fatal, and the message names the
// key and the right command but never the value.
func TestValidateRejectsHAAPIToken(t *testing.T) {
	const secret = "eyJhbGciOiJIUzI1NiJ9.c2VjcmV0.c2VjcmV0"
	for _, key := range []string{"token", "access-token"} {
		c, err := Parse([]byte(`{"ha-api":{"` + key + `":"` + secret + `","port":8123}}`))
		if err != nil {
			t.Fatal(err)
		}
		_, err = c.Validate()
		want := "ha-api." + key + " is not a snap option; store the HA token with: sudo home-assistant.api-token set (see README)"
		if err == nil || err.Error() != want {
			t.Errorf("%s: err = %v, want %q", key, err, want)
		}
		if err != nil && strings.Contains(err.Error(), secret) {
			t.Errorf("%s: the error quotes the value", key)
		}
	}
}
