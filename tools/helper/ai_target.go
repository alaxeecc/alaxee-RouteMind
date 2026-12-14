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
	mu       sync.Mutex
	previous map[string]aiTraffic
	services map[string]aiLearned
	last     time.Time
}

type aiTraffic struct {
	service, host, node string
	start               time.Time
	down                int64
}

type aiLearned struct {
	origin, node string
	seen, active time.Time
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
		!net.ParseIP(m.SourceIP).IsLoopback() || c.Upload <= 0 || c.Download < 1024 || c.Start().IsZero() {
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
	return aiTraffic{service, host, c.Chains[0], c.Start(), c.Download}, true
}

// Require two consecutive matching snapshots. Never chase a different host on
// each poll when a service is multiplexing several destinations.
func (l *aiLearning) observe(now time.Time, conns []ConnInfo) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.services == nil || now.Before(l.last) {
		l.services = make(map[string]aiLearned)
	}
	if !now.After(l.last) || now.Sub(l.last) > 10*time.Second {
		l.previous = nil
	}
	l.last = now
	next := make(map[string]aiTraffic)
	confirmed := make(map[string]aiLearned)
	ambiguous := make(map[string]bool)
	for _, c := range conns {
		x, ok := aiObservation(c)
		if !ok || now.Before(x.start) || len(next) >= 512 {
			continue
		}
		next[c.ID] = x
		old, found := l.previous[c.ID]
		if !found || old.service != x.service || old.host != x.host || old.node != x.node || !old.start.Equal(x.start) || old.down > x.down {
			continue
		}
		prev := confirmed[x.service]
		if prev.origin != "" && prev.origin != x.host {
			ambiguous[x.service] = true
		}
		if prev.origin == "" || x.down > old.down {
			item := aiLearned{origin: x.host, node: x.node, seen: now}
			if x.down > old.down {
				item.active = now
			}
			confirmed[x.service] = item
		}
	}
	l.previous = next
	for svc, x := range confirmed {
		if ambiguous[svc] {
			continue
		}
		prev := l.services[svc]
		if x.origin == prev.origin && x.node == prev.node && x.active.IsZero() {
			x.active = prev.active
		}
		l.services[svc] = x
	}
}

func (l *aiLearning) get(service string, now time.Time) aiLearned {
	l.mu.Lock()
	defer l.mu.Unlock()
	x := l.services[service]
	if now.Before(x.seen) || now.Sub(x.seen) >= 24*time.Hour {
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
	if cfg.automatic {
		r.source = "default"
		if _, v3 := px[service+"-v3"]; v3 {
			x := e.learning.get(service, e.now())
			if x.origin != "" {
				r.target, r.source = x.origin, "learned"
				for _, id := range r.nodes {
					if id.Name == x.node {
						r.prefer = x.node
					}
				}
			} else {
				r.target, r.source, r.bootstrap = e.cfg.LatencyURL, "bootstrap", true
			}
		}
	}
	return r, true
}

// Growing download counters contradict a total transport outage; they never
// prove that a particular API request succeeded or that the model is allowed.
func (e *Engine) recentAITransfer(service string, r aiPoolRoute) bool {
	now := e.now()
	x := e.learning.get(service, now)
	age := now.Sub(x.active)
	return r.source == "learned" && x.origin == r.target && x.node == r.current && age >= 0 && age < 15*time.Second
}

const aiProvisional = "临时出口已联网，目标未接受匿名检测"

func (e *Engine) observedExit(service string, r aiPoolRoute, name string) bool {
	now := e.now()
	x := e.learning.get(service, now)
	return r.source == "learned" && x.origin == r.target && x.node == name && now.Sub(x.seen) < 5*time.Minute
}
