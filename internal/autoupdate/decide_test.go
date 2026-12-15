package autoupdate

import (
	"strings"
	"testing"
	"time"
)

var night = time.Date(2026, 12, 14, 3, 5, 0, 0, time.UTC)

// T4 (D9): stage 1 skips, in order, without any network: suspended, a user
// pin, an unknown running digest. Our own auto pin passes.
func TestStage1(t *testing.T) {
	cases := []struct {
		name string
		in   Inputs
		skip string // "" = go on to the pull
	}{
		{"suspended first", Inputs{Suspended: true, ConfigDigest: "sha256:user", Running: ""}, "suspended after a failed rollback"},
		{"user pin", Inputs{ConfigDigest: "sha256:user", Running: "sha256:run"}, "pinned by image.digest, auto-update leaves it"},
		{"user pin, autoPin is another digest", Inputs{ConfigDigest: "sha256:user", AutoPin: "sha256:old", Running: "sha256:run"}, "pinned by image.digest"},
		{"unknown running digest", Inputs{Running: ""}, "cannot compare"},
		{"user pin before an unknown running digest", Inputs{ConfigDigest: "sha256:user", Running: ""}, "pinned by image.digest"},
		{"auto pin passes", Inputs{ConfigDigest: "sha256:old", AutoPin: "sha256:old", Running: "sha256:old"}, ""},
		{"unpinned passes", Inputs{Running: "sha256:run"}, ""},
	}
	for _, tc := range cases {
		skip, msg := Stage1(tc.in)
		if tc.skip == "" {
			if skip {
				t.Errorf("%s: skipped with %q, want to go on", tc.name, msg)
			}
			continue
		}
		if !skip || !strings.HasPrefix(msg, tc.skip) {
			t.Errorf("%s: skip=%v %q, want a skip starting %q", tc.name, skip, msg, tc.skip)
		}
	}
}

// T4 (D9, D14): stage 2 after the pull: bad, then up to date, else update;
// an update unpins only our own pin.
func TestStage2(t *testing.T) {
	bad := &BadDigest{Digest: "sha256:bad", At: night}
	cases := []struct {
		name      string
		in        Inputs
		candidate string
		want      Verdict
	}{
		{"bad candidate", Inputs{Running: "sha256:old", ConfigDigest: "sha256:old", AutoPin: "sha256:old", Bad: bad}, "sha256:bad",
			Verdict{Update: false, Message: "sha256:bad failed on 2026-12-14; waiting for a newer one"}},
		{"bad before up to date", Inputs{Running: "sha256:bad", Bad: bad}, "sha256:bad",
			Verdict{Update: false, Message: "sha256:bad failed on 2026-12-14; waiting for a newer one"}},
		{"up to date", Inputs{Running: "sha256:cur"}, "sha256:cur",
			Verdict{Update: false, Message: "up to date (sha256:cur)"}},
		{"newer, unpinned", Inputs{Running: "sha256:old"}, "sha256:new",
			Verdict{Update: true, Message: "update sha256:old → sha256:new"}},
		{"auto pin + newer than bad", Inputs{Running: "sha256:old", ConfigDigest: "sha256:old", AutoPin: "sha256:old", Bad: bad}, "sha256:newer",
			Verdict{Update: true, Unpin: true, Message: "update sha256:old → sha256:newer"}},
	}
	for _, tc := range cases {
		if got := Stage2(tc.in, tc.candidate); got != tc.want {
			t.Errorf("%s: Stage2 = %+v, want %+v", tc.name, got, tc.want)
		}
	}
}
