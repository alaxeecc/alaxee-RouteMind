package main

import (
	"strings"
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

// 第 9 版：一个节点都还没测出下载速度时，均衡档先按延迟挑（大流量档仍交给 Smart）
func TestMediumTierWithoutThroughput(t *testing.T) {
	e, v := tierEngine(t)
	e.st.Nodes = map[string]*NodeStat{}
	if !e.hungry() {
		t.Fatal("no scores must count as hungry")
	}
	medium := e.chooseTier(v, Tiers[0], nil)
	if medium[0] != "near-slow" || medium[1] != "near-ok" || medium[2] != "mid-fast" {
		t.Fatalf("medium by latency = %v", medium)
	}
	if heavy := e.chooseTier(v, Tiers[1], nil); heavy[0] != "" {
		t.Fatalf("heavy must stay on Smart without measurements, got %v", heavy)
	}
	// 测过、但连不上 Cloudflare 的节点不能因为「估算」混进来
	e.st.Nodes["near-slow"] = &NodeStat{CFBad: true}
	if m := e.chooseTier(v, Tiers[0], nil); m[0] == "near-slow" {
		t.Fatalf("CF-bad node chosen: %v", m)
	}
}

// 第 9 版：完整测速从没测过时，内核延迟低的先测
func TestFullRoundOrderByDelay(t *testing.T) {
	e, v := tierEngine(t)
	e.st.Nodes = map[string]*NodeStat{}
	v.delay["mid-fast"] = 0
	got := e.chooseTargets(v, true)
	want := []string{"near-slow", "near-ok", "far-fast", "mid-fast"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("order = %v, want %v", got, want)
	}
}

// 第 10 版：内核延迟普遍偏大（一起测全部节点）。当过替补的节点用真实网页回应时间，
// 其他节点的内核延迟按同一比例换算，好节点不会因为内核一次测得慢就被换掉。
func TestLatUsesRealPageTimes(t *testing.T) {
	e, v := tierEngine(t)
	e.st.Nodes = map[string]*NodeStat{}
	v.delay = map[string]int{"near-slow": 980, "near-ok": 1500, "mid-fast": 1000, "far-fast": 2500}
	real := map[string][2]float64{"near-ok": {300, 20}, "mid-fast": {400, 8}}
	e.raceLat = func(n string) (float64, int) { x := real[n]; return x[0], int(x[1]) }
	if l := e.latFor(v, "near-ok"); l != 300 {
		t.Fatalf("near-ok = %v, want its real 300 ms", l)
	}
	// 换算比例 = 中位数(300/1500, 400/1000) = 0.4 → near-slow 980 × 0.4 = 392
	if l := e.latFor(v, "near-slow"); l < 391 || l > 393 {
		t.Fatalf("near-slow = %v, want 392", l)
	}
	if m := e.chooseTier(v, Tiers[0], nil); m[0] != "near-ok" {
		t.Fatalf("medium = %v, want proven near-ok first", m)
	}
	// 只有一个节点有真实数据：不换算
	delete(real, "mid-fast")
	if l := e.latFor(v, "near-slow"); l != 980 {
		t.Fatalf("near-slow = %v, want raw 980 without enough data", l)
	}
}

// 第 11 版：Cloudflare 检查要连续 2 次失败才算连不上；放进分档但没查过的节点要补查；
// status.txt 写出下载前 10 名为什么没进均衡优选。
func TestCFNeedsTwoFailures(t *testing.T) {
	e, v := tierEngine(t)
	e.noteCF("mid-fast", false)
	if e.st.Nodes["mid-fast"].CFBad {
		t.Fatal("one failure should not mark bad")
	}
	if got := e.cfRecheckPick(v); got != "mid-fast" {
		t.Fatalf("should recheck the node that failed once, got %q", got)
	}
	e.noteCF("mid-fast", false)
	if !e.st.Nodes["mid-fast"].CFBad {
		t.Fatal("two failures should mark bad")
	}
	e.noteCF("mid-fast", true)
	if e.st.Nodes["mid-fast"].CFBad || e.st.Nodes["mid-fast"].CFFails != 0 {
		t.Fatal("success should clear")
	}
	e.noteCF("near-slow", false)
	e.noteCF("far-fast", false) // 两个都失败 1 次：先复查下载快的
	if got := e.cfRecheckPick(v); got != "far-fast" {
		t.Fatalf("faster suspect first, got %q", got)
	}
	if c := e.costFor(v, "near-slow", Tiers[0]); c < 1e9 {
		t.Fatal("suspect must stay out of tiers until rechecked")
	}
	e.noteCF("near-slow", true)
	e.noteCF("far-fast", true)
	// 均衡优选里放了一个从没查过的节点 → 补查它
	e.st.Tiers = map[string][]string{Tiers[0].Group: {"near-ok", ""}}
	if got := e.cfRecheckPick(v); got != "near-ok" {
		t.Fatalf("should check unchecked tier pick, got %q", got)
	}
	e.noteCF("near-ok", true)
	if got := e.cfRecheckPick(v); got != "" {
		t.Fatalf("nothing left to check, got %q", got)
	}
}

func TestConfirmedCFBadNodesAreRecheckedAfterCooldown(t *testing.T) {
	e, v := tierEngine(t)
	now := time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)
	e.now = func() time.Time { return now }
	e.st.Tiers = map[string][]string{} // 节点已从均衡/大流量档移出
	e.st.Nodes["far-fast"] = &NodeStat{CFBad: true, CFFails: 2, CFAt: now.Add(-11 * time.Hour)}
	if got := e.cfRecheckPick(v); got != "" {
		t.Fatalf("confirmed failure must respect the retry cooldown, got %q", got)
	}
	now = now.Add(2 * time.Hour)
	if got := e.cfRecheckPick(v); got != "far-fast" {
		t.Fatalf("removed node should be retried after the cooldown, got %q", got)
	}
	e.noteCF("far-fast", false)
	if got := e.cfRecheckPick(v); got != "" {
		t.Fatalf("a failed retry should start a new cooldown, got %q", got)
	}
	now = now.Add(12*time.Hour + time.Second)
	if got := e.cfRecheckPick(v); got != "far-fast" {
		t.Fatalf("a still-bad node should remain eligible for periodic review, got %q", got)
	}
	e.noteCF("far-fast", true)
	if e.st.Nodes["far-fast"].CFBad || e.st.Nodes["far-fast"].CFFails != 0 {
		t.Fatal("a successful retry should clear the exclusion")
	}
	if isInf(e.costFor(v, "far-fast", Tiers[0])) {
		t.Fatal("successful retry should make the node eligible for tier selection")
	}
}

