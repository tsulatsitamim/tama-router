package quota

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/tsulatsitamim/tama-router/internal/auth/claude"
	"github.com/tsulatsitamim/tama-router/internal/store"
)

type Snapshot struct {
	FiveHourUsed *float64
	SevenDayUsed *float64
}

func FetchClaude(ctx context.Context, accessToken string) (*Snapshot, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://api.anthropic.com/api/oauth/usage", nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+accessToken)
	req.Header.Set("anthropic-beta", claude.OAuthBeta)
	req.Header.Set("User-Agent", "claude-code/2.0.0")
	req.Header.Set("Accept", "application/json")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		err := fmt.Errorf("claude usage %d: %s", resp.StatusCode, truncate(body, 300))
		if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
			err = fmt.Errorf("%w: %w", store.ErrAuthRejected, err)
		}
		return nil, err
	}
	var raw struct {
		FiveHour *struct {
			Utilization float64 `json:"utilization"`
		} `json:"five_hour"`
		SevenDay *struct {
			Utilization float64 `json:"utilization"`
		} `json:"seven_day"`
	}
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil, err
	}
	snap := &Snapshot{}
	if raw.FiveHour != nil {
		v := raw.FiveHour.Utilization
		snap.FiveHourUsed = &v
	}
	if raw.SevenDay != nil {
		v := raw.SevenDay.Utilization
		snap.SevenDayUsed = &v
	}
	return snap, nil
}

func FetchCodex(ctx context.Context, accessToken, accountID string) (*Snapshot, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://chatgpt.com/backend-api/wham/usage", nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+accessToken)
	req.Header.Set("Accept", "application/json")
	if accountID != "" {
		req.Header.Set("ChatGPT-Account-Id", accountID)
	}
	req.Header.Set("User-Agent", "codex_cli_rs/0.0.0")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		err := fmt.Errorf("codex usage %d: %s", resp.StatusCode, truncate(body, 300))
		if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
			err = fmt.Errorf("%w: %w", store.ErrAuthRejected, err)
		}
		return nil, err
	}

	var raw struct {
		RateLimit *struct {
			PrimaryWindow *struct {
				UsedPercent         *float64 `json:"used_percent"`
				LimitWindowSeconds  int      `json:"limit_window_seconds"`
			} `json:"primary_window"`
			SecondaryWindow *struct {
				UsedPercent        *float64 `json:"used_percent"`
				LimitWindowSeconds int      `json:"limit_window_seconds"`
			} `json:"secondary_window"`
		} `json:"rate_limit"`
	}
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil, err
	}
	snap := &Snapshot{}
	if raw.RateLimit == nil {
		return snap, nil
	}
	assign := func(w *struct {
		UsedPercent        *float64 `json:"used_percent"`
		LimitWindowSeconds int      `json:"limit_window_seconds"`
	}) {
		if w == nil || w.UsedPercent == nil {
			return
		}
		v := *w.UsedPercent
		switch w.LimitWindowSeconds {
		case 18000:
			snap.FiveHourUsed = &v
		case 604800:
			snap.SevenDayUsed = &v
		default:
			if snap.FiveHourUsed == nil {
				snap.FiveHourUsed = &v
			} else if snap.SevenDayUsed == nil {
				snap.SevenDayUsed = &v
			}
		}
	}
	assign(raw.RateLimit.PrimaryWindow)
	assign(raw.RateLimit.SecondaryWindow)
	return snap, nil
}

type Refresher interface {
	EnsureFresh(ctx context.Context, a *store.Account) error
}

type Poller struct {
	Store     *store.Store
	Refresher Refresher
	Interval  time.Duration
}

func (p *Poller) Run(ctx context.Context) {
	if p.Interval <= 0 {
		p.Interval = 2 * time.Minute
	}
	t := time.NewTicker(p.Interval)
	defer t.Stop()
	_ = p.RefreshAll(ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			_ = p.RefreshAll(ctx)
		}
	}
}

func (p *Poller) RefreshAll(ctx context.Context) error {
	accounts, err := p.Store.ListAccounts()
	if err != nil {
		return err
	}
	for _, a := range accounts {
		if !a.Enabled {
			continue
		}
		_ = p.RefreshOne(ctx, a)
	}
	return nil
}

func (p *Poller) RefreshOne(ctx context.Context, a *store.Account) error {
	if p.Refresher != nil {
		// EnsureFresh records rejected refresh tokens itself
		if err := p.Refresher.EnsureFresh(ctx, a); err != nil {
			return err
		}
		// reload after possible token update
		fresh, err := p.Store.GetAccount(a.ID)
		if err == nil {
			a = fresh
		}
	}
	var snap *Snapshot
	var err error
	switch a.Provider {
	case store.ProviderClaude:
		snap, err = FetchClaude(ctx, a.AccessToken)
	case store.ProviderCodex:
		snap, err = FetchCodex(ctx, a.AccessToken, a.AccountID)
	default:
		return fmt.Errorf("unknown provider %s", a.Provider)
	}
	if err != nil {
		if errors.Is(err, store.ErrAuthRejected) {
			_ = p.Store.SetAuthError(a.ID, err.Error())
		}
		return err
	}
	return p.Store.UpdateAccountQuota(a.ID, snap.FiveHourUsed, snap.SevenDayUsed)
}

func truncate(b []byte, n int) string {
	s := string(b)
	if len(s) > n {
		return s[:n]
	}
	return s
}
