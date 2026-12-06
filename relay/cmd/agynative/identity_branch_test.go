package main

import (
	"encoding/json"
	"testing"
)

func TestIdentityFollowsExperiment(t *testing.T) {
	body := `{"contents": [{"role": "user", "parts": [{"text": "hi"}]}]}`
	s := &sku{ID: "gemini-4-neon-high", ModelEnum: "MODEL_PLACEHOLDER_M532", MaxOutputTokens: 262144, ThinkingLevel: 3}
	for _, tc := range []struct {
		generic bool
		want    string
	}{
		{true, agyIdentity},
		{false, agyCodingIdentity},
	} {
		var req clientRequest
		if err := json.Unmarshal([]byte(body), &req); err != nil {
			t.Fatal(err)
		}
		out, _, err := buildEnvelope("p", s, &req, newSessions(), "k", tc.generic)
		if err != nil {
			t.Fatal(err)
		}
		var env struct {
			Request struct {
				SystemInstruction struct {
					Parts []struct {
						Text string `json:"text"`
					} `json:"parts"`
				} `json:"systemInstruction"`
			} `json:"request"`
		}
		if err := json.Unmarshal(out, &env); err != nil {
			t.Fatal(err)
		}
		if got := env.Request.SystemInstruction.Parts[0].Text; got != tc.want {
			t.Errorf("generic=%v prompt\n got %q\nwant %q", tc.generic, got, tc.want)
		}
	}
}

func TestGenericPromptFlag(t *testing.T) {
	for _, tc := range []struct {
		name string
		body string
		want bool
	}{
		{"on", `{"flags":[{"name":"other","boolValue":false},{"name":"generic-system-prompt","boolValue":true}]}`, true},
		{"off", `{"flags":[{"name":"generic-system-prompt","boolValue":false}]}`, false},
		{"absent", `{"flags":[{"name":"other","boolValue":true}]}`, false},
		{"unparseable", `not json`, false},
	} {
		if got := genericPromptFlag([]byte(tc.body)); got != tc.want {
			t.Errorf("%s: got %v, want %v", tc.name, got, tc.want)
		}
	}
}
