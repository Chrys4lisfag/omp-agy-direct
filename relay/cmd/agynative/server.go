package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/Chrys4lisfag/omp-agy-direct/relay/fingerprint"
	I "github.com/Chrys4lisfag/omp-agy-direct/relay/internal"
)

// credential is the Google account a request acts for. The server stores
// none: every request carries its own.
type credential struct {
	token   string
	project string
}

type server struct {
	httpc    *http.Client
	secret   string
	catalogs *catalogs
	sessions *sessions
	logins   *logins
}

func newServer(httpc *http.Client, secret string) *server {
	return &server{
		httpc:    httpc,
		secret:   secret,
		catalogs: newCatalogs(httpc),
		sessions: newSessions(),
		logins:   newLogins(),
	}
}

const (
	headerSecret  = "X-Agy-Secret"
	headerProject = "X-Agy-Project"
	headerEffort  = "X-Agy-Effort"
	headerSession = "X-Agy-Session"
	headerAPIKey  = "X-Goog-Api-Key"

	modelsPrefix = "/v1beta/models/"
	streamSuffix = ":streamGenerateContent"
)

func (s *server) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /agy/identity", s.handleIdentity)
	mux.HandleFunc("POST /agy/models", s.handleModels)
	mux.HandleFunc("POST /agy/quota", s.handleQuota)
	mux.HandleFunc("POST /agy/oauth/start", s.handleOAuthStart)
	mux.HandleFunc("POST /agy/oauth/finish", s.handleOAuthFinish)
	mux.HandleFunc("POST /agy/oauth/refresh", s.handleOAuthRefresh)
	mux.HandleFunc("POST "+modelsPrefix, s.handleStream)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// The secret keeps other local processes and browser pages from
		// spending an account through this relay.
		if subtle.ConstantTimeCompare([]byte(r.Header.Get(headerSecret)), []byte(s.secret)) != 1 {
			writeError(w, http.StatusUnauthorized, "UNAUTHENTICATED", "missing or wrong "+headerSecret)
			return
		}
		mux.ServeHTTP(w, r)
	})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// writeError answers in Google's error shape so Gemini clients parse it.
func writeError(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, map[string]any{
		"error": map[string]any{"code": status, "message": message, "status": code},
	})
}

// relayError passes an upstream failure through unchanged; anything else is
// reported as a gateway fault.
func relayError(w http.ResponseWriter, err error) {
	var upstream *upstreamError
	if errors.As(err, &upstream) {
		noteVersionRejection(upstream.body)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(upstream.status)
		_, _ = w.Write(upstream.body)
		return
	}
	if errors.Is(err, context.Canceled) {
		return
	}
	writeError(w, http.StatusBadGateway, "UNAVAILABLE", err.Error())
}

// noteVersionRejection refreshes the advertised agy build when upstream says
// the current one is too old, so the next request carries the new identity.
func noteVersionRejection(body []byte) {
	if bytes.Contains(bytes.ToLower(body), []byte("no longer supported")) {
		fingerprint.ForceRefresh()
	}
}

// requestCredential reads the account a request acts for: a bearer token with
// an optional X-Agy-Project, or x-goog-api-key holding the raw token or
// {"token":…,"projectId":…}, the header stock Gemini clients put their key in.
func requestCredential(w http.ResponseWriter, r *http.Request) (credential, bool) {
	project := r.Header.Get(headerProject)
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || token == "" {
		token, project = apiKeyCredential(r.Header.Get(headerAPIKey), project)
	}
	if token == "" {
		writeError(w, http.StatusUnauthorized, "UNAUTHENTICATED", "missing Authorization bearer token or x-goog-api-key")
		return credential{}, false
	}
	if project == "" {
		project = consumerProject
	}
	return credential{token: token, project: project}, true
}

