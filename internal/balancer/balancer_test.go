package balancer

import (
	"testing"
	"time"

	"github.com/tsulatsitamim/tama-router/internal/routing"
	"github.com/tsulatsitamim/tama-router/internal/store"
)

func acct(id string, used float64) *store.Account {
	return &store.Account{ID: id, FiveHourUsed: &used, SevenDayUsed: &used, Enabled: true}
}

func ids(c []*store.Account) string {
	s := ""
	for _, a := range c {
		s += a.ID
	}
	return s
}

func withStrategy(t *testing.T, name string) *Balancer {
	t.Helper()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	cfg, err := routing.Load(st)
	if err != nil {
		t.Fatal(err)
	}
	s := cfg.Get()
	s.Strategy = name
	if err := cfg.Save(s); err != nil {
		t.Fatal(err)
	}
	return &Balancer{Store: st, Routing: cfg}
}

func TestOrderStrategies(t *testing.T) {
	// a has most quota left, c least
	list := func() []*store.Account { return []*store.Account{acct("c", 80), acct("a", 10), acct("b", 50)} }

	b := withStrategy(t, routing.StrategyUsage)
	c := list()
	b.order(c)
	if ids(c) != "abc" {
		t.Errorf("usage-based: %s", ids(c))
	}

	b = withStrategy(t, routing.StrategyLeastBusy)
	doneA := b.Begin("a")
	b.Begin("b")
	c = list()
	b.order(c)
	if ids(c) != "cab" { // c idle; a and b busy, a wins on quota
		t.Errorf("least-busy: %s", ids(c))
	}
	doneA()
	doneA() // second call is a no-op
	if in, _ := b.Stats(); in["a"] != 0 || in["b"] != 1 {
		t.Errorf("in-flight counts: %v", in)
	}

	b = withStrategy(t, routing.StrategyLatency)
	b.ObserveLatency("a", 900*time.Millisecond)
	b.ObserveLatency("b", 200*time.Millisecond)
	c = list()
	b.order(c)
	if ids(c) != "cba" { // c unmeasured goes first, then fastest
		t.Errorf("latency-based: %s", ids(c))
	}

	b = withStrategy(t, routing.StrategyShuffle)
	firsts := map[string]int{}
	for i := 0; i < 2000; i++ {
		c = list()
		b.order(c)
		firsts[c[0].ID]++
	}
	if !(firsts["a"] > firsts["b"] && firsts["b"] > firsts["c"]) || firsts["c"] == 0 {
		t.Errorf("simple-shuffle should favour quota but still spread: %v", firsts)
	}
}
