package main

// 直连优选（第 20 版，需要覆写 v20 的规则集 rm-direct）。
//
// 为什么：用户反馈浏览器扩展的「智能分流」（按网站试直连）能让一些经代理不容易显示的页面显示出来。
// 原因很实际：节点大多是 Cloudflare Workers，连不上托管在 Cloudflare 上的网站；也有网站拒绝或限制这类 IP。
// 但扩展的做法是拿你正在打开的页面去试直连——被墙的网站一试就卡到超时，每小时还会重来。
//
// 这里换一种做法，好处留下、卡顿去掉：
//   1. 只看「经代理确实有问题」的网站：网页竞速里 Smart 和替补都慢（> 5 秒或没回应），24 小时内至少 2 次
//      （Smart 卡住、被替补救回来的算半次）。
//   2. 由助手自己在后台试直连（不碰你正在打开的页面）：不经过 Clash，直接对这个网站发一个 HTTPS HEAD 请求，
//      **完整校验证书**——被墙网站的 DNS 被污染、连到错的服务器时证书对不上，一律算失败，不会把你带到错的网站。
//      间隔几秒连试 2 次都在 3 秒内收到网站回应，才放进直连列表。
//   3. 放进列表后：每 6 小时复查一次；Clash 里走直连的连接卡住（发了请求 8 秒没回应）10 分钟内 2 次，马上移出。
//      移出后 3 天内不再试，再犯 6 天、12 天……最多 30 天。
// 直连的网站不经过节点，网站会看到你的真实 IP（扩展的智能分流也一样）。只会对「经代理打不开」的网站这样做。
// Clash 开着 TUN（虚拟网卡）时助手自己的请求也会被 Clash 接管，试不出真正的直连，这时整个功能不启用。

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

const RuleSetDirect = "rm-direct"

type DirectConfig struct {
	Every      time.Duration // 多久做一轮
	PerRound   int           // 每轮最多试几个新网站
	Timeout    time.Duration // 一次直连试验最多等多久
	MaxMS      float64       // 两次都要在这么多毫秒内收到网站回应
	Recheck    time.Duration // 列表里的网站多久复查一次
	StallAfter time.Duration
	Window     time.Duration // 直连卡住的统计窗口
	AvoidBase  time.Duration
	AvoidMax   time.Duration
	Max        int
}

func DefaultDirectConfig() DirectConfig {
	return DirectConfig{Every: time.Minute, PerRound: 3, Timeout: 5 * time.Second, MaxMS: 3000, Recheck: 6 * time.Hour,
		StallAfter: 8 * time.Second, Window: 10 * time.Minute, AvoidBase: 3 * 24 * time.Hour, AvoidMax: 30 * 24 * time.Hour, Max: 500}
}

type directSite struct {
	Host    string    `json:"host"`
	Added   time.Time `json:"added"`
	Checked time.Time `json:"checked"`
	MS      float64   `json:"ms"`
}

type directTrack struct {
	key      string
	first    time.Time
	up, down int64
	judged   bool
}

type Direct struct {
	cfg  DirectConfig
	dir  string
	logf func(string, ...any)
	now  func() time.Time

	// Probe：直连试一次，返回收到网站回应用了多久。测试时替换。
	Probe func(ctx context.Context, host string) (time.Duration, error)
	// Trouble：经代理有问题的网站（race.go TroubleSites）。
	Trouble func() []TroubleSite

	mu      sync.Mutex
	Sites   map[string]*directSite `json:"sites"`
	Avoid   map[string]*avoidRec   `json:"avoid"`
	Failed  int                    `json:"failed"` // 试过直连也打不开的次数（累计）
	tracks  map[string]*directTrack
	stalls  map[string][]time.Time
	changed bool
	tun     bool
	tunSeen bool // 已经知道 TUN 开没开
	noRule  bool
}

func NewDirect(cfg DirectConfig, dir string, logf func(string, ...any)) *Direct {
	d := &Direct{cfg: cfg, dir: dir, logf: logf, now: time.Now, Sites: map[string]*directSite{}, Avoid: map[string]*avoidRec{},
		tracks: map[string]*directTrack{}, stalls: map[string][]time.Time{}}
	d.Probe = d.probe
	if dir != "" {
		if b, err := os.ReadFile(d.path()); err == nil {
			_ = json.Unmarshal(b, d)
		}
	}
	if d.Sites == nil {
		d.Sites = map[string]*directSite{}
	}
	if d.Avoid == nil {
		d.Avoid = map[string]*avoidRec{}
	}
	return d
}

func (d *Direct) path() string { return filepath.Join(d.dir, "direct.json") }

func (d *Direct) saveLocked() {
	if d.dir == "" {
		return
	}
	b, _ := json.MarshalIndent(d, "", " ")
	tmp := d.path() + ".tmp"
	if os.WriteFile(tmp, b, 0o644) == nil {
		_ = os.Rename(tmp, d.path())
	}
}

