package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestCompareVersions(t *testing.T) {
	ordered := []string{"1.5.19", "1.5.20", "1.6.0", "1.10.0"}
	for i := range len(ordered) - 1 {
		a, b := ordered[i], ordered[i+1]
		if order, ok := compareVersions(a, b); !ok || order != -1 {
			t.Errorf("compareVersions(%s, %s) = %d, %v; want -1", a, b, order, ok)
		}
		if order, ok := compareVersions(b, a); !ok || order != 1 {
			t.Errorf("compareVersions(%s, %s) = %d, %v; want 1", b, a, order, ok)
		}
	}
	if order, ok := compareVersions("1.6", "1.6.0"); !ok || order != 0 {
		t.Errorf("1.6 vs 1.6.0 = %d, %v; want 0", order, ok)
	}
	for _, bad := range []string{"", "1.x", "v1.5.19", "1..2"} {
		if _, ok := compareVersions(bad, "1.5.19"); ok {
			t.Errorf("compareVersions(%q) parsed", bad)
		}
	}
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func builtinIdentity() savedIdentity {
	return savedIdentity{Version: builtinVersion, BuildCL: builtinBuildCL}
}

func TestLoadIdentityIgnoresOlderOrInvalid(t *testing.T) {
	t.Cleanup(useBuiltinIdentity)
	path := filepath.Join(t.TempDir(), "identity.json")
	for _, content := range []string{
		`{"version":"1.5.19","goVersion":"go-old","buildCl":"1031513713"}`,
		`{"version":"1.5.25","buildCl":"1099999999"}`,
		`{"version":"latest","buildCl":"1040000000"}`,
		`{"version":"1.6.0","buildCl":"x"}`,
		`{"version":"1.6.0"}`,
		`not json`,
	} {
		useBuiltinIdentity()
		writeFile(t, path, content)
		loadIdentity(path)
		if got := currentIdentity(); got != builtinIdentity() {
			t.Errorf("saved %s replaced the built-in identity: %+v", content, got)
		}
	}

	useBuiltinIdentity()
	writeFile(t, path, `{"version":"1.5.30","buildCl":"1040000000"}`)
	loadIdentity(path)
	if got, want := currentIdentity(), (savedIdentity{"1.5.30", "1040000000"}); got != want {
		t.Errorf("newer saved identity not advertised: %+v", got)
	}
}

func TestSaveIdentityKeepsNewer(t *testing.T) {
	path := filepath.Join(t.TempDir(), "identity.json")
	newer := savedIdentity{"1.5.30", "1040000000"}
	saveIdentity(path, newer)
	saveIdentity(path, builtinIdentity())
	if got, _ := readIdentity(path); got != newer {
		t.Fatalf("older identity overwrote newer: %+v", got)
	}
	newest := savedIdentity{"1.6.0", "1050000000"}
	saveIdentity(path, newest)
	if got, _ := readIdentity(path); got != newest {
		t.Fatalf("newer identity not saved: %+v", got)
	}
	if _, err := os.Stat(path + ".tmp"); !os.IsNotExist(err) {
		t.Fatalf("staging file left behind: %v", err)
	}
}

// releaseServer serves the updater manifests and the windows artifact.
type releaseServer struct {
	*httptest.Server
	artifact *fakeArtifact
	mu       sync.Mutex
	versions map[string]string // platform -> manifest version
	hits     atomic.Int32      // manifest requests for the host platform
	host     string
}

func newReleaseServer(t *testing.T, host string, artifact *fakeArtifact) *releaseServer {
	rs := &releaseServer{artifact: artifact, versions: map[string]string{}, host: host}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /manifests/{file}", func(w http.ResponseWriter, r *http.Request) {
		platform := r.PathValue("file")
		platform = platform[:len(platform)-len(".json")]
		if platform == rs.host {
			rs.hits.Add(1)
		}
		rs.mu.Lock()
		version := rs.versions[platform]
		rs.mu.Unlock()
		if version == "" {
			http.NotFound(w, r)
			return
		}
		fmt.Fprintf(w, `{"version":%q,"url":%q,"sha512":"00"}`, version, rs.URL+"/artifact/"+platform)
	})
	mux.Handle("GET /artifact/windows_amd64", artifact)
	rs.Server = httptest.NewServer(mux)
	t.Cleanup(rs.Close)
	return rs
}

func (rs *releaseServer) release(platform, version string) {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	rs.versions[platform] = version
}

func testUpdater(rs *releaseServer, path string) *identityUpdater {
	u := newIdentityUpdater(path, rs.Client(), func(string, ...any) {})
	u.base = rs.URL
	u.platform = rs.host
	u.scanner = testScanner(rs.Client())
	return u
}

