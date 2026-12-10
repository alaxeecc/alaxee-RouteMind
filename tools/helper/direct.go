package main

// 直连竞速（第 21 版，配合覆写 v21；取代第 20 版只管「经代理打不开」的直连优选）。
//
// 用户的浏览器扩展 alaxee-Proxy「智能分流」为什么能让一些页面更好地显示（源码 src/smart-beta-policy.js 核对）：
//   它对每个网站比较「经代理」和「直连」的真实请求——直连快 20% 以上（且快 100 ms 以上），或者更少失败，
//   就让这个网站改走直连。很多不被墙的外国网站（以及它们的图片、脚本、字体服务器）直连本来就能开、往往更快；
//   经过 Cloudflare Workers 节点反而要多绕一段，托管在 Cloudflare 上的还常常连不上。第 20 版只管「代理完全打不开」，
//   覆盖不到「直连更快」这一大类，所以替代不了。
// 扩展的代价：它拿正在打开的页面去试直连、一次切换整个网站，被墙的网站会卡到超时，直连不行时要等这一次失败才退回。
//
// 这里的做法——把「直连」当成网页竞速里的又一路：
//   1. 验证：网站第一次出现在网页竞速里时，助手在后台经过 Clash 自己的直连出口（listener rm-direct，127.0.0.1:47897）
//      对它发 HTTPS HEAD 请求，**完整校验证书**（被墙网站 DNS 被污染、连到错的服务器时证书对不上 → 不通过），
//      间隔 1 秒连试 2 次都在 3 秒内回应；再经过 Smart 发 1 次做对照：直连返回拒绝（4xx/5xx）而代理正常、或者
//      直连的 HEAD 状态码与代理明显不同，或跳转目标不同（例如地区版本），记为响应特征有差异；这不等于比较了页面正文，30 天内不直连。
//   2. 竞速：验证通过的网站，每条加密网页连接同时走「直连」和「Smart」，谁先回应用谁（另一条关掉），
//      替补节点照旧在没回应时顶上。直连不经过节点，不占 Cloudflare 额度。没验证的网站完全不碰直连。
//   3. 撤回：直连这一路连续 3 次失败或没回应、或者直连先回应后浏览器 3 秒内就放弃了（像是证书不对）→ 这个网站
//      暂停直连 6 小时（再犯 1 天、3 天……最多 30 天）。验证有效期 1 天，过期后台重新验证。
// 4. 整个网站直连（规则集 rm-direct，覆盖非 443 端口、视频等不经过竞速的连接）：只给「直连验证通过、而代理打不开」
//    的网站（对照请求代理失败或被拒绝；或网页竞速里 Smart 常常没回应）。有效 1 天；Clash 里直连卡住 2 次马上撤回。
// 启动/连接监测恢复后，已有连接的历史累计字节和上传不算当下证据；先观察到新上传才启动等待计时，旧的空闲连接保持未知。
// 直连的网站会看到你的真实 IP（扩展也一样）。status.txt 只写数量，不写网站名；网站名单只存在本机 direct.json。

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	RuleSetDirect = "rm-direct"
	KeyDirect     = "直连"
)

const (
	dsUnknown = iota
	dsOK
	dsBad     // 直连不行
	dsDiffers // HEAD 状态码或规范化跳转不同；不是正文比较
)

type DirectConfig struct {
	Port       int           // Clash 的直连出口 listener（覆写 v21：rm-direct → DIRECT）
	ProxyPort  int           // 对照请求经过的入口（Smart，网页竞速 rm-race0）
	Timeout    time.Duration // 一次验证请求最多等多久
	MaxMS      float64       // 直连 2 次都要在这么多毫秒内回应
	Valid      time.Duration // 验证有效期
	BadBase    time.Duration
	BadMax     time.Duration
	Differs    time.Duration
	WholeFor   time.Duration // 整个网站直连的有效期
	StallAfter time.Duration
	Window     time.Duration
	Max        int // 最多记多少个网站
	Queue      int // 待验证队列上限
}

