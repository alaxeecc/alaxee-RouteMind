package main

// 调度 + 打分 + 选优。
//
// 轮次：
//   完整测速：所有「活着」的节点各测一次（每份数据量较小）。启动后做一次，之后每 6 小时（且最近有在用网）一次。
//   快速复测：当前排名前 5 + 2 个「很久没测/从没测过」的节点。每 30 分钟一次，但只在这段时间里确实用过网时才测。
//   用户正在大量下载（> 1.5 MB/s）时推迟，不跟用户抢带宽。
// 打分：每个节点的下载速度取指数滑动平均（新结果占 50%），太久没测的打折，连续失败的清零。
// 选优：测速第1名 / RM-第2名 / RM-第3名 设成得分最高的三个节点（给 IDM 下载）。第 1 名有防抖：新节点要快 20% 以上才换。
//       浏览器用的 6 个位置见 browse.go（吞吐量过门槛后按延迟挑）。

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	GroupProbe = "RM-测速"
	GroupTop1  = "测速第1名"
	GroupTop2  = "RM-第2名"
	GroupTop3  = "RM-第3名"
)

// 覆写 v19 起下载池有 6 个位置；旧覆写只有前 3 个，没有的分组自动跳过。
var TopGroups = []string{GroupTop1, GroupTop2, GroupTop3, "RM-第4名", "RM-第5名", "RM-第6名"}

type Config struct {
	DataDir      string
	ProbePort    int
	TestURLs     []string
	Streams      int
	QuickBytes   int64
	FullBytes    int64
	QuickDur     time.Duration
	FullDur      time.Duration
	Timeout      time.Duration
	QuickEvery   time.Duration
	FullEvery    time.Duration
	ActiveBytes  int64   // 距离上次测速，用户至少用了这么多流量，才值得再测
	IdleRate     float64 // 用户下载速度低于这个（字节/秒）才算「没在用网」，才开始测
	IdleMinute   float64 // 上一分钟的平均下载速度也要低于这个
	YieldRate    float64 // 测速途中，两次测速的间隙里发现用户流量超过这个，就马上停
	Gap          time.Duration
	QuietRate    float64       // 每分钟平均低于这个（字节/秒）才算「安静」
	QuietFor     time.Duration // 要连续安静这么久才开始测（读网页时停几秒不算空闲）
	HungryMin    int           // 有成绩的节点少于这个数 = 「还没测出来」：不再等连续安静，只要此刻没在下载就一个一个地测（第 9 版）
	YieldBytes   int64         // 测速进行中，用户连接 0.4 秒内下载超过这么多就立刻停（新开连接也算）
	StartupDelay time.Duration
	Tick         time.Duration
	TopK         int
	Explore      int

	LatencyURL        string  // 量延迟用的小网址
	CFCheckURL        string  // 托管在 Cloudflare 上的小网址：连不上的节点不放进分档（见 tiers.go）
	BrowseFloorMin    float64 // 浏览器节点的下载速度门槛（Mbps）：至少这么多
	BrowseFloorFrac   float64 // ……并且不低于最快节点的这个比例
	BrowseFloorMax    float64 // ……但门槛最高到这里
	BrowsePerProvider int     // 6 个浏览位置里，同一个订阅源最多占几个
}

func DefaultConfig() Config {
	return Config{
		ProbePort: 47890,
		TestURLs: []string{
			"https://dl.google.com/go/go1.22.0.windows-amd64.zip",
			"http://cachefly.cachefly.net/100mb.test",
			"https://speedtest.fremont.linode.com/100MB-fremont.bin",
		},
		Streams:      2,
		QuickBytes:   6 << 20,
		FullBytes:    3 << 20,
		QuickDur:     3 * time.Second,
		FullDur:      2500 * time.Millisecond,
		Timeout:      6 * time.Second,
		QuickEvery:   60 * time.Minute,
		FullEvery:    12 * time.Hour,
		ActiveBytes:  20 << 20,
		IdleRate:     100 << 10,
		IdleMinute:   150 << 10,
		YieldRate:    60 << 10,
		Gap:          1500 * time.Millisecond,
		QuietRate:    50 << 10,
		QuietFor:     5 * time.Minute,
		HungryMin:    5,
		YieldBytes:   16 << 10,
		StartupDelay: 3 * time.Minute,
		Tick:         time.Minute,
		TopK:         6,
		Explore:      2,

		LatencyURL:        "https://www.gstatic.com/generate_204",
		CFCheckURL:        "https://cp.cloudflare.com/generate_204",
		BrowseFloorMin:    8,
		BrowseFloorFrac:   0.2,
		BrowseFloorMax:    20,
		BrowsePerProvider: 3,
	}
}

