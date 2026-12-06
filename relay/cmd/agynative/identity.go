package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	I "github.com/Chrys4lisfag/omp-agy-direct/relay/internal"
)

// The relay's built-in identity, read from agy.exe 1.5.25 (windows_amd64,
// sha256 c6b97f2e…e954, 281153824 bytes, 2026-12-06; Go build
// "go1.28-20261102-RC01 cl/1012564305 +298f53e483 X:boringcrypto,nogolistexportnewformat",
// which is not sent on the wire). The linux_amd64 1.5.25 build carries the
// same changelist. Version and changelist come from one release, so they are
// advertised only together.
const (
	builtinVersion = "1.5.25"
	builtinBuildCL = "1036773067"
)

const (
	manifestTimeout = 15 * time.Second
	// recheckInterval is how often a running relay looks for a new release.
	recheckInterval = 3 * time.Hour
	// rejectionCooldown limits checks triggered by "no longer supported".
	rejectionCooldown = 5 * time.Minute
	// discoveryPlatform is the release whose artifact is range-scanned for the
	// changelist: a plain .exe, unlike the tar.gz of other platforms. It is
	// also the platform the User-Agent names.
	discoveryPlatform = "windows_amd64"
)

func useBuiltinIdentity() {
	I.SetLiveIdentity(builtinVersion, builtinBuildCL)
}

// savedIdentity is the agy release last advertised, kept across runs.
type savedIdentity struct {
	Version string `json:"version"`
	BuildCL string `json:"buildCl"`
}

func currentIdentity() savedIdentity {
	return savedIdentity{Version: I.LatestAntigravityVersion(), BuildCL: I.LatestBuildCL()}
}

func readIdentity(path string) (savedIdentity, bool) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return savedIdentity{}, false
	}
	var saved savedIdentity
	if json.Unmarshal(raw, &saved) != nil || !isChangelist(saved.BuildCL) {
		return savedIdentity{}, false
	}
	if _, ok := parseVersion(saved.Version); !ok {
		return savedIdentity{}, false
	}
	return saved, true
}

func isChangelist(cl string) bool {
	if len(cl) < 6 || len(cl) > 12 {
		return false
	}
	_, err := strconv.ParseUint(cl, 10, 64)
	return err == nil
}

// loadIdentity advertises the saved identity unless it is older than the one
// already advertised.
func loadIdentity(path string) {
	saved, ok := readIdentity(path)
	if !ok {
		return
	}
	if order, ok := compareVersions(saved.Version, I.LatestAntigravityVersion()); ok && order > 0 {
		I.SetLiveIdentity(saved.Version, saved.BuildCL)
	}
}

var saveMu sync.Mutex

// saveIdentity atomically writes id unless the file already holds a newer
// version. An empty path saves nothing.
func saveIdentity(path string, id savedIdentity) {
	if path == "" || id.Version == "" || id.BuildCL == "" {
		return
	}
	saveMu.Lock()
	defer saveMu.Unlock()
	if prev, ok := readIdentity(path); ok {
		if order, ok := compareVersions(prev.Version, id.Version); ok && order > 0 {
			return
		}
	}
	raw, _ := json.Marshal(id)
	staged := path + ".tmp"
	if os.WriteFile(staged, raw, 0o600) == nil {
		if os.Rename(staged, path) != nil {
			_ = os.Remove(staged)
		}
	}
}

// parseVersion splits a dotted numeric version such as "1.5.25".
func parseVersion(v string) ([]int, bool) {
	fields := strings.Split(strings.TrimSpace(v), ".")
	nums := make([]int, len(fields))
	for i, f := range fields {
		n, err := strconv.Atoi(f)
		if err != nil || n < 0 {
			return nil, false
		}
		nums[i] = n
	}
	return nums, true
}

// compareVersions orders two dotted numeric versions; ok is false when either
// does not parse. Missing trailing fields count as zero.
func compareVersions(a, b string) (order int, ok bool) {
	x, okA := parseVersion(a)
	y, okB := parseVersion(b)
	if !okA || !okB {
		return 0, false
	}
	for i := range max(len(x), len(y)) {
		var p, q int
		if i < len(x) {
			p = x[i]
		}
		if i < len(y) {
			q = y[i]
		}
		if p != q {
			if p < q {
				return -1, true
			}
			return 1, true
		}
	}
	return 0, true
}

// newerThan reports whether version a is newer than b.
func newerThan(a, b string) bool {
	order, ok := compareVersions(a, b)
	return ok && order > 0
}

