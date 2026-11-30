package proxy

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/tsulatsitamim/tama-router/internal/auth/claude"
	"github.com/tsulatsitamim/tama-router/internal/balancer"
	"github.com/tsulatsitamim/tama-router/internal/routing"
	"github.com/tsulatsitamim/tama-router/internal/store"
)

const (
	claudeUpstream = "https://api.anthropic.com"
	codexUpstream  = "https://chatgpt.com/backend-api/codex"
)

type Handler struct {
	Store    *store.Store
	Balancer *balancer.Balancer
	Router   *routing.Router // auto router for the "<provider>-auto" models; nil disables it
	Client   *http.Client
}

func (h *Handler) client() *http.Client {
	if h.Client != nil {
		return h.Client
	}
	return &http.Client{Timeout: 0} // streaming
}

func (h *Handler) requireClientAuth(w http.ResponseWriter, r *http.Request) bool {
	key := bearerOrAPIKey(r)
	ok, err := h.Store.ValidClientKey(key)
	if err != nil || !ok {
		http.Error(w, `{"error":"unauthorized"}`, http.StatusUnauthorized)
		return false
	}
	return true
}

func bearerOrAPIKey(r *http.Request) string {
	auth := r.Header.Get("Authorization")
	if strings.HasPrefix(strings.ToLower(auth), "bearer ") {
		return strings.TrimSpace(auth[7:])
	}
	if v := r.Header.Get("x-api-key"); v != "" {
		return strings.TrimSpace(v)
	}
	return ""
}

func (h *Handler) ClaudeMessages(w http.ResponseWriter, r *http.Request) {
	if !h.requireClientAuth(w, r) {
		return
	}
	h.forward(w, r, store.ProviderClaude, claudeUpstream+"/v1/messages", applyClaudeAuth)
}

func (h *Handler) ClaudeCountTokens(w http.ResponseWriter, r *http.Request) {
	if !h.requireClientAuth(w, r) {
		return
	}
	h.forward(w, r, store.ProviderClaude, claudeUpstream+"/v1/messages/count_tokens", applyClaudeAuth)
}

func (h *Handler) CodexResponses(w http.ResponseWriter, r *http.Request) {
	if !h.requireClientAuth(w, r) {
		return
	}
	h.forward(w, r, store.ProviderCodex, codexUpstream+"/responses", applyCodexAuth)
}

func (h *Handler) CodexCompact(w http.ResponseWriter, r *http.Request) {
	if !h.requireClientAuth(w, r) {
		return
	}
	h.forward(w, r, store.ProviderCodex, codexUpstream+"/responses/compact", applyCodexAuth)
}

func (h *Handler) Models(w http.ResponseWriter, r *http.Request) {
	if !h.requireClientAuth(w, r) {
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte(`{"object":"list","data":[
{"id":"claude-auto","object":"model","owned_by":"tama-router"},
{"id":"codex-auto","object":"model","owned_by":"tama-router"},
{"id":"claude-sonnet-4-6","object":"model","owned_by":"anthropic"},
{"id":"claude-opus-4-6","object":"model","owned_by":"anthropic"},
{"id":"claude-haiku-4-5-20251001","object":"model","owned_by":"anthropic"},
{"id":"gpt-5.4","object":"model","owned_by":"openai"},
{"id":"gpt-5.3-codex","object":"model","owned_by":"openai"},
{"id":"gpt-5.2-codex","object":"model","owned_by":"openai"}
]}`))
}

type authApplier func(req *http.Request, a *store.Account)

func applyClaudeAuth(req *http.Request, a *store.Account) {
	req.Header.Del("x-api-key")
	req.Header.Set("Authorization", "Bearer "+a.AccessToken)
	beta := req.Header.Get("anthropic-beta")
	parts := splitCSV(beta)
	if !contains(parts, claude.OAuthBeta) {
		parts = append(parts, claude.OAuthBeta)
	}
	req.Header.Set("anthropic-beta", strings.Join(parts, ","))
	if req.Header.Get("anthropic-version") == "" {
		req.Header.Set("anthropic-version", "2023-06-01")
	}
	if req.Header.Get("User-Agent") == "" {
		req.Header.Set("User-Agent", "claude-code/2.0.0")
	}
}

func applyCodexAuth(req *http.Request, a *store.Account) {
	req.Header.Set("Authorization", "Bearer "+a.AccessToken)
	if a.AccountID != "" {
		req.Header.Set("ChatGPT-Account-Id", a.AccountID)
		req.Header.Set("chatgpt-account-id", a.AccountID)
	}
	if req.Header.Get("OpenAI-Beta") == "" {
		req.Header.Set("OpenAI-Beta", "responses=experimental")
	}
	req.Header.Set("originator", "codex_cli_rs")
	if req.Header.Get("User-Agent") == "" {
		req.Header.Set("User-Agent", "codex_cli_rs/0.0.0")
	}
}

