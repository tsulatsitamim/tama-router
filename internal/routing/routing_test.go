package routing

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/tsulatsitamim/tama-router/internal/store"
)

func TestHeuristic(t *testing.T) {
	cases := map[string]Tier{
		"rename foo to bar":                              Simple,
		"write a function that parses dates":             Medium,
		"refactor the auth module to use the new store":  Complex,
		"ultrathink: why does this deadlock under load?": Reasoning,
		"what's the root cause of the flaky test?":       Reasoning,
		"": Medium,
	}
	for in, want := range cases {
		if got := Heuristic(in); got != want {
			t.Errorf("Heuristic(%q) = %s, want %s", in, got, want)
		}
	}
}

func TestParseTier(t *testing.T) {
	for in, want := range map[string]Tier{"COMPLEX": Complex, " simple.\n": Simple, "Tier: REASONING": Reasoning} {
		if got, ok := ParseTier(in); !ok || got != want {
			t.Errorf("ParseTier(%q) = %s,%v", in, got, ok)
		}
	}
	if _, ok := ParseTier("I think it's hard"); ok {
		t.Error("ParseTier should reject answers without a tier")
	}
}

func TestExtractPromptClaudeSkipsToolResultsAndReminders(t *testing.T) {
	body := `{"model":"claude-auto","metadata":{"user_id":"user_x_session_abc"},"messages":[
	 {"role":"user","content":[{"type":"text","text":"<system-reminder>ctx</system-reminder>"},{"type":"text","text":"refactor the store"}]},
	 {"role":"assistant","content":[{"type":"tool_use","id":"t1","name":"Read","input":{}}]},
	 {"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":"file body"}]}]}`
	text, session := ExtractPrompt(store.ProviderClaude, []byte(body))
	if text != "refactor the store" || session != "user_x_session_abc" {
		t.Fatalf("got %q / %q", text, session)
	}
}

func TestExtractPromptCodex(t *testing.T) {
	body := `{"model":"codex-auto","prompt_cache_key":"conv1","input":[
	 {"type":"message","role":"user","content":[{"type":"input_text","text":"<environment_context>cwd</environment_context>"}]},
	 {"type":"message","role":"user","content":[{"type":"input_text","text":"fix the typo"}]},
	 {"type":"function_call_output","call_id":"c1","output":"ok"}]}`
	text, session := ExtractPrompt(store.ProviderCodex, []byte(body))
	if text != "fix the typo" || session != "conv1" {
		t.Fatalf("got %q / %q", text, session)
	}
}

func newRouter(classifier string, ask Asker) *Router {
	s := Defaults()
	s.Classifier = classifier
	return &Router{Config: &Config{s: s}, AskSubscription: ask}
}

func model(t *testing.T, body []byte) string {
	t.Helper()
	var m struct{ Model string }
	if err := json.Unmarshal(body, &m); err != nil {
		t.Fatal(err)
	}
	return m.Model
}

func TestResolveRewritesOnlyVirtualModel(t *testing.T) {
	r := newRouter(ClassifierHeuristic, nil)
	in := []byte(`{"model":"claude-opus-4-6","messages":[{"role":"user","content":"hi"}]}`)
	out, d, err := r.Resolve(context.Background(), store.ProviderClaude, in, true)
	if err != nil || d != nil || string(out) != string(in) {
		t.Fatalf("explicit model must pass through untouched: %s %v %v", out, d, err)
	}

	in = []byte(`{"model":"claude-auto","stream":true,"messages":[{"role":"user","content":"rename foo to bar"}]}`)
	out, d, err = r.Resolve(context.Background(), store.ProviderClaude, in, true)
	if err != nil || d == nil || d.Tier != Simple || model(t, out) != Defaults().Models[store.ProviderClaude][Simple] {
		t.Fatalf("got %s %+v %v", out, d, err)
	}
	var keep struct{ Stream bool }
	_ = json.Unmarshal(out, &keep)
	if !keep.Stream {
		t.Fatal("other fields must survive the rewrite")
	}
}

