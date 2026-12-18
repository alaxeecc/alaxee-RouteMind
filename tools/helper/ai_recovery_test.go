package main

import (
	"context"
	"testing"
	"time"
)

func testTargetInventory() map[string]ProxyInfo {
	const svc = "RM-Magpie-OpenAI"
	outer := ProxyInfo{Type: "Selector", All: []string{svc + aiAuto, "leaf", "other"}, Now: svc + aiAuto}
	slot := ProxyInfo{Type: "Selector", Hidden: true, All: []string{"REJECT", "leaf", "other"}, Now: "leaf"}
	return map[string]ProxyInfo{
		svc: outer, svc + aiAuto: slot, svc + aiProbe: slot,
		svc + "-v3": {Type: "Selector", Hidden: true, All: []string{"REJECT"}},
		"leaf":      {Name: "leaf", Provider: "feed", Type: "Http"},
		"other":     {Name: "other", Provider: "feed", Type: "Http"},
	}
}

func TestFailedRequestsGiveTargetNotSuccess(t *testing.T) {
	const svc = "RM-Magpie-OpenAI"
	for _, mode := range []string{"no response", "partial response", "short requests"} {
		now := time.Now()
		e := testEngine(t, now)
		e.now = func() time.Time { return now }
		px := testTargetInventory()
		e.learning.bind(nil, px, now)
		var h aiPoolHealth
		bootstrap, _ := e.effectivePool(px, svc)
		if !bootstrap.bootstrap {
			t.Fatal("expected an unverified starting route")
		}
		h.choose(context.Background(), bootstrap, now, func(context.Context, int, string) aiResult {
			return aiResult{delay: 1, known: true}
		})
		c := relayConnection(now)
		c.Download = 0
		if mode == "partial response" {
			c.Download = 512
		}
		e.learning.observe(now, []ConnInfo{c})
		if mode == "short requests" {
			now = now.Add(2 * time.Second)
			e.learning.observe(now, nil)
			c.ID = "second"
		}
		now = now.Add(2 * time.Second)
		e.learning.observe(now, []ConnInfo{c})
		r, ok := e.effectivePool(px, svc)
		if !ok || r.target != "https://relay.example.com/" || r.source != "learning" || r.prefer != "" || e.observedExit(svc, r, "leaf") {
			t.Fatal("a failed request should guide detection but not count as a successful exit")
		}
		for i := 1; i <= 3; i++ {
			choice, _ := h.choose(context.Background(), r, now, func(_ context.Context, _ int, name string) aiResult {
				if name == "leaf" {
					return aiResult{known: true}
				}
				return aiResult{known: true, delay: 12}
			})
			if (i == 3 && choice != "other") || (i < 3 && choice != "") {
				t.Fatalf("unexpected choice at round %d: %q", i, choice)
			}
			now = now.Add(time.Minute)
		}
	}
}

func TestAITargetAfterTransferProtection(t *testing.T) {
	const svc = "RM-Magpie-OpenAI"
	for _, tc := range []struct {
		name   string
		down   int64
		short  bool
		source string
		prefer string
	}{
		{"stalled", 0, false, "learning", ""},
		{"two short requests", 512, true, "learning", ""},
		{"idle response", 2048, false, "learned", "other"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			start := time.Unix(1700000000, 0)
			now := start
			e := testEngine(t, now)
			e.now = func() time.Time { return now }
			px := testTargetInventory()
			_, b := activeRelay(&e.learning, now, px)
			b.Download = tc.down
			observe := func(sec int, rows ...ConnInfo) aiPoolRoute {
				now = start.Add(time.Duration(sec) * time.Second)
				e.learning.observe(now, rows)
				r, ok := e.effectivePool(px, svc)
				if !ok {
					t.Fatal("missing automatic route")
				}
				return r
			}
			observe(2, b)
			if tc.short {
				observe(3)
				b.ID = "second"
			}
			protected := observe(4, b)
			verified := now
			rows := []ConnInfo{b}
			if tc.short {
				rows = nil
			}
			before := observe(14, rows...)
			if protected.target != "https://relay.example.com/" || !protected.equal(before) || !e.recentAITransfer(svc, before) {
				t.Fatal("new clue displaced the protected relay early")
			}
			r := observe(15, rows...)
			if r.target != "https://new.example.com/" || r.source != tc.source || r.prefer != tc.prefer || e.recentAITransfer(svc, r) {
				t.Fatalf("wrong target or transfer evidence after protection: %+v", r)
			}
			r.current = "other"
			if e.recentAITransfer(svc, r) || e.observedExit(svc, r, "other") != (tc.prefer != "") || e.observedExit(svc, protected, "leaf") {
				t.Fatal("wrong exit evidence after promotion")
			}
			observe(20, rows...)
			if x := e.learning.get(svc, now); !x.seen.Equal(verified) {
				t.Fatal("promotion or idle rows renewed evidence")
			}
			slot := px[svc+aiAuto]
			slot.Now = "REJECT"
			px[svc+aiAuto] = slot
			closed, _ := e.effectivePool(px, svc)
			if closed.bootstrap != (tc.prefer == "") || closed.prefer != tc.prefer {
				t.Fatal("wrong trust level on a closed route")
			}
			now = verified.Add(5 * time.Minute)
			if stale, _ := e.effectivePool(px, svc); !stale.bootstrap || e.observedExit(svc, r, "other") {
				t.Fatal("promotion extended the five-minute exit exemption")
			}
		})
	}
}

