// internal/reconcile/reconcile_test.go
package reconcile

import (
	"errors"
	"strings"
	"testing"
)

type fakeDocker struct {
	exists, running            bool
	hash                       string
	ran, removed, strt, pulled bool

	labeled      []string         // ListByLabel result
	removedNames []string         // every Remove call, in order
	runErrs      map[string]error // fail Run when args contain this substring
	pullErr      error
	order        []string        // "pull", "remove", "run" and the test's "hook", in call order
	images       map[string]bool // ImageExists answers (D26)
	imageErr     error           // ImageExists fails (default nil)
	inspected    bool            // ImageExists was asked
}

func (f *fakeDocker) Exists(string) (bool, error)             { return f.exists, nil }
func (f *fakeDocker) Running(string) (bool, error)            { return f.running, nil }
func (f *fakeDocker) SpecHash(string, string) (string, error) { return f.hash, nil }
func (f *fakeDocker) Start(string) error                      { f.strt = true; return nil }

func (f *fakeDocker) Pull(string) error {
	f.pulled = true
	f.order = append(f.order, "pull")
	return f.pullErr
}

func (f *fakeDocker) Remove(name string) error {
	f.removed = true
	f.removedNames = append(f.removedNames, name)
	f.order = append(f.order, "remove")
	return nil
}

func (f *fakeDocker) Run(args []string) error {
	f.ran = true
	f.order = append(f.order, "run")
	for k, err := range f.runErrs {
		for _, a := range args {
			if strings.Contains(a, k) {
				return err
			}
		}
	}
	return nil
}

func (f *fakeDocker) ListByLabel(string) ([]string, error) { return f.labeled, nil }

func (f *fakeDocker) ImageExists(image string) (bool, error) {
	f.inspected = true
	return f.images[image], f.imageErr
}

func spec() ContainerSpec {
	return ContainerSpec{Name: "homeassistant", Image: "img:tag", WantHash: "want", RunArgs: []string{"run"}}
}

func TestCreatesWhenMissing(t *testing.T) {
	f := &fakeDocker{exists: false}
	if act, _ := Reconcile(f, spec(), false); act != ActionCreated || !f.ran || !f.pulled {
		t.Fatalf("act=%v ran=%v pulled=%v", act, f.ran, f.pulled)
	}
}

func TestRecreatesOnHashMismatch(t *testing.T) {
	f := &fakeDocker{exists: true, hash: "stale"}
	if act, _ := Reconcile(f, spec(), false); act != ActionRecreated || !f.removed || !f.ran || !f.pulled {
		t.Fatalf("act=%v removed=%v ran=%v pulled=%v", act, f.removed, f.ran, f.pulled)
	}
}

func TestNoOpWhenMatchingAndRunning(t *testing.T) {
	f := &fakeDocker{exists: true, running: true, hash: "want"}
	if act, _ := Reconcile(f, spec(), false); act != ActionNone || f.pulled {
		t.Fatalf("act=%v pulled=%v", act, f.pulled)
	}
}

func TestStartsWhenStopped(t *testing.T) {
	f := &fakeDocker{exists: true, running: false, hash: "want"}
	if act, _ := Reconcile(f, spec(), false); act != ActionStarted || !f.strt || f.pulled {
		t.Fatalf("act=%v strt=%v pulled=%v", act, f.strt, f.pulled)
	}
}

func TestForceRecreates(t *testing.T) {
	f := &fakeDocker{exists: true, running: true, hash: "want"}
	if act, _ := Reconcile(f, spec(), true); act != ActionRecreated {
		t.Fatalf("act=%v", act)
	}
}

func TestSetReconcilesAllAndRemovesOrphans(t *testing.T) {
	f := &fakeDocker{exists: false, labeled: []string{"ha-addon-old", "ha-addon-keep"}}
	specs := []ContainerSpec{
		{Name: "homeassistant", Image: "ha", WantHash: "h", RunArgs: []string{"run", "ha"}},
		{Name: "ha-addon-keep", Image: "k", WantHash: "h", RunArgs: []string{"run", "keep"}},
	}
	results := Set(f, specs, false)
	if len(results) != 3 { // 2 reconciled + 1 orphan removed
		t.Fatalf("results = %+v", results)
	}
	if results[0].Name != "homeassistant" || results[0].Action != ActionCreated {
		t.Errorf("HA first: %+v", results[0])
	}
	if results[2].Name != "ha-addon-old" || results[2].Action != ActionRemoved || results[2].Err != nil {
		t.Errorf("orphan: %+v", results[2])
	}
	if len(f.removedNames) != 1 || f.removedNames[0] != "ha-addon-old" {
		t.Errorf("removed %v, want only the orphan", f.removedNames)
	}
}

