package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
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
	return savedIdentity{Version: builtinVersion, GoVersion: builtinGoVersion, BuildCL: builtinBuildCL}
}

func TestLoadIdentityIgnoresOlderOrInvalid(t *testing.T) {
	path := filepath.Join(t.TempDir(), "identity.json")
	for _, content := range []string{
		`{"version":"1.5.18","goVersion":"go-old","buildCl":"1030252320"}`,
		`{"version":"latest","goVersion":"go-x","buildCl":"1"}`,
		`{"version":"1.6.0","goVersion":"go-x"}`,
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
	writeFile(t, path, `{"version":"1.5.20","goVersion":"go-new","buildCl":"1040000000"}`)
	loadIdentity(path)
	if got, want := currentIdentity(), (savedIdentity{"1.5.20", "go-new", "1040000000"}); got != want {
		t.Errorf("newer saved identity not advertised: %+v", got)
	}
	useBuiltinIdentity()
}

func TestSaveIdentityKeepsNewer(t *testing.T) {
	path := filepath.Join(t.TempDir(), "identity.json")
	newer := savedIdentity{"1.5.20", "go-new", "1040000000"}
	saveIdentity(path, newer)
	saveIdentity(path, builtinIdentity())
	if got, _ := readIdentity(path); got != newer {
		t.Fatalf("older identity overwrote newer: %+v", got)
	}
	newest := savedIdentity{"1.6.0", "go-newest", "1050000000"}
	saveIdentity(path, newest)
	if got, _ := readIdentity(path); got != newest {
		t.Fatalf("newer identity not saved: %+v", got)
	}
}

// recordedCheck returns a versionCheck whose manifest answer is fixed and
// whose scheduled work is recorded instead of run.
func recordedCheck(path string, manifest func() (string, error)) (*versionCheck, *[]time.Duration, *[]func(), *int) {
	var delays []time.Duration
	var scheduled []func()
	installs := 0
	vc := &versionCheck{
		path:            path,
		manifestVersion: func(context.Context) (string, error) { return manifest() },
		after: func(_ context.Context, d time.Duration, fn func()) {
			delays = append(delays, d)
			scheduled = append(scheduled, fn)
		},
		install: func(context.Context) { installs++ },
		logf:    func(string, ...any) {},
	}
	return vc, &delays, &scheduled, &installs
}

func TestVersionCheckSameVersionOnlyWritesIdentity(t *testing.T) {
	useBuiltinIdentity()
	path := filepath.Join(t.TempDir(), "identity.json")
	vc, delays, _, installs := recordedCheck(path, func() (string, error) { return builtinVersion, nil })
	vc.run(context.Background())
	if len(*delays) != 0 || *installs != 0 {
		t.Fatalf("install scheduled for an unchanged release: %v", *delays)
	}
	if got, ok := readIdentity(path); !ok || got != builtinIdentity() {
		t.Fatalf("identity.json = %+v, %v; want the built-in identity", got, ok)
	}
}

func TestVersionCheckNewerReleaseKeepsVerifiedIdentity(t *testing.T) {
	useBuiltinIdentity()
	path := filepath.Join(t.TempDir(), "identity.json")
	vc, delays, scheduled, installs := recordedCheck(path, func() (string, error) { return "1.5.20", nil })
	vc.run(context.Background())
	if got := currentIdentity(); got != builtinIdentity() {
		t.Fatalf("advertised %+v before the new build was read", got)
	}
	if len(*delays) != 1 || (*delays)[0] != installDelay {
		t.Fatalf("scheduled delays %v; want one of %s", *delays, installDelay)
	}
	if *installs != 0 {
		t.Fatal("install ran before its delay")
	}
	(*scheduled)[0]()
	if *installs != 1 {
		t.Fatalf("installs after the delay = %d; want 1", *installs)
	}
	if got, _ := readIdentity(path); got != builtinIdentity() {
		t.Fatalf("identity.json = %+v; want the verified built-in identity", got)
	}
}

func TestVersionCheckFailureKeepsIdentity(t *testing.T) {
	useBuiltinIdentity()
	path := filepath.Join(t.TempDir(), "identity.json")
	vc, delays, _, _ := recordedCheck(path, func() (string, error) { return "", errors.New("offline") })
	vc.run(context.Background())
	if len(*delays) != 0 || currentIdentity() != builtinIdentity() {
		t.Fatalf("failed check changed state: delays %v identity %+v", *delays, currentIdentity())
	}
}

func TestFetchManifestVersion(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/manifests/windows_amd64.json":
			_, _ = w.Write([]byte(`{"version":"1.5.20","url":"https://example.invalid/agy.exe","sha512":"00"}`))
		case "/manifests/bad.json":
			_, _ = w.Write([]byte(`{"version":"soon"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	ctx := context.Background()
	if v, err := fetchManifestVersion(ctx, srv.Client(), srv.URL+"/manifests/windows_amd64.json"); err != nil || v != "1.5.20" {
		t.Fatalf("got %q, %v; want 1.5.20", v, err)
	}
	for _, path := range []string{"/manifests/bad.json", "/manifests/missing.json"} {
		if v, err := fetchManifestVersion(ctx, srv.Client(), srv.URL+path); err == nil {
			t.Errorf("%s: got %q; want an error", path, v)
		}
	}
}
