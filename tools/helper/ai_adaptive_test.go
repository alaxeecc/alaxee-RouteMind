package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// ---- Generic scoring without a learned target ----

func TestAdaptiveGenericScoreWithoutTarget(t *testing.T) {
	r := aiPoolRoute{current: "REJECT", lanes: 4, target: "https://target.example/"}
	for i := 0; i < 8; i++ {
		r.nodes = append(r.nodes, aiCandidate{Name: fmt.Sprintf("n%d", i), Provider: "p", Type: "Http"})
	}
	var h aiPoolHealth
	var mu sync.Mutex
	probes := map[string]int{}
	got, _ := h.choose(context.Background(), r, time.Now(), func(_ context.Context, _ int, name string) aiResult {
		mu.Lock()
		probes[name]++
		mu.Unlock()
		// Only n5 answers the generic probe; nothing knows the target yet.
		if name == "n5" {
			return aiResult{delay: 30, known: true, knownGeneric: true, genericDelay: 30}
		}
		return aiResult{known: true, knownGeneric: true, genericDelay: 0}
	})
	if got != "n5" {
		t.Fatalf("generic score must select an exit without a target: %q", got)
	}
	mu.Lock()
	n := len(probes)
	mu.Unlock()
	if n != len(r.nodes) {
		t.Fatalf("full pool not probed: %d/%d", n, len(r.nodes))
	}
}

// ---- Target change and gap preserve generic history ----

func TestAdaptiveTargetChangePreservesGenericScore(t *testing.T) {
	r := aiPoolRoute{current: "a", target: "https://old.example/", lanes: 2,
		nodes: []aiCandidate{{Name: "a", Type: "Http"}, {Name: "b", Type: "Http"}}}
	idA, idB := r.nodes[0], r.nodes[1]
	var h aiPoolHealth
	now := time.Now()
	probe := func(delay int) aiProbeFunc {
		return func(_ context.Context, _ int, name string) aiResult {
			if name == "a" {
				return aiResult{delay: delay, known: true}
			}
			return aiResult{delay: 20, known: true, knownTarget: true, targetDelay: 20}
		}
	}
	// Learn generic scores on both nodes.
	for i := 0; i < 4; i++ {
		h.choose(context.Background(), r, now, probe(10))
		now = now.Add(time.Second)
	}
	before := len(h.score(idB).generic)
	beforeTarget := len(h.score(idB).target)
	if before == 0 || beforeTarget == 0 {
		t.Fatalf("missing history: generic %d target %d", before, beforeTarget)
	}
	// Target changes: only target samples are cleared; generic survives.
	r.target = "https://new.example/"
	h.choose(context.Background(), r, now, probe(10))
	if got := len(h.score(idB).generic); got < before {
		t.Fatalf("target change cleared generic history: %d -> %d", before, got)
	}
	if got := len(h.score(idB).target); got != 1 {
		t.Fatalf("target change kept old target samples: %d", got)
	}
	// Gap over two minutes also keeps generic history (only target drops).
	now = now.Add(3 * time.Minute)
	h.choose(context.Background(), r, now, probe(10))
	if got := len(h.score(idB).generic); got == 0 {
		t.Fatal("long gap cleared generic history")
	}
	if got := len(h.score(idA).generic); got == 0 {
		t.Fatal("long gap cleared generic history of the current exit")
	}
	// A new identity (same name, different provider/type) never inherits scores.
	r.nodes[1] = aiCandidate{Name: "b", Provider: "replacement", Type: "Http"}
	replaced := r.nodes[1]
	h.choose(context.Background(), r, now, probe(10))
	if got := len(h.score(replaced).generic); got != 1 {
		t.Fatalf("replacement inherited old generic score: %d", got)
	}
}

// ---- Target status rejection keeps the explicit-failure streak ----