func TestIndependentTransferEvidence(t *testing.T) {
	const svc = "RM-Magpie-OpenAI"
	for _, reverse := range []bool{true, false} {
		now := time.Now()
		e := testEngine(t, now)
		e.now = func() time.Time { return now }
		px := testTargetInventory()
		e.learning.bind(nil, px, now)
		a, b := relayConnection(now), relayConnection(now)
		b.ID, b.Chains[0] = "second", "other"
		observe := func() {
			now = now.Add(2 * time.Second)
			rows := []ConnInfo{a, b}
			if reverse {
				rows[0], rows[1] = rows[1], rows[0]
			}
			e.learning.observe(now, rows)
		}
		observe()
		a.Download++
		b.Download++
		observe()
		r, _ := e.effectivePool(px, svc)
		if r.source != "learned" || r.prefer != "" || !e.recentAITransfer(svc, r) {
			t.Fatal("same host with two active nodes lost current transfer")
		}
		b.Metadata.Host = "second.example.com"
		observe()
		b.Download++
		observe()
		r, _ = e.effectivePool(px, svc)
		if r.target != "https://second.example.com/" || !e.recentAITransfer(svc, r) {
			t.Fatal("idle old host overruled live host or lost recent protection")
		}
		a.Download++
		b.Download++
		observe()
		r, _ = e.effectivePool(px, svc)
		if r.source != "ambiguous" || !e.recentAITransfer(svc, r) {
			t.Fatal("ambiguous targets retained a stale probe")
		}
	}
}

func TestIdlePinAndReplacedIdentity(t *testing.T) {
	const svc = "RM-Magpie-OpenAI"
	for _, change := range []string{"idle", "provider", "type", "controller"} {
		now := time.Now()
		e := testEngine(t, now)
		e.now = func() time.Time { return now }
		e.cfg.LatencyURL = "https://custom.example.com/"
		px := testTargetInventory()
		slot := px[svc+aiAuto]
		slot.Now = "REJECT"
		px[svc+aiAuto] = slot
		e.learning.bind(nil, px, now)
		c := relayConnection(now)
		e.learning.observe(now, []ConnInfo{c})
		now = now.Add(time.Second)
		e.learning.observe(now, []ConnInfo{c})
		prior, _ := e.effectivePool(px, svc)
		if !e.observedExit(svc, prior, "leaf") {
			t.Fatal("fresh observed identity not recognized")
		}
		now = now.Add(time.Second)
		p := px["leaf"]
		var ctl *Ctl
		switch change {
		case "idle":
			now = now.Add(6 * time.Minute)
		case "type":
			p.Type = "Vmess"
		case "provider":
			p.Provider = "replacement"
		case "controller":
			ctl = new(Ctl)
		}
		px["leaf"] = p
		e.learning.bind(ctl, px, now)
		if change == "type" || change == "provider" {
			e.learning.observe(now, []ConnInfo{c})
			now = now.Add(time.Second)
			e.learning.observe(now, []ConnInfo{c})
		}
		r, ok := e.effectivePool(px, svc)
		if !ok || !r.bootstrap || r.prefer != "" || r.target == e.cfg.LatencyURL || e.observedExit(svc, prior, "leaf") {
			t.Fatal("stale identity or broken neutral restart:", change)
		}
	}
}
