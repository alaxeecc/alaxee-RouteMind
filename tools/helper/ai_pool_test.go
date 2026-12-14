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

// A cold group has nothing usable. The first exit that answers must be taken
// at once, inside a bounded sweep, so the outage lasts seconds, not an hour.
func TestPoolColdStart(t *testing.T) {
	var nodes []aiCandidate
	for i := 0; i < 40; i++ {
		nodes = append(nodes, aiCandidate{Name: fmt.Sprintf("n%d", i)})
	}
	r := aiPoolRoute{current: "REJECT", nodes: nodes}
	var h aiPoolHealth
	probed := 0
	got := h.choose(r, time.Now(), time.Minute, func(name string) (int, bool) {
		probed++
		return 80, name == "n20"
	})
	if got != "n20" || probed != 21 {
		t.Fatalf("cold start picked %q after %d probes", got, probed)
	}
	if probed > aiColdTests {
		t.Fatal("cold sweep ignored its limit")
	}
	r.prefer = "n39"
	probed = 0
	first := ""
	got = h.choose(r, time.Now(), time.Minute, func(name string) (int, bool) {
		if first == "" {
			first = name
		}
		probed++
		return 80, name == "n39"
	})
	if first != "n39" || got != "n39" || probed != 1 {
		t.Fatalf("remembered exit not tried first: %q %q %d", first, got, probed)
	}
}

// A working exit stays until it actually fails. A large latency win alone is
// not a reason to move traffic in the middle of a session.
func TestPoolSticky(t *testing.T) {
	now := time.Now()
	r := aiPoolRoute{current: "a", nodes: []aiCandidate{{Name: "a"}, {Name: "b"}}}
	var h aiPoolHealth
	fast := "b"
	probe := func(name string) (int, bool) {
		if name == fast {
			return 60, true
		}
		return 500, true
	}
	for i := 0; i < 3; i++ {
		h.choose(r, now, time.Minute, probe)
		now = now.Add(time.Minute)
	}
	if got := h.choose(r, now, time.Minute, probe); got != "b" {
		t.Fatalf("first large gain never won: %q", got)
	}
	r.current, h.route.current, h.switched = "b", "b", now
	fast = "a" // the new exit degrades, the old one looks better again
	for i := 1; i <= 29; i++ {
		now = now.Add(time.Minute)
		if got := h.choose(r, now, time.Minute, probe); got != "" {
			t.Fatalf("moved the exit %d minutes into the quiet window: %q", i, got)
		}
	}
	now = now.Add(2 * time.Minute)
	if got := h.choose(r, now, time.Minute, probe); got != "a" {
		t.Fatalf("never reconsidered after the quiet window: %q", got)
	}
}

// Three explicit failures may leave immediately, but only to a node that
// passes in the same round. Blips and unknown results must not count.
func TestPoolEmergency(t *testing.T) {
	now := time.Now()
	r := aiPoolRoute{current: "a", nodes: []aiCandidate{{Name: "a"}, {Name: "b"}}}
	var h aiPoolHealth
	round := func(a, b int, want string) {
		t.Helper()
		got := h.choose(r, now, time.Minute, func(name string) (int, bool) {
			d := map[string]int{"a": a, "b": b}[name]
			return d, d >= 0
		})
		if got != want {
			t.Fatalf("delays %d/%d: got %q want %q", a, b, got, want)
		}
		now = now.Add(time.Minute)
	}
	round(0, 0, "")
	round(0, 0, "")
	round(80, 0, "") // a success breaks the streak
	round(0, 0, "")
	round(0, 0, "")
	round(0, 0, "")
	round(0, 80, "b")
	r.current, h.route.current = "b", "b"
	r.nodes = r.nodes[:1]
	round(80, 0, "REJECT")
}

func TestLargeGroupRotation(t *testing.T) {
	r := aiPoolRoute{current: "current", nodes: []aiCandidate{{Name: "current"}}}
	for i := 0; i < 100; i++ {
		r.nodes = append(r.nodes, aiCandidate{Name: fmt.Sprint(i)})
	}
	var h aiPoolHealth
	now := time.Now()
	for i := 0; i < 60; i++ {
		calls := 0
		choice := h.choose(r, now, time.Minute, func(name string) (int, bool) {
			calls++
			if name == "99" {
				return 50, true
			}
			return 300, true
		})
		if calls > aiWarmTests+1 {
			t.Fatalf("exceeded round budget: %d", calls)
		}
		if choice != "" {
			if choice != "99" || len(h.history[choice]) < 3 {
				t.Fatalf("premature switch to %q with %d samples", choice, len(h.history[choice]))
			}
			return
		}
		now = now.Add(time.Minute)
	}
	t.Fatal("fast node never rechecked within sample window")
}

func TestPoolRotationAndStability(t *testing.T) {
	var h aiPoolHealth
	r := aiPoolRoute{current: "a", nodes: []aiCandidate{{Name: "a"}, {Name: "b"}, {Name: "c"}, {Name: "d"}}}
	seen := map[string]int{}
	now := time.Now()
	for i := 0; i < 12; i++ {
		choice := h.choose(r, now, time.Minute, func(name string) (int, bool) {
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