func TestAdaptiveTargetRejectionStreakSwitches(t *testing.T) {
	r := aiPoolRoute{current: "primary", target: "https://api.example/", lanes: 2, source: "learned",
		nodes: []aiCandidate{{Name: "primary", Type: "Http"}, {Name: "backup", Type: "Http"}}}
	var h aiPoolHealth
	now := time.Now()
	// The generic endpoint and the candidate always answer. A 401/403/429 on
	// the learned target is a decisive current-exit failure, never a positive
	// vote for any candidate.
	probe := func(_ context.Context, _ int, name string) aiResult {
		if name == "primary" {
			return mergeProbe(
				aiResult{knownGeneric: true, genericDelay: 20},
				aiResult{known: true, knownTarget: true, targetDelay: 0, why: aiUnexpected},
			)
		}
		return aiResult{knownGeneric: true, genericDelay: 40, knownTarget: true, targetDelay: 40, delay: 40, known: true, why: ""}
	}
	for i, want := range []string{"", "", "backup"} {
		choice, _ := h.choose(context.Background(), r, now.Add(time.Duration(i)*time.Second), probe)
		if choice != want {
			t.Fatalf("round %d: got %q, want %q", i+1, choice, want)
		}
		if i < 2 && h.fails != i+1 {
			t.Fatalf("round %d: status rejection broke the streak: %d", i+1, h.fails)
		}
	}
	for _, s := range h.score(aiCandidate{Name: "backup", Type: "Http"}).generic {
		if s.delay <= 0 {
			t.Fatal("candidate was scored as a failure: delay 0")
		}
	}
	if len(h.score(aiCandidate{Name: "primary", Type: "Http"}).generic) != 0 {
		t.Fatal("status rejection entered the generic score history")
	}
	if len(h.score(aiCandidate{Name: "primary", Type: "Http"}).target) != 0 {
		t.Fatal("status rejection entered the target score history")
	}
}

func TestAdaptiveGenericRejectionNeverScoresCandidate(t *testing.T) {
	r := aiPoolRoute{current: "REJECT", target: "https://api.example/", lanes: 2,
		nodes: []aiCandidate{{Name: "a", Type: "Http"}, {Name: "b", Type: "Http"}}}
	var h aiPoolHealth
	choice, _ := h.choose(context.Background(), r, time.Now(), func(_ context.Context, _ int, name string) aiResult {
		return aiResult{knownGeneric: true, genericDelay: 0, why: aiUnexpected, genericRejected: true}
	})
	if choice != "" {
		t.Fatalf("generic status rejection endorsed a candidate: %q", choice)
	}
	for _, id := range r.nodes {
		if len(h.score(id).generic) != 0 || len(h.score(id).target) != 0 {
			t.Fatal("inconclusive status rejection entered the score history")
		}
	}
}

// ---- Traffic failure triggers fast switch ----

func TestAdaptiveTrafficFailureSwitches(t *testing.T) {
	r := aiPoolRoute{current: "bad", target: "https://api.example/", lanes: 2,
		nodes: []aiCandidate{{Name: "bad", Type: "Http"}, {Name: "good", Type: "Http"}}}
	var h aiPoolHealth
	now := time.Now()
	// Two distinct stalled new connections on the current exit.
	h.reportFlow("bad", now, true, 2)
	choice, _ := h.choose(context.Background(), r, now, func(_ context.Context, _ int, name string) aiResult {
		if name == "bad" {
			return aiResult{delay: 500, known: true, knownGeneric: true, genericDelay: 500} // generic probe still answers
		}
		return aiResult{delay: 20, known: true, knownGeneric: true, genericDelay: 20}
	})
	if choice != "good" {
		t.Fatalf("stalled new connections must demote the exit immediately: %q", choice)
	}
}

