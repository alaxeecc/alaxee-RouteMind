package main

// 网页竞速（第 8 版起，配合覆写 v17）。
//
// 为什么网页会「便秘」：
//   打开一个网页要建几十条新连接（网页本身、图片、脚本、字体、广告……），每条都要经过节点重新连一次网站。
//   Smart 每条连接只押一个节点。它只在「连接失败」时换节点重试（源码 smart.go DialContext 核实）；
//   连上了但对面迟迟不回应（Cloudflare 节点很常见：节点连上了，节点再去连网站时卡住）时，它不会重试，
//   只能等浏览器自己超时。假如每条连接有 3% 的机会这样卡住，一个 30 条连接的网页至少卡一条的机会就是
//   1 − 0.97^30 ≈ 60%——这就是「总有能用的节点，用起来却总是一顿一顿的」。
//
// 理论上最好的办法：对冲请求（hedged request，Google 2013 年《The Tail at Scale》里的做法，大型网站后台普遍在用）。
//   每条新连接先走 Smart（它按网站积累的经验照样用）；如果在「正常应该有回应的时间」内还没回应，
//   马上经过另一个节点再发一次，谁先回应就用谁，另一个关掉。两个互不相干的节点同时卡住的机会是 3% × 3% ≈ 0.1%，
//   30 条连接的网页从 60% 降到约 3%。没卡的时候（大多数时候）只有 Smart 那一条，不多花流量和 Cloudflare 额度。
//   通过随机保留原路径连接评估额外竞速的实际收益。
//
// 只对加密网页（443 端口的 TLS）这样做：第一段数据是 ClientHello（打招呼），重发给另一个节点是安全的，
// 网站那边只是多看到一次没完成的握手。别的连接一律只走 Smart。
//
// 替补节点 = 测速助手「均衡优选」挑出的前两名（新连接延迟 + 1 MB ÷ 下载速度最短，连不上 Cloudflare 上网站的、
// 经常卡住的都已排除）。某个网站替补经常赢，以后这个网站一开始就同时走两条（还是谁快用谁）。
//
// 同时它量每一条连接「发出请求到第一次收到回应」的时间，包括 Smart 那一路即使输了也量完——
// 所以能算出「如果只用 Smart 会怎样」和「现在实际怎样」，写进 status.txt（不用靠感觉）。

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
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
	"time"
)

const (
	GroupRaceEntry = "RM-竞速入口"
	GroupRace      = "网页竞速"
)

// 图片类网站（均衡优选）用另一个入口：先走「均衡优选」第 1 名（它按延迟 + 1 MB ÷ 速度挑，兼顾速度），
// 没回应再叫 Smart、第 2 名。普通网页先走 Smart。

type RaceConfig struct {
	Port         int           // 内核把网页连接交给助手的端口
	MediumPort   int           // 图片类网站的入口（先走均衡第 1 名）
	PathPorts    []int         // 助手经过内核出去的端口：[0] = 原兜底分组（Smart），[1][2] = RM-均衡1、RM-均衡2
	HedgeDefault time.Duration // 数据不够时，等多久没回应就叫替补
	HedgeMin     time.Duration
	HedgeMax     time.Duration
	Cap          time.Duration // 每一路最多等多久回应（之后算卡住）
	SlowMark     time.Duration // 体检报告里「慢」的标准
	PeekWait     time.Duration // 等浏览器发第一段数据最多多久
	Keep         time.Duration // 体检报告统计多长时间
}

func DefaultRaceConfig() RaceConfig {
	return RaceConfig{Port: 47892, MediumPort: 47896, PathPorts: []int{47893, 47894, 47895}, HedgeDefault: 700 * time.Millisecond,
		HedgeMin: 300 * time.Millisecond, HedgeMax: 1500 * time.Millisecond, Cap: 15 * time.Second, SlowMark: 5 * time.Second,
		PeekWait: 300 * time.Millisecond, Keep: 24 * time.Hour}
}

type raceSite struct {
	Win  float64   `json:"win"` // 替补赢的比例（滑动平均）
	N    int       `json:"n"`
	Last time.Time `json:"last"`
}

// raceRec：一条网页连接的记录（毫秒；Smart < 0 = Smart 那一路没回应/失败）。
type raceRec struct {
	Arm    string    `json:"arm,omitempty"`
	At     time.Time `json:"at"`
	Actual float64   `json:"a"`
	Smart  float64   `json:"s"`
	Winner string    `json:"w,omitempty"` // 空 = Smart 赢
	Raced  bool      `json:"r,omitempty"` // 叫了替补
	IDM    int8      `json:"d,omitempty"` // 第 18 版：0 = 不知道，1 = IDM 没在下载，2 = IDM 正在大量下载
}

