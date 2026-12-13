package main

import (
	"encoding/json"
	"math"
	"os"
	"sync"
	"testing"
	"time"
)

func testEngine(t *testing.T, now time.Time) *Engine {
	cfg := DefaultConfig()
	cfg.DataDir = t.TempDir()
	return &Engine{cfg: cfg, st: &State{Nodes: map[string]*NodeStat{}}, logf: func(string, ...any) {}, now: func() time.Time { return now }}
}

func TestLoadStateDropsLegacyDownloadPoolIncumbent(t *testing.T) {
	now := time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)
	e := testEngine(t, now)
	legacy := &State{
		Nodes:  map[string]*NodeStat{"measured": {EWMA: 42, Samples: 1, LastTested: now}},
		Top:    []string{"legacy-relative-choice"},
		Browse: []string{"browser-choice"},
		Tiers:  map[string][]string{"均衡优选": {"tier-choice"}},
	}
	data, err := json.Marshal(legacy)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(e.statePath(), data, 0o600); err != nil {
		t.Fatal(err)
	}

	loaded := e.loadState()
	if len(loaded.Top) != 0 || loaded.DownloadPolicy != downloadPoolPolicyVersion {
		t.Fatalf("legacy incumbent not invalidated: top=%v policy=%d", loaded.Top, loaded.DownloadPolicy)
	}
	if loaded.Nodes["measured"] == nil || loaded.Nodes["measured"].EWMA != 42 || len(loaded.Browse) != 1 || loaded.Browse[0] != "browser-choice" || len(loaded.Tiers["均衡优选"]) != 1 || loaded.Tiers["均衡优选"][0] != "tier-choice" {
		t.Fatalf("unrelated state should be preserved: %+v", loaded)
	}

	loaded.Top = []string{"probe-policy-choice"}
	e.st = loaded
	e.saveState()
	reloaded := e.loadState()
	if len(reloaded.Top) != 1 || reloaded.Top[0] != "probe-policy-choice" || reloaded.DownloadPolicy != downloadPoolPolicyVersion {
		t.Fatalf("current policy state should retain its incumbent: top=%v policy=%d", reloaded.Top, reloaded.DownloadPolicy)
	}
}

func TestControllerPointerCanBeReadDuringReconnect(t *testing.T) {
	e := &Engine{}
	first, second := &Ctl{}, &Ctl{}
	e.setController(first)

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 1000; i++ {
			if i%2 == 0 {
				e.setController(first)
			} else {
				e.setController(second)
			}
		}
	}()
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 1000; j++ {
				if got := e.controller(); got != first && got != second {
					t.Errorf("unexpected controller pointer: %p", got)
				}
			}
		}()
	}
	wg.Wait()
}

func TestSmartFallbackDoesNotDependOnMemberOrder(t *testing.T) {
	cases := []struct {
		name    string
		members []string
		proxies map[string]ProxyInfo
		want    string
	}{
		{
			name:    "prefer named Smart group",
			members: []string{"node", "OTHER-SMART", "SMART-NEXUS"},
			proxies: map[string]ProxyInfo{
				"node":        {Name: "node", Type: "VLESS"},
				"OTHER-SMART": {Name: "OTHER-SMART", Type: "Smart"},
				"SMART-NEXUS": {Name: "SMART-NEXUS", Type: "Smart"},
			},
			want: "SMART-NEXUS",
		},
		{
			name:    "use custom Smart group when present",
			members: []string{"node", "AUTO-SMART"},
			proxies: map[string]ProxyInfo{
				"node":       {Name: "node", Type: "VLESS"},
				"AUTO-SMART": {Name: "AUTO-SMART", Type: "smart"},
			},
			want: "AUTO-SMART",
		},
		{
			name:    "legacy fallback when no Smart group exists",
			members: []string{"node", "selector"},
			proxies: map[string]ProxyInfo{
				"node":     {Name: "node", Type: "VLESS"},
				"selector": {Name: "selector", Type: "Selector"},
			},
			want: "node",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			px := map[string]ProxyInfo{
				GroupProbe: {Name: GroupProbe, All: []string{"node"}},
				GroupTop1:  {Name: GroupTop1, Type: "Selector", All: tc.members},
			}
			for name, info := range tc.proxies {
				px[name] = info
			}
			v, err := groupsViewFrom(px)
			if err != nil {
				t.Fatal(err)
			}
			if v.fallback != tc.want {
				t.Fatalf("fallback=%q, want %q", v.fallback, tc.want)
			}
		})
	}
}

