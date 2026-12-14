package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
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

func TestLargeGroupRotation(t *testing.T) {
	r := aiPoolRoute{current: "current", nodes: []aiCandidate{{Name: "current"}}}
	for i := 0; i < 100; i++ {
		r.nodes = append(r.nodes, aiCandidate{Name: fmt.Sprint(i)})
	}
	var h aiPoolHealth
	now := time.Now()
	seen := map[string]bool{}
	for i := 0; i < 60; i++ {
		calls := 0
		choice := h.choose(r, now, func(name string) (int, bool) {
			calls++
			seen[name] = true
			if name == "99" {
				return 50, true
			}
			return 300, true
		})
		if calls > 3 {
			t.Fatal("exceeded round budget")
		}
		if choice != "" {
			if choice != "99" || len(seen) != 101 || len(h.history[choice]) < 3 {
				t.Fatal("premature switch")
			}
			return
		}
		now = now.Add(time.Minute)
	}
	t.Fatal("fast node never rechecked within sample window")
}

func TestPoolRanking(t *testing.T) {
	now := time.Now()
	r := aiPoolRoute{current: "a", nodes: []aiCandidate{{Name: "a"}, {Name: "b"}}}
	var h aiPoolHealth
	round := func(a, b int, want string) {
		t.Helper()
		got := h.choose(r, now, func(n string) (int, bool) {
			d := map[string]int{"a": a, "b": b}[n]
			return d, d >= 0
		})
		if got != want {
			t.Fatalf("delays %d/%d: got %q want %q", a, b, got, want)
		}
		now = now.Add(time.Minute)
	}
	round(300, 50, "")
	round(300, 50, "")
	round(300, 50, "b")
	r.current, h.route.current, h.switched = "b", "b", now
	for i := 0; i < 10; i++ {
		round(60, 500, "")
	}
	round(60, 500, "a")
	h.switched = now
	round(80, 0, "")
	round(80, 0, "")
	round(80, -1, "")
	round(80, 0, "")
	round(80, 0, "")
	round(-1, 0, "")
	round(80, 0, "a") // emergency bypasses cooldown, but only with fresh success
	r.target = "https://relay.example/"
	round(80, 0, "")
	now = now.Add(time.Hour)
	round(80, 0, "")
	r.nodes = r.nodes[:1]
	round(80, 0, "REJECT")
}

func TestPoolRotationAndStability(t *testing.T) {
	var h aiPoolHealth
	r := aiPoolRoute{current: "a", nodes: []aiCandidate{{Name: "a"}, {Name: "b"}, {Name: "c"}, {Name: "d"}}}
	seen := map[string]int{}
	now := time.Now()
	for i := 0; i < 12; i++ {
		choice := h.choose(r, now, func(name string) (int, bool) {
			seen[name]++
			switch name {
			case "b":
				return 180, true // marginally faster
			case "c":
				return 10 + 220*(seen[name]%2), true // fast mean, high jitter
			case "d":
				return 20 * (seen[name] % 2), true // fast but unreliable
			}
			return 200, true
		})
		if choice != "" {
			t.Fatalf("unstable switch: %s", choice)
		}
		now = now.Add(time.Minute)
	}
	if seen["a"] != 12 || seen["b"] != 8 || seen["c"] != 8 || seen["d"] != 8 {
		t.Fatal(seen)
	}
}
