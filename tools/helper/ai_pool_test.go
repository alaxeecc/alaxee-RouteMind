package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

func saveTestPool(t *testing.T, e *Engine, group string, cfg aiPoolConfig) {
	t.Helper()
	data, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(e.cfg.DataDir, group+".json"), data, 0600); err != nil {
		t.Fatal(err)
	}
}

func TestPoolEligibility(t *testing.T) {
	const g = "RM-Magpie-OpenAI"
	e := testEngine(t, time.Now())
	cfg := aiPoolConfig{Nodes: []aiCandidate{{"a", "feed", "Http"}}, Target: "https://relay.example/"}
	saveTestPool(t, e, g, cfg)
	if e.poolConfig(g).Target != cfg.Target {
		t.Fatal("valid relay rejected")
	}
	for _, bad := range []string{"http://relay.example/", "https://relay.example/v1", "https://u@relay.example/", "https://relay.example/?key=x", "https://127.0.0.1/", "https://host.local/"} {
		saveTestPool(t, e, g, aiPoolConfig{Nodes: cfg.Nodes, Target: bad})
		if len(e.poolConfig(g).Nodes) != 0 {
			t.Fatal("invalid target enabled probing")
		}
	}
	slot := ProxyInfo{Type: "Selector", Hidden: true, All: []string{"REJECT", "a", "b"}, Now: "REJECT"}
	outer := ProxyInfo{Type: "Selector", All: []string{g + aiAuto, "a", "b"}, Now: g + aiAuto}
	px := map[string]ProxyInfo{
		g: outer, g + aiAuto: slot, g + aiProbe: slot,
		g + "-v2": {Type: "Selector", Hidden: true, All: []string{"REJECT"}},
		"a":       {Name: "a", Provider: "feed", Type: "Http"},
		"b":       {Name: "b", Type: "Http"},
	}
	if r, ok := poolRoute(px, g, cfg); !ok || len(r.nodes) != 1 || r.nodes[0].Name != "a" {
		t.Fatal("pool must only include approved provider leaf")
	}
	for _, node := range []ProxyInfo{{}, {Name: "a", Provider: "other", Type: "Http"}, {Name: "a", Provider: "feed", Type: "Smart"}} {
		px["a"] = node
		if r, _ := poolRoute(px, g, cfg); len(r.nodes) != 0 {
			t.Fatal("ambiguous, changed or non-leaf node admitted")
		}
	}
	outer.Now = "b"
	px[g] = outer
	if _, ok := poolRoute(px, g, cfg); ok {
		t.Fatal("manual pin managed")
	}
	outer.Now = g + aiAuto
	px[g] = outer
	delete(px, g+aiProbe)
	if _, ok := poolRoute(px, g, cfg); ok {
		t.Fatal("missing isolation slot")
	}
}

