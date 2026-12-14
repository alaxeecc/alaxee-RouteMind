package main

import (
	"math"
	"slices"
	"time"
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
}

func (h *aiPoolHealth) record(name string, now time.Time, delay int) {
	xs := append(h.history[name], aiSample{now, delay})
	for len(xs) > 8 || now.Sub(xs[0].at) > 30*time.Minute {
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

// Return only a freshly verified choice. Compare uptime first, then latency
// and jitter. A quality switch requires sustained evidence and a large gain.
func (h *aiPoolHealth) choose(r aiPoolRoute, now time.Time, probe func(string) (int, bool)) string {
	if !r.equal(h.route) || now.Before(h.last) || now.Sub(h.last) > 2*time.Minute {
		*h = aiPoolHealth{route: r, history: make(map[string][]aiSample)}
	}
	h.last = now
	active := r.current != "REJECT"
	if active && !slices.ContainsFunc(r.nodes, func(id aiCandidate) bool { return id.Name == r.current }) {
		return "REJECT" // Revoked, missing, ambiguous or replaced by another provider.
	}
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
	}
	var best string
	var q aiQuality
	cur := quality(h.history[r.current])
	// A full rotation on a large subscription can outlast the sample window.
	// Recheck a promising challenger, leaving at least one slot for discovery.
	recheck := h.recheck
	h.recheck = ""
	var tests []string
	if recheck != "" && recheck != r.current {
		tests = append(tests, recheck)
	}
	for i := 0; i < len(r.nodes) && len(tests) < 2; i++ {
		name := r.nodes[h.cursor].Name
		h.cursor = (h.cursor + 1) % len(r.nodes)
		if name != r.current && name != recheck {
			tests = append(tests, name)
		}
	}
	for _, name := range tests {
		d, known := probe(name)
		if !known {
			continue
		}
		h.record(name, now, d)
		if d == 0 {
			continue
		}
		candidate := quality(h.history[name])
		if active && h.fails < 3 {
			if !currentOK || now.Sub(h.switched) < 10*time.Minute || candidate.rate < cur.rate ||
				(candidate.rate-cur.rate < 0.2 && (candidate.cost > cur.cost*0.75 || cur.cost-candidate.cost < 40)) {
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
