package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestTransferGuardIgnoresMixedRouteInEitherOrder(t *testing.T) {
	for _, reversed := range []bool{false, true} {
		h := NewHeavy(DefaultHeavyConfig(), t.TempDir(), nil, t.Logf)
		now := time.Now()
		h.now = func() time.Time { return now }
		const host = "img.example.com"
		h.sites[host] = &heavySite{Class: ClassHeavy, Last: now}
		h.providerStateKnown = true
		a := gconn("heavy", host, 1000, 4096, now, "node", "大流量优选")
		b := gconn("custom", host, 1000, 4096, now, "other", "custom")
		a.Metadata.Network, b.Metadata.Network = "tcp", "tcp"
		for i := 0; i <= 5; i++ {
			now = now.Add(2 * time.Second)
			a.Download += 256 << 10
			rows := []ConnInfo{a}
			if i == 5 {
				rows = append(rows, b)
				if reversed {
					rows[0], rows[1] = rows[1], rows[0]
				}
			}
			h.Observe(rows)
		}
		if h.trial.host != "" || len(h.web[host].after) != 0 || len(h.List(ClassHeavy)) != 1 {
			t.Fatal("mixed-route window used", reversed)
		}
	}
}

func TestOrdinaryRouteChangeDropsFastBaseline(t *testing.T) {
	h := NewHeavy(DefaultHeavyConfig(), t.TempDir(), nil, t.Logf)
	now := time.Now()
	h.now = func() time.Time { return now }
	const host = "img.example.com"
	feed := func(node, group string, rate int64, n int) {
		c := gconn(node, host, 500, 4096, now, node, group)
		c.Metadata.Network = "tcp"
		h.Observe([]ConnInfo{c})
		for i := 0; i < n; i++ {
			now = now.Add(2 * time.Second)
			c.Download += 2 * rate
			h.Observe([]ConnInfo{c})
		}
	}
	feed("fast", "SMART-NEXUS", 1<<20, 4)
	if len(h.web[host].before) != 4 {
		t.Fatal("missing original speed evidence")
	}
	feed("slow", "SMART-NEXUS", 128<<10, 48)
	if len(h.web[host].before) != 0 || len(h.List(ClassHeavy)) != 1 {
		t.Fatal("prior route retained or site not promoted")
	}
	feed("better", "大流量优选", 300<<10, 5)
	if len(h.List(ClassHeavy)) != 1 || h.avoided(host, now) {
		t.Fatal("faster route removed on stale baseline")
	}
}

func TestTrialLimitSurvivesRetreatRestartAndPromotion(t *testing.T) {
	const key = "cdn.example.com"
	dir := t.TempDir()
	now := time.Now()
	h := NewHeavy(DefaultHeavyConfig(), dir, nil, t.Logf)
	h.sites[key] = &heavySite{Class: ClassHeavy, Last: now, LastTrial: now}
	h.retreat(key, now)
	h.save()
	h = NewHeavy(DefaultHeavyConfig(), dir, nil, t.Logf)
	clock := now.Add(31 * time.Minute)
	h.now = func() time.Time { return clock }
	h.Observe(nil)
	h.Observe([]ConnInfo{conn("promote", key, 20<<20, "node", "SMART-NEXUS")})
	if site := h.sites[key]; site == nil || site.class() != ClassHeavy || !site.LastTrial.Equal(now) {
		t.Fatal("promotion did not restore the previous trial timestamp")
	}
	h.pending[RuleSetHeavy] = false
	h.providerStateKnown = true
	c := gconn("slow", key, 500, 4096, clock, "node", "大流量优选")
	c.Metadata.Network = "tcp"
	for i := 0; i < 6; i++ {
		clock = clock.Add(2 * time.Second)
		c.Download += 256 << 10
		h.Observe([]ConnInfo{c})
	}
	if h.trial.host != "" || h.trialDue(key, clock) || !h.trialDue(key, now.Add(24*time.Hour)) {
		t.Fatal("lost daily trial limit after restart")
	}
}

func TestDLWatchDifferentFileCannotInheritPeak(t *testing.T) {
	for _, gap := range []bool{true, false} {
		s := newDLSim(t)
		s.open("old", "files.example", "node")
		for i := 0; i < 5; i++ {
			s.step(map[string]float64{"old": 2 << 20})
		}
		delete(s.conns, "old")
		if gap {
			s.step(nil)
		}
		s.open("new", "files.example", "node")
		for i := 0; i < 40; i++ {
			if bans, kill := s.step(map[string]float64{"new": 20 << 10}); len(bans)+len(kill) != 0 {
				t.Fatal("a different download inherited a previous peak")
			}
		}
	}
}

func TestProbeRejectsTruncatedBurst(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "1048576")
		_, _ = w.Write(make([]byte, 128<<10))
	}))
	defer srv.Close()
	spec := ProbeSpec{ProxyURL: srv.URL, TestURL: "http://fixture.invalid/file", Streams: 1, MaxBytes: 1 << 20, MaxDur: 3 * time.Second, Timeout: 2 * time.Second}
	if got := Probe(context.Background(), spec); got.Err == nil || got.Mbps != 0 || got.Bytes < 64<<10 {
		t.Fatalf("truncated response ranked: %+v", got)
	}
	spec.MaxBytes = 64 << 10
	if got := Probe(context.Background(), spec); got.Err != nil || got.Mbps <= 0 {
		t.Fatalf("intentional stop at byte budget rejected: %+v", got)
	}
}
