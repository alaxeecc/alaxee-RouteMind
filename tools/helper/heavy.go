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
	"errors"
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
	return HeavyConfig{Port: 47891, Window: 2 * time.Minute, Bytes: 20 << 20, Medium: 3 << 20, Poll: 2 * time.Second, TTL: 14 * 24 * time.Hour, Max: 300, Guard: DefaultGuardConfig()}
}

type heavySite struct {
	Class string    `json:"class,omitempty"` // 空 = heavy（第 5 版的文件）
	First time.Time `json:"first"`
	Last  time.Time `json:"last"`
	Hits  int       `json:"hits"`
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

	mu      sync.Mutex
	sites   map[string]*heavySite
	prev    map[string]int64 // 连接 id → 上次看到的下载字节数
	samples map[string][]heavySample
	dirty   bool            // 需要存盘
	pending map[string]bool // 规则集 → 列表变了，还没成功通知内核
	warned  map[string]bool // 「覆写里没有这个规则集」只提示一次

	// guard.go
	gcfg       GuardConfig
	tracks     map[string]*connTrack
	gevents    map[string][]gEvent
	nfails     map[string][]gEvent
	banned     map[string]time.Time
	avoid      map[string]*avoidRec
	guardDirty bool
	toKill     []string
	toBan      []string
	OnBadNode  func(node string, until time.Time) // 节点经常卡住时通知测速助手换节点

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
		pending: map[string]bool{}, warned: map[string]bool{},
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

// List：某一档的规则集内容（一行一个，mihomo domain 格式：「+.example.com」= 它和所有子域名）。
// class 为空时返回全部。
func (h *Heavy) List(class ...string) []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]string, 0, len(h.sites))
	for k, s := range h.sites {
		if len(class) == 0 || s.class() == class[0] {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}

// skipConn：不参与统计的连接。
func skipConn(c ConnInfo) bool {
	if c.Metadata.InboundName == "rm-probe" || strings.HasPrefix(c.Metadata.InboundName, "rm-race") { // 测速、网页竞速自己出去的连接（浏览器那条另算）
		return true
	}
	for _, ch := range c.Chains {
		if ch == GroupProbe {
			return true
		}
	}
	if len(c.Chains) > 0 {
		switch strings.ToUpper(c.Chains[0]) {
		case "DIRECT", "REJECT", "REJECT-DROP", "PASS", "COMPATIBLE":
			return true
		}
	}
	return strings.EqualFold(c.Metadata.Process, "IDMan.exe")
}

// Observe：处理一次连接快照，返回列表有没有变。
func (h *Heavy) Observe(conns []ConnInfo) bool {
	now := h.now()
	h.mu.Lock()
	defer h.mu.Unlock()
	gChanged, bans, kill := h.guardObserve(conns, now)
	h.toBan = append(h.toBan, bans...)
	h.toKill = append(h.toKill, kill...)
	next := make(map[string]int64, len(conns))
	for _, c := range conns {
		next[c.ID] = c.Download
		d := c.Download
		if p, ok := h.prev[c.ID]; ok {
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

	changed := gChanged
	for key, ss := range h.samples {
		var sum int64
		kept := ss[:0]
		for _, s := range ss {
			if now.Sub(s.at) <= h.cfg.Window {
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
	for key, s := range h.sites {
		if now.Sub(s.Last) > h.cfg.TTL {
			delete(h.sites, key)
			h.logf("%s 已经 %d 天没大量下载了，移出列表", key, int(h.cfg.TTL.Hours()/24))
			h.markChanged(s.class())
			changed = true
		}
	}
	for len(h.sites) > h.cfg.Max {
		oldest, ot := "", now
		for k, s := range h.sites {
			if s.Last.Before(ot) {
				oldest, ot = k, s.Last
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

// act：关掉卡住的连接、通知测速助手换掉经常卡住的节点。
func (h *Heavy) act() {
	h.mu.Lock()
	kill, bans := h.toKill, h.toBan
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
	for _, id := range kill {
		_ = h.ctl.CloseConnection(id)
	}
}

func (h *Heavy) markChanged(class string) { h.pending[ruleSetOf(class)] = true }

// notify：让内核马上重读变了的规则集。
func (h *Heavy) notify() {
	h.mu.Lock()
	var names []string
	for n, p := range h.pending {
		if p {
			names = append(names, n)
		}
	}
	h.mu.Unlock()
	sort.Strings(names)
	for _, name := range names {
		err := h.ctl.RefreshRuleProvider(name)
		h.mu.Lock()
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
}

func (h *Heavy) serve(ctx context.Context) {
	ln, err := net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(h.cfg.Port))
	if err != nil {
		h.logf("大流量网站列表：端口 %d 被占用（%v），内核会继续用上次的列表", h.cfg.Port, err)
		return
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/RouteMind.js", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write([]byte(OverrideScript(h.dir)))
	})
	mux.HandleFunc("/direct.txt", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		if h.Direct != nil {
			if list := h.Direct.List(); len(list) > 0 {
				_, _ = w.Write([]byte(strings.Join(list, "\n") + "\n"))
			}
		}
	})
	for path, class := range map[string]string{"/heavy.txt": ClassHeavy, "/medium.txt": ClassMedium} {
		class := class
		mux.HandleFunc(path, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			if list := h.List(class); len(list) > 0 {
				_, _ = w.Write([]byte(strings.Join(list, "\n") + "\n"))
			}
		})
	}
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	go func() {
		<-ctx.Done()
		_ = srv.Close()
	}()
	if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
		h.logf("大流量网站列表服务停止：%v", err)
	}
}

func (h *Heavy) Run(ctx context.Context) {
	go h.serve(ctx)
	h.mu.Lock()
	if h.Direct != nil {
		h.pending[RuleSetDirect] = true
	}
	h.pending[RuleSetHeavy], h.pending[RuleSetMedium] = true, true // 启动时通知一次：内核可能比助手先启动，取列表失败过
	h.mu.Unlock()
	if n := len(h.List()); n > 0 {
		h.logf("已记住的网站：大流量 %d 个，均衡 %d 个", len(h.List(ClassHeavy)), len(h.List(ClassMedium)))
	}
	fails := 0
	lastSave := h.now()
	t := time.NewTicker(h.cfg.Poll)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			h.save()
			return
		case <-t.C:
		}
		conns, err := h.ctl.Connections()
		if err != nil {
			if fails++; fails >= 6 {
				if c, err2 := Discover(); err2 == nil {
					h.ctl = c
					h.mu.Lock()
					h.pending[RuleSetHeavy], h.pending[RuleSetMedium] = true, true // 可能是内核重启了
					if h.Direct != nil {
						h.pending[RuleSetDirect] = true
					}
					h.prev = map[string]int64{}
					h.mu.Unlock()
				}
				fails = 0
			}
			continue
		}
		fails = 0
		if h.Direct != nil {
			h.Direct.Observe(conns)
			if h.Direct.TakeChanged() {
				h.mu.Lock()
				h.pending[RuleSetDirect] = true
				h.mu.Unlock()
			}
		}
		if h.Observe(conns) {
			h.save()
			lastSave = h.now()
		}
		h.notify() // 先让内核换掉列表，再关卡住的连接（浏览器重试时就走 Smart 了）
		h.act()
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