func TestScoreDecayAndFails(t *testing.T) {
	now := time.Now()
	e := testEngine(t, now)
	e.st.Nodes["a"] = &NodeStat{EWMA: 40, Samples: 3, LastTested: now.Add(-time.Hour)}
	e.st.Nodes["b"] = &NodeStat{EWMA: 40, Samples: 3, LastTested: now.Add(-7 * time.Hour)}
	e.st.Nodes["c"] = &NodeStat{EWMA: 40, Samples: 3, LastTested: now.Add(-25 * time.Hour)}
	e.st.Nodes["d"] = &NodeStat{EWMA: 40, Samples: 3, Fails: 2, LastTested: now}
	if e.Score("a") != 40 || e.Score("b") != 30 || e.Score("c") != 20 || e.Score("d") != 0 {
		t.Fatalf("scores: %v %v %v %v", e.Score("a"), e.Score("b"), e.Score("c"), e.Score("d"))
	}
	if e.Score("missing") != 0 {
		t.Fatal("untested node must score 0")
	}
}

func TestRecordEWMA(t *testing.T) {
	e := testEngine(t, time.Now())
	e.record("n", ProbeResult{Mbps: 10})
	e.record("n", ProbeResult{Mbps: 30})
	if got := e.st.Nodes["n"].EWMA; got != 20 {
		t.Fatalf("ewma=%v", got)
	}
	e.record("n", ProbeResult{Err: errTest})
	e.record("n", ProbeResult{Err: errTest})
	if e.Score("n") != 0 {
		t.Fatal("two consecutive failures must zero the score")
	}
	e.record("n", ProbeResult{Mbps: 30})
	if e.Score("n") != 25 {
		t.Fatalf("recovered score=%v", e.Score("n"))
	}
}

type testErr struct{}

func (testErr) Error() string { return "x" }

var errTest = testErr{}

func TestDecide(t *testing.T) {
	start := time.Now()
	now := start.Add(5 * time.Minute)
	e := testEngine(t, now)
	// 从没完整测过 → 马上完整测速（启动延迟过后）
	if run, full := e.Decide(0, start); !run || !full {
		t.Fatal("first run must be full")
	}
	if run, _ := e.Decide(0, now); run {
		t.Fatal("must wait startup delay")
	}
	e.st.LastFull, e.st.LastRound, e.st.DownMark = now.Add(-time.Hour), now.Add(-61*time.Minute), 100
	// 没用网 → 不测
	if run, _ := e.Decide(100+1<<20, start); run {
		t.Fatal("idle user must not trigger a round")
	}
	// 用了网，1 小时到了 → 快速复测
	if run, full := e.Decide(100+30<<20, start); !run || full {
		t.Fatal("active user must trigger quick round")
	}
	// 12 小时到了 → 完整测速
	e.st.LastFull = now.Add(-13 * time.Hour)
	if run, full := e.Decide(100+30<<20, start); !run || !full {
		t.Fatal("must trigger full round after 12h")
	}
	// 完整测速被打断过 → 即使没用网也接着测
	e.st.LastFull, e.st.FullStart = now.Add(-time.Hour), now.Add(-10*time.Minute)
	if run, full := e.Decide(100, start); !run || !full {
		t.Fatal("interrupted full round must resume")
	}
	e.st.FullStart = time.Time{}
	e.st.LastFull = now.Add(-13 * time.Hour)
	// 内核重启，计数器变小
	e.st.DownMark = 1 << 30
	if run, _ := e.Decide(50<<20, start); !run {
		t.Fatal("counter reset must be treated as fresh usage")
	}
}