func TestResolveLLMCacheSessionAndFallback(t *testing.T) {
	calls := 0
	r := newRouter(ClassifierSubscription, func(ctx context.Context, model, system, prompt string) (string, error) {
		calls++
		return "REASONING", nil
	})
	ctx := context.Background()
	turn := `{"model":"claude-auto","metadata":{"user_id":"s1"},"messages":[{"role":"user","content":"plan the migration"}]}`
	_, d, _ := r.Resolve(ctx, store.ProviderClaude, []byte(turn), true)
	if d.Tier != Reasoning || d.Source != "llm" {
		t.Fatalf("first call: %+v", d)
	}
	_, d, _ = r.Resolve(ctx, store.ProviderClaude, []byte(turn), true) // same turn (tool loop)
	if d.Source != "cache" || calls != 1 {
		t.Fatalf("same turn should hit cache: %+v calls=%d", d, calls)
	}
	follow := `{"model":"claude-auto","metadata":{"user_id":"s1"},"messages":[{"role":"user","content":"lanjut"}]}`
	_, d, _ = r.Resolve(ctx, store.ProviderClaude, []byte(follow), true)
	if d.Tier != Reasoning || d.Source != "session" || calls != 1 {
		t.Fatalf("follow-up should keep the session tier: %+v calls=%d", d, calls)
	}

	broken := newRouter(ClassifierSubscription, func(context.Context, string, string, string) (string, error) {
		return "", errors.New("boom")
	})
	_, d, _ = broken.Resolve(ctx, store.ProviderClaude, []byte(`{"model":"claude-auto","messages":[{"role":"user","content":"refactor it"}]}`), true)
	if d.Source != "fallback" || d.Tier != Complex {
		t.Fatalf("LLM failure should fall back to heuristic: %+v", d)
	}
}

func TestValidate(t *testing.T) {
	s := Defaults()
	if err := s.Validate(); err != nil {
		t.Fatalf("defaults must validate: %v", err)
	}
	s.Classifier = ClassifierExternal
	if s.Validate() == nil {
		t.Error("external classifier without a URL must fail")
	}
	s.External = External{BaseURL: "https://openrouter.ai/api/v1/", Model: "x"}
	if err := s.Validate(); err != nil || s.External.BaseURL != "https://openrouter.ai/api/v1" {
		t.Errorf("valid external config rejected or not normalized: %v %q", err, s.External.BaseURL)
	}
	s.Strategy = "round-robin"
	if s.Validate() == nil {
		t.Error("unknown strategy must fail")
	}
}

func TestDecisionFormat(t *testing.T) {
	for name, reply := range map[string]string{
		"cloudflare-wrapped": `{"result":{"model":"clef-flash","answers":{"tier":{"type":"choice","choice":"COMPLEX","probabilities":{"COMPLEX":0.9}}}},"success":true}`,
		"bare":               `{"model":"clef","answers":{"tier":{"type":"choice","choice":"SIMPLE"}}}`,
	} {
		var got map[string]any
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_ = json.NewDecoder(r.Body).Decode(&got)
			if r.Header.Get("Authorization") != "Bearer k" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_, _ = w.Write([]byte(reply))
		}))
		s := Defaults()
		s.Classifier = ClassifierExternal
		s.External = External{Format: FormatDecision, BaseURL: srv.URL, Model: "clef-flash", APIKey: "k"}
		d := (&Router{}).Decide(context.Background(), s, "refactor the store", true)
		srv.Close()
		want := map[string]Tier{"cloudflare-wrapped": Complex, "bare": Simple}[name]
		if d.Source != "llm" || d.Tier != want {
			t.Errorf("%s: got %+v", name, d)
		}
		q := got["questions"].(map[string]any)["tier"].(map[string]any)
		if got["state"] != "refactor the store" || q["type"] != "choice" || len(q["criteria"].(map[string]any)) != 4 {
			t.Errorf("%s: bad request body %v", name, got)
		}
	}
}
