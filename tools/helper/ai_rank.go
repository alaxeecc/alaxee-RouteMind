package main

import (
	"math"
	"slices"
	"time"
)

const (
	// Warm cycles keep browsing traffic on the probe channel; a cold start may
	// sweep much harder, because nothing usable is selected yet.
	aiWarmTests  = 2
	aiColdTests  = 24
	aiFailStreak = 3
	// A working exit must survive a long stable stretch. Latency alone is not a
	// reason to move AI traffic: every switch changes the public address while
	// a streaming answer is still open.
	aiStickyFor = 30 * time.Minute
	aiSampleAge = 30 * time.Minute
)

// Only known results enter this bounded window. A zero is a transport failure.
type aiSample struct {
	at    time.Time
	delay int
}

type aiPoolHealth struct {
	route    aiPoolRoute
	history  map[string][]aiSample
	cursor   int
	recheck  string
	fails    int
	switched time.Time
	last     time.Time
	reason   string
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

// Return only a freshly verified choice. Without a usable exit the first node
// that answers ends the outage at once. Otherwise the incumbent stays until an
// explicit failure streak, and a quality move needs a long stability window
// and a large gain.
func (h *aiPoolHealth) choose(r aiPoolRoute, now time.Time, budget time.Duration, probe func(string) (int, bool)) string {
	if !r.equal(h.route) || now.Before(h.last) || now.Sub(h.last) > 2*time.Minute {
		*h = aiPoolHealth{route: r, history: make(map[string][]aiSample)}
	}
	h.last = now
	active := r.current != "REJECT"
	if active && !slices.ContainsFunc(r.nodes, func(id aiCandidate) bool { return id.Name == r.current }) {
		return "REJECT" // Revoked, missing, ambiguous or replaced by another provider.
	}
	cur := aiQuality{}
	currentOK := false
	if active {
		d, known := probe(r.current)
		if known {
			h.record(r.current, now, d)
		}
		currentOK = known && d > 0
		if known && d == 0 {
			h.fails++
		} else {
			h.fails = 0
		}
		cur = quality(h.history[r.current])
	}
	// The remembered exit goes first, so a restart resumes without a full sweep.
	limit := aiWarmTests
	if !active {
		limit = aiColdTests
	}
	recheck := h.recheck
	h.recheck = ""
	var order []string
	add := func(name string) {
		if name == "" || name == r.current || slices.Contains(order, name) {
			return
		}
		order = append(order, name)
	}
	add(r.prefer)
	add(recheck)
	for i := 0; i < len(r.nodes) && len(order) < limit; i++ {
		name := r.nodes[h.cursor].Name
		h.cursor = (h.cursor + 1) % len(r.nodes)
		add(name)
	}
	deadline := time.Now().Add(budget)
	var best string
	var q aiQuality
	for tested, i := 0, 0; i < len(order) && tested < limit && time.Now().Before(deadline); i++ {
		name := order[i]
		tested++
		d, known := probe(name)
		if !known {
			continue
		}
		h.record(name, now, d)
		if d == 0 {
			continue
		}
		if !active {
			return name
		}
		candidate := quality(h.history[name])
		if h.fails < aiFailStreak {
			if !currentOK || now.Sub(h.switched) < aiStickyFor {
				continue
			}
			if candidate.rate < cur.rate || (candidate.rate-cur.rate < 0.25 && (candidate.cost > cur.cost*0.6 || cur.cost-candidate.cost < 100)) {
				continue
			}
			if candidate.good < 3 || cur.good < 3 {
				if len(r.nodes) > 30 && h.recheck == "" {
					h.recheck = name
				}
				continue
			}
		}
		if best == "" || candidate.rate > q.rate || (candidate.rate == q.rate && candidate.cost < q.cost) {
			best, q = name, candidate
		}
	}
	return best
}