func DefaultDirectConfig() DirectConfig {
	return DirectConfig{Port: 47897, ProxyPort: 47893, Timeout: 6 * time.Second, MaxMS: 3000, Valid: 24 * time.Hour,
		BadBase: 6 * time.Hour, BadMax: 30 * 24 * time.Hour, Differs: 30 * 24 * time.Hour, WholeFor: 24 * time.Hour,
		StallAfter: 8 * time.Second, Window: 10 * time.Minute, Max: 3000, Queue: 300}
}

type dsite struct {
	Host     string    `json:"host"`
	State    int       `json:"state"`
	Until    time.Time `json:"until"` // OK：到期重新验证；Bad / Differs：到期再试
	Strikes  int       `json:"strikes,omitempty"`
	OKSince  time.Time `json:"ok_since,omitempty"`
	ProxyBad bool      `json:"proxy_bad,omitempty"` // 验证时代理那一路失败或被拒绝
	Whole    time.Time `json:"whole,omitempty"`     // 整个网站直连到什么时候（零 = 不是）
	Last     time.Time `json:"last"`
	Fails    int       `json:"fails,omitempty"` // 竞速里直连连续失败次数
	SmartN   int       `json:"sn,omitempty"`    // 竞速里同时走直连时，Smart 那一路的样本数
	SmartBad float64   `json:"sb,omitempty"`    // 其中 Smart 失败 / 超过 5 秒的比例（滑动平均）
	queued   bool
}

type directTrack struct {
	key      string
	first    time.Time
	up, down int64
	// freshOnly means lifetime counters are a baseline, not proof of current traffic.
	freshOnly  bool
	uploadSeen bool
	freshDown  int64
	judged     bool
}

type probeRes struct {
	status int
	loc    string
	dur    time.Duration
	err    error
}

type Direct struct {
	cfg  DirectConfig
	dir  string
	logf func(string, ...any)
	now  func() time.Time

	// Probe：经过某个入口对 host 发一次 HTTPS HEAD（校验证书）。测试时替换。
	Probe func(ctx context.Context, port int, host string) probeRes
	// Trouble：网页竞速里经代理常常打不开的网站（race.go）。
	Trouble func() []TroubleSite
	gap     time.Duration // 两次直连验证之间等多久

	mu         sync.Mutex
	Sites      map[string]*dsite `json:"sites"`
	queue      []string
	wake       chan struct{}
	tracks     map[string]*directTrack
	rebaseline bool      // 启动或监测中断后首份快照只建立跟踪基线
	baselineAt time.Time // 首份完整快照时刻；之后才创建的连接才可相信其 start 时间
	stalls     map[string][]time.Time
	changed    bool
	noRule     bool
	// 统计（最近一次启动以来）
	verified, refused, differs int
}

func NewDirect(cfg DirectConfig, dir string, logf func(string, ...any)) *Direct {
	d := &Direct{cfg: cfg, dir: dir, logf: logf, now: time.Now, gap: time.Second, rebaseline: true, Sites: map[string]*dsite{},
		wake: make(chan struct{}, 1), tracks: map[string]*directTrack{}, stalls: map[string][]time.Time{}}
	d.Probe = d.probeVia
	if dir != "" {
		if b, err := os.ReadFile(d.path()); err == nil {
			var v struct {
				Sites map[string]*dsite `json:"sites"`
			}
			if json.Unmarshal(b, &v) == nil && v.Sites != nil {
				ok := true
				for _, s := range v.Sites {
					if s == nil || s.Host == "" { // 第 20 版的文件格式不同：不用
						ok = false
						break
					}
				}
				if ok {
					d.Sites = v.Sites
				}
			}
		}
	}
	return d
}

func (d *Direct) path() string { return filepath.Join(d.dir, "direct.json") }