func TestChooseTargetsExplores(t *testing.T) {
	now := time.Now()
	e := testEngine(t, now)
	v := &groupsView{alive: map[string]bool{}}
	for _, n := range []string{"n1", "n2", "n3", "n4", "n5", "n6", "n7", "n8", "dead"} {
		v.nodes = append(v.nodes, n)
		v.alive[n] = n != "dead"
	}
	for i, n := range []string{"n1", "n2", "n3", "n4", "n5", "n6"} {
		e.st.Nodes[n] = &NodeStat{EWMA: float64(60 - i*10), Samples: 1, LastTested: now.Add(-time.Duration(i) * time.Minute)}
	}
	e.cfg.TopK = 5
	got := e.chooseTargets(v, false)
	want := []string{"n1", "n2", "n3", "n4", "n5", "n7", "n8"} // 前 5 + 2 个从没测过的
	if len(got) != len(want) {
		t.Fatalf("got %v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("got %v want %v", got, want)
		}
	}
	if full := e.chooseTargets(v, true); len(full) != 8 {
		t.Fatalf("full round must test all alive nodes, got %v", full)
	}
}

func TestSteerHysteresis(t *testing.T) {
	now := time.Now()
	e := testEngine(t, now)
	v := &groupsView{nodes: []string{"a", "b", "c", "d"}, alive: map[string]bool{"a": true, "b": true, "c": true, "d": true}, fallback: "SMART", topAll: map[string]map[string]bool{}, topNow: map[string]string{}}
	set := func(n string, m float64) { e.st.Nodes[n] = &NodeStat{EWMA: m, Samples: 1, LastTested: now} }
	set("a", 30)
	set("b", 20)
	set("c", 10)
	if err := e.Steer(v); err != nil {
		t.Fatal(err)
	}
	if e.st.Top[0] != "a" || e.st.Top[1] != "b" || e.st.Top[2] != "c" {
		t.Fatalf("top=%v", e.st.Top)
	}
	set("d", 33) // 只快 10%：第 1 名不换，但进前三
	_ = e.Steer(v)
	if e.st.Top[0] != "a" || e.st.Top[1] != "d" {
		t.Fatalf("hysteresis failed: %v", e.st.Top)
	}
	set("d", 40) // 快 33%：换
	_ = e.Steer(v)
	if e.st.Top[0] != "d" || e.st.Top[1] != "a" {
		t.Fatalf("challenger should win: %v", e.st.Top)
	}
	e.st.Nodes["d"].Fails = 2 // 第 1 名挂了：马上换
	_ = e.Steer(v)
	if e.st.Top[0] != "a" {
		t.Fatalf("dead incumbent must be replaced: %v", e.st.Top)
	}
	e.st.Nodes["d"].Fails = 0
	v.alive["d"] = false // 内核判定不可用：只用来补空位（第 13 版）
	_ = e.Steer(v)
	if e.st.Top[0] != "a" || e.st.Top[1] != "b" || e.st.Top[2] != "c" {
		t.Fatalf("kernel-dead node should not be in the download pool: %v", e.st.Top)
	}
	// 第 15 版：6 个位置；不到第 1 名 30% 的（d 不可用，后面没有了）→ 空位重复放快节点
	for _, x := range e.st.Top[3:] {
		if x != "a" && x != "b" && x != "c" {
			t.Fatalf("slow/empty slots should reuse fast nodes: %v", e.st.Top)
		}
	}
	e.st.Tiers = map[string][]string{Tiers[0].Group: {"b", ""}} // b 是网页竞速的替补：不给 IDM 用（第 16 版）
	_ = e.Steer(v)
	for _, x := range e.st.Top {
		if x == "b" {
			t.Fatalf("race backup must not be in the download pool: %v", e.st.Top)
		}
	}
	e.st.Tiers = nil
	set("c", 5) // 不到 a 的 30%
	_ = e.Steer(v)
	for _, x := range e.st.Top {
		if x == "c" {
			t.Fatalf("slow node should not be in the pool: %v", e.st.Top)
		}
	}
}

