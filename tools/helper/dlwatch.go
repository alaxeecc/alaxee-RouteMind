package main

// 下载监护（第 12 版）：盯着 IDM 正在下载的连接，发现「一开始很快、后面掉到几十 KB」就换节点。
//
// 为什么需要：测速只量 2～3 秒，量的是「一开始有多快」。很多节点是 Cloudflare Workers 搭的，
// 免费版 Workers 转发大文件时会被中途限制或掐断（edgetunnel 的 issue #1557、#1364 都有人报告），
// 这种节点测速分数很高，真下载时却跑一会儿就掉速。只有看真实下载才知道。
//
// 做法（不额外产生流量，只读内核的连接列表，每 2 秒一次）：
//   - 把 IDM 的连接按「网站 + 节点」汇总，算最近 15 秒的速度和曾经到过的最高速度；
//   - 同一个下载，走别的节点的连接还很快（≥ 300 KB/s），走这个节点的不到它的 1/5、而且低于 256 KB/s → 是这个节点的问题；
//   - 只走了一个节点：曾经 ≥ 1 MB/s，最近 15 秒 < 64 KB/s → 很可能是这个节点掉速；
//   - 所有节点一起变慢 → 是网站或你自己网络的限制，换节点没用，不动。
// 判定是节点的问题时：这个节点 6 小时内不进下载池（再犯 12、24、最多 48 小时），助手马上换上下一个。
// 只影响之后新开的连接（IDM 会把剩下的部分分给新连接）；第 14 版起**不再关任何连接**——
// 第 12、13 版会关掉慢连接让 IDM 重连，但有的下载链接只能用一次或会过期，重连就失败（用户反馈「IDM 下载不了」）。
// 同一个网站 10 分钟里在两个不同节点上都「掉速」，多半是网站自己限速：不再拉黑节点，最多帮它重连 3 次。

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

const GroupDL = "下载优选"

const zeroRate = 1 << 10 // 低于 1 KB/s 当作「一个字节都没有」

type DLWatchConfig struct {
	Window      time.Duration // 量「现在的速度」的窗口
	MinAge      time.Duration // 这个节点上的下载至少进行了这么久才判断
	FastRate    float64       // 曾经到过这个速度（字节/秒）才算「掉速」
	SlowRate    float64       // 最近低于这个算掉速
	SiblingRate float64       // 同一下载走别的节点的连接至少这么快，才拿来对比
	NodeSlow    float64       // ……而这个节点低于这个（字节/秒），才算它的问题（只是慢一些不算）
	BanBase     time.Duration
	BanMax      time.Duration
	HostWindow  time.Duration // 同一个网站的统计窗口
	MaxRescue   int           // 同一个网站在窗口内最多帮它重连几次
	MaxPaused   int           // 同时最多暂停几个节点：更多节点「都慢」说明是网站或网络的问题，不是节点
	Reconnect   bool          // 关掉慢连接让 IDM 重连。第 14 版起默认关：有的下载链接只能用一次，连接被关后 IDM 重连会失败
}

func DefaultDLWatchConfig() DLWatchConfig {
	// 第 16 版收紧：v15 用 15 秒窗口、「比同一下载的别的节点慢 5 倍且 < 256 KB/s」就暂停，
	// IDM 开 32 条连接时每个节点分到的本来就少、快慢随机，一天暂停了 36 次、前 15 名停了 13 个，反而把 IDM 推到慢节点上。
	// 现在：看 30 秒、按每条连接比；每条只剩几十 KB（< 48 KB/s）才算；对比的节点每条要 ≥ 512 KB/s 且快 10 倍以上；同时最多暂停 3 个。
	return DLWatchConfig{Window: 30 * time.Second, MinAge: 40 * time.Second, FastRate: 1 << 20, SlowRate: 48 << 10,
		SiblingRate: 512 << 10, NodeSlow: 48 << 10, BanBase: 6 * time.Hour, BanMax: 48 * time.Hour, HostWindow: 10 * time.Minute, MaxRescue: 3, MaxPaused: 3}
}

type dlSample struct {
	at  time.Time
	cum int64
}