func (d *Direct) saveLocked() {
	if d.dir == "" {
		return
	}
	b, _ := json.Marshal(map[string]any{"version": 21, "sites": d.Sites})
	tmp := d.path() + ".tmp"
	if os.WriteFile(tmp, b, 0o644) == nil {
		_ = os.Rename(tmp, d.path())
	}
}

// ---- 给网页竞速用 ----

// Leg：这条连接要不要同时走直连。没验证过的网站排进后台验证队列，这一次不走直连。
func (d *Direct) Leg(site, host string) bool {
	if site == "" || host == "" || net.ParseIP(host) != nil {
		return false
	}
	now := d.now()
	d.mu.Lock()
	defer d.mu.Unlock()
	s := d.Sites[site]
	if s == nil {
		if len(d.Sites) >= d.cfg.Max {
			d.evictLocked()
		}
		s = &dsite{Host: host}
		d.Sites[site] = s
	}
	s.Last = now
	switch s.State {
	case dsOK:
		if !now.Before(s.Until) {
			d.enqueueLocked(site, s) // 过期：后台重新验证，验证完之前照常用
		}
		return true
	case dsBad, dsDiffers:
		if now.Before(s.Until) {
			return false
		}
		s.State = dsUnknown
	}
	s.Host = host
	d.enqueueLocked(site, s)
	return false
}

func (d *Direct) enqueueLocked(site string, s *dsite) {
	if s.queued || len(d.queue) >= d.cfg.Queue {
		return
	}
	s.queued = true
	d.queue = append(d.queue, site)
	select {
	case d.wake <- struct{}{}:
	default:
	}
}

// evictLocked：网站太多时忘掉最久没用、也不在直连名单里的。
func (d *Direct) evictLocked() {
	type kv struct {
		k string
		t time.Time
	}
	var all []kv
	for k, s := range d.Sites {
		if !s.queued {
			all = append(all, kv{k, s.Last})
		}
	}
	sort.Slice(all, func(i, j int) bool { return all[i].t.Before(all[j].t) })
	for i := 0; i < len(all) && i < d.cfg.Max/10+1; i++ {
		if !d.Sites[all[i].k].Whole.IsZero() {
			d.changed = true
		}
		delete(d.Sites, all[i].k)
	}
}

// Result：一条同时走了直连的连接结束后。dirOwn > 0 = 直连多久回应，< 0 = 失败 / 没回应，0 = 没结果（不算）。
// smartBad：Smart 那一路失败或超过 5 秒。giveUp：直连先回应、浏览器却马上放弃了（像是证书不对）。
func (d *Direct) Result(site string, dirOwn time.Duration, smartBad, smartKnown, giveUp bool) {
	now := d.now()
	d.mu.Lock()
	defer d.mu.Unlock()
	s := d.Sites[site]
	if s == nil || s.State != dsOK {
		return
	}
	if smartKnown {
		v := 0.0
		if smartBad {
			v = 1
		}
		if s.SmartN == 0 {
			s.SmartBad = v
		} else {
			s.SmartBad = 0.8*s.SmartBad + 0.2*v
		}
		s.SmartN++
	}
	switch {
	case giveUp:
		d.badLocked(site, s, now, "直连先回应后浏览器马上放弃了（可能连到了错误的服务器）")
	case dirOwn < 0:
		s.Fails++
		if s.Fails >= 3 {
			d.badLocked(site, s, now, "直连连续 3 次失败或没回应")
		}
	case dirOwn > 0:
		s.Fails = 0
	}
}

