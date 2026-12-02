package main

import (
	"testing"
	"time"
)

func TestHeavyKey(t *testing.T) {
	cases := map[string]string{
		"rr3---sn-qja5mc-5w.googlevideo.com":      "+.googlevideo.com",
		"RR2---SN-OJ3PM5-5V.googlevideo.com.":     "+.googlevideo.com",
		"ipv4-c001-lax001-ix.1.oca.nflxvideo.net": "+.oca.nflxvideo.net",
		"scontent-lax3-1.cdninstagram.com":        "+.cdninstagram.com",
		"video.twimg.com":                         "video.twimg.com",
		"www.youtube.com":                         "www.youtube.com",
		"d1a2b3c4d5e6f7.cloudfront.net":           "d1a2b3c4d5e6f7.cloudfront.net",
		"example.com":                             "example.com",
		"1.2.3.4":                                 "",
		"2001:db8::1":                             "",
		"localhost":                               "",
		"":                                        "",
		"v16-webapp.tiktok.com":                   "+.tiktok.com",
		"upos-sz-mirrorcos.bilivideo.com":         "upos-sz-mirrorcos.bilivideo.com",
	}
	for in, want := range cases {
		if got := heavyKey(in); got != want {
			t.Errorf("heavyKey(%q) = %q, want %q", in, got, want)
		}
	}
}

func conn(id, host string, down int64, chains ...string) ConnInfo {
	c := ConnInfo{ID: id, Download: down, Chains: chains}
	c.Metadata.Host = host
	return c
}

func TestHeavyObserve(t *testing.T) {
	now := time.Date(2026, 12, 2, 22, 0, 0, 0, time.UTC)
	h := NewHeavy(HeavyConfig{Window: 2 * time.Minute, Bytes: 20 << 20, TTL: 14 * 24 * time.Hour, Max: 3}, t.TempDir(), nil, t.Logf)
	h.now = func() time.Time { return now }
	MB := int64(1 << 20)
	node := []string{"[Alaxee] JP", "SMART-NEXUS", "PROXY"}

	// 网页：几条连接各下几百 KB → 不算
	if h.Observe([]ConnInfo{conn("a", "www.youtube.com", 300<<10, node...), conn("b", "i.ytimg.com", 900<<10, node...)}) {
		t.Fatal("small traffic must not be heavy")
	}
	// 视频：两条 googlevideo 连接，30 秒内累计 22 MB → 算
	now = now.Add(15 * time.Second)
	h.Observe([]ConnInfo{conn("v1", "rr2---sn-oj3pm5-5v.googlevideo.com", 8*MB, node...)})
	now = now.Add(15 * time.Second)
	if !h.Observe([]ConnInfo{conn("v1", "rr2---sn-oj3pm5-5v.googlevideo.com", 14*MB, node...), conn("v2", "rr3---sn-qja5mc-5w.googlevideo.com", 8*MB, node...)}) {
		t.Fatal("22 MB in 30 s must be heavy")
	}
	if l := h.List(); len(l) != 1 || l[0] != "+.googlevideo.com" {
		t.Fatalf("list = %v", l)
	}
	// 测速助手、直连、IDM 的流量不算
	now = now.Add(5 * time.Second)
	probe := conn("p", "dl.google.com", 100*MB, "[Pages] X", GroupProbe)
	direct := conn("d", "dl.bilibili.com", 100*MB, "DIRECT")
	idm := conn("i", "files.example.org", 100*MB, "[Pages] Y", "下载优选")
	idm.Metadata.Process = "IDMan.exe"
	inb := conn("q", "speed.example.net", 100*MB, "[Pages] Z")
	inb.Metadata.InboundName = "rm-probe"
	if h.Observe([]ConnInfo{probe, direct, idm, inb}) {
		t.Fatalf("probe/direct/IDM traffic must be ignored, list = %v", h.List())
	}
	// 慢慢下：每 3 分钟 10 MB，超出 2 分钟窗口 → 不算
	for i := 1; i <= 4; i++ {
		now = now.Add(3 * time.Minute)
		if h.Observe([]ConnInfo{conn("s", "slow.example.com", int64(i)*10*MB, node...)}) {
			t.Fatal("10 MB per 3 minutes must not be heavy")
		}
	}
	// 14 天没再大流量 → 移除
	now = now.Add(15 * 24 * time.Hour)
	if !h.Observe(nil) || len(h.List()) != 0 {
		t.Fatalf("expired site must be removed, list = %v", h.List())
	}
}

func TestHeavyPersist(t *testing.T) {
	dir := t.TempDir()
	h := NewHeavy(DefaultHeavyConfig(), dir, nil, t.Logf)
	h.Observe([]ConnInfo{conn("v", "rr1---sn-a1.googlevideo.com", 30<<20, "n", "SMART-NEXUS")})
	h.save()
	h2 := NewHeavy(DefaultHeavyConfig(), dir, nil, t.Logf)
	if l := h2.List(); len(l) != 1 || l[0] != "+.googlevideo.com" {
		t.Fatalf("reloaded list = %v", l)
	}
}

func TestHeavyMediumClass(t *testing.T) {
	now := time.Date(2026, 12, 3, 20, 0, 0, 0, time.UTC)
	h := NewHeavy(DefaultHeavyConfig(), t.TempDir(), nil, t.Logf)
	h.now = func() time.Time { return now }
	MB := int64(1 << 20)
	node := []string{"[Alaxee] JP", "SMART-NEXUS", "PROXY"}
	// 普通网页：1 MB → 不归档
	if h.Observe([]ConnInfo{conn("w", "news.example.com", 1*MB, node...)}) {
		t.Fatal("1 MB page must stay with Smart")
	}
	// 图片网站：一分钟内 6 MB → 均衡
	now = now.Add(30 * time.Second)
	if h.Observe([]ConnInfo{conn("i1", "i.pximg.net", 2*MB, node...)}) {
		t.Fatal("2 MB is not enough yet")
	}
	now = now.Add(30 * time.Second)
	if !h.Observe([]ConnInfo{conn("i1", "i.pximg.net", 4*MB, node...), conn("i2", "i.pximg.net", 2*MB, node...)}) {
		t.Fatal("6 MB of images in a minute must be medium")
	}
	if l := h.List(ClassMedium); len(l) != 1 || l[0] != "i.pximg.net" {
		t.Fatalf("medium = %v", l)
	}
	if len(h.List(ClassHeavy)) != 0 {
		t.Fatal("must not be heavy")
	}
	if !h.pending[RuleSetMedium] || h.pending[RuleSetHeavy] {
		t.Fatalf("pending = %v", h.pending)
	}
	// 同一个网站后来大量下载（比如看了视频）→ 升为大流量，两个列表都要更新
	h.pending = map[string]bool{}
	now = now.Add(30 * time.Second)
	if !h.Observe([]ConnInfo{conn("i1", "i.pximg.net", 4*MB, node...), conn("i2", "i.pximg.net", 2*MB, node...), conn("i3", "i.pximg.net", 25*MB, node...)}) {
		t.Fatal("25 MB must promote to heavy")
	}
	if l := h.List(ClassHeavy); len(l) != 1 || len(h.List(ClassMedium)) != 0 {
		t.Fatalf("heavy=%v medium=%v", l, h.List(ClassMedium))
	}
	if !h.pending[RuleSetMedium] || !h.pending[RuleSetHeavy] {
		t.Fatalf("both rule sets must refresh, pending = %v", h.pending)
	}
}