type NodeStat struct {
	EWMA       float64   `json:"ewma"`
	LastMbps   float64   `json:"last_mbps"`
	Samples    int       `json:"samples"`
	Fails      int       `json:"fails"`
	LastTested time.Time `json:"last_tested"`
	LatMs      float64   `json:"lat_ms"`    // 实测延迟（毫秒，滑动平均）
	LatFails   int       `json:"lat_fails"` // 连续几次量不出延迟
	TTFBMs     float64   `json:"ttfb_ms"`   // 测速时的首字节时间（毫秒，滑动平均）；量不出延迟时拿它代替
	CFBad      bool      `json:"cf_bad"`    // 连续 2 次检查都连不上托管在 Cloudflare 上的网站（第 11 版起要 2 次）
	CFFails    int       `json:"cf_fails"`  // 连续几次 Cloudflare 检查失败
	CFAt       time.Time `json:"cf_at"`     // 上次做 Cloudflare 检查的时间
}

type State struct {
	Nodes     map[string]*NodeStat `json:"nodes"`
	LastFull  time.Time            `json:"last_full"`
	FullStart time.Time            `json:"full_start"` // 非零 = 有一轮完整测速做到一半（被用户用网打断），下次接着测
	LastRound time.Time            `json:"last_round"`
	DownMark  int64                `json:"down_mark"`
	Top       []string             `json:"top"`
	Browse    []string             `json:"browse"`
	BrowseOn  bool                 `json:"browse_on"` // 已经把 PROXY 之类的分组切到「浏览优选」
	Tiers     map[string][]string  `json:"tiers"`     // 均衡优选 / 大流量优选 的位置（见 tiers.go）
}

type Engine struct {
	cfg   Config
	ctl   *Ctl
	st    *State
	mu    sync.Mutex
	logf  func(string, ...any)
	now   func() time.Time
	probe func(context.Context, ProbeSpec) ProbeResult

	yield      bool  // 测速途中给用户让路（--once 调试时关掉）
	prevTotal  int64 // 上一次检查时的下载总量（判断上一分钟用户有没有在用网）
	prevAt     time.Time
	quietSince time.Time // 从什么时候开始一直没在用网

	raceBackups atomic.Value                // []string：网页竞速的替补（= 均衡优选的前两名），见 race.go
	statusExtra func() string               // 体检报告（race.go），写在 status.txt 最前面
	raceLat     func(string) (float64, int) // 节点在真实网页上的回应时间（race.go NodeLatency）
	dlRel       func(string) (float64, int) // 节点在 IDM 真实下载里每条连接相对最快节点的速度（dlwatch.go RelOf）
	statusBody  string                      // 上次写的测速部分
	statusAt    time.Time
	lastSteer   time.Time
	lastErr     string // 最近一次测速出的问题（写进 status.txt）
	lastErrAt   time.Time
	urlOK       string // 上次能下载的测试文件（6 小时内直接用，不用每次开测都先试下载）
	urlAt       time.Time

	banMu    sync.Mutex
	banned   map[string]time.Time // 经常卡住的节点（guard.go 报告）：到这个时间之前不放进分档
	dlBanned map[string]time.Time // IDM 下载中途掉速的节点（dlwatch.go 报告）：到这个时间之前不进下载池和大流量优选
	topSnap  atomic.Value         // []string：下载池现在的三个节点
	wake     chan struct{}
}

// ErrYield：测到一半发现用户在用网，主动让路。
var ErrYield = errors.New("你在用网，先暂停测速，等你空闲了再接着测")

func NewEngine(cfg Config, ctl *Ctl, logger *log.Logger) *Engine {
	e := &Engine{cfg: cfg, ctl: ctl, logf: logger.Printf, now: time.Now, probe: Probe, yield: true}
	e.st = e.loadState()
	return e
}

func (e *Engine) statePath() string { return filepath.Join(e.cfg.DataDir, "state.json") }

func (e *Engine) loadState() *State {
	st := &State{Nodes: map[string]*NodeStat{}}
	if b, err := os.ReadFile(e.statePath()); err == nil {
		_ = json.Unmarshal(b, st)
		if st.Nodes == nil {
			st.Nodes = map[string]*NodeStat{}
		}
		for _, ns := range st.Nodes {
			if ns != nil && ns.CFBad && ns.CFFails == 0 { // 第 10 版以前一次失败就标记（3 秒超时，常误判）：当作 1 次，再查一次确认
				ns.CFBad, ns.CFFails = false, 1
			}
		}
	}
	return st
}

func (e *Engine) saveState() {
	b, _ := json.MarshalIndent(e.st, "", " ")
	tmp := e.statePath() + ".tmp"
	if os.WriteFile(tmp, b, 0o644) == nil {
		_ = os.Rename(tmp, e.statePath())
	}
}

// Score：用来排名的分数（Mbps）。
func (e *Engine) Score(name string) float64 {
	ns := e.st.Nodes[name]
	if ns == nil || ns.Samples == 0 || ns.Fails >= 2 {
		return 0
	}
	age := e.now().Sub(ns.LastTested)
	f := 1.0
	switch {
	case age > 24*time.Hour:
		f = 0.5
	case age > 6*time.Hour:
		f = 0.75
	}
	return ns.EWMA * f
}

