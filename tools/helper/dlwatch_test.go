package main

import (
	"strings"
	"testing"
	"time"
)

type dlSim struct {
	t     *testing.T
	now   time.Time
	w     *DLWatch
	conns map[string]*ConnInfo
	top   map[string]bool
}

func newDLSim(t *testing.T) *dlSim {
	s := &dlSim{t: t, now: time.Date(2026, 12, 8, 21, 0, 0, 0, time.UTC), conns: map[string]*ConnInfo{}, top: map[string]bool{}}
	s.w = NewDLWatch(DefaultDLWatchConfig(), "", t.Logf)
	s.w.now = func() time.Time { return s.now }
	return s
}

func (s *dlSim) open(id, host, node string) {
	c := &ConnInfo{ID: id, Chains: []string{node, GroupTop1, "RM-下载池", GroupDL}}
	c.Metadata.Host = host
	c.Metadata.Process = "IDMan.exe"
	s.conns[id] = c
}

// step：过 2 秒，每条连接按给定速度（字节/秒）增长。
func (s *dlSim) step(rates map[string]float64) (map[string]time.Time, []string) {
	s.now = s.now.Add(2 * time.Second)
	var list []ConnInfo
	for id, c := range s.conns {
		c.Download += int64(rates[id] * 2)
		list = append(list, *c)
	}
	return s.w.Observe(list, func(n string) bool { return s.top[n] })
}

func TestDLWatchNodeSlowVsSibling(t *testing.T) {
	s := newDLSim(t)
	s.w.cfg.Reconnect = true
	s.open("a1", "files.example", "fast")
	s.open("a2", "files.example", "fast")
	s.open("b1", "files.example", "bad")
	s.top["bad"] = true
	var bans map[string]time.Time
	var kill []string
	for i := 0; i < 45 && len(bans) == 0; i++ {
		rate := 3e6
		if i > 3 {
			rate = 30e3 // bad 从第 8 秒起掉到 30 KB/s
		}
		bans, kill = s.step(map[string]float64{"a1": 4e6, "a2": 4e6, "b1": rate})
	}
	if bans["bad"].IsZero() || !bans["fast"].IsZero() {
		t.Fatalf("bans = %v", bans)
	}
	if len(kill) != 0 {
		t.Fatal("must not kill before the pool switched away")
	}
	s.top["bad"] = false
	_, kill = s.step(map[string]float64{"a1": 4e6, "a2": 4e6, "b1": 30e3})
	if len(kill) != 1 || kill[0] != "b1" {
		t.Fatalf("kill = %v", kill)
	}
	if !strings.Contains(s.w.Report(), "同一个下载走别的节点的每条还有") {
		t.Fatal(s.w.Report())
	}
}

func TestDLWatchCollapseAlone(t *testing.T) {
	s := newDLSim(t)
	s.w.cfg.Reconnect = true
	s.open("c1", "dl.example", "n1")
	s.open("c2", "dl.example", "n1")
	var bans map[string]time.Time
	for i := 0; i < 30 && len(bans) == 0; i++ {
		r := 2e6
		if i >= 5 {
			r = 20e3
		}
		bans, _ = s.step(map[string]float64{"c1": r, "c2": r})
	}
	if bans["n1"].Sub(s.now) < 5*time.Hour {
		t.Fatalf("expected ~6h ban, got %v", bans)
	}
	// 同一个网站换到 n2 后又「单独掉速」→ 多半是网站限速：不拉黑 n2
	delete(s.conns, "c1")
	delete(s.conns, "c2")
	for i := 0; i < 31; i++ {
		s.step(nil) // 让 n1 的记录过期
	}
	s.open("d1", "dl.example", "n2")
	s.open("d2", "dl.example", "n2")
	bans = nil
	got := false
	for i := 0; i < 30; i++ {
		r := 2e6
		if i >= 5 {
			r = 20e3
		}
		b, kill := s.step(map[string]float64{"d1": r, "d2": r})
		if !b["n2"].IsZero() {
			t.Fatal("server-side throttling should not ban the second node")
		}
		if len(kill) > 0 {
			got = true
			break
		}
	}
	if !got {
		t.Fatal("should still reconnect once")
	}
	if !strings.Contains(s.w.Report(), "网站自己限速") {
		t.Fatal(s.w.Report())
	}
}

