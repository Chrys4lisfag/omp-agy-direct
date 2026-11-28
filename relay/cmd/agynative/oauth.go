package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/Chrys4lisfag/omp-agy-direct/relay/auth"
	I "github.com/Chrys4lisfag/omp-agy-direct/relay/internal"
	"github.com/google/uuid"
)

// consumerProject is the project agy sends for a personal Google account.
// Every account-level call and every chat envelope in the agy.exe 1.5.18 and
// 1.5.19 captures carried it; loadCodeAssist is still consulted so a managed
// account's own project wins.
const consumerProject = "aicode-consumers"

// The sign-in request below is the one `agy acp --login` 1.5.19 prints
// (2026-11-28): Google redirects to a page on antigravity.google that shows the
// authorization code, and the user pastes it back. Parameter order is
// alphabetical, which url.Values.Encode produces.
const loginRedirectURI = "https://antigravity.google/oauth-callback"

var loginScopes = []string{
	"https://www.googleapis.com/auth/cloud-platform",
	"https://www.googleapis.com/auth/userinfo.email",
	"https://www.googleapis.com/auth/userinfo.profile",
	"https://www.googleapis.com/auth/cclog",
	"https://www.googleapis.com/auth/experimentsandconfigs",
	"https://www.googleapis.com/auth/aicode",
	"openid",
}

const loginLifetime = 15 * time.Minute

// login is one in-flight sign-in: the PKCE verifier its code must be exchanged with.
type login struct {
	verifier string
	started  time.Time
}

type logins struct {
	mu    sync.Mutex
	items map[string]*login
}

func newLogins() *logins { return &logins{items: map[string]*login{}} }

// start returns the URL to open in a browser and the id to finish with.
func (ls *logins) start() (id, authURL string, err error) {
	pkce, err := auth.NewPKCE()
	if err != nil {
		return "", "", err
	}
	id = uuid.NewString()
	query := url.Values{
		"access_type":           {"offline"},
		"client_id":             {I.OAuthClientID},
		"code_challenge":        {pkce.Challenge},
		"code_challenge_method": {"S256"},
		"prompt":                {"consent"},
		"redirect_uri":          {loginRedirectURI},
		"response_type":         {"code"},
		"scope":                 {strings.Join(loginScopes, " ")},
		"state":                 {uuid.NewString()},
	}
	ls.mu.Lock()
	defer ls.mu.Unlock()
	for key, l := range ls.items {
		if time.Since(l.started) > loginLifetime {
			delete(ls.items, key)
		}
	}
	ls.items[id] = &login{verifier: pkce.Verifier, started: time.Now()}
	return id, I.GoogleAuthEndpoint + "?" + query.Encode(), nil
}

// take returns the attempt once; a code can only be exchanged a single time.
func (ls *logins) take(id string) *login {
	ls.mu.Lock()
	defer ls.mu.Unlock()
	l := ls.items[id]
	delete(ls.items, id)
	return l
}

// pastedCode accepts the authorization code or the callback URL carrying it.
func pastedCode(input string) (string, error) {
	code := strings.TrimSpace(input)
	if u, err := url.Parse(code); err == nil && u.Scheme != "" && u.Host != "" {
		if reason := u.Query().Get("error"); reason != "" {
			return "", fmt.Errorf("google refused the sign-in: %s", reason)
		}
		code = u.Query().Get("code")
	}
	if code == "" || strings.ContainsAny(code, " \r\n") {
		return "", errors.New("paste the authorization code or the callback URL that contains it")
	}
	return code, nil
}

type tokenSet struct {
	AccessToken  string `json:"accessToken"`
	RefreshToken string `json:"refreshToken"`
	ExpiresAt    int64  `json:"expiresAt"` // Unix milliseconds
	Email        string `json:"email,omitempty"`
	ProjectID    string `json:"projectId,omitempty"`
}

// tokenRequest posts a grant to Google's token endpoint.
func tokenRequest(ctx context.Context, httpc *http.Client, form url.Values) (*tokenSet, error) {
	form.Set("client_id", I.OAuthClientID)
	form.Set("client_secret", I.OAuthClientSecret)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, I.GoogleTokenEndpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := httpc.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		return nil, &upstreamError{status: resp.StatusCode, body: body}
	}
	var out struct {
		AccessToken  string `json:"access_token"`
		ExpiresIn    int64  `json:"expires_in"`
		RefreshToken string `json:"refresh_token"`
	}
	if err := json.Unmarshal(body, &out); err != nil || out.AccessToken == "" {
		return nil, errors.New("token endpoint returned no access token")
	}
	return &tokenSet{
		AccessToken:  out.AccessToken,
		RefreshToken: out.RefreshToken,
		ExpiresAt:    time.Now().Add(time.Duration(out.ExpiresIn) * time.Second).UnixMilli(),
	}, nil
}

func exchangeCode(ctx context.Context, httpc *http.Client, code, verifier string) (*tokenSet, error) {
	tokens, err := tokenRequest(ctx, httpc, url.Values{
		"code":          {code},
		"code_verifier": {verifier},
		"grant_type":    {"authorization_code"},
		"redirect_uri":  {loginRedirectURI},
	})
	if err != nil {
		return nil, err
	}
	if tokens.RefreshToken == "" {
		return nil, errors.New("google returned no refresh token; remove the app's access in the Google account and sign in again")
	}
	tokens.Email = fetchEmail(ctx, httpc, tokens.AccessToken)
	tokens.ProjectID = discoverProject(ctx, httpc, tokens.AccessToken)
	return tokens, nil
}

func refreshTokens(ctx context.Context, httpc *http.Client, refreshToken string) (*tokenSet, error) {
	tokens, err := tokenRequest(ctx, httpc, url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {refreshToken},
	})
	if err != nil {
		return nil, err
	}
	if tokens.RefreshToken == "" {
		tokens.RefreshToken = refreshToken
	}
	return tokens, nil
}

// fetchEmail reads the account's address; an empty result is not an error.
func fetchEmail(ctx context.Context, httpc *http.Client, accessToken string) string {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, I.GoogleUserInfoV2, nil)
	if err != nil {
		return ""
	}
	req.Header.Set("Authorization", "Bearer "+accessToken)
	resp, err := httpc.Do(req)
	if err != nil {
		return ""
	}
	defer resp.Body.Close()
	var out struct {
		Email string `json:"email"`
	}
	if resp.StatusCode != http.StatusOK || json.NewDecoder(resp.Body).Decode(&out) != nil {
		return ""
	}
	return out.Email
}

// discoverProject sends the loadCodeAssist body agy sends and returns the
// account's project, or the consumer project when none is assigned.
func discoverProject(ctx context.Context, httpc *http.Client, accessToken string) string {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, I.EndpointDaily+I.PathLoadCodeAssist,
		bytes.NewReader([]byte(`{"metadata":{"ideType":"ANTIGRAVITY"}}`)))
	if err != nil {
		return consumerProject
	}
	I.SetAntigravityHeaders(req, accessToken, "")
	resp, err := httpc.Do(req)
	if err != nil {
		return consumerProject
	}
	defer resp.Body.Close()
	var out struct {
		Project json.RawMessage `json:"cloudaicompanionProject"`
	}
	if resp.StatusCode != http.StatusOK || json.NewDecoder(resp.Body).Decode(&out) != nil {
		return consumerProject
	}
	var id string
	if json.Unmarshal(out.Project, &id) == nil && id != "" {
		return id
	}
	var object struct {
		ID string `json:"id"`
	}
	if json.Unmarshal(out.Project, &object) == nil && object.ID != "" {
		return object.ID
	}
	return consumerProject
}
