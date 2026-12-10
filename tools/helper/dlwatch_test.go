package main

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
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

func TestDLWatchIgnoresFutureHostEventsAndBanTimes(t *testing.T) {
	s := newDLSim(t)
	s.open("c1", "dl.example", "n1")
	s.open("c2", "dl.example", "n1")
	s.w.hosts["dl.example"] = &dlHost{faults: []dlFault{{at: s.now.Add(time.Hour), node: "other-node"}}}
	s.w.Bans["n1"] = &dlBan{Until: s.now.Add(-time.Hour), Strikes: 5, Last: s.now.Add(time.Hour)}

	var bans map[string]time.Time
	for i := 0; i < 40 && len(bans) == 0; i++ {
		rate := 2e6
		if i >= 5 {
			rate = 20e3
		}
		bans, _ = s.step(map[string]float64{"c1": rate, "c2": rate})
	}
	if bans["n1"].IsZero() || bans["n1"].Sub(s.now) != s.w.cfg.BanBase {
		t.Fatalf("future event should not suppress a fresh base-length ban: now=%v bans=%v", s.now, bans)
	}
	if got := s.w.Bans["n1"]; got.Strikes != 1 {
		t.Fatalf("future last-ban time must not carry old strikes: %+v", got)
	}
	if n := len(s.w.Events); n == 0 || s.w.Events[n-1].Kind != "alone" {
		t.Fatalf("future host fault should not relabel the event: %+v", s.w.Events)
	}
}

func TestDLWatchSameHostRateDifferenceIsObservationalOnly(t *testing.T) {
	s := newDLSim(t)
	s.w.cfg.Reconnect = true // 即使手动打开，单纯的同主机对照也不得入关闭队列
	s.open("a1", "files.example", "fast")
	s.open("a2", "files.example", "fast")
	s.open("b1", "files.example", "slow")
	s.top["slow"] = true
	for i := 0; i < 45; i++ {
		rate := 3e6
		if i > 3 {
			rate = 30e3 // 两条同主机路径对应的可能是不同文件/需求
		}
		bans, kill := s.step(map[string]float64{"a1": 4e6, "a2": 4e6, "b1": rate})
		if len(bans) != 0 {
			t.Fatalf("same-host rate difference alone must not pause a node: %v", bans)
		}
		if len(kill) != 0 {
			t.Fatalf("same-host rate difference alone must not queue reconnects: %v", kill)
		}
	}
	if s.w.Bans["slow"] != nil {
		t.Fatalf("no persisted ban expected for ambiguous same-host comparison: %+v", s.w.Bans["slow"])
	}
	comparisons := 0
	for _, ev := range s.w.Events {
		if ev.Kind == "compare" && ev.Node == "slow" {
			comparisons++
		}
	}
	if comparisons != 1 {
		t.Fatalf("expected one rate-limited diagnostic comparison event, got %d: %+v", comparisons, s.w.Events)
	}
	if !strings.Contains(s.w.Report(), "仅记录观察、不暂停节点") {
		t.Fatal(s.w.Report())
	}
}

func TestDLWatchNormalizesTrailingDotForSameHostProtection(t *testing.T) {
	s := newDLSim(t)
	s.w.cfg.Reconnect = true
	s.open("fast", "files.example", "fast")
	s.open("slow", " FILES.EXAMPLE. ", "slow")
	s.top["slow"] = true
	for i := 0; i < 45; i++ {
		slowRate := 3e6
		if i > 3 {
			slowRate = 30e3
		}
		bans, kill := s.step(map[string]float64{"fast": 4e6, "slow": slowRate})
		if len(bans) != 0 || len(kill) != 0 {
			t.Fatalf("DNS trailing-dot aliases of the same host must not trigger a pause or reconnect: bans=%v kill=%v", bans, kill)
		}
	}
	if s.w.Bans["slow"] != nil {
		t.Fatalf("same-host trailing-dot alias must remain observational: %+v", s.w.Bans["slow"])
	}
	foundCompare := false
	for _, ev := range s.w.Events {
		foundCompare = foundCompare || ev.Kind == "compare" && ev.Node == "slow"
	}
	if !foundCompare {
		t.Fatalf("normalized host paths should remain available as a diagnostic comparison: %+v", s.w.Events)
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
	// 同一可见主机上另一条路径随后也变慢：沿用 host-level 保护上限，但不据此断言根因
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
			t.Fatal("this synthetic repeat-fault case should not add a second node ban")
		}
		if len(kill) > 0 {
			got = true
			break
		}
	}
	if !got {
		t.Fatal("should still reconnect once")
	}
	if !strings.Contains(s.w.Report(), "原因未知") {
		t.Fatal(s.w.Report())
	}
}