func (e *Engine) record(name string, r ProbeResult) {
	ns := e.st.Nodes[name]
	if ns == nil {
		ns = &NodeStat{}
		e.st.Nodes[name] = ns
	}
	ns.LastTested = e.now()
	if r.Err != nil || r.Mbps <= 0 {
		ns.Fails++
		ns.LastMbps = 0
		return
	}
	ns.Fails = 0
	ns.LastMbps = r.Mbps
	if t := float64(r.TTFB.Milliseconds()); t > 0 {
		if ns.TTFBMs == 0 {
			ns.TTFBMs = t
		} else {
			ns.TTFBMs = 0.5*ns.TTFBMs + 0.5*t
		}
	}
	if ns.Samples == 0 {
		ns.EWMA = r.Mbps
	} else {
		ns.EWMA = 0.5*ns.EWMA + 0.5*r.Mbps
	}
	ns.Samples++
}

type groupsView struct {
	nodes     []string // RM-测速 里的全部节点
	alive     map[string]bool
	delay     map[string]int // 内核最近一次测出的延迟（毫秒，0 = 没有）
	fallback  string         // 测速第1名 的第一个成员（SMART-NEXUS），助手不工作时的默认值
	topAll    map[string]map[string]bool
	topNow    map[string]string
	provider  map[string]string  // 节点 → 订阅源
	selectors map[string]selInfo // 用户自己的 select 分组（例如 PROXY）
	dlType    string             // 下载优选 分组的类型（覆写 v19 起是 Selector；Fallback = 旧覆写）
}

type selInfo struct {
	has map[string]bool
	now string
}

var ErrNoGroups = errors.New("没找到 RM-测速 / 测速第1名 分组：请先换上新版覆写（v10）")

func (e *Engine) view() (*groupsView, error) {
	px, err := e.ctl.Proxies()
	if err != nil {
		return nil, err
	}
	pg, ok := px[GroupProbe]
	if !ok || len(pg.All) == 0 {
		return nil, ErrNoGroups
	}
	t1, ok := px[GroupTop1]
	if !ok || len(t1.All) == 0 {
		return nil, ErrNoGroups
	}
	v := &groupsView{alive: map[string]bool{}, delay: map[string]int{}, fallback: t1.All[0], topAll: map[string]map[string]bool{}, topNow: map[string]string{},
		provider: map[string]string{}, selectors: map[string]selInfo{}}
	ours := map[string]bool{GroupProbe: true}
	v.dlType = px[GroupDL].Type
	for _, n := range pg.All {
		info, ok := px[n]
		if !ok {
			continue
		}
		v.nodes = append(v.nodes, n)
		v.alive[n] = info.IsAlive()
		v.delay[n] = info.LastDelay()
		v.provider[n] = info.Provider
	}
	for _, g := range append(append(append([]string{}, TopGroups...), BrowseSlots...), allTierSlots()...) {
		ours[g] = true
		info, ok := px[g]
		if !ok {
			continue
		}
		set := map[string]bool{}
		for _, n := range info.All {
			set[n] = true
		}
		v.topAll[g] = set
		v.topNow[g] = info.Now
	}
	for name, info := range px {
		if ours[name] || !strings.EqualFold(info.Type, "Selector") {
			continue
		}
		set := map[string]bool{}
		for _, n := range info.All {
			set[n] = true
		}
		if set[GroupBrowse] {
			v.selectors[name] = selInfo{has: set, now: info.Now}
		}
	}
	return v, nil
}

// pickURL：每一轮固定用同一个测试文件，保证节点之间可比。
func (e *Engine) pickURL(ctx context.Context, tryNodes []string) (string, error) {
	if e.urlOK != "" && e.now().Sub(e.urlAt) < 6*time.Hour {
		return e.urlOK, nil
	}
	u, err := e.pickURLNow(ctx, tryNodes)
	if err == nil {
		e.urlOK, e.urlAt = u, e.now()
	}
	return u, err
}

func (e *Engine) pickURLNow(ctx context.Context, tryNodes []string) (string, error) {
	for _, u := range e.cfg.TestURLs {
		for _, n := range tryNodes {
			if err := e.ctl.Select(GroupProbe, n); err != nil {
				return "", err
			}
			r := e.probe(ctx, e.spec(u, 1<<20, 2*time.Second, 1))
			if r.Err == nil {
				return u, nil
			}
		}
	}
	return "", errors.New("所有测试文件都下载不了（换了几个节点也不行）")
}

func (e *Engine) spec(u string, maxBytes int64, dur time.Duration, streams int) ProbeSpec {
	return ProbeSpec{
		ProxyURL: fmt.Sprintf("http://127.0.0.1:%d", e.cfg.ProbePort),
		TestURL:  u, Streams: streams, MaxBytes: maxBytes, MaxDur: dur, Timeout: e.cfg.Timeout,
	}
}

