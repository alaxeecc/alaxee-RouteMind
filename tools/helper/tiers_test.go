package main

import (
	"testing"
	"time"
)

func tierEngine(t *testing.T) (*Engine, *groupsView) {
	now := time.Now()
	e := &Engine{cfg: DefaultConfig(), logf: t.Logf, now: func() time.Time { return now }, st: &State{Nodes: map[string]*NodeStat{}}}
	v := &groupsView{alive: map[string]bool{}, delay: map[string]int{}, topAll: map[string]map[string]bool{}, topNow: map[string]string{}, fallback: "SMART-NEXUS"}
	add := func(n string, latMs int, mbps float64) {
		v.nodes = append(v.nodes, n)
		v.alive[n] = true
		v.delay[n] = latMs
		e.st.Nodes[n] = &NodeStat{EWMA: mbps, Samples: 3, LastTested: now}
	}
	add("near-slow", 450, 6)   // 连得快，跑得慢
	add("near-ok", 600, 40)    // 连得快，速度不错
	add("far-fast", 2000, 120) // 连得慢，跑得最快
	add("mid-fast", 900, 90)   // 两头都还行
	add("dead", 300, 200)      // 不可用
	v.alive["dead"] = false
	return e, v
}

func TestChooseTierBalances(t *testing.T) {
	e, v := tierEngine(t)
	medium := e.chooseTier(v, Tiers[0], nil)
	// 1 MB：near-ok 0.6+0.21=0.81 秒；near-slow 0.45+1.40=1.85；mid-fast 0.9+0.09=0.99；far-fast 2.0+0.07=2.07
	if medium[0] != "near-ok" || medium[1] != "mid-fast" || medium[2] != "near-slow" {
		t.Fatalf("medium = %v", medium)
	}
	heavy := e.chooseTier(v, Tiers[1], nil)
	// 16 MB：mid-fast 0.9+1.49=2.39；far-fast 2.0+1.12=3.12；near-ok 0.6+3.36=3.96；near-slow 0.45+22.4
	if heavy[0] != "mid-fast" || heavy[1] != "far-fast" || heavy[2] != "near-ok" {
		t.Fatalf("heavy = %v", heavy)
	}
	for _, n := range append(medium, heavy...) {
		if n == "dead" {
			t.Fatal("dead node chosen")
		}
	}
}

func TestChooseTierHysteresis(t *testing.T) {
	e, v := tierEngine(t)
	// 现任 mid-fast 在 1 MB 档 0.99 秒，最佳 near-ok 0.81 秒：慢了 22% → 换
	if w := e.chooseTier(v, Tiers[0], []string{"mid-fast"}); w[0] != "near-ok" {
		t.Fatalf("should switch, got %v", w)
	}
	// near-ok 变成 700 ms：0.91 秒 vs 0.99 秒，只慢 9% → 不换
	v.delay["near-ok"] = 700
	if w := e.chooseTier(v, Tiers[0], []string{"mid-fast"}); w[0] != "mid-fast" {
		t.Fatalf("should keep incumbent, got %v", w)
	}
}

func TestLatFallsBackToHelper(t *testing.T) {
	e, v := tierEngine(t)
	v.delay["near-ok"] = 0
	e.st.Nodes["near-ok"].LatMs = 650
	if l := e.latFor(v, "near-ok"); l != 650 {
		t.Fatalf("lat = %v", l)
	}
	e.st.Nodes["near-ok"].LatMs = 0
	if !isInf(e.cost(v, "near-ok", 1<<20)) {
		t.Fatal("unknown latency must not be chosen")
	}
}

func isInf(f float64) bool { return f > 1e300 }
