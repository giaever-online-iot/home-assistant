package autoupdate

import "fmt"

// Inputs is what decide reads (D9). Running is the running container's
// digest of image.registry ("" when unknown), or --assume-running's (D7).
type Inputs struct {
	Suspended    bool
	ConfigDigest string // image.digest
	AutoPin      string // state.autoPin
	Running      string
	Bad          *BadDigest
}

// Stage1 is the network-free part of the decision: a run that skips here
// never pulls (D9, review finding 4).
func Stage1(in Inputs) (skip bool, message string) {
	switch {
	case in.Suspended:
		return true, "suspended after a failed rollback; `sudo home-assistant.update`, or turning auto-update off and on, clears it"
	case in.ConfigDigest != "" && in.ConfigDigest != in.AutoPin:
		return true, "pinned by image.digest, auto-update leaves it"
	case in.Running == "":
		return true, "cannot compare: Home Assistant's image has no digest of image.registry (missing container or a locally built image)"
	}
	return false, ""
}

// Verdict is stage 2's outcome. Unpin: the config digest is our auto pin,
// to be unset just before the recreate (D14).
type Verdict struct {
	Update  bool
	Unpin   bool
	Message string
}

// Stage2 runs after the pull of registry:channel with its digest.
func Stage2(in Inputs, candidate string) Verdict {
	switch {
	case in.Bad != nil && candidate == in.Bad.Digest:
		return Verdict{Message: fmt.Sprintf("%s failed on %s; waiting for a newer one", candidate, in.Bad.At.Format("2006-01-02"))}
	case candidate == in.Running:
		return Verdict{Message: fmt.Sprintf("up to date (%s)", candidate)}
	}
	return Verdict{
		Update:  true,
		Unpin:   in.ConfigDigest != "" && in.ConfigDigest == in.AutoPin,
		Message: fmt.Sprintf("update %s → %s", in.Running, candidate),
	}
}
