package main

// 实验性路线证据校验：纯函数，不访问内核、不改分组、不存数据。
// 即便通过，也只表明两次快照与所声明的本地连接一致，不证明远端实际出口、网络路径或测试是否无缓存。
import (
	"net"
	"strings"
	"time"
)

type routeObservation struct {
	ID, Host, Inbound, Network, SourceIP string
	SourcePort                           int
	Start                                time.Time
	Chains                               []string
}

type routeExpectation struct {
	Host, Inbound, Node, ProbeGroup, SourceIP string
	SourcePort                                int
	Start, End                                time.Time // 被测试连接的本机时间范围
}

type routeSnapshot struct {
	At          time.Time
	Selector    string
	Connections []routeObservation
}

// corroborateRoute 必须在下载期间采集两次一致的快照，且由本地客户端可靠提供实际源地址/端口。
// 它不直接设置 controlledTrial.VerifiedRoute。正式采集器、来源可信度及内核协议仍需另行验证。
func corroborateRoute(w routeExpectation, before, after routeSnapshot) bool {
	if w.Host == "" || w.Inbound == "" || w.Node == "" || w.ProbeGroup == "" || w.SourcePort < 1 || w.SourcePort > 65535 || w.Start.IsZero() || !w.End.After(w.Start) {
		return false
	}
	ip := net.ParseIP(w.SourceIP)
	if ip == nil || !ip.IsLoopback() {
		return false
	}
	if before.Selector != w.Node || after.Selector != w.Node || before.At.Before(w.Start) || !after.At.After(before.At) || after.At.After(w.End) {
		return false
	}
	containsGroup := func(chains []string, group string) bool {
		for _, x := range chains {
			if x == group {
				return true
			}
		}
		return false
	}
	find := func(s routeSnapshot) (routeObservation, bool) {
		var found routeObservation
		count := 0
		for _, c := range s.Connections {
			// 先按来源端口与入口定位，任何额外候选即视为歧义。
			cip := net.ParseIP(c.SourceIP)
			if cip == nil || !cip.Equal(ip) || c.SourcePort != w.SourcePort || c.Inbound != w.Inbound {
				continue
			}
			found, count = c, count+1
		}
		if count != 1 || found.ID == "" || !strings.EqualFold(found.Network, "tcp") || !strings.EqualFold(found.Host, w.Host) ||
			found.Start.IsZero() || found.Start.Before(w.Start) || found.Start.After(s.At) ||
			len(found.Chains) < 2 || found.Chains[0] != w.Node || !containsGroup(found.Chains, w.ProbeGroup) {
			return routeObservation{}, false
		}
		return found, true
	}
	a, ok := find(before)
	if !ok {
		return false
	}
	b, ok := find(after)
	if !ok || a.ID != b.ID || !a.Start.Equal(b.Start) || len(a.Chains) != len(b.Chains) {
		return false
	}
	for i := range a.Chains {
		if a.Chains[i] != b.Chains[i] {
			return false
		}
	}
	return true
}
