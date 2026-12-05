package main

// 「能连上」优先（第 7 版起）。
//
// 第 6 版把学到的图片站、视频站交给「均衡优选 / 大流量优选」里固定的一个节点。
// 问题：Smart 会按网站记住「这个节点连这个网站会卡」，固定节点不会。
// 典型情况：很多节点是 Cloudflare Workers 搭的，它们连不上本身托管在 Cloudflare 上的网站（连接建立了，但一直没有回应），
// 网页上表现就是「一直在加载」。
//
// 这里每 2 秒看一次走这两档的连接：
//   - 发了请求、8 秒还一个字节都没收到，或者没收到任何回应就断了 → 记一次「卡住」；
//   - 收到了正常回应 → 记一次「正常」。
// 同一个网站 3 分钟内卡住 2 次（且没有正常过）或卡住 3 次 → 马上把它交还给 Smart（移出列表），
//   并关掉它卡住的连接，让浏览器立刻重试（重试的连接就走 Smart 了）；之后 1 天内不再归档，再犯就 2 天、4 天……最多 14 天。
// 同一个节点 10 分钟内让 2 个不同网站卡住、或卡住 4 次 → 6 小时内不放进这两档（测速助手换下一个节点）。
// 如果同一时间走 Smart 的连接也大量卡住，说明是整个网络的问题（不是节点挑错了），这时不记。

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

type GuardConfig struct {
	Poll       time.Duration // 多久看一次连接
	StallAfter time.Duration // 发了请求后多久还没回应算卡住
	SiteWindow time.Duration // 网站卡住次数的统计窗口
	NodeWindow time.Duration // 节点卡住次数的统计窗口
	BanFor     time.Duration // 节点不放进分档的时长
	AvoidBase  time.Duration // 网站交还给 Smart 后，多久内不再归档（再犯翻倍）
	AvoidMax   time.Duration
}

func DefaultGuardConfig() GuardConfig {
	return GuardConfig{Poll: 2 * time.Second, StallAfter: 8 * time.Second, SiteWindow: 3 * time.Minute, NodeWindow: 10 * time.Minute,
		BanFor: 6 * time.Hour, AvoidBase: 24 * time.Hour, AvoidMax: 14 * 24 * time.Hour}
}

const (
	replyBytes = 200  // 收到不到这么多就算「没回应」
	okBytes    = 1024 // 收到这么多算正常
)

type connTrack struct {
	key, node string
	tier      bool
	first     time.Time
	up, down  int64
	judged    bool
}

type gEvent struct {
	at   time.Time
	ok   bool
	key  string
	node string
	id   string
}

type avoidRec struct {
	Until   time.Time `json:"until"`
	Strikes int       `json:"strikes"`
}

func tierChain(chains []string) bool {
	for _, c := range chains {
		for _, t := range Tiers {
			if c == t.Group {
				return true
			}
		}
	}
	return false
}

func (h *Heavy) guardPath() string { return filepath.Join(h.dir, "guard.json") }

func (h *Heavy) loadGuard() {
	if b, err := os.ReadFile(h.guardPath()); err == nil {
		_ = json.Unmarshal(b, &h.avoid)
	}
	if h.avoid == nil {
		h.avoid = map[string]*avoidRec{}
	}
}

func (h *Heavy) saveGuardLocked() []byte {
	b, _ := json.MarshalIndent(h.avoid, "", " ")
	return b
}

func (h *Heavy) avoided(key string, now time.Time) bool {
	a := h.avoid[key]
	return a != nil && now.Before(a.Until)
}

