// Package routing holds the router settings (account strategy + auto router) and the
// complexity classifier that maps a request to a model tier, LiteLLM-style.
package routing

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/tsulatsitamim/tama-router/internal/store"
)

// Account selection strategies (names follow LiteLLM's routing_strategy).
const (
	StrategyUsage     = "usage-based"    // most quota left in the tightest window (default)
	StrategyShuffle   = "simple-shuffle" // random, weighted by quota left
	StrategyLeastBusy = "least-busy"     // fewest requests in flight
	StrategyLatency   = "latency-based"  // lowest recent time-to-first-byte
)

// Classifier types for the auto router.
const (
	ClassifierHeuristic    = "heuristic"    // local rules, no extra call
	ClassifierSubscription = "subscription" // decision model via a connected Claude account
	ClassifierExternal     = "external"     // decision model via an OpenAI-compatible endpoint
)

type Tier string

const (
	Simple    Tier = "SIMPLE"
	Medium    Tier = "MEDIUM"
	Complex   Tier = "COMPLEX"
	Reasoning Tier = "REASONING"
)

var Tiers = []Tier{Simple, Medium, Complex, Reasoning}

// External API formats for the decision model.
const (
	FormatOpenAI   = "openai"   // POST {base_url}/chat/completions, reply text parsed for a tier
	FormatDecision = "decision" // System One decision API (e.g. Cloudflare clef): POST {base_url}, "choice" question
)

type External struct {
	Format  string `json:"format"`
	BaseURL string `json:"base_url"`
	APIKey  string `json:"api_key,omitempty"`
	Model   string `json:"model"`
}

type Settings struct {
	Strategy        string                             `json:"strategy"`
	Classifier      string                             `json:"classifier"`
	ClassifierModel string                             `json:"classifier_model"` // used by the subscription classifier
	External        External                           `json:"external"`
	TimeoutMS       int                                `json:"timeout_ms"`
	DefaultTier     Tier                               `json:"default_tier"`
	Models          map[store.Provider]map[Tier]string `json:"models"` // provider -> tier -> real model id
}

func Defaults() Settings {
	return Settings{
		Strategy:        StrategyUsage,
		Classifier:      ClassifierHeuristic,
		ClassifierModel: "claude-haiku-4-5-20251001",
		TimeoutMS:       3000,
		DefaultTier:     Medium,
		Models: map[store.Provider]map[Tier]string{
			store.ProviderClaude: {Simple: "claude-haiku-4-5-20251001", Medium: "claude-sonnet-4-6", Complex: "claude-opus-4-6", Reasoning: "claude-opus-4-6"},
			store.ProviderCodex:  {Simple: "gpt-5.2-codex", Medium: "gpt-5.3-codex", Complex: "gpt-5.3-codex", Reasoning: "gpt-5.4"},
		},
	}
}

// VirtualModel is the model name clients send to opt into auto routing.
func VirtualModel(p store.Provider) string { return string(p) + "-auto" }

func validTier(t Tier) bool {
	for _, x := range Tiers {
		if x == t {
			return true
		}
	}
	return false
}

// Validate normalizes s in place and rejects values the router can't use.
func (s *Settings) Validate() error {
	switch s.Strategy {
	case StrategyUsage, StrategyShuffle, StrategyLeastBusy, StrategyLatency:
	default:
		return fmt.Errorf("unknown strategy %q", s.Strategy)
	}
	switch s.Classifier {
	case ClassifierHeuristic, ClassifierSubscription, ClassifierExternal:
	default:
		return fmt.Errorf("unknown classifier %q", s.Classifier)
	}
	if !validTier(s.DefaultTier) {
		return fmt.Errorf("unknown default tier %q", s.DefaultTier)
	}
	if s.TimeoutMS < 200 || s.TimeoutMS > 15000 {
		return errors.New("timeout_ms must be between 200 and 15000")
	}
	s.ClassifierModel = strings.TrimSpace(s.ClassifierModel)
	if s.Classifier == ClassifierSubscription && s.ClassifierModel == "" {
		return errors.New("classifier_model is required for the subscription classifier")
	}
	s.External.BaseURL = strings.TrimRight(strings.TrimSpace(s.External.BaseURL), "/")
	s.External.Model = strings.TrimSpace(s.External.Model)
	if s.External.Format == "" {
		s.External.Format = FormatOpenAI
	}
	if s.External.Format != FormatOpenAI && s.External.Format != FormatDecision {
		return fmt.Errorf("unknown external.format %q", s.External.Format)
	}
	if s.Classifier == ClassifierExternal {
		u, err := url.Parse(s.External.BaseURL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return errors.New("external.base_url must be an http(s) URL")
		}
		if s.External.Model == "" {
			return errors.New("external.model is required")
		}
	}
	for _, p := range []store.Provider{store.ProviderClaude, store.ProviderCodex} {
		for _, t := range Tiers {
			if strings.TrimSpace(s.Models[p][t]) == "" {
				return fmt.Errorf("model for %s %s is required", p, t)
			}
		}
	}
	return nil
}

