package main

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

func shadowConn(id, host, node, group string, down int64) ConnInfo {
	c := conn(id, host, down, node, "RM-大流量1", group)
	c.Metadata.Network = "tcp"
	return c
}

func TestTransferShadowSegmentsAndPauseAreNotFailure(t *testing.T) {
	var s transferShadow
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	c := shadowConn("a", "private.example", "node-private", "大流量优选", 1000)
	s.observe(now, []ConnInfo{c})
	c.Download += 1000
	s.observe(now.Add(2*time.Second), []ConnInfo{c})
	// 暂停、缓冲、播放器不请求数据：仅记为零增长，不能判故障。
	s.observe(now.Add(4*time.Second), []ConnInfo{c})
	// 分段连接消失、新连接已收到累计字节：两者都不生成虚假的速度。
	c2 := shadowConn("b", "private.example", "node-private", "大流量优选", 999999)
	s.observe(now.Add(6*time.Second), []ConnInfo{c2})
	if len(s.samples) != 2 || s.samples[0].rate != 500 || s.samples[1].rate != 0 {
		t.Fatalf("samples: %+v", s.samples)
	}
	rep := s.report(now.Add(6 * time.Second))
	if !strings.Contains(rep, "无字节增长 1 个") || !strings.Contains(rep, "不能判断节点故障") {
		t.Fatal(rep)
	}
	for _, sensitive := range []string{"private.example", "node-private", "999999"} {
		if strings.Contains(rep, sensitive) {
			t.Fatalf("sensitive data in report: %q", rep)
		}
	}
}

func TestTransferShadowRejectsChangedRouteCounterAndTime(t *testing.T) {
	var s transferShadow
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	c := shadowConn("x", "example.test", "a", "大流量优选", 100)
	s.observe(t0, []ConnInfo{c})
	c.Chains[0], c.Download = "b", 200
	s.observe(t0.Add(2*time.Second), []ConnInfo{c})
	c.Download = 2
	s.observe(t0.Add(4*time.Second), []ConnInfo{c})
	c.Download = 500
	s.observe(t0.Add(20*time.Second), []ConnInfo{c})
	s.observe(t0.Add(19*time.Second), []ConnInfo{c})
	c.Download = 600
	s.observe(t0.Add(21*time.Second), []ConnInfo{c}) // 新基线
	c.Download = 800
	s.observe(t0.Add(23*time.Second), []ConnInfo{c})
	if len(s.samples) != 1 || s.samples[0].rate != 100 {
		t.Fatalf("unexpected samples: %+v", s.samples)
	}
	// 目标改变、重复 ID 均不生成样本。
	c.Metadata.Host = "different.test"
	c.Download++
	s.observe(t0.Add(25*time.Second), []ConnInfo{c})
	s.observe(t0.Add(27*time.Second), []ConnInfo{c, c})
	if len(s.samples) != 1 {
		t.Fatal("ambiguous connection was counted")
	}
}

func TestTransferShadowIgnoresNonTierAndUnattributable(t *testing.T) {
	var s transferShadow
	t0 := time.Now()
	ordinary := shadowConn("a", "x.test", "node", "PROXY", 1)
	racing := shadowConn("b", "x.test", "RM-竞速入口", "均衡优选", 1)
	udp := shadowConn("c", "x.test", "node", "大流量优选", 1)
	udp.Metadata.Network = "udp"
	idm := shadowConn("d", "x.test", "node", "大流量优选", 1)
	idm.Metadata.Process = "IDMan.exe"
	probe := shadowConn("e", "x.test", "node", "大流量优选", 1)
	probe.Metadata.InboundName = "rm-probe"
	s.observe(t0, []ConnInfo{ordinary, racing, udp, idm, probe})
	s.observe(t0.Add(2*time.Second), []ConnInfo{ordinary, racing, udp, idm, probe})
	if len(s.samples) != 0 || len(s.prev) != 0 {
		t.Fatalf("non-attributable traffic counted: %+v", s)
	}
}

func TestTransferShadowBoundsAndExpiry(t *testing.T) {
	var s transferShadow
	t0 := time.Now()
	cs := make([]ConnInfo, shadowMaxConns+1)
	for i := range cs {
		cs[i] = shadowConn(fmt.Sprint(i), "x.test", "n", "大流量优选", 1)
	}
	s.observe(t0, cs)
	if len(s.prev) != 0 || s.invalid != 1 {
		t.Fatal("oversized snapshot should be dropped")
	}
	for i := 0; i < shadowMaxSamples+10; i++ {
		s.samples = append(s.samples, shadowSample{at: t0, rate: 1, class: ClassHeavy})
	}
	s.prune(t0)
	if len(s.samples) != shadowMaxSamples {
		t.Fatalf("sample cap: %d", len(s.samples))
	}
	s.prune(t0.Add(shadowKeep + time.Second))
	if len(s.samples) != 0 {
		t.Fatal("old samples should expire")
	}
}

