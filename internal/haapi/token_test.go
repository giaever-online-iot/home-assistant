package haapi

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// goodToken has HA's long-lived token shape (three base64url parts).
const goodToken = "eyJhbGciOiJIUzI1NiJ9.eyJpc3MiOiJ3MTUifQ.c2lnbmF0dXJlLXNlbnRpbmVs"

func mode(t *testing.T, path string) os.FileMode {
	t.Helper()
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return fi.Mode().Perm()
}

// T1, M10: the directory is 0700 and the file 0600, also when the directory
// already existed with a looser mode.
func TestSaveTokenModes(t *testing.T) {
	for _, pre := range []bool{false, true} {
		dir := filepath.Join(t.TempDir(), "ha-api")
		if pre {
			if err := os.Mkdir(dir, 0o755); err != nil {
				t.Fatal(err)
			}
		}
		if err := SaveToken(dir, goodToken); err != nil {
			t.Fatalf("SaveToken: %v", err)
		}
		if m := mode(t, dir); m != 0o700 {
			t.Errorf("pre-existing=%v: dir mode %o, want 700", pre, m)
		}
		if m := mode(t, filepath.Join(dir, "token")); m != 0o600 {
			t.Errorf("pre-existing=%v: token mode %o, want 600", pre, m)
		}
	}
}

// T1: a failed rename leaves the old token in place and no temp file behind.
func TestSaveTokenAtomic(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "ha-api")
	if err := SaveToken(dir, goodToken); err != nil {
		t.Fatal(err)
	}
	rename = func(string, string) error { return errors.New("injected rename failure") }
	t.Cleanup(func() { rename = os.Rename })
	if err := SaveToken(dir, "a.b.c"); err == nil {
		t.Fatal("SaveToken succeeded through a failed rename")
	}
	if got, err := LoadToken(dir); err != nil || got != goodToken {
		t.Errorf("after a failed save: LoadToken = %q, %v; want the old token", got, err)
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 {
		t.Errorf("dir holds %d entries after a failed save, want only the token", len(entries))
	}
}

// T1: round trip with trimming; ENOENT is ErrNotSet; EACCES is a distinct
// permission error, never ErrNotSet (M16's store half).
func TestLoadToken(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "ha-api")
	if _, err := LoadToken(dir); !errors.Is(err, ErrNotSet) {
		t.Errorf("missing: err = %v, want ErrNotSet", err)
	}
	if _, err := LoadToken(""); !errors.Is(err, ErrNotSet) {
		t.Errorf(`dir "": err = %v, want ErrNotSet`, err)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "token"), []byte("  "+goodToken+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := LoadToken(dir); err != nil || got != goodToken {
		t.Errorf("LoadToken = %q, %v; want the trimmed token", got, err)
	}
	if os.Geteuid() == 0 {
		t.Skip("root reads a 0000 file; the EACCES case needs a non-root run")
	}
	if err := os.Chmod(filepath.Join(dir, "token"), 0); err != nil {
		t.Fatal(err)
	}
	_, err := LoadToken(dir)
	if !errors.Is(err, fs.ErrPermission) || errors.Is(err, ErrNotSet) {
		t.Errorf("unreadable: err = %v, want a permission error that is not ErrNotSet", err)
	}
}

// T1: the format check, and no error quotes its input.
func TestValidToken(t *testing.T) {
	bad := map[string]string{
		"empty":        "",
		"two segments": "abc.def",
		"newline":      "abc.def\nX-Evil: 1.ghi",
		"space":        "abc.d ef.ghi",
		"non-ASCII":    "abc.dæf.ghi",
		"too long":     "a." + strings.Repeat("b", MaxTokenLen) + ".c",
	}
	for name, in := range bad {
		err := ValidToken(in)
		if err == nil {
			t.Errorf("%s: accepted", name)
			continue
		}
		if in != "" && strings.Contains(err.Error(), in) {
			t.Errorf("%s: error %q quotes the input", name, err)
		}
	}
	if err := ValidToken(goodToken); err != nil {
		t.Errorf("a well-formed token is rejected: %v", err)
	}
}