func TestGroupAuto(t *testing.T) {
	const g = "RM-Magpie-OpenAI"
	e := testEngine(t, time.Now())
	cfg := e.poolConfig(g)
	if cfg.Target != aiTargets[g] || cfg.Target == "" {
		t.Fatal("missing settings must use the default target")
	}
	members := []string{"a", "feed", "dup", "group", "DIRECT", "a"}
	slot := ProxyInfo{Type: "Selector", Hidden: true, All: append([]string{"REJECT"}, members...), Now: "REJECT"}
	outer := ProxyInfo{Type: "Selector", All: append([]string{g + aiAuto}, members...), Now: g + aiAuto}
	px := map[string]ProxyInfo{
		g: outer, g + aiAuto: slot, g + aiProbe: slot,
		g + "-v3": {Type: "Selector", Hidden: true, All: []string{"REJECT"}},
		"a":       {Name: "a", Type: "Http"},
		"feed":    {Name: "feed", Provider: "source", Type: "Http"},
		"dup":     {},
		"group":   {Name: "group", Type: "Smart"},
		"outside": {Name: "outside", Type: "Http"},
	}
	r, ok := poolRoute(px, g, cfg)
	if !ok || len(r.nodes) != 2 || r.nodes[0].Name != "a" || r.nodes[1].Provider != "source" {
		t.Fatalf("bad automatic membership: %+v", r)
	}
	if r.lanes != 1 {
		t.Fatal("legacy v3 must use a single lane")
	}
	for i := 1; i < 4; i++ {
		px[probeSlot(g, i)] = slot
	}
	cfg.Excluded = []aiCandidate{{"feed", "source", "Http"}}
	if filtered, valid := poolRoute(px, g, cfg); !valid || filtered.lanes != 4 || len(filtered.nodes) != 1 || filtered.nodes[0].Name != "a" {
		t.Fatalf("bad filtered route: %+v", filtered)
	}
	cfg.Excluded = nil
	r, _ = poolRoute(px, g, cfg)
	saveTestPool(t, e, g, aiPoolConfig{Nodes: make([]aiCandidate, 13), Target: "https://relay.example/"})
	if got := e.poolConfig(g); got.Target != "https://relay.example/" || len(got.Nodes) != 0 {
		t.Fatal("legacy approvals must not affect v3 target")
	}
	cfg.Nodes = []aiCandidate{{"outside", "", "Http"}}
	if again, ok := poolRoute(px, g, cfg); !ok || !r.equal(again) {
		t.Fatal("v2 settings changed automatic membership")
	}
	px["feed"] = ProxyInfo{Name: "feed", Provider: "replacement", Type: "Http"}
	if fresh, _ := poolRoute(px, g, cfg); r.equal(fresh) {
		t.Fatal("reused stale provider samples")
	}
	if invalid, _ := poolRoute(px, g, aiPoolConfig{}); len(invalid.nodes) != 0 {
		t.Fatal("invalid target permitted probes")
	}
	outer.Now = "feed"
	px[g] = outer
	if _, ok := poolRoute(px, g, cfg); ok {
		t.Fatal("manual pin managed")
	}
}