// chooseTargets：这一轮要测哪些节点。
func (e *Engine) chooseTargets(v *groupsView, full bool) []string {
	var alive []string
	for _, n := range v.nodes {
		if v.alive[n] {
			alive = append(alive, n)
		}
	}
	if full {
		// 完整测速可以分几次做完：只测这一轮还没测到的，最久没测的排前面
		var todo []string
		for _, n := range alive {
			if s := e.st.Nodes[n]; s == nil || e.st.FullStart.IsZero() || !s.LastTested.After(e.st.FullStart) {
				todo = append(todo, n)
			}
		}
		// 最久没测的排前面；一样（比如都没测过）时，内核测出延迟低的先测——先测出来的先用上
		sort.SliceStable(todo, func(i, j int) bool {
			a, b := e.lastTested(todo[i]), e.lastTested(todo[j])
			if !a.Equal(b) {
				return a.Before(b)
			}
			da, db := v.delay[todo[i]], v.delay[todo[j]]
			if (da > 0) != (db > 0) {
				return da > 0
			}
			return da < db
		})
		return todo
	}
	ranked := append([]string(nil), alive...)
	sort.SliceStable(ranked, func(i, j int) bool { return e.Score(ranked[i]) > e.Score(ranked[j]) })
	picked := map[string]bool{}
	var out []string
	for _, n := range ranked {
		if len(out) >= e.cfg.TopK {
			break
		}
		if e.Score(n) > 0 {
			out = append(out, n)
			picked[n] = true
		}
	}
	// 探索：优先从没测过的，其次最久没测的
	rest := []string{}
	for _, n := range alive {
		if !picked[n] {
			rest = append(rest, n)
		}
	}
	sort.SliceStable(rest, func(i, j int) bool { return e.lastTested(rest[i]).Before(e.lastTested(rest[j])) })
	for i := 0; i < e.cfg.Explore && i < len(rest); i++ {
		out = append(out, rest[i])
		picked[rest[i]] = true
	}
	// 浏览器正在用的节点也要复测（它们是按延迟挑的，不一定在下载前 5 名里）
	for _, n := range e.st.Browse {
		if n != "" && !picked[n] && v.alive[n] {
			out = append(out, n)
			picked[n] = true
		}
	}
	return out
}

func (e *Engine) lastTested(n string) time.Time {
	if s := e.st.Nodes[n]; s != nil {
		return s.LastTested
	}
	return time.Time{}
}

// userBusy：不测速的时候量一小段时间的下载量，这时的流量全是用户自己的。
func (e *Engine) userBusy(ctx context.Context) bool {
	a, err := e.ctl.UserActivity()
	if err != nil {
		return false
	}
	select {
	case <-ctx.Done():
		return true
	case <-time.After(e.cfg.Gap):
	}
	b, err := e.ctl.UserActivity()
	if err != nil {
		return false
	}
	return float64(activityDelta(a, b))/e.cfg.Gap.Seconds() > e.cfg.YieldRate
}

// guardedProbe：测速的同时每 0.4 秒看一眼用户的连接；用户一开网页（新连接或有下载），立刻停下。
func (e *Engine) guardedProbe(ctx context.Context, spec ProbeSpec) (ProbeResult, bool) {
	if !e.yield {
		return e.probe(ctx, spec), false
	}
	pctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var yielded atomic.Bool
	done := make(chan struct{})
	go func() {
		prev, err := e.ctl.UserActivity()
		if err != nil {
			return
		}
		t := time.NewTicker(400 * time.Millisecond)
		defer t.Stop()
		for {
			select {
			case <-done:
				return
			case <-t.C:
			}
			cur, err := e.ctl.UserActivity()
			if err != nil {
				continue
			}
			if activityDelta(prev, cur) > e.cfg.YieldBytes {
				yielded.Store(true)
				cancel()
				return
			}
			prev = cur
		}
	}()
	r := e.probe(pctx, spec)
	close(done)
	return r, yielded.Load()
}

