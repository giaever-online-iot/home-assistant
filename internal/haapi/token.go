// Package haapi is the launcher's access to Home Assistant's REST API: a
// root-only token store, a rejection marker and a loopback-only client
// (W-15 D3). Nothing in it is specific to ingress.
package haapi

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

const (
	tokenFile  = "token"
	markerFile = "marker"
	// MaxTokenLen bounds a token, and how much of stdin is ever read (D2a).
	MaxTokenLen = 4096
)

// ErrNotSet means no token is stored (the file does not exist).
var ErrNotSet = errors.New("no HA API token stored")

// tokenRE is a JWT, which is what HA's long-lived access tokens are (D2a).
var tokenRE = regexp.MustCompile(`^[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+$`)

// rename is os.Rename; a test replaces it to fail the atomic swap.
var rename = os.Rename

// ValidToken checks the D2a format. Its errors never quote the input.
func ValidToken(tok string) error {
	switch {
	case tok == "":
		return errors.New("the token is empty")
	case len(tok) > MaxTokenLen:
		return fmt.Errorf("the token is longer than %d bytes", MaxTokenLen)
	case !tokenRE.MatchString(tok):
		return errors.New("that is not a Home Assistant long-lived access token (three dot-separated parts of letters, digits, - and _)")
	}
	return nil
}

// ReadToken reads a token from r: at most MaxTokenLen+1 bytes are read, so an
// endless reader is cut off; surrounding whitespace is trimmed (D2a).
func ReadToken(r io.Reader) (string, error) {
	b, err := io.ReadAll(io.LimitReader(r, MaxTokenLen+1))
	if err != nil {
		return "", errors.New("reading the token from stdin failed")
	}
	if len(b) > MaxTokenLen {
		return "", fmt.Errorf("the token is longer than %d bytes", MaxTokenLen)
	}
	tok := strings.TrimSpace(string(b))
	if err := ValidToken(tok); err != nil {
		return "", err
	}
	return tok, nil
}

// CheckAccess reports whether dir can be listed: nil when it can or does not
// exist; an fs.ErrPermission error when the caller may not (D2a root rule).
func CheckAccess(dir string) error {
	if _, err := os.ReadDir(dir); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// SaveToken validates tok and stores it atomically in dir/token (0600, dir
// 0700), then clears any marker (D2, D9).
func SaveToken(dir, tok string) error {
	if err := ValidToken(tok); err != nil {
		return err
	}
	if err := writeAtomic(dir, tokenFile, []byte(tok)); err != nil {
		return err
	}
	return ClearMarker(dir)
}

// LoadToken returns the stored token. A missing file (or dir "") is
// ErrNotSet; any other read error is returned as is, so errors.Is(err,
// fs.ErrPermission) tells "not root" apart from "not set" (D2a).
func LoadToken(dir string) (string, error) {
	if dir == "" {
		return "", ErrNotSet
	}
	b, err := os.ReadFile(filepath.Join(dir, tokenFile))
	if errors.Is(err, fs.ErrNotExist) {
		return "", ErrNotSet
	}
	if err != nil {
		return "", err
	}
	tok := strings.TrimSpace(string(b))
	if ValidToken(tok) != nil {
		return "", errors.New("the stored HA API token is malformed; store it again with: sudo home-assistant.api-token set")
	}
	return tok, nil
}

// TokenStored returns when the token was stored (its file's mtime), or
// ErrNotSet.
func TokenStored(dir string) (time.Time, error) {
	if dir == "" {
		return time.Time{}, ErrNotSet
	}
	fi, err := os.Stat(filepath.Join(dir, tokenFile))
	if errors.Is(err, fs.ErrNotExist) {
		return time.Time{}, ErrNotSet
	}
	if err != nil {
		return time.Time{}, err
	}
	return fi.ModTime(), nil
}

// RemoveToken deletes the token and the marker. It is idempotent.
func RemoveToken(dir string) error {
	for _, name := range []string{tokenFile, markerFile} {
		if err := os.Remove(filepath.Join(dir, name)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	return nil
}

// MarkerKind says why the token is no longer sent automatically (D9).
type MarkerKind string

const (
	MarkRejected MarkerKind = "rejected" // HA answered 401
	MarkBanned   MarkerKind = "banned"   // HA answered 403: the address is banned
)

// MarkerInfo is the marker file's content: no token data.
type MarkerInfo struct {
	Kind   MarkerKind `json:"kind"`
	Status int        `json:"status"`
	At     time.Time  `json:"at"`
}

// Mark writes the marker atomically (D9).
func Mark(dir string, kind MarkerKind, status int, at time.Time) error {
	b, err := json.Marshal(MarkerInfo{Kind: kind, Status: status, At: at.UTC()})
	if err != nil {
		return err
	}
	return writeAtomic(dir, markerFile, b)
}

// Marker reads the marker. Any marker file that exists counts: one that
// cannot be parsed reads as rejected at an unknown time, so a damaged marker
// never lets the token be sent again.
func Marker(dir string) (MarkerInfo, bool) {
	if dir == "" {
		return MarkerInfo{}, false
	}
	b, err := os.ReadFile(filepath.Join(dir, markerFile))
	if errors.Is(err, fs.ErrNotExist) {
		return MarkerInfo{}, false
	}
	var m MarkerInfo
	if err != nil || json.Unmarshal(b, &m) != nil || (m.Kind != MarkRejected && m.Kind != MarkBanned) {
		return MarkerInfo{Kind: MarkRejected}, true
	}
	return m, true
}

// ClearMarker removes the marker: any kind when kinds is empty, else only a
// marker of one of kinds (a successful check clears banned only, D9).
func ClearMarker(dir string, kinds ...MarkerKind) error {
	if len(kinds) > 0 {
		m, ok := Marker(dir)
		if !ok {
			return nil
		}
		match := false
		for _, k := range kinds {
			match = match || m.Kind == k
		}
		if !match {
			return nil
		}
	}
	err := os.Remove(filepath.Join(dir, markerFile))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// writeAtomic writes dir/name with mode 0600 through a temp file, fsync and
// rename, creating dir with mode 0700 (and tightening an existing one).
func writeAtomic(dir, name string, data []byte) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, "."+name+"-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name()) // a no-op after the rename
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return rename(tmp.Name(), filepath.Join(dir, name))
}
