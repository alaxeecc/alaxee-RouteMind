package main

// IDM 连接观察与保护（v23 开发版）：只读取内核连接快照，不额外测速，也看不到文件名、路径或分片身份。
//
// 连接按可见主机名和代理链首项汇总。即使主机名相同，也不能确认多个连接属于同一个文件或下载；
// 因此速率差异和“先快后慢”只能触发启发式检查，不能证明是节点故障，也不能把共同变慢归因给网站或本地网络。
// 比较单连接速度时，要求整个窗口内活动连接数稳定；连接数变化时结果按未知处理。
//
// 部分独立的掉速启发式会暂时把节点排除在后续下载选择之外；同一可见主机上的路径速率差异只记观察，不单独暂停节点。
// IDM 相对速率仅用于状态诊断报告，不输入自动选路；关闭 IDM 连接让其重连的选项默认关闭，手动启用时续传仍取决于下载源和 IDM。
// 所有阈值均是保护策略的启发式条件，不是客观确认根因或提速效果的结论。

import (
	"encoding/binary"
	"encoding/json"
	"fmt"
	"hash/fnv"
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
	SiblingRate float64       // 同一可见主机的其他路径每连接速度达到此值才记录速率差异（不能确认同一文件）
	NodeSlow    float64       // ……而该路径低于此值（字节/秒）才触发记录或独立掉速启发式，不代表已证实节点故障
	BanBase     time.Duration
	BanMax      time.Duration
	HostWindow  time.Duration // 同一个网站的统计窗口
	MaxRescue   int           // 同一个网站在窗口内最多帮它重连几次
	MaxPaused   int           // 同时最多暂停几个节点，限制证据有歧义时的保护影响范围
	Reconnect   bool          // 关掉慢连接让 IDM 重连。第 14 版起默认关：有的下载链接只能用一次，连接被关后 IDM 重连会失败
}

func DefaultDLWatchConfig() DLWatchConfig {
	// 观察 30 秒的每连接速率；同一可见主机出现明显速率差异时只记诊断事件，不据此暂停节点或关闭连接。
	// 只有没有其他活动节点路径的独立先快后慢启发式仍可暂时排除节点；窗口内连接数变化或证据不足时跳过。
	return DLWatchConfig{Window: 30 * time.Second, MinAge: 40 * time.Second, FastRate: 1 << 20, SlowRate: 48 << 10,
		SiblingRate: 512 << 10, NodeSlow: 48 << 10, BanBase: 6 * time.Hour, BanMax: 48 * time.Hour, HostWindow: 10 * time.Minute, MaxRescue: 3, MaxPaused: 3}
}

type dlSample struct {
	at        time.Time
	cum       int64
	active    int    // 该窗口采样到的活动连接数；变化时不估算单连接速度
	activeSet uint64 // 活动连接 ID 集合的短哈希；不保存原 ID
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
	compared time.Time // 上次记录同主机路径速率差异的时间；该差异本身不暂停节点
}

type dlFault struct {
	at   time.Time
	node string
}

// DLEvent：写进 status.txt 的一条记录（不写网站名，只写节点）。
type DLEvent struct {
	At     time.Time `json:"at"`
	Kind   string    `json:"kind"` // compare / node / alone / server / together
	Node   string    `json:"node,omitempty"`
	Peak   float64   `json:"peak,omitempty"`
	Now    float64   `json:"now,omitempty"`
	Sib    float64   `json:"sib,omitempty"`
	Killed int       `json:"killed,omitempty"`
	Hours  float64   `json:"hours,omitempty"`
	Again  bool      `json:"again,omitempty"` // 节点已经在暂停期
}