func (e *Engine) Round(ctx context.Context, full bool) error {
	v, err := e.view()
	if err != nil {
		return err
	}
	if full && e.st.FullStart.IsZero() {
		e.st.FullStart = e.now()
	}
	targets := e.chooseTargets(v, full)
	if len(targets) == 0 {
		if full { // 上次已经测到最后一个了
			e.st.LastFull, e.st.FullStart = e.now(), time.Time{}
			return e.Steer(v)
		}
		return errors.New("没有可测的节点")
	}
	kind := "快速复测"
	maxBytes, dur := e.cfg.QuickBytes, e.cfg.QuickDur
	if full {
		kind = "完整测速"
		maxBytes, dur = e.cfg.FullBytes, e.cfg.FullDur
	}
	try := targets
	if len(try) > 3 {
		try = try[:3]
	}
	u, err := e.pickURL(ctx, try)
	if err != nil {
		return err
	}
	e.logf("%s开始：%d 个节点，测试文件 %s", kind, len(targets), u)
	measureLat := len(e.browseSlots(v)) > 0
	okCount, done := 0, 0
	for _, n := range targets {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		// 每测一个节点前先停一下，看看用户是不是开始用网了；是的话马上让路
		if e.yield && e.userBusy(ctx) {
			e.st.LastRound = e.now()
			e.logf("%s暂停：已测 %d / %d，%v", kind, done, len(targets), ErrYield)
			if err := e.Steer(v); err != nil {
				return err
			}
			return ErrYield
		}
		done++
		if err := e.ctl.Select(GroupProbe, n); err != nil {
			return err
		}
		if measureLat {
			e.latProbe(ctx, n)
		}
		e.cfProbe(ctx, n)
		r, yielded := e.guardedProbe(ctx, e.spec(u, maxBytes, dur, e.cfg.Streams))
		if yielded { // 测到一半用户开始用网：这次结果作废（不算失败），先让路
			e.st.LastRound = e.now()
			e.logf("%s暂停：已测 %d / %d，%v", kind, done-1, len(targets), ErrYield)
			if err := e.Steer(v); err != nil {
				return err
			}
			return ErrYield
		}
		e.mu.Lock()
		e.record(n, r)
		e.mu.Unlock()
		if r.Err != nil {
			e.logf("  %-28s 失败：%v", n, r.Err)
		} else {
			okCount++
			lat := ""
			if ns := e.st.Nodes[n]; measureLat && ns != nil && ns.LatFails == 0 && ns.LatMs > 0 {
				lat = fmt.Sprintf("，延迟 %.0f ms", ns.LatMs)
			}
			e.logf("  %-28s %7.1f Mbps（首字节 %d ms%s）", n, r.Mbps, r.TTFB.Milliseconds(), lat)
		}
	}
	e.st.LastRound = e.now()
	if full {
		e.st.LastFull, e.st.FullStart = e.st.LastRound, time.Time{}
	}
	e.logf("%s结束：成功 %d / %d", kind, okCount, len(targets))
	if okCount == 0 {
		e.urlOK = "" // 一个都没测成：下次重新挑测试文件
	}
	return e.Steer(v)
}

// Ranking：按分数从高到低，只含分数 > 0 的节点。
func (e *Engine) Ranking(nodes []string) []string {
	var r []string
	for _, n := range nodes {
		if e.Score(n) > 0 {
			r = append(r, n)
		}
	}
	sort.SliceStable(r, func(i, j int) bool { return e.Score(r[i]) > e.Score(r[j]) })
	return r
}

// Steer：把 测速第1名/第2名/第3名 设成当前最快的节点。
func (e *Engine) Steer(v *groupsView) error {
	e.lastSteer = e.now()
	if v == nil {
		var err error
		if v, err = e.view(); err != nil {
			return err
		}
	}
	rank := e.Ranking(v.nodes)
	// 下载池：去掉下载中途掉速、暂停中的节点；内核判定可用的排前面，不可用的只用来补空位（第 13 版）。
	// 网页竞速的替补（均衡优选的节点）也不给 IDM 用：IDM 跑满它的带宽，网页就跟着慢
	// （第 16 版；v15 时 VPS-B 给 IDM 下了 945 MB，网页实测从 0.9 秒变成 2 秒）。
	backup := map[string]bool{}
	for i, n := range e.st.Tiers[Tiers[0].Group] {
		if i < 2 && n != "" { // 网页竞速用均衡优选的前两名当替补
			backup[n] = true
		}
	}
	dlRank := make([]string, 0, len(rank))
	for _, n := range rank {
		if !e.isDLBanned(n) && v.alive[n] && !backup[n] {
			dlRank = append(dlRank, n)
		}
	}
	// 第 17 版：按 IDM 真实下载里量到的「每条连接有多快」排序，没量过的按测速成绩估（最多算一半）。
	// v16 的数据：测速前几名真下载时有的每条只有几十 KB，比同一下载里最快的慢 10 倍以上（一晚上 24 次）。
	dlEst := e.dlEstimator(dlRank)
	sort.SliceStable(dlRank, func(i, j int) bool { return dlEst(dlRank[i]) > dlEst(dlRank[j]) })
	for _, n := range rank {
		if !e.isDLBanned(n) && !v.alive[n] && !backup[n] {
			dlRank = append(dlRank, n)
		}
	}
	// 明显慢的不用：真下载量过、每条不到最快节点 30% 的；没量过、测速不到第 1 名 30% 的；内核判定不可用的。
	// IDM 下到最后剩的那一段如果落在慢节点上，整个下载就拖在最后（第 15 版）。
	weak := func(n string) bool {
		if !v.alive[n] {
			return true
		}
		if e.dlRel != nil {
			if r, cnt := e.dlRel(n); cnt >= 2 {
				return r < 0.3
			}
		}
		return dlEst(n) < 0.15
	}
	want := make([]string, len(TopGroups))
	// 第 1 名防抖：现任还在前列，且挑战者快不到 20%，就不换
	cur := ""
	if len(e.st.Top) > 0 && e.st.Top[0] != v.fallback && !e.isDLBanned(e.st.Top[0]) && v.alive[e.st.Top[0]] && !backup[e.st.Top[0]] {
		cur = e.st.Top[0]
	}
	if len(dlRank) > 0 {
		want[0] = dlRank[0]
		if cur != "" && cur != dlRank[0] && !weak(cur) && dlEst(cur) > 0 && dlEst(dlRank[0]) < dlEst(cur)*1.2 {
			want[0] = cur
		}
	}
	used := map[string]int{}
	if want[0] != "" {
		used[want[0]] = 1
	}
	j := 1
	var good []string
	if want[0] != "" && !weak(want[0]) {
		good = append(good, want[0])
	}
	for _, n := range dlRank { // 先放不慢的不同节点
		if j >= len(want) {
			break
		}
		if used[n] == 0 && !weak(n) {
			want[j] = n
			used[n] = 1
			good = append(good, n)
			j++
		}
	}
	// 不慢的不够 6 个：空位重复放不慢的（先每个最多占 2 个位置——尽量多几个不同的节点，
	// 才能在同一个下载里比出谁快，一个节点出问题也不会拖住整个下载）
	for k := 0; j < len(want) && k < len(good); k++ {
		if used[good[k]] < 2 {
			want[j] = good[k]
			used[good[k]]++
			j++
		}
	}
	for k := 0; j < len(want) && len(good) > 0; k++ { // 不慢的节点太少：再重复放它们，也不放慢的
		want[j] = good[k%len(good)]
		j++
	}
	for _, n := range dlRank { // 一个不慢的都没有：只好放慢一些的（总比交给 Smart 好）
		if j >= len(want) {
			break
		}
		if used[n] == 0 {
			want[j] = n
			used[n] = 1
			j++
		}
	}
	for i, g := range TopGroups {
		target := want[i]
		if target == "" {
			target = v.fallback // 测不出来就交还给 Smart
		}
		if set, ok := v.topAll[g]; !ok || !set[target] {
			continue
		}
		if v.topNow[g] == target {
			continue
		}
		if err := e.ctl.Select(g, target); err != nil {
			return err
		}
		e.logf("%s → %s（%.1f Mbps）", g, target, e.Score(target))
	}
	e.st.Top = want
	e.topSnap.Store(append([]string(nil), want...))
	if err := e.steerBrowse(v); err != nil {
		return err
	}
	if err := e.steerTiers(v); err != nil {
		return err
	}
	e.saveState()
	e.writeStatus(v, rank)
	return nil
}

