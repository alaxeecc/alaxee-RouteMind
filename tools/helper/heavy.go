package main

// 自动给网站分档（第 5 版起；第 6 版加了「均衡」档）。
//
// 每 5 秒看一次内核里的所有连接，按网站（域名归并，见 heavyKey）累计下载量，看 2 分钟内下了多少：
//   - ≥ 20 MB（看视频、下大文件才会到）→ 大流量网站 → 规则集 rm-heavy → 大流量优选
//   - ≥ 3 MB（图片多的网站、大网页）   → 均衡网站   → 规则集 rm-medium → 均衡优选
//   - 更少的（普通网页、接口）不归档，继续交给 Smart。
// 两个档各自按「新连接延迟 + 典型大小 ÷ 下载速度」最短来挑节点（见 tiers.go），所以不是只看速度或只看延迟。
// 不算：测速助手自己的连接、直连（国内网站）、IDM（已经有单独的规则）。
//
// 列表在本机 http://127.0.0.1:47891/heavy.txt 和 /medium.txt 提供给内核；列表变化时调用
// PUT /providers/rules/<名字>，内核马上重读，之后这个网站新开的连接就走新路线。
// 14 天没再出现的网站自动移除。助手没在运行时，内核用上次缓存的列表，各位置默认是 SMART-NEXUS。

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// The embedded override always fetches its three lists from this port.
const overridePort = 47891

const (
	RuleSetHeavy  = "rm-heavy"
	RuleSetMedium = "rm-medium"
	ClassHeavy    = "heavy"
	ClassMedium   = "medium"
)

func ruleSetOf(class string) string {
	if class == ClassMedium {
		return RuleSetMedium
	}
	return RuleSetHeavy
}

type HeavyConfig struct {
	Port   int           // 本机提供列表的端口
	Window time.Duration // 统计窗口
	Bytes  int64         // 窗口内下载超过这么多算大流量
	Medium int64         // 窗口内下载超过这么多算「均衡」档
	Poll   time.Duration // 多久看一次连接
	TTL    time.Duration // 多久没再出现大流量就移除
	Max    int           // 列表最多多少个网站
	Guard  GuardConfig   // 「能连上」检查（guard.go）
}

func DefaultHeavyConfig() HeavyConfig {
	return HeavyConfig{Port: overridePort, Window: 2 * time.Minute, Bytes: 20 << 20, Medium: 3 << 20, Poll: 2 * time.Second, TTL: 14 * 24 * time.Hour, Max: 300, Guard: DefaultGuardConfig()}
}

type heavySite struct {
	Class     string    `json:"class,omitempty"` // 空 = heavy（第 5 版的文件）
	First     time.Time `json:"first"`
	Last      time.Time `json:"last"`
	Hits      int       `json:"hits"`
	LastTrial time.Time `json:"last_trial,omitempty"`
}

type heavySample struct {
	at time.Time
	n  int64
}

type Heavy struct {
	cfg  HeavyConfig
	dir  string
	logf func(string, ...any)
	now  func() time.Time
	ctl  *Ctl

	mu                  sync.Mutex
	rules               *ruleListener // 只有本实例绑定了覆写的固定端口才设置，由 mu 保护
	web                 map[string]webTrend
	webReturns          int
	trial               transferTrial
	shadow              transferShadow // 仅在内存观察，不参与决策
	sites               map[string]*heavySite
	prev                map[string]int64 // 连接 id → 上次看到的下载字节数
	heavyRebaseline     bool             // 启动或观测中断后跳过首个累计计数
	samples             map[string][]heavySample
	dirty               bool            // 需要存盘
	pending             map[string]bool // 规则集 → 列表变了，还没成功通知内核
	warned              map[string]bool // 「覆写里没有这个规则集」只提示一次
	providerDisabled    map[string]bool // 活动覆写标记的数据源冲突；不刷新相应 provider
	providerCheckAt     time.Time
	providerStateKnown  bool
	providerCheckWarned bool

	// guard.go
	gcfg            GuardConfig
	tracks          map[string]*connTrack
	guardRebaseline bool      // 启动或观测中断后，新快照先作为基线，不推断此前发生了什么
	guardBaselineAt time.Time // 首份完整快照时刻；之后才创建的连接才可相信其 start 时间
	gevents         map[string][]gEvent
	nfails          map[string][]gEvent
	banned          map[string]time.Time
	avoid           map[string]*avoidRec
	guardDirty      bool
	toKill          []string
	toBan           []string
	OnConnections   func(time.Time, []ConnInfo)
	OnBadNode       func(node string, until time.Time) // 节点经常卡住时通知测速助手换节点

	// dlwatch.go
	DL      *DLWatch
	OnDLBan func(node string, until time.Time)
	TopHas  func(node string) bool

	// direct.go
	Direct *Direct
}

