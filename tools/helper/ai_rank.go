package main

import (
	"context"
	"math"
	"slices"
	"time"
)

// Adaptive routing thresholds. Every duration and count that drives a switch
// lives here so the hysteresis policy can be reviewed in one place.
const (
	aiFailStreak = 3 // consecutive explicit probe failures before a demotion

	aiSampleAge  = 30 * time.Minute // generic/target samples expire individually
	aiMaxSamples = 12               // bounded ring per node per signal

	aiGenericWeight = 3 // generic reachability votes: work without a learned target
	aiTargetWeight  = 2 // learned target votes: extra signal, never the only one

	aiFlowStall    = 12 * time.Second // uploaded new connection with no download for this long is stalled
	aiFlowFailures = 2                // distinct stalled new connections before an exit is demoted
	aiFlowWindow   = 3 * time.Minute  // metadata-only evidence expires outside this window

	aiRecoveryPasses = 2               // consecutive clean rounds before a retired exit can return
	aiProbeGap       = 2 * time.Minute // a round gap this long drops target-only observations
)

// A single probe observation. Delay zero is an explicit transport failure;
// an unknown result is not recorded at all.
type aiSample struct {
	at    time.Time
	delay int
}

// Generic and target observations are kept apart. A target change or a long
// interruption only resets the target side, so the pool keeps its generic
// ranking and a first-use or new-domain probe never starts from zero.
type aiNodeScore struct {
	id      aiCandidate // identity at the time of the samples; a replacement resets
	generic []aiSample
	target  []aiSample
	passes  int // consecutive passing rounds while retired
}

func recordSample(xs []aiSample, now time.Time, delay int) []aiSample {
	xs = append(xs, aiSample{now, delay})
	for len(xs) > aiMaxSamples || now.Sub(xs[0].at) > aiSampleAge {
		xs = xs[1:]
	}
	return xs
}

type aiQuality struct {
	rate, cost float64
	good       int
}

func quality(samples []aiSample) aiQuality {
	var sum, squares float64
	var good int
	for _, s := range samples {
		if s.delay > 0 {
			d := float64(s.delay)
			sum += d
			squares += d * d
			good++
		}
	}
	if good == 0 {
		return aiQuality{}
	}
	mean := sum / float64(good)
	jitter := math.Sqrt(max(0, squares/float64(good)-mean*mean))
	return aiQuality{float64(good) / float64(len(samples)), mean + jitter, good}
}

// Combine generic and target signals into one comparable score. Each signal
// keeps its own success rate so a small target sample cannot erase generic
// history, and a generic failure cannot be hidden by a lucky target probe.
func combinedQuality(generic, target []aiSample) aiQuality {
	g, t := quality(generic), quality(target)
	if len(generic) == 0 && len(target) == 0 {
		return aiQuality{}
	}
	w := float64(aiGenericWeight*len(generic) + aiTargetWeight*len(target))
	rate := (g.rate*float64(aiGenericWeight*len(generic)) + t.rate*float64(aiTargetWeight*len(target))) / w
	cost := g.cost
	if len(generic) == 0 {
		cost = t.cost
	} else if len(target) > 0 {
		cost = (g.cost*float64(aiGenericWeight) + t.cost*float64(aiTargetWeight)) / float64(aiGenericWeight+aiTargetWeight)
	}
	return aiQuality{rate, cost, g.good + t.good}
}

// One probe round for one node. The generic fields describe the always-run
// generic HTTPS endpoint; the target fields describe the learned-target probe
// and stay zero when no target was applicable. Combined results are merged
// with mergeProbe so a unit-test callback that only sets delay/known still
// behaves as a single-signal probe.
type aiResult struct {
	delay       int
	known       bool
	why         string
	knownTarget bool
	targetDelay int
	// Per-signal fields. Zero with the flag false means "no known result".
	knownGeneric  bool
	genericDelay  int
	knownTransfer bool // a neutral anonymous check passed; never scored
	// Status mismatches are inconclusive observations. Keep them out of the
	// score history even when the other signal produced a decisive verdict.
	genericRejected bool
	targetRejected  bool
}

func (r aiResult) passed() bool {
	// A target rejection is inconclusive for scoring, but it is not a pass
	// either: a candidate the target refuses anonymously cannot be confirmed
	// for that destination, so it is never selected over the current exit.
	return r.known && r.delay > 0 && r.why != aiUnexpected && !r.targetRejected
}