// Config is the live, persisted settings.
type Config struct {
	Store *store.Store
	mu    sync.RWMutex
	s     Settings
}

const settingsKey = "routing"

func Load(st *store.Store) (*Config, error) {
	s := Defaults()
	raw, ok, err := st.GetSetting(settingsKey)
	if err != nil {
		return nil, err
	}
	if ok {
		// unmarshal over defaults so fields added later keep a value
		if err := json.Unmarshal([]byte(raw), &s); err != nil {
			return nil, fmt.Errorf("routing settings: %w", err)
		}
	}
	return &Config{Store: st, s: s}, nil
}

// Get returns the current settings; treat the maps as read-only.
func (c *Config) Get() Settings {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.s
}

func (c *Config) Save(s Settings) error {
	if err := s.Validate(); err != nil {
		return err
	}
	b, _ := json.Marshal(s)
	if err := c.Store.PutSetting(settingsKey, string(b)); err != nil {
		return err
	}
	c.mu.Lock()
	c.s = s
	c.mu.Unlock()
	return nil
}

// Asker sends one prompt to a decision model and returns its text reply.
type Asker func(ctx context.Context, model, system, prompt string) (string, error)

type Decision struct {
	Tier   Tier   `json:"tier"`
	Model  string `json:"model"`
	Source string `json:"source"` // heuristic | llm | cache | session | default | fallback
	Error  string `json:"error,omitempty"`
	MS     int64  `json:"ms"`
}

type Router struct {
	Config          *Config
	AskSubscription Asker
	HTTP            *http.Client

	mu       sync.Mutex
	cache    map[string]Tier // prompt hash -> tier, so tool loops in one turn don't re-classify
	sessions map[string]Tier // session id -> last tier, for short follow-ups like "continue"
}

// shortcut: both maps are reset wholesale when they grow past this, fine for a single-operator router.
const maxEntries = 2000

func (r *Router) remember(m *map[string]Tier, k string, t Tier) {
	if k == "" {
		return
	}
	if *m == nil || len(*m) > maxEntries {
		*m = map[string]Tier{}
	}
	(*m)[k] = t
}

// Resolve rewrites the request model when the client asked for the provider's virtual
// "-auto" model. Other requests pass through untouched (nil decision).
func (r *Router) Resolve(ctx context.Context, p store.Provider, body []byte, allowLLM bool) ([]byte, *Decision, error) {
	var req map[string]json.RawMessage
	if err := json.Unmarshal(body, &req); err != nil {
		return body, nil, nil // not JSON we understand; let upstream answer
	}
	var model string
	_ = json.Unmarshal(req["model"], &model)
	if model != VirtualModel(p) {
		return body, nil, nil
	}
	s := r.Config.Get()
	text, session := ExtractPrompt(p, body)
	key := ""
	if text != "" {
		sum := sha256.Sum256([]byte(string(p) + "\x00" + text))
		key = fmt.Sprintf("%x", sum[:12])
	}

	start := time.Now()
	var d Decision
	r.mu.Lock()
	cached, hit := r.cache[key]
	prev, hasPrev := r.sessions[session]
	r.mu.Unlock()
	switch {
	case text == "":
		d = Decision{Tier: s.DefaultTier, Source: "default"}
	case hit && key != "":
		d = Decision{Tier: cached, Source: "cache"}
	case hasPrev && session != "" && isFollowUp(text):
		d = Decision{Tier: prev, Source: "session"}
	default:
		d = r.Decide(ctx, s, text, allowLLM)
		if d.Source == "llm" {
			r.mu.Lock()
			r.remember(&r.cache, key, d.Tier)
			r.mu.Unlock()
		}
	}
	r.mu.Lock()
	r.remember(&r.sessions, session, d.Tier)
	r.mu.Unlock()

	d.Model = s.Models[p][d.Tier]
	d.MS = time.Since(start).Milliseconds()
	if d.Model == "" {
		return nil, nil, fmt.Errorf("auto router has no %s model for tier %s", p, d.Tier)
	}
	req["model"], _ = json.Marshal(d.Model)
	out, err := json.Marshal(req)
	if err != nil {
		return nil, nil, err
	}
	log.Printf("auto-route %s → %s (%s via %s, %dms)", VirtualModel(p), d.Model, d.Tier, d.Source, d.MS)
	return out, &d, nil
}

