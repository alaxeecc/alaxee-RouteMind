package main

import (
	"testing"
	"time"
)

func gconn(id, host string, up, down int64, start time.Time, chains ...string) ConnInfo {
	c := ConnInfo{ID: id, Upload: up, Download: down, Chains: chains, StartRaw: start.Format(time.RFC3339Nano)}
	c.Metadata.Host = host
	return c
}

func guardHeavy(t *testing.T) (*Heavy, *time.Time) {
	now := time.Date(2026, 11, 22, 21, 0, 0, 0, time.UTC)
	h := NewHeavy(DefaultHeavyConfig(), t.TempDir(), nil, t.Logf)
	h.now = func() time.Time { return now }
	h.sites["img.cf-site.test"] = &heavySite{Class: ClassMedium, First: now, Last: now, Hits: 1}
	h.sites["+.vid.test"] = &heavySite{Class: ClassHeavy, First: now, Last: now, Hits: 1}
	return h, &now
}

var (
	viaMedium = []string{"[CF] worker-1", "RM-均衡1", "均衡优选"}
	viaSmart  = []string{"[CF] worker-7", "SMART-NEXUS", "PROXY"}
)

// 走「均衡优选」的图片站连接发了请求却一直没回应 → 交还给 Smart、关掉卡住的连接、之后不再归档
func TestGuardDemotesStalledSite(t *testing.T) {
	h, now := guardHeavy(t)
	t0 := *now
	h.Observe([]ConnInfo{gconn("a", "img.cf-site.test", 600, 0, t0, viaMedium...), gconn("b", "img.cf-site.test", 600, 0, t0, viaMedium...)})
	if len(h.List(ClassMedium)) != 1 {
		t.Fatal("must not act before 10 s")
	}
	*now = now.Add(11 * time.Second)
	if !h.Observe([]ConnInfo{gconn("a", "img.cf-site.test", 600, 0, t0, viaMedium...), gconn("b", "img.cf-site.test", 600, 0, t0, viaMedium...)}) {
		t.Fatal("list must change")
	}
	if l := h.List(ClassMedium); len(l) != 0 {
		t.Fatalf("medium list = %v, want empty", l)
	}
	if !h.pending[RuleSetMedium] {
		t.Fatal("kernel must be told")
	}
	if len(h.toKill) != 2 || h.toKill[0] != "a" || h.toKill[1] != "b" {
		t.Fatalf("toKill = %v", h.toKill)
	}
	if a := h.avoid["img.cf-site.test"]; a == nil || a.Strikes != 1 || a.Until.Sub(*now) != 24*time.Hour {
		t.Fatalf("avoid = %+v", a)
	}
	// 同一个网站又大量下载（经过 Smart，正常）：1 天内不再归档
	*now = now.Add(30 * time.Second)
	h.Observe([]ConnInfo{gconn("c", "img.cf-site.test", 900, 2<<20, *now, viaSmart...)})
	*now = now.Add(5 * time.Second)
	h.Observe([]ConnInfo{gconn("c", "img.cf-site.test", 900, 6<<20, *now, viaSmart...)})
	if l := h.List(ClassMedium); len(l) != 0 {
		t.Fatalf("avoided site re-added: %v", l)
	}
	// 1 天后可以重新归档；再犯就是 2 天
	*now = now.Add(25 * time.Hour)
	h.Observe([]ConnInfo{gconn("d", "img.cf-site.test", 900, 2<<20, *now, viaSmart...)})
	*now = now.Add(5 * time.Second)
	h.Observe([]ConnInfo{gconn("d", "img.cf-site.test", 900, 6<<20, *now, viaSmart...)})
	if l := h.List(ClassMedium); len(l) != 1 {
		t.Fatalf("site must be re-learned after avoid expires: %v", l)
	}
	t1 := *now
	h.Observe([]ConnInfo{gconn("e", "img.cf-site.test", 600, 0, t1, viaMedium...), gconn("f", "img.cf-site.test", 600, 0, t1, viaMedium...)})
	*now = now.Add(12 * time.Second)
	h.Observe([]ConnInfo{gconn("e", "img.cf-site.test", 600, 0, t1, viaMedium...), gconn("f", "img.cf-site.test", 600, 0, t1, viaMedium...)})
	if a := h.avoid["img.cf-site.test"]; a == nil || a.Strikes != 2 || a.Until.Sub(*now) != 48*time.Hour {
		t.Fatalf("second strike avoid = %+v", a)
	}
}