// mergeProbe folds the generic and the target result into the round's
// combined verdict. A target failure is decisive; an unexpected HTTP status
// on either signal is inconclusive and never counts as a transport failure.
func mergeProbe(g, t aiResult) aiResult {
	m := aiResult{
		delay: g.delay, known: g.known, why: g.why,
		knownTarget: t.known, targetDelay: t.delay,
		genericRejected: g.why == aiUnexpected,
		// A status mismatch from the URL history arrives as known=false, so the
		// rejection is identified by its reason, not by the known flag.
		targetRejected: t.why == aiUnexpected,
	}
	if !t.known {
		return m
	}
	targetPass, targetFail := t.delay > 0, t.delay == 0
	switch {
	case targetFail:
		m.delay, m.known, m.why = 0, true, t.why
	case g.known && g.delay == 0 && !targetPass:
		m.delay, m.known = 0, true
	case targetPass:
		m.delay, m.known, m.why = t.delay, true, ""
	case t.why == aiUnexpected:
		m.known, m.why = false, aiUnexpected
	}
	return m
}

type aiProbeFunc func(context.Context, int, string) aiResult

// Traffic evidence read from connection metadata at the start of a round.
// Each exit keeps a sliding count of distinct stalled new connections and of
// progressing downloads inside aiFlowWindow; positive transfers offset
// occasional failures so one blip cannot poison an exit forever.
type aiFlowEvidence struct {
	at    time.Time
	fails int
	good  int
}

func (e aiFlowEvidence) expired(now time.Time) bool {
	return !e.at.IsZero() && now.Sub(e.at) > aiFlowWindow
}

// Effective demotion votes after subtracting positive evidence.
func (e aiFlowEvidence) votes() int { return max(0, e.fails-e.good) }

type aiPoolHealth struct {
	route   aiPoolRoute
	history map[string][]aiSample // generic samples; kept for report compatibility
	scores  map[string]*aiNodeScore
	cursor  int
	fails   int
	last    time.Time
	hinted  time.Time
	started time.Time
	target  string // target whose observations are in scores[].target
	flow    map[string]aiFlowEvidence

	// hysteresis
	lastChoice string // exit we switched away from; needs sustained evidence to return
	unhealthy  bool
}

func (h *aiPoolHealth) score(id aiCandidate) *aiNodeScore {
	if h.scores == nil {
		h.scores = make(map[string]*aiNodeScore)
	}
	s := h.scores[id.Name]
	if s == nil || s.id != id {
		// A renamed or replaced node never inherits an old judgement.
		s = &aiNodeScore{id: id}
		h.scores[id.Name] = s
	}
	return s
}

// prune drops scores of nodes that left the pool. Generic scores survive
// target changes, pool churn and short interruptions; only the target side is
// reset when the learned target itself changes.
func (h *aiPoolHealth) prune(r aiPoolRoute) {
	if h.scores == nil {
		return
	}
	keep := make(map[string]bool, len(r.nodes))
	for _, id := range r.nodes {
		keep[id.Name] = true
	}
	for name := range h.scores {
		if !keep[name] {
			delete(h.scores, name)
			delete(h.history, name)
		}
	}
}

// Target changes keep every generic score; only target observations are reset.
func (h *aiPoolHealth) setTarget(target string) {
	if h.target == target {
		return
	}
	h.target = target
	for _, s := range h.scores {
		s.target = nil
	}
}

// A gap longer than two minutes drops target observations (they may describe a
// different session) but leaves generic scores and retired-exit history intact.
func (h *aiPoolHealth) gap(now time.Time) {
	if !h.last.IsZero() && now.Sub(h.last) > aiProbeGap {
		for _, s := range h.scores {
			s.target = nil
		}
	}
}

func (h *aiPoolHealth) record(id aiCandidate, now time.Time, delay int, target bool) {
	s := h.score(id)
	if target {
		s.target = recordSample(s.target, now, delay)
		return
	}
	s.generic = recordSample(s.generic, now, delay)
	if h.history == nil {
		h.history = make(map[string][]aiSample)
	}
	h.history[id.Name] = s.generic
}

// recordResult stores the structured per-signal results of one round. A
// callback that only fills delay/known counts as a generic sample. The
// provisional neutral check is never scored: it says nothing about the target.
func (h *aiPoolHealth) recordResult(id aiCandidate, now time.Time, res aiResult) {
	if res.knownTransfer {
		// Provisional neutral check: accepted for selection, never scored.
		return
	}
	// Status mismatches (aiUnexpected) are inconclusive: do not store them in the
	// success history. For real transport failures, delay==0 must be recorded so
	// success-rate can degrade over time.
	if res.knownGeneric && !res.genericRejected {
		h.record(id, now, res.genericDelay, false)
	} else if !res.genericRejected && res.known && res.why != aiUnexpected {
		h.record(id, now, res.delay, false)
	}
	if res.knownTarget && !res.targetRejected {
		h.record(id, now, res.targetDelay, true)
	}
}

