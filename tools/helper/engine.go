package main

// 调度 + 打分 + 选优。
//
// 轮次：
//   完整测速：所有「活着」的节点各测一次（每份数据量较小）。启动后做一次，之后每 6 小时（且最近有在用网）一次。
//   快速复测：当前排名前 5 + 2 个「很久没测/从没测过」的节点。每 30 分钟一次，但只在这段时间里确实用过网时才测。
//   用户正在大量下载（> 1.5 MB/s）时推迟，不跟用户抢带宽。
// 打分：每个节点的下载速度取指数滑动平均（新结果占 50%），太久没测的打折，连续失败的清零。
// 选优：测速第1名 / RM-第2名 / RM-第3名 设成得分最高的三个节点。第 1 名有防抖：新节点要快 20% 以上才换。

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	GroupProbe = "RM-测速"
	GroupTop1  = "测速第1名"
	GroupTop2  = "RM-第2名"
	GroupTop3  = "RM-第3名"
)

var TopGroups = []string{GroupTop1, GroupTop2, GroupTop3}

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
	ActiveBytes  int64 // 距离上次测速，用户至少用了这么多流量才算「在用网」
	BusyRate     float64
	StartupDelay time.Duration
	Tick         time.Duration
	TopK         int
	Explore      int
}

func DefaultConfig() Config {
	return Config{
		ProbePort: 47890,
		TestURLs: []string{
			"https://dl.google.com/go/go1.22.0.windows-amd64.zip",
			"http://cachefly.cachefly.net/100mb.test",
			"https://speedtest.fremont.linode.com/100MB-fremont.bin",
		},
		Streams:      3,
		QuickBytes:   8 << 20,
		FullBytes:    4 << 20,
		QuickDur:     4 * time.Second,
		FullDur:      3 * time.Second,
		Timeout:      6 * time.Second,
		QuickEvery:   60 * time.Minute,
		FullEvery:    12 * time.Hour,
		ActiveBytes:  20 << 20,
		BusyRate:     1.5 * 1024 * 1024,
		StartupDelay: 60 * time.Second,
		Tick:         time.Minute,
		TopK:         5,
		Explore:      2,
	}
}

type NodeStat struct {
	EWMA       float64   `json:"ewma"`
	LastMbps   float64   `json:"last_mbps"`
	Samples    int       `json:"samples"`
	Fails      int       `json:"fails"`
	LastTested time.Time `json:"last_tested"`
}

type State struct {
	Nodes     map[string]*NodeStat `json:"nodes"`
	LastFull  time.Time            `json:"last_full"`
	LastRound time.Time            `json:"last_round"`
	DownMark  int64                `json:"down_mark"`
	Top       []string             `json:"top"`
}

type Engine struct {
	cfg   Config
	ctl   *Ctl
	st    *State
	mu    sync.Mutex
	logf  func(string, ...any)
	now   func() time.Time
	probe func(context.Context, ProbeSpec) ProbeResult
}

func NewEngine(cfg Config, ctl *Ctl, logger *log.Logger) *Engine {
	e := &Engine{cfg: cfg, ctl: ctl, logf: logger.Printf, now: time.Now, probe: Probe}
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
	if ns.Samples == 0 {
		ns.EWMA = r.Mbps
	} else {
		ns.EWMA = 0.5*ns.EWMA + 0.5*r.Mbps
	}
	ns.Samples++
}

