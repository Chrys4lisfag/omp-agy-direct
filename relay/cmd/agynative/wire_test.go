package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strconv"
	"testing"
)

const catalogFixture = `{
  "models": {
    "gemini-4-neon-low":    {"displayName": "Gemini 4 Neon (Low)",   "model": "MODEL_PLACEHOLDER_M534", "maxTokens": 1048576, "maxOutputTokens": 262144, "thinkingLevel": 1, "supportsImages": true},
    "gemini-4-neon-high":   {"displayName": "Gemini 4 Neon (High)",  "model": "MODEL_PLACEHOLDER_M532", "maxTokens": 1048576, "maxOutputTokens": 262144, "thinkingLevel": 3, "supportsImages": true},
    "gemini-4-neon-xhigh":  {"displayName": "Gemini 4 Neon (XHigh)", "model": "MODEL_PLACEHOLDER_M535", "maxTokens": 1048576, "maxOutputTokens": 262144, "thinkingLevel": 100, "supportsImages": true},
    "claude-sonnet-5-5-low":    {"displayName": "Claude Sonnet 5.5 (Low)",    "model": "MODEL_PLACEHOLDER_M403", "maxTokens": 1000000, "maxOutputTokens": 128000, "thinkingLevel": 1},
    "claude-sonnet-5-5-medium": {"displayName": "Claude Sonnet 5.5 (Medium)", "model": "MODEL_PLACEHOLDER_M404", "maxTokens": 1000000, "maxOutputTokens": 128000, "thinkingLevel": 2},
    "gpt-oss-120b-medium":  {"displayName": "GPT-OSS 120B (Medium)", "model": "MODEL_OPENAI_GPT_OSS_120B_MEDIUM", "maxTokens": 131072, "maxOutputTokens": 32768, "thinkingBudget": 8192},
    "gemini-pro-orchestrator": {"displayName": "Orchestrator (Carbon)", "model": "MODEL_PLACEHOLDER_M667", "maxTokens": 1048576, "maxOutputTokens": 262144},
    "gemini-4-hydrogen-sonar": {"model": "MODEL_PLACEHOLDER_M1", "maxOutputTokens": 65536, "thinkingLevel": 1}
  },
  "groupedModels": {
    "gemini-4-neon": {"displayName": "Gemini 4 Neon", "supportedThinkingLevels": [{"thinkingSuffix": "low"}, {"thinkingSuffix": "medium"}, {"thinkingSuffix": "high"}, {"thinkingSuffix": "xhigh"}]},
    "claude-sonnet-5-5": {"displayName": "Claude Sonnet 5.5", "supportedThinkingLevels": [{"thinkingSuffix": "low"}, {"thinkingSuffix": "medium"}]}
  },
  "defaultAgentModelId": "gemini-4-neon-high",
  "agentModelSorts": [{"groups": [{"modelIds": ["gemini-4-neon-high", "gemini-4-neon-xhigh", "gemini-4-neon-low", "gemini-pro-orchestrator", "claude-sonnet-5-5-low", "claude-sonnet-5-5-medium", "gpt-oss-120b-medium"]}]}]
}`

