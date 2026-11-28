package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Chrys4lisfag/omp-agy-direct/relay/fingerprint"
	I "github.com/Chrys4lisfag/omp-agy-direct/relay/internal"
)

// The relay's built-in identity, read from agy.exe 1.5.19 (windows_amd64,
// sha256 32cae15a…dfd5e, 2026-11-28). Version, Go build and changelist all
// come from that one binary, so they are advertised only together.
const (
	builtinVersion   = "1.5.19"
	builtinGoVersion = "go1.28-20261102-RC01 cl/1012564305 +298f53e483 X:boringcrypto,nogolistexportnewformat"
	builtinBuildCL   = "1031513713"
)

const (
	manifestTimeout = 15 * time.Second
	// installDelay keeps one-shot relay processes from starting the ~235 MB
	// agy download that reads a new release's changelist.
	installDelay = 60 * time.Second
)

func useBuiltinIdentity() {
	I.SetLiveIdentity(builtinVersion, builtinGoVersion, builtinBuildCL)
}

// savedIdentity is the agy build last read from a release, kept across runs.
type savedIdentity struct {
	Version   string `json:"version"`
	GoVersion string `json:"goVersion"`
	BuildCL   string `json:"buildCl"`
}

func currentIdentity() savedIdentity {
	return savedIdentity{Version: I.LatestAntigravityVersion(), GoVersion: I.LatestGoVersion(), BuildCL: I.LatestBuildCL()}
}

func readIdentity(path string) (savedIdentity, bool) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return savedIdentity{}, false
	}
	var saved savedIdentity
	if json.Unmarshal(raw, &saved) != nil || saved.BuildCL == "" {
		return savedIdentity{}, false
	}
	if _, ok := parseVersion(saved.Version); !ok {
		return savedIdentity{}, false
	}
	return saved, true
}

// loadIdentity advertises the saved identity unless it is older than the one
// already advertised.
func loadIdentity(path string) {
	saved, ok := readIdentity(path)
	if !ok {
		return
	}
	if order, ok := compareVersions(saved.Version, I.LatestAntigravityVersion()); ok && order >= 0 {
		I.SetLiveIdentity(saved.Version, saved.GoVersion, saved.BuildCL)
	}
}

var saveMu sync.Mutex

// saveIdentity writes id unless the file already holds a newer version.
func saveIdentity(path string, id savedIdentity) {
	if id.Version == "" || id.BuildCL == "" {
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
		_ = os.Rename(staged, path)
	}
}

// parseVersion splits a dotted numeric version such as "1.5.19".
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

func manifestURL() string {
	return fingerprint.ManifestBaseURL + "/manifests/" + fingerprint.CurrentPlatform() + ".json"
}

// fetchManifestVersion reads the release version agy's own updater sees.
func fetchManifestVersion(ctx context.Context, httpc *http.Client, url string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, manifestTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", err
	}
	resp, err := httpc.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("manifest: status %s", resp.Status)
	}
	var m fingerprint.Manifest
	if err := json.NewDecoder(resp.Body).Decode(&m); err != nil {
		return "", fmt.Errorf("manifest: %w", err)
	}
	if _, ok := parseVersion(m.Version); !ok {
		return "", fmt.Errorf("manifest: bad version %q", m.Version)
	}
	return m.Version, nil
}

// versionCheck compares the advertised identity with the current release.
// A newer release is learned by the heavy fingerprint install, started only
// after installDelay; until it publishes a verified identity the current one
// stays advertised.
type versionCheck struct {
	path            string
	manifestVersion func(context.Context) (string, error)
	after           func(ctx context.Context, delay time.Duration, fn func())
	install         func(context.Context)
	logf            func(format string, a ...any)
}

func (vc versionCheck) run(ctx context.Context) {
	current := currentIdentity()
	if _, err := os.Stat(vc.path); errors.Is(err, fs.ErrNotExist) {
		saveIdentity(vc.path, current)
	}
	latest, err := vc.manifestVersion(ctx)
	if err != nil {
		vc.logf("identity: manifest check failed, keeping %s: %v", current.Version, err)
		return
	}
	if order, ok := compareVersions(latest, current.Version); !ok || order <= 0 {
		return
	}
	vc.logf("identity: agy %s released; reading its build in %s", latest, installDelay)
	vc.after(ctx, installDelay, func() { vc.install(ctx) })
}

// afterDelay runs fn once delay has passed, unless ctx ends first.
func afterDelay(ctx context.Context, delay time.Duration, fn func()) {
	go func() {
		t := time.NewTimer(delay)
		defer t.Stop()
		select {
		case <-ctx.Done():
		case <-t.C:
			fn()
		}
	}()
}