type Racer struct {
	images  map[string]imageTrial
	control func() bool
	cfg     RaceConfig
	dir     string
	logf    func(string, ...any)
	now     func() time.Time
	backups func() []string     // 替补节点名（顺序对应 PathPorts[1:]；"" = 这个位置没有）
	IDMBusy func() (bool, bool) // 是否大量下载、观察是否有效；只用于报告

	trouble map[string]*troubleSite // direct.go：经代理打不开的网站（只在内存里，不存盘）
	Direct  *Direct                 // direct.go：直连竞速（第 21 版）

	mu     sync.Mutex
	ring   []float64 // 最近 Smart 一路的回应时间（毫秒），用来定叫替补的时机
	nodes  map[string]*raceNode
	sites  map[string]*raceSite
	recs   []raceRec
	dirty  bool
	active int
}

func NewRacer(cfg RaceConfig, dir string, logf func(string, ...any), backups func() []string) *Racer {
	r := &Racer{cfg: cfg, dir: dir, logf: logf, now: time.Now, backups: backups, sites: map[string]*raceSite{}, nodes: map[string]*raceNode{}}
	var st struct {
		Sites map[string]*raceSite `json:"sites"`
		Recs  []raceRec            `json:"recs"`
		Nodes map[string]*raceNode `json:"nodes"`
	}
	if b, err := os.ReadFile(r.path()); err == nil && json.Unmarshal(b, &st) == nil {
		if st.Sites != nil {
			r.sites = st.Sites
		}
		r.recs = st.Recs
		if st.Nodes != nil {
			r.nodes = st.Nodes
		}
	}
	// Valid JSON can still contain null pointer entries; prune them before report
	// and eviction paths dereference the persisted site/node records.
	for site, s := range r.sites {
		if s == nil {
			delete(r.sites, site)
		}
	}
	for name, n := range r.nodes {
		if n == nil {
			delete(r.nodes, name)
		}
	}
	return r
}

func (r *Racer) path() string { return filepath.Join(r.dir, "race.json") }

func (r *Racer) save() {
	r.mu.Lock()
	if !r.dirty {
		r.mu.Unlock()
		return
	}
	r.prune()
	b, _ := json.Marshal(map[string]any{"sites": r.sites, "recs": r.recs, "nodes": r.nodes})
	r.dirty = false
	r.mu.Unlock()
	if os.WriteFile(r.path()+".tmp", b, 0o644) == nil {
		_ = os.Rename(r.path()+".tmp", r.path())
	}
}

// prune：在 r.mu 里调用。
func (r *Racer) prune() {
	cut := r.now().Add(-r.cfg.Keep)
	i := 0
	for i < len(r.recs) && r.recs[i].At.Before(cut) {
		i++
	}
	if len(r.recs)-i > 30000 {
		i = len(r.recs) - 30000
	}
	r.recs = append([]raceRec(nil), r.recs[i:]...)
	for k, n := range r.nodes { // 节点名常换（订阅刷新 IP）：一周没用过的忘掉
		if r.now().Sub(n.Last) > 7*24*time.Hour {
			delete(r.nodes, k)
		}
	}
	if len(r.sites) > 3000 {
		type kv struct {
			k string
			t time.Time
		}
		var all []kv
		for k, s := range r.sites {
			all = append(all, kv{k, s.Last})
		}
		sort.Slice(all, func(i, j int) bool { return all[i].t.Before(all[j].t) })
		for _, x := range all[:len(all)-3000] {
			delete(r.sites, x.k)
		}
	}
}

// hedgeDelay：等多久还没回应就叫替补。这个网站替补经常赢 → 0（一开始就两路一起走）；
// 否则用 Smart 最近回应时间的第 75 百分位（四条里有三条在这之前就回应了），限制在 0.3～1.5 秒。
func (r *Racer) hedgeDelay(site string) time.Duration {
	r.mu.Lock()
	defer r.mu.Unlock()
	if s := r.sites[site]; s != nil && s.N >= 3 && s.Win >= 0.5 {
		return 0
	}
	if len(r.ring) < 20 {
		return r.cfg.HedgeDefault
	}
	d := time.Duration(percentile(r.ring, 0.75) * float64(time.Millisecond))
	if d < r.cfg.HedgeMin {
		d = r.cfg.HedgeMin
	}
	if d > r.cfg.HedgeMax {
		d = r.cfg.HedgeMax
	}
	return d
}

