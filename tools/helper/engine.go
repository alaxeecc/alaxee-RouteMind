package main

// 调度 + 打分 + 选优。
//
// 默认调度：
//   完整轮：启动后首次进行；被中断时继续。之后需累计观察到至少 20 MiB 的下载使用量，并到 12 小时周期才触发。
//   快速轮：有足够使用量后每 60 分钟触发；默认取前 6 个有分节点、2 个探索节点。
//   两类测速都尽量避开可见下载活动；通常等待 5 分钟低流量，但节点成绩不足或轮次久未执行时会跳过这段等待。
//   过程中的活动检查是抽样，可能漏掉短连接，不能保证测速完全不占网或绝不影响用户流量。
// 打分：下载速度取指数滑动平均（新结果占 50%）；超过 6/24 小时后折扣，两次连续失败后不参与正分排序。
// 选优：下载池按测速成绩排序，第 1 名有防抖；网页、视频、图片遵循用户规则和系统兜底。

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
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
	IdleRate     float64 // 3 秒当前下载速度低于这个（字节/秒），才继续准备测速
	YieldRate    float64 // 快速活动检查中，平均下载速率超过这个时让路
	Gap          time.Duration
	QuietRate    float64       // 每分钟平均低于这个（字节/秒）才算「安静」
	QuietFor     time.Duration // 要连续安静这么久才开始测（读网页时停几秒不算空闲）
	HungryMin    int           // 有成绩的节点少于这个数 = 「还没测出来」：不再等连续安静，只要此刻没在下载就一个一个地测
	YieldBytes   int64         // 测速进行中，用户连接 0.4 秒内下载超过这么多就立刻停（新开连接也算）
	StartupDelay time.Duration
	Tick         time.Duration
	TopK         int
	Explore      int
	LatencyURL   string // 量延迟用的小网址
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
		LatencyURL:   "https://www.gstatic.com/generate_204",
	}
}

type NodeStat struct {
	EWMA         float64   `json:"ewma"`
	LastMbps     float64   `json:"last_mbps"`
	Samples      int       `json:"samples"`
	Fails        int       `json:"fails"`
	LastTested   time.Time `json:"last_tested"`
	LastSuccess  time.Time `json:"last_success,omitempty"`       // 最近成功测速；旧记录未保存，暂用 LastTested 兼容
	SuccessKnown bool      `json:"success_time_known,omitempty"` // 区分已知无有效时间与旧版未记录
	LatMs        float64   `json:"lat_ms"`                       // 实测延迟（毫秒，滑动平均）
	LatFails     int       `json:"lat_fails"`                    // 连续几次量不出延迟
	TTFBMs       float64   `json:"ttfb_ms"`                      // 测速时的首字节时间（毫秒，滑动平均）；量不出延迟时拿它代替
}

const downloadPoolPolicyVersion = 3
const scoreLifetime = 24 * time.Hour

type State struct {
	Nodes          map[string]*NodeStat `json:"nodes"`
	LastFull       time.Time            `json:"last_full"`
	FullStart      time.Time            `json:"full_start"` // 非零 = 有一轮完整测速做到一半（被用户用网打断），下次接着测
	LastRound      time.Time            `json:"last_round"`
	DownMark       int64                `json:"down_mark"`
	Top            []string             `json:"top"`
	DownloadPolicy int                  `json:"download_policy,omitempty"` // 选路策略版本：变更时使旧下载池 incumbent 失效
}

type Engine struct {
	cfg   Config
	ctlMu sync.RWMutex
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

	statusExtra func() string // 覆写检查报告，写在 status.txt 最前面
	statusBody  string        // 上次写的测速部分
	statusAt    time.Time
	lastSteer   time.Time
	lastErr     string // 最近一次测速出的问题（写进 status.txt）
	lastErrAt   time.Time
	urlOK       string // 上次能下载的测试文件（6 小时内直接用，不用每次开测都先试下载）
	urlAt       time.Time

	banMu    sync.Mutex
	dlBanned map[string]time.Time // IDM 下载中途掉速的节点：到这个时间之前不进下载池
	topSnap  atomic.Value         // []string：下载池现在的节点
	wake     chan struct{}

	dlMu  sync.Mutex
	dlObs map[string]*dlObs // 下载池真实连接结果（按节点，短窗口统计）

	dlAttrOnce sync.Once // 端点读取不可用时只提示一次
}

// dlObs tracks only explicit dial failures observed on IDM connections routed
// through the managed download pool. A short rolling window avoids banning a
// node for a single transient failure.
type dlObs struct {
	windowStart time.Time
	failures    int
	attempts    map[string]time.Time
}

