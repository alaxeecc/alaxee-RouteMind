package main

// 被动传输观测（影子模式）：只消费现有连接快照，不测速、不选择节点、不关闭连接。
// 计数是两次采样间的字节增量；加密流量无法判断播放器是否需要数据。
// 仅保留内存中的短期汇总，不写入域名、节点名或连接 ID，也不作为选路输入。
import (
	"fmt"
	"sort"
	"strings"
	"time"
)

const (
	shadowKeep       = 15 * time.Minute
	shadowMaxSamples = 8192
	shadowMaxConns   = 4096
	shadowMaxGap     = 10 * time.Second
)

type shadowPrevious struct {
	down  int64
	route string // 只存当前连接的链；连接消失即丢弃，不输出、不落盘
	host  string // 防止连接 ID 被不同目标复用
	class string
	node  string // 只用于同一主机的同时观测，不输出、不持久化
}

type shadowSample struct {
	at    time.Time
	rate  float64 // bytes / second for this observed connection interval
	class string
}

// pairWindow 不保留主机或节点身份；比率只说明字节增量差异，不是节点性能。
type pairWindow struct {
	at    time.Time
	ratio float64 // 小的非零增量 ÷ 大的非零增量
}

type transferShadow struct {
	at      time.Time
	prev    map[string]shadowPrevious
	samples []shadowSample
	pairs   []pairWindow
	invalid int // 本次进程中不能比较的连接采样次数
}

// shadowClass 限定仅直接经过分档的 TCP 连接，排除代理竞速入口：其实际节点不可从外层准确推断。
func shadowClass(c ConnInfo) string {
	if skipConn(c) || !strings.EqualFold(c.Metadata.Network, "tcp") || len(c.Chains) == 0 {
		return ""
	}
	for _, n := range c.Chains {
		if strings.HasPrefix(n, "RM-竞速") {
			return ""
		}
	}
	if hasChain(c, "大流量优选") {
		return ClassHeavy
	}
	if hasChain(c, "均衡优选") {
		return ClassMedium
	}
	return ""
}

func (s *transferShadow) observe(now time.Time, conns []ConnInfo) {
	// 内核快照过大时整体跳过，不根据输入顺序随机取子集。
	if len(conns) > shadowMaxConns {
		s.prev, s.at = nil, now
		s.invalid++
		s.prune(now)
		return
	}
	current := make(map[string]shadowPrevious)
	duplicates := make(map[string]bool)
	for _, c := range conns {
		class := shadowClass(c)
		if class == "" {
			continue
		}
		if c.ID == "" || c.Download < 0 {
			s.invalid++
			continue
		}
		if _, ok := current[c.ID]; ok {
			duplicates[c.ID] = true
			continue
		}
		host := c.Metadata.Host
		if host == "" {
			host = c.Metadata.SniffHost
		}
		current[c.ID] = shadowPrevious{down: c.Download, route: strings.Join(c.Chains, "\x00"), host: host, class: class, node: c.Chains[0]}
	}
	for id := range duplicates {
		delete(current, id)
		s.invalid++
	}
	dt := now.Sub(s.at)
	validInterval := s.prev != nil && dt > 0 && dt < shadowMaxGap
	if validInterval {
		s.compare(now, current)
	}
	for id, c := range current {
		if old, ok := s.prev[id]; validInterval && ok && c.down >= old.down && c.route == old.route && c.host == old.host && c.class == old.class {
			s.samples = append(s.samples, shadowSample{at: now, rate: float64(c.down-old.down) / dt.Seconds(), class: c.class})
		} else {
			s.invalid++
		}
	}
	for id := range s.prev {
		if _, ok := current[id]; !ok {
			s.invalid++ // 无法观察其结束前的最后增量
		}
	}
	backward := s.prev != nil && dt <= 0
	s.at = now
	if backward {
		s.prev = nil
	} else {
		s.prev = current
	}
	s.prune(now)
}