func TestOfflinePoolFallsBackToSmart(t *testing.T) {
	now := time.Now()
	e := testEngine(t, now)
	e.st.Nodes["offline"] = &NodeStat{EWMA: 500, Samples: 2, LastTested: now}
	v := &groupsView{nodes: []string{"offline"}, fallback: "Smart", alive: map[string]bool{"offline": false}, topAll: map[string]map[string]bool{GroupTop1: {"Smart": true, "offline": true}}, topNow: map[string]string{GroupTop1: "Smart"}}
	if err := e.Steer(v); err != nil {
		t.Fatal(err)
	}
	for _, node := range e.st.Top {
		if node != "Smart" {
			t.Fatalf("dead member in pool: %v", e.st.Top)
		}
	}
}

func TestFullRoundResumes(t *testing.T) {
	now := time.Now()
	e := testEngine(t, now)
	v := &groupsView{nodes: []string{"a", "b", "c", "d"}, alive: map[string]bool{"a": true, "b": true, "c": true, "d": true}}
	e.st.FullStart = now.Add(-10 * time.Minute)
	e.st.Nodes["a"] = &NodeStat{EWMA: 10, Samples: 1, LastTested: now.Add(-5 * time.Minute)} // 这一轮已测
	e.st.Nodes["c"] = &NodeStat{EWMA: 10, Samples: 1, LastTested: now.Add(-48 * time.Hour)}  // 很久以前测过
	got := e.chooseTargets(v, true)
	if len(got) != 3 || got[0] != "b" || got[1] != "d" || got[2] != "c" {
		t.Fatalf("resume order wrong: %v", got)
	}
}

func TestChooseBrowse(t *testing.T) {
	now := time.Now()
	e := testEngine(t, now)
	v := &groupsView{alive: map[string]bool{}, fallback: "SMART", provider: map[string]string{},
		topAll: map[string]map[string]bool{}, topNow: map[string]string{}}
	add := func(n, prov string, mbps, lat float64) {
		v.nodes = append(v.nodes, n)
		v.alive[n] = true
		v.provider[n] = prov
		e.st.Nodes[n] = &NodeStat{EWMA: mbps, Samples: 1, LastTested: now, LatMs: lat}
	}
	add("vps-fast-far", "", 200, 380) // 下载最快，但延迟高
	add("cf1", "P", 30, 60)
	add("cf2", "P", 25, 50)
	add("cf3", "P", 22, 55)
	add("cf4", "P", 40, 45)      // P 已经有 3 个更快的？不，按延迟：cf4 45 < cf2 50 < cf3 55 < cf1 60 → cf1 被订阅源上限挡掉
	add("slow-near", "Q", 3, 20) // 延迟最低，但下载太慢
	add("q1", "Q", 15, 90)
	add("q2", "Q", 21, 150) // 合格：20 Mbps 以上，延迟在上限内
	all := []string{"SMART"}
	all = append(all, v.nodes...)
	for _, g := range BrowseSlots {
		set := map[string]bool{}
		for _, n := range all {
			set[n] = true
		}
		v.topAll[g] = set
		v.topNow[g] = "SMART"
	}
	// 门槛 = min(max(8, 200*0.2=40), 20) = 20 Mbps → slow-near 和 q1 不合格
	if f := e.browseFloor(v.nodes); f != 20 {
		t.Fatalf("floor=%v", f)
	}
	got := e.chooseBrowse(v)
	// 延迟上限 = max(45*2, 45+150) = 195 ms → vps-fast-far（380 ms）不进浏览器位置
	want := []string{"cf4", "cf2", "cf3", "q2", "", ""}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("got %v want %v", got, want)
		}
	}
	// 已经在位置上的节点不挪位置；延迟优惠 15%
	v.topNow["RM-浏览1"] = "cf3"
	got = e.chooseBrowse(v)
	if got[0] != "cf3" {
		t.Fatalf("incumbent should keep its slot: %v", got)
	}
	// 量不出延迟的节点不用
	e.st.Nodes["cf4"].LatFails = 2
	got = e.chooseBrowse(v)
	for _, n := range got {
		if n == "cf4" {
			t.Fatalf("node without latency must be skipped: %v", got)
		}
	}
}