// End-to-end through the metadata learner: stalled new connections demote an
// exit whose probes still pass.
func TestAdaptiveTrafficEvidenceDemotesHealthyExit(t *testing.T) {
	const svc = "RM-Magpie-OpenAI"
	old := aiTargets
	aiTargets = map[string]string{svc: "https://api.openai.com/"}
	defer func() { aiTargets = old }()
	now := time.Now()
	e := testEngine(t, now)
	e.now = func() time.Time { return now }
	px := testTargetInventory()
	e.learning.bind(nil, px, now)
	// Two new connections that upload but never download.
	a, b := relayConnection(now), relayConnection(now)
	a.ID, b.ID = "stall-a", "stall-b"
	a.Download, b.Download = 0, 0
	for i := 0; i <= 13; i++ {
		e.learning.observe(now.Add(time.Duration(i)*time.Second), []ConnInfo{a, b})
	}
	now = now.Add(13 * time.Second)
	r, _ := e.effectivePool(px, svc)
	r.current = "leaf"
	var h aiPoolHealth
	e.feedFlowEvidence(svc, r, &h)
	choice, _ := h.choose(context.Background(), r, now, func(_ context.Context, _ int, name string) aiResult {
		return aiResult{delay: 30, known: true, knownGeneric: true, genericDelay: 30}
	})
	if choice != "other" {
		t.Fatalf("traffic evidence did not demote the exit: %q", choice)
	}
}

// Positive traffic evidence offsets occasional failures instead of accumulating.
func TestAdaptivePositiveTrafficOffsetsFailure(t *testing.T) {
	var h aiPoolHealth
	now := time.Now()
	h.reportFlow("leaf", now, true, 1)
	h.reportFlow("leaf", now.Add(time.Second), false, 1)
	if h.flowDemoted("leaf", now.Add(time.Second)) {
		t.Fatal("positive transfer did not offset an occasional failure")
	}
	// Without positive evidence the same failure plus another demotes.
	h.reportFlow("leaf", now.Add(2*time.Second), true, 1)
	if !h.flowDemoted("leaf", now.Add(2*time.Second)) {
		t.Fatal("two unoffset failures must demote")
	}
	// Evidence expires outside the window.
	if h.flowDemoted("leaf", now.Add(2*time.Second+aiFlowWindow+time.Second)) {
		t.Fatal("stale traffic evidence still demotes")
	}
}

// ---- Normal short requests and idle connections are not misjudged ----

func TestAdaptiveNormalTrafficNotStalled(t *testing.T) {
	const svc = "RM-Magpie-OpenAI"
	now := time.Now()
	e := testEngine(t, now)
	e.now = func() time.Time { return now }
	px := testTargetInventory()
	e.learning.bind(nil, px, now)
	// Normal short request: response already received, connection closes.
	c := relayConnection(now)
	c.ID = "short"
	c.Download = 2048
	e.learning.observe(now, []ConnInfo{c})
	now = now.Add(time.Second)
	e.learning.observe(now, []ConnInfo{}) // closed after the response
	if e.learning.flowStalls("leaf") >= aiFlowFailures {
		t.Fatal("normal short request treated as stalled")
	}
	// Normal short request that completes between two snapshots: seen with
	// zero download once, gone at the next snapshot, but the response had
	// arrived (download would have grown) — only connections still waiting
	// past aiFlowStall or vanishing before any response count.
	c2 := relayConnection(now)
	c2.ID = "short-2"
	c2.Download = 0
	e.learning.observe(now, []ConnInfo{c2})
	now = now.Add(time.Second)
	e.learning.observe(now, []ConnInfo{}) // closed with no response observed
	if e.learning.flowStalls("leaf") >= aiFlowFailures {
		t.Fatal("short request vanished once must not count immediately")
	}
	// Idle keep-alive: same connection, no new bytes, no upload growth.
	idle := relayConnection(now)
	idle.ID = "keepalive"
	idle.Download = 4096
	e.learning.observe(now, []ConnInfo{idle})
	for i := 0; i < 30; i++ {
		now = now.Add(time.Second)
		e.learning.observe(now, []ConnInfo{idle})
	}
	if e.learning.flowStalls("leaf") >= aiFlowFailures {
		t.Fatal("idle keep-alive treated as stalled")
	}
}