func dlTimeInWindow(now, at time.Time, maxAge time.Duration) bool {
	age := now.Sub(at)
	return !at.IsZero() && age >= 0 && age <= maxAge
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

// dlRel：这个节点每条连接的速度 ÷ 同一主机其他路径中最快的每连接速度（1 = 最快；滑动平均）。
// 比率只在连接数稳定的窗口计算；仍无法确认同一文件、分片或需求，不能证明节点性能。
type dlRel struct {
	V           float64   `json:"v"`
	N           int       `json:"n"`
	At          time.Time `json:"at"`
	StableCount bool      `json:"stable_count,omitempty"` // 仅新算法产出的窗口连接数保持稳定
}

const relFresh = 12 * time.Hour // 超过这么久没量过，就当不知道（晚上和白天差别大）

// 时钟回拨、损坏或不合理的记录不能作为排序证据；不改变历史文件。
func validDLRel(r *dlRel, now time.Time) bool {
	return r != nil && r.StableCount && r.N > 0 && !r.At.IsZero() && !r.At.After(now) && now.Sub(r.At) <= relFresh && r.V >= 0 && r.V <= 1
}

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

	mu          sync.Mutex
	observation downloadObservation // 只供报告，不参与选路
	prev        map[string]int64    // 连接 id → 上次看到的字节数
	rebaseline  bool                // 启动或监测中断后首份快照只建立累计值基线
	keys        map[string]*dlKey
	hosts       map[string]*dlHost
	pending     []dlPending
	lastAt      time.Time
	stalls      map[string][]time.Time // 节点 → 最近「收到过数据后 15 秒没动静」的时间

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
	Rel       map[string]*dlRel     `json:"rel"`        // 第 17 版：同主机相对速率，只作诊断报告（不能确认同一下载）
	relAt     time.Time
	allCum    int64   // IDM 累计字节（不存盘，只用来算合计速度）
	nowRate   float64 // IDM 最近几秒的合计速度
	nowAt     time.Time
	lastCum   int64
	recent    []dlSample
}

