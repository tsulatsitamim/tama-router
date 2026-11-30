package auth

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/tsulatsitamim/tama-router/internal/auth/claude"
	"github.com/tsulatsitamim/tama-router/internal/auth/codex"
	"github.com/tsulatsitamim/tama-router/internal/store"
)

type Manager struct {
	Store *store.Store
	mu    sync.Mutex
}

func (m *Manager) EnsureFresh(ctx context.Context, a *store.Account) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	// reload under lock
	fresh, err := m.Store.GetAccount(a.ID)
	if err != nil {
		return err
	}
	*a = *fresh

	skew := 2 * time.Minute
	if time.Now().UTC().Before(a.ExpiresAt.Add(-skew)) {
		return nil
	}
	if a.RefreshToken == "" {
		return nil
	}

	err = m.refresh(ctx, a)
	if errors.Is(err, store.ErrAuthRejected) {
		_ = m.Store.SetAuthError(a.ID, err.Error())
	}
	return err
}

func (m *Manager) refresh(ctx context.Context, a *store.Account) error {
	switch a.Provider {
	case store.ProviderClaude:
		tok, err := claude.Refresh(ctx, a.RefreshToken)
		if err != nil {
			return err
		}
		return m.Store.UpdateAccountTokens(a.ID, tok.AccessToken, tok.RefreshToken, a.IDToken, tok.ExpiresAt, "", "")
	case store.ProviderCodex:
		tok, err := codex.Refresh(ctx, a.RefreshToken)
		if err != nil {
			return err
		}
		return m.Store.UpdateAccountTokens(a.ID, tok.AccessToken, tok.RefreshToken, tok.IDToken, tok.ExpiresAt, tok.Email, tok.AccountID)
	default:
		return nil
	}
}