func TestDLWatchAllSlowTogetherIgnored(t *testing.T) {
	s := newDLSim(t)
	s.open("a", "x.example", "n1")
	s.open("b", "x.example", "n2")
	for i := 0; i < 30; i++ {
		r := 2e6
		if i >= 5 {
			r = 20e3
		}
		if b, k := s.step(map[string]float64{"a": r, "b": r}); len(b) > 0 || len(k) > 0 {
			t.Fatalf("network-wide slowdown must not act: %v %v", b, k)
		}
	}
	if !strings.Contains(s.w.Report(), "一起变慢") {
		t.Fatal(s.w.Report())
	}
}

func TestDLWatchSingleConnNotKilled(t *testing.T) {
	s := newDLSim(t)
	s.open("only", "one.example", "n1")
	for i := 0; i < 30; i++ {
		r := 2e6
		if i >= 5 {
			r = 10e3
		}
		b, k := s.step(map[string]float64{"only": r})
		if len(k) > 0 {
			t.Fatal("single-connection download must not be killed (may not resume)")
		}
		if len(b) > 0 {
			return // 节点照样暂停，只是不关连接
		}
	}
	t.Fatal("node should still be paused")
}

func TestDLWatchSlightlySlowerNotBanned(t *testing.T) {
	s := newDLSim(t)
	s.open("a", "y.example", "fast")
	s.open("b", "y.example", "ok")
	for i := 0; i < 30; i++ {
		if b, _ := s.step(map[string]float64{"a": 8e6, "b": 1.5e6}); len(b) > 0 {
			t.Fatalf("a stable 1.5 MB/s node is not a problem: %v", b)
		}
	}
}

func TestSteerSkipsDLBanned(t *testing.T) {
	e, v := tierEngine(t)
	e.ctl = nil
	rank := e.Ranking(v.nodes)
	if len(rank) == 0 || rank[0] != "dead" && rank[0] != "far-fast" {
		t.Logf("rank %v", rank)
	}
	e.DLBan("far-fast", e.now().Add(time.Hour))
	if !e.isDLBanned("far-fast") || e.isDLBanned("mid-fast") {
		t.Fatal("ban bookkeeping")
	}
	if c := e.costFor(v, "far-fast", Tiers[1]); c < 1e9 {
		t.Fatal("heavy tier must skip nodes that collapse during downloads")
	}
	if c := e.costFor(v, "far-fast", Tiers[0]); c > 1e9 {
		t.Fatal("medium tier (web pages) is unaffected")
	}
}

// 第 14 版：默认不关任何连接；收到过数据后没动静（卡住 / 空着 / 等你点「开始下载」）什么都不做。
func TestDLWatchDefaultNeverKills(t *testing.T) {
	s := newDLSim(t)
	s.open("h1", "z.example", "hk")
	s.open("h2", "z.example", "hk")
	s.open("j1", "z.example", "jp")
	s.open("b1", "z.example", "bad")
	for i := 0; i < 120; i++ {
		hk, bad := 3e6, 3e6
		if i >= 4 {
			hk, bad = 0, 20e3 // hk 空着；bad 掉到 20 KB/s
		}
		b, k := s.step(map[string]float64{"h1": hk, "h2": hk, "j1": 5e6, "b1": bad})
		if len(k) > 0 {
			t.Fatalf("must never close connections by default: %v", k)
		}
		if !b["hk"].IsZero() {
			t.Fatal("idle connections must not pause a node")
		}
	}
	if s.w.Bans["bad"] == nil || s.w.Bans["hk"] != nil {
		t.Fatalf("bans = %+v", s.w.Bans)
	}
	if strings.Contains(s.w.Report(), "关掉") {
		t.Fatal(s.w.Report())
	}
}

func TestDLWatchNoEscalationWhileBanned(t *testing.T) {
	s := newDLSim(t)
	s.open("a", "q.example", "fast")
	s.open("b", "q.example", "slow")
	s.top["slow"] = true
	var first time.Time
	for i := 0; i < 90; i++ {
		b, _ := s.step(map[string]float64{"a": 4e6, "b": 30e3})
		if u := b["slow"]; !u.IsZero() {
			if !first.IsZero() {
				t.Fatalf("banned again while already paused (%v then %v)", first, u)
			}
			first = u
		}
	}
	if first.IsZero() || s.w.Bans["slow"].Strikes != 1 {
		t.Fatalf("strikes = %+v", s.w.Bans["slow"])
	}
}

func TestDLWatchNeverReceivedIsNodeFault(t *testing.T) {
	s := newDLSim(t)
	s.open("a", "cf.example", "ok")
	s.open("b", "cf.example", "cfbad") // 连不上这个网站：一个字节都没收到
	for i := 0; i < 45; i++ {
		if b, _ := s.step(map[string]float64{"a": 4e6}); !b["cfbad"].IsZero() {
			return
		}
	}
	t.Fatal("a node that never delivers while others do should be paused")
}