// dlEstimator：下载池排序用的分数（0～1）。IDM 真实下载里量过 2 次以上的，用量到的
// 「每条连接 ÷ 同一下载最快节点的每条连接」；没量过的按测速成绩估：测速第 1 名算 0.5，其余按比例，
// 这样没试过的快节点也有机会进来试（量过、确实快的排在它们前面，量过、确实慢的排在后面）。
func (e *Engine) dlEstimator(nodes []string) func(string) float64 {
	top := 0.0
	for _, n := range nodes {
		top = math.Max(top, e.Score(n))
	}
	return func(n string) float64 {
		if e.dlRel != nil {
			if v, cnt := e.dlRel(n); cnt >= 2 {
				return v
			}
		}
		if top <= 0 {
			return 0
		}
		return 0.5 * e.Score(n) / top
	}
}

// Reset：退出/卸载时把分组交还给 Smart。
func (e *Engine) Reset() {
	v, err := e.view()
	if err != nil {
		return
	}
	for _, g := range TopGroups {
		if v.topNow[g] != v.fallback && v.topAll[g][v.fallback] {
			_ = e.ctl.Select(g, v.fallback)
		}
	}
	e.resetBrowse(v)
	e.resetTiers(v)
	if e.cfg.DataDir != "" && e.st != nil {
		e.saveState()
	}
}

