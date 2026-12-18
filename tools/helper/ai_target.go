package main

import (
	"net"
	"strings"
	"sync"
	"time"
)

// Only the two dedicated, loopback-only Magpie listeners identify a service.
// A hostname seen on the browser/mixed listener cannot identify a model or an app.
// Keep observations in memory only. No URLs, headers or request data are inspected.
type aiLearning struct {
	mu        sync.Mutex
	ctl       *Ctl
	inventory map[aiMember]aiCandidate
	changed   map[aiMember]time.Time
	previous  map[string]aiTraffic
	services  map[string]aiLearned
	active    map[aiPath]time.Time
	pending   map[aiPath]aiClue
	deferred  map[string]aiDeferred // one suppressed vote result per service, including ties
	last      time.Time
}

const aiClueTTL = 2 * time.Minute

type aiMember struct{ service, name string }
type aiPath struct {
	service, host string
	exit          aiCandidate
}
type aiClue struct {
	id string
	at time.Time
}
type aiTraffic struct {
	service, host, node string
	start               time.Time
	down                int64
	counted             bool
}

type aiDeferred struct {
	target aiLearned
	voters map[aiCandidate]bool // all winning exits, even for a host or exit tie
}

type aiLearned struct {
	origin    string
	exit      aiCandidate // empty when multiple exits are equally supported
	seen      time.Time
	confirmed bool
	ambiguous bool
}