// Decide classifies text with settings s. LLM failures fall back to the heuristic.
func (r *Router) Decide(ctx context.Context, s Settings, text string, allowLLM bool) Decision {
	if !allowLLM || s.Classifier == ClassifierHeuristic {
		return Decision{Tier: Heuristic(text), Source: "heuristic"}
	}
	ctx, cancel := context.WithTimeout(ctx, time.Duration(s.TimeoutMS)*time.Millisecond)
	defer cancel()
	var answer string
	var err error
	if s.Classifier == ClassifierSubscription {
		if r.AskSubscription == nil {
			err = errors.New("subscription classifier unavailable")
		} else {
			answer, err = r.AskSubscription(ctx, s.ClassifierModel, ClassifierPrompt, classifierInput(text))
		}
	} else {
		if s.External.Format == FormatDecision {
			answer, err = r.askDecision(ctx, s.External, clip(text))
		} else {
			answer, err = r.askExternal(ctx, s.External, ClassifierPrompt, classifierInput(text))
		}
	}
	if err == nil {
		if t, ok := ParseTier(answer); ok {
			return Decision{Tier: t, Source: "llm"}
		}
		err = fmt.Errorf("decision model answered %q", clip(answer))
	}
	log.Printf("auto-route classifier failed, using heuristic: %v", err)
	return Decision{Tier: Heuristic(text), Source: "fallback", Error: err.Error()}
}

// TierCriteria describes each tier; shared by the chat prompt and the decision-model question.
var TierCriteria = map[Tier]string{
	Simple:    "Quick question, lookup, rename, typo, formatting, or a small one-line edit.",
	Medium:    "Typical coding task: write or change a function, explain code, fix a clear bug, write tests.",
	Complex:   "Multi-file change, refactor, new feature, migration, unclear bug or failing build.",
	Reasoning: "Designing architecture or systems, choosing between trade-offs, hard debugging (races, deadlocks, root cause analysis), algorithms, or the user asks to think hard.",
}

var ClassifierPrompt = func() string {
	p := "You route requests from a coding assistant to a model tier.\nRead the user's latest message and reply with exactly one word:\n"
	for _, t := range Tiers {
		p += string(t) + " - " + TierCriteria[t] + "\n"
	}
	return p + "When a request both changes code and needs deep analysis, prefer REASONING."
}()

// classifierInput frames the prompt as data so the decision model labels it instead of answering it.
func classifierInput(text string) string {
	return "Classify this request. Do not answer or carry it out.\n<request>\n" + clip(text) + "\n</request>\nReply with one word: SIMPLE, MEDIUM, COMPLEX or REASONING."
}

// ParseTier finds the first tier name in a model reply.
func ParseTier(s string) (Tier, bool) {
	for _, w := range strings.FieldsFunc(strings.ToUpper(s), func(r rune) bool { return r < 'A' || r > 'Z' }) {
		if validTier(Tier(w)) {
			return Tier(w), true
		}
	}
	return "", false
}

func clip(s string) string {
	const max = 4000
	if len(s) > max {
		return s[:max]
	}
	return s
}

func (r *Router) askExternal(ctx context.Context, e External, system, prompt string) (string, error) {
	body, _ := json.Marshal(map[string]any{
		"model":       e.Model,
		"max_tokens":  8,
		"temperature": 0,
		"messages": []map[string]string{
			{"role": "system", "content": system},
			{"role": "user", "content": prompt},
		},
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, e.BaseURL+"/chat/completions", bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	if e.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+e.APIKey)
	}
	client := r.HTTP
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("decision model %d: %s", resp.StatusCode, clip(string(raw)))
	}
	var out struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(raw, &out); err != nil || len(out.Choices) == 0 {
		return "", fmt.Errorf("decision model returned no choices")
	}
	return out.Choices[0].Message.Content, nil
}

// askDecision asks a System One decision model (Cloudflare clef / clef-flash) one "choice"
// question whose options are the tiers, and returns the chosen tier name.
func (r *Router) askDecision(ctx context.Context, e External, text string) (string, error) {
	body, _ := json.Marshal(map[string]any{
		"model": e.Model,
		"state": text,
		"questions": map[string]any{"tier": map[string]any{
			"type":         "choice",
			"instructions": "Which model tier should handle this request from a coding assistant user?",
			"criteria":     TierCriteria,
		}},
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, e.BaseURL, bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	if e.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+e.APIKey)
	}
	client := r.HTTP
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("decision model %d: %s", resp.StatusCode, clip(string(raw)))
	}
	type answers map[string]struct {
		Choice string `json:"choice"`
	}
	var out struct {
		Answers answers `json:"answers"`
		Result  *struct {
			Answers answers `json:"answers"`
		} `json:"result"` // Cloudflare wraps responses in {"result": ...}
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return "", fmt.Errorf("decision model: %w", err)
	}
	a := out.Answers
	if out.Result != nil {
		a = out.Result.Answers
	}
	if a["tier"].Choice == "" {
		return "", fmt.Errorf("decision model returned no choice: %s", clip(string(raw)))
	}
	return a["tier"].Choice, nil
}