// apiKeyCredential splits an x-goog-api-key value into token and project; a
// JSON key without projectId keeps the given project.
func apiKeyCredential(value, project string) (string, string) {
	value = strings.TrimSpace(value)
	if !strings.HasPrefix(value, "{") {
		return value, project
	}
	var key struct {
		Token     string `json:"token"`
		ProjectID string `json:"projectId"`
	}
	if json.Unmarshal([]byte(value), &key) != nil {
		return "", project
	}
	if key.ProjectID != "" {
		project = key.ProjectID
	}
	return key.Token, project
}

// pickTarget chooses the SKU: the X-Agy-Effort header, else the body's
// thinking level, else the family default. Only a body effort the family
// lacks is clamped to its nearest one; a header effort must exist.
func pickTarget(cat *catalog, model, headerEffort string, req *clientRequest) (*sku, error) {
	if strings.TrimSpace(headerEffort) != "" {
		return cat.resolve(model, headerEffort)
	}
	if effort := req.bodyEffort(); effort != "" {
		return cat.resolveNearest(model, effort)
	}
	return cat.resolve(model, "")
}

// conversationKey names the session a request continues: X-Agy-Session when
// given, else a hash of the client's first user text, which stays the same for
// every request of one conversation. With neither, the request is one-off.
func conversationKey(r *http.Request, cred credential, req *clientRequest) string {
	if key := r.Header.Get(headerSession); key != "" {
		return cred.project + "\x00" + key
	}
	text := firstUserText(req.Contents)
	if text == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(text))
	return cred.project + "\x01" + hex.EncodeToString(sum[:])
}

func (s *server) handleIdentity(w http.ResponseWriter, _ *http.Request) {
	osType, arch := I.UAPlatform()
	writeJSON(w, http.StatusOK, map[string]string{
		"version":    I.LatestAntigravityVersion(),
		"changelist": I.LatestBuildCL(),
		"os":         osType,
		"arch":       arch,
		"userAgent":  I.AntigravityUA(""),
	})
}

type modelEntry struct {
	ID              string   `json:"id"`
	Name            string   `json:"name"`
	Efforts         []string `json:"efforts"`
	DefaultEffort   string   `json:"defaultEffort"`
	ContextWindow   int      `json:"contextWindow"`
	MaxOutputTokens int      `json:"maxOutputTokens"`
	Images          bool     `json:"images"`
}

func (s *server) handleModels(w http.ResponseWriter, r *http.Request) {
	cred, ok := requestCredential(w, r)
	if !ok {
		return
	}
	cat, err := s.catalogs.get(r.Context(), cred)
	if err != nil {
		relayError(w, err)
		return
	}
	models := make([]modelEntry, 0, len(cat.families))
	for _, f := range cat.families {
		top := f.Tiers[f.Efforts[len(f.Efforts)-1]]
		models = append(models, modelEntry{
			ID: f.ID, Name: f.Name, Efforts: f.Efforts, DefaultEffort: f.Default,
			ContextWindow: top.MaxTokens, MaxOutputTokens: top.MaxOutputTokens, Images: top.SupportsImages,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"models": models})
}

// handleQuota returns the two answers agy's own quota view reads, verbatim.
func (s *server) handleQuota(w http.ResponseWriter, r *http.Request) {
	cred, ok := requestCredential(w, r)
	if !ok {
		return
	}
	status, summary, err := postInternal(r.Context(), s.httpc, cred, "/v1internal:retrieveUserQuotaSummary")
	if err == nil && status != http.StatusOK {
		err = &upstreamError{status: status, body: summary}
	}
	if err != nil {
		relayError(w, err)
		return
	}
	out := map[string]json.RawMessage{"summary": summary}
	if cat, err := s.catalogs.get(r.Context(), cred); err == nil {
		out["models"] = cat.raw
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *server) handleOAuthStart(w http.ResponseWriter, _ *http.Request) {
	id, authURL, err := s.logins.start()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "INTERNAL", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"id": id, "url": authURL})
}

