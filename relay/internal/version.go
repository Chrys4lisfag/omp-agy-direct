package internal

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"
)

// AutoUpdaterReleasesURL — Cloud-Run service agy.exe polls for new builds.
// Returns JSON [{version, execution_id}, ...] sorted newest-first.
// Project number 974169037036 = Google's Antigravity-CLI updater project.
const AutoUpdaterReleasesURL = "https://antigravity-auto-updater-974169037036.us-central1.run.app/releases"

// DefaultGoVersion is the platformVersion advertised when no live fingerprint
// has been published. Captured from a real agy.exe build at the time of
// recording; fingerprint.Refresher overrides this in production via
// SetLiveFingerprint.
const DefaultGoVersion = "go1.27-20260427-RC04 cl/906595525 +5fb2392a6f X:boringcrypto,simd"

var (
	versionMu     sync.RWMutex
	cachedVersion = DefaultAntigravityVersion
	cachedGoVer   = DefaultGoVersion
	cachedBuildCL = DefaultBuildCL
	cachedUAOS    = "windows"
	cachedUAArch  = "amd64"
	versionExpiry time.Time
)

// LatestBuildCL returns the google3 changelist real agy advertises in its
// User-Agent ("cl=<n>") for the currently advertised version.
func LatestBuildCL() string {
	versionMu.RLock()
	defer versionMu.RUnlock()
	if cachedBuildCL != "" {
		return cachedBuildCL
	}
	return DefaultBuildCL
}

// UAPlatform returns the os_type / arch pair advertised in the User-Agent.
// It follows the platform whose binary is fingerprinted, so the advertised
// version, changelist and platform always describe one real build.
func UAPlatform() (osType, arch string) {
	versionMu.RLock()
	defer versionMu.RUnlock()
	return cachedUAOS, cachedUAArch
}

// SetUAPlatform records the fingerprinted platform key ("windows_amd64",
// "linux_amd64", "darwin_arm64"). Malformed keys are ignored.
func SetUAPlatform(platform string) {
	osType, arch, ok := strings.Cut(strings.TrimSpace(platform), "_")
	if !ok || osType == "" || arch == "" {
		return
	}
	versionMu.Lock()
	defer versionMu.Unlock()
	cachedUAOS, cachedUAArch = osType, arch
}

// SetLiveIdentity atomically publishes the advertised version together with
// the Go build string and build changelist extracted from that same binary.
// Empty arguments leave the corresponding field unchanged.
func SetLiveIdentity(version, goVersion, buildCL string) {
	versionMu.Lock()
	defer versionMu.Unlock()
	if version != "" {
		cachedVersion = version
	}
	if goVersion != "" {
		cachedGoVer = goVersion
	}
	if buildCL != "" {
		cachedBuildCL = buildCL
	}
	versionExpiry = time.Now().Add(24 * time.Hour)
}

// LatestAntigravityVersion returns the version string to advertise. If we've
// fetched the live latest from the auto-updater within the last 24h, returns
// that; otherwise returns the most recently cached value (stale-while-
// revalidate). Only when no version has ever been cached do we fall back to
// DefaultAntigravityVersion.
//
// The previous behavior — falling back to DefaultAntigravityVersion the
// moment versionExpiry passed — caused a 1.21.9 ↔ 1.0.10 oscillation
// observed in production: after 24h the cache "expired", default 1.21.9
// got advertised, upstream rejected it ("no longer supported"), the
// gateway fired fingerprint.ForceRefresh which hit the
// Refresher-snap-matches-manifest early-return path and never re-armed
// versionExpiry. Stale-while-revalidate breaks the loop: a manually
// cached value is ALWAYS preferred to the hardcoded default, even when
// the freshness TTL has elapsed.
func LatestAntigravityVersion() string {
	versionMu.RLock()
	defer versionMu.RUnlock()
	if cachedVersion != "" {
		return cachedVersion
	}
	return DefaultAntigravityVersion
}

// LatestGoVersion returns the Go build string to advertise in Unleash
// metrics platformVersion. Falls back to DefaultGoVersion when no live
// fingerprint has been published.
func LatestGoVersion() string {
	versionMu.RLock()
	defer versionMu.RUnlock()
	if cachedGoVer != "" {
		return cachedGoVer
	}
	return DefaultGoVersion
}

// SetLiveFingerprint atomically updates both the advertised Antigravity
// version and the Go build string. fingerprint.Refresher calls this on each
// successful manifest fetch. Either argument may be empty to leave that
// field at its current value.
func SetLiveFingerprint(version, goVersion string) {
	versionMu.Lock()
	defer versionMu.Unlock()
	if version != "" {
		cachedVersion = version
	}
	if goVersion != "" {
		cachedGoVer = goVersion
	}
	versionExpiry = time.Now().Add(24 * time.Hour)
}

// RefreshAntigravityVersion fetches the current Antigravity build from the
// public updater and caches it. Safe to call concurrently.
// Returns the resolved version (or fallback on error).
func RefreshAntigravityVersion(ctx context.Context) (string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, AutoUpdaterReleasesURL, nil)
	c := &http.Client{Timeout: 10 * time.Second}
	resp, err := c.Do(req)
	if err != nil {
		return DefaultAntigravityVersion, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return DefaultAntigravityVersion, fmt.Errorf("updater %d", resp.StatusCode)
	}
	var list []struct {
		Version     string `json:"version"`
		ExecutionID string `json:"execution_id"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&list); err != nil {
		return DefaultAntigravityVersion, err
	}
	if len(list) == 0 || list[0].Version == "" {
		return DefaultAntigravityVersion, errors.New("empty releases list")
	}
	versionMu.Lock()
	cachedVersion = list[0].Version
	versionExpiry = time.Now().Add(6 * time.Hour)
	versionMu.Unlock()
	return cachedVersion, nil
}

// ---------------------------------------------------------------------------
// Force-refresh hook — lets the gateway layer signal "current advertised
// version is being rejected upstream; please refresh now". The fingerprint
// package wires the real refresher into this slot during fingerprint.Install;
// callers that detect "no longer supported" / similar errors call
// ForceRefreshFingerprint() and the refresher fetches the current manifest
// out-of-cycle, updates the cache, and the next request uses the new value.
//
// Defense in depth: even if Google rolls a new mandatory version BEFORE our
// 6 h poll wakes up, the first rejected request triggers a refresh and the
// retry succeeds.

var (
	forceRefreshMu sync.RWMutex
	forceRefreshFn func()
)

// SetForceRefreshFingerprint registers the callback the fingerprint
// refresher uses to perform an out-of-cycle manifest pull. Pass nil to
// clear. Subsequent calls overwrite. Safe for concurrent use.
func SetForceRefreshFingerprint(fn func()) {
	forceRefreshMu.Lock()
	forceRefreshFn = fn
	forceRefreshMu.Unlock()
}

// ForceRefreshFingerprint asks the registered refresher to fetch a fresh
// manifest immediately. No-op when no refresher is installed. The call
// dispatches the refresh on a goroutine so the caller (typically deep
// inside the gateway request path) doesn't block. Idempotent — multiple
// rapid calls coalesce because the refresher's mutex serializes them.
func ForceRefreshFingerprint() {
	forceRefreshMu.RLock()
	fn := forceRefreshFn
	forceRefreshMu.RUnlock()
	if fn != nil {
		go fn()
	}
}