// huge stands in for `set < /dev/zero`: 1 MiB of 'a' (finite, so a
// mutant that reads to EOF fails instead of hanging), counting what it hands
// out.
type huge struct{ n int }

func (h *huge) Read(p []byte) (int, error) {
	if h.n >= 1<<20 {
		return 0, io.EOF
	}
	for i := range p {
		p[i] = 'a'
	}
	h.n += len(p)
	return len(p), nil
}

// T1: stdin is read through a 4097-byte limit, never to EOF.
func TestReadTokenBounded(t *testing.T) {
	r := &huge{}
	if _, err := ReadToken(r); err == nil {
		t.Fatal("1 MiB of input was accepted")
	}
	if r.n > MaxTokenLen+1 {
		t.Errorf("read %d bytes, want at most %d", r.n, MaxTokenLen+1)
	}
	got, err := ReadToken(strings.NewReader("\n  " + goodToken + "  \n"))
	if err != nil || got != goodToken {
		t.Errorf("ReadToken = %q, %v; want the trimmed token", got, err)
	}
}

// T1: RemoveToken is idempotent and takes the marker with it.
func TestRemoveToken(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "ha-api")
	if err := RemoveToken(dir); err != nil {
		t.Errorf("RemoveToken on nothing: %v", err)
	}
	if err := SaveToken(dir, goodToken); err != nil {
		t.Fatal(err)
	}
	if err := Mark(dir, MarkRejected, 401, time.Now()); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if err := RemoveToken(dir); err != nil {
			t.Errorf("RemoveToken #%d: %v", i+1, err)
		}
	}
	if _, err := LoadToken(dir); !errors.Is(err, ErrNotSet) {
		t.Errorf("after RemoveToken: err = %v, want ErrNotSet", err)
	}
	if _, ok := Marker(dir); ok {
		t.Error("the marker survived RemoveToken")
	}
}

// T1, D9: SaveToken clears either marker kind.
func TestSaveTokenClearsMarker(t *testing.T) {
	for _, kind := range []MarkerKind{MarkRejected, MarkBanned} {
		dir := filepath.Join(t.TempDir(), "ha-api")
		if err := Mark(dir, kind, 401, time.Now()); err != nil {
			t.Fatal(err)
		}
		if err := SaveToken(dir, goodToken); err != nil {
			t.Fatal(err)
		}
		if _, ok := Marker(dir); ok {
			t.Errorf("%s: marker kept after SaveToken", kind)
		}
	}
}

// D9: the marker round-trips with no token data, is 0600, clears by kind,
// and a damaged one still counts as rejected.
func TestMarker(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "ha-api")
	at := time.Date(2026, 12, 15, 10, 30, 0, 0, time.UTC)
	if err := Mark(dir, MarkBanned, 403, at); err != nil {
		t.Fatal(err)
	}
	if m := mode(t, filepath.Join(dir, "marker")); m != 0o600 {
		t.Errorf("marker mode %o, want 600", m)
	}
	m, ok := Marker(dir)
	if !ok || m.Kind != MarkBanned || m.Status != 403 || !m.At.Equal(at) {
		t.Errorf("Marker = %+v, %v", m, ok)
	}
	if err := ClearMarker(dir, MarkRejected); err != nil {
		t.Fatal(err)
	}
	if _, ok := Marker(dir); !ok {
		t.Error("ClearMarker(rejected) removed a banned marker")
	}
	if err := ClearMarker(dir, MarkBanned); err != nil {
		t.Fatal(err)
	}
	if _, ok := Marker(dir); ok {
		t.Error("ClearMarker(banned) kept a banned marker")
	}
	if err := os.WriteFile(filepath.Join(dir, "marker"), []byte("{garbage"), 0o600); err != nil {
		t.Fatal(err)
	}
	if m, ok := Marker(dir); !ok || m.Kind != MarkRejected {
		t.Errorf("damaged marker = %+v, %v; want rejected, present", m, ok)
	}
}
