package main

// 浏览器用的节点：吞吐量 + 延迟一起看。
//
// 下载（IDM）只看吞吐量，用「测速第1名 / RM-第2名 / RM-第3名」。
// 浏览器（网页、视频）既要快开，也不能卡：
//   1. 先用吞吐量过一道门槛：下载速度够用（不低于 BrowseFloorMin，且不低于最快节点的 BrowseFloorFrac，
//      但门槛最高只到 BrowseFloorMax，免得最快节点特别快时把正常节点都挡在外面）。
//   2. 延迟也有上限：不超过「最低延迟 × 2」和「最低延迟 + 150 ms」里较大的那个——下载再快，
//      延迟高的节点开网页也慢（v10 的教训）。
//   3. 都合格的，按实测延迟从低到高排；同一个订阅源最多占 BrowsePerProvider 个位置，
//      免得一个订阅源出问题时 6 个位置全军覆没。
//   4. 把选出来的节点填进「RM-浏览1…6」。覆写里的「浏览优选」是一个 Smart 分组，成员是这 6 个位置
//      加上 SMART-NEXUS：每个网站具体用哪个，仍由 Smart 按它自己的经验决定；6 个都不行的网站，
//      Smart 会改用 SMART-NEXUS（全部节点）。
// 已经在位置上的节点有 15% 的延迟优惠，避免排名小幅波动就换来换去（Smart 的经验是按位置记的）。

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

const GroupBrowse = "浏览优选"

var BrowseSlots = []string{"RM-浏览1", "RM-浏览2", "RM-浏览3", "RM-浏览4", "RM-浏览5", "RM-浏览6"}

// latProbe：经过测速入口（此时 RM-测速 已切到要测的节点），用全新连接访问 2 次很小的网址，
// 量「开一个新连接、拿到第一个回应要多久」——这正是打开网页时的等待。不经过内核的 delay 接口，
// 所以不会改动节点的「可用」状态，也能测订阅源里的节点。
// 返回 true 表示安全监控要求让路；被取消或不可信的结果不改变节点记录。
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
			resp.Body.Close()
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

func (e *Engine) browseFloor(nodes []string) float64 {
	best := 0.0
	for _, n := range nodes {
		best = math.Max(best, e.Score(n))
	}
	f := math.Max(e.cfg.BrowseFloorMin, best*e.cfg.BrowseFloorFrac)
	return math.Min(f, e.cfg.BrowseFloorMax)
}

// latOf：浏览器排名用的延迟（毫秒）。0 = 没有可用的数据。
func (e *Engine) latOf(n string) float64 {
	ns := e.st.Nodes[n]
	if ns == nil {
		return 0
	}
	if ns.LatMs > 0 && ns.LatFails < 2 {
		return ns.LatMs
	}
	if ns.LatFails >= 2 && ns.LatMs > 0 {
		return 0 // 以前量得出、现在连续量不出：这个节点开网页有问题
	}
	return ns.TTFBMs // 从来量不出延迟（例如测延迟的网址被挡）：用测速时的首字节时间代替
}

// chooseBrowse：返回每个浏览位置应该放的节点（""= 交还给 Smart）。
func (e *Engine) chooseBrowse(v *groupsView) []string {
	slots := e.browseSlots(v)
	if len(slots) == 0 {
		return nil
	}
	floor := e.browseFloor(v.nodes)
	current := map[string]bool{}
	for _, g := range slots {
		if n := v.topNow[g]; n != "" && n != v.fallback {
			current[n] = true
		}
	}
	type cand struct {
		name string
		eff  float64
	}
	bestLat := 0.0
	for _, n := range v.nodes {
		if l := e.latOf(n); v.alive[n] && e.Score(n) >= floor && l > 0 && (bestLat == 0 || l < bestLat) {
			bestLat = l
		}
	}
	latCap := math.Max(bestLat*2, bestLat+150)
	var cs []cand
	for _, n := range v.nodes {
		if !v.alive[n] || e.Score(n) < floor || e.latOf(n) == 0 || e.latOf(n) > latCap {
			continue
		}
		eff := e.latOf(n)
		if current[n] {
			eff *= 0.85
		}
		cs = append(cs, cand{n, eff})
	}
	sort.SliceStable(cs, func(i, j int) bool {
		if cs[i].eff != cs[j].eff {
			return cs[i].eff < cs[j].eff
		}
		return e.Score(cs[i].name) > e.Score(cs[j].name)
	})
	perProv := map[string]int{}
	var chosen []string
	for _, c := range cs {
		if len(chosen) >= len(slots) {
			break
		}
		prov := v.provider[c.name]
		if prov == "" {
			prov = "(配置里的节点)"
		}
		if perProv[prov] >= e.cfg.BrowsePerProvider {
			continue
		}
		perProv[prov]++
		chosen = append(chosen, c.name)
	}
	// 尽量不动已经在位置上的节点
	want := make([]string, len(slots))
	inChosen := map[string]bool{}
	for _, n := range chosen {
		inChosen[n] = true
	}
	placed := map[string]bool{}
	for i, g := range slots {
		if n := v.topNow[g]; inChosen[n] && !placed[n] {
			want[i] = n
			placed[n] = true
		}
	}
	k := 0
	for i := range want {
		if want[i] != "" {
			continue
		}
		for k < len(chosen) && placed[chosen[k]] {
			k++
		}
		if k < len(chosen) {
			want[i] = chosen[k]
			placed[chosen[k]] = true
		}
	}
	return want
}

func (e *Engine) browseSlots(v *groupsView) []string {
	var s []string
	for _, g := range BrowseSlots {
		if _, ok := v.topAll[g]; ok {
			s = append(s, g)
		}
	}
	return s
}

// steerBrowse：填好浏览位置；第一次填好时，把原来选着 SMART-NEXUS 的分组（通常是 PROXY）切到「浏览优选」。
func (e *Engine) steerBrowse(v *groupsView) error {
	slots := e.browseSlots(v)
	if len(slots) == 0 {
		return nil
	}
	var ctl *Ctl
	want := e.chooseBrowse(v)
	filled := 0
	for i, g := range slots {
		target := want[i]
		if target == "" {
			target = v.fallback
		} else {
			filled++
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
		if target != v.fallback {
			e.logf("%s → %s（延迟 %.0f ms，下载 %.1f Mbps）", g, target, e.latOf(target), e.Score(target))
		}
	}
	e.st.Browse = want
	// 第 4 版起不再自动把 PROXY 切到「浏览优选」：实际用下来，浏览器还是交给 Smart（它有几周的按网站经验）更好。
	// 用户想试可以自己在 PROXY 里点「浏览优选」；卸载时会切回 SMART-NEXUS。
	_ = filled
	return nil
}

func (e *Engine) resetBrowse(v *groupsView) {
	ctl := e.controller()
	if ctl == nil {
		return
	}
	for _, g := range e.browseSlots(v) {
		if v.topNow[g] != v.fallback && v.topAll[g][v.fallback] {
			_ = ctl.Select(g, v.fallback)
		}
	}
	for g, info := range v.selectors {
		if info.now == GroupBrowse && info.has[v.fallback] {
			_ = ctl.Select(g, v.fallback)
		}
	}
	e.st.BrowseOn = false
}