func TestTransferShadowOnlyReportsDoesNotAct(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	h := NewHeavy(DefaultHeavyConfig(), t.TempDir(), nil, t.Logf)
	h.now = func() time.Time { return now }
	c := shadowConn("x", "s.example", "node", "大流量优选", 0)
	for i := 0; i < 10; i++ {
		c.Download += 1024
		h.Observe([]ConnInfo{c})
		now = now.Add(2 * time.Second)
	}
	if !strings.Contains(h.TransferReport(), "影子模式") {
		t.Fatal(h.TransferReport())
	}
	if len(h.toKill) != 0 || len(h.toBan) != 0 {
		t.Fatalf("shadow triggered actions: %v %v", h.toKill, h.toBan)
	}
}

func TestTransferShadowSharedSlowdownAndSegmentationNoDiagnosis(t *testing.T) {
	var s transferShadow
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	a := shadowConn("a", "asset.example", "node-a", "大流量优选", 0)
	b := shadowConn("b", "asset.example", "node-b", "大流量优选", 0)
	for i := 0; i < 25; i++ {
		// 共同变慢、分段暂停和单一路径变慢的快照都只作观察，不计算封禁或切换。
		if i < 5 {
			a.Download += 1 << 20
			b.Download += 1 << 20
		} else if i >= 10 {
			a.Download += 2048
			b.Download += 4096
		}
		s.observe(t0.Add(time.Duration(i)*2*time.Second), []ConnInfo{a, b})
	}
	rep := s.report(t0.Add(48 * time.Second))
	for _, prohibited := range []string{"暂停节点", "应切换", "节点故障已确定", "网站限速"} {
		if strings.Contains(rep, prohibited) {
			t.Fatalf("unsupported diagnosis: %s", rep)
		}
	}
	if !strings.Contains(rep, "不改变选路") || !strings.Contains(rep, "不能判断节点故障") {
		t.Fatal(rep)
	}
}

func TestTransferShadowNotPersisted(t *testing.T) {
	dir := t.TempDir()
	h := NewHeavy(DefaultHeavyConfig(), dir, nil, t.Logf)
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	h.now = func() time.Time { return now }
	c := shadowConn("private-id", "private.example", "private-node", "大流量优选", 0)
	h.Observe([]ConnInfo{c})
	now = now.Add(2 * time.Second)
	c.Download += 500
	h.Observe([]ConnInfo{c})
	if len(h.shadow.samples) != 1 {
		t.Fatal("missing sample")
	}
	// 保存与重载原有状态不携带影子样本。
	h.save()
	reloaded := NewHeavy(DefaultHeavyConfig(), dir, nil, t.Logf)
	if len(reloaded.shadow.samples) != 0 || len(reloaded.shadow.prev) != 0 {
		t.Fatal("shadow observation persisted")
	}
}

func TestTransferShadowPairedObservationsAreNotNodeRanking(t *testing.T) {
	var s transferShadow
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	a := shadowConn("a", "same.example", "node-a", "大流量优选", 10)
	b := shadowConn("b", "same.example", "node-b", "大流量优选", 20)
	s.observe(t0, []ConnInfo{a, b})
	a.Download += 200
	b.Download += 100
	s.observe(t0.Add(2*time.Second), []ConnInfo{a, b})
	if len(s.pairs) != 1 || s.pairs[0].ratio != 0.5 {
		t.Fatalf("pairs=%+v", s.pairs)
	}
	rep := s.report(t0.Add(2 * time.Second))
	if !strings.Contains(rep, "稳定观察窗口 1 个") || !strings.Contains(rep, "不能据此判断节点优劣") {
		t.Fatal(rep)
	}
	for _, secret := range []string{"same.example", "node-a", "node-b"} {
		if strings.Contains(rep, secret) {
			t.Fatalf("leaked identifier: %s", rep)
		}
	}
	// 无增长、连接更替、不同主机或同一节点的多条连接，都不构成可观察的成对窗口。
	a.Download += 10 // b 停了：可能是播放器暂不需要
	s.observe(t0.Add(4*time.Second), []ConnInfo{a, b})
	c := shadowConn("c", "same.example", "node-b", "大流量优选", 500)
	a.Download += 10
	s.observe(t0.Add(6*time.Second), []ConnInfo{a, c})
	a.Download += 10
	c.Download += 10
	c.Metadata.Host = "other.example"
	s.observe(t0.Add(8*time.Second), []ConnInfo{a, c})
	c.Metadata.Host, c.Chains[0] = "same.example", "node-a"
	s.observe(t0.Add(10*time.Second), []ConnInfo{a, c})
	a.Download += 10
	c.Download += 10
	s.observe(t0.Add(12*time.Second), []ConnInfo{a, c})
	if len(s.pairs) != 1 {
		t.Fatalf("invalid pairs accepted: %+v", s.pairs)
	}
	s.prune(t0.Add(shadowKeep + 3*time.Second))
	if len(s.pairs) != 0 {
		t.Fatal("paired observations should expire")
	}
}

func TestTransferShadowPairsSkipExcessiveFanoutAndRouteChange(t *testing.T) {
	var s transferShadow
	t0 := time.Now()
	cs := make([]ConnInfo, 9)
	for i := range cs {
		cs[i] = shadowConn(fmt.Sprint(i), "s.example", fmt.Sprintf("node-%d", i), "大流量优选", 100)
	}
	s.observe(t0, cs)
	for i := range cs {
		cs[i].Download += 10
	}
	s.observe(t0.Add(2*time.Second), cs)
	if len(s.pairs) != 0 {
		t.Fatal("large fanout must be bounded")
	}
}
