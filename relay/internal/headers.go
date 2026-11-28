package internal

import (
	"fmt"
	"net/http"
)

// Real agy.exe wire fingerprint for cloudcode-pa requests. Verified by a
// hash-bound MITM capture of agy.exe 1.5.18 (sha256 a3c1da45…3221d) against
// daily-cloudcode-pa.googleapis.com on 2026-11-28; every v1internal:* call
// (loadCodeAssist, fetchAvailableModels, streamGenerateContent, …) carried
// exactly this header set:
//
//	User-Agent: antigravity/cli/<version> (aidev_client; os_type=<os>; arch=<arch>; cl=<changelist>; auth_method=consumer)
//	Authorization: Bearer ya29.<token>
//	Content-Type: application/json
//	Accept-Encoding: gzip
//	Content-Length / Host
//
// Notably absent: Client-Metadata, X-Goog-Api-Client and Accept.
//
// The User-Agent template is "%s/%s (%s)" in the binary; older builds (up to at
// least 1.1.26) sent the shorter "antigravity/cli/<version> <os>/<arch>".
// Upstream still accepts the short form, but model availability is gated on
// the advertised version (1.1.26 gets 404 for Gemini 4), so the full current
// identity is advertised.

// uaAuthMethod is the auth_method value real agy reports for a personal Google
// account signed in through OAuth, which is what every pooled account is.
const uaAuthMethod = "consumer"

// AntigravityUA returns the User-Agent agy.exe uses for cloudcode-pa requests.
//
// version == "" selects the live-refreshed build. The changelist always
// belongs to the live build, so an explicit version override is only
// meaningful when it names that same build.
func AntigravityUA(version string) string {
	if version == "" {
		version = LatestAntigravityVersion()
	}
	osType, arch := UAPlatform()
	return fmt.Sprintf("antigravity/cli/%s (aidev_client; os_type=%s; arch=%s; cl=%s; auth_method=%s)",
		version, osType, arch, LatestBuildCL(), uaAuthMethod)
}

// LoadCodeAssistUA — alias of AntigravityUA: agy sends the same User-Agent on
// every v1internal:* path.
func LoadCodeAssistUA(version string) string {
	return AntigravityUA(version)
}

// SetAntigravityHeaders writes the agy.exe-style header set onto req.
// Pass version="" to use the live-refreshed Antigravity version.
//
// Accept-Encoding is deliberately left to Go's http.Transport: it adds "gzip"
// (matching agy) AND transparently decompresses, but only when the caller has
// not set the header itself.
func SetAntigravityHeaders(req *http.Request, accessToken, version string) {
	req.Header.Set("User-Agent", AntigravityUA(version))
	req.Header.Set("Content-Type", "application/json")
	if accessToken != "" {
		req.Header.Set("Authorization", "Bearer "+accessToken)
	}
}

func SetLoadCodeAssistHeaders(req *http.Request, accessToken, version string) {
	SetAntigravityHeaders(req, accessToken, version)
}