func fixtureCatalog(t *testing.T) *catalog {
	t.Helper()
	c, err := parseCatalog([]byte(catalogFixture))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestCatalogOffersSingleNamesInPickerOrder(t *testing.T) {
	c := fixtureCatalog(t)
	type row struct {
		ID, Default string
		Efforts     []string
	}
	var got []row
	for _, f := range c.families {
		got = append(got, row{f.ID, f.Default, f.Efforts})
	}
	// "medium" is listed for Neon but the account has no such SKU, so it is
	// not offered. The Orchestrator and sonar entries have no captured
	// request shape and stay out.
	want := []row{
		{"gemini-4-neon", "high", []string{"low", "high", "xhigh"}},
		{"claude-sonnet-5-5", "medium", []string{"low", "medium"}},
		{"gpt-oss-120b", "medium", []string{"medium"}},
	}
	if a, b := mustJSON(got), mustJSON(want); a != b {
		t.Fatalf("families\n got: %s\nwant: %s", a, b)
	}
}

func mustJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func TestResolvePicksSKUByEffort(t *testing.T) {
	c := fixtureCatalog(t)
	cases := []struct{ model, effort, want string }{
		{"gemini-4-neon", "xhigh", "gemini-4-neon-xhigh"},
		{"gemini-4-neon", "", "gemini-4-neon-high"},
		{"models/claude-sonnet-5-5", "LOW", "claude-sonnet-5-5-low"},
		{"gpt-oss-120b", "", "gpt-oss-120b-medium"},
		{"gemini-4-neon-low", "high", "gemini-4-neon-low"},
	}
	for _, tc := range cases {
		s, err := c.resolve(tc.model, tc.effort)
		if err != nil || s.ID != tc.want {
			t.Errorf("resolve(%q, %q) = %v, %v; want %s", tc.model, tc.effort, s, err, tc.want)
		}
	}
	for _, tc := range []struct{ model, effort string }{{"gemini-4-neon", "medium"}, {"gemini-9", ""}} {
		if s, err := c.resolve(tc.model, tc.effort); err == nil {
			t.Errorf("resolve(%q, %q) = %s; want an error", tc.model, tc.effort, s.ID)
		}
	}
}

var volatile = regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}|/\d{13}/|"sessionId":"-?\d{1,19}"`)

func scrub(b []byte) string {
	return volatile.ReplaceAllStringFunc(string(b), func(m string) string {
		switch {
		case m[0] == '/':
			return "/TS/"
		case m[0] == '"':
			return `"sessionId":"SID"`
		}
		return "UUID"
	})
}

// The expected bytes follow raw captures of agy.exe 1.5.19: field order, a
// space after every comma, unescaped `<`/`&`/non-ASCII, sorted map keys, a
// tool result sent as a `model` turn, and the numeric xhigh level. The client
// system prompt moves into the first user turn and agy's identity takes its place.
// The 1.5.25 capture (2026-12-06) shows the same envelope shape; see
// envelope_125_test.go and testdata/agy-1.5.25-envelope.json.
func TestEnvelopeBytesMatchAgy(t *testing.T) {
	c := fixtureCatalog(t)
	target, _ := c.resolve("gemini-4-neon", "xhigh")
	req := &clientRequest{}
	body := `{
	  "generationConfig": {"temperature": 0.2, "maxOutputTokens": 5},
	  "toolConfig": {"functionCallingConfig": {"mode": "ANY"}},
	  "systemInstruction": {"parts": [{"text": "Be <brief> & é"}]},
	  "tools": [{"functionDeclarations": [{"description": "Read a file", "parametersJsonSchema": {"required": ["path"], "properties": {"path": {"description": "Path", "type": "string"}, "limit": {"type": "integer"}}, "type": "object"}, "name": "read_file"}]}],
	  "contents": [
	    {"parts": [{"text": "read a.txt"}], "role": "user"},
	    {"role": "model", "parts": [{"thoughtSignature": "c2ln", "functionCall": {"args": {"path": "a.txt", "limit": 10}, "name": "read_file", "id": "call_1"}}]},
	    {"role": "user", "parts": [{"functionResponse": {"response": {"output": "hi"}, "name": "read_file", "id": "call_1"}}]}
	  ]
	}`
	if err := json.Unmarshal([]byte(body), req); err != nil {
		t.Fatal(err)
	}
	ss := newSessions()
	if _, _, err := buildEnvelope("aicode-consumers", target, req, ss, "k", true); err != nil {
		t.Fatal(err)
	}
	second, _, err := buildEnvelope("aicode-consumers", target, req, ss, "k", true)
	if err != nil {
		t.Fatal(err)
	}

	want := `{"project":"aicode-consumers", "requestId":"agent/UUID/TS/UUID/4", "request":{` +
		`"contents":[{"role":"user", "parts":[{"text":"<system_instructions>\nBe <brief> & é\n</system_instructions>"}, {"text":"read a.txt"}]}, ` +
		`{"role":"model", "parts":[{"functionCall":{"id":"call_1", "name":"read_file", "args":{"limit":10, "path":"a.txt"}}, "thoughtSignature":"c2ln"}]}, ` +
		`{"role":"model", "parts":[{"functionResponse":{"id":"call_1", "name":"read_file", "response":{"output":"hi"}}}]}], ` +
		`"systemInstruction":{"role":"user", "parts":[{"text":"<identity>\nYou are Antigravity, a powerful agentic AI assistant designed by the Google Deepmind team.\nYou are working with a USER to solve their task.\nThe USER will send you requests, which you must always prioritize addressing. User requests are enclosed within <USER_REQUEST> tags.\n</identity>"}]}, ` +
		`"tools":[{"functionDeclarations":[{"name":"read_file", "description":"Read a file", "parameters":{"type":"object", "properties":{"limit":{"type":"integer"}, "path":{"type":"string", "description":"Path"}}, "required":["path"]}}]}], ` +
		`"labels":{"cascade_id":"UUID", "last_step_index":"3", "model_enum":"MODEL_PLACEHOLDER_M535", "request_id":"UUID-1", "root_cascade_id":"UUID", "trajectory_id":"UUID", "trajectory_source":"CORTEX_TRAJECTORY_SOURCE_CLI", "used_claude":"false", "used_claude_conservative":"false", "used_non_gemini_model":"false"}, ` +
		`"generationConfig":{"maxOutputTokens":262144, "thinkingConfig":{"includeThoughts":true, "thinkingLevel":100}}, ` +
		`"sessionId":"SID"}, "model":"gemini-4-neon-xhigh", "userAgent":"antigravity", "requestType":"agent"}`
	if got := scrub(second); got != want {
		t.Fatalf("envelope bytes\n got: %s\nwant: %s", got, want)
	}
}

func TestUnwrapEventLine(t *testing.T) {
	got := string(unwrapEventLine([]byte("data: {\"response\": {\"candidates\": []}, \"traceId\": \"x\"}\r\n")))
	if want := "data: {\"candidates\": []}\r\n"; got != want {
		t.Fatalf("got %q want %q", got, want)
	}
	if got := string(unwrapEventLine([]byte("\n"))); got != "\n" {
		t.Fatalf("blank line changed: %q", got)
	}
}

func decodeRequest(t *testing.T, body string) *clientRequest {
	t.Helper()
	req := &clientRequest{}
	if err := json.Unmarshal([]byte(body), req); err != nil {
		t.Fatal(err)
	}
	return req
}

// envelopeParts builds a request and returns its contents and systemInstruction
// parts as compact JSON.
func envelopeParts(t *testing.T, body string) (contents, system string) {
	t.Helper()
	target, _ := fixtureCatalog(t).resolve("gemini-4-neon", "")
	out, _, err := buildEnvelope("p", target, decodeRequest(t, body), newSessions(), "", true)
	if err != nil {
		t.Fatal(err)
	}
	var env struct {
		Request struct {
			Contents          json.RawMessage `json:"contents"`
			SystemInstruction struct {
				Parts json.RawMessage `json:"parts"`
			} `json:"systemInstruction"`
		} `json:"request"`
	}
	if err := json.Unmarshal(out, &env); err != nil {
		t.Fatal(err)
	}
	return compact(t, env.Request.Contents), compact(t, env.Request.SystemInstruction.Parts)
}

func compact(t *testing.T, raw []byte) string {
	t.Helper()
	var b bytes.Buffer
	if err := json.Compact(&b, raw); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

func quoted(s string) string {
	b, _ := appendString(nil, s)
	return string(b)
}

func TestReshapeIsIdempotent(t *testing.T) {
	contentsIn := `[{"role":"user","parts":[{"text":"<system_instructions>\nS\n</system_instructions>"},{"text":"hi"}]}]`
	systemIn := `[{"text":` + quoted(agyIdentity+"\n") + `}]`
	contents, system := envelopeParts(t, `{"systemInstruction":{"parts":`+systemIn+`},"contents":`+contentsIn+`}`)
	if contents != contentsIn {
		t.Errorf("contents changed\n got: %s\nwant: %s", contents, contentsIn)
	}
	if system != systemIn {
		t.Errorf("systemInstruction changed\n got: %s\nwant: %s", system, systemIn)
	}
}

func TestNoSystemInstructionSendsIdentity(t *testing.T) {
	contentsIn := `[{"role":"user","parts":[{"text":"hi"}]}]`
	contents, system := envelopeParts(t, `{"contents":`+contentsIn+`}`)
	if contents != contentsIn {
		t.Errorf("contents changed\n got: %s\nwant: %s", contents, contentsIn)
	}
	if want := `[{"text":` + quoted(agyIdentity) + `}]`; system != want {
		t.Errorf("systemInstruction\n got: %s\nwant: %s", system, want)
	}
}

func TestReshapeInsertsUserTurnBeforeNonUserStart(t *testing.T) {
	contents, system := envelopeParts(t, `{
	  "systemInstruction": {"parts": [{"text": "A"}, {"text": "B"}]},
	  "contents": [{"role": "model", "parts": [{"text": "earlier"}]}, {"role": "user", "parts": [{"text": "go"}]}]
	}`)
	want := `[{"role":"user","parts":[{"text":"<system_instructions>\nA\n\nB\n</system_instructions>"}]},` +
		`{"role":"model","parts":[{"text":"earlier"}]},{"role":"user","parts":[{"text":"go"}]}]`
	if contents != want {
		t.Errorf("contents\n got: %s\nwant: %s", contents, want)
	}
	if want := `[{"text":` + quoted(agyIdentity) + `}]`; system != want {
		t.Errorf("systemInstruction\n got: %s\nwant: %s", system, want)
	}
}

func TestUnsignedModelFunctionCallGetsSentinel(t *testing.T) {
	contents, _ := envelopeParts(t, `{"contents": [
	  {"role": "user", "parts": [{"text": "go"}]},
	  {"role": "model", "parts": [
	    {"thoughtSignature": "c2ln", "functionCall": {"name": "a", "args": {}}},
	    {"functionCall": {"name": "b", "args": {}}},
	    {"text": "note"}
	  ]},
	  {"role": "user", "parts": [{"functionResponse": {"name": "a", "response": {}}}, {"functionResponse": {"name": "b", "response": {}}}]}
	]}`)
	want := `[{"role":"user","parts":[{"text":"go"}]},` +
		`{"role":"model","parts":[{"functionCall":{"name":"a","args":{}},"thoughtSignature":"c2ln"},` +
		`{"functionCall":{"name":"b","args":{}},"thoughtSignature":"skip_thought_signature_validator"},{"text":"note"}]},` +
		`{"role":"model","parts":[{"functionResponse":{"name":"a","response":{}}},{"functionResponse":{"name":"b","response":{}}}]}]`
	if contents != want {
		t.Errorf("contents\n got: %s\nwant: %s", contents, want)
	}
}

func TestEffortFromHeaderOrBody(t *testing.T) {
	c := fixtureCatalog(t)
	level := func(v string) string {
		return `{"contents":[],"generationConfig":{"temperature":1,"thinkingConfig":{"thinkingLevel":` + v + `}}}`
	}
	cases := []struct{ model, header, body, want string }{
		{"gemini-4-neon", "", level(`"LOW"`), "gemini-4-neon-low"},
		{"gemini-4-neon", "", level(`"minimal"`), "gemini-4-neon-low"},
		{"gemini-4-neon", "", level(`100`), "gemini-4-neon-xhigh"},
		{"gemini-4-neon", "", level(`"xhigh"`), "gemini-4-neon-xhigh"},
		{"gemini-4-neon", "", level(`"MEDIUM"`), "gemini-4-neon-low"},           // clamped down
		{"claude-sonnet-5-5", "", level(`"xhigh"`), "claude-sonnet-5-5-medium"}, // clamped down
		{"gpt-oss-120b", "", level(`"low"`), "gpt-oss-120b-medium"},             // clamped up
		{"gemini-4-neon", "", level(`"THINKING_LEVEL_UNSPECIFIED"`), "gemini-4-neon-high"},
		{"gemini-4-neon", "", `{"contents":[]}`, "gemini-4-neon-high"},
		{"gemini-4-neon", "low", level(`"xhigh"`), "gemini-4-neon-low"}, // header wins
	}
	for _, tc := range cases {
		s, err := pickTarget(c, tc.model, tc.header, decodeRequest(t, tc.body))
		if err != nil || s.ID != tc.want {
			t.Errorf("pickTarget(%q, %q, %s) = %v, %v; want %s", tc.model, tc.header, tc.body, s, err, tc.want)
		}
	}
	// A header effort the family lacks is still refused, body or not.
	if s, err := pickTarget(c, "gemini-4-neon", "medium", decodeRequest(t, level(`"low"`))); err == nil {
		t.Errorf("header medium on gemini-4-neon = %s; want an error", s.ID)
	}
}

func TestRequestCredentialForms(t *testing.T) {
	cases := []struct {
		name    string
		headers map[string]string
		want    credential
		ok      bool
	}{
		{"bearer", map[string]string{"Authorization": "Bearer tok", "X-Agy-Project": "proj"}, credential{"tok", "proj"}, true},
		{"raw api key", map[string]string{"x-goog-api-key": "tok"}, credential{"tok", consumerProject}, true},
		{"raw api key with project header", map[string]string{"x-goog-api-key": "tok", "X-Agy-Project": "proj"}, credential{"tok", "proj"}, true},
		{"json api key", map[string]string{"x-goog-api-key": `{"token":"tok","projectId":"proj"}`}, credential{"tok", "proj"}, true},
		{"json api key without project", map[string]string{"x-goog-api-key": `{"token":"tok"}`}, credential{"tok", consumerProject}, true},
		{"bearer before api key", map[string]string{"Authorization": "Bearer tok", "x-goog-api-key": "other"}, credential{"tok", consumerProject}, true},
		{"bad json api key", map[string]string{"x-goog-api-key": `{"token":`}, credential{}, false},
		{"none", map[string]string{}, credential{}, false},
	}
	for _, tc := range cases {
		r := httptest.NewRequest(http.MethodPost, "/agy/models", nil)
		for k, v := range tc.headers {
			r.Header.Set(k, v)
		}
		w := httptest.NewRecorder()
		got, ok := requestCredential(w, r)
		if ok != tc.ok || got != tc.want {
			t.Errorf("%s: got %+v, %v; want %+v, %v", tc.name, got, ok, tc.want, tc.ok)
		}
		if !ok && w.Code != http.StatusUnauthorized {
			t.Errorf("%s: status %d; want 401", tc.name, w.Code)
		}
	}
}

func TestDerivedSessionKeyFollowsConversation(t *testing.T) {
	account := "p\x00a@example.com"
	r := httptest.NewRequest(http.MethodPost, "/", nil)
	system := `"systemInstruction":{"parts":[{"text":"S"}]}`
	first := decodeRequest(t, `{`+system+`,"contents":[{"role":"user","parts":[{"text":"hello"}]}]}`)
	later := decodeRequest(t, `{`+system+`,"contents":[{"role":"user","parts":[{"text":"hello"}]},`+
		`{"role":"model","parts":[{"text":"hi"}]},{"role":"user","parts":[{"text":"more"}]}]}`)
	other := decodeRequest(t, `{`+system+`,"contents":[{"role":"user","parts":[{"text":"bye"}]}]}`)

	k1, k2 := conversationKey(r, account, first), conversationKey(r, account, later)
	if k1 == "" || k1 != k2 {
		t.Fatalf("keys of one conversation differ: %q vs %q", k1, k2)
	}
	if k3 := conversationKey(r, account, other); k3 == k1 {
		t.Fatalf("different first texts share key %q", k3)
	}
	if k := conversationKey(r, "p\x00b@example.com", first); k == k1 {
		t.Fatalf("different accounts share key %q", k)
	}
	withHeader := httptest.NewRequest(http.MethodPost, "/", nil)
	withHeader.Header.Set(headerSession, "s1")
	if k := conversationKey(withHeader, account, first); k != account+"\x00s1" {
		t.Fatalf("header key = %q", k)
	}

	target, _ := fixtureCatalog(t).resolve("gemini-4-neon", "")
	ss := newSessions()
	trajectory := func(req *clientRequest) string {
		out, _, err := buildEnvelope("p", target, req, ss, conversationKey(r, account, req), true)
		if err != nil {
			t.Fatal(err)
		}
		var env struct {
			Request struct {
				Labels struct {
					TrajectoryID string `json:"trajectory_id"`
				} `json:"labels"`
			} `json:"request"`
		}
		if err := json.Unmarshal(out, &env); err != nil {
			t.Fatal(err)
		}
		return env.Request.Labels.TrajectoryID
	}
	if a, b := trajectory(first), trajectory(later); a == "" || a != b {
		t.Fatalf("trajectory ids differ across one conversation: %q vs %q", a, b)
	}
	if a, b := trajectory(first), trajectory(other); a == b {
		t.Fatalf("different conversations share trajectory %q", a)
	}
}

func TestSessionIDIsSignedNonZeroInt64(t *testing.T) {
	var negative, positive bool
	for range 200 {
		id := newSessionID()
		n, err := strconv.ParseInt(id, 10, 64)
		if err != nil || n == 0 || strconv.FormatInt(n, 10) != id {
			t.Fatalf("sessionId %q is not a canonical non-zero int64", id)
		}
		negative = negative || n < 0
		positive = positive || n > 0
	}
	if !negative || !positive {
		t.Fatalf("200 sessionIds never covered both signs (negative %v, positive %v)", negative, positive)
	}
}

// agy labels every request of a conversation's second and later prompts with
// last_execution_id, the previous prompt's execution; tool-result requests
// keep the label of the prompt they belong to.
func TestLastExecutionIDFollowsUserPrompts(t *testing.T) {
	target, _ := fixtureCatalog(t).resolve("gemini-4-neon", "")
	ss := newSessions()
	labels := func(contents string) map[string]string {
		out, _, err := buildEnvelope("p", target, decodeRequest(t, `{"contents":`+contents+`}`), ss, "k", true)
		if err != nil {
			t.Fatal(err)
		}
		var env struct {
			Request struct {
				Labels map[string]string `json:"labels"`
			} `json:"request"`
		}
		if err := json.Unmarshal(out, &env); err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(out, []byte(`"last_execution_id"`)) &&
			!bytes.Contains(out, []byte(`"cascade_id":"`+env.Request.Labels["cascade_id"]+`", "last_execution_id":`)) {
			t.Fatalf("last_execution_id not right after cascade_id: %s", out)
		}
		return env.Request.Labels
	}
	user := `{"role":"user","parts":[{"text":"q1"}]}`
	call := `{"role":"model","parts":[{"functionCall":{"name":"f","args":{}}}]}`
	result := `{"role":"user","parts":[{"functionResponse":{"name":"f","response":{}}}]}`
	answer := `{"role":"model","parts":[{"text":"a1"}]}`
	second := `{"role":"user","parts":[{"text":"q2"}]}`

	if l := labels("[" + user + "]"); l["last_execution_id"] != "" {
		t.Fatalf("first prompt carries last_execution_id %q", l["last_execution_id"])
	}
	if l := labels("[" + user + "," + call + "," + result + "]"); l["last_execution_id"] != "" {
		t.Fatalf("tool result of the first prompt carries last_execution_id %q", l["last_execution_id"])
	}
	l2 := labels("[" + user + "," + call + "," + result + "," + answer + "," + second + "]")
	if l2["last_execution_id"] == "" {
		t.Fatal("second prompt lacks last_execution_id")
	}
	l3 := labels("[" + user + "," + call + "," + result + "," + answer + "," + second + "," + call + "," + result + "]")
	if l3["last_execution_id"] != l2["last_execution_id"] {
		t.Fatalf("tool result of the second prompt: last_execution_id %q, want %q", l3["last_execution_id"], l2["last_execution_id"])
	}
	third := "[" + user + "," + answer + "," + second + "," + answer + "," + `{"role":"user","parts":[{"text":"q3"}]}` + "]"
	if l4 := labels(third); l4["last_execution_id"] == "" || l4["last_execution_id"] == l2["last_execution_id"] {
		t.Fatalf("third prompt last_execution_id %q (second had %q)", l4["last_execution_id"], l2["last_execution_id"])
	}
}