func (h *Handler) forward(w http.ResponseWriter, r *http.Request, provider store.Provider, upstream string, apply authApplier) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, `{"error":"failed to read body"}`, http.StatusBadRequest)
		return
	}
	_ = r.Body.Close()

	var decision *routing.Decision
	if h.Router != nil {
		// token counting and compaction follow the cached/heuristic tier instead of spending a decision-model call
		allowLLM := !strings.HasSuffix(upstream, "/count_tokens") && !strings.HasSuffix(upstream, "/compact")
		body, decision, err = h.Router.Resolve(r.Context(), provider, body, allowLLM)
		if err != nil {
			b, _ := json.Marshal(map[string]string{"error": err.Error()})
			writeUpstream(w, http.StatusBadRequest, b)
			return
		}
	}

	var lastStatus int
	var lastBody []byte
	tried := map[string]bool{}

	for attempt := 0; attempt < 5; attempt++ {
		acct, err := h.Balancer.Pick(r.Context(), provider, tried)
		if err != nil {
			if lastStatus != 0 {
				writeUpstream(w, lastStatus, lastBody)
				return
			}
			http.Error(w, `{"error":"`+err.Error()+`"}`, http.StatusServiceUnavailable)
			return
		}
		tried[acct.ID] = true

		req, err := http.NewRequestWithContext(r.Context(), r.Method, upstream, strings.NewReader(string(body)))
		if err != nil {
			http.Error(w, `{"error":"failed to create upstream request"}`, http.StatusInternalServerError)
			return
		}
		copyHopHeaders(r.Header, req.Header)
		apply(req, acct)
		req.Header.Set("Content-Type", "application/json")

		done := h.Balancer.Begin(acct.ID)
		start := time.Now()
		resp, err := h.client().Do(req)
		if err != nil {
			done()
			lastStatus = http.StatusBadGateway
			lastBody = []byte(`{"error":"upstream request failed"}`)
			continue
		}
		h.Balancer.ObserveLatency(acct.ID, time.Since(start))

		if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode == http.StatusUnauthorized {
			respBody, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			done()
			lastStatus = resp.StatusCode
			lastBody = respBody
			if resp.StatusCode == http.StatusUnauthorized {
				h.Balancer.MarkAuthFailed(acct.ID, "upstream rejected credentials (401): "+string(respBody[:min(len(respBody), 300)]))
			} else {
				h.Balancer.MarkRateLimited(acct.ID, parseRetryAfter(resp.Header.Get("Retry-After")))
			}
			continue
		}

		copyResponseHeaders(w.Header(), resp.Header)
		if decision != nil {
			w.Header().Set("X-Tama-Model", decision.Model)
			w.Header().Set("X-Tama-Tier", string(decision.Tier))
			w.Header().Set("X-Tama-Decision", decision.Source)
		}
		w.WriteHeader(resp.StatusCode)
		_, _ = io.Copy(w, resp.Body)
		resp.Body.Close()
		done()
		return
	}

	if lastStatus == 0 {
		lastStatus = http.StatusServiceUnavailable
		lastBody = []byte(`{"error":"no accounts available"}`)
	}
	writeUpstream(w, lastStatus, lastBody)
}

// AskClaude sends a one-shot prompt to a decision model through the Claude subscription pool.
// shortcut: Codex accounts can't serve as the decision model yet; use the external classifier for Codex-only setups.
func (h *Handler) AskClaude(ctx context.Context, model, system, prompt string) (string, error) {
	acct, err := h.Balancer.Pick(ctx, store.ProviderClaude, nil)
	if err != nil {
		return "", err
	}
	body, _ := json.Marshal(map[string]any{
		"model":      model,
		"max_tokens": 8,
		// subscription OAuth tokens are only accepted with the Claude Code identity as the first system block
		"system": []map[string]string{
			{"type": "text", "text": "You are Claude Code, Anthropic's official CLI for Claude."},
			{"type": "text", "text": system},
		},
		"messages": []map[string]string{{"role": "user", "content": prompt}},
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, claudeUpstream+"/v1/messages", bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	applyClaudeAuth(req, acct)
	done := h.Balancer.Begin(acct.ID)
	defer done()
	resp, err := h.client().Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode == http.StatusUnauthorized {
		h.Balancer.MarkAuthFailed(acct.ID, "upstream rejected credentials (401): "+string(raw[:min(len(raw), 300)]))
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("decision model %d: %s", resp.StatusCode, raw[:min(len(raw), 300)])
	}
	var out struct {
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return "", err
	}
	for _, c := range out.Content {
		if c.Type == "text" {
			return c.Text, nil
		}
	}
	return "", fmt.Errorf("decision model returned no text")
}

func writeUpstream(w http.ResponseWriter, status int, body []byte) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(body)
}

func copyHopHeaders(src, dst http.Header) {
	for _, k := range []string{
		"Accept", "Accept-Encoding", "Content-Type",
		"anthropic-version", "anthropic-beta",
		"OpenAI-Beta", "openai-beta",
	} {
		if v := src.Get(k); v != "" {
			dst.Set(k, v)
		}
	}
}

func copyResponseHeaders(dst, src http.Header) {
	for k, vals := range src {
		lk := strings.ToLower(k)
		if lk == "connection" || lk == "transfer-encoding" || lk == "keep-alive" {
			continue
		}
		for _, v := range vals {
			dst.Add(k, v)
		}
	}
}

func parseRetryAfter(v string) time.Duration {
	if v == "" {
		return 5 * time.Minute
	}
	if secs, err := strconv.Atoi(v); err == nil {
		return time.Duration(secs) * time.Second
	}
	return 5 * time.Minute
}

func splitCSV(s string) []string {
	if strings.TrimSpace(s) == "" {
		return nil
	}
	parts := strings.Split(s, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

func contains(ss []string, want string) bool {
	for _, s := range ss {
		if s == want {
			return true
		}
	}
	return false
}