func percentile(xs []float64, p float64) float64 {
	if len(xs) == 0 {
		return 0
	}
	s := append([]float64(nil), xs...)
	sort.Float64s(s)
	i := int(math.Ceil(p*float64(len(s)))) - 1
	if i < 0 {
		i = 0
	}
	if i >= len(s) {
		i = len(s) - 1
	}
	return s[i]
}

// WakeEntrances：入口开好后，让内核马上重新测「网页竞速」「均衡优选」里的入口
// （内核比助手先启动时，会把入口标成不可用，默认要 2 分钟后才再测）。之后每分钟看一次。
func (r *Racer) WakeEntrances(ctx context.Context, ctl func() *Ctl) {
	pairs := [][2]string{{GroupRace, GroupRaceEntry}, {"均衡优选", GroupRaceEntry + "-均衡"}}
	for first := true; ; first = false {
		if !first {
			select {
			case <-ctx.Done():
				return
			case <-time.After(20 * time.Second):
			}
		} else {
			time.Sleep(time.Second)
		}
		c := ctl()
		px, err := c.Proxies()
		if err != nil {
			continue
		}
		for _, p := range pairs {
			g, ok := px[p[0]]
			if !ok || g.Now == p[1] || g.TestURL == "" {
				continue
			}
			has := false
			for _, n := range g.All {
				has = has || n == p[1]
			}
			if has && c.CheckProxy(p[1], g.TestURL) == nil {
				r.logf("%s：已让内核改回经过网页竞速", p[0])
			}
		}
	}
}

func (r *Racer) Run(ctx context.Context) {
	ctx, cancel := context.WithCancel(ctx)
	var workers sync.WaitGroup
	if r.cfg.MediumPort > 0 {
		workers.Add(1)
		go func() {
			defer workers.Done()
			r.serve(ctx, r.cfg.MediumPort, true)
		}()
	}
	workers.Add(1)
	go func() {
		defer workers.Done()
		t := time.NewTicker(10 * time.Minute)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				r.save()
				return
			case <-t.C:
				r.save()
			}
		}
	}()
	r.serve(ctx, r.cfg.Port, false)
	// 主入口退出（包括启动失败）时也停掉辅助入口和保存线程。
	cancel()
	workers.Wait()
	r.save() // 刷新关闭时仍在退出的连接处理器写入的最后一批记录
}

func (r *Racer) serve(ctx context.Context, port int, medium bool) {
	ln, err := net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(port))
	if err != nil {
		r.logf("网页竞速：端口 %d 被占用（%v），这部分网页会自动改走原来的路线", port, err)
		return
	}
	go func() {
		<-ctx.Done()
		_ = ln.Close()
	}()
	var handlers sync.WaitGroup
	for {
		c, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil {
				handlers.Wait()
				return
			}
			time.Sleep(50 * time.Millisecond)
			continue
		}
		handlers.Add(1)
		go func(c net.Conn) {
			defer handlers.Done()
			r.handle(ctx, c, medium)
		}(c)
	}
}

type pathConn struct {
	net.Conn
	br        *bufio.Reader
	stopClose func() bool
	closeOnce sync.Once
	closeErr  error
}

func (p *pathConn) Read(b []byte) (int, error) { return p.br.Read(b) }

func (p *pathConn) closeUnderlying() {
	p.closeOnce.Do(func() { p.closeErr = p.Conn.Close() })
}

func (p *pathConn) Close() error {
	if p.stopClose != nil {
		p.stopClose()
	}
	p.closeUnderlying()
	return p.closeErr
}

// dialPath：经过内核的某个入口（listener）连到目标。
func dialPath(ctx context.Context, port int, target string) (*pathConn, error) {
	d := net.Dialer{Timeout: 3 * time.Second}
	c, err := d.DialContext(ctx, "tcp", "127.0.0.1:"+strconv.Itoa(port))
	if err != nil {
		return nil, err
	}
	pc := &pathConn{Conn: c}
	pc.stopClose = context.AfterFunc(ctx, pc.closeUnderlying)
	if _, err := fmt.Fprintf(c, "CONNECT %s HTTP/1.1\r\nHost: %s\r\n\r\n", target, target); err != nil {
		_ = pc.Close()
		return nil, err
	}
	br := bufio.NewReader(c)
	resp, err := http.ReadResponse(br, &http.Request{Method: "CONNECT"})
	if err != nil {
		_ = pc.Close()
		return nil, err
	}
	if resp.StatusCode != 200 {
		_ = pc.Close()
		return nil, fmt.Errorf("内核入口 %d 返回 %s", port, resp.Status)
	}
	if ctx.Err() != nil {
		_ = pc.Close()
		return nil, ctx.Err()
	}
	pc.br = br
	return pc, nil
}