func (d *Direct) badLocked(site string, s *dsite, now time.Time, why string) {
	s.State = dsBad
	s.Strikes++
	dur := d.cfg.BadBase
	steps := []time.Duration{6 * time.Hour, 24 * time.Hour, 72 * time.Hour, 7 * 24 * time.Hour}
	if s.Strikes-1 < len(steps) {
		dur = steps[s.Strikes-1]
	} else {
		dur = d.cfg.BadMax
	}
	if dur > d.cfg.BadMax {
		dur = d.cfg.BadMax
	}
	s.Until = now.Add(dur)
	s.Fails = 0
	s.OKSince = time.Time{}
	if !s.Whole.IsZero() {
		s.Whole = time.Time{}
		d.changed = true
	}
	d.logf("直连竞速：%s %s → 暂停直连%s", site, why, durLabel(dur))
	d.saveLocked()
}

func durLabel(d time.Duration) string {
	if d < 24*time.Hour {
		return fmt.Sprintf(" %.0f 小时", d.Hours())
	}
	return " " + strings.TrimSpace(dayLabel(d))
}

// ---- 后台验证 ----

// probeVia：经过 Clash 的某个入口连到 host:443，做 TLS 握手（完整校验证书），发 HEAD /，读回应头。
func (d *Direct) probeVia(ctx context.Context, port int, host string) probeRes {
	ctx, cancel := context.WithTimeout(ctx, d.cfg.Timeout)
	defer cancel()
	start := time.Now()
	pc, err := dialPath(ctx, port, net.JoinHostPort(host, "443"))
	if err != nil {
		return probeRes{err: err}
	}
	defer pc.Close()
	if dl, ok := ctx.Deadline(); ok {
		_ = pc.SetDeadline(dl)
	}
	tc := tls.Client(pc, &tls.Config{ServerName: host, MinVersion: tls.VersionTLS12, NextProtos: []string{"http/1.1"}})
	if err := tc.HandshakeContext(ctx); err != nil {
		return probeRes{err: err}
	}
	if _, err := fmt.Fprintf(tc, "HEAD / HTTP/1.1\r\nHost: %s\r\nUser-Agent: Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0 Safari/537.36 Edg/131.0\r\nAccept: text/html,*/*\r\nAccept-Language: zh-CN,zh;q=0.9,en;q=0.8\r\nConnection: close\r\n\r\n", host); err != nil {
		return probeRes{err: err}
	}
	resp, err := http.ReadResponse(bufio.NewReader(tc), &http.Request{Method: "HEAD"})
	if err != nil {
		return probeRes{err: err}
	}
	resp.Body.Close()
	return probeRes{status: resp.StatusCode, loc: resp.Header.Get("Location"), dur: time.Since(start)}
}

// normLoc：跳转地址比较用（去掉 http/https、开头的 www.、结尾的 /）。
func normLoc(host, loc string) string {
	if loc == "" {
		return ""
	}
	u, err := url.Parse(loc)
	if err != nil {
		return loc
	}
	h := u.Hostname()
	if h == "" {
		h = host
	}
	h = strings.TrimPrefix(strings.ToLower(h), "www.")
	return h + strings.TrimSuffix(u.EscapedPath(), "/") + "?" + u.RawQuery
}

func goodStatus(s int) bool { return s >= 200 && s < 400 }