// dlKey：一个网站在一个节点上的全部 IDM 连接（含已经断掉的）。
type dlKey struct {
	host, node string
	first      time.Time
	lastActive time.Time
	cum        int64 // 累计下载字节
	samples    []dlSample
	peak       float64 // 5 秒窗口的最高速度
	active     []string
	acted      time.Time
}

type dlHost struct {
	maxConns int // 同时最多几条连接（≥ 2 说明支持断点续传）
	faults   []dlFault
	rescues  []time.Time
	together time.Time // 上次记「一起慢」的时间
}

type dlFault struct {
	at   time.Time
	node string
}

// DLEvent：写进 status.txt 的一条记录（不写网站名，只写节点）。
type DLEvent struct {
	At     time.Time `json:"at"`
	Kind   string    `json:"kind"` // node / alone / server / together
	Node   string    `json:"node,omitempty"`
	Peak   float64   `json:"peak,omitempty"`
	Now    float64   `json:"now,omitempty"`
	Sib    float64   `json:"sib,omitempty"`
	Killed int       `json:"killed,omitempty"`
	Hours  float64   `json:"hours,omitempty"`
	Again  bool      `json:"again,omitempty"` // 节点已经在暂停期
}

type dlBan struct {
	Until   time.Time `json:"until"`
	Strikes int       `json:"strikes"`
	Last    time.Time `json:"last"`
}

type dlNodeUse struct {
	Bytes int64   `json:"bytes"`
	Secs  float64 `json:"secs"` // 有连接在下载的秒数
}

// dlRel：这个节点每条连接的速度 ÷ 同一个下载里最快节点每条连接的速度（1 = 最快；滑动平均）。
// 和网站、IDM 开几条连接无关，只比「同一时刻、同一个下载」里各节点的表现，所以能直接比节点。
type dlRel struct {
	V  float64   `json:"v"`
	N  int       `json:"n"`
	At time.Time `json:"at"`
}

const relFresh = 12 * time.Hour // 超过这么久没量过，就当不知道（晚上和白天差别大）

type dlPending struct {
	ids  []string
	node string
	at   time.Time
	wait bool // 节点被暂停了：等它从下载池换掉再关
}

type DLWatch struct {
	cfg  DLWatchConfig
	dir  string
	now  func() time.Time
	logf func(string, ...any)

	mu      sync.Mutex
	prev    map[string]int64 // 连接 id → 上次看到的字节数
	keys    map[string]*dlKey
	hosts   map[string]*dlHost
	pending []dlPending
	lastAt  time.Time
	stalls  map[string][]time.Time // 节点 → 最近「收到过数据后 15 秒没动静」的时间

	Ver       int                   `json:"ver"`
	Many      int                   `json:"many"` // 已经停了好几个、不再暂停的次数
	Bans      map[string]*dlBan     `json:"bans"`
	Events    []DLEvent             `json:"events"`
	Use       map[string]*dlNodeUse `json:"use"` // 过去这段时间每个节点实际帮 IDM 下了多少
	UseDay    time.Time             `json:"use_day"`
	ViaSmart  int64                 `json:"via_smart"`  // 没走下载池（下载池暂时不可用、退回 Smart）的字节
	Idle      int                   `json:"idle"`       // 帮 IDM 重连「卡住或空着」的连接的次数
	BusyBytes int64                 `json:"busy_bytes"` // IDM 在下载的时候一共下了多少
	BusySecs  float64               `json:"busy_secs"`  // IDM 在下载的秒数
	PeakTotal float64               `json:"peak_total"` // IDM 合计最快（字节/秒，约 6 秒平均）
	MaxConns  int                   `json:"max_conns"`  // IDM 同时最多几条连接
	Rel       map[string]*dlRel     `json:"rel"`        // 第 17 版：每个节点在真实下载里「每条连接有多快」（相对同一下载里最快的节点）
	relAt     time.Time
	allCum    int64   // IDM 累计字节（不存盘，只用来算合计速度）
	nowRate   float64 // IDM 最近几秒的合计速度
	nowAt     time.Time
	lastCum   int64
	recent    []dlSample
}

