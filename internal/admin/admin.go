package admin

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/tsulatsitamim/tama-router/internal/auth/claude"
	"github.com/tsulatsitamim/tama-router/internal/auth/codex"
	"github.com/tsulatsitamim/tama-router/internal/balancer"
	"github.com/tsulatsitamim/tama-router/internal/quota"
	"github.com/tsulatsitamim/tama-router/internal/routing"
	"github.com/tsulatsitamim/tama-router/internal/store"
)

type Handler struct {
	Store      *store.Store
	AdminToken string
	PublicURL  string
	Poller     *quota.Poller
	Routing    *routing.Config
	Router     *routing.Router
	Balancer   *balancer.Balancer
}

func (h *Handler) Auth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		token := ""
		if auth := r.Header.Get("Authorization"); strings.HasPrefix(strings.ToLower(auth), "bearer ") {
			token = strings.TrimSpace(auth[7:])
		}
		if token == "" {
			token = r.Header.Get("X-Admin-Token")
		}
		if token == "" {
			if c, err := r.Cookie("tama_admin"); err == nil {
				token = c.Value
			}
		}
		if token == "" || token != h.AdminToken {
			http.Error(w, `{"error":"unauthorized"}`, http.StatusUnauthorized)
			return
		}
		next(w, r)
	}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func (h *Handler) Status(w http.ResponseWriter, r *http.Request) {
	accounts, _ := h.Store.ListAccounts()
	keys, _ := h.Store.ListClientKeys()
	fleet := fleetSummary(accounts)
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":          true,
		"accounts":    len(accounts),
		"client_keys": len(keys),
		"public_url":  h.PublicURL,
		"fleet": map[string]any{
			"five_hour_remaining": fleet.FiveHour,
			"seven_day_remaining": fleet.SevenDay,
			"ready":               fleet.Ready,
			"low":                 fleet.Low,
			"exhausted":           fleet.Exhausted,
			"disabled":            fleet.Disabled,
			"reauth":              fleet.Reauth,
			"accounts":            len(accounts),
			"client_keys":         len(keys),
		},
	})
}

type fleetStats struct {
	FiveHour  *float64
	SevenDay  *float64
	Ready     int
	Low       int
	Exhausted int
	Disabled  int
	Reauth    int
}

func fleetSummary(accounts []*store.Account) fleetStats {
	var fs fleetStats
	var fiveSum, sevenSum float64
	var fiveN, sevenN int
	for _, a := range accounts {
		if !a.Enabled {
			fs.Disabled++
			continue
		}
		if a.AuthError != "" {
			fs.Reauth++
			continue
		}
		score := a.Score()
		switch {
		case score <= 5:
			fs.Exhausted++
		case score <= 25:
			fs.Low++
		default:
			fs.Ready++
		}
		if a.FiveHourUsed != nil {
			fiveSum += store.RemainingPct(a.FiveHourUsed)
			fiveN++
		}
		if a.SevenDayUsed != nil {
			sevenSum += store.RemainingPct(a.SevenDayUsed)
			sevenN++
		}
	}
	if fiveN > 0 {
		v := fiveSum / float64(fiveN)
		fs.FiveHour = &v
	}
	if sevenN > 0 {
		v := sevenSum / float64(sevenN)
		fs.SevenDay = &v
	}
	return fs
}

func (h *Handler) ListAccounts(w http.ResponseWriter, r *http.Request) {
	accounts, err := h.Store.ListAccounts()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	type view struct {
		*store.Account
		FiveHourRemaining *float64 `json:"five_hour_remaining,omitempty"`
		SevenDayRemaining *float64 `json:"seven_day_remaining,omitempty"`
		Score             float64  `json:"score"`
		InFlight          int      `json:"in_flight"`
		LatencyMS         float64  `json:"latency_ms,omitempty"`
	}
	var inflight map[string]int
	var latency map[string]float64
	if h.Balancer != nil {
		inflight, latency = h.Balancer.Stats()
	}
	out := make([]view, 0, len(accounts))
	for _, a := range accounts {
		v := view{Account: a, Score: a.Score(), InFlight: inflight[a.ID], LatencyMS: latency[a.ID]}
		if a.FiveHourUsed != nil {
			x := store.RemainingPct(a.FiveHourUsed)
			v.FiveHourRemaining = &x
		}
		if a.SevenDayUsed != nil {
			x := store.RemainingPct(a.SevenDayUsed)
			v.SevenDayRemaining = &x
		}
		out = append(out, v)
	}
	writeJSON(w, http.StatusOK, out)
}