func NewDLWatch(cfg DLWatchConfig, dir string, logf func(string, ...any)) *DLWatch {
	w := &DLWatch{cfg: cfg, dir: dir, now: time.Now, logf: logf, rebaseline: true, prev: map[string]int64{}, keys: map[string]*dlKey{}, hosts: map[string]*dlHost{}, stalls: map[string][]time.Time{}}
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
	// JSON maps may contain explicit null values; remove them before methods that
	// inspect these persisted records, while preserving all valid history.
	for name, ban := range w.Bans {
		if name == "" || ban == nil {
			delete(w.Bans, name)
		}
	}
	for name, use := range w.Use {
		if name == "" || use == nil {
			delete(w.Use, name)
		}
	}
	w.pruneEvents(w.now()) // 丢弃损坏、过期或未来时间的持久化事件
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
		if b != nil && w.now().Before(b.Until) {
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

func normalizeDLHost(host string) string {
	host = strings.TrimSpace(strings.ToLower(host))
	host = strings.TrimSuffix(host, ".") // DNS FQDN 和无尾点写法是同一可见主机
	return host
}

func connHost(c ConnInfo) string {
	if host := normalizeDLHost(c.Metadata.Host); host != "" {
		return host
	}
	if host := normalizeDLHost(c.Metadata.SniffHost); host != "" {
		return host
	}
	return "?"
}

// activeIDSetHash：对排序后的连接 ID 集合做短哈希，只保留有限长度的基线，不保存原始 ID。
func activeIDSetHash(ids []string) uint64 {
	ordered := append([]string(nil), ids...)
	sort.Strings(ordered)
	h := fnv.New64a()
	var size [8]byte
	for _, id := range ordered {
		binary.LittleEndian.PutUint64(size[:], uint64(len(id)))
		_, _ = h.Write(size[:])
		_, _ = h.Write([]byte(id))
	}
	return h.Sum64()
}

// sampleBaseIndex：返回 d 前最近的一份样本；不够长的观察窗口返回 -1。
func (k *dlKey) sampleBaseIndex(now time.Time, d time.Duration) int {
	for i := len(k.samples) - 1; i >= 0; i-- {
		if !k.samples[i].at.After(now.Add(-d)) {
			return i
		}
	}
	return -1
}

// rateSince：从 d 之前到现在的平均总速度；数据不够这么久返回 -1。
func (k *dlKey) rateSince(now time.Time, d time.Duration) float64 {
	i := k.sampleBaseIndex(now, d)
	if i < 0 {
		return -1
	}
	base := &k.samples[i]
	sec := now.Sub(base.at).Seconds()
	if sec <= 0 || k.cum < base.cum {
		return -1
	}
	return float64(k.cum-base.cum) / sec
}

// ratePerConnSince 只有整个计速窗口里的活动连接数与连接 ID 集合都保持不变时才给出单连接均速。
// 当前连接数或连接集合变化时，窗口总量不能可靠归属到当前连接，按未知处理，不用于比较/选路。
func (k *dlKey) ratePerConnSince(now time.Time, d time.Duration) float64 {
	i := k.sampleBaseIndex(now, d)
	if i < 0 || i >= len(k.samples)-1 {
		return -1
	}
	active := k.samples[i].active
	activeSet := k.samples[i].activeSet
	if active <= 0 || len(k.active) != active || activeIDSetHash(k.active) != activeSet {
		return -1
	}
	for j := i + 1; j < len(k.samples); j++ {
		if k.samples[j].active != active || k.samples[j].activeSet != activeSet {
			return -1
		}
	}
	r := k.rateSince(now, d)
	if r < 0 {
		return -1
	}
	return r / float64(active)
}

// observationGap 丢弃不能跨观测盲区比较的短期证据，不撤销历史暂停和记录。
func (w *DLWatch) resetObservationLocked() {
	if len(w.observation.prev) > 0 {
		w.observation.skippedWindows++
	}
	w.observation.prev = nil
	w.observation.at = time.Time{}
	w.prev = map[string]int64{}
	w.keys = map[string]*dlKey{}
	w.rebaseline = true
	w.pending = nil // 不对盲区之前排队的旧连接执行迟到的关闭
	for _, host := range w.hosts {
		host.faults = nil
		host.maxConns = 0
		// 保留重连次数限额，不因监测中断重置安全上限。
	}
	w.lastAt = time.Time{}
	w.lastCum = w.allCum
	w.recent = nil
	w.nowRate, w.nowAt = 0, time.Time{}
}

func (w *DLWatch) observationGap() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.resetObservationLocked()
}

// Observe：处理一次连接快照。bans = 要暂停的节点；kill = 现在可以关掉的连接。
// topHas(node)：下载池里现在还有没有这个节点（换掉之后才关连接，否则 IDM 重连可能又分到它）。
func (w *DLWatch) Observe(conns []ConnInfo, topHas func(string) bool) (bans map[string]time.Time, kill []string) {
	now := w.now()
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.lastAt.IsZero() && !now.After(w.lastAt) {
		// 非递增时钟会让样本顺序失效；像监测中断一样丢弃短期证据并重建基线。
		w.resetObservationLocked()
	}
	dt := 0.0
	if !w.lastAt.IsZero() {
		dt = now.Sub(w.lastAt).Seconds()
	}
	w.lastAt = now
	w.observation.observe(now, conns)
	if w.UseDay.IsZero() || w.UseDay.After(now) || now.Sub(w.UseDay) > 24*time.Hour {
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
		if w.rebaseline {
			d = 0 // 中断期间的累计流量不可归入当前窗口
		} else if p, ok := w.prev[c.ID]; ok {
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
	w.rebaseline = false
	// IDM 合计速度、同时几条连接
	if nconn > w.MaxConns {
		w.MaxConns = nconn
	}
	if nconn > 0 && dt > 0 && dt < 10 {
		w.BusySecs += dt
		w.BusyBytes += w.allCum - w.lastCum
	}
	w.lastCum = w.allCum
	w.recent = append(w.recent, dlSample{at: now, cum: w.allCum})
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
		set := activeIDSetHash(k.active)
		if n := len(k.samples); n > 0 {
			prev := k.samples[n-1]
			// Stable counts alone do not identify a download. A replacement
			// file must earn its own fast peak before we can call it a drop.
			if prev.active != len(k.active) || prev.activeSet != set || now.Sub(prev.at) > 10*time.Second {
				k.first, k.peak, k.samples = now, 0, nil
			}
		}
		k.samples = append(k.samples, dlSample{at: now, cum: k.cum, active: len(k.active), activeSet: set})
		for len(k.samples) > 0 && now.Sub(k.samples[0].at) > 2*w.cfg.Window {
			k.samples = k.samples[1:]
		}
		if r := k.rateSince(now, 5*time.Second); r > k.peak {
			k.peak = r
		}
	}
	for h, hs := range w.hosts {
		hs.faults = pruneFaults(hs.faults, now.Add(-w.cfg.HostWindow), now)
		hs.rescues = pruneTimes(hs.rescues, now.Add(-w.cfg.HostWindow), now)
		if hs.together.After(now) {
			hs.together = time.Time{} // future-dated cooldown is not evidence of a recent event
		}
		if hs.compared.After(now) {
			hs.compared = time.Time{} // rollback must not silence future observations
		}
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
	}

	learned := w.learnRel(now)

	bans = map[string]time.Time{}
	recorded := false
	ids := make([]string, 0, len(w.keys))
	for id := range w.keys {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		k := w.keys[id]
		// 未知目标会统一显示为 "?"，不同服务器会被混为一组，不能据此暂停节点。
		if k.host == "?" || len(k.active) == 0 || now.Sub(k.first) < w.cfg.MinAge || now.Sub(k.acted) < time.Minute {
			continue
		}
		r := k.rateSince(now, w.cfg.Window)
		if r < 0 {
			continue
		}
		// 按「每条连接」比；窗口内活动连接数变化时，单连接速度未知，不用于节点判断。
		rc := k.ratePerConnSince(now, w.cfg.Window)
		if rc < 0 {
			continue
		}
		sib, others := 0.0, 0
		for _, o := range w.keys {
			if o.host != k.host || o.node == k.node || len(o.active) == 0 {
				continue
			}
			others++
			if oc := o.ratePerConnSince(now, w.cfg.Window); oc > sib {
				sib = oc
			}
		}
		hs := w.hosts[k.host]
		kind := ""
		switch {
		case sib >= w.cfg.SiblingRate && rc < sib/10 && rc < w.cfg.NodeSlow:
			// 同一可见主机上的并发连接可能属于不同文件/需求。记录差异供诊断，但不据此给节点加长时间暂停。
			if r < zeroRate && k.cum > 0 {
				k.acted = now
				continue
			}
			k.acted = now
			if hs.compared.IsZero() || now.Sub(hs.compared) >= w.cfg.HostWindow {
				hs.compared = now
				ev := DLEvent{At: now, Kind: "compare", Node: k.node, Peak: k.peak, Now: rc, Sib: sib}
				w.addEvent(ev)
				w.logf("下载监护：%s", ev.text())
				recorded = true
			}
			continue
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
			ev.Kind = "server" // 同一可见主机曾有其他路径触发过规则：不追加暂停，但根因未知
		case b != nil && now.Before(b.Until):
			ev.Again = true // 已经在暂停期（同一次掉速的余波）：不加重
		case w.pausedCount(now) >= w.cfg.MaxPaused:
			ev.Kind, ev.Again = "many", true // 已到同时暂停上限：不再追加暂停，只记录该规则再次命中
			w.Many++
		default:
			if b == nil {
				b = &dlBan{}
				w.Bans[k.node] = b
			}
			if b.Last.After(now) || now.Sub(b.Last) > 72*time.Hour {
				b.Strikes = 0 // 未来的上次处罚时间无效，不能延长旧的升级次数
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
	if len(bans) > 0 || len(kill) > 0 || learned || recorded {
		w.save()
	}
	return bans, kill
}

// learnRel：按同一可见主机聚合估算各路径每条连接的相对速率；窗口内连接集合变化时跳过。
// 即使连接集合稳定，也无法确认它们属于同一文件或需求；这些历史比值只用于状态诊断报告，不参与自动选路。
func (w *DLWatch) learnRel(now time.Time) (learned bool) {
	if !w.relAt.After(now) && now.Sub(w.relAt) < w.cfg.Window {
		return false
	}
	w.relAt = now
	type rk struct {
		node string
		rc   float64
	}
	byHost := map[string][]rk{}
	for _, k := range w.keys {
		// 所有未知目标共享 "?"，不代表同一主机，不能学习相对速率。
		if k.host == "?" || len(k.active) == 0 || now.Sub(k.first) < w.cfg.Window {
			continue
		}
		rc := k.ratePerConnSince(now, w.cfg.Window)
		if rc < 0 {
			continue
		}
		byHost[k.host] = append(byHost[k.host], rk{k.node, rc})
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
		if best < 128<<10 { // 所有路径的当前观察值都低于门槛：不生成相对值，原因未知
			continue
		}
		for _, x := range ks {
			v := x.rc / best
			r := w.Rel[x.node]
			if !validDLRel(r, now) {
				r = &dlRel{V: v, StableCount: true}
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

// RelOf：读取节点近期的诊断相对速率（0～1）及观察次数；不用于选路，12 小时内没量过返回 0, 0。
func (w *DLWatch) RelOf(n string) (float64, int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	r := w.Rel[n]
	if !validDLRel(r, w.now()) {
		return 0, 0
	}
	return r.V, r.N
}

// Busy：最近采样是否高于阈值及采样是否可用；未知不等于 IDM 未下载。
func (w *DLWatch) Busy() (busy, known bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	age := w.now().Sub(w.nowAt)
	if w.nowAt.IsZero() || age < 0 || age >= 10*time.Second {
		return false, false
	}
	return w.nowRate >= 256<<10, true
}

func (w *DLWatch) pausedCount(now time.Time) int {
	n := 0
	for _, b := range w.Bans {
		if b != nil && now.Before(b.Until) {
			n++
		}
	}
	return n
}

func pruneFaults(fs []dlFault, after, now time.Time) []dlFault {
	out := fs[:0]
	for _, f := range fs {
		if f.at.After(after) && !f.at.After(now) {
			out = append(out, f)
		}
	}
	return out
}

func pruneTimes(ts []time.Time, after, now time.Time) []time.Time {
	out := ts[:0]
	for _, t := range ts {
		if t.After(after) && !t.After(now) {
			out = append(out, t)
		}
	}
	return out
}

func (w *DLWatch) pruneEvents(now time.Time) {
	kept := w.Events[:0]
	for _, ev := range w.Events {
		if dlTimeInWindow(now, ev.At, 72*time.Hour) {
			kept = append(kept, ev)
		}
	}
	if len(kept) > 200 {
		kept = kept[len(kept)-200:]
	}
	w.Events = kept
}

func (w *DLWatch) addEvent(ev DLEvent) {
	now := w.now()
	if !dlTimeInWindow(now, ev.At, 72*time.Hour) {
		return
	}
	w.Events = append(w.Events, ev)
	w.pruneEvents(now)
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
	case "compare":
		return fmt.Sprintf("%s %s：同一可见主机的路径速率差异明显（当前每连接约 %s，对照路径约 %s）；无法确认同一文件或节点根因，仅记录观察、不暂停节点", t, ev.Node, rateLabel(ev.Now), rateLabel(ev.Sib))
	case "many":
		return fmt.Sprintf("%s %s 的采样触发减速保护条件（每连接 %s）；已到同时暂停上限，本次未新增暂停，根因未知", t, ev.Node, rateLabel(ev.Now))
	case "together":
		return fmt.Sprintf("%s 同一可见主机上的多条路径当前观察值较低（其中一条每连接约 %s）；共同瓶颈只是可能，根因未确认，此条件未新增暂停", t, rateLabel(ev.Now))
	}
	s := fmt.Sprintf("%s %s：", t, ev.Node)
	if ev.Kind == "stall" {
		s += "30 分钟内第 3 次观察到连接结束前没有足够的下载增量；是否故障未知"
	} else if ev.Kind == "node" && ev.Now < zeroRate {
		s += fmt.Sprintf("当前每连接低于 1 KB/s；同一可见主机的另一条路径约 %s（未确认同一文件）", rateLabel(ev.Sib))
	} else if ev.Kind == "node" {
		s += fmt.Sprintf("当前窗口每连接约 %s；同一可见主机另一条路径约 %s（未确认同一文件）", rateLabel(ev.Now), rateLabel(ev.Sib))
	} else {
		s += fmt.Sprintf("此前同主机同路径窗口峰值 %s；当前窗口每连接约 %s（不一定是同一连接或文件）", rateLabel(ev.Peak), rateLabel(ev.Now))
	}
	if ev.Kind == "server" {
		s += "；同一可见主机的其他路径也触发过规则，原因未知，本次未新增暂停"
	} else if ev.Hours > 0 {
		s += fmt.Sprintf(" → 暂停该节点后续下载选择 %.0f 小时（启发式结果，根因未证实）", ev.Hours)
	} else if ev.Again {
		s += "（已经在暂停期，本次不加长）"
	}
	if ev.Killed > 0 {
		s += fmt.Sprintf("，关闭 %d 条连接尝试 IDM 重连（能否续传未知）", ev.Killed)
	}
	return s
}

// Report：status.txt 里的「下载监护」一段。
func (w *DLWatch) Report() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	now := w.now()
	var b strings.Builder
	b.WriteString("下载监护（IDM；累计量为近一天的采样估计）：\r\n")
	type nu struct {
		n string
		u *dlNodeUse
	}
	var us []nu
	var total int64
	for n, u := range w.Use {
		if u != nil && u.Bytes > 1<<20 {
			us = append(us, nu{n, u})
			total += u.Bytes
		}
	}
	if len(us) == 0 {
		b.WriteString("  尚无超过报告门槛的下载记录；短连接可能漏计。\r\n")
	} else {
		sort.Slice(us, func(i, j int) bool { return us[i].u.Bytes > us[j].u.Bytes })
		fmt.Fprintf(&b, "  采样估计共 %.0f MB", float64(total)/(1<<20))
		if w.ViaSmart > 1<<20 {
			fmt.Fprintf(&b, "（其中估计 %.0f MB 的连接链未显示下载池；原因未知）", float64(w.ViaSmart)/(1<<20))
		}
		b.WriteString("；各节点估计下载量（可能遗漏或重复计入部分流量）：\r\n")
		for i, x := range us {
			if i >= 6 {
				break
			}
			rel := ""
			if r := w.Rel[x.n]; validDLRel(r, now) && r.N >= 2 {
				rel = fmt.Sprintf("   同主机相对传输观察 %.0f%%（仅诊断，不用于选路；未确认同一文件或节点性能）", 100*r.V)
			}
			fmt.Fprintf(&b, "    %-30s %6.0f MB%s\r\n", x.n, float64(x.u.Bytes)/(1<<20), rel)
		}
	}
	n := 0
	for _, ev := range w.Events {
		if dlTimeInWindow(now, ev.At, 24*time.Hour) && !ev.Again {
			n++
		}
	}
	o := w.observation
	fmt.Fprintf(&b, "  本次启动后的采样：可比较窗口 %d 个，不完整窗口 %d 个。", o.eligibleWindows, o.skippedWindows)
	if o.activeSeconds > 0 {
		fmt.Fprintf(&b, "有数据增长的可比较窗口合计平均 %s（%.0f 秒）。", rateLabel(float64(o.bytes)/o.activeSeconds), o.activeSeconds)
	} else {
		b.WriteString("没有足够的有效增量，速度未知。")
	}
	b.WriteString("此值只覆盖采样到且连接集合稳定的窗口，不是整个下载的平均速度；短连接可能漏计。\r\n")
	if w.MaxConns > 0 {
		fmt.Fprintf(&b, "  采样时最多看到 %d 条连接。\r\n", w.MaxConns)
	}
	if w.Many > 0 {
		fmt.Fprintf(&b, "  达到同时暂停上限后又有 %d 次触发规则：本地未新增暂停，根因未知。\r\n", w.Many)
	}
	if w.Idle > 0 {
		fmt.Fprintf(&b, "  帮 IDM 重连「15 秒没收到数据」的连接 %d 次（可能卡住，也可能是下完一段后空着；不算节点的错）。\r\n", w.Idle)
	}
	if n == 0 {
		b.WriteString("  没有触发当前的下载监护记录条件；不代表下载全过程都正常。\r\n")
	} else {
		fmt.Fprintf(&b, "  下载监护规则触发/记录 %d 次（不证明根因；最近的在前）：\r\n", n)
		shown := 0
		for i := len(w.Events) - 1; i >= 0 && shown < 8; i-- {
			if dlTimeInWindow(now, w.Events[i].At, 24*time.Hour) && !w.Events[i].Again {
				b.WriteString("    - " + w.Events[i].text() + "\r\n")
				shown++
			}
		}
	}
	return b.String()
}