func NewDLWatch(cfg DLWatchConfig, dir string, logf func(string, ...any)) *DLWatch {
	w := &DLWatch{cfg: cfg, dir: dir, now: time.Now, logf: logf, prev: map[string]int64{}, keys: map[string]*dlKey{}, hosts: map[string]*dlHost{}, stalls: map[string][]time.Time{}}
	if dir != "" {
		if b, err := os.ReadFile(w.path()); err == nil {
			_ = json.Unmarshal(b, w)
		}
	}
	if w.Ver < 16 { // 第 15 版以前的暂停大多是误判（见 DefaultDLWatchConfig）：全部作废
		w.Bans, w.Events, w.Ver = nil, nil, 16
	}
	if w.Bans == nil {
		w.Bans = map[string]*dlBan{}
	}
	if w.Use == nil {
		w.Use = map[string]*dlNodeUse{}
	}
	if w.Rel == nil {
		w.Rel = map[string]*dlRel{}
	}
	return w
}

func (w *DLWatch) path() string { return filepath.Join(w.dir, "download.json") }

func (w *DLWatch) save() {
	if w.dir == "" {
		return
	}
	b, _ := json.MarshalIndent(w, "", " ")
	_ = os.WriteFile(w.path(), b, 0o644)
}

// ActiveBans：现在还在暂停期的节点（启动时告诉测速助手）。
func (w *DLWatch) ActiveBans() map[string]time.Time {
	w.mu.Lock()
	defer w.mu.Unlock()
	out := map[string]time.Time{}
	for n, b := range w.Bans {
		if w.now().Before(b.Until) {
			out[n] = b.Until
		}
	}
	return out
}

func isDLConn(c ConnInfo) bool { return hasChain(c, GroupDL) }

func hasChain(c ConnInfo, g string) bool {
	for _, ch := range c.Chains {
		if ch == g {
			return true
		}
	}
	return false
}

func connHost(c ConnInfo) string {
	if c.Metadata.Host != "" {
		return strings.ToLower(c.Metadata.Host)
	}
	if c.Metadata.SniffHost != "" {
		return strings.ToLower(c.Metadata.SniffHost)
	}
	return "?"
}

// rateSince：从 d 之前到现在的平均速度；数据不够这么久返回 -1。
func (k *dlKey) rateSince(now time.Time, d time.Duration) float64 {
	var base *dlSample
	for i := len(k.samples) - 1; i >= 0; i-- {
		if !k.samples[i].at.After(now.Add(-d)) {
			base = &k.samples[i]
			break
		}
	}
	if base == nil {
		return -1
	}
	sec := now.Sub(base.at).Seconds()
	if sec <= 0 {
		return -1
	}
	return float64(k.cum-base.cum) / sec
}

