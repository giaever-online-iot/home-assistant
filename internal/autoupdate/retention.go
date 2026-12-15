package autoupdate

import (
	"regexp"
	"sort"
	"strings"
)

// autoSnapshotRE matches exactly the final files of our snapshots: never
// manual-*, pre-update-* or a .partial (D18, D25).
var autoSnapshotRE = regexp.MustCompile(`^(auto-update-\d{8}-\d{6})\.(tar\.gz|image)$`)

// SnapshotsToPrune returns the backups-volume file names to delete so that
// only the newest keep auto-update-* snapshots remain (D18), newest first,
// .tar.gz before .image within a snapshot. Pure: lsOutput is `ls -1`.
func SnapshotsToPrune(lsOutput string, keep int) []string {
	files := map[string][]string{}
	for _, line := range strings.Split(lsOutput, "\n") {
		m := autoSnapshotRE.FindStringSubmatch(strings.TrimSpace(line))
		if m != nil {
			files[m[1]] = append(files[m[1]], m[0])
		}
	}
	bases := make([]string, 0, len(files))
	for b := range files {
		bases = append(bases, b)
	}
	// Same prefix and a fixed-width timestamp: name order is time order.
	sort.Sort(sort.Reverse(sort.StringSlice(bases)))
	var prune []string
	for i, b := range bases {
		if i < keep {
			continue
		}
		fs := files[b]
		sort.Slice(fs, func(i, j int) bool {
			return strings.HasSuffix(fs[i], ".tar.gz") && !strings.HasSuffix(fs[j], ".tar.gz")
		})
		prune = append(prune, fs...)
	}
	return prune
}

// ImagesToRemove returns, sorted, the IDs of images (ID → digests, from
// RepoImages) that carry none of the keep digests (D19).
func ImagesToRemove(images map[string][]string, keep ...string) []string {
	want := map[string]bool{}
	for _, k := range keep {
		if k != "" {
			want[k] = true
		}
	}
	var out []string
	for id, digests := range images {
		kept := false
		for _, d := range digests {
			kept = kept || want[d]
		}
		if !kept {
			out = append(out, id)
		}
	}
	sort.Strings(out)
	return out
}