func (s *heavySite) class() string {
	if s.Class == "" {
		return ClassHeavy
	}
	return s.Class
}

func NewHeavy(cfg HeavyConfig, dir string, ctl *Ctl, logf func(string, ...any)) *Heavy {
	h := &Heavy{cfg: cfg, dir: dir, ctl: ctl, logf: logf, now: time.Now,
		sites: map[string]*heavySite{}, prev: map[string]int64{}, samples: map[string][]heavySample{},
		heavyRebaseline: true, guardRebaseline: true,
		pending: map[string]bool{}, warned: map[string]bool{}, providerDisabled: map[string]bool{},
		gcfg: cfg.Guard, tracks: map[string]*connTrack{}, gevents: map[string][]gEvent{}, nfails: map[string][]gEvent{}, banned: map[string]time.Time{}}
	if h.gcfg.StallAfter == 0 {
		h.gcfg = DefaultGuardConfig()
	}
	h.loadGuard()
	if b, err := os.ReadFile(h.path()); err == nil {
		_ = json.Unmarshal(b, &h.sites)
		if h.sites == nil {
			h.sites = map[string]*heavySite{}
		}
		// 试用冷却独立于分档有效期；磁盘上缺少命中时间的记录不能恢复。
		for k, site := range h.sites {
			if site != nil {
				h.rememberTrial(k, site.LastTrial)
			}
			if site == nil || site.Last.IsZero() {
				delete(h.sites, k)
				h.dirty = true
			}
		}
	}
	return h
}

func (h *Heavy) path() string { return filepath.Join(h.dir, "heavy.json") }

func (h *Heavy) save() {
	h.mu.Lock()
	if h.guardDirty {
		gb := h.saveGuardLocked()
		h.guardDirty = false
		if os.WriteFile(h.guardPath()+".tmp", gb, 0o644) == nil {
			_ = os.Rename(h.guardPath()+".tmp", h.guardPath())
		}
	}
	if !h.dirty {
		h.mu.Unlock()
		return
	}
	b, _ := json.MarshalIndent(h.sites, "", " ")
	h.dirty = false
	h.mu.Unlock()
	tmp := h.path() + ".tmp"
	if os.WriteFile(tmp, b, 0o644) == nil {
		_ = os.Rename(tmp, h.path())
	}
}

func (s *heavySite) expired(now time.Time, ttl time.Duration) bool {
	return !s.Last.IsZero() && now.Sub(s.Last) > ttl
}

// 只有轮询方清理记录、排队刷新。快照缺失不影响按最后命中时间淘汰。
func (h *Heavy) expireSitesLocked(now time.Time) bool {
	changed := false
	for key, s := range h.sites {
		if s.expired(now, h.cfg.TTL) {
			delete(h.sites, key)
			h.markChanged(s.class())
			h.dirty, changed = true, true
			if h.logf != nil {
				h.logf("%s 已经 %d 天没大量下载了，移出列表", key, int(h.cfg.TTL.Hours()/24))
			}
		}
	}
	return changed
}

// List：某一档的规则集内容（一行一个，mihomo domain 格式：「+.example.com」= 它和所有子域名）。
// class 为空时返回全部。
func (h *Heavy) List(class ...string) []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]string, 0, len(h.sites))
	if len(h.sites) == 0 {
		return out
	}
	// 启动后第一次快照前、两次轮询之间都可能回读。只过滤，不能抢先删除，
	// 否则轮询方会漏掉应通知内核的列表变化。
	now := h.now()
	for k, s := range h.sites {
		if s.expired(now, h.cfg.TTL) {
			continue
		}
		if k == h.trial.host && s.class() == ClassHeavy {
			continue // temporary original-path sample, not a permanent demotion
		}
		if len(class) == 0 || s.class() == class[0] {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}

// TransferReport：仅供状态报告读取，影子统计不改变规则或选路。
func (h *Heavy) TransferReport() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return fmt.Sprintf("大流量保护：本次运行 %d 个主机暂退分档。\r\n", h.webReturns) + h.shadow.report(h.now())
}