// compare 仅收集可同时观察的窗口，不作节点优劣推断。
// 同一精确主机、同一分档、稳定的连接集合；每个节点恰好一条连接，且都有字节增长。
// 首项名称未验证是否为真实节点；即使满足这些条件也可能访问不同资源或经历不同需求，不能用于决策。
func (s *transferShadow) compare(now time.Time, current map[string]shadowPrevious) {
	type groupKey struct{ host, class string }
	groups := make(map[groupKey][]string)
	before := make(map[groupKey]int)
	for _, c := range s.prev {
		if c.host != "" {
			before[groupKey{c.host, c.class}]++
		}
	}
	for id, c := range current {
		if c.host != "" {
			k := groupKey{c.host, c.class}
			groups[k] = append(groups[k], id)
		}
	}
	for k, ids := range groups {
		// 路径过多跳过以限制开销；连接数量相同并不保证集合相同，下面再核对每个 ID。
		if len(ids) < 2 || len(ids) > 8 || before[k] != len(ids) {
			continue
		}
		nodes := make(map[string]bool)
		deltas := make([]float64, 0, len(ids))
		valid := true
		for _, id := range ids {
			c := current[id]
			old, ok := s.prev[id]
			if !ok || old.host != c.host || old.class != c.class || old.route != c.route || c.down <= old.down || c.node == "" || strings.HasPrefix(c.node, "RM-") || nodes[c.node] {
				valid = false
				break
			}
			nodes[c.node] = true
			deltas = append(deltas, float64(c.down-old.down))
		}
		if !valid {
			continue
		}
		sort.Float64s(deltas)
		// 每个目标、每个时间窗口只计一次，避免连接数多时产生大量相关样本。
		s.pairs = append(s.pairs, pairWindow{at: now, ratio: deltas[0] / deltas[len(deltas)-1]})
	}
}

func (s *transferShadow) prune(now time.Time) {
	cut := now.Add(-shadowKeep)
	// 时钟回退时抛弃来自未来的窗口，避免混合不同时间线。
	out := s.samples[:0]
	for _, x := range s.samples {
		if !x.at.Before(cut) && !x.at.After(now) {
			out = append(out, x)
		}
	}
	if len(out) > shadowMaxSamples {
		out = out[len(out)-shadowMaxSamples:]
	}
	s.samples = out
	pairs := s.pairs[:0]
	for _, p := range s.pairs {
		if !p.at.Before(cut) && !p.at.After(now) {
			pairs = append(pairs, p)
		}
	}
	if len(pairs) > shadowMaxSamples {
		pairs = pairs[len(pairs)-shadowMaxSamples:]
	}
	s.pairs = pairs
}

// report 调用方持有 Heavy.mu；结果仅供观察，不比较节点，不推断故障。
func (s *transferShadow) report(now time.Time) string {
	s.prune(now)
	var rates []float64
	zero, heavy, medium := 0, 0, 0
	for _, x := range s.samples {
		if x.class == ClassHeavy {
			heavy++
		} else {
			medium++
		}
		if x.rate == 0 {
			zero++
		} else {
			rates = append(rates, x.rate)
		}
	}
	var b strings.Builder
	fmt.Fprintf(&b, "持续传输观察（影子模式，仅统计最近 15 分钟的部分分档 TCP 连接；不改变选路）：\r\n  可比较连接窗口 %d 个（大流量 %d、均衡 %d），其中无字节增长 %d 个。", len(s.samples), heavy, medium, zero)
	if len(rates) > 0 {
		sort.Float64s(rates)
		fmt.Fprintf(&b, "有增长的窗口中位数 %s。", rateLabel(rates[(len(rates)-1)/2]))
	} else {
		b.WriteString("暂无有增长的可比较窗口。")
	}
	fmt.Fprintf(&b, " 本次启动后无法比较的连接采样 %d 次。\r\n", s.invalid)
	fmt.Fprintf(&b, "  同一主机、连接链首项不同且同时有数据的稳定观察窗口 %d 个；路径未核实且可能访问不同资源，不能据此判断节点优劣。\r\n", len(s.pairs))
	b.WriteString("  只反映采样到的连接窗口，不代表视频播放速度或所有流量；无增长可能是暂停、缓存或分段等待，不能判断节点故障。短连接和竞速内层连接可能漏计。\r\n")
	return b.String()
}
