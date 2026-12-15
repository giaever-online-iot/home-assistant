package lock

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

var t0 = time.Date(2026, 12, 15, 3, 7, 0, 0, time.UTC)

// T12 (D17): while one holder has the lock, a non-blocking acquire fails
// with ErrBusy and names the holder and its start time from the file.
func TestTryAcquireBusyNamesHolder(t *testing.T) {
	path := filepath.Join(t.TempDir(), "launcher.lock")
	l, _, err := TryAcquire(path, "auto-update run", t0)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Release()
	_, h, err := TryAcquire(path, "reconcile", t0.Add(time.Minute))
	if !errors.Is(err, ErrBusy) {
		t.Fatalf("second TryAcquire err = %v, want ErrBusy", err)
	}
	if h.Command != "auto-update run" || h.PID != os.Getpid() || !h.Since.Equal(t0) {
		t.Errorf("holder = %+v, want auto-update run, pid %d, since %v", h, os.Getpid(), t0)
	}
	if !strings.Contains(h.String(), "auto-update run") {
		t.Errorf("Holder.String() = %q", h.String())
	}
}

// T12 (D17): Release frees the lock for the next holder and clears the
// holder line.
func TestReleaseFreesTheLock(t *testing.T) {
	path := filepath.Join(t.TempDir(), "launcher.lock")
	l, _, err := TryAcquire(path, "update", t0)
	if err != nil {
		t.Fatal(err)
	}
	if err := l.Release(); err != nil {
		t.Fatal(err)
	}
	if raw, _ := os.ReadFile(path); len(raw) != 0 {
		t.Errorf("lock file after release = %q, want empty", raw)
	}
	l2, _, err := TryAcquire(path, "reconcile", t0)
	if err != nil {
		t.Fatalf("TryAcquire after release: %v", err)
	}
	l2.Release()
}

// T12 (D17): a blocking acquire reports the holder once, then returns as
// soon as the holder releases.
func TestAcquireBlocksUntilRelease(t *testing.T) {
	path := filepath.Join(t.TempDir(), "launcher.lock")
	held, _, err := TryAcquire(path, "auto-update tick", t0)
	if err != nil {
		t.Fatal(err)
	}
	var waited []Holder
	got := make(chan *Lock, 1)
	go func() {
		l, err := Acquire(path, "daemon", t0, func(h Holder) { waited = append(waited, h) })
		if err != nil {
			t.Error(err)
		}
		got <- l
	}()
	select {
	case <-got:
		t.Fatal("Acquire returned while the lock was held")
	case <-time.After(100 * time.Millisecond):
	}
	held.Release()
	select {
	case l := <-got:
		l.Release()
	case <-time.After(5 * time.Second):
		t.Fatal("Acquire did not return after the release")
	}
	if len(waited) != 1 || waited[0].Command != "auto-update tick" {
		t.Errorf("waiting callback got %+v, want one call naming auto-update tick", waited)
	}
}

func TestParseHolder(t *testing.T) {
	h, ok := ParseHolder("auto-update tick 4242 2026-12-15T03:07:00Z\n")
	if !ok || h.Command != "auto-update tick" || h.PID != 4242 || !h.Since.Equal(t0) {
		t.Errorf("ParseHolder = %+v, %v", h, ok)
	}
	if _, ok := ParseHolder(""); ok {
		t.Error("ParseHolder(\"\") ok")
	}
}

// No $SNAP_COMMON (a dev run): an empty path locks nothing, and the nil
// lock releases as a no-op.
func TestEmptyPathLocksNothing(t *testing.T) {
	l, _, err := TryAcquire("", "reconcile", t0)
	if err != nil || l != nil {
		t.Fatalf("TryAcquire(\"\") = %v, %v; want nil, nil", l, err)
	}
	if l2, err := Acquire("", "daemon", t0, nil); err != nil || l2 != nil {
		t.Errorf("Acquire(\"\") = %v, %v", l2, err)
	}
	if err := l.Release(); err != nil {
		t.Error(err)
	}
}

// Task review (D17): a holder that died without Release leaves its line;
// the next, shorter holder line replaces it whole, with no stale tail.
func TestShorterHolderLineLeavesNoTail(t *testing.T) {
	path := filepath.Join(t.TempDir(), "launcher.lock")
	l, _, err := TryAcquire(path, "auto-update tick with a long command name", t0)
	if err != nil {
		t.Fatal(err)
	}
	l.f.Close() // killed: the kernel drops the flock, nobody truncates
	l2, _, err := TryAcquire(path, "update", t0)
	if err != nil {
		t.Fatal(err)
	}
	defer l2.Release()
	raw, _ := os.ReadFile(path)
	if want := fmt.Sprintf("update %d %s\n", os.Getpid(), t0.Format(time.RFC3339)); string(raw) != want {
		t.Errorf("lock file = %q, want %q", raw, want)
	}
}
