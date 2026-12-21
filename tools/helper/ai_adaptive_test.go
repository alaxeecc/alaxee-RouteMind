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

// ---- Target status rejection never demotes a working exit ----

// A 401/403/429 from either signal is inconclusive: an anonymous probe cannot
// judge account access. It must not grow the explicit-failure streak, must not
// move the exit that carries the user's traffic, and must not enter the target
// score history. Only an explicit transport failure escalates.
func TestAdaptiveTargetRejectionKeepsExit(t *testing.T) {
	r := aiPoolRoute{current: "primary", target: "https://api.example/", lanes: 2, source: "learned",
		nodes: []aiCandidate{{Name: "primary", Type: "Http"}, {Name: "backup", Type: "Http"}}}
	var h aiPoolHealth
	now := time.Now()
	probe := func(_ context.Context, _ int, name string) aiResult {
		if name == "primary" {
			// The exit reaches the generic endpoint; the learned target answers
			// with a status the anonymous probe must not interpret (the URL
			// history reports a mismatch as known=false). The per-signal fields
			// mirror what checkPool sets after merging.
			res := mergeProbe(
				aiResult{known: true, delay: 20},
				aiResult{known: false, why: aiUnexpected},
			)
			res.knownGeneric, res.genericDelay = true, 20
			return res
		}
		return aiResult{known: true, knownGeneric: true, genericDelay: 40, delay: 40,
			knownTarget: true, targetDelay: 40}
	}
	for i := 0; i < 5; i++ {
		choice, _ := h.choose(context.Background(), r, now.Add(time.Duration(i)*time.Second), probe)
		if choice != "" {
			t.Fatalf("round %d: status rejection switched the exit: %q", i+1, choice)
		}
		if h.fails != 0 {
			t.Fatalf("round %d: status rejection grew the failure streak: %d", i+1, h.fails)
		}
	}
	primary := aiCandidate{Name: "primary", Type: "Http"}
	if got := h.score(primary).target; len(got) != 0 {
		t.Fatalf("status rejection entered the target score history: %+v", got)
	}
	if got := h.score(primary).generic; len(got) != 5 {
		t.Fatalf("generic passes were not scored: %+v", got)
	}
	for _, s := range h.score(primary).generic {
		if s.delay <= 0 {
			t.Fatalf("generic pass scored as a failure: %+v", h.score(primary).generic)
		}
	}
	// A real transport failure still escalates: aiFailStreak explicit failures
	// switch away, so the rejection rule above cannot hide a dead exit.
	transport := func(_ context.Context, _ int, name string) aiResult {
		if name == "primary" {
			return aiResult{known: true, knownGeneric: true, genericDelay: 0, delay: 0, why: "检测超时"}
		}
		return aiResult{known: true, knownGeneric: true, genericDelay: 40, delay: 40,
			knownTarget: true, targetDelay: 40}
	}
	var switched string
	for i := 0; i < aiFailStreak; i++ {
		now = now.Add(time.Second)
		switched, _ = h.choose(context.Background(), r, now, transport)
	}
	if switched != "backup" {
		t.Fatalf("explicit transport failures no longer switch: %q", switched)
	}
}

