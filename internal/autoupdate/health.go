package autoupdate

import (
	"crypto/tls"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/giaever-online-iot/home-assistant/internal/docker"
)

// RecoveryMarker is in every warning/error line on HA's paths into recovery
// mode (V1, bootstrap.py at 2026.12.2 lines 380, 398, 408, 524). Matched
// case-insensitively. A changed string upstream can only make the check
// miss recovery mode, never cause a false rollback.
const RecoveryMarker = "activating recovery mode"

// Inspector is the docker side of the health check (*docker.Client).
type Inspector interface {
	ContainerState(name string) (docker.ContainerState, error)
	LogsSince(name string, since time.Time) (string, error)
}

type Clock interface {
	Now() time.Time
	Sleep(time.Duration)
}

// RealClock is the wall clock.
type RealClock struct{}

func (RealClock) Now() time.Time        { return time.Now() }
func (RealClock) Sleep(d time.Duration) { time.Sleep(d) }

// Probe GETs /manifest.json on hostport and returns the status code.
type Probe func(hostport string) (int, error)

// Limits are D10's bounds.
type Limits struct {
	FirstOK  time.Duration // from the container's start to the first 200
	Settle   time.Duration // up, same StartedAt, after the first 200
	Poll     time.Duration
	HostPort string
}

var DefaultLimits = Limits{FirstOK: 15 * time.Minute, Settle: 120 * time.Second, Poll: 10 * time.Second, HostPort: "127.0.0.1:8123"}

// Report is a health check's outcome. Records counts HA log records read
// (S5: proof the reader gets HA's stderr); Took is start → first 200.
// DockerErr is set when docker itself failed (inspecting the container or
// reading its log): the health is then unknown, not unhealthy (D10, D13).
// A probe that gets no 200 is never a docker error: HA is not up.
type Report struct {
	Healthy   bool
	Reason    string
	Records   int
	Took      time.Duration
	DockerErr error
}

func probeClient(insecure bool) *http.Client {
	return &http.Client{
		Timeout: 5 * time.Second,
		Transport: &http.Transport{
			Proxy:           nil, // the probe is local; never through a proxy
			TLSClientConfig: &tls.Config{InsecureSkipVerify: insecure},
		},
	}
}

// HTTPProbe tries http://, then https:// with verification off when plain
// HTTP does not answer 200: HA serving TLS on 8123 either breaks the plain
// request or answers it with a 400 (Go's TLS server does), so "not 200" is
// the protocol-level failure here. The https result wins when https
// answered at all. The probe carries no credentials, so skipping
// verification exposes nothing.
func HTTPProbe(hostport string) (int, error) {
	code, err := get(probeClient(false), "http://"+hostport+"/manifest.json")
	if err == nil && code == http.StatusOK {
		return code, nil
	}
	if scode, serr := get(probeClient(true), "https://"+hostport+"/manifest.json"); serr == nil {
		return scode, nil
	}
	return code, err
}

func get(c *http.Client, url string) (int, error) {
	resp, err := c.Get(url)
	if err != nil {
		return 0, err
	}
	resp.Body.Close()
	return resp.StatusCode, nil
}

// PreCheck is D11: the HA about to be replaced answers 200 once.
func PreCheck(probe Probe, hostport string) bool {
	code, err := probe(hostport)
	return err == nil && code == http.StatusOK
}

var (
	ansiRE     = regexp.MustCompile("\x1b\\[[0-9;]*m")
	haRecordRE = regexp.MustCompile(`^\d{4}-\d{2}-\d{2} \d{2}:\d{2}:\d{2}(\.\d+)?(Z|[+-]\d{2}:?\d{2})? (DEBUG|INFO|WARNING|ERROR|CRITICAL) \(`)
)

// ScanLog counts HA log records (colorlog's ANSI codes stripped: HA colours
// its lines even without a TTY) and returns the first line carrying
// RecoveryMarker, or "".
func ScanLog(log string) (records int, recovery string) {
	for _, line := range strings.Split(log, "\n") {
		line = ansiRE.ReplaceAllString(strings.TrimRight(line, "\r"), "")
		if haRecordRE.MatchString(line) {
			records++
		}
		if recovery == "" && strings.Contains(strings.ToLower(line), RecoveryMarker) {
			recovery = line
		}
	}
	return records, recovery
}

func unhealthy(format string, a ...any) Report {
	return Report{Reason: fmt.Sprintf(format, a...)}
}

// dockerFailed is "cannot tell" (D10, D13): the caller retries, never rolls
// back on it.
func dockerFailed(err error, format string, a ...any) Report {
	return Report{Reason: fmt.Sprintf(format, a...), DockerErr: err}
}

// CheckHealth is D10: running and not restarting; a 200 within FirstOK of
// the container's start; Settle with the same StartedAt, ending in a second
// 200; no recovery-mode line in the log since the start.
func CheckHealth(ins Inspector, probe Probe, clk Clock, name string, lim Limits) Report {
	st, err := ins.ContainerState(name)
	if err != nil {
		return dockerFailed(err, "cannot inspect %s: %v", name, err)
	}
	start := st.StartedAt
	alive := func() (Report, bool) {
		s, err := ins.ContainerState(name)
		switch {
		case err != nil:
			return dockerFailed(err, "cannot inspect %s: %v", name, err), false
		case !s.Running || s.Restarting:
			return unhealthy("Home Assistant is not running (running=%t, restarting=%t)", s.Running, s.Restarting), false
		case !s.StartedAt.Equal(start):
			return unhealthy("Home Assistant restarted at %s", s.StartedAt.Format(time.RFC3339)), false
		}
		return Report{}, true
	}
	var took time.Duration
	for {
		if r, ok := alive(); !ok {
			return r
		}
		if code, err := probe(lim.HostPort); err == nil && code == http.StatusOK {
			took = clk.Now().Sub(start)
			break
		}
		if !clk.Now().Before(start.Add(lim.FirstOK)) {
			return unhealthy("no 200 from /manifest.json within %s of the start", lim.FirstOK)
		}
		clk.Sleep(lim.Poll)
	}
	for settleEnd := clk.Now().Add(lim.Settle); clk.Now().Before(settleEnd); {
		clk.Sleep(lim.Poll)
		if r, ok := alive(); !ok {
			return r
		}
	}
	if code, err := probe(lim.HostPort); err != nil || code != http.StatusOK {
		return unhealthy("/manifest.json stopped answering 200 after the settle (code %d, %v)", code, err)
	}
	log, err := ins.LogsSince(name, start)
	if err != nil {
		return dockerFailed(err, "cannot read the log: %v", err)
	}
	records, rec := ScanLog(log)
	if rec != "" {
		return Report{Reason: "Home Assistant started in recovery mode: " + rec, Records: records, Took: took}
	}
	return Report{Healthy: true, Records: records, Took: took}
}