func TestAdaptiveStalledConnectionDetected(t *testing.T) {
	const svc = "RM-Magpie-OpenAI"
	now := time.Now()
	e := testEngine(t, now)
	e.now = func() time.Time { return now }
	px := testTargetInventory()
	e.learning.bind(nil, px, now)
	// Two new connections that upload but never download.
	a, b := relayConnection(now), relayConnection(now)
	a.ID, b.ID = "stall-a", "stall-b"
	a.Download, b.Download = 0, 0
	for i := 0; i <= 13; i++ {
		e.learning.observe(now.Add(time.Duration(i)*time.Second), []ConnInfo{a, b})
	}
	if e.learning.flowStalls("leaf") < aiFlowFailures {
		t.Fatal("stalled new connections not detected")
	}
}

// ---- In-flight connections are not closed or blocked ----

func TestAdaptiveInFlightNotBlocked(t *testing.T) {
	const svc = "RM-Magpie-OpenAI"
	old := aiTargets
	aiTargets = map[string]string{svc: "https://api.openai.com/"}
	defer func() { aiTargets = old }()
	now := time.Now()
	e := testEngine(t, now)
	e.now = func() time.Time { return now }

	// An in-flight transfer is active on the current exit ("leaf"): its
	// download keeps growing across snapshots.
	active := relayConnection(now.Add(-time.Second))
	active.ID = "inflight"
	active.Download = 4096
	e.learning.bind(nil, testTargetInventory(), now.Add(-time.Second))
	e.learning.observe(now.Add(-time.Second), []ConnInfo{active})
	active.Download = 8192
	e.learning.observe(now, []ConnInfo{active})
	r, _ := e.effectivePool(testTargetInventory(), svc)
	r.source, r.current = "learned", "leaf"
	var h aiPoolHealth
	// Mirror checkPool: probe noise on the current exit is neutralized while a
	// recent transfer is in flight and no stall evidence exists.
	round := func() string {
		now = now.Add(time.Second)
		active.Download += 4096
		e.learning.observe(now, []ConnInfo{active})
		res := aiResult{delay: 0, known: true, knownGeneric: true, genericDelay: 0}
		if res.known && !res.passed() && !h.flowDemoted(r.current, now) && e.recentAITransfer(svc, r) {
			res = aiResult{why: "检测失败，但专线仍在接收数据"}
		}
		choice, _ := h.choose(context.Background(), r, now, func(_ context.Context, _ int, name string) aiResult {
			if name == "leaf" {
				return res
			}
			return aiResult{delay: 20, known: true, knownGeneric: true, genericDelay: 20}
		})
		return choice
	}
	// More rounds than the failure streak: the in-flight transfer keeps the
	// exit in place instead of churning on probe noise alone.
	for i := 0; i < 4; i++ {
		if choice := round(); choice != "" {
			t.Fatalf("round %d: in-flight transfer did not protect the current exit: %q", i, choice)
		}
	}
	if h.fails != 0 {
		t.Fatalf("protected rounds still accumulated probe failures: %d", h.fails)
	}
	// A confirmed live exit still earns protection from anonymous target
	// rejection noise, while a new stalled connection overrides it.
	e.learning.mu.Lock()
	x := e.learning.services[svc]
	x.confirmed = true
	x.origin = "https://example.com/"
	x.exit = e.learning.inventory[aiMember{svc, "leaf"}]
	x.seen = now
	e.learning.services[svc] = x
	e.learning.mu.Unlock()
	roundWithRes := func(res aiResult) string {
		now = now.Add(time.Second)
		active.Download += 4096
		e.learning.observe(now, []ConnInfo{active})
		if res.known && !res.passed() && !h.flowDemoted(r.current, now) && e.recentAITransfer(svc, r) &&
			!e.observedExit(svc, r, r.current) {
			res = aiResult{why: "检测失败，但专线仍在接收数据"}
		}
		choice, _ := h.choose(context.Background(), r, now, func(_ context.Context, _ int, name string) aiResult {
			if name == "leaf" {
				return res
			}
			return aiResult{delay: 20, known: true, knownGeneric: true, genericDelay: 20}
		})
		return choice
	}
	rejected := aiResult{known: true, delay: 0, why: aiUnexpected}
	if choice := roundWithRes(rejected); choice != "" {
		t.Fatalf("confirmed live exit lost in-flight protection: %q", choice)
	}
	if h.fails != 1 {
		t.Fatalf("confirmed live exit did not accumulate the rejection: %d", h.fails)
	}
	h.reportFlow("leaf", now, true, 2)
	if choice := roundWithRes(rejected); choice != "other" {
		t.Fatalf("in-flight transfer blocked a necessary switch: %q", choice)
	}
	// The old connection is still in the snapshot (routing never closes it).
	if !e.recentAITransfer(svc, r) {
		t.Fatal("in-flight connection was disturbed")
	}
}

