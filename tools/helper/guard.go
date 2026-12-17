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
// 同一时间若多条走 Smart 的连接也卡住，本轮分档连接的失败可能有共同影响因素；保守地不单独归因给分档节点。
// 这只是减少误归因的过滤条件，不足以确认是网络、网站、服务器或某个节点的问题。
// 助手启动或连接快照恢复后，已有连接的累计字节与旧上传不算当前证据；观察到新的上传增量后才开始计时，未知连接不据此关闭。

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
	start     time.Time // raw connection start, used to detect id reuse
	first     time.Time
	up, down  int64
	// freshOnly marks tracks first seen at startup or after a snapshot gap. Their
	// lifetime counters are only a baseline, not evidence of current progress.
	freshOnly  bool
	uploadSeen bool
	freshDown  int64
	judged     bool
}

type gEvent struct {
	at   time.Time
	ok   bool
	key  string
	node string
	id   string
}

func guardEventInWindow(now, at time.Time, window time.Duration) bool {
	age := now.Sub(at)
	return !at.IsZero() && age >= 0 && age <= window
}

type avoidRec struct {
	Until     time.Time `json:"until"`
	Strikes   int       `json:"strikes"`
	LastTrial time.Time `json:"last_trial,omitempty"`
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

// observationGap：连接快照中断，不把观测盲区推断为连接关闭或本窗口下载量。
// 不撤销已经执行或保存的保护决定，也不触碰正在使用的连接。返回大流量列表是否待刷新。
func (h *Heavy) observationGap() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.tracks = map[string]*connTrack{}
	h.gevents = map[string][]gEvent{}
	h.nfails = map[string][]gEvent{}
	h.guardRebaseline = true
	h.guardBaselineAt = time.Time{}
	h.prev = map[string]int64{}
	h.samples = map[string][]heavySample{}
	h.heavyRebaseline = true
	h.web = nil
	if h.trial.host != "" {
		h.endTrial()
	}
	h.shadow.prev = nil
	h.shadow.at = time.Time{}
	h.expireSitesLocked(h.now())
	return h.pending[RuleSetHeavy]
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
			delete(h.tracks, c.ID) // 路线不可归类或已转为 UDP 时，不保留旧保护证据
			continue               // UDP（QUIC）失败时浏览器会马上改用 TCP，用户感觉不到，不算
		}
		host := c.Metadata.Host
		if host == "" {
			host = c.Metadata.SniffHost
		}
		key, node, tier, start := heavyKey(host), c.Chains[0], tierChain(c.Chains), c.Start()
		t := h.tracks[c.ID]
		identityChanged := false
		if t != nil && (t.key != key || t.node != node || t.tier != tier || !t.start.Equal(start) || c.Upload < t.up || c.Download < t.down) {
			// 控制器可能复用连接 ID、改路线或重置计数；旧上传/年龄不能归到新连接。
			delete(h.tracks, c.ID)
			t = nil
			identityChanged = true
		}
		if t == nil {
			first := start
			freshOnly := identityChanged || h.guardRebaseline || first.IsZero() || first.After(now)
			// 如果首份完整快照为空，之后才出现的连接仍可能早已存在；只有
			// start 严格晚于基线快照，才把它当作助手启动后创建的连接。
			if !freshOnly && !h.guardBaselineAt.IsZero() && !first.After(h.guardBaselineAt) {
				freshOnly = true
			}
			if freshOnly {
				first = now
			}
			t = &connTrack{key: key, node: node, tier: tier, start: start, first: first,
				up: c.Upload, down: c.Download, freshOnly: freshOnly}
			h.tracks[c.ID] = t
		}
		// 启动/恢复后的第一份快照只提供累计计数基线。只有之后观察到的新流量
		// 才能证明正在传输；历史流量或连接年龄不能被当作当前成功/卡顿证据。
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
					t.first = now // 观察到新的上传增量后才开始计等待时间
				}
			}
		}
		t.up, t.down = c.Upload, c.Download
		if t.judged {
			continue
		}
		down := t.down
		uploadSeen := t.up > 0
		if t.freshOnly {
			down = t.freshDown
			uploadSeen = t.uploadSeen
		}
		switch {
		case down >= okBytes:
			t.judged = true
			if t.tier {
				fresh = append(fresh, gEvent{at: now, ok: true, key: t.key, node: t.node, id: c.ID})
			}
		case uploadSeen && down < replyBytes && now.Sub(t.first) >= g.StallAfter:
			t.judged = true
			if t.tier {
				fresh = append(fresh, gEvent{at: now, key: t.key, node: t.node, id: c.ID})
			} else {
				nonTierStalled++
			}
		}
	}
	if h.guardRebaseline || h.guardBaselineAt.IsZero() {
		h.guardBaselineAt = now
	}
	h.guardRebaseline = false // 第一次完整快照已建立基线
	// 已经断开的连接：发了请求却没收到任何回应就断了 = 卡住（其实是被对面掐断）
	for id, t := range h.tracks {
		if seen[id] {
			continue
		}
		delete(h.tracks, id)
		if t.judged || !t.tier {
			continue
		}
		if t.freshOnly {
			// 若基线连接在观察到新的请求之前消失，无法判断它是失败还是已正常空闲/完成。
			if !t.uploadSeen {
				continue
			}
			if t.freshDown < replyBytes {
				fresh = append(fresh, gEvent{at: now, key: t.key, node: t.node})
			} else {
				fresh = append(fresh, gEvent{at: now, ok: true, key: t.key, node: t.node})
			}
			continue
		}
		if t.up > 0 && t.down < replyBytes {
			fresh = append(fresh, gEvent{at: now, key: t.key, node: t.node})
		} else if t.down >= replyBytes {
			fresh = append(fresh, gEvent{at: now, ok: true, key: t.key, node: t.node})
		}
	}
	if nonTierStalled >= 3 { // 同期也有多条非分档连接卡住：不单独归因本批分档失败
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
			if guardEventInWindow(now, ev.at, g.SiteWindow) {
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
			if guardEventInWindow(now, ev.at, g.NodeWindow) {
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
		if a == nil || (now.After(a.Until.Add(30*24*time.Hour)) && now.Sub(a.LastTrial) >= 24*time.Hour) { // 很久没再犯：忘掉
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
