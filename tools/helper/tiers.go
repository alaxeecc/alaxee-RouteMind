package main

// 按「预计等多久」选节点（第 6 版起）。
//
// 以前要么只看下载速度（大流量），要么只看延迟（Smart）。两种都偏激：
// 图片网站既要快开，也不能用下载太慢的节点；看视频要速度，但延迟两三秒的节点拖动进度条也难受。
//
// 现在统一用一个公式：拿一份「这类网站典型大小」的内容，经过这个节点要等多久：
//
//	预计时间 = 新连接延迟 + 典型大小 ÷ 下载速度
//
// 典型大小小，延迟占大头，自然挑连得快的；典型大小大，速度占大头，自然挑跑得快的；中间的两头兼顾。
// 例如 1 MB：延迟 0.5 秒、10 Mbps 的节点要 1.3 秒；延迟 1.5 秒、100 Mbps 的要 1.6 秒 → 选前者。
// 16 MB：前者要 13.9 秒，后者 2.8 秒 → 选后者；如果还有延迟 0.6 秒、60 Mbps 的，只要 2.8 秒，同样快、但开得更快。
//
// 延迟用内核自己的测速结果（关掉 1-RTT 后就是完整的新连接耗时，每 15 分钟测一次全部节点），
// 没有时用助手自己量的；下载速度用助手实测的。
// 网站属于哪一档，由 heavy.go 按实际下载量自动判断；普通网页不归档，继续交给 Smart（它按网站积累经验，出错、卡死、丢包时会换节点）。

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"sort"
	"time"
)

type Tier struct {
	Group string   // 覆写里的分组
	Slots []string // 助手填的位置（按顺序：第 1 个坏了用第 2 个……）
	Bytes float64  // 这一档的典型大小
	Class string   // heavy.go 里的网站类别
}

var Tiers = []Tier{
	{Group: "均衡优选", Slots: []string{"RM-均衡1", "RM-均衡2", "RM-均衡3"}, Bytes: 1 << 20, Class: ClassMedium},
	{Group: "大流量优选", Slots: []string{"RM-大流量1", "RM-大流量2", "RM-大流量3"}, Bytes: 16 << 20, Class: ClassHeavy},
}

func allTierSlots() []string {
	var s []string
	for _, t := range Tiers {
		s = append(s, t.Slots...)
	}
	return s
}

// latFor：新连接延迟（毫秒）。优先用内核的测速结果，其次用助手自己量的。0 = 不知道。
func (e *Engine) latFor(v *groupsView, n string) float64 {
	// 第 10 版：当过替补的节点，用它在真实网页上的回应时间（最准）；
	// 其他节点用内核延迟 × 换算比例（同一批节点「真实回应 ÷ 内核延迟」的中位数），两种数字才能放在一起比。
	if e.raceLat != nil {
		if ms, cnt := e.raceLat(n); cnt >= raceTrustN {
			return ms
		}
	}
	if d := v.delay[n]; d > 0 {
		return float64(d) * e.raceScale(v)
	}
	return e.latOf(n)
}

const raceTrustN = 5

// raceScale：真实网页回应时间 ÷ 内核延迟 的中位数（至少 2 个节点两种数据都有才算，否则 1）。
func (e *Engine) raceScale(v *groupsView) float64 {
	if e.raceLat == nil {
		return 1
	}
	var xs []float64
	for _, n := range v.nodes {
		if ms, cnt := e.raceLat(n); cnt >= raceTrustN && v.delay[n] > 0 {
			xs = append(xs, ms/float64(v.delay[n]))
		}
	}
	if len(xs) < 2 {
		return 1
	}
	sort.Float64s(xs)
	k := xs[len(xs)/2]
	return math.Max(0.1, math.Min(1.5, k))
}

// cost：预计等多久（秒）。不知道或节点不可用时返回 +Inf。
func (e *Engine) cost(v *groupsView, n string, bytes float64) float64 {
	if !v.alive[n] || e.isBanned(n) {
		return math.Inf(1)
	}
	if cfSuspect(e.st.Nodes[n]) {
		return math.Inf(1) // 连不上 Cloudflare 上的网站：放进分档会让很多网站一直转圈
	}
	l, mbps := e.latFor(v, n), e.Score(n)
	if l <= 0 || mbps <= 0 {
		return math.Inf(1)
	}
	return l/1000 + bytes*8/(mbps*1e6)
}

