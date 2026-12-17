package main

import (
	"encoding/json"
	"strconv"
	"testing"
	"time"
)

func relayConnection(now time.Time) ConnInfo {
	c := gconn("request", "Relay.Example.COM.", 350, 2048, now, "leaf", "RM-Magpie-OpenAI")
	c.Metadata.Network = "tcp"
	c.Metadata.SourceIP = "127.0.0.1"
	c.Metadata.DestinationPort = json.RawMessage(`"443"`)
	c.Metadata.InboundName = "rm-magpie-openai"
	return c
}

// The old relay last received bytes at now. The new request has not voted yet.
func activeRelay(l *aiLearning, now time.Time, px map[string]ProxyInfo) (ConnInfo, ConnInfo) {
	a := relayConnection(now.Add(-time.Second))
	l.bind(nil, px, now.Add(-time.Second))
	l.observe(now.Add(-time.Second), []ConnInfo{a})
	a.Download++
	l.observe(now, []ConnInfo{a})
	b := relayConnection(now)
	b.ID, b.Metadata.Host, b.Chains[0], b.Download = "new", "new.example.com", "other", 0
	return a, b
}

func TestAITargetBoundaries(t *testing.T) {
	c := relayConnection(time.Now())
	for _, change := range []func(*ConnInfo){
		func(x *ConnInfo) { x.Metadata.InboundName = "rm-race0" },
		func(x *ConnInfo) { x.Metadata.InboundName = "rm-magpie-claude" },
		func(x *ConnInfo) { x.Metadata.SourceIP = "192.168.1.3" },
		func(x *ConnInfo) { x.Metadata.Host = "127.0.0.1" },
		func(x *ConnInfo) { x.Metadata.Host = "relay.local" },
		func(x *ConnInfo) { x.Metadata.Host = "a.example.com/query" },
		func(x *ConnInfo) { x.Metadata.Host = "user@a.example.com" },
		func(x *ConnInfo) { x.Metadata.SniffHost = "other.example.com" },
		func(x *ConnInfo) { x.Metadata.DestinationIP = "10.1.1.1" },
		func(x *ConnInfo) { x.Metadata.DestinationPort = json.RawMessage(`80`) },
		func(x *ConnInfo) { x.Metadata.Network = "udp" },
		func(x *ConnInfo) { x.Upload = 0 },
	} {
		x := c
		change(&x)
		if _, ok := aiObservation(x); ok {
			t.Fatal("unattributable or private target admitted")
		}
	}
}

func TestAITargetLearning(t *testing.T) {
	const g = "RM-Magpie-OpenAI"
	now := time.Now()
	e := testEngine(t, now)
	e.now = func() time.Time { return now }
	slot := ProxyInfo{Type: "Selector", Hidden: true, All: []string{"REJECT", "leaf"}, Now: "REJECT"}
	outer := ProxyInfo{Type: "Selector", All: []string{g + aiAuto, "leaf"}, Now: g + aiAuto}
	px := map[string]ProxyInfo{
		g: outer, g + aiAuto: slot, g + aiProbe: slot,
		g + "-v3": {Type: "Selector", Hidden: true, All: []string{"REJECT"}},
		"leaf":    {Name: "leaf", Type: "Http"},
	}
	c := relayConnection(now)
	e.learning.bind(nil, px, now)
	e.learning.observe(now, []ConnInfo{c})
	r, ok := e.effectivePool(px, g)
	if !ok || !r.bootstrap || r.target != e.cfg.aiBootstrapURL || r.target == aiTargets[g] {
		t.Fatal("failed to break the first-use dependency")
	}
	now = now.Add(2 * time.Second)
	c.Download += 500
	e.learning.observe(now, []ConnInfo{c})
	learned, ok := e.effectivePool(px, g)
	if !ok || learned.target != "https://relay.example.com/" || learned.prefer != "leaf" || learned.equal(r) {
		t.Fatal("target did not change or old probe history leaked")
	}
	learned.current = "leaf"
	if !e.recentAITransfer(g, learned) || e.learning.get("RM-Magpie-Claude", now).origin != "" {
		t.Fatal("wrong service or transfer evidence")
	}
	now = now.Add(20 * time.Second)
	if e.recentAITransfer(g, learned) {
		t.Fatal("stale download evidence")
	}
	outer.Now = "leaf"
	px[g] = outer
	if _, ok := e.effectivePool(px, g); ok {
		t.Fatal("manual selection overwritten")
	}
	outer.Now = g + aiAuto
	px[g] = outer
	saveTestPool(t, e, g, aiPoolConfig{Target: "https://manual.example.com/"})
	if cfg, _ := e.effectivePool(px, g); cfg.target != "https://manual.example.com/" || cfg.source != "manual" {
		t.Fatal("manual address not respected")
	}
	if e.learning.get(g, now.Add(25*time.Hour)).origin != "" {
		t.Fatal("expired target retained")
	}
}

