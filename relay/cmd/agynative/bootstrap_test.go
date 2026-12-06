package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	I "github.com/Chrys4lisfag/omp-agy-direct/relay/internal"
)

// upstreamCall is one request the fake Google received.
type upstreamCall struct {
	label  string
	method string
	host   string
	path   string
	query  string
	header http.Header
	body   string
}

// fakeGoogle answers every host the relay calls; a redirecting transport
// sends all of them to it with the original Host kept.
type fakeGoogle struct {
	srv    *httptest.Server
	delay  time.Duration
	mu     sync.Mutex
	calls  []upstreamCall
	counts map[string]int
	status map[string]func(n int) int // label -> status of its n-th call (0: 200)
}

var emails = map[string]string{"Bearer tok1": "a@example.com", "Bearer tok2": "A@example.com", "Bearer tok3": "b@example.com"}

func callLabel(host, path string) string {
	switch host {
	case "www.googleapis.com":
		return "userinfo"
	case I.AvatarHost:
		return "avatar"
	case "aicode.googleapis.com":
		return "fetchConfig"
	}
	return pathLabel(path)
}

func newFakeGoogle(t *testing.T) *fakeGoogle {
	g := &fakeGoogle{delay: 15 * time.Millisecond, counts: map[string]int{}, status: map[string]func(int) int{}}
	g.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		label := callLabel(r.Host, r.URL.Path)
		g.mu.Lock()
		g.counts[label]++
		n := g.counts[label]
		g.calls = append(g.calls, upstreamCall{label, r.Method, r.Host, r.URL.Path, r.URL.RawQuery, r.Header.Clone(), string(body)})
		statusOf := g.status[label]
		g.mu.Unlock()
		time.Sleep(g.delay)
		if statusOf != nil {
			if status := statusOf(n); status != 0 {
				w.WriteHeader(status)
				fmt.Fprintf(w, `{"error":{"code":%d}}`, status)
				return
			}
		}
		switch label {
		case "userinfo":
			email := emails[r.Header.Get("Authorization")]
			if email == "" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			fmt.Fprintf(w, `{"id":"1","email":%q,"picture":"https://%s/a/pic=s96-c"}`, email, I.AvatarHost)
		case "avatar":
			_, _ = w.Write([]byte("\x89PNG"))
		case "loadCodeAssist":
			_, _ = w.Write([]byte(`{"cloudaicompanionProject":"aicode-consumers"}`))
		case "fetchAvailableModels":
			_, _ = w.Write([]byte(catalogFixture))
		case "retrieveUserQuotaSummary":
			_, _ = w.Write([]byte(`{"groups":[]}`))
		case "streamGenerateContent":
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("data: {\"response\": {\"candidates\": [{\"content\": {\"parts\": [{\"text\": \"391\"}]}}]}}\r\n\r\n"))
		default:
			_, _ = w.Write([]byte("{}"))
		}
	}))
	t.Cleanup(g.srv.Close)
	return g
}

type redirectTransport struct{ target string }

func (rt redirectTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	out := req.Clone(req.Context())
	out.URL.Scheme = "http"
	out.URL.Host = rt.target
	out.Host = req.URL.Host
	return http.DefaultTransport.RoundTrip(out)
}

func (g *fakeGoogle) count(label string) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.counts[label]
}

func (g *fakeGoogle) snapshot() []upstreamCall {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.calls)
}

const testSecret = "0123456789abcdef0123"

type relayHarness struct {
	t      *testing.T
	google *fakeGoogle
	server *server
	mu     sync.Mutex
	logged []string
}

func newHarness(t *testing.T) *relayHarness {
	h := &relayHarness{t: t, google: newFakeGoogle(t)}
	h.server = newServer(&http.Client{Transport: redirectTransport{h.google.srv.Listener.Addr().String()}}, testSecret)
	h.server.logf = func(format string, a ...any) {
		h.mu.Lock()
		defer h.mu.Unlock()
		h.logged = append(h.logged, fmt.Sprintf(format, a...))
	}
	return h
}

