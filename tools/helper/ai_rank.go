package main

import (
	"context"
	"math"
	"slices"
	"sync"
	"time"
)

const (
	aiWarmTests  = 2
	aiColdTests  = 24
	aiFailStreak = 3
	aiSampleAge  = 30 * time.Minute
)

type aiSample struct {
	at    time.Time
	delay int // zero is an explicit transport failure, not an unknown result
}

type aiPoolHealth struct {
	route   aiPoolRoute
	history map[string][]aiSample
	cursor  int
	fails   int
	last    time.Time
	hinted  time.Time
	started time.Time
}

func (h *aiPoolHealth) record(name string, now time.Time, delay int) {
	xs := append(h.history[name], aiSample{now, delay})
	for len(xs) > 8 || now.Sub(xs[0].at) > aiSampleAge {
		xs = xs[1:]
	}
	h.history[name] = xs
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

type aiResult struct {
	delay int
	known bool
	why   string
}

func (r aiResult) passed() bool { return r.known && r.delay > 0 }

type aiProbeFunc func(context.Context, int, string) aiResult

// Each lane owns one hidden selector. Only the coordinator advances the cursor,
// and only for probes actually dispatched. No worker survives into the next round.
func (h *aiPoolHealth) coldStart(ctx context.Context, r aiPoolRoute, probe aiProbeFunc) (string, aiResult) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	var workers sync.WaitGroup
	defer workers.Wait()
	defer cancel()
	limit := min(aiColdTests, len(r.nodes))
	var last aiResult
	if r.prefer != "" && h.cursor == 0 && ctx.Err() == nil {
		last = probe(ctx, 0, r.prefer)
		if last.passed() {
			return r.prefer, last
		}
		limit--
	} else {
		r.prefer = ""
	}
	type answer struct {
		lane   int
		name   string
		result aiResult
	}
	results := make(chan answer, r.lanes)
	pending := 0
	dispatch := func(lane int) {
		if limit <= 0 || ctx.Err() != nil {
			return
		}
		name := r.nodes[h.cursor].Name
		h.cursor = (h.cursor + 1) % len(r.nodes)
		if name == r.prefer {
			name = r.nodes[h.cursor].Name
			h.cursor = (h.cursor + 1) % len(r.nodes)
		}
		limit--
		pending++
		workers.Add(1)
		go func() {
			defer workers.Done()
			results <- answer{lane, name, probe(ctx, lane, name)}
		}()
	}
	for i := 0; i < r.lanes; i++ {
		dispatch(i)
	}
	for pending > 0 {
		select {
		case <-ctx.Done():
			return "", aiResult{why: "首轮检测时间已到"}
		case a := <-results:
			pending--
			last = a.result
			if last.passed() {
				return a.name, last
			}
			dispatch(a.lane)
		}
	}
	return "", last
}

// Never trade a healthy exit for a faster one. Compare recent success rate,
// then successful samples and latency jitter, only when replacing a failed exit.
func (h *aiPoolHealth) choose(ctx context.Context, r aiPoolRoute, now time.Time, probe aiProbeFunc) (string, aiResult) {
	if !r.equal(h.route) || now.Before(h.last) || now.Sub(h.last) > 2*time.Minute {
		*h = aiPoolHealth{route: r, history: make(map[string][]aiSample), started: now}
	}
	h.last = now
	if r.current == "REJECT" {
		name, result := h.coldStart(ctx, r, probe)
		if name != "" && result.why != aiProvisional {
			h.record(name, now, result.delay)
		}
		return name, result
	}
	if !slices.ContainsFunc(r.nodes, func(id aiCandidate) bool { return id.Name == r.current }) {
		return "REJECT", aiResult{why: "当前节点已失效或被排除"}
	}
	current := probe(ctx, 0, r.current)
	if current.known {
		h.record(r.current, now, current.delay)
	}
	if current.known && current.delay == 0 {
		h.fails++
	} else {
		h.fails = 0
	}
	var best string
	var q aiQuality
	for i, tested := 0, 0; i < len(r.nodes) && tested < aiWarmTests && ctx.Err() == nil; i++ {
		name := r.nodes[h.cursor].Name
		h.cursor = (h.cursor + 1) % len(r.nodes)
		if name == r.current {
			continue
		}
		tested++
		result := probe(ctx, 0, name)
		if !result.known {
			continue
		}
		h.record(name, now, result.delay)
		if !result.passed() || h.fails < aiFailStreak {
			continue
		}
		candidate := quality(h.history[name])
		if best == "" || candidate.rate > q.rate || (candidate.rate == q.rate &&
			(candidate.good > q.good || (candidate.good == q.good && candidate.cost < q.cost))) {
			best, q = name, candidate
		}
	}
	return best, current
}
