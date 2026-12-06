package main

import (
	"crypto/rand"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
)

// clientRequest is the Gemini generateContent body a client sends. Its
// generationConfig, toolConfig and safetySettings are not forwarded: agy 1.5.25
// sends a fixed generationConfig per SKU and neither of the other two (live
// capture 2026-12-06). Only the thinking level is read, to pick the SKU.
type clientRequest struct {
	Contents          json.RawMessage `json:"contents"`
	SystemInstruction *struct {
		Parts json.RawMessage `json:"parts"`
	} `json:"systemInstruction"`
	Tools            json.RawMessage `json:"tools"`
	GenerationConfig *struct {
		ThinkingConfig *struct {
			ThinkingLevel json.RawMessage `json:"thinkingLevel"`
		} `json:"thinkingConfig"`
	} `json:"generationConfig"`
}

// bodyEffort maps generationConfig.thinkingConfig.thinkingLevel to an effort:
// the effort names in any case, `minimal` as low and the number 100 (agy's
// xhigh level) as xhigh. Anything else yields "".
func (req *clientRequest) bodyEffort() string {
	if req.GenerationConfig == nil || req.GenerationConfig.ThinkingConfig == nil {
		return ""
	}
	raw := req.GenerationConfig.ThinkingConfig.ThinkingLevel
	var level string
	if json.Unmarshal(raw, &level) == nil {
		switch level = strings.ToLower(strings.TrimSpace(level)); level {
		case "minimal":
			return "low"
		case "low", "medium", "high", "xhigh":
			return level
		}
		return ""
	}
	var number float64
	if json.Unmarshal(raw, &number) == nil && number == 100 {
		return "xhigh"
	}
	return ""
}

// firstUserText is the text of the client's first user turn, its parts joined
// by a blank line.
func firstUserText(raw json.RawMessage) string {
	var turns []struct {
		Role  string `json:"role"`
		Parts []struct {
			Text string `json:"text"`
		} `json:"parts"`
	}
	if json.Unmarshal(raw, &turns) != nil {
		return ""
	}
	for _, turn := range turns {
		if turn.Role == "user" {
			texts := make([]string, 0, len(turn.Parts))
			for _, p := range turn.Parts {
				if p.Text != "" {
					texts = append(texts, p.Text)
				}
			}
			return strings.Join(texts, "\n\n")
		}
	}
	return ""
}

// agyIdentity is the system instruction agy 1.5.25 sends when the
// generic-system-prompt experiment is on; agyCodingIdentity is the other
// branch. The relay reads the flag from the account's listExperiments answer.
// Upstream rejects arbitrary client system prompts, so a client's own prompt
// moves into the first user turn. See docs/agy-1.5.25-static-notes.md.
const agyIdentity = `<identity>
You are Antigravity, a powerful agentic AI assistant designed by the Google Deepmind team.
You are working with a USER to solve their task.
The USER will send you requests, which you must always prioritize addressing. User requests are enclosed within <USER_REQUEST> tags.
</identity>`

// agyCodingIdentity is the other branch of the same experiment: the prompt agy
// sends when generic-system-prompt is off, and the fallback it uses when the
// experiment list cannot be loaded. Only the <identity> block is sent; the CLI
// appends environment-specific <artifacts> and <user_information> sections that
// do not apply to another client.
const agyCodingIdentity = `<identity>
You are Antigravity, a powerful agentic AI coding assistant designed by the Google Deepmind team working on Advanced Agentic Coding.
You are pair programming with a USER to solve their coding task. The task may require creating a new codebase, modifying or debugging an existing codebase, or simply answering a question.
The USER will send you requests, which you must always prioritize addressing. User requests are enclosed within <USER_REQUEST> tags.
</identity>`

// agyIdentityFor returns the system prompt branch agy would send for the
// account's generic-system-prompt flag; false is agy's fallback.
func agyIdentityFor(generic bool) string {
	if generic {
		return agyIdentity
	}
	return agyCodingIdentity
}

// skipSignature is the thoughtSignature Gemini accepts on a function call that
// carries none, such as one made by another model.
const skipSignature = "skip_thought_signature_validator"