// List：规则集内容（一行一个）。
func (d *Direct) List() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	out := make([]string, 0, len(d.Sites))
	for k := range d.Sites {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// TakeChanged：列表变了没有（变了要让内核重读规则集）。
func (d *Direct) TakeChanged() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	c := d.changed
	d.changed = false
	return c
}

// SetTun：Clash 的 TUN 开没开（heavy.go 定时查）。开着时直连列表清空、不再试。
func (d *Direct) SetTun(on bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.tunSeen = true
	if on && !d.tun {
		d.logf("直连优选：Clash 开着 TUN（虚拟网卡），助手试不出真正的直连 → 暂停，直连列表清空")
	}
	d.tun = on
	if on && len(d.Sites) > 0 {
		d.Sites = map[string]*directSite{}
		d.changed = true
		d.saveLocked()
	}
}

// SetNoRule：内核里没有 rm-direct（覆写还不是 v20）。
func (d *Direct) SetNoRule(v bool) {
	d.mu.Lock()
	d.noRule = v
	d.mu.Unlock()
}

// probe：不经过 Clash 直接请求 https://host/（HEAD），完整校验证书；收到任何 HTTP 回应都算能打开。
func (d *Direct) probe(ctx context.Context, host string) (time.Duration, error) {
	tr := &http.Transport{
		Proxy:               nil, // 不用系统代理
		DialContext:         (&net.Dialer{Timeout: d.cfg.Timeout}).DialContext,
		TLSClientConfig:     &tls.Config{ServerName: host, MinVersion: tls.VersionTLS12},
		TLSHandshakeTimeout: d.cfg.Timeout,
		DisableKeepAlives:   true,
		ForceAttemptHTTP2:   false,
	}
	defer tr.CloseIdleConnections()
	cl := &http.Client{Transport: tr, Timeout: d.cfg.Timeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	req, err := http.NewRequestWithContext(ctx, "HEAD", "https://"+host+"/", nil)
	if err != nil {
		return 0, err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0")
	start := time.Now()
	resp, err := cl.Do(req)
	if err != nil {
		return 0, err
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4<<10))
	resp.Body.Close()
	return time.Since(start), nil
}

func (d *Direct) avoided(key string, now time.Time) bool {
	a := d.Avoid[key]
	return a != nil && now.Before(a.Until)
}

// avoidLocked：移出 / 试过不行 → 一段时间内不再试（再犯翻倍）。
func (d *Direct) avoidLocked(key string, now time.Time) time.Duration {
	a := d.Avoid[key]
	if a == nil {
		a = &avoidRec{}
		d.Avoid[key] = a
	}
	a.Strikes++
	dur := d.cfg.AvoidBase
	for i := 1; i < a.Strikes && dur < d.cfg.AvoidMax; i++ {
		dur *= 2
	}
	if dur > d.cfg.AvoidMax {
		dur = d.cfg.AvoidMax
	}
	a.Until = now.Add(dur)
	return dur
}

// tryTwice：间隔 3 秒直连试 2 次，都在 MaxMS 内才算能用；返回较慢那次的毫秒数。
func (d *Direct) tryTwice(ctx context.Context, host string, gap time.Duration) (float64, bool) {
	worst := 0.0
	for i := 0; i < 2; i++ {
		if i > 0 {
			select {
			case <-ctx.Done():
				return 0, false
			case <-time.After(gap):
			}
		}
		t, err := d.Probe(ctx, host)
		if err != nil || ms(t) > d.cfg.MaxMS {
			return 0, false
		}
		if ms(t) > worst {
			worst = ms(t)
		}
	}
	return worst, true
}

// Round：一轮——试新的问题网站、复查一个老的。gap = 两次试验之间等多久（测试用 0）。
func (d *Direct) Round(ctx context.Context, gap time.Duration) {
	d.mu.Lock()
	off := d.tun || !d.tunSeen
	d.mu.Unlock()
	if off {
		return
	}
	now := d.now()
	var cands []TroubleSite
	if d.Trouble != nil {
		for _, t := range d.Trouble() {
			d.mu.Lock()
			_, in := d.Sites[t.Site]
			skip := in || d.avoided(t.Site, now) || len(d.Sites) >= d.cfg.Max
			d.mu.Unlock()
			if !skip {
				cands = append(cands, t)
			}
		}
	}
	sort.SliceStable(cands, func(i, j int) bool { return cands[i].Score > cands[j].Score })
	for i, t := range cands {
		if i >= d.cfg.PerRound || ctx.Err() != nil {
			break
		}
		worst, ok := d.tryTwice(ctx, t.Host, gap)
		d.mu.Lock()
		now = d.now()
		if ok {
			d.Sites[t.Site] = &directSite{Host: t.Host, Added: now, Checked: now, MS: worst}
			d.changed = true
			d.logf("直连优选：%s 经代理常常打不开（%.1f 次），直连 2 次都能打开（%.0f ms，证书正确）→ 改走直连", t.Site, t.Score, worst)
		} else {
			d.Failed++
			d.avoidLocked(t.Site, now)
			d.logf("直连优选：%s 经代理常常打不开，但直连也不行（或证书不对、太慢）→ 继续走代理，3 天内不再试", t.Site)
		}
		d.saveLocked()
		d.mu.Unlock()
	}
	// 复查最久没查的一个
	d.mu.Lock()
	old, oldAt := "", now
	for k, s := range d.Sites {
		if now.Sub(s.Checked) >= d.cfg.Recheck && s.Checked.Before(oldAt) {
			old, oldAt = k, s.Checked
		}
	}
	host := ""
	if old != "" {
		host = d.Sites[old].Host
	}
	d.mu.Unlock()
	if old == "" || ctx.Err() != nil {
		return
	}
	worst, ok := d.tryTwice(ctx, host, gap)
	d.mu.Lock()
	defer d.mu.Unlock()
	now = d.now()
	s := d.Sites[old]
	if s == nil {
		return
	}
	if ok {
		s.Checked, s.MS = now, worst
	} else {
		delete(d.Sites, old)
		d.changed = true
		dur := d.avoidLocked(old, now)
		d.logf("直连优选：复查 %s 直连打不开了 → 移出直连列表，改回走代理（%s内不再试）", old, dayLabel(dur))
	}
	d.saveLocked()
}

// Observe：看 Clash 里按 rm-direct 直连的连接；10 分钟内卡住 2 次 → 移出列表。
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
			if first.IsZero() || first.After(now) {
				first = now
			}
			t = &directTrack{key: d.keyForLocked(host), first: first}
			d.tracks[c.ID] = t
		}
		t.up, t.down = c.Upload, c.Download
		if !t.judged && t.down >= okBytes {
			t.judged = true
		} else if !t.judged && t.up > 0 && t.down < replyBytes && now.Sub(t.first) >= d.cfg.StallAfter {
			t.judged = true
			d.stallLocked(t.key, now)
		}
	}
	for id, t := range d.tracks {
		if seen[id] {
			continue
		}
		delete(d.tracks, id)
		if !t.judged && t.up > 0 && t.down < replyBytes {
			d.stallLocked(t.key, now) // 发了请求、没回应就断了
		}
	}
}