func (e *Engine) writeStatus(v *groupsView, rank []string) {
	var b strings.Builder
	fmt.Fprintf(&b, "RouteMind 测速助手（第 %s 版）—— 更新于 %s\r\n\r\n", Version, e.now().Format("2006-01-02 15:04"))
	fmt.Fprintf(&b, "节点总数 %d，有测速成绩的 %d 个。\r\n", len(v.nodes), len(rank))
	fmt.Fprintf(&b, "上次完整测速：%s；上次测速：%s\r\n", fmtTime(e.st.LastFull), fmtTime(e.st.LastRound))
	if e.hungry() {
		b.WriteString("还没测出足够的下载成绩：只要你此刻没在下载，就会一个节点一个节点地测（你一用网就停）。在这之前，均衡优选和网页竞速的替补先按内核测出的延迟挑。\r\n")
	}
	if strings.EqualFold(v.dlType, "Fallback") {
		b.WriteString("注意：覆写还是旧版——「下载优选」还会被内核的健康检查切到 Smart 选的慢节点上。请换上覆写 v19。\r\n")
	}
	if e.lastErr != "" {
		fmt.Fprintf(&b, "最近一次测速的问题（%s）：%s\r\n", fmtTime(e.lastErrAt), e.lastErr)
	}
	b.WriteString("\r\n")
	b.WriteString("当前下载最快的节点（数字越大越快）：\r\n")
	for i, n := range rank {
		if i >= 15 {
			break
		}
		ns := e.st.Nodes[n]
		mark := ""
		if e.isDLBanned(n) {
			mark = "  ← IDM 下载时中途掉速，暂停中"
		}
		fmt.Fprintf(&b, "  %2d. %-30s %7.1f Mbps   （测过 %d 次，最近一次 %s）%s\r\n", i+1, n, e.Score(n), ns.Samples, fmtTime(ns.LastTested), mark)
	}
	if len(e.st.Browse) > 0 {
		fmt.Fprintf(&b, "\r\n浏览器用的节点（下载速度至少 %.0f Mbps，再挑延迟低的；每个网站具体用哪个由 Smart 决定）：\r\n", e.browseFloor(v.nodes))
		for i, n := range e.st.Browse {
			if n == "" {
				fmt.Fprintf(&b, "  %d. （空，交给 Smart）\r\n", i+1)
				continue
			}
			fmt.Fprintf(&b, "  %d. %-30s 延迟 %4.0f ms   下载 %6.1f Mbps\r\n", i+1, n, e.latOf(n), e.Score(n))
		}
	}
	if mw := e.st.Tiers[Tiers[0].Group]; len(rank) > 0 {
		if s := e.excludedReasons(v, rank, mw); s != "" {
			b.WriteString("\r\n" + s + "\r\n")
		}
	}
	for _, t := range Tiers {
		want := e.st.Tiers[t.Group]
		if len(want) == 0 || want[0] == "" {
			if t.Class != ClassMedium && len(e.st.Tiers[Tiers[0].Group]) > 0 && e.st.Tiers[Tiers[0].Group][0] != "" {
				fmt.Fprintf(&b, "\r\n%s：交给 Smart（除了网页竞速的替补，没有别的合适节点；替补不接大流量，免得网页跟着慢）\r\n", t.Group)
			}
			continue
		}
		fmt.Fprintf(&b, "\r\n%s（按「延迟 + %s ÷ 下载速度」最短来挑）：\r\n", t.Group, sizeLabel(t.Bytes))
		for i, n := range want {
			if n == "" {
				continue
			}
			speed := fmt.Sprintf("下载 %6.1f Mbps", e.Score(n))
			if e.Score(n) <= 0 {
				speed = fmt.Sprintf("下载未测（按 %.0f Mbps 估）", e.guessMbps(v))
			}
			lat := fmt.Sprintf("延迟约 %4.0f ms", e.latFor(v, n))
			if e.raceLat != nil {
				if _, cnt := e.raceLat(n); cnt >= raceTrustN {
					lat = fmt.Sprintf("网页实测 %4.0f ms", e.latFor(v, n))
				}
			}
			fmt.Fprintf(&b, "  %d. %-30s %s   %s   预计 %.1f 秒\r\n", i+1, n, lat, speed, e.costFor(v, n, t))
		}
	}
	e.statusBody = b.String()
	e.flushStatus()
}

// flushStatus：status.txt = 体检报告 + 测速结果。
func (e *Engine) flushStatus() {
	out := e.statusBody
	if e.statusExtra != nil {
		out = e.statusExtra() + "\r\n" + out
	}
	e.statusAt = e.now()
	_ = os.WriteFile(filepath.Join(e.cfg.DataDir, "status.txt"), []byte(out), 0o644)
}

// RaceBackups：网页竞速现在的替补节点。
func (e *Engine) RaceBackups() []string {
	if v, ok := e.raceBackups.Load().([]string); ok {
		return v
	}
	return nil
}

func fmtTime(t time.Time) string {
	if t.IsZero() {
		return "还没有"
	}
	return t.Format("01-02 15:04")
}

// trafficRate：用户当前的下载速度（字节/秒），量 3 秒。
func (e *Engine) trafficRate(ctx context.Context) (float64, int64, error) {
	a, err := e.ctl.DownloadTotal()
	if err != nil {
		return 0, 0, err
	}
	select {
	case <-ctx.Done():
		return 0, a, ctx.Err()
	case <-time.After(3 * time.Second):
	}
	b, err := e.ctl.DownloadTotal()
	if err != nil {
		return 0, a, err
	}
	d := b - a
	if d < 0 {
		d = 0
	}
	return float64(d) / 3, b, nil
}

// Decide：现在要不要测、测哪种。
func (e *Engine) Decide(down int64, started time.Time) (run bool, full bool) {
	now := e.now()
	if now.Sub(started) < e.cfg.StartupDelay {
		return false, false
	}
	used := down - e.st.DownMark
	if used < 0 { // 内核重启过，计数清零
		used = down
	}
	active := used >= e.cfg.ActiveBytes
	if e.st.LastFull.IsZero() || !e.st.FullStart.IsZero() {
		return true, true // 从没测完过，或者上一轮完整测速被打断了：接着测
	}
	if !active {
		return false, false
	}
	if now.Sub(e.st.LastFull) >= e.cfg.FullEvery {
		return true, true
	}
	if now.Sub(e.st.LastRound) >= e.cfg.QuickEvery {
		return true, false
	}
	return false, false
}

