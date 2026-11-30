package codex

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/tsulatsitamim/tama-router/internal/auth/pkce"
	"github.com/tsulatsitamim/tama-router/internal/store"
)

const (
	ClientID     = "app_EMoamEEZ73f0CkXaXp7hrann"
	AuthorizeURL = "https://auth.openai.com/oauth/authorize"
	TokenURL     = "https://auth.openai.com/oauth/token"
	RedirectURI  = "http://localhost:1455/auth/callback"
	Scope        = "openid profile email offline_access"
)

type Tokens struct {
	AccessToken  string
	RefreshToken string
	IDToken      string
	AccountID    string
	Email        string
	ExpiresAt    time.Time
}

type Pending struct {
	State    string
	Verifier string
	AuthURL  string
}

func StartLogin() (*Pending, error) {
	verifier, challenge, state, err := pkce.NewPair()
	if err != nil {
		return nil, err
	}
	q := url.Values{}
	q.Set("response_type", "code")
	q.Set("client_id", ClientID)
	q.Set("redirect_uri", RedirectURI)
	q.Set("scope", Scope)
	q.Set("code_challenge", challenge)
	q.Set("code_challenge_method", "S256")
	q.Set("state", state)
	q.Set("id_token_add_organizations", "true")
	q.Set("codex_cli_simplified_flow", "true")
	q.Set("originator", "tama-router")
	return &Pending{
		State:    state,
		Verifier: verifier,
		AuthURL:  AuthorizeURL + "?" + q.Encode(),
	}, nil
}

func ParseCodeInput(input string) (code, state string) {
	input = strings.TrimSpace(input)
	if input == "" {
		return "", ""
	}
	if strings.Contains(input, "://") || strings.HasPrefix(input, "http") {
		u, err := url.Parse(input)
		if err == nil {
			code = u.Query().Get("code")
			state = u.Query().Get("state")
			return strings.TrimSpace(code), strings.TrimSpace(state)
		}
	}
	// allow "code&state=..." or just code
	if strings.Contains(input, "code=") {
		vals, err := url.ParseQuery(strings.TrimPrefix(input, "?"))
		if err == nil {
			return strings.TrimSpace(vals.Get("code")), strings.TrimSpace(vals.Get("state"))
		}
	}
	return input, ""
}

func Exchange(ctx context.Context, code, verifier string) (*Tokens, error) {
	form := url.Values{}
	form.Set("grant_type", "authorization_code")
	form.Set("client_id", ClientID)
	form.Set("code", code)
	form.Set("redirect_uri", RedirectURI)
	form.Set("code_verifier", verifier)

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, TokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("codex token exchange failed (%d): %s", resp.StatusCode, truncate(body, 400))
	}
	return parseTokenResponse(body)
}

func Refresh(ctx context.Context, refreshToken string) (*Tokens, error) {
	form := url.Values{}
	form.Set("client_id", ClientID)
	form.Set("grant_type", "refresh_token")
	form.Set("refresh_token", refreshToken)
	form.Set("scope", "openid profile email")

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, TokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		err := fmt.Errorf("codex refresh failed (%d): %s", resp.StatusCode, truncate(body, 400))
		if store.AuthRejectedStatus(resp.StatusCode) {
			err = fmt.Errorf("%w: %w", store.ErrAuthRejected, err)
		}
		return nil, err
	}
	tok, err := parseTokenResponse(body)
	if err != nil {
		return nil, err
	}
	if tok.RefreshToken == "" {
		tok.RefreshToken = refreshToken
	}
	return tok, nil
}

func parseTokenResponse(body []byte) (*Tokens, error) {
	var out struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		IDToken      string `json:"id_token"`
		ExpiresIn    int    `json:"expires_in"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, err
	}
	if out.AccessToken == "" {
		return nil, fmt.Errorf("codex token response missing access_token")
	}
	email, accountID := parseIDToken(out.IDToken)
	exp := time.Now().UTC().Add(time.Duration(out.ExpiresIn) * time.Second)
	if out.ExpiresIn <= 0 {
		exp = time.Now().UTC().Add(time.Hour)
	}
	return &Tokens{
		AccessToken:  out.AccessToken,
		RefreshToken: out.RefreshToken,
		IDToken:      out.IDToken,
		AccountID:    accountID,
		Email:        email,
		ExpiresAt:    exp,
	}, nil
}

func parseIDToken(idToken string) (email, accountID string) {
	parts := strings.Split(idToken, ".")
	if len(parts) < 2 {
		return "", ""
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return "", ""
	}
	var claims map[string]any
	if err := json.Unmarshal(payload, &claims); err != nil {
		return "", ""
	}
	if v, ok := claims["email"].(string); ok {
		email = v
	}
	// chatgpt_account_id may be nested under https://api.openai.com/auth
	if auth, ok := claims["https://api.openai.com/auth"].(map[string]any); ok {
		if v, ok := auth["chatgpt_account_id"].(string); ok {
			accountID = v
		}
	}
	if accountID == "" {
		if v, ok := claims["chatgpt_account_id"].(string); ok {
			accountID = v
		}
	}
	return email, accountID
}

func truncate(b []byte, n int) string {
	s := string(b)
	if len(s) > n {
		return s[:n]
	}
	return s
}
