package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	I "github.com/Chrys4lisfag/omp-agy-direct/relay/internal"
)

// Account bootstrap: the calls real agy 1.5.25 makes after start, before its
// first generation (captured 2026-12-06; play.googleapis.com telemetry is not
// sent). Arrows are sequence points; calls on one line run in parallel:
//
//	userinfo (+ avatar once it answers) | loadCodeAssist
//	→ fetchAdminControls | fetchUserInfo | fetchAvailableModels | retrieveUserQuotaSummary
//	→ loadCodeAssist
//	→ userinfo (+ avatar) | listExperiments | fetchUserInfo
//	→ loadCodeAssist | fetchConfig | fetchConfig
//
// The relay runs it once per process per account, keyed by project and the
// userinfo email, on the account's first request; generation waits for it.
// Its fetchAvailableModels fills the catalog cache and its quota summary
// serves /agy/quota while fresh.

// loadCodeAssistBody is the exact body agy posts to loadCodeAssist.
const loadCodeAssistBody = `{"metadata":{"ideType":"ANTIGRAVITY"}}`

const (
	bootstrapTimeout = time.Minute
	quotaFreshness   = time.Minute
	tokenMemory      = 2 * time.Hour
)

// accountState is one account's bootstrap.
type accountState struct {
	key   string
	ready chan struct{} // closed once models and quota have answered
	done  chan struct{} // closed once the whole bootstrap has run

	mu            sync.Mutex
	quota         []byte
	quotaAt       time.Time
	genericPrompt bool
}

// setGenericPrompt records the account's generic-system-prompt experiment.
func (st *accountState) setGenericPrompt(v bool) {
	st.mu.Lock()
	st.genericPrompt = v
	st.mu.Unlock()
}