func processExeName(process string) string {
	process = strings.TrimSpace(strings.ReplaceAll(process, `\`, "/"))
	if i := strings.LastIndexByte(process, '/'); i >= 0 {
		process = process[i+1:]
	}
	return process
}

func processIdentified(process string) bool {
	name := processExeName(process)
	return name != "" && !strings.EqualFold(name, "unknown")
}

func isIDMProcess(process string) bool {
	return strings.EqualFold(processExeName(process), "IDMan.exe")
}

// skipConn：不参与统计的连接。
func skipConn(c ConnInfo) bool {
	inbound := c.Metadata.InboundName
	if inbound == "rm-probe" || strings.HasPrefix(inbound, "rm-race") || strings.HasPrefix(inbound, "rm-magpie-") {
		return true
	}
	if len(c.Chains) == 0 {
		return true // 缺少路线链时无法归类，不能用于网站分档或连接保护
	}
	for _, ch := range c.Chains {
		if ch == GroupProbe || ch == GroupDL || strings.HasPrefix(ch, "RM-AI-") || strings.HasPrefix(ch, "RM-Magpie-") {
			// 即使缺少进程名，也不能由网页保护关闭下载和 AI 会话。
			return true
		}
	}
	if len(c.Chains) > 0 {
		switch strings.ToUpper(c.Chains[0]) {
		case "DIRECT", "REJECT", "REJECT-DROP", "PASS", "COMPATIBLE":
			return true
		}
	}
	return isIDMProcess(c.Metadata.Process)
}

// Observe：处理一次连接快照，返回列表有没有变。
func (h *Heavy) Observe(conns []ConnInfo) bool {
	now := h.now()
	h.mu.Lock()
	defer h.mu.Unlock()
	// 先淘汰，再用本轮流量重新归档，不能让新命中续上已经过期的旧档位。
	expired := h.expireSitesLocked(now)
	h.shadow.observe(now, conns)
	gChanged, bans, kill := h.guardObserve(conns, now)
	if h.slowTransfers(now, conns) {
		gChanged = true
	}
	h.toBan = append(h.toBan, bans...)
	h.toKill = append(h.toKill, kill...)
	next := make(map[string]int64, len(conns))
	for _, c := range conns {
		next[c.ID] = c.Download
		d := c.Download
		if h.heavyRebaseline {
			d = 0 // 中断期间的累计量无法归到当前窗口
		} else if p, ok := h.prev[c.ID]; ok {
			d = c.Download - p
		}
		if d <= 0 || skipConn(c) {
			continue
		}
		host := c.Metadata.Host
		if host == "" {
			host = c.Metadata.SniffHost
		}
		key := heavyKey(host)
		if key == "" || h.avoided(key, now) {
			continue
		}
		h.samples[key] = append(h.samples[key], heavySample{now, d})
	}
	h.prev = next
	h.heavyRebaseline = false

	changed := gChanged || expired
	for key, ss := range h.samples {
		var sum int64
		kept := ss[:0]
		for _, s := range ss {
			age := now.Sub(s.at)
			if age >= 0 && age <= h.cfg.Window {
				kept = append(kept, s)
				sum += s.n
			}
		}
		if len(kept) == 0 {
			delete(h.samples, key)
			continue
		}
		h.samples[key] = kept
		mb := float64(sum) / (1 << 20)
		switch {
		case sum >= h.cfg.Bytes:
			delete(h.samples, key) // 重新计一个窗口
			if s, ok := h.sites[key]; ok {
				if s.class() != ClassHeavy {
					h.logf("%s 升为大流量网站（2 分钟内下载了 %.0f MB）→ 大流量优选", key, mb)
					h.markChanged(s.class())
					h.markChanged(ClassHeavy)
					s.Class = ClassHeavy
					changed = true
				}
				s.Last, s.Hits = now, s.Hits+1
			} else {
				h.sites[key] = &heavySite{Class: ClassHeavy, First: now, Last: now, Hits: 1}
				h.logf("发现大流量网站：%s（2 分钟内下载了 %.0f MB）→ 大流量优选（速度为主，兼顾延迟）", key, mb)
				h.markChanged(ClassHeavy)
				changed = true
			}
			if a := h.avoid[key]; a != nil && a.LastTrial.After(h.sites[key].LastTrial) {
				h.sites[key].LastTrial = a.LastTrial
			}
			h.dirty = true
		case h.cfg.Medium > 0 && sum >= h.cfg.Medium:
			if s, ok := h.sites[key]; ok {
				if now.Sub(s.Last) >= time.Minute { // 已经在列表里（任一档）：只刷新时间
					s.Last, s.Hits = now, s.Hits+1
					h.dirty = true
				}
			} else {
				h.sites[key] = &heavySite{Class: ClassMedium, First: now, Last: now, Hits: 1}
				h.logf("发现图片/大网页类网站：%s（2 分钟内下载了 %.1f MB）→ 均衡优选（延迟为主，兼顾速度）", key, mb)
				h.markChanged(ClassMedium)
				h.dirty = true
				changed = true
			}
		}
	}
	maxSites := h.cfg.Max
	if maxSites < 0 {
		maxSites = 0
	}
	for len(h.sites) > maxSites {
		// 不假设记录时间早于当前时间：系统时钟回拨或记录恰在本次创建时也要能安全淘汰。
		oldest := ""
		var ot time.Time
		found := false
		for k, s := range h.sites {
			if !found || s.Last.Before(ot) || (s.Last.Equal(ot) && k < oldest) {
				oldest, ot, found = k, s.Last, true
			}
		}
		h.markChanged(h.sites[oldest].class())
		delete(h.sites, oldest)
		changed = true
	}
	if changed {
		h.dirty = true
	}
	return changed
}

// guardClosable 仅允许当前快照中唯一、仍属于分档、不受 skipConn 保护且进程身份已知的连接。
// 之前排队后元数据可能改变；缺失或重复 ID 时宁可不关闭。未知进程可能是下载，不能安全地断开。
func guardClosable(ids []string, conns []ConnInfo) []string {
	counts := make(map[string]int, len(conns))
	eligible := make(map[string]bool, len(conns))
	for _, c := range conns {
		if c.ID == "" {
			continue
		}
		counts[c.ID]++
		eligible[c.ID] = processIdentified(c.Metadata.Process) && !skipConn(c) && tierChain(c.Chains)
	}
	var out []string
	seen := make(map[string]bool)
	for _, id := range ids {
		if id != "" && !seen[id] && counts[id] == 1 && eligible[id] {
			out = append(out, id)
			seen[id] = true
		}
	}
	return out
}

// act：关掉卡住的连接、通知测速助手换掉经常卡住的节点。
func (h *Heavy) act(conns []ConnInfo, refreshed bool) {
	h.mu.Lock()
	kill, bans := h.toKill, h.toBan
	rules, ctl := h.rules, h.ctl
	h.toKill, h.toBan = nil, nil
	until := map[string]time.Time{}
	for _, n := range bans {
		until[n] = h.banned[n]
	}
	h.mu.Unlock()
	for _, n := range bans {
		if h.OnBadNode != nil {
			h.OnBadNode(n, until[n])
		}
	}
	// 列表刷新失败时不要为了让连接重试而关闭它；不延后执行，避免对旧连接做迟到的操作。
	if !refreshed || rules == nil || ctl == nil || len(kill) == 0 {
		return
	}
	for _, id := range guardClosable(kill, conns) {
		// 监听可能在上一次 DELETE 期间失效。取消在途请求，丢弃同批剩余 ID。
		if rules.ctx.Err() != nil {
			return
		}
		_ = ctl.closeConnectionContext(rules.ctx, id)
	}
}

func (h *Heavy) markPendingLocked(name string) {
	// Keep changes made during a provider conflict pending. They cannot be
	// refreshed yet, but notify must not report success and let guard actions
	// close connections against a route list the kernel has not consumed.
	h.pending[name] = true
}

func (h *Heavy) markChanged(class string) { h.markPendingLocked(ruleSetOf(class)) }

// syncProviderConflicts reads RouteMind's hidden conflict markers from /proxies.
// If that state is unavailable, fail closed and do not refresh any pending provider.
func (h *Heavy) syncProviderConflicts(now time.Time) (known bool, blockedPending bool) {
	const checkEvery = 30 * time.Second
	h.mu.Lock()
	pendingRefresh := false
	blockedPendingCached := false
	for name, pending := range h.pending {
		if !pending {
			continue
		}
		if h.providerDisabled[name] {
			// The cache can suppress a list change without issuing a PUT. Keep
			// notify unsuccessful so act does not close connections against stale rules.
			blockedPendingCached = true
			continue
		}
		pendingRefresh = true
	}
	mustCheckBeforeRefresh := h.providerStateKnown && pendingRefresh
	if !mustCheckBeforeRefresh && !h.providerCheckAt.IsZero() && !now.Before(h.providerCheckAt) && now.Sub(h.providerCheckAt) < checkEvery {
		known := h.providerStateKnown
		h.mu.Unlock()
		return known, blockedPendingCached
	}
	ctl := h.ctl
	h.providerCheckAt = now
	h.mu.Unlock()
	if ctl == nil {
		h.mu.Lock()
		h.providerStateKnown = false
		warn := !h.providerCheckWarned
		h.providerCheckWarned = true
		h.mu.Unlock()
		if warn && h.logf != nil {
			h.logf("无法读取活动覆写的规则集状态；暂不刷新动态 provider")
		}
		return false, false
	}
	px, err := ctl.BaseProxies()
	if err != nil {
		h.mu.Lock()
		h.providerStateKnown = false
		warn := !h.providerCheckWarned
		h.providerCheckWarned = true
		h.mu.Unlock()
		if warn && h.logf != nil {
			h.logf("无法读取活动覆写的规则集状态（%v）；暂不刷新动态 provider", err)
		}
		return false, false
	}
	version := overrideVersionIn(px)
	if version < OverrideVersion {
		h.mu.Lock()
		h.providerStateKnown = false
		warn := !h.providerCheckWarned
		h.providerCheckWarned = true
		h.mu.Unlock()
		if warn && h.logf != nil {
			h.logf("活动覆写版本 v%d 不支持 provider 冲突状态检查（需要 v%d 或更新）；暂不刷新动态 provider", version, OverrideVersion)
		}
		return false, false
	}
	conflicts := providerConflictsIn(px)
	names := []string{RuleSetHeavy, RuleSetMedium, RuleSetDirect}
	changed := make(map[string]bool)
	h.mu.Lock()
	for _, name := range names {
		wasDisabled := h.providerDisabled[name]
		disabled := conflicts[name]
		h.providerDisabled[name] = disabled
		if disabled {
			// Retain an unrefreshed local list across conflict-state cache checks.
			// notify must keep returning false so Guard cannot act on stale rules;
			// a later clean status read will retry the latest list automatically.
			blockedPending = blockedPending || h.pending[name]
		} else if wasDisabled {
			h.pending[name] = true
		}
		changed[name] = wasDisabled != disabled
	}
	h.providerStateKnown = true
	h.providerCheckWarned = false
	h.mu.Unlock()
	if h.logf != nil {
		for _, name := range names {
			if changed[name] && conflicts[name] {
				h.logf("活动覆写标记 %s 数据源冲突：保留并记录本机列表，但不刷新该 provider", name)
			} else if changed[name] {
				h.logf("活动覆写已清除 %s 数据源冲突标记；重新启用本机列表刷新", name)
			}
		}
	}
	return true, blockedPending
}

// notify：通知内核重读变了的规则集；返回本轮所有通知是否成功（成功也不证明目标一定改路）。
func (h *Heavy) notify() bool { return h.notifyRules("") }

func (h *Heavy) activeRules() *ruleListener {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.rules == nil || h.rules.ctx.Err() != nil {
		return nil
	}
	return h.rules
}

func (h *Heavy) notifyRules(only string) bool {
	rules := h.activeRules()
	if rules == nil {
		return false
	}
	known, blockedPending := h.syncProviderConflicts(h.now())
	if !known {
		return false
	}
	allOK := !blockedPending
	h.mu.Lock()
	var names []string
	for n, p := range h.pending {
		if !p || (only != "" && n != only) {
			continue
		}
		if h.providerDisabled[n] {
			// A local change may arrive after the state snapshot above; it still
			// makes this batch unsuccessful even though no PUT is sent for it.
			allOK = false
			continue
		}
		names = append(names, n)
	}
	h.mu.Unlock()
	sort.Strings(names)
	for _, name := range names {
		if rules.ctx.Err() != nil {
			return false
		}
		// A controller reload can race a multi-provider refresh batch. Re-read the
		// active override immediately before each PUT, not just once at batch start.
		known, blocked := h.syncProviderConflicts(h.now())
		if !known {
			return false
		}
		if blocked {
			allOK = false
		}
		h.mu.Lock()
		if h.rules != rules || rules.ctx.Err() != nil {
			h.mu.Unlock()
			return false
		}
		if !h.pending[name] || h.providerDisabled[name] {
			h.mu.Unlock()
			continue
		}
		ctl := h.ctl
		if ctl == nil {
			h.mu.Unlock()
			return false
		}
		// Register before Close can detach the listener. The core needs a live
		// socket and an unlocked mu to read the list before it answers the PUT.
		rules.refreshes.Add(1)
		h.mu.Unlock()
		err := ctl.RefreshRuleProvider(name)
		rules.refreshes.Done()
		h.mu.Lock()
		if h.rules != rules || rules.ctx.Err() != nil {
			h.mu.Unlock()
			return false // A late response must not clear the requeued lists.
		}
		if err != nil {
			allOK = false
		}
		switch {
		case err == nil:
			h.pending[name] = false
			if name == RuleSetDirect && h.Direct != nil {
				h.Direct.SetNoRule(false)
			}
		case strings.Contains(err.Error(), "404"):
			if !h.warned[name] {
				h.warned[name] = true
				h.logf("内核里没有规则集 %s：覆写还不是最新版，这一档暂时不生效（学到的网站会保留）", name)
			}
			if name == RuleSetDirect && h.Direct != nil {
				h.Direct.SetNoRule(true)
			}
			h.pending[name] = false // 覆写换新后，内核启动时会自己来取
		}
		h.mu.Unlock()
	}
	return allOK && h.activeRules() == rules
}

func writeRuleList(w http.ResponseWriter, list []string) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	if len(list) > 0 {
		_, _ = w.Write([]byte(strings.Join(list, "\n") + "\n"))
	}
}

func (h *Heavy) ruleHandler() http.Handler {
	mux := http.NewServeMux()
	scripts := map[string]string{"/RouteMind.js": overrideJS, "/DNS-off.js": dnsOffJS, "/Magpie.js": magpieJS}
	for _, service := range []string{"Claude", "OpenAI", "OpenCode"} {
		scripts["/AI-"+service+".js"] = strings.Replace(aiJS, "__SERVICE__", service, 1)
	}
	for path, script := range scripts {
		mux.HandleFunc(path, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
			w.Header().Set("Cache-Control", "no-store")
			_, _ = w.Write([]byte(script))
		})
	}
	mux.HandleFunc("/direct.txt", func(w http.ResponseWriter, r *http.Request) {
		var list []string
		if h.Direct != nil {
			list = h.Direct.List()
		}
		writeRuleList(w, list)
	})
	for path, class := range map[string]string{"/heavy.txt": ClassHeavy, "/medium.txt": ClassMedium} {
		class := class
		mux.HandleFunc(path, func(w http.ResponseWriter, r *http.Request) {
			writeRuleList(w, h.List(class))
		})
	}
	return mux
}

type ruleListener struct {
	net.Listener
	h         *Heavy
	ctx       context.Context // lifetime of Guard requests, not in-flight provider reads
	cancel    context.CancelFunc
	release   func()
	refreshes sync.WaitGroup
}

func (h *Heavy) bindRules(ctx context.Context, ln net.Listener, release func()) *ruleListener {
	ctx, cancel := context.WithCancel(ctx)
	rules := &ruleListener{Listener: ln, h: h, ctx: ctx, cancel: cancel, release: release}
	h.mu.Lock()
	h.rules = rules
	h.mu.Unlock()
	return rules
}

// Both cancellation and Serve's deferred Close (including accept errors) arrive
// here. Detach under the same lock as Add, then drain without blocking handlers.
func (ln *ruleListener) Close() error {
	h := ln.h
	h.mu.Lock()
	if h.rules == ln {
		ln.cancel()
		h.rules = nil
		ln.release()
		h.markAllPendingLocked()
	}
	h.mu.Unlock()
	ln.refreshes.Wait()
	return ln.Listener.Close()
}

// The process must outlive any provider read already in flight. Signal completion
// even if binding fails; polling and unrelated download actions run separately.
func (h *Heavy) startRules(ctx context.Context) <-chan struct{} {
	ln, err := net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(h.cfg.Port))
	if err != nil {
		h.logf("规则列表端口 %d 监听失败（%v），暂停主动刷新，请检查端口冲突", h.cfg.Port, err)
		stopped := make(chan struct{})
		close(stopped)
		return stopped
	}
	if h.cfg.Port == overridePort {
		release, err := signalOverrideReady()
		if err != nil {
			h.logf("无法发布覆写就绪标志，面板将禁用地址复制：%v", err)
		}
		ln = h.bindRules(ctx, ln, release)
	} else {
		h.logf("规则列表使用自定义端口 %d，暂停主动刷新指向 %d 的规则集", h.cfg.Port, overridePort)
	}
	return h.serveRules(ctx, ln)
}

func (h *Heavy) serveRules(ctx context.Context, ln net.Listener) <-chan struct{} {
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		srv := &http.Server{Handler: h.ruleHandler(), ReadHeaderTimeout: 5 * time.Second}
		// Server.Close holds the lock needed to accept the core's callback.
		// Close the listener directly and let in-flight PUTs finish first.
		stop := context.AfterFunc(ctx, func() { _ = ln.Close() })
		defer stop()
		defer srv.Close()
		if err := srv.Serve(ln); err != nil && ctx.Err() == nil {
			h.logf("规则列表服务停止，暂停主动刷新：%v", err)
		}
	}()
	return stopped
}

// The trial deadline also bounds the wait for a tick and a stalled snapshot.
// Only the polling loop changes the trial or refreshes the provider.
func (h *Heavy) nextSnapshot(ctx context.Context, ticks <-chan time.Time) ([]ConnInfo, error) {
	h.mu.Lock()
	trial, ctl := h.trial, h.ctl
	h.mu.Unlock()
	if trial.host != "" {
		limit, cancel := context.WithTimeout(ctx, trial.start.Add(transferTrialLimit).Sub(h.now()))
		defer cancel()
		select {
		case <-limit.Done():
		case <-ticks:
			return ctl.connectionsContext(limit) // on timeout, take the normal gap/restore path
		}
		if ctx.Err() == nil {
			h.mu.Lock()
			h.endTrial()
			h.mu.Unlock()
			h.notifyRules(RuleSetHeavy)
		}
	}
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-ticks:
		return ctl.connectionsContext(ctx)
	}
}

func (h *Heavy) markAllPending() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.markAllPendingLocked()
}

func (h *Heavy) markAllPendingLocked() {
	// 关闭助手直连时也刷新，清除旧版本缓存的直连列表。
	h.markPendingLocked(RuleSetDirect)
	h.markPendingLocked(RuleSetHeavy)
	h.markPendingLocked(RuleSetMedium)
}

func (h *Heavy) poll(ctx context.Context) {
	h.markAllPending() // 内核可能比助手先启动，取列表失败过
	if n := len(h.List()); n > 0 {
		h.logf("已记住的网站：大流量 %d 个，均衡 %d 个", len(h.List(ClassHeavy)), len(h.List(ClassMedium)))
	}
	fails := 0
	lastSave := h.now()
	t := time.NewTicker(h.cfg.Poll)
	defer t.Stop()
	for {
		conns, err := h.nextSnapshot(ctx, t.C)
		if ctx.Err() != nil {
			h.save()
			return
		}
		if err != nil {
			// Abort the trial on the first gap. Retry a failed restore even
			// when /connections remains unavailable; never act on stale rows.
			if h.observationGap() {
				h.notifyRules(RuleSetHeavy)
			}
			if h.Direct != nil {
				h.Direct.observationGap()
			}
			if h.DL != nil {
				h.DL.observationGap()
			}
			if fails++; fails >= 6 {
				if c, err2 := Discover(); err2 == nil {
					h.mu.Lock()
					h.ctl = c
					h.markPendingLocked(RuleSetHeavy) // 可能是内核重启了
					h.markPendingLocked(RuleSetMedium)
					if h.Direct != nil {
						h.markPendingLocked(RuleSetDirect)
					}
					h.prev = map[string]int64{}
					h.mu.Unlock()
				}
				fails = 0
			}
			continue
		}
		fails = 0
		if h.OnConnections != nil {
			h.OnConnections(h.now(), conns)
		}
		if h.Direct != nil {
			h.Direct.Observe(conns)
			if h.Direct.TakeChanged() {
				h.mu.Lock()
				h.markPendingLocked(RuleSetDirect)
				h.mu.Unlock()
			}
		}
		if h.Observe(conns) {
			h.save()
			lastSave = h.now()
		}
		refreshed := h.notify() // 通知失败时不主动关闭已有连接；成功也不保证新连接会改路。
		h.act(conns, refreshed)
		if h.DL != nil {
			bans, kill := h.DL.Observe(conns, h.TopHas)
			for n, until := range bans {
				if h.OnDLBan != nil {
					h.OnDLBan(n, until)
				}
			}
			for _, id := range kill {
				_ = h.ctl.CloseConnection(id)
			}
		}
		if h.now().Sub(lastSave) > 10*time.Minute {
			h.save()
			lastSave = h.now()
		}
	}
}

// genericSuffixes：很多不相干的网站共用的域名，不能整个归并（只按完整主机名记）。
var genericSuffixes = map[string]bool{
	"cloudfront.net": true, "amazonaws.com": true, "akamaized.net": true, "akamaihd.net": true, "akamai.net": true,
	"edgesuite.net": true, "edgekey.net": true, "fastly.net": true, "fastlylb.net": true, "azureedge.net": true,
	"azurefd.net": true, "windows.net": true, "cloudflare.com": true, "cloudflare.net": true, "r2.dev": true,
	"workers.dev": true, "pages.dev": true, "googleusercontent.com": true, "googleapis.com": true, "gstatic.com": true,
	"appspot.com": true, "githubusercontent.com": true, "herokuapp.com": true, "vercel.app": true, "netlify.app": true,
	"b-cdn.net": true, "cdn77.org": true, "llnwd.net": true, "edgecastcdn.net": true, "alicdn.com": true,
	"com.cn": true, "co.uk": true, "co.jp": true, "com.hk": true, "com.tw": true, "co.kr": true, "com.au": true,
}

// heavyKey：把主机名归并成规则集里的一行。
// 开头那段像「编号」的（含数字且带「-」、全是数字、或者长串十六进制）去掉，归并成「+.剩下的部分」：
//
//	rr3---sn-qja5mc-5w.googlevideo.com → +.googlevideo.com
//	ipv4-c001-lax001-ix.1.oca.nflxvideo.net → +.oca.nflxvideo.net
//	video.twimg.com → video.twimg.com（不像编号，按完整主机名记）
//
// 归并后剩下的是公共 CDN 域名（cloudfront.net 之类）时不归并，按完整主机名记。IP 地址不记。
func heavyKey(host string) string {
	h := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
	if h == "" || net.ParseIP(h) != nil || !strings.Contains(h, ".") {
		return ""
	}
	for _, r := range h {
		if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-' || r == '.') {
			return ""
		}
	}
	labels := strings.Split(h, ".")
	i := 0
	for len(labels)-i > 2 && variableLabel(labels[i]) {
		i++
	}
	if i == 0 {
		return h
	}
	rest := strings.Join(labels[i:], ".")
	if genericSuffixes[rest] {
		return h
	}
	return "+." + rest
}

func variableLabel(l string) bool {
	if l == "" {
		return false
	}
	digits, hex := 0, true
	for _, r := range l {
		if r >= '0' && r <= '9' {
			digits++
		} else if !(r >= 'a' && r <= 'f') {
			hex = false
		}
	}
	switch {
	case digits == len(l):
		return true
	case digits > 0 && strings.Contains(l, "-"):
		return true
	case hex && digits > 0 && len(l) >= 8:
		return true
	}
	return false
}