func TestAITargetDeferredTies(t *testing.T) {
	const svc = "RM-Magpie-OpenAI"
	for _, sameHost := range []bool{false, true} {
		var l aiLearning
		now := time.Unix(1700000000, 0)
		px := testTargetInventory()
		outer := px[svc]
		outer.All = append(outer.All, "spare")
		px[svc] = outer
		px["spare"] = ProxyInfo{Name: "spare", Provider: "feed", Type: "Http"}
		_, b := activeRelay(&l, now, px)
		c := relayConnection(now)
		c.ID, c.Metadata.Host = "third", "third.example.com"
		b.Download = c.Download
		if sameHost {
			c.Metadata.Host = b.Metadata.Host
		}
		l.observe(now.Add(2*time.Second), []ConnInfo{b, c})
		l.observe(now.Add(4*time.Second), []ConnInfo{c, b})
		// Refreshing an unrelated subscription must not erase either kind of tie.
		px["spare"] = ProxyInfo{Name: "spare", Provider: "replacement", Type: "Http"}
		l.bind(nil, px, now.Add(6*time.Second))
		l.observe(now.Add(10*time.Second), []ConnInfo{b})
		now = now.Add(15 * time.Second)
		l.observe(now, []ConnInfo{b})
		x := l.get(svc, now)
		if sameHost {
			if x.origin != "https://new.example.com/" || !x.confirmed || x.exit.Name != "" {
				t.Fatal("idle survivor broke an exit tie")
			}
		} else if !x.ambiguous || x.origin != "" || x.confirmed {
			t.Fatal("idle survivor broke a host tie")
		}
	}
}

func TestAITargetDeferredExitTieInvalidation(t *testing.T) {
	const svc = "RM-Magpie-OpenAI"
	var l aiLearning
	now := time.Unix(1700000000, 0)
	px := testTargetInventory()
	_, b := activeRelay(&l, now, px)
	c := relayConnection(now)
	c.ID, c.Metadata.Host = "third", b.Metadata.Host
	b.Download = c.Download
	l.observe(now.Add(2*time.Second), []ConnInfo{b, c})
	l.observe(now.Add(4*time.Second), []ConnInfo{b, c})
	delete(px, "other") // one of the two winning exits disappears
	l.bind(nil, px, now.Add(6*time.Second))
	l.observe(now.Add(10*time.Second), []ConnInfo{c})
	l.observe(now.Add(15*time.Second), []ConnInfo{c})
	if x := l.get(svc, now.Add(15*time.Second)); x.origin != "https://relay.example.com/" {
		t.Fatal("a tie survived removal of one of its voters")
	}
}

func TestAITargetDeferredInvalidation(t *testing.T) {
	const svc = "RM-Magpie-OpenAI"
	for _, change := range []string{"flow", "provider", "type", "controller", "gap", "rollback", "overflow"} {
		t.Run(change, func(t *testing.T) {
			var l aiLearning
			now := time.Unix(1700000000, 0)
			px := testTargetInventory()
			a, b := activeRelay(&l, now, px)
			l.observe(now.Add(2*time.Second), []ConnInfo{a, b})
			l.observe(now.Add(4*time.Second), []ConnInfo{a, b})
			now = now.Add(6 * time.Second)
			switch change {
			case "flow":
				a.Download++
				l.observe(now, []ConnInfo{a})
			case "provider", "type":
				p := px["other"]
				if change == "provider" {
					p.Provider = "replacement"
				} else {
					p.Type = "Vmess"
				}
				px["other"] = p
				l.bind(nil, px, now)
			case "controller":
				l.bind(new(Ctl), px, now)
			case "gap":
				now = now.Add(11 * time.Second)
			case "rollback":
				now = now.Add(-4 * time.Second)
				l.observe(now, nil)
			case "overflow":
				rows := make([]ConnInfo, 513)
				for i := range rows {
					rows[i] = b
					rows[i].ID = strconv.Itoa(i)
				}
				l.observe(now, rows)
			}
			for range 4 {
				now = now.Add(5 * time.Second)
				l.observe(now, nil)
			}
			x := l.get(svc, now)
			switch change {
			case "controller", "rollback":
				if x != (aiLearned{}) {
					t.Fatal("old evidence survived a reset")
				}
			case "overflow":
				if !x.ambiguous {
					t.Fatal("incomplete snapshot selected a host")
				}
			default:
				if x.origin != "https://relay.example.com/" {
					t.Fatal("stale clue replaced the last confirmed target")
				}
			}
		})
	}
}

func TestAITargetAmbiguityAndGaps(t *testing.T) {
	var l aiLearning
	now := time.Now()
	l.bind(nil, testTargetInventory(), now)
	a, b := relayConnection(now), relayConnection(now)
	b.ID, b.Metadata.Host = "other", "other.example.com"
	l.observe(now, []ConnInfo{a, b})
	l.observe(now.Add(time.Second), []ConnInfo{a, b})
	l.observe(now.Add(time.Minute), []ConnInfo{a})
	if l.get("RM-Magpie-OpenAI", now.Add(time.Minute)).origin != "" {
		t.Fatal("ambiguous or interrupted observations must not vote")
	}
}
