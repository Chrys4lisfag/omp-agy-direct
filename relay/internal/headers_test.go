package internal

import (
	"net/http"
	"testing"
)

// The captured agy.exe 1.5.18 User-Agent, byte for byte.
const capturedUA1518 = "antigravity/cli/1.5.18 (aidev_client; os_type=windows; arch=amd64; cl=1030252320; auth_method=consumer)"

func TestAntigravityUAMatchesCapturedDefaultBuild(t *testing.T) {
	if got := AntigravityUA(DefaultAntigravityVersion); got != capturedUA1518 {
		t.Fatalf("UA = %q, want %q", got, capturedUA1518)
	}
}

func TestSetLiveIdentityPublishesVersionAndChangelistTogether(t *testing.T) {
	t.Cleanup(func() { SetLiveIdentity(DefaultAntigravityVersion, DefaultGoVersion, DefaultBuildCL) })

	SetLiveIdentity("1.6.0", "", "1040000000")
	want := "antigravity/cli/1.6.0 (aidev_client; os_type=windows; arch=amd64; cl=1040000000; auth_method=consumer)"
	if got := AntigravityUA(""); got != want {
		t.Fatalf("UA = %q, want %q", got, want)
	}

	// An unreadable changelist must not blank the one already advertised.
	SetLiveIdentity("1.6.1", "", "")
	if got := LatestBuildCL(); got != "1040000000" {
		t.Fatalf("changelist = %q, want it retained", got)
	}
}

func TestSetUAPlatformFollowsFingerprintedBuild(t *testing.T) {
	t.Cleanup(func() { SetUAPlatform("windows_amd64") })

	SetUAPlatform("linux_arm64")
	if osType, arch := UAPlatform(); osType != "linux" || arch != "arm64" {
		t.Fatalf("platform = %s/%s", osType, arch)
	}
	SetUAPlatform("garbage")
	if osType, arch := UAPlatform(); osType != "linux" || arch != "arm64" {
		t.Fatalf("malformed key changed platform to %s/%s", osType, arch)
	}
}

func TestSetAntigravityHeadersSendsOnlyCapturedHeaders(t *testing.T) {
	req, _ := http.NewRequest(http.MethodPost, "https://example/", nil)
	SetAntigravityHeaders(req, "ya29.test", "")

	if got := req.Header.Get("Authorization"); got != "Bearer ya29.test" {
		t.Errorf("Authorization = %q", got)
	}
	if got := req.Header.Get("Content-Type"); got != "application/json" {
		t.Errorf("Content-Type = %q", got)
	}
	for _, absent := range []string{"X-Goog-Api-Client", "Client-Metadata", "Accept", "Accept-Encoding"} {
		if got := req.Header.Get(absent); got != "" {
			t.Errorf("%s must not be set, got %q", absent, got)
		}
	}
	if len(req.Header) != 3 {
		t.Errorf("header set = %v, want exactly User-Agent, Content-Type, Authorization", req.Header)
	}
}