// keyForLocked：主机名属于列表里的哪一行。
func (d *Direct) keyForLocked(host string) string {
	h := strings.ToLower(host)
	if _, ok := d.Sites[h]; ok {
		return h
	}
	if k := heavyKey(h); k != "" {
		if _, ok := d.Sites[k]; ok {
			return k
		}
	}
	for k := range d.Sites {
		if strings.HasPrefix(k, "+.") && (h == k[2:] || strings.HasSuffix(h, k[1:])) {
			return k
		}
	}
	return ""
}

func (d *Direct) stallLocked(key string, now time.Time) {
	if key == "" {
		return
	}
	ts := pruneTimes(append(d.stalls[key], now), now.Add(-d.cfg.Window))
	d.stalls[key] = ts
	if len(ts) < 2 {
		return
	}
	delete(d.stalls, key)
	if _, ok := d.Sites[key]; !ok {
		return
	}
	delete(d.Sites, key)
	d.changed = true
	dur := d.avoidLocked(key, now)
	d.logf("直连优选：%s 直连时 10 分钟内卡住 %d 次 → 移出直连列表，改回走代理（%s内不再试）", key, len(ts), dayLabel(dur))
	d.saveLocked()
}

// Report：status.txt 里的一段（只写数量，不写网站名）。
func (d *Direct) Report() string {
	d.mu.Lock()
	defer d.mu.Unlock()
	var b strings.Builder
	b.WriteString("直连优选（经代理常常打不开的网站，助手在后台验证直连能打开后改走直连）：\r\n")
	switch {
	case d.tun:
		b.WriteString("  Clash 开着 TUN（虚拟网卡），助手试不出真正的直连，这个功能没启用。\r\n")
	case d.noRule:
		b.WriteString("  覆写还不是 v20，直连列表暂时不生效（请换上覆写 v20）。\r\n")
	}
	fmt.Fprintf(&b, "  现在直连的网站 %d 个；试过直连也不行、继续走代理的 %d 次。直连的网站会看到你的真实 IP。\r\n", len(d.Sites), d.Failed)
	return b.String()
}

func (d *Direct) Run(ctx context.Context) {
	t := time.NewTicker(d.cfg.Every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		d.Round(ctx, 3*time.Second)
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