// hostPlatform names this machine's release the way the updater does.
func hostPlatform() string {
	osName, arch := runtime.GOOS, runtime.GOARCH
	if arch != "arm64" {
		arch = "amd64"
	}
	return osName + "_" + arch
}

// manifest is one release as agy's updater sees it.
type manifest struct {
	Version string `json:"version"`
	URL     string `json:"url"`
	SHA512  string `json:"sha512"`
}

func fetchManifest(ctx context.Context, httpc *http.Client, base, platform string) (manifest, error) {
	ctx, cancel := context.WithTimeout(ctx, manifestTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/manifests/"+platform+".json", nil)
	if err != nil {
		return manifest{}, err
	}
	resp, err := httpc.Do(req)
	if err != nil {
		return manifest{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return manifest{}, fmt.Errorf("manifest %s: status %s", platform, resp.Status)
	}
	var m manifest
	if err := json.NewDecoder(resp.Body).Decode(&m); err != nil {
		return manifest{}, fmt.Errorf("manifest %s: %w", platform, err)
	}
	if _, ok := parseVersion(m.Version); !ok {
		return manifest{}, fmt.Errorf("manifest %s: bad version %q", platform, m.Version)
	}
	return m, nil
}

// identityUpdater keeps the advertised identity on the current agy release.
// It checks the updater manifest at start, every recheckInterval and when
// upstream rejects the advertised version. A newer release is advertised only
// once its changelist has been read from that release's windows_amd64
// artifact; until then the previous pair stays.
type identityUpdater struct {
	path     string // identity.json; "" persists nothing
	httpc    *http.Client
	base     string // manifest base URL
	platform string // release whose manifest signals a new version
	scanner  rangeScanner
	after    func(time.Duration) <-chan time.Time
	now      func() time.Time
	logf     func(format string, a ...any)

	wake       chan struct{}
	mu         sync.Mutex
	lastWakeAt time.Time
}

func newIdentityUpdater(path string, httpc *http.Client, logf func(string, ...any)) *identityUpdater {
	return &identityUpdater{
		path:     path,
		httpc:    httpc,
		base:     I.UpdaterManifestBaseURL,
		platform: hostPlatform(),
		scanner:  defaultScanner(httpc),
		after:    time.After,
		now:      time.Now,
		logf:     logf,
		wake:     make(chan struct{}, 1),
	}
}

// run checks now and then on every tick or rejection until ctx ends.
func (u *identityUpdater) run(ctx context.Context) {
	if _, err := os.Stat(u.path); u.path != "" && errors.Is(err, fs.ErrNotExist) {
		saveIdentity(u.path, currentIdentity())
	}
	for {
		u.check(ctx)
		select {
		case <-ctx.Done():
			return
		case <-u.after(recheckInterval):
		case <-u.wake:
		}
	}
}

// versionRejected asks for an immediate check, at most once per cooldown.
func (u *identityUpdater) versionRejected() {
	u.mu.Lock()
	now := u.now()
	if !u.lastWakeAt.IsZero() && now.Sub(u.lastWakeAt) < rejectionCooldown {
		u.mu.Unlock()
		return
	}
	u.lastWakeAt = now
	u.mu.Unlock()
	select {
	case u.wake <- struct{}{}:
	default:
	}
}

func (u *identityUpdater) check(ctx context.Context) {
	current := currentIdentity()
	latest, err := fetchManifest(ctx, u.httpc, u.base, u.platform)
	if err != nil {
		u.logf("identity: release check failed, keeping agy %s: %v", current.Version, err)
		return
	}
	if !newerThan(latest.Version, current.Version) {
		return
	}
	release := latest
	if u.platform != discoveryPlatform {
		if release, err = fetchManifest(ctx, u.httpc, u.base, discoveryPlatform); err != nil {
			u.logf("identity: agy %s released, keeping %s: %v", latest.Version, current.Version, err)
			return
		}
		if !newerThan(release.Version, current.Version) {
			u.logf("identity: agy %s released, %s still at %s; keeping %s", latest.Version, discoveryPlatform, release.Version, current.Version)
			return
		}
	}
	cl, err := u.scanner.changelist(ctx, release.URL)
	if err != nil {
		u.logf("identity: agy %s released, changelist not read, keeping %s: %v", release.Version, current.Version, err)
		return
	}
	id := savedIdentity{Version: release.Version, BuildCL: cl}
	I.SetLiveIdentity(id.Version, id.BuildCL)
	saveIdentity(u.path, id)
	u.logf("identity: advertising agy %s (cl %s)", id.Version, id.BuildCL)
}