// verify：后台验证一个网站。
func (d *Direct) verify(ctx context.Context, site string) {
	d.mu.Lock()
	s := d.Sites[site]
	if s == nil {
		d.mu.Unlock()
		return
	}
	host := s.Host
	d.mu.Unlock()

	d1 := d.Probe(ctx, d.cfg.Port, host)
	var px, d2 probeRes
	okDirect := d1.err == nil && ms(d1.dur) <= d.cfg.MaxMS
	if okDirect {
		px = d.Probe(ctx, d.cfg.ProxyPort, host)
		if d.gap > 0 {
			select {
			case <-ctx.Done():
				return
			case <-time.After(d.gap):
			}
		}
		d2 = d.Probe(ctx, d.cfg.Port, host)
		okDirect = d2.err == nil && ms(d2.dur) <= d.cfg.MaxMS && d2.status == d1.status && normLoc(host, d2.loc) == normLoc(host, d1.loc)
	}
	if ctx.Err() != nil {
		return
	}
	now := d.now()
	d.mu.Lock()
	defer d.mu.Unlock()
	s = d.Sites[site]
	if s == nil {
		return
	}
	s.queued = false
	switch {
	case !okDirect:
		d.refused++
		if s.State == dsOK || s.Strikes > 0 {
			d.badLocked(site, s, now, "复查时直连打不开")
		} else { // 第一次验证就不行：多半被墙或很慢，安静地记下（不写日志，网站太多）
			s.State, s.Strikes, s.Until = dsBad, 1, now.Add(d.cfg.BadBase)
			if !s.Whole.IsZero() {
				s.Whole = time.Time{}
				d.changed = true
			}
		}
	case px.err == nil && goodStatus(px.status) && !goodStatus(d1.status),
		px.err == nil && px.status/100 == 3 && d1.status/100 == 3 && normLoc(host, px.loc) != normLoc(host, d1.loc),
		px.err == nil && px.status/100 != d1.status/100 && (px.status/100 == 3 || d1.status/100 == 3):
		d.differs++
		s.State, s.Until, s.OKSince = dsDiffers, now.Add(d.cfg.Differs), time.Time{}
		if !s.Whole.IsZero() {
			s.Whole = time.Time{}
			d.changed = true
		}
	default:
		d.verified++
		if s.State != dsOK {
			s.OKSince = now
		}
		if !s.OKSince.IsZero() && now.Sub(s.OKSince) > 7*24*time.Hour {
			s.Strikes = 0
		}
		s.State, s.Until, s.Fails = dsOK, now.Add(d.cfg.Valid), 0
		s.ProxyBad = px.err != nil || (!goodStatus(px.status) && goodStatus(d1.status))
	}
	d.saveLocked()
}

// promote：「直连验证通过、而代理打不开」的网站整个改走直连；过期的撤下。
func (d *Direct) promote() {
	trouble := map[string]bool{}
	if d.Trouble != nil {
		for _, t := range d.Trouble() {
			trouble[t.Site] = true
		}
	}
	now := d.now()
	d.mu.Lock()
	defer d.mu.Unlock()
	persist := false
	for k, s := range d.Sites {
		if !s.Whole.IsZero() && (!now.Before(s.Whole) || s.State != dsOK) {
			// 到期：忘掉旧的对比数据，重新验证（这段时间它不经过网页竞速，没有新数据）
			s.Whole = time.Time{}
			s.SmartN, s.SmartBad, s.ProxyBad = 0, 0, false
			d.changed = true
			persist = true
			if s.State == dsOK {
				d.enqueueLocked(k, s)
			}
			continue
		}
		if s.Whole.IsZero() && s.State == dsOK && (s.ProxyBad || trouble[k] || (s.SmartN >= 6 && s.SmartBad >= 0.5)) {
			s.Whole = now.Add(d.cfg.WholeFor)
			d.changed = true
			persist = true
			d.logf("直连竞速：%s 直连验证通过、经代理常常打不开 → 整个网站改走直连（1 天后重新判断）", k)
		}
	}
	if persist {
		d.saveLocked()
	}
}

// List：规则集 rm-direct 的内容（整个网站直连的）。
func (d *Direct) List() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	var out []string
	for k, s := range d.Sites {
		if !s.Whole.IsZero() {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}

func (d *Direct) TakeChanged() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	c := d.changed
	d.changed = false
	return c
}

// SetNoRule：内核里没有 rm-direct（覆写还不是 v21）。
func (d *Direct) SetNoRule(v bool) {
	d.mu.Lock()
	d.noRule = v
	d.mu.Unlock()
}

// observationGap：不把不可见的连接变化当成直连失败；已有直连规则不在这里更改。
func (d *Direct) observationGap() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.tracks = map[string]*directTrack{}
	d.stalls = map[string][]time.Time{}
	d.rebaseline = true
	d.baselineAt = time.Time{}
}

