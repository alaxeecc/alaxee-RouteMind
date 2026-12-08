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
	s.open("a1", "files.example", "fast")
	s.open("a2", "files.example", "fast")
	s.open("b1", "files.example", "bad")
	s.top["bad"] = true
	var bans map[string]time.Time
	var kill []string
	for i := 0; i < 15 && len(bans) == 0; i++ {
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
	if !strings.Contains(s.w.Report(), "同一个下载走别的节点的还有") {
		t.Fatal(s.w.Report())
	}
}

func TestDLWatchCollapseAlone(t *testing.T) {
	s := newDLSim(t)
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

// 第 13 版：收到过数据后 15 秒没动静 → 只重连，不暂停节点；30 分钟里第 3 次才暂停。
func TestDLWatchZeroAfterDataOnlyReconnects(t *testing.T) {
	s := newDLSim(t)
	s.open("h1", "z.example", "hk")
	s.open("j1", "z.example", "jp")
	killed := 0
	for round := 0; round < 3; round++ {
		var bans map[string]time.Time
		for i := 0; i < 40; i++ {
			r := 3e6
			if i >= 4 {
				r = 0 // hk 的连接下完一段后空着（或卡住）
			}
			b, k := s.step(map[string]float64{"h1": r, "j1": 5e6})
			if len(b) > 0 {
				bans = b
			}
			if len(k) > 0 {
				killed++
				for _, id := range k {
					delete(s.conns, id)
				}
				break
			}
		}
		if round < 2 && len(bans) > 0 {
			t.Fatalf("round %d: idle/stalled connection must not pause the node: %v", round, bans)
		}
		if round == 2 && bans["hk"].IsZero() {
			t.Fatal("third stall within 30 min should pause the node")
		}
		s.open("h1", "z.example", "hk") // IDM 重连
		s.w.keys = map[string]*dlKey{}
		s.w.hosts["z.example"].rescues = nil
	}
	if killed < 2 {
		t.Fatalf("should reconnect, killed=%d", killed)
	}
}

func TestDLWatchNoEscalationWhileBanned(t *testing.T) {
	s := newDLSim(t)
	s.open("a", "q.example", "fast")
	s.open("b", "q.example", "slow")
	s.top["slow"] = true
	var first time.Time
	for i := 0; i < 90; i++ {
		b, _ := s.step(map[string]float64{"a": 4e6, "b": 100e3})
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
	for i := 0; i < 20; i++ {
		if b, _ := s.step(map[string]float64{"a": 4e6}); !b["cfbad"].IsZero() {
			return
		}
	}
	t.Fatal("a node that never delivers while others do should be paused")
}