// reportFlow records metadata-only evidence for an exit. The caller has
// already verified the dedicated-listener identity and node membership.
func (h *aiPoolHealth) reportFlow(name string, at time.Time, stalled bool, count int) {
	if name == "" || count <= 0 {
		return
	}
	if h.flow == nil {
		h.flow = make(map[string]aiFlowEvidence)
	}
	e := h.flow[name]
	if e.expired(at) {
		e = aiFlowEvidence{}
	}
	e.at = at
	if stalled {
		// A fresh stall streak starts over: earlier positive transfers must not
		// hide a burst of new-connection failures on the same exit.
		e.fails += count
		e.good = 0
	} else {
		e.good += count
	}
	h.flow[name] = e
}

// clearFlow drops evidence for an exit, e.g. after switching to it.
func (h *aiPoolHealth) clearFlow(name string) {
	if h.flow != nil {
		delete(h.flow, name)
	}
}

// flowDemoted reports whether the exit's traffic evidence demotes it now.
func (h *aiPoolHealth) flowDemoted(name string, now time.Time) bool {
	e := h.flow[name]
	return !e.expired(now) && e.votes() >= aiFlowFailures
}

// Probe the whole pool: every node is rotated across the available lanes, and
// the current node is always checked. The callback decides which URL a lane
// uses; the generic score never depends on a learned target.
func (h *aiPoolHealth) sweep(ctx context.Context, r aiPoolRoute, now time.Time, probe aiProbeFunc) (aiResult, map[string]aiResult, bool) {
	total := len(r.nodes)
	if total == 0 {
		return aiResult{}, nil, false
	}
	results := make(map[string]aiResult, total)
	lanes := max(1, r.lanes)
	// Each lane owns one hidden selector. A lane is reused only after its
	// worker has finished, so no two probes share the same channel.
	freeLanes := make([]int, lanes)
	for i := range freeLanes {
		freeLanes[i] = i
	}
	type answer struct {
		name string
		lane int
		res  aiResult
	}
	done := make(chan answer, total)
	inflight := 0
	remaining := total - 1 // every candidate except the current exit
	if !slices.ContainsFunc(r.nodes, func(id aiCandidate) bool { return id.Name == r.current }) {
		remaining = total
	}
	// advance dispatches the next candidate, skipping the current node.
	advance := func() {
		for remaining > 0 && len(freeLanes) > 0 && ctx.Err() == nil {
			pick := h.cursor % total
			name := r.nodes[pick].Name
			h.cursor = (pick + 1) % total
			if name == r.current {
				continue
			}
			remaining--
			lane := freeLanes[0]
			freeLanes = freeLanes[1:]
			inflight++
			go func(lane int, node string) {
				done <- answer{node, lane, probe(ctx, lane, node)}
			}(lane, name)
		}
	}
	// Check the current exit first in lane zero. The cursor persists across
	// rounds so the candidate rotation covers the whole pool over time.
	current := aiResult{why: "当前节点不在候选池"}
	if slices.ContainsFunc(r.nodes, func(id aiCandidate) bool { return id.Name == r.current }) {
		current = probe(ctx, 0, r.current)
		results[r.current] = current
		h.recordResult(h.idOf(r, r.current), now, current)
	}
	advance()
	for inflight > 0 {
		select {
		case a := <-done:
			inflight--
			freeLanes = append(freeLanes, a.lane)
			results[a.name] = a.res
			h.recordResult(h.idOf(r, a.name), now, a.res)
			advance()
		case <-ctx.Done():
			// Collect any results that already arrived before returning.
			for {
				select {
				case a := <-done:
					inflight--
					results[a.name] = a.res
					h.recordResult(h.idOf(r, a.name), now, a.res)
				default:
					return current, results, false
				}
			}
		}
	}
	return current, results, true
}

// idOf resolves a node name back to its full identity for scoring.
func (h *aiPoolHealth) idOf(r aiPoolRoute, name string) aiCandidate {
	for _, id := range r.nodes {
		if id.Name == name {
			return id
		}
	}
	return aiCandidate{Name: name}
}