// Only race a complete ClientHello ending at a record boundary. On fallback
// the single path receives exactly the consumed prefix, then the rest of br.
func readHello(c net.Conn, br *bufio.Reader, wait time.Duration) ([]byte, bool) {
	_ = c.SetReadDeadline(time.Now().Add(wait))
	defer c.SetReadDeadline(time.Time{})
	const maxHello = 64 << 10
	var wire []byte
	var header [4]byte // handshake type and uint24 length, possibly split too
	payload := 0
	for record := 0; record < 16; record++ {
		h, err := br.Peek(5)
		if err != nil || h[0] != 0x16 || h[1] != 3 {
			return wire, false // Peek leaves this record in br for pipe.
		}
		size := int(h[3])<<8 | int(h[4])
		if size == 0 || size > 16<<10 || payload+size > maxHello {
			return wire, false
		}
		if record == 0 {
			_ = c.SetReadDeadline(time.Now().Add(2 * time.Second))
		}
		start := len(wire)
		wire = append(wire, make([]byte, 5+size)...)
		if n, err := io.ReadFull(br, wire[start:]); err != nil {
			return wire[:start+n], false
		}
		if payload < len(header) {
			copy(header[payload:], wire[start+5:])
		}
		payload += size
		if header[0] != 1 {
			return wire, false
		}
		if payload >= len(header) {
			length := int(header[1])<<16 | int(header[2])<<8 | int(header[3])
			if length < 41 || length+4 > maxHello { // minimum ClientHello body
				return wire, false
			}
			if payload >= length+4 {
				return wire, payload == length+4
			}
		}
	}
	return wire, false
}

func pipe(client net.Conn, cbr io.Reader, up net.Conn, first []byte) {
	if len(first) > 0 {
		if _, err := client.Write(first); err != nil {
			return
		}
	}
	done := make(chan struct{})
	go func() {
		_, _ = io.Copy(up, cbr)
		if tc, ok := up.(*pathConn); ok {
			if t, ok := tc.Conn.(*net.TCPConn); ok {
				_ = t.CloseWrite()
			}
		}
		close(done)
	}()
	_, _ = io.Copy(client, up)
	if t, ok := client.(*net.TCPConn); ok {
		_ = t.CloseWrite()
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
	}
}

type raceResult struct {
	i     int
	pc    *pathConn
	first []byte
	ttfb  time.Duration // 从这条网页连接开始算
	own   time.Duration // 从这一路自己出发算（替补节点的真实回应时间）
	err   error
}

// raceNode：某个替补节点在真实网页上的回应时间（毫秒，滑动平均；失败按 5 秒算）。
type raceNode struct {
	Ms   float64   `json:"ms"`
	N    int       `json:"n"`
	Last time.Time `json:"last"`
}

type racePath struct {
	port int
	key  string // "" = Smart；否则是替补节点名
}

func (r *Racer) paths(medium bool) []racePath {
	ps := r.pathsSmartFirst()
	if medium && len(ps) > 1 { // 均衡第 1 名先走，Smart 第二
		ps[0], ps[1] = ps[1], ps[0]
	}
	return ps
}

func (r *Racer) pathsSmartFirst() []racePath {
	ps := []racePath{{port: r.cfg.PathPorts[0]}}
	seen := map[string]bool{}
	var bs []string
	if r.backups != nil {
		bs = r.backups()
	}
	for i, n := range bs {
		if i+1 >= len(r.cfg.PathPorts) {
			break
		}
		if n == "" || seen[n] {
			continue
		}
		seen[n] = true
		ps = append(ps, racePath{port: r.cfg.PathPorts[i+1], key: n})
	}
	return ps
}