const (
	dlFailureWindow = 2 * time.Minute
	// One confirmed dial failure is enough to skip that endpoint on subsequent
	// IDM connections. A large IDM file fans out many parallel connections;
	// waiting for three distinct failed sockets lets a dead node be selected
	// repeatedly and makes the download look like a TLS/request failure.
	dlFailureLimit = 1
	dlBanDuration  = 30 * time.Minute
)

// ErrYield：测到一半发现用户在用网，主动让路。
var ErrYield = errors.New("你在用网，先暂停测速，等你空闲了再接着测")

func NewEngine(cfg Config, ctl *Ctl, logger *log.Logger) *Engine {
	e := &Engine{cfg: cfg, ctl: ctl, logf: logger.Printf, now: time.Now, probe: Probe, yield: true, wake: make(chan struct{}, 1)}
	e.st = e.loadState()
	e.topSnap.Store(append([]string(nil), e.st.Top...))
	return e
}

func (e *Engine) controller() *Ctl {
	e.ctlMu.RLock()
	defer e.ctlMu.RUnlock()
	return e.ctl
}

func (e *Engine) setController(ctl *Ctl) {
	e.ctlMu.Lock()
	e.ctl = ctl
	e.ctlMu.Unlock()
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
	if st.DownloadPolicy != downloadPoolPolicyVersion {
		st.Top = nil // do not carry a download-pool incumbent across policy versions
		st.DownloadPolicy = downloadPoolPolicyVersion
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

// successTime 兼容未记录成功时间的旧文件；旧 LastTested 可能是失败时间，不能保证其准确。
func (ns *NodeStat) successTime() time.Time {
	if ns.SuccessKnown || !ns.LastSuccess.IsZero() {
		return ns.LastSuccess
	}
	return ns.LastTested
}

// Compare with the smoothed value including this sample. Legacy snapshots
// without a last rate are not evidence of a collapse.
func (ns *NodeStat) collapsed() bool {
	return ns.LastMbps > 0 && ns.LastMbps < ns.EWMA/4
}

// Score is a time-discounted probe estimate, not an IDM throughput guarantee.
func (e *Engine) Score(name string) float64 {
	ns := e.st.Nodes[name]
	if ns == nil || ns.Samples <= 0 || ns.Fails != 0 || ns.EWMA <= 0 || math.IsNaN(ns.EWMA) || math.IsInf(ns.EWMA, 0) || ns.collapsed() {
		return 0
	}
	at, now := ns.successTime(), e.now()
	if at.IsZero() || at.After(now) {
		return 0
	}
	age := now.Sub(at)
	f := 1.0
	switch {
	case age > scoreLifetime:
		return 0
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
	now := e.now()
	// 为旧文件保留上一次已知时间，避免本次失败把旧分数刷新成新鲜分数。
	previous := ns.successTime()
	if !ns.SuccessKnown {
		ns.LastSuccess = previous
		ns.SuccessKnown = true
	}
	ns.LastTested = now
	if r.Err != nil || r.Mbps <= 0 || math.IsNaN(r.Mbps) || math.IsInf(r.Mbps, 0) {
		ns.Fails++
		ns.LastMbps = 0
		return
	}
	if previous.IsZero() || previous.After(now) || now.Sub(previous) > scoreLifetime || ns.collapsed() || ns.EWMA <= 0 || math.IsNaN(ns.EWMA) || math.IsInf(ns.EWMA, 0) || ns.Samples < 0 {
		ns.Samples, ns.EWMA = 0, 0
	}
	ns.LastSuccess = now
	ns.Fails = 0
	ns.LastMbps = r.Mbps
	e.clearDLBan(name)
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
	nodes    []string // RM-测速 里的全部节点
	alive    map[string]bool
	delay    map[string]int // 内核最近一次测出的延迟（毫秒，0 = 没有）
	fallback string         // 测速第1名 的第一个成员（SMART-NEXUS），助手不工作时的默认值
	topAll   map[string]map[string]bool
	topNow   map[string]string
}

var ErrNoGroups = errors.New("没找到 RM-测速 / 测速第1名 分组，请全局启用 RouteMind 覆写并检查 Smart 组")

func (e *Engine) view() (*groupsView, error) {
	ctl := e.controller()
	if ctl == nil {
		return nil, errors.New("控制器未连接")
	}
	px, err := ctl.Proxies()
	if err != nil {
		return nil, err
	}
	v, err := groupsViewFrom(px)
	if err != nil {
		return nil, err
	}
	// 两个接口虽都返回成功，仍可能在配置重载之间读到不一致的成员。
	// 不把缺失成员的快照用于测速或选路；退出恢复不依赖此检查。
	for _, n := range px[GroupProbe].All {
		if _, ok := px[n]; n == "" || !ok {
			return nil, errors.New("测速分组与节点列表不一致，暂不重新选路")
		}
	}
	return v, nil
}

// groupsViewFrom 只解析给定快照；选择节点必须用完整的 Proxies，而退出重置仅依赖已有分组。
func groupsViewFrom(px map[string]ProxyInfo) (*groupsView, error) {
	pg, ok := px[GroupProbe]
	if !ok || len(pg.All) == 0 {
		return nil, ErrNoGroups
	}
	t1, ok := px[GroupTop1]
	if !ok || len(t1.All) == 0 {
		return nil, ErrNoGroups
	}
	fallback := smartFallback(px, t1.All)
	v := &groupsView{alive: map[string]bool{}, delay: map[string]int{}, fallback: fallback, topAll: map[string]map[string]bool{}, topNow: map[string]string{}}
	ours := map[string]bool{GroupProbe: true}
	for _, n := range pg.All {
		info, ok := px[n]
		if !ok {
			continue
		}
		v.nodes = append(v.nodes, n)
		v.alive[n] = info.IsAlive()
		v.delay[n] = info.LastDelay()
	}
	for _, g := range TopGroups {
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
	return v, nil
}

// smartFallback：如果测速第 1 名里有明确的 Smart 分组，就用它作回退，而不是依赖列表顺序。
// 某些旧配置或不完整快照里可能没有 Smart 成员；这种情况下保留原来的首成员兜底。
func smartFallback(px map[string]ProxyInfo, members []string) string {
	if len(members) == 0 {
		return ""
	}
	fallback, smart := members[0], ""
	for _, name := range members {
		info, ok := px[name]
		if !ok || !strings.EqualFold(info.Type, "Smart") {
			continue
		}
		if name == "SMART-NEXUS" {
			return name
		}
		if smart == "" {
			smart = name
		}
	}
	if smart != "" {
		return smart
	}
	return fallback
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
	ctl := e.controller()
	if ctl == nil {
		return "", errors.New("控制器未连接")
	}
	for _, u := range e.cfg.TestURLs {
		for _, n := range tryNodes {
			if e.yield && e.userBusy(ctx) {
				return "", ErrYield
			}
			if err := ctl.Select(GroupProbe, n); err != nil {
				return "", err
			}
			r, yielded := e.guardedProbe(ctx, e.spec(u, 1<<20, 2*time.Second, 1))
			if yielded {
				return "", ErrYield
			}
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
	// 因下载连接异常暂停的节点优先复测，测速通过后才回到下载池。
	for _, n := range ranked {
		if e.isDLBanned(n) && !picked[n] && len(out) < e.cfg.TopK {
			out = append(out, n)
			picked[n] = true
		}
	}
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
	// Reserve at most one exploration slot for a recent drop. Keep at least
	// one for new/oldest members, and never exceed the quick-round budget.
	if e.cfg.Explore >= 2 {
		for i, n := range rest {
			ns := e.st.Nodes[n]
			if ns != nil && (ns.collapsed() || ns.Fails == 1) && e.now().Sub(ns.successTime()) <= scoreLifetime {
				copy(rest[1:i+1], rest[:i])
				rest[0] = n
				break
			}
		}
	}
	for i := 0; i < e.cfg.Explore && i < len(rest); i++ {
		out = append(out, rest[i])
		picked[rest[i]] = true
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
	if e.paused() {
		return true
	}
	ctl := e.controller()
	if ctx.Err() != nil || ctl == nil {
		return true
	}
	a, err := ctl.UserActivity()
	if err != nil {
		return true // 看不到用户活动时，不把未知当空闲
	}
	select {
	case <-ctx.Done():
		return true
	case <-time.After(e.cfg.Gap):
	}
	b, err := ctl.UserActivity()
	if err != nil || ctx.Err() != nil || e.paused() || e.cfg.Gap <= 0 || activityReset(a, b) {
		return true
	}
	return float64(activityDelta(a, b))/e.cfg.Gap.Seconds() > e.cfg.YieldRate
}

func (e *Engine) paused() bool {
	_, err := os.Stat(filepath.Join(e.cfg.DataDir, "pause-probes"))
	return !os.IsNotExist(err)
}

// 新连接的全部接收量由 activityDelta 计入。关闭的连接可能漏计尾部字节，
// 因此在测速前另用全局计数交叉检查。保留对同一连接计数回退的保护。
func activityReset(prev, cur map[string]int64) bool {
	for id, n := range cur {
		old, ok := prev[id]
		if n < 0 || (ok && n < old) {
			return true
		}
	}
	return false
}

// guardedOperation：开始前取得活动快照；观测失败、计数回退或用户活动时取消操作。
// 只能观察采样到的连接，不能保证不影响用户；初始空闲由调用者另外检查。
func (e *Engine) guardedOperation(ctx context.Context, run func(context.Context)) bool {
	if !e.yield {
		run(ctx) // 显式调试模式
		return false
	}
	ctl := e.controller()
	if ctx.Err() != nil || ctl == nil {
		return true
	}
	if e.paused() {
		return true
	}
	prev, err := ctl.UserActivity()
	if err != nil || ctx.Err() != nil {
		return true
	}
	pctx, cancel := context.WithCancel(ctx)
	defer cancel()
	done := make(chan struct{})
	type observation struct {
		prev    map[string]int64
		yielded bool
	}
	finished := make(chan observation, 1)
	go func() {
		state := observation{prev: prev}
		defer func() { finished <- state }()
		t := time.NewTicker(400 * time.Millisecond)
		defer t.Stop()
		for {
			select {
			case <-done:
				return
			case <-pctx.Done():
				state.yielded = true
				return
			case <-t.C:
			}
			cur, err := ctl.UserActivity()
			if err != nil || pctx.Err() != nil || e.paused() || activityReset(state.prev, cur) || activityDelta(state.prev, cur) > e.cfg.YieldBytes {
				state.yielded = true
				cancel()
				return
			}
			state.prev = cur
		}
	}()
	run(pctx)
	close(done)
	var state observation
	select {
	case state = <-finished:
	case <-time.After(time.Second):
		// 命名管道调用可能被内核阻塞；不无限等待，也不采用无法验证的测速结果。
		cancel()
		return true
	}
	if state.yielded || ctx.Err() != nil {
		return true
	}
	// 短测速可能在第一次 0.4 秒轮询前结束，额外核对收尾快照。
	cur, err := ctl.UserActivity()
	if err != nil || ctx.Err() != nil || e.paused() || activityReset(state.prev, cur) || activityDelta(state.prev, cur) > e.cfg.YieldBytes {
		return true
	}
	return false
}

// guardedProbe 只有通过收尾检查后才返回测量结果。
func (e *Engine) guardedProbe(ctx context.Context, spec ProbeSpec) (ProbeResult, bool) {
	var result ProbeResult
	if e.guardedOperation(ctx, func(probeCtx context.Context) { result = e.probe(probeCtx, spec) }) {
		return ProbeResult{Err: ErrYield}, true
	}
	return result, false
}

func (e *Engine) Round(ctx context.Context, full bool) error {
	v, err := e.view()
	if err != nil {
		return err
	}
	ctl := e.controller()
	if ctl == nil {
		return errors.New("控制器未连接")
	}
	if full && e.st.FullStart.IsZero() {
		e.st.FullStart = e.now()
	}
	targets := e.chooseTargets(v, full)
	if len(targets) == 0 {
		if full { // 上次已经测到最后一个了
			e.st.LastFull, e.st.FullStart = e.now(), time.Time{}
			return e.Steer(nil)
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
	measureLat := true
	okCount, done := 0, 0
	for _, n := range targets {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		// 分批提交，避免数百个节点全部测完后才开始选路。
		if full && e.yield && done == 6 {
			e.st.LastRound = e.now()
			e.logf("本批已完成 %d 个，剩余 %d 个待测", done, len(targets)-done)
			return e.Steer(nil)
		}
		if e.yield && e.userBusy(ctx) {
			e.st.LastRound = e.now()
			e.logf("%s暂停：已测 %d / %d，%v", kind, done, len(targets), ErrYield)
			if err := e.Steer(nil); err != nil {
				return err
			}
			return ErrYield
		}
		done++
		if err := ctl.Select(GroupProbe, n); err != nil {
			return err
		}
		if e.latProbe(ctx, n) {
			e.st.LastRound = e.now()
			if err := e.Steer(nil); err != nil {
				return err
			}
			return ErrYield
		}
		r, yielded := e.guardedProbe(ctx, e.spec(u, maxBytes, dur, e.cfg.Streams))
		if yielded { // 测到一半用户开始用网：这次结果作废（不算失败），先让路
			e.st.LastRound = e.now()
			e.logf("%s暂停：已测 %d / %d，%v", kind, done-1, len(targets), ErrYield)
			if err := e.Steer(nil); err != nil {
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
	return e.Steer(nil)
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
	var ctl *Ctl
	if v == nil {
		var err error
		if v, err = e.view(); err != nil {
			return err
		}
	}
	rank := e.Ranking(v.nodes)
	// 下载池只接收内核可用、未暂停的节点。空位回退给 Smart。
	dlRank := make([]string, 0, len(rank))
	for _, n := range rank {
		if !e.isDLBanned(n) && v.alive[n] {
			dlRank = append(dlRank, n)
		}
	}
	// IDM 相对速率保留为诊断数据，不参与路线决策：同主机、稳定连接集合也不能证明不同路径属于同一文件或需求。
	dlEst := e.dlEstimator(dlRank)
	// 优先使用速度接近第一名的节点。
	// IDM 的并发分片和剩余任务量未知，因此这个排序不保证总耗时或最终下载速度。
	weak := func(n string) bool {
		return dlEst(n) < 0.15
	}
	want := make([]string, len(TopGroups))
	// 第 1 名防抖：现任还在前列，且挑战者快不到 20%，就不换
	cur := ""
	if len(e.st.Top) > 0 && e.st.Top[0] != v.fallback && !e.isDLBanned(e.st.Top[0]) && v.alive[e.st.Top[0]] {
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
	// 不慢的候选不足 6 个时先重复放；多个不同节点可让 IDM 有机会把并行连接分散到不同路径，
	// 但无法保证同一个任务会使用这些路径，也不保证因此更快。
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
		want[i] = target
		if set, ok := v.topAll[g]; !ok || !set[target] {
			continue
		}
		if v.topNow[g] == target {
			continue
		}
		if ctl == nil {
			ctl = e.controller()
			if ctl == nil {
				return errors.New("控制器未连接")
			}
		}
		if err := ctl.Select(g, target); err != nil {
			return err
		}
		e.logf("%s → %s（%.1f Mbps）", g, target, e.Score(target))
	}
	e.st.Top = want
	e.topSnap.Store(append([]string(nil), want...))
	e.saveState()
	e.writeStatus(v, rank)
	e.lastSteer = e.now()
	return nil
}

// dlEstimator：下载池「弱候选」判断用的探测速率分数（0～0.5），不读取 IDM 相对值。
func (e *Engine) dlEstimator(nodes []string) func(string) float64 {
	top := 0.0
	for _, n := range nodes {
		top = math.Max(top, e.Score(n))
	}
	return func(n string) float64 {
		if top <= 0 {
			return 0
		}
		return 0.5 * e.Score(n) / top
	}
}

// Reset：退出/卸载时把分组交还给 Smart。
func (e *Engine) Reset() {
	// 重置只需要已有分组及其成员，不需要订阅源节点清单；失败时仍不能保证重置成功。
	ctl := e.controller()
	if ctl == nil {
		return
	}
	px, err := ctl.BaseProxies()
	if err != nil {
		return
	}
	v, err := groupsViewFrom(px)
	if err != nil {
		return
	}
	for _, g := range TopGroups {
		if v.topNow[g] != v.fallback && v.topAll[g][v.fallback] {
			_ = ctl.Select(g, v.fallback)
		}
	}
	if e.cfg.DataDir != "" && e.st != nil {
		e.saveState()
	}
}

func (e *Engine) writeStatus(v *groupsView, rank []string) {
	var b strings.Builder
	fmt.Fprintf(&b, "RouteMind 测速助手（第 %s 版）—— 更新于 %s\r\n\r\n", Version, e.now().Format("2006-01-02 15:04"))
	fmt.Fprintf(&b, "节点总数 %d，有测速成绩的 %d 个。\r\n", len(v.nodes), len(rank))
	fmt.Fprintf(&b, "上次完整测速：%s；上次测速：%s\r\n", fmtTime(e.st.LastFull), fmtTime(e.st.LastRound))
	if e.paused() {
		b.WriteString("主动测速已暂停，可在面板中恢复。\r\n")
	} else if e.hungry(v) {
		b.WriteString("当前可用节点的有效成绩不足，等待空闲复测。没有合格成绩时由原分组兜底。\r\n")
	}
	if e.lastErr != "" {
		fmt.Fprintf(&b, "最近一次测速的问题（%s）：%s\r\n", fmtTime(e.lastErrAt), e.lastErr)
	}
	b.WriteString("\r\n")
	b.WriteString("近 24 小时测速评分（非实际文件下载速度，离线节点不入池）：\r\n")
	for i, n := range rank {
		if i >= 15 {
			break
		}
		ns := e.st.Nodes[n]
		mark := ""
		if e.isDLBanned(n) {
			mark = "  ← 下载连接异常，暂停中（优先复测）"
		}
		fmt.Fprintf(&b, "  %2d. %-30s %7.1f Mbps   （测过 %d 次，最近一次 %s）%s\r\n", i+1, n, e.Score(n), ns.Samples, fmtTime(ns.LastTested), mark)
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

func fmtTime(t time.Time) string {
	if t.IsZero() {
		return "还没有"
	}
	return t.Format("01-02 15:04")
}

// trafficRate：用户当前的下载速度（字节/秒），量 3 秒。
func (e *Engine) trafficRate(ctx context.Context) (float64, int64, error) {
	ctl := e.controller()
	if ctl == nil {
		return 0, 0, errors.New("控制器未连接")
	}
	a, err := ctl.DownloadTotal()
	if err != nil {
		return 0, 0, err
	}
	select {
	case <-ctx.Done():
		return 0, a, ctx.Err()
	case <-time.After(3 * time.Second):
	}
	b, err := ctl.DownloadTotal()
	if err != nil {
		return 0, a, err
	}
	d := b - a
	if d < 0 {
		return 0, b, errors.New("下载计数已重置，等待下一次采样")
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

// resetQuietObservation：控制器不可用时，未知时段不能累计为“连续安静”。
func (e *Engine) resetQuietObservation() {
	e.prevAt = time.Time{}
	e.quietSince = time.Time{}
}

// observeQuietTrafficTotal 只用相邻、单调且间隔有限的总下载计数窗口建立安静期。
func (e *Engine) observeQuietTrafficTotal(down int64, at time.Time) float64 {
	var rate float64
	if !e.prevAt.IsZero() {
		dt := at.Sub(e.prevAt)
		maxGap := 2 * e.cfg.Tick
		if maxGap <= 0 {
			maxGap = 2 * time.Minute
		}
		if dt <= 0 || dt > maxGap || down < e.prevTotal {
			e.quietSince = time.Time{}
		} else {
			rate = float64(down-e.prevTotal) / dt.Seconds()
		}
	}
	e.prevTotal, e.prevAt = down, at
	if e.quietSince.IsZero() || rate > e.cfg.QuietRate {
		e.quietSince = at
	}
	return rate
}

// acceptQuietTrafficRate：三秒瞬时采样检测到活动时重启安静计时；采样失败则清掉基线。
func (e *Engine) acceptQuietTrafficRate(rate float64, err error, at time.Time) bool {
	if err != nil {
		e.resetQuietObservation()
		return false
	}
	if rate > e.cfg.IdleRate {
		e.quietSince = at
		return false
	}
	return true
}

func (e *Engine) Run(ctx context.Context) {
	started := e.now()
	backoff := time.Duration(0)
	go e.watchDownloadLogs(ctx)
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
		ctl := e.controller()
		if ctl == nil {
			e.resetQuietObservation()
			continue
		}
		if _, err := ctl.Version(); err != nil {
			e.resetQuietObservation()
			e.logf("连不上内核：%v（%s 后重试）", err, e.cfg.Tick)
			if c, err2 := Discover(); err2 == nil {
				e.setController(c)
				e.logf("重新连上内核：%s", c.Desc)
			}
			continue
		}
		// 分组被重置（比如 Clash Party 重新加载了配置）时，补回上次的选择
		v, err := e.view()
		if err == nil {
			for i, g := range TopGroups {
				if _, ok := v.topAll[g]; !ok {
					continue // 旧覆写没有这个位置
				}
				if i < len(e.st.Top) && e.st.Top[i] != "" && (v.topNow[g] != e.st.Top[i] || (e.st.Top[i] != v.fallback && (!v.alive[e.st.Top[i]] || e.Score(e.st.Top[i]) == 0))) {
					_ = e.Steer(v)
					break
				}
			}
			if e.topHasDLBanned() || e.now().Sub(e.lastSteer) > 10*time.Minute {
				_ = e.Steer(v)
			}
		} else {
			e.resetQuietObservation()
			e.logf("%v", err)
			if errors.Is(err, ErrNoGroups) {
				backoff = 15 * time.Second
			}
			continue
		}
		if e.paused() {
			e.resetQuietObservation()
			continue
		}
		down, err := ctl.DownloadTotal()
		if err != nil {
			e.resetQuietObservation()
			continue
		}
		// 只把间隔不长、计数单调的窗口当作连续安静观察；漏采/回退后重新计时。
		e.observeQuietTrafficTotal(down, e.now())
		run, full := e.Decide(down, started)
		if !run {
			continue
		}
		if e.now().Sub(e.quietSince) < e.cfg.QuietFor && !e.needMeasure(v) {
			continue // 要连续安静几分钟才测；读网页时停几秒不算。还没测出成绩时不等（每个节点测之前、测的途中都会看你在不在用网）
		}
		rate, _, err := e.trafficRate(ctx)
		if !e.acceptQuietTrafficRate(rate, err, e.now()) {
			continue
		}
		e.lastErr = ""
		if err := e.Round(ctx, full); err != nil && !errors.Is(err, ErrYield) {
			e.logf("测速中断：%v", err)
			e.lastErr, e.lastErrAt = err.Error(), e.now()
			if v, readErr := e.view(); readErr == nil {
				e.writeStatus(v, e.Ranking(v.nodes))
			}
		}
		if d, err := ctl.DownloadTotal(); err == nil {
			e.st.DownMark = d // 测速自己用掉的流量不算「用户在用网」
			e.prevTotal, e.prevAt = d, e.now()
		}
		e.quietSince = time.Time{} // 测速自己的流量不算用户在用网；下一分钟重新开始计
		e.saveState()
	}
}

// hungry：当前有正分的节点少于配置的 HungryMin；这是调度信号，不代表所有其余节点都不可用。
func (e *Engine) hungry(v *groupsView) bool {
	n := 0
	for name, alive := range v.alive {
		if alive && e.Score(name) > 0 {
			n++
		}
	}
	return n < e.cfg.HungryMin
}

// needMeasure：节点正分不足，或距上次测速尝试已超过完整轮周期时，跳过 5 分钟安静等待。
// 这仍须通过后面的低流量检查；测量期间的活动保护也是抽样，不能保证完全不占网。
func (e *Engine) needMeasure(v *groupsView) bool {
	return e.hungry(v) || e.now().Sub(e.st.LastRound) > e.cfg.FullEvery
}

// isDLBanned：IDM 下载中途掉速的节点，到 until 之前不进下载池。
func (e *Engine) isDLBanned(n string) bool {
	e.banMu.Lock()
	defer e.banMu.Unlock()
	until, ok := e.dlBanned[n]
	if !ok {
		return false
	}
	if !e.now().Before(until) {
		delete(e.dlBanned, n)
		return false
	}
	return true
}

// clearDLBan restores a node after an explicit successful probe.
func (e *Engine) clearDLBan(n string) {
	e.banMu.Lock()
	delete(e.dlBanned, n)
	e.banMu.Unlock()
	e.dlMu.Lock()
	delete(e.dlObs, n)
	e.dlMu.Unlock()
}

// watchDownloadLogs consumes Mihomo's warning stream. Mihomo does not report
// TLS handshake or remote HTTP status failures as dial errors, so those are
// intentionally not inferred here.
func (e *Engine) watchDownloadLogs(ctx context.Context) {
	for ctx.Err() == nil {
		ctl := e.controller()
		if ctl == nil {
			if !waitContext(ctx, time.Second) {
				return
			}
			continue
		}
		err := ctl.StreamLogs(ctx, "warning", func(_ string, payload string) {
			e.observeDownloadLog(payload)
		})
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			e.logf("下载连接日志订阅中断：%v", err)
		}
		if !waitContext(ctx, 2*time.Second) {
			return
		}
	}
}

func waitContext(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

func (e *Engine) observeDownloadLog(payload string) {
	lower := strings.ToLower(payload)
	if !strings.Contains(lower, "idman.exe") || !strings.Contains(lower, "error:") {
		return
	}
	// Require the exact managed-pool route and a dial/connect failure. Merely
	// seeing a node name, HTTP status, or unrelated IDM warning is not evidence.
	if !strings.Contains(payload, "下载优选") ||
		!(strings.Contains(lower, "connect error:") || strings.Contains(lower, "dial tcp ")) {
		return
	}
	// Read only the outbound expression between "dial " and " (match "; the
	// destination/error suffix may contain arbitrary text and is not attribution.
	const dialPrefix = "dial "
	start := strings.Index(lower, dialPrefix)
	if start < 0 {
		return
	}
	start += len(dialPrefix)
	endRel := strings.Index(lower[start:], " (match ")
	if endRel < 0 {
		return
	}
	outbound := strings.TrimSpace(payload[start : start+endRel])
	if outbound != "下载优选" && !strings.HasPrefix(outbound, "下载优选[") {
		return
	}
	// Mihomo can emit several warnings while retrying one inbound connection.
	// Count only the first warning for its IDM source socket in the short window.
	marker := strings.Index(lower, "(idman.exe)")
	if marker < 0 {
		return
	}
	left := strings.TrimSpace(payload[:marker])
	space := strings.LastIndexAny(left, " \t")
	source := left[space+1:]
	if _, _, err := net.SplitHostPort(source); err != nil {
		return
	}
	// Resolve the failed outbound endpoint to exactly one currently selected
	// pool member. The route prefix names only the selector group.
	errAt := strings.Index(lower, " error: ")
	if errAt < 0 {
		return
	}
	fields := strings.Fields(strings.TrimSpace(payload[errAt+len(" error: "):]))
	if len(fields) == 0 {
		return
	}
	endpoint := strings.TrimSuffix(fields[0], ":")
	targetHost, targetPort, err := net.SplitHostPort(endpoint)
	if err != nil {
		return
	}
	top, _ := e.topSnap.Load().([]string)
	if len(top) == 0 {
		return
	}
	ctl := e.controller()
	if ctl == nil {
		return
	}
	// Mihomo's /proxies omits server/port for outbound nodes. Resolve the
	// endpoint from the generated Clash Party config and provider files.
	endpoints, err := ctl.NodeEndpoints()
	if err != nil {
		e.dlAttrOnce.Do(func() {
			e.logf("无法读取节点端点，IDM 失败隔离暂不可用")
		})
		return
	}
	var node string
	for _, name := range top {
		ep, ok := endpoints[name]
		// Clash Party can refresh its local provider cache while Mihomo is
		// still serving connections from the previous provider snapshot. The
		// warning then names the old endpoint while the current provider file
		// either no longer contains it or has a new endpoint under the same
		// node name. Alaxee node names encode the exact server:port after the
		// final " | "; accept that strict form only when it matches the warning.
		if named, namedOK := endpointFromProxyName(name); namedOK &&
			(!ok || !strings.EqualFold(ep.Server, targetHost) || strconv.Itoa(ep.Port) != targetPort) {
			ep, ok = named, true
		}
		if !ok || ep.Server == "" || ep.Port == 0 {
			continue
		}
		if strings.EqualFold(ep.Server, targetHost) && strconv.Itoa(ep.Port) == targetPort {
			if node != "" && node != name {
				return // ambiguous server endpoint: fail closed
			}
			node = name
		}
	}
	if node == "" {
		return
	}
	now := e.now()
	banned := false
	e.dlMu.Lock()
	if e.dlObs == nil {
		e.dlObs = make(map[string]*dlObs)
	}
	o := e.dlObs[node]
	if o == nil || now.Sub(o.windowStart) > dlFailureWindow || now.Before(o.windowStart) {
		o = &dlObs{windowStart: now, attempts: make(map[string]time.Time)}
		e.dlObs[node] = o
	}
	if _, exists := o.attempts[source]; exists {
		e.dlMu.Unlock()
		return
	}
	o.attempts[source] = now
	o.failures++
	if o.failures >= dlFailureLimit {
		delete(e.dlObs, node)
		banned = true
	}
	e.dlMu.Unlock()
	if !banned {
		return
	}
	e.banMu.Lock()
	if e.dlBanned == nil {
		e.dlBanned = make(map[string]time.Time)
	}
	e.dlBanned[node] = now.Add(dlBanDuration)
	e.banMu.Unlock()
	e.logf("下载连接连续失败：%s，暂停进入下载池 %s", node, dlBanDuration)
	select {
	case e.wakeCh() <- struct{}{}:
	default:
	}
}

func endpointFromProxyName(name string) (NodeEndpoint, bool) {
	separator := strings.LastIndex(name, " | ")
	if separator < 0 || separator+3 >= len(name) {
		return NodeEndpoint{}, false
	}
	host, portText, err := net.SplitHostPort(strings.TrimSpace(name[separator+3:]))
	if err != nil || host == "" {
		return NodeEndpoint{}, false
	}
	port, err := strconv.Atoi(portText)
	if err != nil || port < 1 || port > 65535 {
		return NodeEndpoint{}, false
	}
	return NodeEndpoint{Server: host, Port: port}, true
}

func (e *Engine) topHasDLBanned() bool {
	for _, n := range e.st.Top {
		if n != "" && e.isDLBanned(n) {
			return true
		}
	}
	return false
}

func (e *Engine) wakeCh() chan struct{} {
	e.banMu.Lock()
	defer e.banMu.Unlock()
	if e.wake == nil {
		e.wake = make(chan struct{}, 1)
	}
	return e.wake
}

// latProbe：经过测速入口（此时 RM-测速 已切到要测的节点），用全新连接访问 2 次很小的网址，
// 量新连接延迟。返回 true 表示安全监控要求让路；被取消或不可信的结果不改变节点记录。
func (e *Engine) latProbe(ctx context.Context, name string) bool {
	if e.cfg.LatencyURL == "" {
		return false
	}
	var sum float64
	var okN int
	var attempted bool
	yielded := e.guardedOperation(ctx, func(probeCtx context.Context) {
		pu, _ := url.Parse(fmt.Sprintf("http://127.0.0.1:%d", e.cfg.ProbePort))
		tr := &http.Transport{Proxy: http.ProxyURL(pu), DisableKeepAlives: true}
		defer tr.CloseIdleConnections()
		cl := &http.Client{Transport: tr, Timeout: 3 * time.Second}
		for k := 0; k < 2; k++ {
			req, err := http.NewRequestWithContext(probeCtx, "GET", e.cfg.LatencyURL, nil)
			if err != nil {
				return
			}
			attempted = true
			t0 := time.Now()
			resp, err := cl.Do(req)
			if err != nil {
				continue
			}
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
			_ = resp.Body.Close()
			if resp.StatusCode < 500 {
				sum += float64(time.Since(t0).Milliseconds())
				okN++
			}
		}
	})
	if yielded || ctx.Err() != nil {
		return true
	}
	if !attempted {
		return false
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	ns := e.st.Nodes[name]
	if ns == nil {
		ns = &NodeStat{}
		e.st.Nodes[name] = ns
	}
	if okN == 0 {
		ns.LatFails++
		return false
	}
	ns.LatFails = 0
	ms := sum / float64(okN)
	if ns.LatMs == 0 {
		ns.LatMs = ms
	} else {
		ns.LatMs = 0.5*ns.LatMs + 0.5*ms
	}
	return false
}
