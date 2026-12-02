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
	"fmt"
	"math"
	"sort"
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
	if d := v.delay[n]; d > 0 {
		return float64(d)
	}
	return e.latOf(n)
}

// cost：预计等多久（秒）。不知道或节点不可用时返回 +Inf。
func (e *Engine) cost(v *groupsView, n string, bytes float64) float64 {
	if !v.alive[n] {
		return math.Inf(1)
	}
	l, mbps := e.latFor(v, n), e.Score(n)
	if l <= 0 || mbps <= 0 {
		return math.Inf(1)
	}
	return l/1000 + bytes*8/(mbps*1e6)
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
		if c := e.cost(v, n, t.Bytes); !math.IsInf(c, 1) {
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
		if c := e.cost(v, cur[0], t.Bytes); !math.IsInf(c, 1) && c <= cs[0].c*1.15 {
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
			if err := e.ctl.Select(g, target); err != nil {
				return err
			}
			v.topNow[g] = target
			if target != v.fallback {
				e.logf("%s → %s（延迟 %.0f ms，下载 %.1f Mbps，%s 预计 %.1f 秒）", g, target, e.latFor(v, target), e.Score(target),
					sizeLabel(t.Bytes), e.cost(v, target, t.Bytes))
			}
		}
		e.st.Tiers[t.Group] = want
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
			if i < len(want) && want[i] != "" && v.topNow[g] != want[i] {
				return true
			}
		}
	}
	return false
}

func (e *Engine) resetTiers(v *groupsView) {
	for _, g := range allTierSlots() {
		if set, ok := v.topAll[g]; ok && v.topNow[g] != v.fallback && set[v.fallback] {
			_ = e.ctl.Select(g, v.fallback)
		}
	}
}

func sizeLabel(b float64) string {
	if b >= 1<<20 {
		return fmt.Sprintf("%.0f MB", b/(1<<20))
	}
	return fmt.Sprintf("%.0f KB", b/(1<<10))
}