// Observe：处理一次连接快照。bans = 要暂停的节点；kill = 现在可以关掉的连接。
// topHas(node)：下载池里现在还有没有这个节点（换掉之后才关连接，否则 IDM 重连可能又分到它）。
func (w *DLWatch) Observe(conns []ConnInfo, topHas func(string) bool) (bans map[string]time.Time, kill []string) {
	now := w.now()
	w.mu.Lock()
	defer w.mu.Unlock()
	dt := 0.0
	if !w.lastAt.IsZero() {
		dt = now.Sub(w.lastAt).Seconds()
	}
	w.lastAt = now
	if now.Sub(w.UseDay) > 24*time.Hour {
		w.Use, w.UseDay, w.ViaSmart, w.Idle = map[string]*dlNodeUse{}, now, 0, 0
		w.BusyBytes, w.BusySecs, w.PeakTotal, w.MaxConns, w.Many = 0, 0, 0, 0, 0
	}

	next := map[string]int64{}
	for _, k := range w.keys {
		k.active = k.active[:0]
	}
	nconn := 0
	seenNode := map[string]bool{}
	hostConns := map[string]int{}
	for _, c := range conns {
		if !isDLConn(c) || len(c.Chains) == 0 {
			continue
		}
		node, host := c.Chains[0], connHost(c)
		next[c.ID] = c.Download
		d := c.Download
		if p, ok := w.prev[c.ID]; ok {
			d = c.Download - p
		}
		if d < 0 {
			d = 0
		}
		id := host + "\x00" + node
		k := w.keys[id]
		if k == nil {
			k = &dlKey{host: host, node: node, first: now}
			w.keys[id] = k
		}
		k.cum += d
		k.active = append(k.active, c.ID)
		k.lastActive = now
		hostConns[host]++
		u := w.Use[node]
		if u == nil {
			u = &dlNodeUse{}
			w.Use[node] = u
		}
		u.Bytes += d
		w.allCum += d
		nconn++
		if !hasChain(c, "RM-下载池") {
			w.ViaSmart += d
		}
		if !seenNode[node] && dt > 0 && dt < 10 {
			u.Secs += dt
			seenNode[node] = true
		}
	}
	w.prev = next
	// IDM 合计速度、同时几条连接
	if nconn > w.MaxConns {
		w.MaxConns = nconn
	}
	if nconn > 0 && dt > 0 && dt < 10 {
		w.BusySecs += dt
		w.BusyBytes += w.allCum - w.lastCum
	}
	w.lastCum = w.allCum
	w.recent = append(w.recent, dlSample{now, w.allCum})
	for len(w.recent) > 0 && now.Sub(w.recent[0].at) > 6*time.Second {
		w.recent = w.recent[1:]
	}
	if n := len(w.recent); n >= 2 {
		if sec := w.recent[n-1].at.Sub(w.recent[0].at).Seconds(); sec >= 4 {
			r := float64(w.recent[n-1].cum-w.recent[0].cum) / sec
			if r > w.PeakTotal {
				w.PeakTotal = r
			}
			w.nowRate, w.nowAt = r, now
		}
	}
	for h, n := range hostConns {
		hs := w.hosts[h]
		if hs == nil {
			hs = &dlHost{}
			w.hosts[h] = hs
		}
		if n > hs.maxConns {
			hs.maxConns = n
		}
	}
	// 记样本、清掉结束了的下载
	for id, k := range w.keys {
		if now.Sub(k.lastActive) > time.Minute {
			delete(w.keys, id)
			continue
		}
		k.samples = append(k.samples, dlSample{now, k.cum})
		for len(k.samples) > 0 && now.Sub(k.samples[0].at) > 2*w.cfg.Window {
			k.samples = k.samples[1:]
		}
		if r := k.rateSince(now, 5*time.Second); r > k.peak {
			k.peak = r
		}
	}
	for h, hs := range w.hosts {
		active := false
		for _, k := range w.keys {
			if k.host == h {
				active = true
				break
			}
		}
		if !active && len(hs.faults) == 0 && len(hs.rescues) == 0 {
			delete(w.hosts, h)
		}
		hs.faults = pruneFaults(hs.faults, now.Add(-w.cfg.HostWindow))
		hs.rescues = pruneTimes(hs.rescues, now.Add(-w.cfg.HostWindow))
	}

	learned := w.learnRel(now)

	bans = map[string]time.Time{}
	ids := make([]string, 0, len(w.keys))
	for id := range w.keys {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		k := w.keys[id]
		if len(k.active) == 0 || now.Sub(k.first) < w.cfg.MinAge || now.Sub(k.acted) < time.Minute {
			continue
		}
		r := k.rateSince(now, w.cfg.Window)
		if r < 0 {
			continue
		}
		// 按「每条连接」比：IDM 开的连接数不同，节点合计分到多少不说明快慢（第 16 版）
		rc := r / float64(len(k.active))
		sib, others := 0.0, 0
		for _, o := range w.keys {
			if o.host != k.host || o.node == k.node || len(o.active) == 0 {
				continue
			}
			others++
			if or := o.rateSince(now, w.cfg.Window); or > 0 {
				if oc := or / float64(len(o.active)); oc > sib {
					sib = oc
				}
			}
		}
		hs := w.hosts[k.host]
		kind := ""
		switch {
		case sib >= w.cfg.SiblingRate && rc < sib/10 && rc < w.cfg.NodeSlow:
			kind = "node"
		case k.peak >= w.cfg.FastRate && rc < w.cfg.SlowRate && others == 0:
			kind = "alone"
		case k.peak >= w.cfg.FastRate && rc < w.cfg.SlowRate && sib < w.cfg.SlowRate:
			if now.Sub(hs.together) > w.cfg.HostWindow {
				hs.together = now
				w.addEvent(DLEvent{At: now, Kind: "together", Peak: k.peak, Now: rc})
			}
			continue
		default:
			continue
		}
		// 收到过数据、最近 15 秒一个字节都没有：可能卡住，也可能是 IDM 下完自己那一段后空着，
		// 或者 IDM 正弹着「开始下载」的对话框在等你点。分不清，就什么都不做（第 14 版）。
		if r < zeroRate && k.cum > 0 {
			k.acted = now
			continue
		}
		k.acted = now
		ev := DLEvent{At: now, Kind: kind, Node: k.node, Peak: k.peak, Now: rc, Sib: sib}
		otherNodeFault := false
		for _, f := range hs.faults {
			if f.node != k.node {
				otherNodeFault = true
			}
		}
		hs.faults = append(hs.faults, dlFault{now, k.node})
		b := w.Bans[k.node]
		switch {
		case otherNodeFault && kind == "alone":
			ev.Kind = "server" // 两个节点都「单独掉速」：多半是网站自己限速
		case b != nil && now.Before(b.Until):
			ev.Again = true // 已经在暂停期（同一次掉速的余波）：不加重
		case w.pausedCount(now) >= w.cfg.MaxPaused:
			ev.Kind, ev.Again = "many", true // 已经停了好几个：再有节点「慢」，多半是网站或网络的问题（不列出来，只计数）
			w.Many++
		default:
			if b == nil {
				b = &dlBan{}
				w.Bans[k.node] = b
			}
			if now.Sub(b.Last) > 72*time.Hour {
				b.Strikes = 0
			}
			b.Strikes++
			b.Last = now
			d := w.cfg.BanBase << uint(b.Strikes-1)
			if d > w.cfg.BanMax || d <= 0 {
				d = w.cfg.BanMax
			}
			b.Until = now.Add(d)
			bans[k.node] = b.Until
			ev.Hours = d.Hours()
		}
		if w.cfg.Reconnect && hs.maxConns >= 2 && len(hs.rescues) < w.cfg.MaxRescue {
			hs.rescues = append(hs.rescues, now)
			ev.Killed = len(k.active)
			w.pending = append(w.pending, dlPending{ids: append([]string(nil), k.active...), node: k.node, at: now, wait: ev.Hours > 0})
		}
		w.addEvent(ev)
		w.logf("下载监护：%s", ev.text())
	}
	// 关连接：节点已经从下载池换掉了（或者等了 20 秒还没换掉）才关
	keep := w.pending[:0]
	for _, p := range w.pending {
		if !p.wait || (bans[p.node].IsZero() && (topHas == nil || !topHas(p.node) || now.Sub(p.at) > 20*time.Second)) {
			kill = append(kill, p.ids...)
		} else {
			keep = append(keep, p)
		}
	}
	w.pending = keep
	if len(bans) > 0 || len(kill) > 0 || learned {
		w.save()
	}
	return bans, kill
}