// handleOAuthFinish exchanges the code the user pasted from the callback page.
func (s *server) handleOAuthFinish(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ID   string `json:"id"`
		Code string `json:"code"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	code, err := pastedCode(body.Code)
	if err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_ARGUMENT", err.Error())
		return
	}
	l := s.logins.take(body.ID)
	if l == nil {
		writeError(w, http.StatusNotFound, "NOT_FOUND", "unknown or expired sign-in attempt")
		return
	}
	tokens, err := exchangeCode(r.Context(), s.httpc, code, l.verifier)
	if err != nil {
		relayError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, tokens)
}

func (s *server) handleOAuthRefresh(w http.ResponseWriter, r *http.Request) {
	var body struct {
		RefreshToken string `json:"refreshToken"`
	}
	if json.NewDecoder(r.Body).Decode(&body) != nil || body.RefreshToken == "" {
		writeError(w, http.StatusBadRequest, "INVALID_ARGUMENT", "refreshToken is required")
		return
	}
	tokens, err := refreshTokens(r.Context(), s.httpc, body.RefreshToken)
	if err != nil {
		relayError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, tokens)
}

// handleStream serves POST /v1beta/models/<model>:streamGenerateContent, the
// Gemini API route, and relays agy's v1internal stream as Gemini SSE.
func (s *server) handleStream(w http.ResponseWriter, r *http.Request) {
	model, ok := strings.CutSuffix(strings.TrimPrefix(r.URL.Path, modelsPrefix), streamSuffix)
	if !ok || model == "" {
		writeError(w, http.StatusNotFound, "NOT_FOUND", "only "+streamSuffix+" is served; agy sends no other generation call")
		return
	}
	cred, ok := requestCredential(w, r)
	if !ok {
		return
	}
	var req clientRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_ARGUMENT", "request body: "+err.Error())
		return
	}
	cat, err := s.catalogs.get(r.Context(), cred)
	if err != nil {
		relayError(w, err)
		return
	}
	target, err := pickTarget(cat, model, r.Header.Get(headerEffort), &req)
	if err != nil {
		writeError(w, http.StatusNotFound, "NOT_FOUND", err.Error())
		return
	}
	payload, err := buildEnvelope(cred.project, target, &req, s.sessions, conversationKey(r, cred, &req))
	if err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_ARGUMENT", err.Error())
		return
	}

	upstream, err := http.NewRequestWithContext(r.Context(), http.MethodPost, I.EndpointDaily+I.PathStreamGenerate, bytes.NewReader(payload))
	if err != nil {
		relayError(w, err)
		return
	}
	I.SetAntigravityHeaders(upstream, cred.token, "")
	resp, err := s.httpc.Do(upstream)
	if err != nil {
		relayError(w, err)
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		relayError(w, &upstreamError{status: resp.StatusCode, body: body})
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Agy-Wire-Model", target.ID)
	w.WriteHeader(http.StatusOK)
	flusher, _ := w.(http.Flusher)
	reader := bufio.NewReaderSize(resp.Body, 64*1024)
	for {
		line, err := reader.ReadBytes('\n')
		if len(line) > 0 {
			if _, werr := w.Write(unwrapEventLine(line)); werr != nil {
				return
			}
			if flusher != nil && len(bytes.TrimSpace(line)) == 0 {
				flusher.Flush()
			}
		}
		if err != nil {
			if flusher != nil {
				flusher.Flush()
			}
			return
		}
	}
}

// unwrapEventLine turns agy's `data: {"response": {...}, ...}` into the
// `data: {...}` a Gemini client reads. Other lines pass through.
func unwrapEventLine(line []byte) []byte {
	payload, ok := bytes.CutPrefix(line, []byte("data:"))
	if !ok {
		return line
	}
	var event struct {
		Response json.RawMessage `json:"response"`
	}
	if json.Unmarshal(payload, &event) != nil || len(event.Response) == 0 {
		return line
	}
	out := make([]byte, 0, len(event.Response)+8)
	out = append(out, "data: "...)
	out = append(out, event.Response...)
	if bytes.HasSuffix(line, []byte("\r\n")) {
		return append(out, "\r\n"...)
	}
	return append(out, '\n')
}