func (h *relayHarness) do(path, token, body string, header map[string]string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	r.Header.Set(headerSecret, testSecret)
	r.Header.Set(headerAPIKey, `{"token":"`+token+`","projectId":"aicode-consumers"}`)
	for k, v := range header {
		r.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	h.server.handler().ServeHTTP(w, r)
	return w
}

const (
	streamPath = "/v1beta/models/gemini-4-neon:streamGenerateContent?alt=sse"
	promptBody = `{"contents":[{"role":"user","parts":[{"text":"What is 17*23?"}]}]}`
)

func (h *relayHarness) stream(token, body string, header map[string]string) {
	h.t.Helper()
	w := h.do(streamPath, token, body, header)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "391") {
		h.t.Fatalf("stream: %d %s", w.Code, w.Body.String())
	}
}

// waitBootstraps blocks until every started account bootstrap has finished.
func (h *relayHarness) waitBootstraps() {
	h.server.accounts.mu.Lock()
	var states []*accountState
	for _, st := range h.server.accounts.byKey {
		states = append(states, st)
	}
	h.server.accounts.mu.Unlock()
	for _, st := range states {
		<-st.done
	}
}

func labels(calls []upstreamCall) []string {
	out := make([]string, len(calls))
	for i, c := range calls {
		out[i] = c.label
	}
	return out
}

func sameSet(a, b []string) bool {
	a, b = slices.Clone(a), slices.Clone(b)
	slices.Sort(a)
	slices.Sort(b)
	return slices.Equal(a, b)
}

var aclBody = regexp.MustCompile(`^\{"trajectoryId":"([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})"\}$`)

// The first generation of an account runs agy's start-up sequence, then the
// trajectory's ACL, then the stream: same calls, phases, headers and bodies.
func TestFirstGenerationRunsAgySequence(t *testing.T) {
	h := newHarness(t)
	h.stream("tok1", promptBody, nil)
	calls := h.google.snapshot()

	var avatars []int
	var rest []upstreamCall
	for i, c := range calls {
		if c.host == "play.googleapis.com" {
			t.Fatalf("telemetry sent: %+v", c)
		}
		if c.label == "avatar" {
			avatars = append(avatars, i)
			continue
		}
		rest = append(rest, c)
	}
	phases := [][]string{
		{"userinfo", "loadCodeAssist"},
		{"fetchAdminControls", "fetchUserInfo", "fetchAvailableModels", "retrieveUserQuotaSummary"},
		{"loadCodeAssist"},
		{"userinfo", "listExperiments", "fetchUserInfo"},
		{"loadCodeAssist", "fetchConfig", "fetchConfig"},
		{"writeTrajectoryAcls"},
		{"streamGenerateContent"},
	}
	at := 0
	for i, phase := range phases {
		if at+len(phase) > len(rest) || !sameSet(labels(rest[at:at+len(phase)]), phase) {
			t.Fatalf("phase %d: want %v, sequence %v", i, phase, labels(calls))
		}
		at += len(phase)
	}
	if at != len(rest) {
		t.Fatalf("extra calls: %v", labels(rest[at:]))
	}

	// Each avatar follows its userinfo; the second precedes the last phase.
	index := func(label string, nth int) int {
		for i, c := range calls {
			if c.label == label {
				if nth == 0 {
					return i
				}
				nth--
			}
		}
		return -1
	}
	if len(avatars) != 2 || avatars[0] < index("userinfo", 0) || avatars[1] < index("userinfo", 1) || avatars[1] > index("loadCodeAssist", 2) {
		t.Fatalf("avatar positions %v in %v", avatars, labels(calls))
	}

	ua := I.AntigravityUA("")
	var trajectory string
	for _, c := range calls {
		got := map[string]string{}
		for k := range c.header {
			got[k] = c.header.Get(k)
		}
		delete(got, "Content-Length")
		want := map[string]string{"Accept-Encoding": "gzip"}
		switch c.label {
		case "userinfo":
			want["User-Agent"], want["Authorization"] = "Go-http-client/1.1", "Bearer tok1"
		case "avatar":
			want["User-Agent"] = "Go-http-client/1.1"
			if c.path != "/a/pic=s96-c" {
				t.Errorf("avatar path %q", c.path)
			}
		case "fetchConfig":
			want["User-Agent"], want["Authorization"] = ua, "Bearer tok1"
		default:
			want["User-Agent"], want["Authorization"], want["Content-Type"] = ua, "Bearer tok1", "application/json"
		}
		if fmt.Sprint(got) != fmt.Sprint(want) {
			t.Errorf("%s headers %v, want %v", c.label, got, want)
		}
		wantMethod, wantBody := http.MethodPost, `{"project":"aicode-consumers"}`
		switch c.label {
		case "userinfo", "avatar", "fetchConfig":
			wantMethod, wantBody = http.MethodGet, ""
		case "loadCodeAssist":
			wantBody = `{"metadata":{"ideType":"ANTIGRAVITY"}}`
		case "writeTrajectoryAcls":
			m := aclBody.FindStringSubmatch(c.body)
			if m == nil {
				t.Fatalf("ACL body %q", c.body)
			}
			trajectory, wantBody = m[1], c.body
		case "streamGenerateContent":
			var env struct {
				Request struct {
					Labels map[string]string `json:"labels"`
				} `json:"request"`
			}
			_ = json.Unmarshal([]byte(c.body), &env)
			if env.Request.Labels["trajectory_id"] != trajectory || trajectory == "" {
				t.Errorf("stream trajectory %q, ACL trajectory %q", env.Request.Labels["trajectory_id"], trajectory)
			}
			wantBody = c.body
		}
		if c.method != wantMethod || c.body != wantBody {
			t.Errorf("%s: %s %q, want %s %q", c.label, c.method, c.body, wantMethod, wantBody)
		}
		wantQuery := ""
		if c.label == "streamGenerateContent" {
			wantQuery = "alt=sse"
		}
		if c.query != wantQuery {
			t.Errorf("%s query %q", c.label, c.query)
		}
	}
	if len(h.logged) != 0 {
		t.Errorf("logged %v", h.logged)
	}
}