// Bind observations to the controller's actual leaf identities even during
// manual pinning. Cached evidence must not migrate to a namesake subscription.
func (l *aiLearning) bind(ctl *Ctl, px map[string]ProxyInfo, now time.Time) {
	next := make(map[aiMember]aiCandidate)
	for _, svc := range []string{"RM-Magpie-Claude", "RM-Magpie-OpenAI"} {
		if _, ok := px[svc+"-v3"]; !ok {
			continue
		}
		for _, name := range px[svc].All {
			if p := px[name]; aiLeaf(name, p) {
				next[aiMember{svc, name}] = aiCandidate{name, p.Provider, p.Type}
			}
		}
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if ctl != l.ctl {
		l.previous, l.pending, l.deferred = nil, nil, nil
		l.services, l.active, l.changed = nil, nil, nil
	}
	if l.changed == nil {
		l.changed = make(map[aiMember]time.Time)
	}
	for key, since := range l.changed {
		if now.Sub(since) >= 24*time.Hour || now.Before(since) {
			delete(l.changed, key)
		}
	}
	for key, old := range l.inventory {
		if next[key] == old {
			continue
		}
		l.changed[key] = now
		if l.services[key.service].exit == old {
			delete(l.services, key.service)
		}
		// An exit tie depends on all its voters, not unrelated inventory.
		if l.deferred[key.service].voters[old] {
			delete(l.deferred, key.service)
		}
	}
	for id, row := range l.previous {
		key := aiMember{row.service, row.node}
		if next[key] != l.inventory[key] {
			delete(l.previous, id)
		}
	}
	for path := range l.active {
		if next[aiMember{path.service, path.exit.Name}] != path.exit {
			delete(l.active, path)
		}
	}
	for path := range l.pending {
		if next[aiMember{path.service, path.exit.Name}] != path.exit {
			delete(l.pending, path)
		}
	}
	l.ctl, l.inventory = ctl, next
}

func learnedOrigin(host string) string {
	host = normalizeDLHost(host)
	origin := "https://" + host + "/"
	if len(host) > 253 || !aiOrigin.MatchString(origin) || net.ParseIP(host) != nil {
		return ""
	}
	for _, suffix := range []string{".localhost", ".local", ".internal", ".lan", ".home", ".corp", ".onion", ".invalid", ".test", ".arpa"} {
		if strings.HasSuffix(host, suffix) {
			return ""
		}
	}
	return origin
}

func aiObservation(c ConnInfo) (aiTraffic, bool) {
	m := c.Metadata
	var service string
	switch m.InboundName {
	case "rm-magpie-claude":
		service = "RM-Magpie-Claude"
	case "rm-magpie-openai":
		service = "RM-Magpie-OpenAI"
	default:
		return aiTraffic{}, false
	}
	if c.ID == "" || len(c.Chains) < 2 || m.Network != "tcp" || (string(m.DestinationPort) != `"443"` && string(m.DestinationPort) != "443") ||
		!net.ParseIP(m.SourceIP).IsLoopback() || c.Upload <= 0 || c.Download < 0 || c.Start().IsZero() {
		return aiTraffic{}, false
	}
	if ip := net.ParseIP(m.DestinationIP); m.DestinationIP != "" && (ip == nil || !ip.IsGlobalUnicast() || ip.IsPrivate() || ip.IsLoopback()) {
		return aiTraffic{}, false
	}
	if !hasChain(c, service) || (m.SniffHost != "" && normalizeDLHost(m.SniffHost) != normalizeDLHost(m.Host)) {
		return aiTraffic{}, false
	}
	host := learnedOrigin(m.Host)
	if host == "" {
		return aiTraffic{}, false
	}
	return aiTraffic{service: service, host: host, node: c.Chains[0], start: c.Start(), down: c.Download}, true
}

// A clue is not a successful probe. Require the same connection twice or
// two short requests to the same destination. Retain activity independently
// for every exit; snapshot order is never an input to the selection policy.
func (l *aiLearning) observe(now time.Time, conns []ConnInfo) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.services == nil || now.Before(l.last) {
		l.services = make(map[string]aiLearned)
		l.active = make(map[aiPath]time.Time)
	}
	if !now.After(l.last) || now.Sub(l.last) > 10*time.Second {
		l.previous, l.pending, l.deferred = nil, nil, nil
		clear(l.active)
	}
	if l.pending == nil {
		l.pending = make(map[aiPath]aiClue)
		l.deferred = make(map[string]aiDeferred)
	}
	l.last = now
	for path, at := range l.active {
		if now.Sub(at) >= 15*time.Second {
			delete(l.active, path)
		}
	}
	for path, clue := range l.pending {
		if now.Sub(clue.at) > aiClueTTL {
			delete(l.pending, path)
		}
	}
	next := make(map[string]aiTraffic)
	votes := make(map[aiPath]int)
	clues := make(map[aiPath]aiClue)
	for _, c := range conns {
		x, ok := aiObservation(c)
		if !ok || now.Before(x.start) {
			continue
		}
		member := aiMember{x.service, x.node}
		id, ok := l.inventory[member]
		if !ok || x.start.Before(l.changed[member]) {
			continue
		}
		if len(next) >= 512 {
			// An incomplete snapshot cannot disambiguate competing hosts.
			l.previous, l.pending, l.deferred = nil, nil, nil
			for _, svc := range []string{"RM-Magpie-Claude", "RM-Magpie-OpenAI"} {
				l.services[svc] = aiLearned{seen: now, ambiguous: true}
			}
			return
		}
		next[c.ID] = x
		path := aiPath{x.service, x.host, id}
		old, found := l.previous[c.ID]
		same := found && old.service == x.service && old.host == x.host && old.node == x.node && old.start.Equal(x.start) && old.down <= x.down
		clue, prior := l.pending[path]
		if !same {
			if first, ok := clues[path]; !ok || c.ID < first.id {
				clues[path] = aiClue{c.ID, now}
			}
		}
		if !same && !(prior && clue.id != c.ID) {
			continue
		}
		x.counted = true
		next[c.ID] = x
		if same && old.counted && x.down == old.down {
			continue // idle keep-alives do not renew evidence
		}
		weight := 1 // only a target clue, even when no response was seen
		if x.down >= 1024 {
			weight = 2
		}
		if same && x.down > old.down {
			l.active[path] = now
			if x.down >= 1024 {
				weight = 3
			}
		}
		votes[path] = max(votes[path], weight)
	}
	l.previous = next
	for path, clue := range clues {
		if _, exists := l.pending[path]; exists || len(l.pending) < 512 {
			l.pending[path] = clue
		}
	}
	// Only a unique active host may beat idle keep-alives. An idle connection
	// must not refresh an old target forever or suppress a new stalled request.
	for _, svc := range []string{"RM-Magpie-Claude", "RM-Magpie-OpenAI"} {
		var target aiLearned
		best := 0
		for path, weight := range votes {
			if path.service != svc {
				continue
			}
			if _, flowing := l.active[path]; flowing && weight >= 2 {
				weight = 3
			}
			if weight > best {
				best = weight
				target = aiLearned{origin: path.host, exit: path.exit, seen: now, confirmed: weight >= 2}
			} else if weight == best {
				if target.origin != path.host {
					target.ambiguous = true
				}
				if target.exit != path.exit {
					target.exit = aiCandidate{}
				}
			}
		}
		// A new result supersedes any older one. Retry only when no fresh
		// votes arrived, without re-counting idle rows or advancing seen.
		if best == 0 {
			held, ok := l.deferred[svc]
			if !ok {
				continue
			}
			if now.Sub(held.target.seen) > aiClueTTL {
				delete(l.deferred, svc)
				continue
			}
			target = held.target
		} else if target.ambiguous {
			target = aiLearned{seen: now, ambiguous: true}
		}
		// Keep the whole result through the prior host's transfer window,
		// even if the requests close before the next snapshot.
		protected := false
		if prior := l.services[svc]; best < 3 && prior.confirmed {
			for path := range l.active {
				if path.service == svc && path.host == prior.origin {
					protected = true
					break
				}
			}
		}
		if !protected {
			l.services[svc] = target
			delete(l.deferred, svc)
		} else if best != 0 {
			// Only weights below 3 can be deferred. Keep the original
			// voters until promotion, even after their connections close.
			voters := make(map[aiCandidate]bool)
			for path, weight := range votes {
				if path.service == svc && weight == best {
					voters[path.exit] = true
				}
			}
			l.deferred[svc] = aiDeferred{target: target, voters: voters}
		}
	}
}

