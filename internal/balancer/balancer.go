package balancer

import (
	"context"
	"fmt"
	"math"
	"math/rand"
	"sort"
	"sync"
	"time"

	"github.com/tsulatsitamim/tama-router/internal/routing"
	"github.com/tsulatsitamim/tama-router/internal/store"
)

type TokenManager interface {
	EnsureFresh(ctx context.Context, a *store.Account) error
}

type Balancer struct {
	Store   *store.Store
	Tokens  TokenManager
	Routing *routing.Config // strategy source; nil means usage-based
	mu      sync.Mutex

	statsMu  sync.Mutex
	inflight map[string]int
	latency  map[string]float64 // EWMA of time-to-first-byte, ms
}

// Pick returns the best available account for provider under the configured strategy,
// skipping ids in exclude (accounts already tried for this request).
func (b *Balancer) Pick(ctx context.Context, provider store.Provider, exclude map[string]bool) (*store.Account, error) {
	b.mu.Lock()
	defer b.mu.Unlock()

	accounts, err := b.Store.ListAccountsByProvider(provider)
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	var candidates []*store.Account
	for _, a := range accounts {
		if a.Available(now) && !exclude[a.ID] {
			candidates = append(candidates, a)
		}
	}
	if len(candidates) == 0 {
		return nil, fmt.Errorf("no available %s accounts", provider)
	}
	b.order(candidates)

	for _, a := range candidates {
		if b.Tokens != nil {
			if err := b.Tokens.EnsureFresh(ctx, a); err != nil {
				continue
			}
			fresh, err := b.Store.GetAccount(a.ID)
			if err != nil {
				continue
			}
			a = fresh
		}
		return a, nil
	}
	return nil, fmt.Errorf("no usable %s accounts after token refresh", provider)
}

// order sorts candidates best-first; the score (quota left) breaks ties in every strategy.
func (b *Balancer) order(c []*store.Account) {
	strategy := routing.StrategyUsage
	if b.Routing != nil {
		strategy = b.Routing.Get().Strategy
	}
	byScore := func(i, j int) bool {
		si, sj := c[i].Score(), c[j].Score()
		if si == sj {
			return c[i].ID < c[j].ID
		}
		return si > sj
	}

	switch strategy {
	case routing.StrategyShuffle:
		// weighted random order (Efraimidis–Spirakis): key = u^(1/w), highest first
		keys := make(map[string]float64, len(c))
		for _, a := range c {
			keys[a.ID] = math.Pow(rand.Float64(), 1/math.Max(a.Score(), 1))
		}
		sort.SliceStable(c, func(i, j int) bool { return keys[c[i].ID] > keys[c[j].ID] })
	case routing.StrategyLeastBusy:
		inflight, _ := b.Stats()
		sort.SliceStable(c, func(i, j int) bool {
			if inflight[c[i].ID] != inflight[c[j].ID] {
				return inflight[c[i].ID] < inflight[c[j].ID]
			}
			return byScore(i, j)
		})
	case routing.StrategyLatency:
		_, latency := b.Stats()
		sort.SliceStable(c, func(i, j int) bool {
			li, lj := latency[c[i].ID], latency[c[j].ID]
			if li != lj {
				// accounts without samples go first so every account gets measured
				if li == 0 || lj == 0 {
					return li == 0
				}
				return li < lj
			}
			return byScore(i, j)
		})
	default:
		sort.SliceStable(c, byScore)
	}
}

// Begin counts a request in flight on account id; call the returned func exactly once when it ends.
func (b *Balancer) Begin(id string) func() {
	b.statsMu.Lock()
	if b.inflight == nil {
		b.inflight = map[string]int{}
	}
	b.inflight[id]++
	b.statsMu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			b.statsMu.Lock()
			if b.inflight[id]--; b.inflight[id] <= 0 {
				delete(b.inflight, id)
			}
			b.statsMu.Unlock()
		})
	}
}

// ObserveLatency records time-to-first-byte for latency-based routing.
func (b *Balancer) ObserveLatency(id string, d time.Duration) {
	ms := float64(d.Milliseconds())
	b.statsMu.Lock()
	defer b.statsMu.Unlock()
	if b.latency == nil {
		b.latency = map[string]float64{}
	}
	if old, ok := b.latency[id]; ok {
		ms = 0.3*ms + 0.7*old
	}
	b.latency[id] = math.Max(ms, 1)
}

// Stats returns copies of the in-flight counts and latency averages (ms) per account.
func (b *Balancer) Stats() (map[string]int, map[string]float64) {
	b.statsMu.Lock()
	defer b.statsMu.Unlock()
	in := make(map[string]int, len(b.inflight))
	for k, v := range b.inflight {
		in[k] = v
	}
	lat := make(map[string]float64, len(b.latency))
	for k, v := range b.latency {
		lat[k] = v
	}
	return in, lat
}

// MarkAuthFailed takes an account out of rotation until a refresh or quota poll succeeds again.
func (b *Balancer) MarkAuthFailed(id, reason string) {
	_ = b.Store.SetAuthError(id, reason)
}

func (b *Balancer) MarkRateLimited(id string, d time.Duration) {
	if d <= 0 {
		d = 5 * time.Minute
	}
	_ = b.Store.SetCooldown(id, time.Now().UTC().Add(d))
}
