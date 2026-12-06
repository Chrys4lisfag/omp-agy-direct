package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	I "github.com/Chrys4lisfag/omp-agy-direct/relay/internal"
)

// sku is one upstream wire model from fetchAvailableModels. Only suffixed
// per-effort IDs exist upstream ("gemini-4-neon-high"); the bare family name
// answers 404.
type sku struct {
	ID              string
	DisplayName     string
	ModelEnum       string
	MaxTokens       int
	MaxOutputTokens int
	ThinkingLevel   int  // 1 low, 2 medium, 3 high, 100 xhigh; 0 when the SKU takes a budget
	ThinkingBudget  *int // sent when no level is advertised
	SupportsImages  bool
}

// family is the single-name model exposed to clients; an effort picks a SKU.
type family struct {
	ID      string
	Name    string
	Efforts []string
	Default string
	Tiers   map[string]*sku
}

type catalog struct {
	skus      map[string]*sku
	families  []*family
	byFamily  map[string]*family
	raw       json.RawMessage
	fetchedAt time.Time
}

// parseCatalog reads fetchAvailableModels. The single-name roster is the
// answer's own `groupedModels`: each family lists the thinking suffixes whose
// SKU is `<family>-<suffix>`. Families are ordered as agy's model picker
// orders them (`agentModelSorts`), and a family's default effort is the one
// agy itself defaults to (`defaultAgentModelId`) when it names that family.
//
// Models outside `groupedModels` (the Orchestrator entries, image and helper
// models) are not offered: no agy request for them has been captured, so their
// generationConfig is unknown.
func parseCatalog(raw []byte) (*catalog, error) {
	var payload struct {
		Models map[string]struct {
			DisplayName     string `json:"displayName"`
			Model           string `json:"model"`
			MaxTokens       int    `json:"maxTokens"`
			MaxOutputTokens int    `json:"maxOutputTokens"`
			ThinkingLevel   int    `json:"thinkingLevel"`
			ThinkingBudget  *int   `json:"thinkingBudget"`
			SupportsImages  bool   `json:"supportsImages"`
		} `json:"models"`
		GroupedModels map[string]struct {
			DisplayName string `json:"displayName"`
			Levels      []struct {
				Suffix string `json:"thinkingSuffix"`
			} `json:"supportedThinkingLevels"`
		} `json:"groupedModels"`
		DefaultAgentModelID string `json:"defaultAgentModelId"`
		AgentModelSorts     []struct {
			Groups []struct {
				ModelIDs []string `json:"modelIds"`
			} `json:"groups"`
		} `json:"agentModelSorts"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, fmt.Errorf("decode fetchAvailableModels: %w", err)
	}
	c := &catalog{
		skus:      make(map[string]*sku, len(payload.Models)),
		byFamily:  map[string]*family{},
		raw:       raw,
		fetchedAt: time.Now(),
	}
	for id, m := range payload.Models {
		c.skus[id] = &sku{
			ID: id, DisplayName: m.DisplayName, ModelEnum: m.Model,
			MaxTokens: m.MaxTokens, MaxOutputTokens: m.MaxOutputTokens,
			ThinkingLevel: m.ThinkingLevel, ThinkingBudget: m.ThinkingBudget,
			SupportsImages: m.SupportsImages,
		}
	}

	rank := map[string]int{}
	for _, sorting := range payload.AgentModelSorts {
		for _, group := range sorting.Groups {
			for _, id := range group.ModelIDs {
				if _, seen := rank[id]; !seen {
					rank[id] = len(rank)
				}
			}
		}
	}
	familyRank := map[string]int{}
	for id, grouped := range payload.GroupedModels {
		f := &family{ID: id, Name: grouped.DisplayName, Tiers: map[string]*sku{}}
		best := len(rank)
		for _, level := range grouped.Levels {
			s := c.skus[id+"-"+level.Suffix]
			if s == nil || s.ModelEnum == "" || s.MaxOutputTokens == 0 {
				continue
			}
			f.Tiers[level.Suffix] = s
			f.Efforts = append(f.Efforts, level.Suffix)
			if r, ok := rank[s.ID]; ok && r < best {
				best = r
			}
			if s.ID == payload.DefaultAgentModelID {
				f.Default = level.Suffix
			}
		}
		if len(f.Efforts) == 0 {
			continue
		}
		if f.Name == "" {
			f.Name = id
		}
		if f.Default == "" {
			f.Default = f.Efforts[0]
			if f.Tiers["medium"] != nil {
				f.Default = "medium"
			}
		}
		familyRank[id] = best
		c.byFamily[id] = f
		c.families = append(c.families, f)
	}
	// A picker model with a single effort has no `groupedModels` entry
	// ("gpt-oss-120b-medium"); it is offered under its base name too.
	for id, r := range rank {
		s := c.skus[id]
		base, effort, ok := cutEffortSuffix(id)
		if !ok || s == nil || s.ModelEnum == "" || s.MaxOutputTokens == 0 || c.byFamily[base] != nil {
			continue
		}
		if s.ThinkingLevel == 0 && s.ThinkingBudget == nil {
			continue
		}
		name := s.DisplayName
		if i := strings.LastIndex(name, " ("); i > 0 {
			name = name[:i]
		}
		f := &family{ID: base, Name: name, Efforts: []string{effort}, Default: effort, Tiers: map[string]*sku{effort: s}}
		familyRank[base] = r
		c.byFamily[base] = f
		c.families = append(c.families, f)
	}
	sort.Slice(c.families, func(i, j int) bool {
		a, b := c.families[i], c.families[j]
		if familyRank[a.ID] != familyRank[b.ID] {
			return familyRank[a.ID] < familyRank[b.ID]
		}
		return a.ID < b.ID
	})
	return c, nil
}

// effortOrder ranks the thinking efforts agy offers, lowest first.
var effortOrder = []string{"low", "medium", "high", "xhigh"}

// cutEffortSuffix splits "gpt-oss-120b-medium" into its base and effort.
func cutEffortSuffix(id string) (base, effort string, ok bool) {
	for _, effort := range effortOrder {
		if base, ok := strings.CutSuffix(id, "-"+effort); ok && base != "" {
			return base, effort, true
		}
	}
	return "", "", false
}

func modelKey(model string) string {
	return strings.TrimPrefix(strings.TrimSpace(model), "models/")
}

// resolve maps a client model and effort to the SKU sent upstream. An exact
// SKU ID is honored as given; a family name takes the requested effort, or the
// family default when none is given.
func (c *catalog) resolve(model, effort string) (*sku, error) {
	model = modelKey(model)
	effort = strings.ToLower(strings.TrimSpace(effort))
	if f := c.byFamily[model]; f != nil {
		if effort == "" {
			effort = f.Default
		}
		if s := f.Tiers[effort]; s != nil {
			return s, nil
		}
		return nil, fmt.Errorf("model %q has no %q effort (available: %s)", model, effort, strings.Join(f.Efforts, ", "))
	}
	if s := c.skus[model]; s != nil && s.ModelEnum != "" {
		return s, nil
	}
	return nil, fmt.Errorf("model %q is not offered to this account", model)
}

// resolveNearest is resolve for an effort read from the request body: a family
// lacking that effort takes its nearest one, preferring a lower effort.
func (c *catalog) resolveNearest(model, effort string) (*sku, error) {
	if f := c.byFamily[modelKey(model)]; f != nil && f.Tiers[effort] == nil {
		effort = f.nearestEffort(effort)
	}
	return c.resolve(model, effort)
}

func (f *family) nearestEffort(effort string) string {
	at := slices.Index(effortOrder, effort)
	if at < 0 {
		return f.Default
	}
	for i := at - 1; i >= 0; i-- {
		if f.Tiers[effortOrder[i]] != nil {
			return effortOrder[i]
		}
	}
	for i := at + 1; i < len(effortOrder); i++ {
		if f.Tiers[effortOrder[i]] != nil {
			return effortOrder[i]
		}
	}
	return f.Default
}

// catalogs caches one catalog per account (project and email, or the project
// alone when the account could not be identified).
type catalogs struct {
	httpc *http.Client
	ttl   time.Duration
	mu    sync.Mutex
	items map[string]*catalog
}

func newCatalogs(httpc *http.Client) *catalogs {
	return &catalogs{httpc: httpc, ttl: 10 * time.Minute, items: map[string]*catalog{}}
}

// get returns the account's catalog, refetching after ttl. A failed refetch
// serves the previous catalog; with none cached the upstream error surfaces.
func (cs *catalogs) get(ctx context.Context, key string, cred credential) (*catalog, error) {
	cs.mu.Lock()
	cached := cs.items[key]
	cs.mu.Unlock()
	if cached != nil && time.Since(cached.fetchedAt) < cs.ttl {
		return cached, nil
	}
	fresh, err := cs.fetch(ctx, cred)
	if err != nil {
		if cached != nil {
			return cached, nil
		}
		return nil, err
	}
	cs.mu.Lock()
	cs.items[key] = fresh
	cs.mu.Unlock()
	return fresh, nil
}

// store caches a fetchAvailableModels answer obtained elsewhere.
func (cs *catalogs) store(key string, raw []byte) error {
	fresh, err := parseCatalog(raw)
	if err != nil {
		return err
	}
	cs.mu.Lock()
	cs.items[key] = fresh
	cs.mu.Unlock()
	return nil
}

func (cs *catalogs) fetch(ctx context.Context, cred credential) (*catalog, error) {
	status, body, err := postInternal(ctx, cs.httpc, cred, I.PathFetchAvailableModels)
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, &upstreamError{status: status, body: body}
	}
	return parseCatalog(body)
}

// upstreamError carries a non-200 upstream answer so handlers can relay it verbatim.
type upstreamError struct {
	status int
	body   []byte
}

func (e *upstreamError) Error() string {
	return fmt.Sprintf("upstream HTTP %d: %s", e.status, bytes.TrimSpace(e.body))
}

// postInternal sends the `{"project": …}` body agy uses for its account-level
// v1internal calls and returns the whole answer.
func postInternal(ctx context.Context, httpc *http.Client, cred credential, path string) (int, []byte, error) {
	payload, _ := json.Marshal(struct {
		Project string `json:"project"`
	}{cred.project})
	req, err := newAgyPost(ctx, cred.token, path, payload)
	if err != nil {
		return 0, nil, err
	}
	resp, err := httpc.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	return resp.StatusCode, body, err
}

// newAgyPost builds a daily-cloudcode-pa POST with agy's header set.
func newAgyPost(ctx context.Context, token, path string, payload []byte) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, I.EndpointDaily+path, bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	I.SetAntigravityHeaders(req, token, "")
	return req, nil
}