// ---- Old node recovery with hysteresis ----

func TestAdaptiveRecoveryHysteresis(t *testing.T) {
	r := aiPoolRoute{current: "good", target: "https://api.example/", lanes: 2,
		nodes: []aiCandidate{{Name: "good", Type: "Http"}, {Name: "recovered", Type: "Http"}}}
	var h aiPoolHealth
	now := time.Now()
	// Simulate a switch away from "recovered" to "good".
	h.lastChoice = "recovered"
	h.fails = 1
	probe := func(_ context.Context, _ int, name string) aiResult {
		if name == "good" {
			return aiResult{delay: 0, known: true} // current failing
		}
		return aiResult{delay: 20, known: true}
	}
	// First round: recovered passes but has only 1 pass; no switch.
	choice, _ := h.choose(context.Background(), r, now, probe)
	if choice != "" {
		t.Fatalf("recovered node returned too early: %q", choice)
	}
	// Second round: 2 consecutive passes; switch allowed.
	now = now.Add(time.Minute)
	choice, _ = h.choose(context.Background(), r, now, probe)
	if choice != "recovered" {
		t.Fatalf("recovered node did not return after sustained passes: %q", choice)
	}
	// A healthy current node is never traded for a faster candidate.
	r.current = "good"
	var h2 aiPoolHealth
	for i := 0; i < 5; i++ {
		choice, _ = h2.choose(context.Background(), r, now.Add(time.Duration(i)*time.Minute), func(_ context.Context, _ int, name string) aiResult {
			if name == "good" {
				return aiResult{delay: 500, known: true}
			}
			return aiResult{delay: 10, known: true}
		})
		if choice != "" {
			t.Fatalf("healthy current node traded for a faster one: %q", choice)
		}
	}
}

// ---- Pool unavailable reason ----

func TestAdaptivePoolUnavailable(t *testing.T) {
	const svc = "RM-Magpie-OpenAI"
	slot := ProxyInfo{Type: "Selector", Hidden: true, All: []string{"REJECT"}, Now: "REJECT"}
	outer := ProxyInfo{Type: "Selector", All: []string{svc + aiAuto}, Now: svc + aiAuto}
	px := map[string]ProxyInfo{
		svc: outer, svc + aiAuto: slot, svc + aiProbe: slot,
		svc + "-v3": {Type: "Selector", Hidden: true, All: []string{"REJECT"}},
	}
	r := aiPoolRoute{current: "REJECT", lanes: 4, source: "default"}
	var h aiPoolHealth
	_, res := h.choose(context.Background(), r, time.Now(), func(context.Context, int, string) aiResult {
		t.Fatal("no probes should run on an empty pool")
		return aiResult{}
	})
	if !strings.Contains(res.why, "不可用") {
		t.Fatalf("missing pool-unavailable reason: %q", res.why)
	}
	// A non-empty pool with no passing node keeps the least-bad exit and
	// reports why instead of pretending a switch succeeded.
	r = aiPoolRoute{current: "a", lanes: 1, source: "default",
		nodes: []aiCandidate{{Name: "a", Type: "Http"}, {Name: "b", Type: "Http"}}}
	var h2 aiPoolHealth
	choice, cur := h2.choose(context.Background(), r, time.Now(), func(_ context.Context, _ int, name string) aiResult {
		return aiResult{delay: 0, known: true}
	})
	if choice != "" || !cur.known || cur.delay != 0 {
		t.Fatalf("all-unavailable pool must keep current exit: choice %q result %+v", choice, cur)
	}
	_ = px
}