// costFor：这一档用的预计时间。均衡档（1 MB，延迟占大头）里还没测过下载速度的节点，
// 先按「已测节点的中位速度」（一个都没测过时 10 Mbps）估——这样刚装好、还没等到空闲测速时，
// 均衡优选和网页竞速的替补也能先按延迟挑出来，不用一直交给 Smart（第 9 版）。大流量档必须有实测速度。
func (e *Engine) costFor(v *groupsView, n string, t Tier) float64 {
	if t.Class != ClassMedium && e.isDLBanned(n) {
		return math.Inf(1) // 大流量档：下载中途会掉速的节点不用（看视频也是长时间大流量）
	}
	if t.Class != ClassMedium && e.isRaceBackup(n) {
		// 第 19 版：网页竞速的替补不接大流量。12-09 晚上大流量优选和替补都是 VPS-B（7.9 Mbps），
		// 视频之类把它占满，替补就救不了卡住的网页（「Smart 和替补都慢」从 0.2% 升到 2.3%）。
		// 没有别的能用的节点时，大流量网站交还给 Smart（装助手之前就是这样）。
		return math.Inf(1)
	}
	if t.Class != ClassMedium || e.Score(n) > 0 {
		return e.cost(v, n, t.Bytes)
	}
	if !v.alive[n] || e.isBanned(n) {
		return math.Inf(1)
	}
	if ns := e.st.Nodes[n]; cfSuspect(ns) || (ns != nil && ns.Fails >= 2) {
		return math.Inf(1)
	}
	l := e.latFor(v, n)
	if l <= 0 {
		return math.Inf(1)
	}
	return l/1000 + t.Bytes*8/(e.guessMbps(v)*1e6)
}

// isRaceBackup：网页竞速现在用的替补（均衡优选的前两名）。
func (e *Engine) isRaceBackup(n string) bool {
	for i, x := range e.st.Tiers[Tiers[0].Group] {
		if i < 2 && x != "" && x == n {
			return true
		}
	}
	return false
}

func (e *Engine) guessMbps(v *groupsView) float64 {
	var xs []float64
	for _, n := range v.nodes {
		if s := e.Score(n); s > 0 {
			xs = append(xs, s)
		}
	}
	if len(xs) < 3 { // 测出来的太少，中位数不可靠
		return 10
	}
	sort.Float64s(xs)
	return xs[len(xs)/2]
}

// chooseTier：这一档的位置各放哪个节点（""= 交还给 Smart）。
// 第 1 位有防抖：现任比新的最佳慢不到 15%，就不换（避免数据小幅波动就换来换去）。
func (e *Engine) chooseTier(v *groupsView, t Tier, cur []string) []string {
	type cand struct {
		name string
		c    float64
	}
	var cs []cand
	for _, n := range v.nodes {
		if c := e.costFor(v, n, t); !math.IsInf(c, 1) {
			cs = append(cs, cand{n, c})
		}
	}
	sort.SliceStable(cs, func(i, j int) bool { return cs[i].c < cs[j].c })
	want := make([]string, len(t.Slots))
	if len(cs) == 0 {
		return want
	}
	want[0] = cs[0].name
	if len(cur) > 0 && cur[0] != "" && cur[0] != cs[0].name {
		if c := e.costFor(v, cur[0], t); !math.IsInf(c, 1) && c <= cs[0].c*1.15 {
			want[0] = cur[0]
		}
	}
	used := map[string]bool{want[0]: true}
	j := 1
	for _, c := range cs {
		if j >= len(want) {
			break
		}
		if !used[c.name] {
			want[j] = c.name
			used[c.name] = true
			j++
		}
	}
	return want
}