// A candidate that passes the generic endpoint but is rejected by the target
// cannot replace the current exit: the target is the only signal that says the
// candidate reaches the destination this pool is configured for. Its generic
// pass is still scored, its target rejection is not, and a candidate that
// passes the target becomes selectable again.
func TestAdaptiveTargetRejectedCandidateNotSelected(t *testing.T) {
	r := aiPoolRoute{current: "primary", target: "https://example.com/", lanes: 4, source: "manual",
		nodes: []aiCandidate{{Name: "primary", Type: "Http"}, {Name: "openai", Type: "Http"}, {Name: "backup", Type: "Http"}}}
	var h aiPoolHealth
	now := time.Now()
	backupPass := false
	probe := func(_ context.Context, _ int, name string) aiResult {
		switch name {
		case "primary":
			res := mergeProbe(
				aiResult{known: true, delay: 0, why: "检测超时"},
				aiResult{known: true, delay: 0, why: "检测超时"},
			)
			res.knownGeneric, res.genericDelay = true, 0
			return res
		case "openai":
			res := mergeProbe(
				aiResult{known: true, delay: 20},
				aiResult{known: false, why: aiUnexpected},
			)
			res.knownGeneric, res.genericDelay = true, 20
			return res
		default:
			if !backupPass {
				return mergeProbe(
					aiResult{known: false, why: aiUnexpected},
					aiResult{known: false, why: aiUnexpected},
				)
			}
			res := mergeProbe(
				aiResult{known: true, delay: 30},
				aiResult{known: true, delay: 30},
			)
			res.knownGeneric, res.genericDelay = true, 30
			res.knownTarget, res.targetDelay = true, 30
			return res
		}
	}
	for i := 1; i <= aiFailStreak; i++ {
		choice, _ := h.choose(context.Background(), r, now.Add(time.Duration(i)*time.Second), probe)
		if choice != "" {
			t.Fatalf("round %d: target-rejected candidate was selected: %q", i, choice)
		}
		if h.fails != i {
			t.Fatalf("round %d: explicit failure streak %d, want %d", i, h.fails, i)
		}
	}
	openai := aiCandidate{Name: "openai", Type: "Http"}
	if scores := h.score(openai); len(scores.target) != 0 || len(scores.generic) != aiFailStreak {
		t.Fatalf("target-rejected candidate scores: %+v", scores)
	}
	for _, s := range h.score(openai).generic {
		if s.delay != 20 {
			t.Fatalf("generic pass mis-scored: %+v", h.score(openai).generic)
		}
	}
	backupPass = true
	choice, _ := h.choose(context.Background(), r, now.Add(time.Duration(aiFailStreak+1)*time.Second), probe)
	if choice != "backup" {
		t.Fatalf("target-verified candidate was not selected: %q", choice)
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

// Merge precedence between the generic and the learned-target signal: a known
// target verdict must never be erased by a missing generic result, while a
// generic failure is still decisive when the target is unknown.
func TestAdaptiveMergeProbePrecedence(t *testing.T) {
	// No target: generic failure is decisive.
	merge := mergeProbe(
		aiResult{known: true, knownGeneric: true, genericDelay: 0},
		aiResult{},
	)
	if !merge.known || merge.delay != 0 {
		t.Fatalf("generic failure must be explicit: %+v", merge)
	}

	// Target failure overrides an unknown generic result.
	merge = mergeProbe(
		aiResult{knownGeneric: false},
		aiResult{known: true, knownTarget: true, delay: 0},
	)
	if !merge.known || merge.delay != 0 {
		t.Fatalf("target failure must survive unknown generic: %+v", merge)
	}

	// Generic failure survives an unknown target result.
	merge = mergeProbe(
		aiResult{known: true, knownGeneric: true, genericDelay: 0},
		aiResult{},
	)
	if !merge.known || merge.delay != 0 {
		t.Fatalf("generic failure must survive unknown target: %+v", merge)
	}

	// When both are known and the target passes, the target delay wins even
	// if the generic probe failed.
	merge = mergeProbe(
		aiResult{known: true, knownGeneric: true, genericDelay: 0},
		aiResult{known: true, knownTarget: true, delay: 20},
	)
	if !merge.known || merge.delay != 20 {
		t.Fatalf("target pass must override generic failure: %+v", merge)
	}

	// A generic pass with a target status rejection: the generic delay stays
	// available for scoring, but the merged verdict is not a pass and the
	// rejection is attributed to the target signal only.
	merge = mergeProbe(
		aiResult{known: true, delay: 20},
		aiResult{known: false, why: aiUnexpected},
	)
	if merge.passed() {
		t.Fatalf("target-rejected candidate passed: %+v", merge)
	}
	if merge.knownGeneric || merge.genericRejected || !merge.targetRejected || merge.knownTarget {
		t.Fatalf("target rejection mis-attributed: %+v", merge)
	}
}

// A generic-only failure is a real candidate failure and lowers its rate; a
// status mismatch is inconclusive and must not enter the generic history.
func TestAdaptiveGenericFailureRecordedAndRejectionSkipped(t *testing.T) {
	var h aiPoolHealth
	now := time.Now()
	id := aiCandidate{Name: "a", Type: "Http"}

	// Explicit generic failure: delay 0 is a transport failure and is recorded.
	h.recordResult(id, now, aiResult{known: true, knownGeneric: true, genericDelay: 0})
	if len(h.score(id).generic) != 1 || h.score(id).generic[0].delay != 0 {
		t.Fatalf("explicit generic failure not recorded: %+v", h.score(id).generic)
	}
	if q := quality(h.score(id).generic); q.good != 0 {
		t.Fatalf("delay 0 should not be a good sample: %+v", q)
	}

	// Inconclusive status mismatch: must not enter either history.
	h.recordResult(id, now.Add(time.Second), aiResult{
		known: true, knownGeneric: true, genericDelay: 0,
		genericRejected: true, why: aiUnexpected,
	})
	if len(h.score(id).generic) != 1 {
		t.Fatalf("unexpected status must not add generic sample: %+v", h.score(id).generic)
	}
}

// A status rejection must break an in-progress failure streak: the same round
// sequence as the Windows integration fixture (fail, fail, 401/403/429) must
// keep the current exit and reset the streak, then three explicit failures
// still switch.
func TestAdaptiveStatusRejectionBreaksFailureStreak(t *testing.T) {
	r := aiPoolRoute{current: "primary", target: "https://api.example/", lanes: 2, source: "learned",
		nodes: []aiCandidate{{Name: "primary", Type: "Http"}, {Name: "backup", Type: "Http"}}}
	var h aiPoolHealth
	now := time.Now()
	round := func(primary aiResult) string {
		choice, _ := h.choose(context.Background(), r, now, func(_ context.Context, _ int, name string) aiResult {
			if name == "primary" {
				return primary
			}
			return aiResult{known: true, delay: 40, knownGeneric: true, genericDelay: 40}
		})
		now = now.Add(time.Second)
		return choice
	}
	fail := aiResult{known: true, delay: 0, knownGeneric: true, genericDelay: 0, why: "检测超时"}
	// Both signals rejected the anonymous probe: merged result stays unknown.
	reject := aiResult{known: false, why: aiUnexpected}
	for i := 1; i <= 2; i++ {
		if choice := round(fail); choice != "" || h.fails != i {
			t.Fatalf("failure %d: choice %q fails %d", i, choice, h.fails)
		}
	}
	if choice := round(reject); choice != "" || h.fails != 0 {
		t.Fatalf("status rejection must break the streak: choice %q fails %d", choice, h.fails)
	}
	for i := 1; i <= aiFailStreak; i++ {
		choice := round(fail)
		if i < aiFailStreak && choice != "" {
			t.Fatalf("switched too early at failure %d: %q", i, choice)
		}
		if i == aiFailStreak && choice != "backup" {
			t.Fatalf("third explicit failure did not switch: %q", choice)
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
	if h.fails != 0 {
		t.Fatalf("anonymous rejection grew the failure streak: %d", h.fails)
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