// usesGenericPrompt reports whether agy would send the generic prompt branch.
// The zero value (no experiment answer) is agy's coding fallback.
func (st *accountState) usesGenericPrompt() bool {
	if st == nil {
		return false
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.genericPrompt
}

// genericPromptFlag reads the generic-system-prompt flag out of a
// listExperiments answer. agy falls back to the coding branch when the flag is
// missing, so an unparseable body reads as false.
func genericPromptFlag(body []byte) bool {
	var answer struct {
		Flags []struct {
			Name      string `json:"name"`
			BoolValue bool   `json:"boolValue"`
		} `json:"flags"`
	}
	if json.Unmarshal(body, &answer) != nil {
		return false
	}
	for _, f := range answer.Flags {
		if f.Name == "generic-system-prompt" {
			return f.BoolValue
		}
	}
	return false
}

// freshQuota returns the bootstrap's quota summary while it is fresh.
func (st *accountState) freshQuota() []byte {
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.quota == nil || time.Since(st.quotaAt) > quotaFreshness {
		return nil
	}
	return st.quota
}

// tokenAccount maps one access token to its account once userinfo answered.
type tokenAccount struct {
	resolved chan struct{}
	key      string // "" when the account could not be identified
	at       time.Time
}

type accounts struct {
	httpc    *http.Client
	catalogs *catalogs
	note     func(body []byte)
	logf     func(format string, a ...any)

	mu     sync.Mutex
	tokens map[[32]byte]*tokenAccount
	byKey  map[string]*accountState
}

func newAccounts(httpc *http.Client, cats *catalogs, note func([]byte), logf func(string, ...any)) *accounts {
	return &accounts{
		httpc: httpc, catalogs: cats, note: note, logf: logf,
		tokens: map[[32]byte]*tokenAccount{},
		byKey:  map[string]*accountState{},
	}
}

// resolve returns the account the credential belongs to and its bootstrap,
// starting both on first sight. key is "" (and st nil) when userinfo failed or
// ctx ended; the request then proceeds without a bootstrap.
func (as *accounts) resolve(ctx context.Context, cred credential) (key string, st *accountState) {
	sum := sha256.Sum256([]byte(cred.token))
	as.mu.Lock()
	entry := as.tokens[sum]
	if entry == nil {
		now := time.Now()
		for k, e := range as.tokens {
			if now.Sub(e.at) > tokenMemory {
				delete(as.tokens, k)
			}
		}
		entry = &tokenAccount{resolved: make(chan struct{}), at: now}
		as.tokens[sum] = entry
		go as.identify(cred, sum, entry)
	}
	as.mu.Unlock()
	select {
	case <-entry.resolved:
	case <-ctx.Done():
		return "", nil
	}
	if entry.key == "" {
		return "", nil
	}
	as.mu.Lock()
	defer as.mu.Unlock()
	return entry.key, as.byKey[entry.key]
}

// identify runs agy's opening pair, userinfo and loadCodeAssist, and starts
// the bootstrap when the userinfo email names an account not seen before.
func (as *accounts) identify(cred credential, sum [32]byte, entry *tokenAccount) {
	ctx, cancel := context.WithTimeout(context.Background(), bootstrapTimeout)
	firstLoad := make(chan callResult, 1)
	go func() { firstLoad <- as.post(ctx, cred.token, I.PathLoadCodeAssist, []byte(loadCodeAssistBody)) }()
	info := as.userinfo(ctx, cred.token)

	key := ""
	if info.err == nil && info.status == http.StatusOK && info.email != "" {
		key = cred.project + "\x00" + strings.ToLower(info.email)
	}
	var st *accountState
	as.mu.Lock()
	entry.key = key
	if key == "" {
		delete(as.tokens, sum) // identify again on the next request
	} else if as.byKey[key] == nil {
		st = &accountState{key: key, ready: make(chan struct{}), done: make(chan struct{})}
		as.byKey[key] = st
	}
	as.mu.Unlock()
	close(entry.resolved)

	if st == nil {
		if key == "" {
			as.logf("account bootstrap skipped: userinfo %s", info.outcome())
		}
		go func() { <-firstLoad; cancel() }()
		return
	}
	go func() {
		defer cancel()
		as.bootstrap(ctx, cred, st, info, firstLoad)
	}()
}

func (as *accounts) bootstrap(ctx context.Context, cred credential, st *accountState, info userinfoResult, firstLoad <-chan callResult) {
	var failed []string
	var failMu sync.Mutex
	record := func(r callResult) callResult {
		if r.err != nil || r.status != http.StatusOK {
			as.note(r.body)
			failMu.Lock()
			failed = append(failed, r.label+" "+r.outcome())
			failMu.Unlock()
		}
		return r
	}
	project, _ := json.Marshal(struct {
		Project string `json:"project"`
	}{cred.project})
	post := func(path string, body []byte) func() callResult {
		return func() callResult { return record(as.post(ctx, cred.token, path, body)) }
	}
	loadCodeAssist := post(I.PathLoadCodeAssist, []byte(loadCodeAssistBody))
	fetchConfig := func() callResult { return record(as.get(ctx, cred.token, I.AICodeFetchConfigURL)) }

	firstAvatar := startAll(func() callResult { return record(as.avatar(ctx, info.picture)) })
	record(<-firstLoad)

	results := runAll(
		post(I.PathFetchAdminControls, project),
		post(I.PathFetchUserInfo, project),
		post(I.PathFetchAvailableModels, project),
		post(I.PathRetrieveUserQuotaSummary, project),
	)
	if models := results[2]; models.err == nil && models.status == http.StatusOK {
		if err := as.catalogs.store(st.key, models.body); err != nil {
			failMu.Lock()
			failed = append(failed, "fetchAvailableModels "+err.Error())
			failMu.Unlock()
		}
	}
	if quota := results[3]; quota.err == nil && quota.status == http.StatusOK {
		st.mu.Lock()
		st.quota, st.quotaAt = quota.body, time.Now()
		st.mu.Unlock()
	}
	close(st.ready)

	loadCodeAssist()
	phase := runAll(
		func() callResult {
			again := record(as.userinfo(ctx, cred.token).callResult)
			record(as.avatar(ctx, info.picture))
			return again
		},
		post(I.PathListExperiments, project),
		post(I.PathFetchUserInfo, project),
	)
	if experiments := phase[1]; experiments.err == nil && experiments.status == http.StatusOK {
		st.setGenericPrompt(genericPromptFlag(experiments.body))
	}
	runAll(loadCodeAssist, fetchConfig, fetchConfig)
	<-firstAvatar
	close(st.done)

	if len(failed) > 0 {
		as.logf("account bootstrap: %d call(s) failed: %s", len(failed), strings.Join(failed, "; "))
	}
}

// callResult is one upstream answer, read whole.
type callResult struct {
	label  string
	status int
	body   []byte
	err    error
}

func (r callResult) outcome() string {
	if r.err != nil {
		return r.err.Error()
	}
	return fmt.Sprintf("HTTP %d", r.status)
}

func do(httpc *http.Client, req *http.Request, label string) callResult {
	resp, err := httpc.Do(req)
	if err != nil {
		return callResult{label: label, err: err}
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	return callResult{label: label, status: resp.StatusCode, body: body, err: err}
}

func pathLabel(path string) string {
	_, name, _ := strings.Cut(path, ":")
	return name
}

// post sends a v1internal call with agy's headers.
func (as *accounts) post(ctx context.Context, token, path string, body []byte) callResult {
	req, err := newAgyPost(ctx, token, path, body)
	if err != nil {
		return callResult{label: pathLabel(path), err: err}
	}
	return do(as.httpc, req, pathLabel(path))
}

// get sends agy's fetchConfig: its User-Agent and Authorization, no body.
func (as *accounts) get(ctx context.Context, token, target string) callResult {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return callResult{label: "fetchConfig", err: err}
	}
	req.Header.Set("User-Agent", I.AntigravityUA(""))
	req.Header.Set("Authorization", "Bearer "+token)
	return do(as.httpc, req, "fetchConfig")
}

type userinfoResult struct {
	callResult
	email   string
	picture string
}

// userinfo reads the account as agy does: Go's default User-Agent, no other
// header but Authorization.
func (as *accounts) userinfo(ctx context.Context, token string) userinfoResult {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, I.GoogleUserInfoV2, nil)
	if err != nil {
		return userinfoResult{callResult: callResult{label: "userinfo", err: err}}
	}
	req.Header.Set("Authorization", "Bearer "+token)
	out := userinfoResult{callResult: do(as.httpc, req, "userinfo")}
	if out.err == nil && out.status == http.StatusOK {
		var info struct {
			Email   string `json:"email"`
			Picture string `json:"picture"`
		}
		if json.Unmarshal(out.body, &info) == nil {
			out.email, out.picture = info.Email, info.Picture
		}
	}
	return out
}

// avatar downloads the userinfo picture as agy does, without credentials. A
// picture URL that is not an https URL on the avatar host is not fetched.
func (as *accounts) avatar(ctx context.Context, picture string) callResult {
	u, err := url.Parse(picture)
	if err != nil || u.Scheme != "https" || u.Host != I.AvatarHost {
		return callResult{label: "avatar", status: http.StatusOK}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, picture, nil)
	if err != nil {
		return callResult{label: "avatar", err: err}
	}
	return do(as.httpc, req, "avatar")
}

// runAll runs the calls in parallel and returns their results in order.
func runAll(calls ...func() callResult) []callResult {
	out := make([]callResult, len(calls))
	var wg sync.WaitGroup
	for i, call := range calls {
		wg.Add(1)
		go func() {
			defer wg.Done()
			out[i] = call()
		}()
	}
	wg.Wait()
	return out
}

// startAll starts the calls and returns a channel closed once all finished.
func startAll(calls ...func() callResult) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		runAll(calls...)
		close(done)
	}()
	return done
}

// waitFor blocks until ch closes; false when ctx ends first.
func waitFor(ctx context.Context, ch <-chan struct{}) bool {
	select {
	case <-ch:
		return true
	case <-ctx.Done():
		return false
	}
}