// 下载池选路基于助手主动测速；IDM 相对速率只作为监护报告，不参与排序或弱节点判断。
func TestSteerUsesProbeScoresForDownloadPool(t *testing.T) {
	now := time.Now()
	e := testEngine(t, now)
	v := &groupsView{
		nodes:    []string{"a", "b", "c", "d"},
		alive:    map[string]bool{"a": true, "b": true, "c": true, "d": true},
		fallback: "SMART", topAll: map[string]map[string]bool{}, topNow: map[string]string{},
	}
	set := func(n string, m float64) { e.st.Nodes[n] = &NodeStat{EWMA: m, Samples: 1, LastTested: now} }
	set("a", 80)
	set("b", 40)
	set("c", 20) // 低于测速硬性弱档
	set("d", 4)
	if err := e.Steer(v); err != nil {
		t.Fatal(err)
	}
	if e.st.Top[0] != "a" || e.st.Top[1] != "b" {
		t.Fatalf("download pool should follow probe scores: %v", e.st.Top)
	}
	for _, n := range e.st.Top {
		if n == "c" || n == "d" {
			t.Fatalf("probe-weak candidates should not enter the preferred pool while stronger candidates exist: %v", e.st.Top)
		}
	}
}

func TestFailedProbeDoesNotRefreshOldSpeedScore(t *testing.T) {
	now := time.Date(2026, 1, 2, 12, 0, 0, 0, time.UTC)
	e := testEngine(t, now)
	e.st.Nodes["old"] = &NodeStat{EWMA: 40, Samples: 3, LastTested: now.Add(-25 * time.Hour)} // legacy state
	if got := e.Score("old"); got != 20 {
		t.Fatalf("old score %v", got)
	}
	e.record("old", ProbeResult{Err: errTest})
	if got := e.Score("old"); got != 20 {
		t.Fatalf("failure must not refresh score: %v", got)
	}
	b, err := json.Marshal(e.st.Nodes["old"])
	if err != nil {
		t.Fatal(err)
	}
	var saved NodeStat
	if err = json.Unmarshal(b, &saved); err != nil {
		t.Fatal(err)
	}
	e.st.Nodes["old"] = &saved
	if got := e.Score("old"); got != 20 {
		t.Fatalf("persisted score %v", got)
	}
	e.record("old", ProbeResult{Mbps: 20})
	if got := e.Score("old"); got != 30 {
		t.Fatalf("success should update score: %v", got)
	}
}

func TestSpeedScoreRejectsInvalidOrFutureData(t *testing.T) {
	now := time.Date(2026, 1, 2, 12, 0, 0, 0, time.UTC)
	e := testEngine(t, now)
	cases := []NodeStat{
		{EWMA: 10, Samples: 1, LastTested: now.Add(time.Second)},
		{EWMA: 10, Samples: 1},
		{EWMA: math.NaN(), Samples: 1, LastTested: now},
		{EWMA: math.Inf(1), Samples: 1, LastTested: now},
		{EWMA: -1, Samples: 1, LastTested: now},
		{EWMA: 10, Samples: -1, LastTested: now},
	}
	for _, c := range cases {
		v := c
		e.st.Nodes["n"] = &v
		if got := e.Score("n"); got != 0 {
			t.Fatalf("invalid score %v for %+v", got, c)
		}
	}
	// 失败不能把没有有效时间的旧分数变成当前分数。
	e.st.Nodes["n"] = &NodeStat{EWMA: 100, Samples: 2}
	e.record("n", ProbeResult{Err: errTest})
	if e.Score("n") != 0 {
		t.Fatal("failure must not validate timestamp")
	}
	e.record("n", ProbeResult{Mbps: 20})
	if e.Score("n") != 20 || e.st.Nodes["n"].Samples != 1 {
		t.Fatalf("new result must not blend invalid history: %+v", e.st.Nodes["n"])
	}
}