func (l *aiLearning) get(service string, now time.Time) aiLearned {
	l.mu.Lock()
	defer l.mu.Unlock()
	x := l.services[service]
	if now.Before(x.seen) || now.Sub(x.seen) >= 24*time.Hour || (x.ambiguous && now.Sub(x.seen) >= time.Minute) {
		delete(l.services, service)
		return aiLearned{}
	}
	return x
}

func (e *Engine) effectivePool(px map[string]ProxyInfo, service string) (aiPoolRoute, bool) {
	cfg := e.poolConfig(service)
	r, ok := poolRoute(px, service, cfg)
	if !ok || r.target == "" {
		return r, ok
	}
	r.source = "manual"
	if !cfg.automatic {
		return r, true
	}
	r.source = "default"
	if _, v3 := px[service+"-v3"]; !v3 {
		return r, true
	}
	now := e.now()
	x := e.learning.get(service, now)
	// Never require new traffic through a closed outlet to renew a stale hint.
	// Restart with an independent neutral check, not an old node exemption.
	if x.origin == "" || (r.current == "REJECT" && (now.Sub(x.seen) >= 5*time.Minute || !x.confirmed || x.exit.Name == "")) {
		r.target, r.source, r.bootstrap = e.cfg.aiBootstrapURL, "bootstrap", true
		if x.ambiguous {
			r.source = "ambiguous"
		}
		return r, true
	}
	r.target, r.source = x.origin, "learning"
	if x.confirmed {
		r.source = "learned"
		for _, id := range r.nodes {
			if id == x.exit {
				r.prefer = id.Name
			}
		}
		if r.current == "REJECT" && r.prefer == "" {
			r.target, r.source, r.bootstrap = e.cfg.aiBootstrapURL, "bootstrap", true
		}
	}
	return r, true
}

// Protect every active connection of the current exit, even if a different
// host is the detection target. Receipt of bytes is not proof of API success.
func (e *Engine) recentAITransfer(service string, r aiPoolRoute) bool {
	if r.source == "manual" || r.source == "default" {
		return false
	}
	now := e.now()
	l := &e.learning
	l.mu.Lock()
	defer l.mu.Unlock()
	id := l.inventory[aiMember{service, r.current}]
	for path, at := range l.active {
		if path.service == service && path.exit == id && !now.Before(at) && now.Sub(at) < 15*time.Second {
			return true
		}
	}
	return false
}

const aiProvisional = "临时出口已联网，目标未接受匿名检测"

func (e *Engine) observedExit(service string, r aiPoolRoute, name string) bool {
	now := e.now()
	x := e.learning.get(service, now)
	if r.source != "learned" || x.origin != r.target || !x.confirmed || x.exit.Name != name || now.Sub(x.seen) >= 5*time.Minute {
		return false
	}
	for _, id := range r.nodes {
		if id == x.exit {
			return true
		}
	}
	return false
}