func (e *Engine) Run(ctx context.Context) {
	started := e.now()
	backoff := time.Duration(0)
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		case <-e.wakeCh():
		}
		backoff = e.cfg.Tick
		if e.statusExtra != nil && e.now().Sub(e.statusAt) > 10*time.Minute {
			e.flushStatus()
		}
		if _, err := e.ctl.Version(); err != nil {
			e.logf("连不上内核：%v（%s 后重试）", err, e.cfg.Tick)
			if c, err2 := Discover(); err2 == nil {
				e.ctl = c
				e.logf("重新连上内核：%s", c.Desc)
			}
			continue
		}
		// 分组被重置（比如 Clash Party 重新加载了配置）时，补回上次的选择
		if v, err := e.view(); err == nil {
			for i, g := range TopGroups {
				if _, ok := v.topAll[g]; !ok {
					continue // 旧覆写没有这个位置
				}
				if i < len(e.st.Top) && e.st.Top[i] != "" && v.topNow[g] != e.st.Top[i] {
					_ = e.Steer(v)
					break
				}
			}
			if e.tiersDrifted(v) || e.tiersHaveBanned(v) || e.topHasDLBanned() || e.topHasSlow() || e.now().Sub(e.lastSteer) > 10*time.Minute {
				_ = e.Steer(v) // 每 10 分钟也重新挑一次（还没有下载成绩时按内核延迟挑，延迟会变）
			}
			for i, g := range e.browseSlots(v) {
				if i < len(e.st.Browse) && e.st.Browse[i] != "" && v.topNow[g] != e.st.Browse[i] {
					_ = e.Steer(v)
					break
				}
			}
		} else if errors.Is(err, ErrNoGroups) {
			e.logf("%v", err)
			backoff = 5 * time.Minute
			continue
		}
		if v, err := e.view(); err == nil {
			changed := false
			for k := 0; k < 3 && ctx.Err() == nil; k++ { // 每分钟最多查 3 个节点（每个几 KB，不占带宽）
				c, did := e.cfRecheck(ctx, v)
				changed = changed || c
				if !did {
					break
				}
			}
			if changed {
				if v2, err := e.view(); err == nil {
					_ = e.Steer(v2)
				}
			}
		}
		down, err := e.ctl.DownloadTotal()
		if err != nil {
			continue
		}
		// 上一分钟用户的平均下载速度（内核重启、计数变小时当作 0）
		minuteRate := 0.0
		if !e.prevAt.IsZero() && down >= e.prevTotal {
			if sec := e.now().Sub(e.prevAt).Seconds(); sec > 0 {
				minuteRate = float64(down-e.prevTotal) / sec
			}
		}
		e.prevTotal, e.prevAt = down, e.now()
		if e.quietSince.IsZero() || minuteRate > e.cfg.QuietRate {
			e.quietSince = e.now() // 刚才还在用网（看视频、下载、刷网页）
		}
		run, full := e.Decide(down, started)
		if !run {
			continue
		}
		if e.now().Sub(e.quietSince) < e.cfg.QuietFor && !e.needMeasure() {
			continue // 要连续安静几分钟才测；读网页时停几秒不算。还没测出成绩时不等（每个节点测之前、测的途中都会看你在不在用网）
		}
		rate, _, err := e.trafficRate(ctx)
		if err != nil || rate > e.cfg.IdleRate {
			continue
		}
		if err := e.Round(ctx, full); err != nil && !errors.Is(err, ErrYield) {
			e.logf("测速中断：%v", err)
			e.lastErr, e.lastErrAt = err.Error(), e.now()
		} else if err == nil {
			e.lastErr = ""
		}
		if d, err := e.ctl.DownloadTotal(); err == nil {
			e.st.DownMark = d // 测速自己用掉的流量不算「用户在用网」
			e.prevTotal, e.prevAt = d, e.now()
		}
		e.quietSince = time.Time{} // 测速自己的流量不算用户在用网；下一分钟重新开始计
		e.saveState()
	}
}

// hungry：有下载成绩的节点太少（比如装好以后一直没等到连续 5 分钟不用网）。
func (e *Engine) hungry() bool {
	n := 0
	for name := range e.st.Nodes {
		if e.Score(name) > 0 {
			n++
		}
	}
	return n < e.cfg.HungryMin
}

// needMeasure：不用等「连续 5 分钟不用网」也该测的时候：还没测出成绩，或者最近 12 小时一次都没测成
// （有人一直在用网，从不空闲；只要此刻没在下载就测一个节点，你一用网就停）。
func (e *Engine) needMeasure() bool {
	return e.hungry() || e.now().Sub(e.st.LastRound) > e.cfg.FullEvery
}