// Cold start: cover as many candidates as the lanes allow in this round and
// return the first passing one. The cursor keeps the sweep advancing on later
// rounds, so a hint or a slow node cannot starve the rest of the pool.
func (h *aiPoolHealth) coldStart(ctx context.Context, r aiPoolRoute, now time.Time, probe aiProbeFunc) (string, aiResult) {
	if len(r.nodes) == 0 {
		return "", aiResult{why: "当前节点池不可用"}
	}
	if r.prefer != "" && h.cursor == 0 {
		last := probe(ctx, 0, r.prefer)
		if last.passed() {
			h.recordResult(h.idOf(r, r.prefer), now, last)
			return r.prefer, last
		}
	}
	_, results, _ := h.sweep(ctx, r, now, probe)
	// Prefer a node that passed this round, then fall back to accumulated scores.
	var best string
	var q aiQuality
	for name, res := range results {
		if !res.passed() {
			continue
		}
		candidate := combinedQuality(h.score(h.idOf(r, name)).generic, h.score(h.idOf(r, name)).target)
		if best == "" || candidate.rate > q.rate || (candidate.rate == q.rate &&
			(candidate.good > q.good || (candidate.good == q.good && candidate.cost < q.cost))) {
			best, q = name, candidate
		}
	}
	if best != "" {
		return best, results[best]
	}
	if r.smart != "" {
		return "", aiResult{why: "本轮没有通过联网检测的地区合格节点"}
	}
	for _, id := range r.nodes {
		candidate := combinedQuality(h.score(id).generic, h.score(id).target)
		if candidate.rate == 0 {
			continue
		}
		if best == "" || candidate.rate > q.rate || (candidate.rate == q.rate &&
			(candidate.good > q.good || (candidate.good == q.good && candidate.cost < q.cost))) {
			best, q = id.Name, candidate
		}
	}
	return best, aiResult{delay: int(q.cost), known: best != ""}
}

// choose is the single decision point for a round. A healthy exit is never
// traded for a marginally faster one: a move happens only when the current
// exit accumulated the probe failure streak or its live-traffic evidence
// demotes it, and a retired exit returns only after sustained passes.
// Scores are bound to node identity and survive route, target and source
// changes; only an interrupted or rolled-back clock forces a partial reset.
func (h *aiPoolHealth) choose(ctx context.Context, r aiPoolRoute, now time.Time, probe aiProbeFunc) (string, aiResult) {
	if now.Before(h.last) || (!h.last.IsZero() && now.Sub(h.last) > aiProbeGap) {
		// Clock rollback or a gap longer than two minutes: drop streak and
		// traffic state, keep identity-bound generic scores.
		h.fails, h.unhealthy = 0, false
		h.flow = nil
		h.lastChoice = ""
	}
	if h.started.IsZero() {
		h.started = now
	}
	h.gap(now)
	h.route = r
	h.setTarget(r.target)
	h.prune(r)
	if len(r.nodes) == 0 {
		if r.current != "REJECT" {
			return "REJECT", aiResult{why: "当前节点池不可用"}
		}
		return "", aiResult{why: "当前节点池不可用"}
	}
	if r.current == "REJECT" {
		name, result := h.coldStart(ctx, r, now, probe)
		h.last = now
		return name, result
	}
	if !slices.ContainsFunc(r.nodes, func(id aiCandidate) bool { return id.Name == r.current }) {
		return "REJECT", aiResult{why: "当前节点已失效或被排除"}
	}
	current, round, ok := h.sweep(ctx, r, now, probe)
	h.last = now
	if !ok {
		return "", current
	}
	// Only an explicit transport failure grows the streak. A status mismatch
	// (aiUnexpected) is inconclusive: an anonymous probe cannot tell a dead exit
	// from an endpoint that rejects anonymous requests, so it breaks the streak
	// instead of demoting the exit that is carrying the user's traffic.
	if current.known && current.delay == 0 && current.why != aiUnexpected {
		h.fails++
	} else {
		h.fails = 0
	}
	h.unhealthy = h.fails >= aiFailStreak || h.flowDemoted(r.current, now)
	choice := ""
	var q aiQuality
	// Hysteresis applies to nodes that were previously retired: they must pass
	// consecutive rounds before they can return. Fresh candidates need no wait.
	switchedAway := h.lastChoice != "" && h.lastChoice != r.current
	for _, id := range r.nodes {
		if id.Name == r.current {
			continue
		}
		s := h.score(id)
		res, probed := round[id.Name]
		if !probed || !res.passed() {
			s.passes = 0
			continue
		}
		s.passes++
		if switchedAway && id.Name == h.lastChoice && s.passes < aiRecoveryPasses {
			continue
		}
		if !h.unhealthy {
			continue
		}
		candidate := combinedQuality(s.generic, s.target)
		if choice == "" || candidate.rate > q.rate || (candidate.rate == q.rate &&
			(candidate.good > q.good || (candidate.good == q.good && candidate.cost < q.cost))) {
			choice, q = id.Name, candidate
		}
	}
	if choice != "" {
		h.lastChoice = r.current
		h.fails, h.unhealthy = 0, false
		h.clearFlow(choice)
	}
	return choice, current
}