func TestNewReleaseIsAdvertisedOnlyOnceItsChangelistIsRead(t *testing.T) {
	t.Cleanup(useBuiltinIdentity)
	useBuiltinIdentity()
	artifact := newArtifact(100_000, -1)
	rs := newReleaseServer(t, "windows_amd64", artifact)
	path := filepath.Join(t.TempDir(), "identity.json")
	u := testUpdater(rs, path)

	rs.release("windows_amd64", "1.5.24")
	u.check(context.Background())
	if got := currentIdentity(); got != builtinIdentity() {
		t.Fatalf("older release changed the identity: %+v", got)
	}

	rs.release("windows_amd64", "1.5.30")
	u.check(context.Background())
	if got := currentIdentity(); got != builtinIdentity() {
		t.Fatalf("release without a readable changelist changed the identity: %+v", got)
	}
	if _, ok := readIdentity(path); ok {
		t.Fatal("identity saved before the changelist was read")
	}

	artifact.place(35_000)
	u.check(context.Background())
	want := savedIdentity{"1.5.30", "1040000123"}
	if got := currentIdentity(); got != want {
		t.Fatalf("identity = %+v, want %+v", got, want)
	}
	if got, _ := readIdentity(path); got != want {
		t.Fatalf("saved identity = %+v, want %+v", got, want)
	}
}

func TestOtherHostsReadTheWindowsRelease(t *testing.T) {
	t.Cleanup(useBuiltinIdentity)
	useBuiltinIdentity()
	rs := newReleaseServer(t, "linux_arm64", newArtifact(100_000, 35_000))
	u := testUpdater(rs, "")

	// The host release is newer but the windows one is not yet: keep.
	rs.release("linux_arm64", "1.5.30")
	rs.release("windows_amd64", "1.5.25")
	u.check(context.Background())
	if got := currentIdentity(); got != builtinIdentity() {
		t.Fatalf("identity changed without a newer windows release: %+v", got)
	}

	rs.release("windows_amd64", "1.5.30")
	u.check(context.Background())
	if got, want := currentIdentity(), (savedIdentity{"1.5.30", "1040000123"}); got != want {
		t.Fatalf("identity = %+v, want %+v", got, want)
	}
}

func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestUpdaterRechecksPeriodically(t *testing.T) {
	t.Cleanup(useBuiltinIdentity)
	useBuiltinIdentity()
	rs := newReleaseServer(t, "windows_amd64", newArtifact(100_000, 35_000))
	rs.release("windows_amd64", "1.5.25")
	path := filepath.Join(t.TempDir(), "identity.json")
	u := testUpdater(rs, path)
	tick := make(chan time.Time)
	var delays []time.Duration
	var mu sync.Mutex
	u.after = func(d time.Duration) <-chan time.Time {
		mu.Lock()
		delays = append(delays, d)
		mu.Unlock()
		return tick
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go u.run(ctx)

	eventually(t, "the start-up check", func() bool { return rs.hits.Load() == 1 })
	if got, ok := readIdentity(path); !ok || got != builtinIdentity() {
		t.Fatalf("first run did not save the built-in identity: %+v", got)
	}
	rs.release("windows_amd64", "1.5.30")
	tick <- time.Now()
	eventually(t, "the periodic check", func() bool { return currentIdentity().Version == "1.5.30" })
	if rs.hits.Load() != 2 {
		t.Fatalf("manifest fetched %d times, want 2", rs.hits.Load())
	}
	mu.Lock()
	defer mu.Unlock()
	if len(delays) == 0 || delays[0] != recheckInterval {
		t.Fatalf("recheck delays = %v, want %v", delays, recheckInterval)
	}
}

func TestRejectionTriggersRateLimitedCheck(t *testing.T) {
	t.Cleanup(useBuiltinIdentity)
	useBuiltinIdentity()
	rs := newReleaseServer(t, "windows_amd64", newArtifact(100_000, 35_000))
	rs.release("windows_amd64", "1.5.25")
	u := testUpdater(rs, "")
	u.after = func(time.Duration) <-chan time.Time { return nil }
	var now atomic.Int64
	now.Store(time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC).UnixNano())
	u.now = func() time.Time { return time.Unix(0, now.Load()) }
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go u.run(ctx)
	eventually(t, "the start-up check", func() bool { return rs.hits.Load() == 1 })

	u.versionRejected()
	eventually(t, "the rejection check", func() bool { return rs.hits.Load() == 2 })

	now.Add(int64(rejectionCooldown - time.Second))
	u.versionRejected()
	time.Sleep(100 * time.Millisecond)
	if got := rs.hits.Load(); got != 2 {
		t.Fatalf("rejection within the cooldown checked again (%d checks)", got)
	}

	now.Add(int64(time.Second))
	u.versionRejected()
	eventually(t, "the check after the cooldown", func() bool { return rs.hits.Load() == 3 })
}

func TestServerRejectionHook(t *testing.T) {
	s := newServer(http.DefaultClient, "secret-secret-secret")
	calls := 0
	s.versionRejected = func() { calls++ }
	w := httptest.NewRecorder()
	s.relayError(w, &upstreamError{status: 400, body: []byte(`{"error":{"message":"This version of Antigravity is no longer supported."}}`)})
	s.relayError(w, &upstreamError{status: 429, body: []byte(`{"error":{"message":"quota"}}`)})
	if calls != 1 {
		t.Fatalf("versionRejected called %d times, want 1", calls)
	}
}