// learnRel：每 30 秒一次，同一个下载同时走了几个节点时，记下各节点每条连接的速度相对最快那个是多少（第 17 版）。
// 测速只量 2～3 秒的爆发速度；这里量的是真实下载里持续的速度，测速助手按它给下载池排序。
func (w *DLWatch) learnRel(now time.Time) (learned bool) {
	if now.Sub(w.relAt) < w.cfg.Window {
		return false
	}
	w.relAt = now
	type rk struct {
		node string
		rc   float64
	}
	byHost := map[string][]rk{}
	for _, k := range w.keys {
		if len(k.active) == 0 || now.Sub(k.first) < w.cfg.Window {
			continue
		}
		r := k.rateSince(now, w.cfg.Window)
		if r < 0 {
			continue
		}
		byHost[k.host] = append(byHost[k.host], rk{k.node, r / float64(len(k.active))})
	}
	hosts := make([]string, 0, len(byHost))
	for h := range byHost {
		hosts = append(hosts, h)
	}
	sort.Strings(hosts)
	for _, h := range hosts {
		ks := byHost[h]
		if len(ks) < 2 {
			continue
		}
		best := 0.0
		for _, x := range ks {
			if x.rc > best {
				best = x.rc
			}
		}
		if best < 128<<10 { // 整个下载每条都很慢：是网站或网络的限制，比不出节点的好坏
			continue
		}
		for _, x := range ks {
			v := x.rc / best
			r := w.Rel[x.node]
			if r == nil || now.Sub(r.At) > relFresh {
				r = &dlRel{V: v}
				w.Rel[x.node] = r
			} else {
				r.V = 0.7*r.V + 0.3*v
			}
			r.N++
			r.At = now
			learned = true
		}
	}
	return learned
}