func (r *Racer) handle(ctx context.Context, c net.Conn, medium bool) {
	var closeOnce sync.Once
	closeClient := func() { closeOnce.Do(func() { _ = c.Close() }) }
	stopClose := context.AfterFunc(ctx, closeClient)
	defer func() {
		stopClose()
		closeClient()
	}()
	r.mu.Lock()
	r.active++
	r.mu.Unlock()
	defer func() {
		r.mu.Lock()
		r.active--
		r.mu.Unlock()
	}()
	cbr := bufio.NewReader(c)
	_ = c.SetReadDeadline(time.Now().Add(10 * time.Second))
	req, err := http.ReadRequest(cbr)
	_ = c.SetReadDeadline(time.Time{})
	if err != nil || req.Method != "CONNECT" {
		// 内核的健康检查等：普通 HTTP 请求，直接经过 Smart 转发
		if err == nil {
			r.forwardPlain(ctx, c, req)
		}
		return
	}
	target := req.Host
	if _, err := io.WriteString(c, "HTTP/1.1 200 Connection established\r\n\r\n"); err != nil {
		return
	}
	hello, isTLS := readHello(c, cbr, r.cfg.PeekWait)
	paths := r.paths(medium)
	if !isTLS { // 不是加密网页：直接走 Smart。只有一路（还没有替补）时也照样计时，体检报告才有数据
		pc, err := dialPath(ctx, paths[0].port, target)
		if err != nil {
			return
		}
		defer pc.Close()
		if len(hello) > 0 {
			if _, err := pc.Write(hello); err != nil {
				return
			}
		}
		pipe(c, cbr, pc, nil)
		return
	}
	host, _, _ := net.SplitHostPort(target)
	site := heavyKey(host)
	if site == "" {
		site = host
	}
	// 第 21 版：直连验证通过的网站，同时走直连（放在第 2 位，和第 1 位一起出发）
	// 面板的配对检测固定走普通竞速策略，避免把人工流量当作用户访问。
	diagnostic := req.Header.Get("X-RouteMind-Diagnostic") == "1"
	useDirect := !diagnostic && r.Direct != nil && r.Direct.Leg(site, host)
	imageHost := normalizeDLHost(host)
	compareImage := medium && !diagnostic && !useDirect && len(paths) > 1 && heavyKey(imageHost) == imageHost
	if compareImage && r.originalFirst(imageHost, paths[0].key) {
		paths[0], paths[1] = paths[1], paths[0]
		compareImage = false
	}
	arm := ""
	if !diagnostic && !medium && !useDirect && len(paths) > 1 && r.control != nil {
		arm = "race"
		if r.control() {
			arm = "base"
			paths = paths[:1]
		}
	}
	if useDirect {
		paths = append([]racePath{paths[0], {port: r.Direct.cfg.Port, key: KeyDirect}}, paths[1:]...)
	}
	hedge := r.hedgeDelay(site)
	if medium {
		// Do not keep Smart waiting behind a slow image route for up to 1.5s.
		if hedge == 0 || hedge > r.cfg.HedgeMin {
			hedge = r.cfg.HedgeMin
		}
	}

	start := time.Now()
	rctx, cancel := context.WithDeadline(ctx, start.Add(r.cfg.Cap))
	defer cancel()
	results := make(chan raceResult, len(paths))
	launch := func(i int) {
		go func() {
			res := raceResult{i: i}
			t0 := time.Now()
			send := func() {
				res.own = time.Since(t0)
				// AfterFunc closes pending sockets on cleanup. Classify here,
				// before a later cancellation can mask a completed failure.
				if errors.Is(res.err, net.ErrClosed) && rctx.Err() == context.Canceled {
					res.err = context.Canceled
				}
				results <- res
			}
			pc, err := dialPath(rctx, paths[i].port, target)
			if err != nil {
				res.err = err
				send()
				return
			}
			res.pc = pc
			if _, err := pc.Write(hello); err != nil {
				res.err = err
				send()
				return
			}
			_ = pc.SetReadDeadline(start.Add(r.cfg.Cap))
			buf := make([]byte, 32<<10)
			n, err := pc.Read(buf)
			res.ttfb = time.Since(start)
			if n > 0 {
				res.first = buf[:n]
			} else {
				if err == nil {
					err = io.EOF
				}
				res.err = err
			}
			send()
		}()
	}
	next, pending := 1, 1
	launch(0)
	if useDirect {
		launch(1)
		next, pending = 2, 2
	}
	if hedge == 0 {
		for ; next < len(paths); next++ {
			launch(next)
			pending++
		}
	}
	timer := time.NewTimer(hedge)
	defer timer.Stop()
	ttfb := make([]time.Duration, len(paths)) // 0 = 没回应 / 失败 / 没叫
	// 每一路自己的结果（给替补节点打分用）：>0 = 从出发到回应多久；<0 = 失败或卡住；0 = 没叫 / 被取消（不算）
	own := make([]time.Duration, len(paths))
	outcome := func(res raceResult) {
		switch {
		case res.err == nil:
			own[res.i] = res.own
		case errors.Is(res.err, context.Canceled):
		default:
			own[res.i] = -1
		}
	}
	var win *raceResult
	for win == nil && pending > 0 {
		select {
		case <-timer.C:
			if next < len(paths) {
				launch(next)
				next++
				pending++
				timer.Reset(hedge)
			}
		case res := <-results:
			pending--
			outcome(res)
			if res.err == nil {
				ttfb[res.i] = res.ttfb
				res := res
				win = &res
				break
			}
			if res.pc != nil {
				res.pc.Close()
			}
			if next < len(paths) { // 这一路失败了：马上叫下一路，不等
				launch(next)
				next++
				pending++
			}
		}
	}
	raced := next > 1 && !(useDirect && next == 2) // 直连那一路不算「叫替补」
	if debugRace && win != nil {
		r.logf("竞速调试：%s 叫替补等 %v，%d 路，赢家 %q %v", site, hedge, next, paths[win.i].key, win.ttfb)
	}
	finish := func() {
		if diagnostic {
			return
		}
		r.nodeOutcomes(paths, own)
		if compareImage && paths[1].key == "" && ctx.Err() == nil {
			r.noteImage(imageHost, paths[0].key, own[0], ttfb[1])
		}
		if useDirect {
			si := -1
			for i, p := range paths {
				if p.key == "" {
					si = i
				}
			}
			known := si >= 0 && own[si] != 0
			bad := known && (own[si] < 0 || ttfb[si] == 0 || ttfb[si] > troubleAfter)
			r.Direct.Result(site, own[1], bad, known, false)
		}
		r.noteTrouble(site, host, win == nil || win.ttfb > troubleAfter)
		if medium { // 体检报告只算普通网页（Smart 先走，才知道「只用 Smart」会怎样）
			return
		}
		rec := raceRec{At: r.now(), Smart: -1, Raced: raced, Arm: arm}
		if arm != "" {
			rec.At = start
		}
		if r.IDMBusy != nil {
			busy, known := r.IDMBusy()
			if known {
				rec.IDM = 1
				if busy {
					rec.IDM = 2
				}
			}
		}
		if win != nil {
			rec.Actual = ms(win.ttfb)
			rec.Winner = paths[win.i].key
		} else {
			rec.Actual = -1
		}
		if ttfb[0] > 0 {
			rec.Smart = ms(ttfb[0])
		}
		r.record(site, rec, ttfb[0])
	}
	if win == nil {
		finish()
		return
	}
	// Cap limits the handshake, not the lifetime of an established tunnel.
	// Detach only the winner from the race timer. Shutdown must still unblock
	// both copy directions, including when the browser is idle.
	win.pc.stopClose()
	win.pc.stopClose = context.AfterFunc(ctx, win.pc.closeUnderlying)
	_ = win.pc.SetReadDeadline(time.Time{})
	// 输了的几路：继续等到它们回应（或到时间）再关掉——这样才知道「只用 Smart」会怎样
	go func(pending int) {
		for ; pending > 0; pending-- {
			res := <-results
			outcome(res)
			if res.err == nil {
				ttfb[res.i] = res.ttfb
			}
			if res.pc != nil {
				res.pc.Close()
			}
		}
		finish()
	}(pending)
	defer win.pc.Close()
	if useDirect && paths[win.i].key == KeyDirect {
		// 直连先回应：看浏览器是不是马上放弃了（证书不对时浏览器只回一个告警就关掉）
		cr := &countReader{r: cbr}
		pipe(c, cr, win.pc, win.first)
		if time.Since(start) < 3*time.Second && cr.n < 200 {
			r.Direct.Result(site, 0, false, false, true)
		}
		return
	}
	pipe(c, cbr, win.pc, win.first)
}

