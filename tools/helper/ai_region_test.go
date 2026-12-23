package main

import (
	"context"
	"slices"
	"sync/atomic"
	"testing"
	"time"
)

func TestRegionTraceAndPolicy(t *testing.T) {
	for input, want := range map[string]string{
		"ip=192.0.2.1\nloc=JP\r\ncolo=SIN\n": "JP", "loc=US": "US", "loc=XX": "", "loc=us": "", "loc=U1": "", "loc=USA": "", "loc=": "", "colo=HKG": "", "loc=HK\nloc=US": "", "loc=US\nloc=US": "",
	} {
		if got := traceRegion(input); got != want {
			t.Errorf("trace %q: got %q want %q", input, got, want)
		}
	}
	for service, want := range map[string]int{"RM-Magpie-Claude": 184, "RM-Magpie-OpenAI": 207} {
		codes := slices.Clone(regionPolicy[service])
		slices.Sort(codes)
		if len(slices.Compact(codes)) != want {
			t.Fatalf("%s policy length: %d", service, len(codes))
		}
		for _, code := range []string{"US", "JP", "TW", "SG", "GB", "DE"} {
			if !slices.Contains(regionPolicy[service], code) {
				t.Errorf("%s missing %s", service, code)
			}
		}
		for _, code := range []string{"", "XX", "CN", "HK", "MO", "RU", "UA", "ZZ"} {
			if slices.Contains(regionPolicy[service], code) {
				t.Errorf("%s unexpected %s", service, code)
			}
		}
	}
}

func TestRegionRouteUsesResolvedMembership(t *testing.T) {
	const s = "RM-Magpie-Claude"
	px := map[string]ProxyInfo{
		s:          {Type: "Selector", Now: s + aiGeoAuto, All: []string{s + aiGeoAuto, "REJECT"}},
		s + "-v4":  {Type: "Selector", Hidden: true, All: []string{"REJECT", "filtered"}},
		"filtered": {Type: "Smart", All: []string{"A", "C", "duplicate", "DIRECT"}},
		"A":        {Name: "A", Type: "Http", Provider: "feed", ID: "one"},
		"B":        {Name: "B", Type: "Http"}, "C": {Name: "C", Type: "Http"}, "duplicate": {},
	}
	slot := ProxyInfo{Hidden: true, Type: "Selector", Now: "REJECT", All: []string{"REJECT", "A", "B", "C", "duplicate", "A", "DIRECT"}}
	px[s+aiGeoAuto] = slot
	for i := 0; i < 4; i++ {
		px[probeSlot(s, i)] = slot
	}
	cfg := aiPoolConfig{Target: "https://example.com/", Excluded: []aiCandidate{{"C", "", "Http"}}}
	r, ok := poolRoute(px, s, cfg)
	if !ok || !slices.Equal(r.nodes, []aiCandidate{{"A", "feed", "Http"}}) {
		t.Fatalf("bad membership: %+v", r)
	}
	p := px["A"]
	p.ID = "replacement"
	px["A"] = p
	if newer, _ := poolRoute(px, s, cfg); r.equal(newer) {
		t.Fatal("same-name replacement kept old batch")
	}
	delete(px, "filtered")
	if bad, _ := poolRoute(px, s, cfg); len(bad.nodes) != 0 {
		t.Fatal("missing smart source opened pool")
	}
	delete(px, probeSlot(s, 2))
	if _, ok := poolRoute(px, s, cfg); ok {
		t.Fatal("missing isolation lane")
	}
}

func TestRegionGateBeforeRankingAndPins(t *testing.T) {
	ctx := context.Background()
	ids := []aiCandidate{{Name: "US-label"}, {Name: "other"}, {Name: "unknown"}, {Name: "jp"}}
	codes := map[string]string{"US-label": "HK", "other": "GL", "jp": "JP"}
	r := aiPoolRoute{smart: "source", current: "REJECT", prefer: "US-label", nodes: ids, adapterIDs: []string{"1", "2", "3", "4"}, lanes: 4}
	for _, service := range []string{"RM-Magpie-OpenAI", "RM-Magpie-Claude"} {
		var h aiHealth
		now := time.Now()
		lookup := func(_ int, name string) string { return codes[name] }
		pool, report := h.screenRegions(ctx, service, r, now, lookup)
		if report[geoKey(ids[1])].Allowed != (service == "RM-Magpie-OpenAI") || pool.prefer != "" || report[geoKey(ids[0])].Allowed || report[geoKey(ids[2])].Allowed {
			t.Fatalf("wrong gate %s: %+v", service, report)
		}
		choice, _ := h.pool.choose(ctx, pool, now, func(_ context.Context, _ int, name string) aiResult {
			if name != "jp" && !(name == "other" && service == "RM-Magpie-OpenAI") {
				t.Errorf("unapproved node probed %s", name)
			}
			return aiResult{known: true, delay: 5}
		})
		if choice == "" || choice == "REJECT" {
			t.Fatal("no qualified choice")
		}
		if stale, _ := h.pool.choose(ctx, pool, now.Add(time.Second), func(context.Context, int, string) aiResult { return aiResult{why: aiUnexpected} }); stale != "" {
			t.Fatal("score history bypassed cold-start check")
		}
		for _, pin := range []aiCandidate{ids[0], ids[2], {Name: "absent"}} {
			copy := r
			copy.pin = pin
			copy.current = choice
			filtered, _ := h.screenRegions(ctx, service, copy, now, lookup)
			if len(filtered.nodes) != 0 {
				t.Fatal("invalid pin selected alternate")
			}
			if got, _ := h.pool.choose(ctx, filtered, now, nil); got != "REJECT" {
				t.Fatal("empty pool retained live exit")
			}
		}
	}
}

func TestRegionCacheIdentityExpiryAndLiveExit(t *testing.T) {
	var h aiHealth
	var calls atomic.Int32
	r := aiPoolRoute{nodes: []aiCandidate{{Name: "A"}}, adapterIDs: []string{"one"}, current: "REJECT", lanes: 1}
	now := time.Now()
	run := func(at time.Time, code string, want int32, pass bool) {
		t.Helper()
		pool, _ := h.screenRegions(context.Background(), "RM-Magpie-Claude", r, at, func(int, string) string { calls.Add(1); return code })
		if calls.Load() != want || (len(pool.nodes) > 0) != pass {
			t.Fatalf("calls %d pool %v", calls.Load(), pool.nodes)
		}
	}
	run(now, "US", 1, true)
	run(now.Add(time.Minute), "", 1, true)
	run(now.Add(geoTTL), "HK", 2, false)
	r.adapterIDs[0] = "two"
	run(now.Add(geoTTL), "JP", 3, true)
	r.current = "A"
	run(now.Add(geoTTL), "", 4, false)
	r.current = "REJECT"
	run(now.Add(geoTTL), "US", 5, true)
	run(now, "CN", 6, false)
}