// A restart must reuse the exit that worked, without trusting it blindly.
func TestPoolHint(t *testing.T) {
	const g = "RM-Magpie-OpenAI"
	e := testEngine(t, time.Now())
	if got := e.poolHint(g); got != (aiCandidate{}) {
		t.Fatalf("missing hint used: %+v", got)
	}
	want := aiCandidate{"a", "feed", "Http"}
	e.saveHint(g, want)
	if got := e.poolHint(g); got != want {
		t.Fatalf("hint not restored: %+v", got)
	}
	if err := os.WriteFile(filepath.Join(e.cfg.DataDir, g+".hint.json"), []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	if got := e.poolHint(g); got != (aiCandidate{}) {
		t.Fatal("damaged hint used")
	}
	e.saveHint(g, want)
	clock := time.Now().Add(8 * 24 * time.Hour)
	e.now = func() time.Time { return clock }
	if got := e.poolHint(g); got != (aiCandidate{}) {
		t.Fatal("stale hint used")
	}
	if entries, err := os.ReadDir(e.cfg.DataDir); err != nil || len(entries) != 1 {
		t.Fatalf("hint writes left temporary files: %v %v", entries, err)
	}
}

func TestPoolColdStart(t *testing.T) {
	r := aiPoolRoute{current: "REJECT", lanes: 1}
	for i := 0; i < 40; i++ {
		r.nodes = append(r.nodes, aiCandidate{Name: fmt.Sprintf("n%d", i)})
	}
	var h aiPoolHealth
	count := 0
	ctx := context.Background()
	got, _ := h.choose(ctx, r, time.Now(), func(_ context.Context, _ int, name string) aiResult {
		count++
		return aiResult{delay: 80, known: name == "n20"}
	})
	if got != "n20" || count != 21 {
		t.Fatalf("cold start: %q after %d probes", got, count)
	}
	h = aiPoolHealth{}
	r.prefer = "n39"
	count = 0
	got, _ = h.choose(ctx, r, time.Now(), func(_ context.Context, _ int, name string) aiResult {
		count++
		return aiResult{delay: 80, known: name == "n39"}
	})
	if got != r.prefer || count != 1 {
		t.Fatalf("hint not verified first: %q after %d probes", got, count)
	}
	h = aiPoolHealth{}
	count = 0
	for i := 0; i < 2; i++ {
		got, _ = h.choose(ctx, r, time.Now(), func(_ context.Context, _ int, name string) aiResult {
			count++
			return aiResult{delay: 80, known: name == "n38"}
		})
		if i == 0 && (got != "" || count != aiColdTests) {
			t.Fatalf("unbounded sweep: %d %q", count, got)
		}
	}
	if got != "n38" {
		t.Fatal("failed hint or cursor starved later nodes")
	}
}

func TestParallelColdStart(t *testing.T) {
	r := aiPoolRoute{current: "REJECT", lanes: 4, nodes: []aiCandidate{{Name: "a"}, {Name: "b"}, {Name: "c"}, {Name: "d"}}}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	var h aiPoolHealth
	var started, stopped atomic.Int32
	ready := make(chan struct{})
	got, _ := h.choose(ctx, r, time.Now(), func(call context.Context, lane int, name string) aiResult {
		if name != r.nodes[lane].Name {
			t.Error("probe shared a lane")
		}
		if started.Add(1) == 4 {
			close(ready)
		}
		if name == "d" {
			select {
			case <-ready:
				return aiResult{delay: 40, known: true}
			case <-call.Done():
				return aiResult{}
			}
		}
		<-call.Done()
		stopped.Add(1)
		return aiResult{}
	})
	if got != "d" || stopped.Load() != 3 || ctx.Err() != nil {
		t.Fatalf("parallel first success or cancellation failed: %q, %d", got, stopped.Load())
	}
}

func TestPoolEmergency(t *testing.T) {
	now := time.Now()
	r := aiPoolRoute{current: "a", nodes: []aiCandidate{{Name: "a"}, {Name: "b"}, {Name: "c"}}}
	var h aiPoolHealth
	round := func(a, b, c int, want string) {
		t.Helper()
		got, _ := h.choose(context.Background(), r, now, func(_ context.Context, _ int, name string) aiResult {
			d := map[string]int{"a": a, "b": b, "c": c}[name]
			return aiResult{delay: d, known: d >= 0}
		})
		if got != want {
			t.Fatalf("delays %d/%d/%d: got %q want %q", a, b, c, got, want)
		}
		now = now.Add(time.Minute)
	}
	for i := 0; i < 65; i++ {
		round(500, 80, 10, "") // no latency-driven moves, even after an hour
	}
	round(0, 80, 0, "")
	round(0, 80, 0, "")
	round(-1, 80, 0, "") // unknown interrupts a streak
	round(0, 80, 0, "")
	round(0, 80, 0, "")
	round(0, 0, -1, "") // neither passed in this round
	round(0, 80, 10, "b") // success rate beats latency
	r.current, h.route.current = "b", "b"
	r.nodes = r.nodes[:1]
	round(80, 0, 0, "REJECT")
}

func TestLargeGroupRotation(t *testing.T) {
	r := aiPoolRoute{current: "current", nodes: []aiCandidate{{Name: "current"}}, prefer: "0"}
	for i := 0; i < 100; i++ {
		r.nodes = append(r.nodes, aiCandidate{Name: fmt.Sprint(i)})
	}
	var h aiPoolHealth
	now := time.Now()
	seen := map[string]int{}
	for i := 0; i < 100; i++ {
		calls := 0
		choice, _ := h.choose(context.Background(), r, now, func(_ context.Context, _ int, name string) aiResult {
			calls++
			seen[name]++
			if name == "current" {
				return aiResult{delay: 500, known: true}
			}
			return aiResult{delay: 10, known: true}
		})
		if choice != "" || calls != aiWarmTests+1 {
			t.Fatalf("unexpected choice %q or probe count %d", choice, calls)
		}
		now = now.Add(time.Minute)
	}
	if len(seen) != 101 || seen["current"] != 100 {
		t.Fatal("incomplete rotation", seen)
	}
	for name, count := range seen {
		if name != "current" && count != 2 {
			t.Fatal("uneven rotation", seen)
		}
	}
}