// Concurrent first requests of one account bootstrap it once; the bootstrap's
// models and quota answers serve /agy/models and /agy/quota.
func TestBootstrapOncePerAccount(t *testing.T) {
	h := newHarness(t)
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if w := h.do("/agy/models", "tok1", "{}", nil); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "gemini-4-neon") {
				t.Errorf("models: %d %s", w.Code, w.Body.String())
			}
		}()
	}
	wg.Wait()
	if w := h.do("/agy/quota", "tok1", "{}", nil); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"groups"`) {
		t.Fatalf("quota: %d %s", w.Code, w.Body.String())
	}
	h.waitBootstraps()
	for label, want := range map[string]int{
		"userinfo": 2, "avatar": 2, "loadCodeAssist": 3, "fetchAdminControls": 1, "fetchUserInfo": 2,
		"fetchAvailableModels": 1, "retrieveUserQuotaSummary": 1, "listExperiments": 1, "fetchConfig": 2,
	} {
		if got := h.google.count(label); got != want {
			t.Errorf("%s called %d times, want %d", label, got, want)
		}
	}

	// A new access token of the same account is identified, not bootstrapped.
	if w := h.do("/agy/models", "tok2", "{}", nil); w.Code != http.StatusOK {
		t.Fatalf("models with tok2: %d", w.Code)
	}
	h.waitBootstraps()
	if got := h.google.count("fetchAdminControls"); got != 1 {
		t.Fatalf("same account bootstrapped again (%d)", got)
	}
	if got := h.google.count("fetchAvailableModels"); got != 1 {
		t.Fatalf("catalog refetched for the same account (%d)", got)
	}

	// Another account sharing the project gets its own bootstrap.
	if w := h.do("/agy/models", "tok3", "{}", nil); w.Code != http.StatusOK {
		t.Fatalf("models with tok3: %d", w.Code)
	}
	h.waitBootstraps()
	if got := h.google.count("fetchAdminControls"); got != 2 {
		t.Fatalf("second account not bootstrapped (%d)", got)
	}
}

func TestACLOncePerTrajectory(t *testing.T) {
	h := newHarness(t)
	conversation := map[string]string{headerSession: "c1"}
	h.stream("tok1", promptBody, conversation)
	h.stream("tok1", promptBody, conversation)
	if got := h.google.count("writeTrajectoryAcls"); got != 1 {
		t.Fatalf("ACL sent %d times for one trajectory", got)
	}
	h.stream("tok1", promptBody, map[string]string{headerSession: "c2"})
	if got := h.google.count("writeTrajectoryAcls"); got != 2 {
		t.Fatalf("new trajectory: %d ACLs, want 2", got)
	}

	// One-off requests (no session, no user text) are each a new trajectory.
	oneOff := `{"contents":[{"role":"user","parts":[{"inlineData":{"mimeType":"image/png","data":"AA=="}}]}]}`
	h.stream("tok1", oneOff, nil)
	h.stream("tok1", oneOff, nil)
	if got := h.google.count("writeTrajectoryAcls"); got != 4 {
		t.Fatalf("one-off requests: %d ACLs, want 4", got)
	}

	// Concurrent first requests of a trajectory share one ACL and all wait for it.
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if w := h.do(streamPath, "tok1", promptBody, map[string]string{headerSession: "c3"}); w.Code != http.StatusOK {
				t.Errorf("stream: %d", w.Code)
			}
		}()
	}
	wg.Wait()
	if got := h.google.count("writeTrajectoryAcls"); got != 5 {
		t.Fatalf("concurrent trajectory: %d ACLs, want 5", got)
	}
	calls := h.google.snapshot()
	aclAt := -1
	for i, c := range calls {
		if c.label == "writeTrajectoryAcls" {
			aclAt = i
		}
	}
	streamsAfter := 0
	for _, c := range calls[aclAt+1:] {
		if c.label == "streamGenerateContent" {
			streamsAfter++
		}
	}
	if streamsAfter != 4 {
		t.Fatalf("%d of 4 concurrent streams followed their ACL: %v", streamsAfter, labels(calls))
	}
}

func TestBootstrapFailureDoesNotFailGeneration(t *testing.T) {
	h := newHarness(t)
	fail := func(int) int { return http.StatusInternalServerError }
	for _, label := range []string{"avatar", "loadCodeAssist", "fetchAdminControls", "fetchUserInfo", "retrieveUserQuotaSummary", "listExperiments", "fetchConfig", "writeTrajectoryAcls"} {
		h.google.status[label] = fail
	}
	h.google.status["fetchAvailableModels"] = func(n int) int {
		if n == 1 {
			return http.StatusServiceUnavailable
		}
		return 0
	}
	h.stream("tok1", promptBody, nil)
	if got := h.google.count("fetchAvailableModels"); got != 2 {
		t.Fatalf("fetchAvailableModels called %d times, want the bootstrap's and one retry", got)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.logged) != 2 {
		t.Fatalf("logged %d lines, want one for the bootstrap and one for the ACL: %q", len(h.logged), h.logged)
	}
	for _, line := range h.logged {
		if strings.Contains(line, "tok1") {
			t.Fatalf("token logged: %q", line)
		}
	}
}

func TestUnauthorizedStillSurfaces(t *testing.T) {
	h := newHarness(t)
	h.google.status["fetchAvailableModels"] = func(int) int { return http.StatusUnauthorized }
	h.google.status["loadCodeAssist"] = func(int) int { return http.StatusUnauthorized }
	if w := h.do("/agy/models", "expired", "{}", nil); w.Code != http.StatusUnauthorized {
		t.Fatalf("models with a rejected token: %d, want 401", w.Code)
	}
	if got := h.google.count("fetchAdminControls"); got != 0 {
		t.Fatalf("unidentified account bootstrapped")
	}
}
