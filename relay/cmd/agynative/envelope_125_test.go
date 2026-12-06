package main

import (
	"encoding/json"
	"os"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// envelopeFixture is the skeleton of the first streamGenerateContent request
// captured from agy.exe 1.5.25 (windows_amd64, 2026-12-06). Content and tools
// vary per client, so only the envelope itself is pinned.
type envelopeFixture struct {
	TopLevelOrder    []string        `json:"topLevelOrder"`
	RequestOrder     []string        `json:"requestOrder"`
	Labels           []string        `json:"labels"`
	GenerationConfig json.RawMessage `json:"generationConfig"`
	RequestType      string          `json:"requestType"`
	UserAgent        string          `json:"userAgent"`
	SystemRole       string          `json:"systemRole"`
}

func readFixture(t *testing.T) envelopeFixture {
	t.Helper()
	raw, err := os.ReadFile("testdata/agy-1.5.25-envelope.json")
	if err != nil {
		t.Fatal(err)
	}
	var f envelopeFixture
	if err := json.Unmarshal(raw, &f); err != nil {
		t.Fatal(err)
	}
	return f
}

func keyOrder(t *testing.T, raw []byte) []string {
	t.Helper()
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		t.Fatalf("not an object: %v %v", tok, err)
	}
	var order []string
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			t.Fatal(err)
		}
		order = append(order, tok.(string))
		var skip json.RawMessage
		if err := dec.Decode(&skip); err != nil {
			t.Fatal(err)
		}
	}
	return order
}

func TestEnvelopeMatchesAgy125Capture(t *testing.T) {
	fixture := readFixture(t)
	// toolConfig and safetySettings are in the client body but agy 1.5.25 sends
	// neither, and the envelope must not forward them.
	body := `{
	  "contents": [{"role": "user", "parts": [{"text": "<USER_REQUEST>\nhi\n</USER_REQUEST>"}]}],
	  "tools": [{"functionDeclarations": [{"name": "read_file", "description": "d", "parametersJsonSchema": {"type": "object"}}]}],
	  "toolConfig": {"functionCallingConfig": {"mode": "ANY"}},
	  "safetySettings": [{"category": "HARM_CATEGORY_HARASSMENT", "threshold": "BLOCK_NONE"}]
	}`
	var req clientRequest
	if err := json.Unmarshal([]byte(body), &req); err != nil {
		t.Fatal(err)
	}
	s := &sku{ID: "gemini-4-neon-high", ModelEnum: "MODEL_PLACEHOLDER_M532", MaxOutputTokens: 262144, ThinkingLevel: 3}
	out, _, err := buildEnvelope("aicode-consumers", s, &req, newSessions(), "k", false)
	if err != nil {
		t.Fatal(err)
	}
	if got := keyOrder(t, out); !reflect.DeepEqual(got, fixture.TopLevelOrder) {
		t.Errorf("top-level order\n got %v\nwant %v", got, fixture.TopLevelOrder)
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal(out, &top); err != nil {
		t.Fatal(err)
	}
	if got := keyOrder(t, top["request"]); !reflect.DeepEqual(got, fixture.RequestOrder) {
		t.Errorf("request order\n got %v\nwant %v", got, fixture.RequestOrder)
	}
	var request map[string]json.RawMessage
	if err := json.Unmarshal(top["request"], &request); err != nil {
		t.Fatal(err)
	}
	var tools []map[string]any
	if err := json.Unmarshal(request["tools"], &tools); err != nil {
		t.Fatalf("tools: %v", err)
	}
	decl, _ := tools[0]["functionDeclarations"].([]any)[0].(map[string]any)
	if _, ok := decl["parametersJsonSchema"]; ok {
		t.Error("tools still carry parametersJsonSchema; agy sends parameters")
	}
	if _, ok := decl["parameters"]; !ok {
		t.Error("tools lost the parameters schema")
	}
	for _, forbidden := range []string{"toolConfig", "safetySettings"} {
		if _, ok := request[forbidden]; ok {
			t.Errorf("envelope forwards %s, agy 1.5.25 sends none", forbidden)
		}
	}
	if got := keyOrder(t, request["labels"]); !reflect.DeepEqual(got, fixture.Labels) {
		t.Errorf("label order\n got %v\nwant %v", got, fixture.Labels)
	}
	var labels map[string]any
	if err := json.Unmarshal(request["labels"], &labels); err != nil {
		t.Fatal(err)
	}
	if _, ok := labels["parent_cascade_id"]; ok {
		t.Error("parent_cascade_id is not a generation label in agy 1.5.25")
	}
	if _, ok := labels["last_execution_id"]; ok {
		t.Error("last_execution_id is absent from the first prompt of a conversation")
	}
	for name, value := range labels {
		if _, ok := value.(string); !ok {
			t.Errorf("label %s is %T, agy sends strings", name, value)
		}
	}
	var genConfig, wantGenConfig any
	if err := json.Unmarshal(request["generationConfig"], &genConfig); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(fixture.GenerationConfig, &wantGenConfig); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(genConfig, wantGenConfig) {
		t.Errorf("generationConfig\n got %s\nwant %s", request["generationConfig"], fixture.GenerationConfig)
	}
	var sys struct {
		Role  string `json:"role"`
		Parts []struct {
			Text string `json:"text"`
		} `json:"parts"`
	}
	if err := json.Unmarshal(request["systemInstruction"], &sys); err != nil {
		t.Fatal(err)
	}
	if sys.Role != fixture.SystemRole {
		t.Errorf("systemInstruction role %q, want %q", sys.Role, fixture.SystemRole)
	}
	if len(sys.Parts) != 1 || sys.Parts[0].Text != agyCodingIdentity {
		t.Error("systemInstruction is not the captured coding branch")
	}
	var meta struct {
		RequestType string `json:"requestType"`
		UserAgent   string `json:"userAgent"`
	}
	if err := json.Unmarshal(out, &meta); err != nil {
		t.Fatal(err)
	}
	if meta.RequestType != fixture.RequestType {
		t.Errorf("requestType %q, want %q", meta.RequestType, fixture.RequestType)
	}
	if meta.UserAgent != fixture.UserAgent {
		t.Errorf("userAgent %q, want %q", meta.UserAgent, fixture.UserAgent)
	}
	var ids struct {
		RequestID string `json:"requestId"`
	}
	if err := json.Unmarshal(out, &ids); err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`^agent/[0-9a-f-]{36}/\d+/[0-9a-f-]{36}/1$`).MatchString(ids.RequestID) {
		t.Errorf("requestId %q does not follow agent/<cascade>/<ms>/<trajectory>/<step>", ids.RequestID)
	}
	var session string
	if err := json.Unmarshal(request["sessionId"], &session); err != nil {
		t.Fatalf("sessionId is not a string: %v", err)
	}
	if _, err := strconv.ParseInt(session, 10, 64); err != nil {
		t.Errorf("sessionId %q is not a signed int64: %v", session, err)
	}
}