func TestSetIsolatesFailures(t *testing.T) {
	f := &fakeDocker{exists: false, runErrs: map[string]error{"bad": errors.New("boom")}}
	specs := []ContainerSpec{
		{Name: "ha-addon-bad", Image: "bad", WantHash: "h", RunArgs: []string{"run", "bad"}},
		{Name: "ha-addon-good", Image: "good", WantHash: "h", RunArgs: []string{"run", "good"}},
	}
	results := Set(f, specs, false)
	if results[0].Err == nil {
		t.Error("bad add-on should error")
	}
	if results[1].Err != nil || results[1].Action != ActionCreated {
		t.Errorf("good add-on must still converge: %+v", results[1])
	}
}

// hookedSpec is spec() with a BeforeSwap that counts its calls and records
// itself in f.order.
func hookedSpec(f *fakeDocker, calls *int) ContainerSpec {
	s := spec()
	s.BeforeSwap = func() {
		*calls++
		f.order = append(f.order, "hook")
	}
	return s
}

// T4 (D4): on recreate the hook runs once, after the pull and before the rm.
func TestBeforeSwapRunsBetweenPullAndRemove(t *testing.T) {
	f := &fakeDocker{exists: true, hash: "stale"}
	calls := 0
	act, err := Reconcile(f, hookedSpec(f, &calls), false)
	if err != nil || act != ActionRecreated {
		t.Fatalf("act=%v err=%v", act, err)
	}
	if calls != 1 {
		t.Errorf("hook called %d times, want 1", calls)
	}
	if got := strings.Join(f.order, ","); got != "pull,hook,remove,run" {
		t.Errorf("order = %s, want pull,hook,remove,run", got)
	}
}

// T5 (D4): no hook on create, start, no-op or a failed pull; nil is fine.
func TestBeforeSwapOnlyOnRecreate(t *testing.T) {
	cases := []struct {
		name string
		f    *fakeDocker
	}{
		{"create", &fakeDocker{exists: false}},
		{"start", &fakeDocker{exists: true, running: false, hash: "want"}},
		{"no-op", &fakeDocker{exists: true, running: true, hash: "want"}},
		{"pull fails", &fakeDocker{exists: true, hash: "stale", pullErr: errors.New("registry down")}},
	}
	for _, tc := range cases {
		calls := 0
		_, _ = Reconcile(tc.f, hookedSpec(tc.f, &calls), false)
		if calls != 0 {
			t.Errorf("%s: hook called %d times, want 0; order %v", tc.name, calls, tc.f.order)
		}
	}
	f := &fakeDocker{exists: true, hash: "stale"}
	if act, err := Reconcile(f, spec(), false); err != nil || act != ActionRecreated {
		t.Errorf("nil hook: act=%v err=%v, want a plain recreate", act, err)
	}
}

// T18 (D26): with NoPullIfPresent and the image local, neither the create
// nor the recreate pulls; with the image absent both pull as before.
func TestNoPullIfPresent(t *testing.T) {
	cases := []struct {
		name     string
		f        *fakeDocker
		wantPull bool
		wantAct  Action
	}{
		{"create, image present", &fakeDocker{exists: false, images: map[string]bool{"img:tag": true}}, false, ActionCreated},
		{"recreate, image present", &fakeDocker{exists: true, hash: "stale", images: map[string]bool{"img:tag": true}}, false, ActionRecreated},
		{"create, image absent", &fakeDocker{exists: false}, true, ActionCreated},
		{"recreate, image absent", &fakeDocker{exists: true, hash: "stale"}, true, ActionRecreated},
		// W-18 review 4b: cannot tell is not present; it pulls.
		{"create, image inspect fails", &fakeDocker{exists: false, imageErr: errors.New("Cannot connect to the Docker daemon")}, true, ActionCreated},
		{"recreate, image inspect fails", &fakeDocker{exists: true, hash: "stale", imageErr: errors.New("Cannot connect to the Docker daemon")}, true, ActionRecreated},
	}
	for _, tc := range cases {
		s := spec()
		s.NoPullIfPresent = true
		act, err := Reconcile(tc.f, s, false)
		if err != nil || act != tc.wantAct || tc.f.pulled != tc.wantPull {
			t.Errorf("%s: act=%v err=%v pulled=%v; want %v, pulled=%v", tc.name, act, err, tc.f.pulled, tc.wantAct, tc.wantPull)
		}
	}
}

// T18 (D26): the flag unset pulls exactly as today, even with the image
// local, and never asks whether it is.
func TestPullsWithoutTheFlag(t *testing.T) {
	for _, f := range []*fakeDocker{
		{exists: false, images: map[string]bool{"img:tag": true}},
		{exists: true, hash: "stale", images: map[string]bool{"img:tag": true}},
	} {
		if _, err := Reconcile(f, spec(), false); err != nil || !f.pulled || f.inspected {
			t.Errorf("pulled=%v inspected=%v err=%v; want a pull and no image inspect", f.pulled, f.inspected, err)
		}
	}
}