// 正常的连接（有回应）不算卡住；一个卡住、其余正常 → 不动
func TestGuardKeepsHealthySite(t *testing.T) {
	h, now := guardHeavy(t)
	t0 := *now
	conns := []ConnInfo{
		gconn("a", "img.cf-site.test", 600, 0, t0, viaMedium...),
		gconn("b", "img.cf-site.test", 600, 300<<10, t0, viaMedium...),
		gconn("c", "img.cf-site.test", 600, 80<<10, t0, viaMedium...),
	}
	h.Observe(conns)
	*now = now.Add(11 * time.Second)
	h.Observe(conns)
	if len(h.List(ClassMedium)) != 1 || len(h.toKill) != 0 {
		t.Fatalf("healthy site must stay: list=%v kill=%v", h.List(ClassMedium), h.toKill)
	}
}

// 没收到任何回应就断了（Workers 连不上 Cloudflare 上的网站时常见）也算卡住
func TestGuardClosedWithoutReply(t *testing.T) {
	h, now := guardHeavy(t)
	h.Observe([]ConnInfo{gconn("a", "img.cf-site.test", 517, 0, *now, viaMedium...)})
	*now = now.Add(2 * time.Second)
	h.Observe([]ConnInfo{gconn("b", "img.cf-site.test", 517, 0, *now, viaMedium...)})
	*now = now.Add(2 * time.Second)
	h.Observe(nil)
	if l := h.List(ClassMedium); len(l) != 0 {
		t.Fatalf("medium list = %v, want empty", l)
	}
}

// 一个节点让两个不同网站卡住 → 拉黑这个节点（测速助手会换下一个）
func TestGuardBansNode(t *testing.T) {
	h, now := guardHeavy(t)
	viaHeavy := []string{"[CF] worker-1", "RM-大流量1", "大流量优选"}
	t0 := *now
	h.Observe([]ConnInfo{gconn("a", "img.cf-site.test", 600, 0, t0, viaMedium...), gconn("v", "rr1---sn-ab12-cd34.vid.test", 600, 0, t0, viaHeavy...)})
	*now = now.Add(11 * time.Second)
	h.Observe([]ConnInfo{gconn("a", "img.cf-site.test", 600, 0, t0, viaMedium...), gconn("v", "rr1---sn-ab12-cd34.vid.test", 600, 0, t0, viaHeavy...)})
	if len(h.toBan) != 1 || h.toBan[0] != "[CF] worker-1" {
		t.Fatalf("toBan = %v", h.toBan)
	}
	if until := h.banned["[CF] worker-1"]; until.Sub(*now) != 6*time.Hour {
		t.Fatalf("ban until = %v", until)
	}
}

// 走 Smart 的连接也大量卡住 = 整个网络的问题：不怪分档的节点
func TestGuardIgnoresNetworkWideOutage(t *testing.T) {
	h, now := guardHeavy(t)
	t0 := *now
	conns := []ConnInfo{
		gconn("a", "img.cf-site.test", 600, 0, t0, viaMedium...),
		gconn("b", "img.cf-site.test", 600, 0, t0, viaMedium...),
		gconn("s1", "www.one.test", 600, 0, t0, viaSmart...),
		gconn("s2", "www.two.test", 600, 0, t0, viaSmart...),
		gconn("s3", "www.three.test", 600, 0, t0, viaSmart...),
	}
	h.Observe(conns)
	*now = now.Add(11 * time.Second)
	h.Observe(conns)
	if len(h.List(ClassMedium)) != 1 || len(h.toBan) != 0 {
		t.Fatalf("outage must not demote: list=%v ban=%v", h.List(ClassMedium), h.toBan)
	}
}

// 被拉黑的、连不上 Cloudflare 的节点都不放进分档
func TestChooseTierSkipsBadNodes(t *testing.T) {
	e, v := tierEngine(t)
	e.BanNode("near-ok", e.now().Add(time.Hour))
	e.st.Nodes["mid-fast"].CFBad = true
	medium := e.chooseTier(v, Tiers[0], []string{"near-ok", "", ""})
	for _, n := range medium {
		if n == "near-ok" || n == "mid-fast" {
			t.Fatalf("medium = %v", medium)
		}
	}
	if medium[0] != "near-slow" {
		t.Fatalf("medium = %v", medium)
	}
	v.topNow["RM-均衡1"] = "near-ok"
	if !e.tiersHaveBanned(v) {
		t.Fatal("banned node in a slot must trigger re-steer")
	}
}