// ---- Privacy and boundary negatives ----

func TestAdaptiveBoundaryNegatives(t *testing.T) {
	const svc = "RM-Magpie-OpenAI"
	now := time.Now()
	e := testEngine(t, now)
	e.now = func() time.Time { return now }
	px := testTargetInventory()
	e.learning.bind(nil, px, now)

	// Ordinary inbound must not produce traffic evidence.
	c := relayConnection(now)
	c.Upload = 2048
	c.Download = 0
	c.Metadata.InboundName = "rm-browser"
	e.learning.observe(now, []ConnInfo{c})
	c.Metadata.InboundName = "rm-race0"
	e.learning.observe(now, []ConnInfo{c})
	// Wrong dedicated listener for this service is rejected by the host check.
	c.Metadata.InboundName = "rm-magpie-claude"
	c.Metadata.Host = "127.0.0.1"
	e.learning.observe(now, []ConnInfo{c})
	// Connection not on the pool's inventory is ignored.
	c2 := relayConnection(now)
	c2.Chains[0] = "outside"
	c2.Metadata.InboundName = "rm-magpie-openai"
	c2.Download = 0
	e.learning.observe(now, []ConnInfo{c})
	if e.learning.flowStalls("leaf") >= aiFlowFailures {
		t.Fatal("non-dedicated inbound produced flow evidence")
	}

	// Manual pin must remain unchanged.
	outer := px[svc]
	outer.Now = "leaf"
	px[svc] = outer
	if r, ok := e.effectivePool(px, svc); ok {
		t.Fatalf("manual pin was changed: %+v", r)
	}
	outer.Now = svc + aiAuto
	px[svc] = outer

	// Node identity change must not inherit generic scores.
	var h aiPoolHealth
	id := aiCandidate{Name: "leaf", Provider: "feed", Type: "Http"}
	h.record(id, now, 10, false)
	if len(h.score(id).generic) != 1 {
		t.Fatal("score not recorded")
	}
	replacement := aiCandidate{Name: "leaf", Provider: "replacement", Type: "Http"}
	r := aiPoolRoute{current: "other", nodes: []aiCandidate{{Name: "other", Type: "Http"}, replacement}}
	h.choose(context.Background(), r, now, func(_ context.Context, _ int, name string) aiResult {
		return aiResult{delay: 50, known: true, knownGeneric: true, genericDelay: 50}
	})
	if got := len(h.score(replacement).generic); got != 1 {
		t.Fatalf("replacement inherited old generic score: %d", got)
	}
}

func TestAdaptiveGenericEndpointsDefined(t *testing.T) {
	cfg := DefaultConfig()
	if len(cfg.aiGenericProbes) < 2 {
		t.Fatal("need at least two independent generic probe endpoints")
	}
	for _, p := range cfg.aiGenericProbes {
		if !strings.HasPrefix(p.url, "https://") {
			t.Fatalf("generic probe must be HTTPS: %s", p.url)
		}
	}
}

// ---- Report schema stays privacy-safe ----

func TestAdaptiveReportSchema(t *testing.T) {
	e := testEngine(t, time.Now())
	path := filepath.Join(e.cfg.DataDir, "RM-Magpie-OpenAI.probe.json")
	e.writePoolFile(path, aiReport{"default", time.Now().Unix(), "abc", "当前节点池不可用", 0, 4})
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var report map[string]any
	if err := json.Unmarshal(data, &report); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"source", "at", "route", "reason", "fails", "lanes"} {
		if _, ok := report[key]; !ok {
			t.Fatalf("missing report field: %s", key)
		}
	}
	for _, v := range report {
		if s, ok := v.(string); ok && strings.Contains(s, "api.example") {
			t.Fatal("raw target leaked into report")
		}
	}
}
