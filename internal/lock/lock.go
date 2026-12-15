// Package lock is the launcher's one cross-command lock (W-18 D17): an
// flock on $SNAP_COMMON/launcher.lock whose holder writes
// "<command> <pid> <start RFC3339>" into the file. The kernel frees the
// flock when the holder dies, so a killed holder never wedges the box.
package lock

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// ErrBusy means another process holds the lock.
var ErrBusy = errors.New("the launcher lock is held")

type Lock struct{ f *os.File }

// Holder is who holds the lock, as its file says.
type Holder struct {
	Command string
	PID     int
	Since   time.Time
}

func (h Holder) String() string {
	if h.Command == "" {
		return "another home-assistant command"
	}
	return fmt.Sprintf("home-assistant.%s (pid %d)", h.Command, h.PID)
}

// ParseHolder reads "<command…> <pid> <RFC3339>"; the command may hold
// spaces ("auto-update tick").
func ParseHolder(s string) (Holder, bool) {
	f := strings.Fields(s)
	if len(f) < 3 {
		return Holder{}, false
	}
	pid, err := strconv.Atoi(f[len(f)-2])
	if err != nil {
		return Holder{}, false
	}
	since, err := time.Parse(time.RFC3339, f[len(f)-1])
	if err != nil {
		return Holder{}, false
	}
	return Holder{Command: strings.Join(f[:len(f)-2], " "), PID: pid, Since: since}, true
}

func open(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o644)
}

func readHolder(f *os.File) Holder {
	raw, _ := io.ReadAll(io.NewSectionReader(f, 0, 4096))
	h, _ := ParseHolder(string(raw))
	return h
}

func (l *Lock) claim(command string, now time.Time) error {
	if err := l.f.Truncate(0); err != nil {
		return err
	}
	_, err := l.f.WriteAt([]byte(fmt.Sprintf("%s %d %s\n", command, os.Getpid(), now.UTC().Format(time.RFC3339))), 0)
	return err
}

// TryAcquire takes the lock without waiting. When it is held it returns
// ErrBusy and the holder read from the file. An empty path (outside a snap)
// locks nothing and returns a nil *Lock.
func TryAcquire(path, command string, now time.Time) (*Lock, Holder, error) {
	if path == "" {
		return nil, Holder{}, nil
	}
	f, err := open(path)
	if err != nil {
		return nil, Holder{}, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		h := readHolder(f)
		f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, h, ErrBusy
		}
		return nil, Holder{}, err
	}
	l := &Lock{f: f}
	if err := l.claim(command, now); err != nil {
		l.Release()
		return nil, Holder{}, err
	}
	return l, Holder{}, nil
}

// Acquire takes the lock, waiting as long as it takes. When it has to wait,
// it calls waiting once with the holder first (the daemon logs it, D17).
func Acquire(path, command string, now time.Time, waiting func(Holder)) (*Lock, error) {
	l, h, err := TryAcquire(path, command, now)
	if !errors.Is(err, ErrBusy) {
		return l, err
	}
	if waiting != nil {
		waiting(h)
	}
	f, err := open(path)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		f.Close()
		return nil, err
	}
	l = &Lock{f: f}
	if err := l.claim(command, time.Now()); err != nil {
		l.Release()
		return nil, err
	}
	return l, nil
}

// Release clears the holder line and frees the lock. A nil lock is a no-op.
func (l *Lock) Release() error {
	if l == nil || l.f == nil {
		return nil
	}
	_ = l.f.Truncate(0)
	err := l.f.Close() // closing the last descriptor drops the flock
	l.f = nil
	return err
}
