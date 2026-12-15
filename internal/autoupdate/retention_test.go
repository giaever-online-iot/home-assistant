package autoupdate

import (
	"reflect"
	"testing"
)

// T11 (D18): keep the newest N auto-update-* snapshots by timestamp, both
// files of a pair; never a manual-*, pre-update-* or *.partial.
func TestSnapshotsToPrune(t *testing.T) {
	ls := `auto-update-20261201-030000.tar.gz
auto-update-20261201-030000.image
auto-update-20261210-030000.tar.gz
auto-update-20261210-030000.image
auto-update-20261205-030000.tar.gz
auto-update-20261205-030000.image
auto-update-20261212-030000.tar.gz
auto-update-20261212-030000.image
auto-update-20261130-030000.image
auto-update-20261213-030000.tar.gz.partial
auto-update-20261213-030000.image.partial
manual-20261101-120000.tar.gz
manual-20261101-120000.image
pre-update-20261102-120000.tar.gz
pre-update-20261102-120000.image
lost+found`
	got := SnapshotsToPrune(ls, 2)
	want := []string{
		"auto-update-20261205-030000.tar.gz", "auto-update-20261205-030000.image",
		"auto-update-20261201-030000.tar.gz", "auto-update-20261201-030000.image",
		"auto-update-20261130-030000.image",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("SnapshotsToPrune(keep 2) =\n %q\nwant\n %q", got, want)
	}
	if got := SnapshotsToPrune(ls, 10); len(got) != 0 {
		t.Errorf("keep 10 prunes %q, want nothing", got)
	}
}

// T11 (D19): keep the images whose digest is running, the candidate or
// previous; remove every other image of the repository.
func TestImagesToRemove(t *testing.T) {
	images := map[string][]string{
		"sha256:run":   {"sha256:drun"},
		"sha256:cand":  {"sha256:dcand"},
		"sha256:prev":  {"sha256:dprev"},
		"sha256:old1":  {"sha256:dold1"},
		"sha256:multi": {"sha256:dx", "sha256:dprev"},
		"sha256:none":  nil,
	}
	got := ImagesToRemove(images, "sha256:drun", "sha256:dcand", "sha256:dprev")
	want := []string{"sha256:none", "sha256:old1"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("ImagesToRemove = %q, want %q", got, want)
	}
	// An empty keep digest keeps nothing extra and never matches "no digest".
	if got := ImagesToRemove(map[string][]string{"sha256:none": nil}, "", "", ""); !reflect.DeepEqual(got, []string{"sha256:none"}) {
		t.Errorf("ImagesToRemove(no keeps) = %q", got)
	}
}

// Task review (D18): within a pair the .tar.gz is deleted before the
// .image, whatever order ls lists them in.
func TestSnapshotsToPruneTarFirst(t *testing.T) {
	got := SnapshotsToPrune("auto-update-20261201-030000.image\nauto-update-20261201-030000.tar.gz", 0)
	want := []string{"auto-update-20261201-030000.tar.gz", "auto-update-20261201-030000.image"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("SnapshotsToPrune = %q, want %q", got, want)
	}
}