type countReader struct {
	r io.Reader
	n int64
}

func (c *countReader) Read(b []byte) (int, error) {
	n, err := c.r.Read(b)
	c.n += int64(n)
	return n, err
}

// forwardPlain：没经过 CONNECT 的普通 HTTP 请求（例如内核测这个入口还活着没有），经过 Smart 那一路转发。
func (r *Racer) forwardPlain(ctx context.Context, c net.Conn, req *http.Request) {
	pu := "http://127.0.0.1:" + strconv.Itoa(r.cfg.PathPorts[0])
	u, _ := url.Parse(pu)
	tr := &http.Transport{Proxy: http.ProxyURL(u), DisableKeepAlives: true}
	defer tr.CloseIdleConnections()
	req.RequestURI = ""
	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	resp, err := tr.RoundTrip(req.WithContext(cctx))
	if err != nil {
		_, _ = io.WriteString(c, "HTTP/1.1 502 Bad Gateway\r\nContent-Length: 0\r\n\r\n")
		return
	}
	defer resp.Body.Close()
	resp.Close = true
	_ = resp.Write(c)
}

var debugRace = os.Getenv("RM_DEBUG_RACE") != ""

func ms(d time.Duration) float64 { return float64(d) / float64(time.Millisecond) }

func (r *Racer) record(site string, rec raceRec, smart time.Duration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.recs = append(r.recs, rec)
	if len(r.recs) > 40000 {
		r.prune()
	}
	r.dirty = true
	if rec.Arm == "base" {
		return
	}
	s := smart
	if s == 0 {
		s = r.cfg.Cap
	}
	r.ring = append(r.ring, ms(s))
	if len(r.ring) > 300 {
		r.ring = r.ring[len(r.ring)-300:]
	}
	st := r.sites[site]
	if st == nil {
		st = &raceSite{}
		r.sites[site] = st
	}
	w := 0.0
	if rec.Winner != "" && rec.Winner != KeyDirect {
		w = 1
	}
	if st.N == 0 {
		st.Win = w
	} else {
		st.Win = 0.7*st.Win + 0.3*w
	}
	st.N++
	st.Last = rec.At
}