type groupsView struct {
	nodes    []string // RM-测速 里的全部节点
	alive    map[string]bool
	fallback string // 测速第1名 的第一个成员（SMART-NEXUS），助手不工作时的默认值
	topAll   map[string]map[string]bool
	topNow   map[string]string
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
	v := &groupsView{alive: map[string]bool{}, fallback: t1.All[0], topAll: map[string]map[string]bool{}, topNow: map[string]string{}}
	for _, n := range pg.All {
		info, ok := px[n]
		if !ok {
			continue
		}
		v.nodes = append(v.nodes, n)
		v.alive[n] = info.IsAlive()
	}
	for _, g := range TopGroups {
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
	return v, nil
}

// pickURL：每一轮固定用同一个测试文件，保证节点之间可比。
func (e *Engine) pickURL(ctx context.Context, tryNodes []string) (string, error) {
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
		return alive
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
	sort.SliceStable(rest, func(i, j int) bool {
		ti, tj := time.Time{}, time.Time{}
		if s := e.st.Nodes[rest[i]]; s != nil {
			ti = s.LastTested
		}
		if s := e.st.Nodes[rest[j]]; s != nil {
			tj = s.LastTested
		}
		return ti.Before(tj)
	})
	for i := 0; i < e.cfg.Explore && i < len(rest); i++ {
		out = append(out, rest[i])
	}
	return out
}

func (e *Engine) Round(ctx context.Context, full bool) error {
	v, err := e.view()
	if err != nil {
		return err
	}
	targets := e.chooseTargets(v, full)
	if len(targets) == 0 {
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
	okCount := 0
	for _, n := range targets {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err := e.ctl.Select(GroupProbe, n); err != nil {
			return err
		}
		r := e.probe(ctx, e.spec(u, maxBytes, dur, e.cfg.Streams))
		e.mu.Lock()
		e.record(n, r)
		e.mu.Unlock()
		if r.Err != nil {
			e.logf("  %-28s 失败：%v", n, r.Err)
		} else {
			okCount++
			e.logf("  %-28s %7.1f Mbps（首字节 %d ms）", n, r.Mbps, r.TTFB.Milliseconds())
		}
	}
	e.st.LastRound = e.now()
	if full {
		e.st.LastFull = e.st.LastRound
	}
	e.logf("%s结束：成功 %d / %d", kind, okCount, len(targets))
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
	if v == nil {
		var err error
		if v, err = e.view(); err != nil {
			return err
		}
	}
	rank := e.Ranking(v.nodes)
	want := make([]string, len(TopGroups))
	// 第 1 名防抖：现任还在前列，且挑战者快不到 20%，就不换
	cur := ""
	if len(e.st.Top) > 0 {
		cur = e.st.Top[0]
	}
	if len(rank) > 0 {
		want[0] = rank[0]
		if cur != "" && cur != rank[0] && e.Score(cur) > 0 && e.Score(rank[0]) < e.Score(cur)*1.2 {
			want[0] = cur
		}
	}
	used := map[string]bool{want[0]: true}
	j := 1
	for _, n := range rank {
		if j >= len(want) {
			break
		}
		if !used[n] {
			want[j] = n
			used[n] = true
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
	e.saveState()
	e.writeStatus(v, rank)
	return nil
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
}

func (e *Engine) writeStatus(v *groupsView, rank []string) {
	var b strings.Builder
	fmt.Fprintf(&b, "RouteMind 测速助手 —— 更新于 %s\r\n\r\n", e.now().Format("2006-01-02 15:04"))
	fmt.Fprintf(&b, "节点总数 %d，有测速成绩的 %d 个。\r\n", len(v.nodes), len(rank))
	fmt.Fprintf(&b, "上次完整测速：%s；上次测速：%s\r\n\r\n", fmtTime(e.st.LastFull), fmtTime(e.st.LastRound))
	b.WriteString("当前下载最快的节点（数字越大越快）：\r\n")
	for i, n := range rank {
		if i >= 15 {
			break
		}
		ns := e.st.Nodes[n]
		fmt.Fprintf(&b, "  %2d. %-30s %7.1f Mbps   （测过 %d 次，最近一次 %s）\r\n", i+1, n, e.Score(n), ns.Samples, fmtTime(ns.LastTested))
	}
	_ = os.WriteFile(filepath.Join(e.cfg.DataDir, "status.txt"), []byte(b.String()), 0o644)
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
	if e.st.LastFull.IsZero() {
		return true, true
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
		}
		backoff = e.cfg.Tick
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
				if i < len(e.st.Top) && e.st.Top[i] != "" && v.topNow[g] != e.st.Top[i] {
					_ = e.Steer(v)
					break
				}
			}
		} else if errors.Is(err, ErrNoGroups) {
			e.logf("%v", err)
			backoff = 5 * time.Minute
			continue
		}
		down, err := e.ctl.DownloadTotal()
		if err != nil {
			continue
		}
		run, full := e.Decide(down, started)
		if !run {
			continue
		}
		rate, _, err := e.trafficRate(ctx)
		if err != nil {
			continue
		}
		if rate > e.cfg.BusyRate {
			e.logf("你正在大量下载（%.1f MB/s），推迟测速", rate/1024/1024)
			continue
		}
		if err := e.Round(ctx, full); err != nil {
			e.logf("测速中断：%v", err)
		}
		if d, err := e.ctl.DownloadTotal(); err == nil {
			e.st.DownMark = d // 测速自己用掉的流量不算「用户在用网」
		}
		e.saveState()
	}
}
