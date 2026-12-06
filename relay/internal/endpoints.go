package internal

// Endpoints real agy.exe 1.5.25 (windows_amd64, sha256 c6b97f2e…, changelist
// 1036773067) calls beyond those in constants.go, from MITM captures on
// 2026-12-06. Every daily-cloudcode-pa call carries the SetAntigravityHeaders
// set; the other hosts are noted per constant.
const (
	PathFetchAdminControls       = "/v1internal:fetchAdminControls"
	PathRetrieveUserQuotaSummary = "/v1internal:retrieveUserQuotaSummary"
	// PathWriteTrajectoryAcls is posted once per new trajectory, before its
	// first streamGenerateContent: {"trajectoryId":"<uuid>"}.
	PathWriteTrajectoryAcls = "/v1internal:writeTrajectoryAcls"

	// AICodeFetchConfigURL is a GET without query or body; it carries the agy
	// User-Agent and Authorization but no Content-Type.
	AICodeFetchConfigURL = "https://aicode.googleapis.com/v1alpha:fetchConfig"

	// AvatarHost serves the userinfo `picture` URL agy downloads, without
	// Authorization and with Go's default User-Agent (as is userinfo itself).
	AvatarHost = "lh3.googleusercontent.com"

	// UpdaterManifestBaseURL serves /manifests/<os>_<arch>.json
	// ({version, url, sha512}), the release agy's own updater installs.
	UpdaterManifestBaseURL = "https://antigravity-cli-auto-updater-974169037036.us-central1.run.app"
)