func TestCFCheckDueHandlesInvalidAndBoundaryTimes(t *testing.T) {
	now := time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name string
		at   time.Time
		want bool
	}{
		{name: "missing timestamp", at: time.Time{}, want: true},
		{name: "future timestamp", at: now.Add(time.Minute), want: true},
		{name: "exact cooldown", at: now.Add(-12 * time.Hour), want: false},
		{name: "past cooldown", at: now.Add(-12*time.Hour - time.Nanosecond), want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := cfCheckDue(tc.at, now); got != tc.want {
				t.Fatalf("cfCheckDue(%v)=%v, want %v", tc.at, got, tc.want)
			}
		})
	}
}

func TestExcludedReasons(t *testing.T) {
	e, v := tierEngine(t)
	e.st.Nodes["far-fast"].CFBad = true
	rank := []string{"dead", "far-fast", "mid-fast", "near-ok", "near-slow"}
	s := e.excludedReasons(v, rank, []string{"near-ok", "near-slow"})
	if !strings.Contains(s, "Cloudflare 网站连不上 1 个") || !strings.Contains(s, "内核判定不可用 1 个") || !strings.Contains(s, "预计时间不如入选的 1 个") {
		t.Fatalf("got %q", s)
	}
}

// 第 19 版：网页竞速的替补（均衡优选前两名）不接大流量；只剩替补时大流量交还给 Smart。
func TestHeavySkipsRaceBackups(t *testing.T) {
	e, v := tierEngine(t)
	e.st.Tiers = map[string][]string{Tiers[0].Group: {"mid-fast", "near-ok", "near-slow"}}
	heavy := e.chooseTier(v, Tiers[1], nil)
	for _, n := range heavy {
		if n == "mid-fast" || n == "near-ok" {
			t.Fatalf("race backups must not carry heavy traffic: %v", heavy)
		}
	}
	if heavy[0] != "far-fast" {
		t.Fatalf("heavy = %v", heavy)
	}
	e.st.Tiers[Tiers[0].Group] = []string{"far-fast", "mid-fast"}
	v.alive["near-ok"], v.alive["near-slow"] = false, false
	if heavy = e.chooseTier(v, Tiers[1], nil); heavy[0] != "" {
		t.Fatalf("only backups left → Smart, got %v", heavy)
	}
}