var (
	reasoningHints = []string{"ultrathink", "think hard", "think harder", "think deeply", "architecture", "trade-off", "tradeoff", "root cause", "race condition", "deadlock", "prove that", "algorithm", "time complexity", "security review", "design doc"}
	complexHints   = []string{"refactor", "implement", "migrate", "migration", "rewrite", "debug", "investigate", "optimize", "optimise", "performance", "end-to-end", "across the codebase", "multiple files", "new feature", "integrate", "failing test", "stack trace", "traceback", "panic:", "exception"}
	simpleHints    = []string{"rename", "typo", "format", "commit message", "what is", "what's", "where is", "list the", "show me", "translate", "spelling", "lint", "add a comment"}
	followUps      = []string{"continue", "go on", "go ahead", "yes", "yep", "ok", "okay", "do it", "proceed", "lanjut", "lanjutkan", "gas", "sip", "next", "retry", "try again"}
)

func hasAny(s string, hints []string) bool {
	for _, h := range hints {
		if strings.Contains(s, h) {
			return true
		}
	}
	return false
}

// Heuristic is the zero-cost classifier: keywords first, then size.
func Heuristic(text string) Tier {
	t := strings.ToLower(text)
	switch {
	case hasAny(t, reasoningHints):
		return Reasoning
	case len(t) > 2500 || strings.Count(t, "```") >= 4 || hasAny(t, complexHints):
		return Complex
	case len(t) < 200 && !strings.Contains(t, "```") && hasAny(t, simpleHints):
		return Simple
	default:
		return Medium
	}
}

// isFollowUp reports short replies that continue the previous task, so the session keeps its tier.
func isFollowUp(text string) bool {
	t := strings.ToLower(strings.TrimSpace(text))
	if len(t) > 40 {
		return false
	}
	t = strings.Trim(t, ".!?, ")
	for _, f := range followUps {
		if t == f || strings.HasPrefix(t, f+" ") {
			return true
		}
	}
	return false
}

// ExtractPrompt returns the latest human-written text and a session id from a
// Claude Messages or Codex Responses body. Tool results and injected context
// (<system-reminder>, <environment_context>, ...) are skipped.
func ExtractPrompt(p store.Provider, body []byte) (text, session string) {
	if p == store.ProviderCodex {
		var req struct {
			Input          json.RawMessage `json:"input"`
			PromptCacheKey string          `json:"prompt_cache_key"`
		}
		_ = json.Unmarshal(body, &req)
		var asText string
		if json.Unmarshal(req.Input, &asText) == nil {
			return strings.TrimSpace(asText), req.PromptCacheKey
		}
		var items []struct {
			Type    string `json:"type"`
			Role    string `json:"role"`
			Content []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
		}
		_ = json.Unmarshal(req.Input, &items)
		for i := len(items) - 1; i >= 0; i-- {
			if items[i].Role != "user" {
				continue
			}
			var parts []string
			for _, c := range items[i].Content {
				if c.Type == "input_text" && !injected(c.Text) {
					parts = append(parts, c.Text)
				}
			}
			if len(parts) > 0 {
				return strings.TrimSpace(strings.Join(parts, "\n")), req.PromptCacheKey
			}
		}
		return "", req.PromptCacheKey
	}

	var req struct {
		Messages []struct {
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
		} `json:"messages"`
		Metadata struct {
			UserID string `json:"user_id"`
		} `json:"metadata"`
	}
	_ = json.Unmarshal(body, &req)
	session = req.Metadata.UserID
	for i := len(req.Messages) - 1; i >= 0; i-- {
		m := req.Messages[i]
		if m.Role != "user" {
			continue
		}
		var s string
		if json.Unmarshal(m.Content, &s) == nil {
			if s = strings.TrimSpace(s); s != "" && !injected(s) {
				return s, session
			}
			continue
		}
		var blocks []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		}
		_ = json.Unmarshal(m.Content, &blocks)
		var parts []string
		for _, b := range blocks {
			if b.Type == "text" && !injected(b.Text) {
				parts = append(parts, b.Text)
			}
		}
		if len(parts) > 0 {
			return strings.TrimSpace(strings.Join(parts, "\n")), session
		}
	}
	return "", session
}

func injected(s string) bool {
	s = strings.TrimSpace(s)
	return s == "" || strings.HasPrefix(s, "<")
}