func TestDLWatchTotals(t *testing.T) {
	s := newDLSim(t)
	for i := 0; i < 4; i++ {
		s.open(string(rune('a'+i)), "t.example", "n"+string(rune('1'+i%2)))
	}
	for i := 0; i < 10; i++ {
		s.step(map[string]float64{"a": 1e6, "b": 1e6, "c": 1e6, "d": 1e6})
	}
	r := s.w.Report()
	if s.w.MaxConns != 4 || s.w.PeakTotal < 3.5e6 || s.w.PeakTotal > 4.5e6 {
		t.Fatalf("max=%d peak=%.0f", s.w.MaxConns, s.w.PeakTotal)
	}
	if !strings.Contains(r, "IDM 合计") || !strings.Contains(r, "调到 16") {
		t.Fatal(r)
	}
}

// 第 16 版：IDM 开很多连接、合计被网站或网络卡住时，各节点分到的快慢不均，不能因此暂停节点
// （v15 一天暂停 36 次：「只有 137 KB/s，别的节点 759 KB/s」）。
func TestDLWatchUnevenShareNotBanned(t *testing.T) {
	s := newDLSim(t)
	rates := map[string]float64{}
	nodes := []float64{137e3, 759e3, 1.0e6, 88e3, 514e3, 160e3}
	for i, r := range nodes {
		id := string(rune('a' + i))
		s.open(id, "big.example", "n"+id)
		rates[id] = r
	}
	for i := 0; i < 90; i++ {
		if b, _ := s.step(rates); len(b) > 0 {
			t.Fatalf("uneven split of a shared bottleneck must not pause nodes: %v", b)
		}
	}
}

func TestDLWatchMaxPaused(t *testing.T) {
	s := newDLSim(t)
	rates := map[string]float64{"fast": 8e6}
	s.open("fast", "m.example", "fast")
	for i := 0; i < 5; i++ {
		id := string(rune('a' + i))
		s.open(id, "m.example", "bad"+id)
		rates[id] = 10e3
	}
	for i := 0; i < 60; i++ {
		s.step(rates)
	}
	if n := s.w.pausedCount(s.now); n != 3 {
		t.Fatalf("at most 3 nodes paused, got %d", n)
	}
	if !strings.Contains(s.w.Report(), "没再暂停") {
		t.Fatal(s.w.Report())
	}
}

func TestDLWatchDropsOldBans(t *testing.T) {
	dir := t.TempDir()
	w := NewDLWatch(DefaultDLWatchConfig(), dir, t.Logf)
	w.Ver = 0
	w.Bans["x"] = &dlBan{Until: time.Now().Add(time.Hour), Strikes: 1}
	w.save()
	w2 := NewDLWatch(DefaultDLWatchConfig(), dir, t.Logf)
	if len(w2.ActiveBans()) != 0 || w2.Ver != 16 {
		t.Fatalf("old bans should be dropped: %+v", w2.Bans)
	}
}

// 第 17 版：同一个下载里各节点每条连接的速度，相对最快的记下来。
func TestDLWatchLearnsRel(t *testing.T) {
	s := newDLSim(t)
	s.open("f1", "big.example", "fast")
	s.open("f2", "big.example", "fast")
	s.open("s1", "big.example", "slow")
	s.open("s2", "big.example", "slow")
	s.open("q1", "capped.example", "x") // 整个下载都慢（网站限速）：不拿来比
	s.open("q2", "capped.example", "y")
	for i := 0; i < 50; i++ {
		s.step(map[string]float64{"f1": 1e6, "f2": 1e6, "s1": 100e3, "s2": 100e3, "q1": 20e3, "q2": 5e3})
	}
	if v, n := s.w.RelOf("fast"); n < 2 || v < 0.99 {
		t.Fatalf("fast rel=%v n=%d", v, n)
	}
	if v, n := s.w.RelOf("slow"); n < 2 || v > 0.15 || v < 0.05 {
		t.Fatalf("slow rel=%v n=%d", v, n)
	}
	if _, n := s.w.RelOf("x"); n != 0 {
		t.Fatal("a download that is slow on every node says nothing about nodes")
	}
	if !strings.Contains(s.w.Report(), "相当于最快节点的") {
		t.Log(s.w.Report()) // 只有下载量 > 1 MB 的节点才列出来
	}
	s.now = s.now.Add(13 * time.Hour)
	if _, n := s.w.RelOf("slow"); n != 0 {
		t.Fatal("stale measurements should be forgotten")
	}
}