func (e *Engine) steerTiers(v *groupsView) error {
	var ctl *Ctl
	if e.st.Tiers == nil {
		e.st.Tiers = map[string][]string{}
	}
	for _, t := range Tiers {
		if _, ok := v.topAll[t.Slots[0]]; !ok {
			continue // 覆写还不是 v16
		}
		want := e.chooseTier(v, t, e.st.Tiers[t.Group])
		for i, g := range t.Slots {
			target := want[i]
			if target == "" {
				target = v.fallback
			}
			if !v.topAll[g][target] || v.topNow[g] == target {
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
			v.topNow[g] = target
			if target != v.fallback && e.Score(target) <= 0 {
				e.logf("%s → %s（延迟 %.0f ms，下载速度还没测，%s 预计约 %.1f 秒）", g, target, e.latFor(v, target), sizeLabel(t.Bytes), e.costFor(v, target, t))
			} else if target != v.fallback {
				e.logf("%s → %s（延迟 %.0f ms，下载 %.1f Mbps，%s 预计 %.1f 秒）", g, target, e.latFor(v, target), e.Score(target),
					sizeLabel(t.Bytes), e.costFor(v, target, t))
			}
		}
		e.st.Tiers[t.Group] = want
		if t.Class == ClassMedium {
			b := make([]string, 2)
			for i := range b {
				if i < len(want) && want[i] != "" && v.topNow[t.Slots[i]] == want[i] {
					b[i] = want[i]
				}
			}
			e.raceBackups.Store(b)
		}
	}
	return nil
}

func (e *Engine) tiersDrifted(v *groupsView) bool {
	for _, t := range Tiers {
		want := e.st.Tiers[t.Group]
		for i, g := range t.Slots {
			if _, ok := v.topAll[g]; !ok {
				break
			}
			if i < len(want) && want[i] != "" && (v.topNow[g] != want[i] || !v.alive[want[i]]) {
				return true
			}
		}
	}
	return false
}

func (e *Engine) resetTiers(v *groupsView) {
	ctl := e.controller()
	if ctl == nil {
		return
	}
	for _, g := range allTierSlots() {
		if set, ok := v.topAll[g]; ok && v.topNow[g] != v.fallback && set[v.fallback] {
			_ = ctl.Select(g, v.fallback)
		}
	}
}

func sizeLabel(b float64) string {
	if b >= 1<<20 {
		return fmt.Sprintf("%.0f MB", b/(1<<20))
	}
	return fmt.Sprintf("%.0f KB", b/(1<<10))
}

// BanNode：guard.go 发现这个节点经常让网站卡住：到 until 之前不放进分档，并尽快重新挑。
func (e *Engine) BanNode(n string, until time.Time) {
	e.banMu.Lock()
	if e.banned == nil {
		e.banned = map[string]time.Time{}
	}
	e.banned[n] = until
	e.banMu.Unlock()
	select {
	case e.wakeCh() <- struct{}{}:
	default:
	}
}

// DLBan：dlwatch.go 发现 IDM 下载时这个节点中途掉速：到 until 之前不进下载池和大流量优选，马上重新挑。
func (e *Engine) DLBan(n string, until time.Time) {
	e.banMu.Lock()
	if e.dlBanned == nil {
		e.dlBanned = map[string]time.Time{}
	}
	e.dlBanned[n] = until
	e.banMu.Unlock()
	select {
	case e.wakeCh() <- struct{}{}:
	default:
	}
}

func (e *Engine) isDLBanned(n string) bool {
	e.banMu.Lock()
	defer e.banMu.Unlock()
	until, ok := e.dlBanned[n]
	return ok && e.now().Before(until)
}

// TopHas：下载池现在有没有这个节点。
func (e *Engine) TopHas(n string) bool {
	top, _ := e.topSnap.Load().([]string)
	for _, x := range top {
		if x == n {
			return true
		}
	}
	return false
}

func (e *Engine) topHasDLBanned() bool {
	for _, n := range e.st.Top {
		if n != "" && e.isDLBanned(n) {
			return true
		}
	}
	return false
}

func (e *Engine) isBanned(n string) bool {
	e.banMu.Lock()
	defer e.banMu.Unlock()
	until, ok := e.banned[n]
	return ok && e.now().Before(until)
}

func (e *Engine) wakeCh() chan struct{} {
	e.banMu.Lock()
	defer e.banMu.Unlock()
	if e.wake == nil {
		e.wake = make(chan struct{}, 1)
	}
	return e.wake
}

// tiersHaveBanned：分档里现在有没有被拉黑的节点（有就马上重新挑）。
func (e *Engine) tiersHaveBanned(v *groupsView) bool {
	for _, g := range allTierSlots() {
		if n := v.topNow[g]; n != "" && n != v.fallback && e.isBanned(n) {
			return true
		}
	}
	return false
}

// cfProbe：经过测速入口（RM-测速 已切到这个节点）访问一个托管在 Cloudflare 上的小网址。
// 很多节点是 Cloudflare Workers 搭的，它们常常连不上本身就在 Cloudflare 上的网站（大量网站都是）；
// 这种节点 Smart 会按网站避开，但分档是固定节点，放进去就会让这些网站一直转圈，所以不用。
// 返回 true 表示安全监控要求让路；只在完整且可信时提交结果。
func (e *Engine) cfProbe(ctx context.Context, name string) bool {
	if e.cfg.CFCheckURL == "" {
		return false
	}
	ok, attempted := false, false
	yielded := e.guardedOperation(ctx, func(probeCtx context.Context) {
		pu, _ := url.Parse(fmt.Sprintf("http://127.0.0.1:%d", e.cfg.ProbePort))
		tr := &http.Transport{Proxy: http.ProxyURL(pu), DisableKeepAlives: true}
		defer tr.CloseIdleConnections()
		cl := &http.Client{Transport: tr, Timeout: 8 * time.Second}
		for k := 0; k < 2 && !ok && probeCtx.Err() == nil; k++ {
			req, err := http.NewRequestWithContext(probeCtx, "GET", e.cfg.CFCheckURL, nil)
			if err != nil {
				return
			}
			attempted = true
			resp, err := cl.Do(req)
			if err != nil {
				continue
			}
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
			resp.Body.Close()
			ok = resp.StatusCode < 500
		}
	})
	if yielded || ctx.Err() != nil {
		return true
	}
	if attempted {
		e.noteCF(name, ok)
	}
	return false
}

// noteCF：记下一次 Cloudflare 检查结果；连续 2 次失败才标记成连不上。
func (e *Engine) noteCF(name string, ok bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	ns := e.st.Nodes[name]
	if ns == nil {
		ns = &NodeStat{}
		e.st.Nodes[name] = ns
	}
	ns.CFAt = e.now()
	if ok {
		ns.CFFails = 0
	} else {
		ns.CFFails++
	}
	bad := ns.CFFails >= 2 // 连续 2 次才算（偶尔一次超时不算）
	if ns.CFBad != bad {
		if bad {
			e.logf("  %-28s 连续 2 次连不上 Cloudflare 上的网站 → 不放进均衡/大流量优选", name)
		} else {
			e.logf("  %-28s 又能连上 Cloudflare 上的网站了", name)
		}
	}
	ns.CFBad = bad
}

// cfRecheck：查一个节点；changed =「能不能用」有没有变（变了要重新挑），did = 有没有查。
//  1. 只失败过 1 次的节点：尽快复查，确认是真连不上还是偶尔超时；
//  2. 已确认有问题的节点超过 12 小时后也复查，避免一次短期故障永久封禁；
//  3. 已经放进均衡/大流量优选、但从没查过或超过 12 小时没查的节点：补查。
func (e *Engine) cfRecheck(ctx context.Context, v *groupsView) (changed, did bool) {
	if e.cfg.CFCheckURL == "" {
		return false, false
	}
	pick := e.cfRecheckPick(v)
	ctl := e.controller()
	if pick == "" || ctl == nil || (e.yield && e.userBusy(ctx)) || ctl.Select(GroupProbe, pick) != nil {
		return false, false
	}
	was := false
	if ns := e.st.Nodes[pick]; ns != nil {
		was = ns.CFBad
	}
	if e.cfProbe(ctx, pick) {
		return false, false
	}
	e.mu.Lock()
	now := e.st.Nodes[pick] != nil && e.st.Nodes[pick].CFBad
	e.mu.Unlock()
	return now != was, true
}

// cfSuspect：确认连不上，或者刚失败过 1 次、还没复查——这两种都先不放进分档
// （放进去真连不上的话，那些网站会一直转圈）。复查很快：每分钟最多 3 个，下载快的先查。
func cfSuspect(ns *NodeStat) bool { return ns != nil && (ns.CFBad || ns.CFFails >= 1) }

func (e *Engine) cfRecheckPick(v *groupsView) string {
	pick := ""
	for _, n := range v.nodes {
		if ns := e.st.Nodes[n]; ns != nil && ns.CFFails == 1 && v.alive[n] && (pick == "" || e.Score(n) > e.Score(pick)) {
			pick = n
		}
	}
	if pick != "" {
		return pick
	}
	now := e.now()
	// 已确认失败的节点会被移出分档；仍须定期复查，成功后才有机会重新进入候选。
	for _, n := range v.nodes {
		if ns := e.st.Nodes[n]; ns != nil && (ns.CFBad || ns.CFFails >= 2) && v.alive[n] && cfCheckDue(ns.CFAt, now) {
			return n
		}
	}
	for _, slots := range e.st.Tiers {
		for _, n := range slots {
			if n == "" || !v.alive[n] {
				continue
			}
			if ns := e.st.Nodes[n]; ns == nil || cfCheckDue(ns.CFAt, now) {
				return n
			}
		}
	}
	return ""
}

func cfCheckDue(at, now time.Time) bool {
	return at.IsZero() || at.After(now) || now.Sub(at) > 12*time.Hour
}

// excludedReasons：下载最快的几个节点为什么没进均衡优选（写进 status.txt，方便查原因）。
func (e *Engine) excludedReasons(v *groupsView, rank []string, picked []string) string {
	in := map[string]bool{}
	for _, n := range picked {
		in[n] = true
	}
	cf, ban, dead, nolat, slower := 0, 0, 0, 0, 0
	for i, n := range rank {
		if i >= 10 {
			break
		}
		if in[n] {
			continue
		}
		ns := e.st.Nodes[n]
		switch {
		case !v.alive[n]:
			dead++
		case e.isBanned(n):
			ban++
		case cfSuspect(ns):
			cf++
		case e.latFor(v, n) <= 0:
			nolat++
		default:
			slower++
		}
	}
	if cf+ban+dead+nolat+slower == 0 {
		return ""
	}
	return fmt.Sprintf("下载前 10 名里没进均衡优选的：Cloudflare 网站连不上 %d 个、最近卡住暂停 %d 个、内核判定不可用 %d 个、不知道延迟 %d 个、预计时间不如入选的 %d 个", cf, ban, dead, nolat, slower)
}