func TestDLWatchAllSlowTogetherIgnored(t *testing.T) {
	s := newDLSim(t)
	s.open("a", "x.example", "n1")
	s.open("b", "x.example", "n2")
	s.w.hosts["x.example"] = &dlHost{together: s.now.Add(time.Hour)} // invalid future cooldown must not suppress a new record
	for i := 0; i < 30; i++ {
		r := 2e6
		if i >= 5 {
			r = 20e3
		}
		if b, k := s.step(map[string]float64{"a": r, "b": r}); len(b) > 0 || len(k) > 0 {
			t.Fatalf("network-wide slowdown must not act: %v %v", b, k)
		}
	}
	if !strings.Contains(s.w.Report(), "共同瓶颈只是可能") {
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
		if len(b) > 0 {
			t.Fatalf("ambiguous same-host paths must not pause nodes: %v", b)
		}
	}
	if len(s.w.Bans) != 0 {
		t.Fatalf("no node ban expected from the same-host comparison: %+v", s.w.Bans)
	}
	if strings.Contains(s.w.Report(), "关掉") {
		t.Fatal(s.w.Report())
	}
}

func TestDLWatchNoEscalationWhileBanned(t *testing.T) {
	s := newDLSim(t)
	s.open("a", "q.example", "slow")
	s.top["slow"] = true
	var first time.Time
	for i := 0; i < 90; i++ {
		rate := 4e6
		if i >= 4 {
			rate = 30e3
		}
		b, _ := s.step(map[string]float64{"a": rate})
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

func TestDLWatchNeverReceivedWithFastSiblingIsAmbiguous(t *testing.T) {
	s := newDLSim(t)
	s.open("a", "cf.example", "ok")
	s.open("b", "cf.example", "cfbad") // 也可能是另一个文件/分片：本连接未收到字节
	for i := 0; i < 45; i++ {
		if b, _ := s.step(map[string]float64{"a": 4e6}); len(b) != 0 {
			t.Fatalf("a fast same-host path does not prove this node is faulty: %v", b)
		}
	}
	if s.w.Bans["cfbad"] != nil {
		t.Fatalf("ambiguous comparison should not persist a ban: %+v", s.w.Bans["cfbad"])
	}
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
	if !strings.Contains(r, "可比较窗口") || !strings.Contains(r, "短连接可能漏计") {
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
	rates := map[string]float64{}
	for i := 0; i < 5; i++ {
		id := string(rune('a' + i))
		node := "bad" + id
		s.open(id, node+".example", node) // 每条路径没有同主机对照，单独覆盖暂停上限
		rates[id] = 2e6
	}
	for i := 0; i < 60; i++ {
		if i >= 4 {
			for id := range rates {
				rates[id] = 10e3
			}
		}
		s.step(rates)
	}
	if n := s.w.pausedCount(s.now); n != 3 {
		t.Fatalf("at most 3 nodes paused, got %d", n)
	}
	if !strings.Contains(s.w.Report(), "达到同时暂停上限后又有") {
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

func TestDLWatchDropsNullPersistedRecords(t *testing.T) {
	dir := t.TempDir()
	data := `{"ver":16,"bans":{"null":null,"live":{"until":"2035-01-01T00:00:00Z","strikes":2}},"use":{"null":null,"node":{"bytes":2097152,"secs":5}},"rel":{"null":null}}`
	if err := os.WriteFile(filepath.Join(dir, "download.json"), []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	w := NewDLWatch(DefaultDLWatchConfig(), dir, t.Logf)
	now := time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)
	w.now = func() time.Time { return now }
	if got := w.ActiveBans(); len(got) != 1 || got["live"].IsZero() {
		t.Fatalf("valid ban should survive, null ban should be discarded: %v", got)
	}
	if _, ok := w.Bans["null"]; ok {
		t.Fatal("null ban entry was not discarded")
	}
	if _, ok := w.Use["null"]; ok {
		t.Fatal("null usage entry was not discarded")
	}
	if !strings.Contains(w.Report(), "node") {
		t.Fatal("valid usage history should remain reportable")
	}
	if v, n := w.RelOf("null"); v != 0 || n != 0 {
		t.Fatalf("null relative score should be unknown, got %v %d", v, n)
	}
}

// 第 17 版行为回归：记录同一可见主机上不同路径的每连接速率比；不证明这些连接属于同一文件。
func TestDLWatchLearnsRel(t *testing.T) {
	s := newDLSim(t)
	s.open("f1", "big.example", "fast")
	s.open("f2", "big.example", "fast")
	s.open("s1", "big.example", "slow")
	s.open("s2", "big.example", "slow")
	s.open("q1", "capped.example", "x") // 合成的低速对照：低于门槛时不生成相对值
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
		t.Fatal("the synthetic below-threshold case should not produce a relative score; its cause is unknown")
	}
	if !strings.Contains(s.w.Report(), "同主机相对传输观察") {
		t.Log(s.w.Report()) // 只有下载量 > 1 MB 的节点才列出来
	}
	s.now = s.now.Add(13 * time.Hour)
	if _, n := s.w.RelOf("slow"); n != 0 {
		t.Fatal("stale measurements should be forgotten")
	}
}

// 反例：同主机不代表同一文件。连接快照不含文件路径/分片身份；不同需求的速率差异仍可能产生低相对值。
// 相对值保留为诊断报告，不应被当成节点能力或选路证据。
func TestDLRelSameHostDoesNotProveSameDownload(t *testing.T) {
	s := newDLSim(t)
	s.open("file-a", "shared.example", "node-a")
	s.open("file-b", "shared.example", "node-b")
	for i := 0; i < 50; i++ {
		bans, killed := s.step(map[string]float64{"file-a": 2e6, "file-b": 30e3})
		if len(bans) != 0 {
			t.Fatalf("ambiguous same-host difference must not create a node ban: %v", bans)
		}
		if len(killed) != 0 {
			t.Fatal("default configuration must not close IDM connections")
		}
	}
	fast, nf := s.w.RelOf("node-a")
	slow, ns := s.w.RelOf("node-b")
	if nf < 2 || ns < 2 || fast < .99 || slow >= .3 {
		t.Fatalf("expected relative observations without proving same-download identity, got a=%v/%d b=%v/%d", fast, nf, slow, ns)
	}
	if !strings.Contains(s.w.Report(), "同主机相对传输观察") {
		t.Fatal("relative observations should remain visible as diagnostic data")
	}
}

func TestDLWatchUnknownHostsDoNotGenerateNodeJudgments(t *testing.T) {
	s := newDLSim(t)
	s.open("a", "", "node-a")
	s.open("b", "", "node-b")
	for i := 0; i < 60; i++ {
		// 模拟无法识别目标的连接；它们可能属于完全不同的服务器。
		bans, kill := s.step(map[string]float64{"a": 2e6, "b": 30e3})
		if len(bans) != 0 || len(kill) != 0 {
			t.Fatalf("unknown target: bans=%v kill=%v", bans, kill)
		}
	}
	for _, n := range []string{"node-a", "node-b"} {
		if _, count := s.w.RelOf(n); count != 0 {
			t.Fatalf("unknown target should not train %s", n)
		}
	}
	if s.w.MaxConns != 2 || s.w.Use["node-a"].Bytes == 0 {
		t.Fatal("reporting should still observe unknown targets")
	}
}

func TestDLWatchUnknownHostDropDoesNotBan(t *testing.T) {
	s := newDLSim(t)
	s.open("a", "", "node-a")
	for i := 0; i < 60; i++ {
		rate := 2e6
		if i >= 10 {
			rate = 30e3
		}
		bans, kill := s.step(map[string]float64{"a": rate})
		if len(bans) != 0 || len(kill) != 0 {
			t.Fatalf("unknown target: bans=%v kill=%v", bans, kill)
		}
	}
}

func TestDLWatchPrunesFutureFaultsRescuesAndEvents(t *testing.T) {
	now := time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)
	after := now.Add(-10 * time.Minute)
	future := now.Add(time.Minute)
	old := after.Add(-time.Second)

	faults := pruneFaults([]dlFault{
		{at: now.Add(-time.Minute), node: "recent"},
		{at: future, node: "future"},
		{at: old, node: "old"},
	}, after, now)
	if len(faults) != 1 || faults[0].node != "recent" {
		t.Fatalf("fault window = %+v", faults)
	}
	rescues := pruneTimes([]time.Time{now.Add(-time.Minute), future, old}, after, now)
	if len(rescues) != 1 || !rescues[0].Equal(now.Add(-time.Minute)) {
		t.Fatalf("rescue window = %v", rescues)
	}

	w := NewDLWatch(DefaultDLWatchConfig(), "", nil)
	w.now = func() time.Time { return now }
	w.Events = []DLEvent{
		{At: now.Add(-time.Hour), Kind: "node", Node: "recent-node"},
		{At: future, Kind: "node", Node: "future-node"},
		{At: now.Add(-73 * time.Hour), Kind: "node", Node: "old-node"},
	}
	report := w.Report()
	if !strings.Contains(report, "recent-node") || strings.Contains(report, "future-node") || strings.Contains(report, "old-node") {
		t.Fatalf("report included invalid event time: %s", report)
	}
	w.pruneEvents(now)
	if len(w.Events) != 1 || w.Events[0].Node != "recent-node" {
		t.Fatalf("event retention = %+v", w.Events)
	}
	w.addEvent(DLEvent{At: future, Kind: "node", Node: "rejected-future"})
	if len(w.Events) != 1 {
		t.Fatalf("future event was appended: %+v", w.Events)
	}
}

func TestDLWatchDropsFuturePersistedEvents(t *testing.T) {
	dir := t.TempDir()
	state := &DLWatch{Ver: 16, Events: []DLEvent{{At: time.Now().Add(time.Hour), Kind: "node", Node: "future-node"}}}
	data, err := json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "download.json"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	loaded := NewDLWatch(DefaultDLWatchConfig(), dir, t.Logf)
	if len(loaded.Events) != 0 || strings.Contains(loaded.Report(), "future-node") {
		t.Fatalf("future persisted events survived load: %+v", loaded.Events)
	}
}

func TestDLWatchFutureRelTimestampDoesNotDelayLearning(t *testing.T) {
	s := newDLSim(t)
	s.w.cfg.Window = 10 * time.Second
	s.w.relAt = s.now.Add(time.Hour)
	if s.w.learnRel(s.now) || !s.w.relAt.Equal(s.now) {
		t.Fatalf("future learning timestamp was treated as a recent observation: %v", s.w.relAt)
	}
}

func TestDLWatchFutureUsageDateResetsCounters(t *testing.T) {
	s := newDLSim(t)
	s.w.UseDay = s.now.Add(time.Hour)
	s.w.Use = map[string]*dlNodeUse{"old": {Bytes: 2 << 20, Secs: 12}}
	s.w.BusyBytes, s.w.BusySecs, s.w.ViaSmart = 3<<20, 15, 1<<20
	s.w.Observe(nil, nil)
	if len(s.w.Use) != 0 || !s.w.UseDay.Equal(s.now) || s.w.BusyBytes != 0 || s.w.BusySecs != 0 || s.w.ViaSmart != 0 {
		t.Fatalf("future usage date kept stale counters: day=%v use=%v busy=%d/%v via=%d", s.w.UseDay, s.w.Use, s.w.BusyBytes, s.w.BusySecs, s.w.ViaSmart)
	}
}

func TestDLRelRejectsFutureStaleAndInvalidValues(t *testing.T) {
	s := newDLSim(t)
	cases := []struct {
		name  string
		r     *dlRel
		valid bool
	}{
		{"valid", &dlRel{V: .5, N: 2, At: s.now, StableCount: true}, true},
		{"boundary", &dlRel{V: 0, N: 1, At: s.now.Add(-relFresh), StableCount: true}, true},
		{"legacy without stable count", &dlRel{V: .5, N: 10, At: s.now}, false},
		{"future", &dlRel{V: .1, N: 3, At: s.now.Add(time.Second), StableCount: true}, false},
		{"stale", &dlRel{V: .1, N: 3, At: s.now.Add(-relFresh - time.Second), StableCount: true}, false},
		{"no time", &dlRel{V: .1, N: 3, StableCount: true}, false},
		{"no samples", &dlRel{V: .1, N: 0, At: s.now, StableCount: true}, false},
		{"negative", &dlRel{V: -.1, N: 2, At: s.now, StableCount: true}, false},
		{"over one", &dlRel{V: 1.01, N: 2, At: s.now, StableCount: true}, false},
		{"nan", &dlRel{V: math.NaN(), N: 2, At: s.now, StableCount: true}, false},
		{"nil", nil, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s.w.Rel[tc.name] = tc.r
			_, n := s.w.RelOf(tc.name)
			if (n > 0) != tc.valid {
				t.Fatalf("count=%d valid=%v", n, tc.valid)
			}
		})
	}
}

func TestDLRelNewObservationDoesNotBlendWithFutureRecord(t *testing.T) {
	s := newDLSim(t)
	s.w.Rel["b"] = &dlRel{V: 1, N: 10, At: s.now.Add(24 * time.Hour), StableCount: true}
	s.open("a", "known.example", "a")
	s.open("b", "known.example", "b")
	for i := 0; i < 20; i++ {
		s.step(map[string]float64{"a": 2e6, "b": 200e3})
	}
	v, n := s.w.RelOf("b")
	if n != 1 || math.Abs(v-.1) > .001 {
		t.Fatalf("future record blended: value=%v count=%d", v, n)
	}
}

func TestDLObservationGapRebaselinesWithoutErasingHistory(t *testing.T) {
	s := newDLSim(t)
	s.open("a", "files.example", "node-a")
	for i := 0; i < 5; i++ {
		s.step(map[string]float64{"a": 1e6})
	}
	if busy, known := s.w.Busy(); !known || !busy {
		t.Fatalf("before gap: %v %v", busy, known)
	}
	oldBytes := s.w.Use["node-a"].Bytes
	s.w.Rel["old"] = &dlRel{V: .5, N: 3, At: s.now, StableCount: true}
	s.w.Bans["old"] = &dlBan{Until: s.now.Add(time.Hour)}
	s.w.pending = []dlPending{{ids: []string{"old-connection"}}}
	s.w.hosts["files.example"].rescues = []time.Time{s.now}
	s.w.observationGap()
	if _, known := s.w.Busy(); known {
		t.Fatal("gap must make IDM activity unknown")
	}
	if len(s.w.pending) != 0 || len(s.w.keys) != 0 || len(s.w.hosts["files.example"].rescues) != 1 {
		t.Fatal("gap must drop pending actions and keep rescue cap")
	}
	if _, n := s.w.RelOf("old"); n != 3 || len(s.w.ActiveBans()) != 1 {
		t.Fatal("gap must preserve existing persistent decisions")
	}
	s.conns["a"].Download += 100 << 20 // 盲区内的累计值未知
	bans, killed := s.step(map[string]float64{"a": 1e6})
	if len(bans) != 0 || len(killed) != 0 || s.w.Use["node-a"].Bytes != oldBytes {
		t.Fatalf("gap bytes/actions used: bans=%v killed=%v bytes=%d", bans, killed, s.w.Use["node-a"].Bytes)
	}
	if _, known := s.w.Busy(); known {
		t.Fatal("one baseline snapshot must not establish activity")
	}
	for i := 0; i < 3; i++ {
		s.step(map[string]float64{"a": 1e6})
	}
	if busy, known := s.w.Busy(); !known || !busy {
		t.Fatalf("activity should recover after fresh windows: %v %v", busy, known)
	}
	if s.w.Use["node-a"].Bytes <= oldBytes {
		t.Fatal("newly observed bytes should still be counted")
	}
}

func TestDLWatchClockRollbackRebaselinesWindowSamples(t *testing.T) {
	s := newDLSim(t)
	s.open("a", "files.example", "node-a")
	for i := 0; i < 5; i++ {
		s.step(map[string]float64{"a": 1e6})
	}
	before := s.w.Use["node-a"].Bytes
	lastAt := s.w.lastAt
	s.w.pending = []dlPending{{ids: []string{"stale-connection"}}}
	s.w.hosts["files.example"].faults = []dlFault{{at: lastAt, node: "node-a"}}

	s.now = lastAt.Add(-time.Minute)
	bans, killed := s.step(map[string]float64{"a": 1e6})
	key := s.w.keys["files.example\x00node-a"]
	if len(bans) != 0 || len(killed) != 0 || s.w.allCum != before || len(s.w.pending) != 0 || key == nil || len(key.samples) != 1 {
		t.Fatalf("clock rollback mixed old windows: bans=%v killed=%v all=%d/%d pending=%v key=%+v", bans, killed, s.w.allCum, before, s.w.pending, key)
	}
}

func TestDLWatchStartupDoesNotCountExistingConnectionLifetime(t *testing.T) {
	s := newDLSim(t)
	s.open("a", "files.example", "node")
	s.conns["a"].Download = 1 << 30
	bans, kill := s.step(nil)
	if len(bans) != 0 || len(kill) != 0 || s.w.Use["node"].Bytes != 0 || s.w.allCum != 0 {
		t.Fatalf("initial cumulative count: %v %v %d", bans, kill, s.w.Use["node"].Bytes)
	}
	s.step(map[string]float64{"a": 1e6})
	if s.w.Use["node"].Bytes != 2e6 {
		t.Fatalf("new bytes=%d", s.w.Use["node"].Bytes)
	}
}

func TestDLPerConnectionRateRequiresStableConnectionCount(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 10, 0, time.UTC)
	stableSet := activeIDSetHash([]string{"a1", "a2"})
	stable := &dlKey{cum: 20 << 20, active: []string{"a1", "a2"}, samples: []dlSample{
		{at: now.Add(-10 * time.Second), cum: 0, active: 2, activeSet: stableSet},
		{at: now.Add(-5 * time.Second), cum: 10 << 20, active: 2, activeSet: stableSet},
		{at: now, cum: 20 << 20, active: 2, activeSet: stableSet},
	}}
	got := stable.ratePerConnSince(now, 10*time.Second)
	want := float64(1 << 20)
	if math.Abs(got-want) > 1 {
		t.Fatalf("stable per-connection rate=%v, want %v", got, want)
	}
	reordered := &dlKey{cum: 20 << 20, active: []string{"a2", "a1"}, samples: []dlSample{
		{at: now.Add(-10 * time.Second), cum: 0, active: 2, activeSet: stableSet},
		{at: now.Add(-5 * time.Second), cum: 10 << 20, active: 2, activeSet: stableSet},
		{at: now, cum: 20 << 20, active: 2, activeSet: stableSet},
	}}
	if got := reordered.ratePerConnSince(now, 10*time.Second); math.Abs(got-want) > 1 {
		t.Fatalf("order-only change should remain comparable, got %v", got)
	}
	changed := &dlKey{cum: 20 << 20, active: []string{"a1"}, samples: []dlSample{
		{at: now.Add(-10 * time.Second), cum: 0, active: 2, activeSet: stableSet},
		{at: now.Add(-5 * time.Second), cum: 10 << 20, active: 1, activeSet: activeIDSetHash([]string{"a1"})},
		{at: now, cum: 20 << 20, active: 1, activeSet: activeIDSetHash([]string{"a1"})},
	}}
	if got := changed.ratePerConnSince(now, 10*time.Second); got >= 0 {
		t.Fatalf("changing connection count must be unknown, got %v", got)
	}
	replaced := &dlKey{cum: 20 << 20, active: []string{"a1", "a3"}, samples: []dlSample{
		{at: now.Add(-10 * time.Second), cum: 0, active: 2, activeSet: stableSet},
		{at: now.Add(-5 * time.Second), cum: 10 << 20, active: 2, activeSet: activeIDSetHash([]string{"a1", "a3"})},
		{at: now, cum: 20 << 20, active: 2, activeSet: activeIDSetHash([]string{"a3", "a1"})},
	}}
	if got := replaced.ratePerConnSince(now, 10*time.Second); got >= 0 {
		t.Fatalf("replacing one connection without changing count must be unknown, got %v", got)
	}
}

func TestDLWatchDoesNotLearnAcrossConnectionCountChange(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 10, 0, time.UTC)
	w := NewDLWatch(DefaultDLWatchConfig(), "", nil)
	w.cfg.Window = 10 * time.Second
	w.relAt = now.Add(-10 * time.Second)
	w.keys = map[string]*dlKey{
		"shared.example\x00node-a": {host: "shared.example", node: "node-a", first: now.Add(-10 * time.Second), cum: 20 << 20, active: []string{"a1"}, samples: []dlSample{
			{at: now.Add(-10 * time.Second), cum: 0, active: 2, activeSet: activeIDSetHash([]string{"a1", "a2"})},
			{at: now.Add(-5 * time.Second), cum: 10 << 20, active: 1, activeSet: activeIDSetHash([]string{"a1"})},
			{at: now, cum: 20 << 20, active: 1, activeSet: activeIDSetHash([]string{"a1"})},
		}},
		"shared.example\x00node-b": {host: "shared.example", node: "node-b", first: now.Add(-10 * time.Second), cum: 20 << 20, active: []string{"b1"}, samples: []dlSample{
			{at: now.Add(-10 * time.Second), cum: 0, active: 1, activeSet: activeIDSetHash([]string{"b1"})},
			{at: now.Add(-5 * time.Second), cum: 10 << 20, active: 1, activeSet: activeIDSetHash([]string{"b1"})},
			{at: now, cum: 20 << 20, active: 1, activeSet: activeIDSetHash([]string{"b1"})},
		}},
	}
	if w.learnRel(now) || len(w.Rel) != 0 {
		t.Fatalf("unmatched windows must not train a relative score: learned=%v rel=%v", w.Rel, len(w.Rel))
	}
}

func TestDLRelLegacyPersistedValueIsIgnored(t *testing.T) {
	dir := t.TempDir()
	legacy := `{"ver":16,"rel":{"legacy-node":{"v":0.1,"n":20,"at":"2026-12-08T21:00:00Z"}}}`
	w := NewDLWatch(DefaultDLWatchConfig(), dir, t.Logf)
	if err := os.WriteFile(w.path(), []byte(legacy), 0o600); err != nil {
		t.Fatal(err)
	}
	loaded := NewDLWatch(DefaultDLWatchConfig(), dir, t.Logf)
	loaded.now = func() time.Time { return time.Date(2026, 12, 8, 21, 0, 0, 0, time.UTC) }
	if value, count := loaded.RelOf("legacy-node"); value != 0 || count != 0 {
		t.Fatalf("old relative score without stable-count evidence must be unknown: %v/%d", value, count)
	}
}