func (h *Handler) DeleteAccount(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimPrefix(r.URL.Path, "/admin/api/accounts/")
	id = strings.Trim(id, "/")
	if id == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "missing id"})
		return
	}
	if err := h.Store.DeleteAccount(id); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (h *Handler) ToggleAccount(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimPrefix(r.URL.Path, "/admin/api/accounts/")
	id = strings.TrimSuffix(id, "/toggle")
	id = strings.Trim(id, "/")
	var body struct {
		Enabled bool `json:"enabled"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json"})
		return
	}
	if err := h.Store.SetAccountEnabled(id, body.Enabled); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (h *Handler) RenameAccount(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimPrefix(r.URL.Path, "/admin/api/accounts/")
	id = strings.Trim(id, "/")
	if id == "" || strings.Contains(id, "/") {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "missing id"})
		return
	}
	var body struct {
		Label string `json:"label"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json"})
		return
	}
	if err := h.Store.SetAccountLabel(id, body.Label); err != nil {
		status := http.StatusBadRequest
		if err.Error() == "account not found" {
			status = http.StatusNotFound
		}
		writeJSON(w, status, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (h *Handler) StartOAuth(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Provider string `json:"provider"`
		Label    string `json:"label"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json"})
		return
	}
	provider := store.Provider(strings.ToLower(strings.TrimSpace(body.Provider)))
	label := strings.TrimSpace(body.Label)

	var authURL, state, verifier, redirectURI string
	var err error
	switch provider {
	case store.ProviderClaude:
		p, e := claude.StartLogin()
		err = e
		if p != nil {
			authURL, state, verifier, redirectURI = p.AuthURL, p.State, p.Verifier, claude.RedirectURI
		}
		if label == "" {
			label = "Claude"
		}
	case store.ProviderCodex:
		p, e := codex.StartLogin()
		err = e
		if p != nil {
			authURL, state, verifier, redirectURI = p.AuthURL, p.State, p.Verifier, codex.RedirectURI
		}
		if label == "" {
			label = "Codex"
		}
	default:
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "provider must be claude or codex"})
		return
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	pending, err := h.Store.CreateOAuthPending(provider, label, state, verifier, redirectURI, 10*time.Minute)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	hint := "Open the URL, sign in, then paste the authorization code."
	if provider == store.ProviderCodex {
		hint = "Open the URL, sign in. Browser may fail to load localhost — copy the full redirect URL from the address bar (http://localhost:1455/auth/callback?code=...) and paste it here."
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"id":       pending.ID,
		"provider": provider,
		"auth_url": authURL,
		"state":    state,
		"hint":     hint,
	})
}

func (h *Handler) CompleteOAuth(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Provider  string `json:"provider"`
		State     string `json:"state"`
		Input     string `json:"input"`
		AccountID string `json:"account_id"` // set to re-authorize an existing account in place
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json"})
		return
	}
	provider := store.Provider(strings.ToLower(strings.TrimSpace(body.Provider)))

	var code, pastedState string
	switch provider {
	case store.ProviderClaude:
		code, pastedState = claude.ParseCodeInput(body.Input)
	case store.ProviderCodex:
		code, pastedState = codex.ParseCodeInput(body.Input)
	default:
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "provider must be claude or codex"})
		return
	}
	state := strings.TrimSpace(body.State)
	if state == "" {
		state = pastedState
	}
	if code == "" || state == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "code and state are required"})
		return
	}
	pending, err := h.Store.TakeOAuthPending(state)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "unknown or expired oauth session: " + err.Error()})
		return
	}
	if pending.Provider != provider {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "provider mismatch"})
		return
	}

	acct := &store.Account{
		Provider: provider,
		Label:    pending.Label,
		Enabled:  true,
	}
	if id := strings.TrimSpace(body.AccountID); id != "" {
		existing, err := h.Store.GetAccount(id)
		if err != nil {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "account not found"})
			return
		}
		if existing.Provider != provider {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "provider mismatch"})
			return
		}
		acct = existing
		acct.CooldownUntil = nil
	}

	switch provider {
	case store.ProviderClaude:
		tok, err := claude.Exchange(r.Context(), code, state, pending.Verifier)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		acct.AccessToken = tok.AccessToken
		acct.RefreshToken = tok.RefreshToken
		acct.ExpiresAt = tok.ExpiresAt
	case store.ProviderCodex:
		tok, err := codex.Exchange(r.Context(), code, pending.Verifier)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		acct.AccessToken = tok.AccessToken
		acct.RefreshToken = tok.RefreshToken
		acct.IDToken = tok.IDToken
		acct.ExpiresAt = tok.ExpiresAt
		acct.Email = tok.Email
		acct.AccountID = tok.AccountID
	}

	if err := h.Store.UpsertAccount(acct); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	if h.Poller != nil {
		_ = h.Poller.RefreshOne(r.Context(), acct)
		if fresh, err := h.Store.GetAccount(acct.ID); err == nil {
			acct = fresh
		}
	}
	writeJSON(w, http.StatusOK, acct)
}

func (h *Handler) RefreshQuota(w http.ResponseWriter, r *http.Request) {
	if h.Poller == nil {
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
		return
	}
	if err := h.Poller.RefreshAll(r.Context()); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (h *Handler) ListKeys(w http.ResponseWriter, r *http.Request) {
	keys, err := h.Store.ListClientKeys()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	if keys == nil {
		keys = []*store.ClientKey{}
	}
	writeJSON(w, http.StatusOK, keys)
}

func (h *Handler) CreateKey(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Name string `json:"name"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	key, err := h.Store.CreateClientKey(body.Name)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, key)
}

func (h *Handler) DeleteKey(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimPrefix(r.URL.Path, "/admin/api/keys/")
	id = strings.Trim(id, "/")
	if err := h.Store.DeleteClientKey(id); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (h *Handler) Login(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Token string `json:"token"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json"})
		return
	}
	if body.Token != h.AdminToken {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid admin token"})
		return
	}
	secure := strings.HasPrefix(strings.ToLower(h.PublicURL), "https://")
	http.SetCookie(w, &http.Cookie{
		Name:     "tama_admin",
		Value:    h.AdminToken,
		Path:     "/",
		HttpOnly: true,
		Secure:   secure,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   60 * 60 * 24 * 30,
	})
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (h *Handler) Logout(w http.ResponseWriter, r *http.Request) {
	secure := strings.HasPrefix(strings.ToLower(h.PublicURL), "https://")
	http.SetCookie(w, &http.Cookie{
		Name:     "tama_admin",
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		Secure:   secure,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   -1,
	})
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (h *Handler) Setup(w http.ResponseWriter, r *http.Request) {
	base := strings.TrimRight(h.PublicURL, "/")
	if base == "" {
		base = "http://localhost:8787"
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"public_url": base,
		"claude": `# Claude Code
export ANTHROPIC_BASE_URL="` + base + `"
export ANTHROPIC_AUTH_TOKEN="KEY"`,
		"codex": `# Codex (~/.codex/config.toml)
model_provider = "tama"
model = "gpt-5.3-codex"

[model_providers.tama]
name = "tama-router"
base_url = "` + base + `/v1"
env_key = "TAMA_API_KEY"
wire_api = "responses"

export TAMA_API_KEY="KEY"`,
	})
}

// routingView hides the external API key; the UI only learns whether one is stored.
func routingView(s routing.Settings) map[string]any {
	keySet := s.External.APIKey != ""
	s.External.APIKey = ""
	return map[string]any{"settings": s, "api_key_set": keySet}
}

// mergeRouting decodes a settings body over the current settings, keeping the stored API key when none is sent.
func (h *Handler) mergeRouting(raw json.RawMessage) (routing.Settings, error) {
	cur := h.Routing.Get()
	next := cur
	next.Models = nil // replaced wholesale by the body, never merged into the shared map
	if err := json.Unmarshal(raw, &next); err != nil {
		return cur, err
	}
	if next.Models == nil {
		next.Models = cur.Models
	}
	if next.External.APIKey == "" {
		next.External.APIKey = cur.External.APIKey
	}
	return next, next.Validate()
}

func (h *Handler) RoutingSettings(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, http.StatusOK, routingView(h.Routing.Get()))
	case http.MethodPut:
		raw, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		next, err := h.mergeRouting(raw)
		if err == nil {
			err = h.Routing.Save(next)
		}
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, routingView(next))
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

// TestRouting classifies a sample prompt with the given (possibly unsaved) settings.
func (h *Handler) TestRouting(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Provider string          `json:"provider"`
		Text     string          `json:"text"`
		Settings json.RawMessage `json:"settings"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json"})
		return
	}
	s := h.Routing.Get()
	if len(body.Settings) > 0 {
		var err error
		if s, err = h.mergeRouting(body.Settings); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
	}
	provider := store.Provider(body.Provider)
	if provider != store.ProviderCodex {
		provider = store.ProviderClaude
	}
	start := time.Now()
	d := h.Router.Decide(r.Context(), s, strings.TrimSpace(body.Text), true)
	d.Model = s.Models[provider][d.Tier]
	d.MS = time.Since(start).Milliseconds()
	writeJSON(w, http.StatusOK, d)
}