// Observe：Clash 里按 rm-direct 整个网站直连的连接；10 分钟内卡住 2 次 → 撤回整个网站直连，并暂停直连竞速。
func (d *Direct) Observe(conns []ConnInfo) {
	now := d.now()
	d.mu.Lock()
	defer d.mu.Unlock()
	seen := map[string]bool{}
	for _, c := range conns {
		if !strings.EqualFold(c.RulePayload, RuleSetDirect) || strings.EqualFold(c.Metadata.Network, "udp") {
			continue
		}
		seen[c.ID] = true
		t := d.tracks[c.ID]
		if t == nil {
			host := c.Metadata.Host
			if host == "" {
				host = c.Metadata.SniffHost
			}
			first := c.Start()
			freshOnly := d.rebaseline || first.IsZero() || first.After(now)
			// 首份完整快照可能为空；之后才出现的旧连接不能仅凭过期 start
			// 时间当作助手启动后开始的新请求。
			if !freshOnly && !d.baselineAt.IsZero() && !first.After(d.baselineAt) {
				freshOnly = true
			}
			if freshOnly {
				first = now
			}
			t = &directTrack{key: d.keyForLocked(host), first: first, up: c.Upload, down: c.Download, freshOnly: freshOnly}
			d.tracks[c.ID] = t
		}
		// 首份快照中的累计字节和连接年龄可能来自助手启动前；只有之后观察到的
		// 新的上传/下载增量才能用于直连卡顿判断，避免把旧计数当成当前证据。
		if t.freshOnly {
			if c.Download > t.down {
				delta := c.Download - t.down
				if delta >= okBytes-t.freshDown {
					t.freshDown = okBytes
				} else {
					t.freshDown += delta
				}
			}
			if c.Upload > t.up {
				t.uploadSeen = true
				if t.freshDown < replyBytes {
					t.first = now
				}
			}
		}
		t.up, t.down = c.Upload, c.Download
		down := t.down
		uploadSeen := t.up > 0
		if t.freshOnly {
			down = t.freshDown
			uploadSeen = t.uploadSeen
		}
		if !t.judged && down >= okBytes {
			t.judged = true
		} else if !t.judged && uploadSeen && down < replyBytes && now.Sub(t.first) >= d.cfg.StallAfter {
			t.judged = true
			d.stallLocked(t.key, now)
		}
	}
	if d.rebaseline || d.baselineAt.IsZero() {
		d.baselineAt = now
	}
	d.rebaseline = false
	for id, t := range d.tracks {
		if seen[id] {
			continue
		}
		delete(d.tracks, id)
		if t.judged {
			continue
		}
		if t.freshOnly {
			if !t.uploadSeen {
				continue // 观察到新的上传增量前连接消失，无法判断它原本是否正在使用
			}
			if t.freshDown < replyBytes {
				d.stallLocked(t.key, now)
			}
			continue
		}
		if t.up > 0 && t.down < replyBytes {
			d.stallLocked(t.key, now)
		}
	}
}

func (d *Direct) keyForLocked(host string) string {
	h := strings.ToLower(host)
	if s, ok := d.Sites[h]; ok && !s.Whole.IsZero() {
		return h
	}
	if k := heavyKey(h); k != "" {
		if s, ok := d.Sites[k]; ok && !s.Whole.IsZero() {
			return k
		}
	}
	return ""
}

func (d *Direct) stallLocked(key string, now time.Time) {
	if key == "" {
		return
	}
	ts := pruneTimes(append(d.stalls[key], now), now.Add(-d.cfg.Window), now)
	d.stalls[key] = ts
	if len(ts) < 2 {
		return
	}
	delete(d.stalls, key)
	if s := d.Sites[key]; s != nil && !s.Whole.IsZero() {
		d.badLocked(key, s, now, fmt.Sprintf("整个网站直连时 10 分钟内卡住 %d 次", len(ts)))
	}
}