// reshapeSystem returns the systemInstruction parts to send. A client prompt
// other than agyIdentity is moved to the front of the first user turn as one
// `<system_instructions>` part (a new leading user turn when the conversation
// starts otherwise) and agyIdentity is sent in its place. A request already in
// that shape is left unchanged.
func reshapeSystem(req *clientRequest, contents *shaped, identityText string) (any, error) {
	identity := []any{ordered{{"text", identityText}}}
	if req.SystemInstruction == nil || len(req.SystemInstruction.Parts) == 0 || string(req.SystemInstruction.Parts) == "null" {
		return identity, nil
	}
	var parts []struct {
		Text string `json:"text"`
	}
	if err := json.Unmarshal(req.SystemInstruction.Parts, &parts); err != nil {
		return nil, fmt.Errorf("systemInstruction: %w", err)
	}
	texts := make([]string, 0, len(parts))
	for _, p := range parts {
		if p.Text != "" {
			texts = append(texts, p.Text)
		}
	}
	text := strings.Join(texts, "\n\n")
	switch strings.TrimSpace(text) {
	case identityText:
		return decodeShaped(req.SystemInstruction.Parts, partsShape)
	case "":
		return identity, nil
	}
	instructions := map[string]any{"text": "<system_instructions>\n" + text + "\n</system_instructions>"}
	turns, _ := contents.value.([]any)
	if first, _ := turns[0].(map[string]any); first != nil && first["role"] == "user" {
		firstParts, _ := first["parts"].([]any)
		first["parts"] = append([]any{instructions}, firstParts...)
	} else {
		contents.value = append([]any{map[string]any{"role": "user", "parts": []any{instructions}}}, turns...)
	}
	return identity, nil
}

// wireThinkingLevel is the value agy sends for a SKU's numbered level; the
// xhigh SKUs take the number itself.
func wireThinkingLevel(level int) any {
	switch level {
	case 1:
		return "LOW"
	case 2:
		return "MEDIUM"
	case 3:
		return "HIGH"
	default:
		return level
	}
}

// skuGenerationConfig is the whole generationConfig agy sends for a SKU.
func skuGenerationConfig(s *sku) ordered {
	thinking := ordered{{"includeThoughts", true}}
	if s.ThinkingLevel != 0 {
		thinking = append(thinking, field{"thinkingLevel", wireThinkingLevel(s.ThinkingLevel)})
	} else if s.ThinkingBudget != nil {
		thinking = append(thinking, field{"thinkingBudget", *s.ThinkingBudget})
	}
	return ordered{{"maxOutputTokens", s.MaxOutputTokens}, {"thinkingConfig", thinking}}
}

// normalizeTools renames `parametersJsonSchema` to `parameters`, the only
// schema key agy sends, and drops an empty tool list.
func normalizeTools(raw json.RawMessage) (any, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	tools, err := decodeShaped(raw, toolsShape)
	if err != nil {
		return nil, fmt.Errorf("tools: %w", err)
	}
	list, ok := tools.value.([]any)
	if !ok {
		return nil, fmt.Errorf("tools: expected an array")
	}
	if len(list) == 0 {
		return nil, nil
	}
	for _, tool := range list {
		entry, _ := tool.(map[string]any)
		decls, _ := entry["functionDeclarations"].([]any)
		for _, decl := range decls {
			d, _ := decl.(map[string]any)
			if schema, has := d["parametersJsonSchema"]; has {
				if _, both := d["parameters"]; !both {
					d["parameters"] = schema
				}
				delete(d, "parametersJsonSchema")
			}
		}
	}
	return tools, nil
}

// normalizeContents applies agy's conversation shape and returns the number of
// trajectory steps, counted the way agy numbers them: one per user turn, model
// turn and tool result.
//
// agy sends a tool result as a `model` turn; Gemini clients send it as `user`.
// A model function call without a thoughtSignature gets skipSignature.
func normalizeContents(raw json.RawMessage) (shaped, int, error) {
	contents, err := decodeShaped(raw, contentsShape)
	if err != nil {
		return shaped{}, 0, fmt.Errorf("contents: %w", err)
	}
	turns, ok := contents.value.([]any)
	if !ok || len(turns) == 0 {
		return shaped{}, 0, fmt.Errorf("contents: expected a non-empty array")
	}
	steps := 0
	for _, turn := range turns {
		content, _ := turn.(map[string]any)
		parts, _ := content["parts"].([]any)
		fromModel := content["role"] == "model"
		results := 0
		for _, part := range parts {
			p, _ := part.(map[string]any)
			if p["functionResponse"] != nil {
				results++
			}
			if fromModel && p["functionCall"] != nil {
				if sig, _ := p["thoughtSignature"].(string); sig == "" {
					p["thoughtSignature"] = skipSignature
				}
			}
		}
		if results > 0 && results == len(parts) {
			content["role"] = "model"
		}
		steps += max(results, 1)
	}
	return contents, steps, nil
}

// session is the per-conversation identity agy keeps for one agent run.
type session struct {
	agentID      string
	trajectoryID string
	sessionID    string
	// executionID names the user prompt being answered; lastExecutionID the
	// one answered before it, which agy sends as label last_execution_id from
	// the second prompt of a conversation on.
	executionID     string
	lastExecutionID string
	step            int
	requests        int
	lastUsed        time.Time
	acl             *aclGate
}