// Report：体检报告（写进 status.txt 最前面）。
func (r *Racer) Report() string {
	r.mu.Lock()
	r.prune()
	recs := append([]raceRec(nil), r.recs...)
	r.mu.Unlock()
	var b strings.Builder
	b.WriteString(evaluateRace(recs, r.now(), r.cfg) + "\r\n")
	b.WriteString(r.imageReport())
	hours := r.cfg.Keep.Hours()
	noBackup := len(r.pathsSmartFirst()) == 1
	if len(recs) < 30 {
		fmt.Fprintf(&b, "网页体检：过去 %.0f 小时网页连接还太少（%d 条），用一会儿再看。\r\n", hours, len(recs))
		if noBackup {
			b.WriteString("  替补节点目前未就绪；直连仍可能参与，历史状态可能不同。\r\n")
		}
		return b.String()
	}
	slow := ms(r.cfg.SlowMark)
	var actual, smart []float64
	actualSlow, smartSlow, smartDead, raced, backupWin, directWin := 0, 0, 0, 0, 0, 0
	wins := map[string]int{}
	var busyA, idleA, eveAll, otherAll []float64
	for _, x := range recs {
		a, s := x.Actual, x.Smart
		if a < 0 {
			a = ms(r.cfg.Cap)
		}
		if s < 0 {
			s = ms(r.cfg.Cap)
			smartDead++
		}
		actual = append(actual, a)
		smart = append(smart, s)
		if a >= slow {
			actualSlow++
		}
		if s >= slow {
			smartSlow++
		}
		if x.Raced {
			raced++
		}
		if x.Winner == KeyDirect {
			directWin++
		} else if x.Winner != "" {
			backupWin++
			wins[x.Winner]++
		}
		switch x.IDM {
		case 2:
			busyA = append(busyA, a)
		case 1:
			idleA = append(idleA, a)
		}
		if h := x.At.Local().Hour(); h >= 19 {
			eveAll = append(eveAll, a)
		} else {
			otherAll = append(otherAll, a)
		}
	}
	n := len(recs)
	sec := func(v float64) string { return fmt.Sprintf("%.1f 秒", v/1000) }
	fmt.Fprintf(&b, "网页体检（过去 %.0f 小时，%d 条普通竞速入口 TLS 连接；握手首次回应，不代表整页或视频）\r\n", hours, n)
	fmt.Fprintf(&b, "  现在实际：一半在 %s内，90%% 在 %s内；超过 %s的 %d 条（%.1f%%）\r\n",
		sec(percentile(actual, 0.5)), sec(percentile(actual, 0.9)), sec(slow), actualSlow, pct(actualSlow, n))
	fmt.Fprintf(&b, "  同批连接的 Smart 路径：一半在 %s内，90%% 在 %s内；超过 %s的 %d 条（%.1f%%），其中无有效回应 %d 条（失败或超时按上限计）\r\n",
		sec(percentile(smart, 0.5)), sec(percentile(smart, 0.9)), sec(slow), smartSlow, pct(smartSlow, n), smartDead)
	if directWin > 0 {
		fmt.Fprintf(&b, "  直连先回应的 %.0f%%（%d 条；占全部体检连接的比例，不是可直连连接的胜率）\r\n", pct(directWin, n), directWin)
	}
	fmt.Fprintf(&b, "  叫了替补的 %.0f%%，替补先回应的 %.0f%%", pct(raced, n), pct(backupWin, n))
	if len(wins) > 0 {
		type kv struct {
			k string
			v int
		}
		var ws []kv
		for k, v := range wins {
			ws = append(ws, kv{k, v})
		}
		sort.Slice(ws, func(i, j int) bool { return ws[i].v > ws[j].v })
		var parts []string
		for i, x := range ws {
			if i >= 3 {
				break
			}
			parts = append(parts, fmt.Sprintf("%s %d 次", x.k, x.v))
		}
		fmt.Fprintf(&b, "（%s）", strings.Join(parts, "、"))
	}
	if noBackup {
		b.WriteString("\r\n  替补节点目前未就绪；直连仍可能参与，历史状态可能不同。")
	}
	b.WriteString("\r\n  这些数字不是完整页面加载时间；未覆盖的视频、其他协议及其他规则未知。对比可能受资源竞争影响，不能确定原因。\r\n")
	// 第 18 版：卡住的网页集中在什么时候——IDM 下载时？晚上？用来分清「IDM 抢了网速」和「晚高峰」。
	slowPct := func(xs []float64) float64 {
		k := 0
		for _, v := range xs {
			if v >= slow {
				k++
			}
		}
		return pct(k, len(xs))
	}
	if len(busyA) >= 30 && len(idleA) >= 30 {
		fmt.Fprintf(&b, "    - IDM 在下载时：%d 条网页连接，超过 %s的 %.1f%%，90%% 在 %s内；IDM 没在下载时：%d 条，%.1f%%，%s。\r\n",
			len(busyA), sec(slow), slowPct(busyA), sec(percentile(busyA, 0.9)), len(idleA), slowPct(idleA), sec(percentile(idleA, 0.9)))
	}
	if len(eveAll) >= 30 && len(otherAll) >= 30 {
		fmt.Fprintf(&b, "    - 晚上 7 点以后：%d 条，超过 %s的 %.1f%%；其他时间：%d 条，%.1f%%。\r\n",
			len(eveAll), sec(slow), slowPct(eveAll), len(otherAll), slowPct(otherAll))
	}
	return b.String()
}