// Report：status.txt 里的一段（只写数量，不写网站名）。
func (d *Direct) Report() string {
	now := d.now()
	d.mu.Lock()
	defer d.mu.Unlock()
	ok, bad, diff, whole := 0, 0, 0, 0
	for _, s := range d.Sites {
		switch {
		case s.State == dsOK:
			ok++
		case s.State == dsBad && now.Before(s.Until):
			bad++
		case s.State == dsDiffers && now.Before(s.Until):
			diff++
		}
		if !s.Whole.IsZero() {
			whole++
		}
	}
	var b strings.Builder
	b.WriteString("直连竞速（仅对满足验证条件的连接；不保证页面内容一致）：\r\n")
	if d.noRule {
		b.WriteString("  覆写还不是 v21，直连这一路暂时用不了（请换上覆写 v21）。\r\n")
	}
	fmt.Fprintf(&b, "  状态为验证通过 %d 个主机；直连验证失败或暂停 %d 个；状态码或跳转疑似不同 %d 个；等待验证 %d 个。\r\n",
		ok, bad, diff, len(d.queue))
	fmt.Fprintf(&b, "  其中标记为整站直连的 %d 个（实际规则命中情况可能不同）。直连的网站会看到你的真实 IP。\r\n", whole)
	return b.String()
}

func (d *Direct) Run(ctx context.Context) {
	go func() {
		t := time.NewTicker(time.Minute)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				d.promote()
			}
		}
	}()
	for {
		d.mu.Lock()
		site := ""
		if len(d.queue) > 0 {
			site = d.queue[0]
			d.queue = d.queue[1:]
		}
		d.mu.Unlock()
		if site != "" {
			d.verify(ctx, site)
			if ctx.Err() != nil {
				return
			}
			continue
		}
		select {
		case <-ctx.Done():
			return
		case <-d.wake:
		}
	}
}

// ---- 网页竞速这边：记下经代理打不开的网站 ----

const troubleAfter = 5 * time.Second // Smart 和替补都过了这么久还没回应（或都失败）= 这次经代理打不开

type troubleSite struct {
	host    string // 最近一次的完整主机名（直连试验用）
	buckets [24]struct {
		hour   int64
		n, bad int
	}
}

// TroubleSite：24 小时内经代理打不开 ≥ 2 次、而且占这个网站连接的 ≥ 25%。
type TroubleSite struct {
	Site, Host string
	N, Bad     int
	Score      float64
}

func (r *Racer) noteTrouble(site, host string, bad bool) {
	if site == "" || host == "" || net.ParseIP(host) != nil {
		return
	}
	hr := r.now().Unix() / 3600
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.trouble == nil {
		r.trouble = map[string]*troubleSite{}
	}
	t := r.trouble[site]
	if t == nil {
		if !bad {
			return // 只记出过问题的网站
		}
		if len(r.trouble) >= 2000 {
			r.trouble = map[string]*troubleSite{}
		}
		t = &troubleSite{}
		r.trouble[site] = t
	}
	t.host = host
	b := &t.buckets[hr%24]
	if b.hour != hr {
		b.hour, b.n, b.bad = hr, 0, 0
	}
	b.n++
	if bad {
		b.bad++
	}
}

func (r *Racer) TroubleSites() []TroubleSite {
	hr := r.now().Unix() / 3600
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []TroubleSite
	for k, t := range r.trouble {
		n, bad := 0, 0
		for _, b := range t.buckets {
			if hr-b.hour < 24 {
				n += b.n
				bad += b.bad
			}
		}
		if n == 0 {
			delete(r.trouble, k)
			continue
		}
		if bad >= 2 && bad*4 >= n {
			out = append(out, TroubleSite{Site: k, Host: t.host, N: n, Bad: bad, Score: float64(bad)})
		}
	}
	return out
}
