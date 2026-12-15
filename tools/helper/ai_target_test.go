package main

import (
	"encoding/json"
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