// guardObserve：在 h.mu 里调用。返回列表有没有变、要拉黑的节点、要关掉的连接。
func (h *Heavy) guardObserve(conns []ConnInfo, now time.Time) (changed bool, bans []string, kill []string) {
	g := h.gcfg
	seen := make(map[string]bool, len(conns))
	var fresh []gEvent
	nonTierStalled := 0
	for _, c := range conns {
		seen[c.ID] = true
		if skipConn(c) || strings.EqualFold(c.Metadata.Network, "udp") {
			continue // UDP（QUIC）失败时浏览器会马上改用 TCP，用户感觉不到，不算
		}
		tier := tierChain(c.Chains)
		t := h.tracks[c.ID]
		if t == nil {
			host := c.Metadata.Host
			if host == "" {
				host = c.Metadata.SniffHost
			}
			first := c.Start()
			if first.IsZero() || first.After(now) {
				first = now
			}
			node := ""
			if len(c.Chains) > 0 {
				node = c.Chains[0]
			}
			t = &connTrack{key: heavyKey(host), node: node, tier: tier, first: first}
			h.tracks[c.ID] = t
		}
		t.up, t.down = c.Upload, c.Download
		if t.judged {
			continue
		}
		switch {
		case t.down >= okBytes:
			t.judged = true
			if t.tier {
				fresh = append(fresh, gEvent{at: now, ok: true, key: t.key, node: t.node, id: c.ID})
			}
		case t.up > 0 && t.down < replyBytes && now.Sub(t.first) >= g.StallAfter:
			t.judged = true
			if t.tier {
				fresh = append(fresh, gEvent{at: now, key: t.key, node: t.node, id: c.ID})
			} else {
				nonTierStalled++
			}
		}
	}
	// 已经断开的连接：发了请求却没收到任何回应就断了 = 卡住（其实是被对面掐断）
	for id, t := range h.tracks {
		if seen[id] {
			continue
		}
		delete(h.tracks, id)
		if t.judged || !t.tier {
			continue
		}
		if t.up > 0 && t.down < replyBytes {
			fresh = append(fresh, gEvent{at: now, key: t.key, node: t.node})
		} else if t.down >= replyBytes {
			fresh = append(fresh, gEvent{at: now, ok: true, key: t.key, node: t.node})
		}
	}
	if nonTierStalled >= 3 { // 走 Smart 的也在卡：整个网络的问题，不怪这两档的节点
		kept := fresh[:0]
		for _, ev := range fresh {
			if ev.ok {
				kept = append(kept, ev)
			}
		}
		fresh = kept
	}
	for _, ev := range fresh {
		if ev.key != "" {
			h.gevents[ev.key] = append(h.gevents[ev.key], ev)
		}
		if !ev.ok && ev.node != "" && !strings.HasPrefix(ev.node, "RM-竞速") { // 经过竞速入口的，卡住时具体是哪个节点不知道
			h.nfails[ev.node] = append(h.nfails[ev.node], ev)
		}
	}
	// 网站：卡住太多 → 交还给 Smart
	for key, evs := range h.gevents {
		kept := evs[:0]
		fails, oks := 0, 0
		for _, ev := range evs {
			if now.Sub(ev.at) <= g.SiteWindow {
				kept = append(kept, ev)
				if ev.ok {
					oks++
				} else {
					fails++
				}
			}
		}
		if len(kept) == 0 {
			delete(h.gevents, key)
			continue
		}
		h.gevents[key] = kept
		if !(fails >= 3 || fails >= 2 && oks == 0) {
			continue
		}
		var nodes []string
		for _, ev := range kept {
			if !ev.ok {
				nodes = appendUniq(nodes, ev.node)
				if ev.id != "" {
					kill = append(kill, ev.id)
				}
			}
		}
		delete(h.gevents, key)
		a := h.avoid[key]
		if a == nil {
			a = &avoidRec{}
			h.avoid[key] = a
		}
		a.Strikes++
		d := g.AvoidBase
		for i := 1; i < a.Strikes && d < g.AvoidMax; i++ {
			d *= 2
		}
		if d > g.AvoidMax {
			d = g.AvoidMax
		}
		a.Until = now.Add(d)
		h.guardDirty = true
		if s, ok := h.sites[key]; ok {
			delete(h.sites, key)
			h.markChanged(s.class())
			h.dirty = true
			changed = true
			h.logf("%s 经过 %s 连不上（卡住 %d 次）→ 马上交还给 Smart，%s内不再归档", key, strings.Join(nodes, "、"), fails, dayLabel(d))
		}
	}
	// 节点：让好几个网站卡住 → 一段时间内不放进分档
	for node, evs := range h.nfails {
		kept := evs[:0]
		sites := map[string]bool{}
		for _, ev := range evs {
			if now.Sub(ev.at) <= g.NodeWindow {
				kept = append(kept, ev)
				sites[ev.key] = true
			}
		}
		if len(kept) == 0 {
			delete(h.nfails, node)
			continue
		}
		h.nfails[node] = kept
		if len(sites) >= 2 || len(kept) >= 4 {
			if until, ok := h.banned[node]; !ok || now.After(until) {
				h.banned[node] = now.Add(g.BanFor)
				bans = append(bans, node)
				h.logf("节点 %s 经常卡住（10 分钟内 %d 个网站、%d 次）→ %s内不放进均衡/大流量优选", node, len(sites), len(kept), dayLabel(g.BanFor))
				for _, ev := range kept {
					if ev.id != "" {
						kill = append(kill, ev.id)
					}
				}
			}
			delete(h.nfails, node)
		}
	}
	for k, a := range h.avoid {
		if now.After(a.Until.Add(30 * 24 * time.Hour)) { // 很久没再犯：忘掉
			delete(h.avoid, k)
			h.guardDirty = true
		}
	}
	sort.Strings(kill)
	return changed, bans, uniqSorted(kill)
}

func appendUniq(s []string, v string) []string {
	for _, x := range s {
		if x == v {
			return s
		}
	}
	return append(s, v)
}

func uniqSorted(s []string) []string {
	out := s[:0]
	for i, v := range s {
		if i == 0 || v != s[i-1] {
			out = append(out, v)
		}
	}
	return out
}

func dayLabel(d time.Duration) string {
	if d >= 24*time.Hour {
		return strconv.Itoa(int(d.Hours()/24)) + " 天"
	}
	return strconv.Itoa(int(d.Hours())) + " 小时"
}