// RelOf：节点在真实下载里每条连接相对最快节点的速度（0～1）和量过几次；12 小时内没量过返回 0, 0。
func (w *DLWatch) RelOf(n string) (float64, int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	r := w.Rel[n]
	if r == nil || w.now().Sub(r.At) > relFresh {
		return 0, 0
	}
	return r.V, r.N
}

// Busy：IDM 此刻是不是在大量下载（最近几秒合计 ≥ 256 KB/s）。网页体检用它比较「IDM 下载时」和「没下载时」网页有多快（第 18 版）。
func (w *DLWatch) Busy() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.now().Sub(w.nowAt) < 10*time.Second && w.nowRate >= 256<<10
}

func (w *DLWatch) pausedCount(now time.Time) int {
	n := 0
	for _, b := range w.Bans {
		if now.Before(b.Until) {
			n++
		}
	}
	return n
}

func pruneFaults(fs []dlFault, after time.Time) []dlFault {
	out := fs[:0]
	for _, f := range fs {
		if f.at.After(after) {
			out = append(out, f)
		}
	}
	return out
}

func pruneTimes(ts []time.Time, after time.Time) []time.Time {
	out := ts[:0]
	for _, t := range ts {
		if t.After(after) {
			out = append(out, t)
		}
	}
	return out
}

func (w *DLWatch) addEvent(ev DLEvent) {
	w.Events = append(w.Events, ev)
	cut := w.now().Add(-72 * time.Hour)
	for len(w.Events) > 0 && (w.Events[0].At.Before(cut) || len(w.Events) > 200) {
		w.Events = w.Events[1:]
	}
}

func rateLabel(r float64) string {
	if r >= 1<<20 {
		return fmt.Sprintf("%.1f MB/s", r/(1<<20))
	}
	return fmt.Sprintf("%.0f KB/s", r/(1<<10))
}

func (ev DLEvent) text() string {
	t := ev.At.Format("01-02 15:04")
	switch ev.Kind {
	case "many":
		return fmt.Sprintf("%s %s 也变慢了（%s），已经有 3 个节点在暂停，没再暂停（它在下载池里自动排到后面）", t, ev.Node, rateLabel(ev.Now))
	case "together":
		return fmt.Sprintf("%s 同一个下载的所有节点一起变慢（%s → %s）：是网站或你自己网络的限制，换节点没用，没动", t, rateLabel(ev.Peak), rateLabel(ev.Now))
	}
	s := fmt.Sprintf("%s %s：", t, ev.Node)
	if ev.Kind == "stall" {
		s += "30 分钟里第 3 次连接卡住、收不到数据"
	} else if ev.Kind == "node" && ev.Now < zeroRate {
		s += fmt.Sprintf("一直收不到数据，同一个下载走别的节点的每条连接还有 %s", rateLabel(ev.Sib))
	} else if ev.Kind == "node" {
		s += fmt.Sprintf("每条连接只有 %s，同一个下载走别的节点的每条还有 %s", rateLabel(ev.Now), rateLabel(ev.Sib))
	} else {
		s += fmt.Sprintf("从 %s 掉到每条连接 %s", rateLabel(ev.Peak), rateLabel(ev.Now))
	}
	if ev.Kind == "server" {
		s += "；同一个网站换过的节点也掉速，多半是网站自己限速，不怪节点"
	} else if ev.Hours > 0 {
		s += fmt.Sprintf(" → %.0f 小时内不进下载池", ev.Hours)
	} else if ev.Again {
		s += "（已经在暂停期，不加长）"
	}
	if ev.Killed > 0 {
		s += fmt.Sprintf("，关掉 %d 条慢连接让 IDM 重连（接着下，不从头来）", ev.Killed)
	}
	return s
}