func pct(a, n int) float64 {
	if n == 0 {
		return 0
	}
	return 100 * float64(a) / float64(n)
}

// nodeOutcomes：替补节点在真实网页上的表现（第 10 版）。内核每 15 分钟一起测全部节点的延迟，
// 数字普遍偏大、也不稳定；这里记的是这个节点实际帮你打开网页时，从出发到网站第一次回应用了多久。
func (r *Racer) nodeOutcomes(paths []racePath, own []time.Duration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for i, p := range paths {
		if p.key == "" || p.key == KeyDirect || own[i] == 0 {
			continue
		}
		v := ms(own[i])
		if own[i] < 0 {
			v = 5000 // 失败或卡住
		}
		n := r.nodes[p.key]
		if n == nil {
			n = &raceNode{}
			r.nodes[p.key] = n
		}
		if n.N == 0 {
			n.Ms = v
		} else {
			n.Ms = 0.8*n.Ms + 0.2*v
		}
		n.N++
		n.Last = r.now()
		r.dirty = true
	}
}

// NodeLatency：这个节点最近 6 小时在真实网页上的平均回应时间（毫秒）和次数；没有就返回 0, 0。
func (r *Racer) NodeLatency(name string) (float64, int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := r.nodes[name]
	if n == nil {
		return 0, 0
	}
	age := r.now().Sub(n.Last)
	if age < 0 || age > 6*time.Hour {
		return 0, 0
	}
	return n.Ms, n.N
}