// aclGate sends a trajectory's writeTrajectoryAcls once; the trajectory's
// other requests wait until it has answered.
type aclGate struct{ once sync.Once }

type sessions struct {
	mu    sync.Mutex
	items map[string]*session
}

const sessionIdleLimit = 12 * time.Hour

func newSessions() *sessions { return &sessions{items: map[string]*session{}} }

// advance returns the IDs for the next request of the conversation named by
// key. The step never moves backwards, so a compacted or resent context still
// advances it. newPrompt marks a request answering a new user turn rather than
// a tool result. An empty key gets a one-off session.
func (ss *sessions) advance(key string, contextSteps int, newPrompt bool) (s session, requestIndex int) {
	ss.mu.Lock()
	defer ss.mu.Unlock()
	now := time.Now()
	for k, v := range ss.items {
		if now.Sub(v.lastUsed) > sessionIdleLimit {
			delete(ss.items, k)
		}
	}
	cur := ss.items[key]
	if cur == nil {
		cur = &session{
			agentID: uuid.NewString(), trajectoryID: uuid.NewString(), sessionID: newSessionID(),
			executionID: uuid.NewString(), acl: &aclGate{},
		}
		if key != "" {
			ss.items[key] = cur
		}
	} else if newPrompt {
		cur.lastExecutionID, cur.executionID = cur.executionID, uuid.NewString()
	}
	cur.step = max(contextSteps, cur.step+1)
	requestIndex = cur.requests
	cur.requests++
	cur.lastUsed = now
	return *cur, requestIndex
}

// newSessionID returns a random non-zero signed 64-bit decimal, the shape of
// agy's sessionId: captures hold negative (20 characters) and positive values.
func newSessionID() string {
	var b [8]byte
	for {
		_, _ = rand.Read(b[:])
		if n := int64(binary.LittleEndian.Uint64(b[:])); n != 0 {
			return strconv.FormatInt(n, 10)
		}
	}
}

// buildEnvelope wraps a client Gemini request in agy's agent envelope and
// returns it with the session it advanced. Field order follows the capture:
// project, requestId, request, model, userAgent, requestType; and inside
// request: contents, systemInstruction, tools, labels, generationConfig,
// sessionId.
func buildEnvelope(project string, s *sku, req *clientRequest, ss *sessions, sessionKey string, genericPrompt bool) ([]byte, session, error) {
	contents, steps, err := normalizeContents(req.Contents)
	if err != nil {
		return nil, session{}, err
	}
	turns, _ := contents.value.([]any)
	last, _ := turns[len(turns)-1].(map[string]any)
	newPrompt := last["role"] == "user"
	system, err := reshapeSystem(req, &contents, agyIdentityFor(genericPrompt))
	if err != nil {
		return nil, session{}, err
	}
	tools, err := normalizeTools(req.Tools)
	if err != nil {
		return nil, session{}, err
	}
	sess, requestIndex := ss.advance(sessionKey, steps, newPrompt)

	isClaude := strconv.FormatBool(strings.HasPrefix(s.ID, "claude"))
	labels := ordered{{"cascade_id", sess.agentID}}
	if sess.lastExecutionID != "" {
		labels = append(labels, field{"last_execution_id", sess.lastExecutionID})
	}
	labels = append(labels,
		field{"last_step_index", strconv.Itoa(sess.step - 1)},
		field{"model_enum", s.ModelEnum},
		field{"request_id", sess.trajectoryID + "-" + strconv.Itoa(requestIndex)},
		field{"root_cascade_id", sess.agentID},
		field{"trajectory_id", sess.trajectoryID},
		field{"trajectory_source", "CORTEX_TRAJECTORY_SOURCE_CLI"},
		field{"used_claude", isClaude},
		field{"used_claude_conservative", isClaude},
		field{"used_non_gemini_model", strconv.FormatBool(!strings.HasPrefix(s.ID, "gemini"))},
	)

	request := ordered{
		{"contents", contents},
		{"systemInstruction", ordered{{"role", "user"}, {"parts", system}}},
	}
	if tools != nil {
		request = append(request, field{"tools", tools})
	}
	request = append(request,
		field{"labels", labels},
		field{"generationConfig", skuGenerationConfig(s)},
		field{"sessionId", sess.sessionID},
	)

	payload, err := encodeCanonical(ordered{
		{"project", project},
		{"requestId", fmt.Sprintf("agent/%s/%d/%s/%d", sess.agentID, time.Now().UnixMilli(), sess.trajectoryID, sess.step)},
		{"request", request},
		{"model", s.ID},
		{"userAgent", "antigravity"},
		{"requestType", "agent"},
	})
	return payload, sess, err
}