// Report：status.txt 里的「下载监护」一段。
func (w *DLWatch) Report() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	now := w.now()
	var b strings.Builder
	b.WriteString("下载监护（IDM 实际下载，最近一天）：\r\n")
	type nu struct {
		n string
		u *dlNodeUse
	}
	var us []nu
	var total int64
	for n, u := range w.Use {
		if u.Bytes > 1<<20 {
			us = append(us, nu{n, u})
			total += u.Bytes
		}
	}
	if len(us) == 0 {
		b.WriteString("  还没看到 IDM 下载。\r\n")
	} else {
		sort.Slice(us, func(i, j int) bool { return us[i].u.Bytes > us[j].u.Bytes })
		fmt.Fprintf(&b, "  共下载 %.0f MB", float64(total)/(1<<20))
		if w.ViaSmart > 1<<20 {
			fmt.Fprintf(&b, "（其中 %.0f MB 没走下载池：下载池暂时不可用，退回了 Smart）", float64(w.ViaSmart)/(1<<20))
		}
		b.WriteString("；各节点（平均速度 = 下载量 ÷ 它在下载的时间）：\r\n")
		for i, x := range us {
			if i >= 6 {
				break
			}
			avg := 0.0
			if x.u.Secs > 0 {
				avg = float64(x.u.Bytes) / x.u.Secs
			}
			rel := ""
			if r := w.Rel[x.n]; r != nil && r.N >= 2 && now.Sub(r.At) <= relFresh {
				rel = fmt.Sprintf("   每条连接相当于最快节点的 %.0f%%", 100*r.V)
			}
			fmt.Fprintf(&b, "    %-30s %6.0f MB   平均 %s%s\r\n", x.n, float64(x.u.Bytes)/(1<<20), rateLabel(avg), rel)
		}
	}
	n := 0
	for _, ev := range w.Events {
		if now.Sub(ev.At) <= 24*time.Hour && !ev.Again {
			n++
		}
	}
	if w.BusySecs > 10 {
		avg := float64(w.BusyBytes) / w.BusySecs
		fmt.Fprintf(&b, "  IDM 合计：下载时平均 %s，最快 %s；同时最多 %d 条连接。\r\n", rateLabel(avg), rateLabel(w.PeakTotal), w.MaxConns)
		if w.MaxConns > 0 && w.MaxConns <= 8 {
			b.WriteString("  （IDM 同时只开了 8 条以内的连接。这些节点大多单条连接的速度有上限，把 IDM 的「默认最大连接数」调到 16 通常更快。）\r\n")
		}
	}
	if w.Many > 0 {
		fmt.Fprintf(&b, "  另有 %d 次是已经停了 3 个节点后又发现节点明显慢：没再暂停，这些节点在下载池里自动排到后面。\r\n", w.Many)
	}
	if w.Idle > 0 {
		fmt.Fprintf(&b, "  帮 IDM 重连「15 秒没收到数据」的连接 %d 次（可能卡住，也可能是下完一段后空着；不算节点的错）。\r\n", w.Idle)
	}
	if n == 0 {
		b.WriteString("  没发现下载中途掉速。\r\n")
	} else {
		fmt.Fprintf(&b, "  发现掉速 %d 次（最近的在前）：\r\n", n)
		shown := 0
		for i := len(w.Events) - 1; i >= 0 && shown < 8; i-- {
			if now.Sub(w.Events[i].At) <= 24*time.Hour && !w.Events[i].Again {
				b.WriteString("    - " + w.Events[i].text() + "\r\n")
				shown++
			}
		}
	}
	return b.String()
}
