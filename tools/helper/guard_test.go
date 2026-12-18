package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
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
	h.guardRebaseline = false // 大多数用例模拟助手已进入稳定观察期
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

// 多条走 Smart 的连接也卡住：不把本轮分档连接失败单独归因给节点
func TestGuardSuppressesTierFailuresWhenSmartConnectionsAlsoStall(t *testing.T) {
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

func TestGuardProtectsDownloadGroupWithoutProcessName(t *testing.T) {
	h, now := guardHeavy(t)
	// 分档嵌套在下载组下，且内核没有提供进程名；不应被网页保护或分档学习处理。
	chains := []string{"node", "RM-均衡1", "均衡优选", GroupDL}
	a := gconn("a", "img.cf-site.test", 600, 0, *now, chains...)
	b := gconn("b", "img.cf-site.test", 600, 0, *now, chains...)
	h.Observe([]ConnInfo{a, b})
	*now = now.Add(11 * time.Second)
	h.Observe([]ConnInfo{a, b})
	if len(h.toKill) != 0 || len(h.toBan) != 0 || len(h.List(ClassMedium)) != 1 {
		t.Fatalf("download group should be excluded: kill=%v ban=%v list=%v", h.toKill, h.toBan, h.List(ClassMedium))
	}
	// 下载流量也不能触发网站分档学习。
	a.Metadata.Host = "download.example"
	a.Download = 30 << 20
	h.Observe([]ConnInfo{a})
	if len(h.List(ClassHeavy)) != 1 {
		t.Fatalf("download should not add heavy site: %v", h.List(ClassHeavy))
	}
}

func TestGuardClosableChecksCurrentSnapshot(t *testing.T) {
	now := time.Now()
	mk := func(id string, chains ...string) ConnInfo { return gconn(id, "a.example", 600, 0, now, chains...) }
	regular := mk("regular", viaMedium...)
	regular.Metadata.Process = "chrome.exe"
	unknownProcess := mk("unknown-process", viaMedium...)
	download := mk("download", "n", "均衡优选", GroupDL)
	idm := mk("idm", viaMedium...)
	idm.Metadata.Process = "IDMan.exe"
	duplicate := mk("duplicate", viaMedium...)
	duplicate.Metadata.Process = "chrome.exe"
	noTier := mk("not-tier", "n", "SMART-NEXUS")
	noTier.Metadata.Process = "chrome.exe"
	got := guardClosable([]string{"regular", "regular", "unknown-process", "download", "idm", "duplicate", "not-tier", "gone", ""}, []ConnInfo{regular, unknownProcess, download, idm, duplicate, duplicate, noTier})
	if len(got) != 1 || got[0] != "regular" {
		t.Fatalf("eligible ids = %v", got)
	}
}

func TestGuardDoesNotCloseWhenRuleRefreshFails(t *testing.T) {
	for _, code := range []int{http.StatusNoContent, http.StatusInternalServerError, http.StatusNotFound} {
		t.Run(http.StatusText(code), func(t *testing.T) {
			var closed int
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet && r.URL.Path == "/proxies" {
					_, _ = w.Write([]byte(`{"proxies":{"RM-覆写版本-24":{}}}`))
					return
				}
				if r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, "/providers/rules/") {
					w.WriteHeader(code)
					return
				}
				if r.Method == http.MethodDelete && r.URL.Path == "/connections/test" {
					closed++
					w.WriteHeader(http.StatusNoContent)
					return
				}
				t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
				w.WriteHeader(http.StatusNotFound)
			}))
			defer srv.Close()
			h, now := guardHeavy(t)
			mockBoundRules(t, h)
			h.ctl = newHTTPCtl(srv.URL, "")
			h.pending[RuleSetMedium] = true
			h.toKill = []string{"test"}
			h.banned["node"] = now.Add(time.Hour)
			h.toBan = []string{"node"}
			notified := false
			h.OnBadNode = func(node string, _ time.Time) { notified = node == "node" }
			c := gconn("test", "img.cf-site.test", 600, 0, *now, viaMedium...)
			c.Metadata.Process = "chrome.exe"
			ok := h.notify()
			h.act([]ConnInfo{c}, ok)
			if ok != (code == http.StatusNoContent) || (closed == 1) != ok || !notified {
				t.Fatalf("refreshOK=%v closed=%d ban callback=%v", ok, closed, notified)
			}
			if h.pending[RuleSetMedium] != (code == http.StatusInternalServerError) {
				t.Fatalf("pending=%v", h.pending)
			}
			if len(h.toKill) != 0 {
				t.Fatal("must not defer old closure")
			}
		})
	}
}

func TestGuardDoesNotCloseWhenConflictedProviderCannotBeRefreshed(t *testing.T) {
	for _, tc := range []struct {
		provider string
		class    string
		site     string
		host     string
		chains   []string
	}{
		{provider: RuleSetMedium, class: ClassMedium, site: "img.cf-site.test", host: "img.cf-site.test", chains: viaMedium},
		{provider: RuleSetHeavy, class: ClassHeavy, site: "+.vid.test", host: "rr1---sn-ab12-cd34.vid.test", chains: []string{"[CF] worker-1", "RM-大流量1", "大流量优选"}},
	} {
		t.Run(tc.provider, func(t *testing.T) {
			var refreshes, closed int
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet && r.URL.Path == "/proxies" {
					_, _ = fmt.Fprintf(w, `{"proxies":{"RM-覆写版本-24":{},"RM-RouteMind-ProviderConflict-%s":{}}}`, tc.provider)
					return
				}
				if r.Method == http.MethodPut && r.URL.Path == "/providers/rules/"+tc.provider {
					refreshes++
					w.WriteHeader(http.StatusNoContent)
					return
				}
				if r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/connections/") {
					closed++
					w.WriteHeader(http.StatusNoContent)
					return
				}
				t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
				w.WriteHeader(http.StatusNotFound)
			}))
			defer srv.Close()

			h, now := guardHeavy(t)
			mockBoundRules(t, h)
			h.ctl = newHTTPCtl(srv.URL, "")
			h.pending[tc.provider] = true
			if h.notify() || !h.providerDisabled[tc.provider] || !h.pending[tc.provider] {
				t.Fatal("initial provider conflict should be recorded, suppress refresh, and retain the outstanding list")
			}

			// The guard demotes the site, but a disabled provider cannot consume the
			// changed list. Keep its update pending so notify cannot report success and
			// make act close connections whose route has not actually been refreshed.
			t0 := *now
			conns := []ConnInfo{
				gconn("a", tc.host, 600, 0, t0, tc.chains...),
				gconn("b", tc.host, 600, 0, t0, tc.chains...),
			}
			for i := range conns {
				conns[i].Metadata.Process = "chrome.exe"
			}
			h.gevents[tc.site] = []gEvent{
				{at: t0, key: tc.site, node: "node", id: "a"},
				{at: t0, key: tc.site, node: "node", id: "b"},
			}
			if !h.Observe(conns) || len(h.List(tc.class)) != 0 || !h.pending[tc.provider] || len(h.toKill) != 2 {
				t.Fatalf("demotion while conflicted must defer refresh: list=%v pending=%v kill=%v", h.List(tc.class), h.pending, h.toKill)
			}
			refreshed := h.notify()
			h.act(conns, refreshed)
			if refreshed || refreshes != 0 || closed != 0 {
				t.Fatalf("must not report or act on an unrefreshed conflicted list: refreshed=%v refreshes=%d closed=%d", refreshed, refreshes, closed)
			}

			// A conflict that lasts beyond the status cache must not discard the
			// pending list or make a later notify look successful to Guard.
			*now = now.Add(31 * time.Second)
			refreshed = h.notify()
			h.act(conns, refreshed)
			if refreshed || !h.pending[tc.provider] || refreshes != 0 || closed != 0 {
				t.Fatalf("cache expiry must keep the unrefreshed list pending and prevent closure: refreshed=%v pending=%v refreshes=%d closed=%d", refreshed, h.pending, refreshes, closed)
			}
		})
	}
}

func TestGuardObservationGapDoesNotTreatMissingConnectionsAsFailures(t *testing.T) {
	h, now := guardHeavy(t)
	a := gconn("a", "img.cf-site.test", 600, 0, *now, viaMedium...)
	b := gconn("b", "img.cf-site.test", 600, 0, *now, viaMedium...)
	h.Observe([]ConnInfo{a, b})
	h.observationGap()
	*now = now.Add(20 * time.Second)
	if h.Observe(nil) || len(h.List(ClassMedium)) != 1 || len(h.toBan) != 0 || len(h.toKill) != 0 {
		t.Fatalf("gap caused false failure: %v %v %v", h.List(ClassMedium), h.toBan, h.toKill)
	}
}

func TestGuardRebaselinesActiveConnectionsAfterGap(t *testing.T) {
	h, now := guardHeavy(t)
	a := gconn("a", "img.cf-site.test", 600, 0, *now, viaMedium...)
	b := gconn("b", "img.cf-site.test", 600, 0, *now, viaMedium...)
	h.Observe([]ConnInfo{a, b})
	h.gevents["img.cf-site.test"] = []gEvent{{at: *now, key: "img.cf-site.test", node: "old"}}
	h.observationGap()
	*now = now.Add(20 * time.Second)
	if h.Observe([]ConnInfo{a, b}) || len(h.List(ClassMedium)) != 1 || len(h.toKill) != 0 {
		t.Fatal("first observation after gap must not immediately judge old connections")
	}
	if len(h.gevents) != 0 {
		t.Fatal("events before a gap must not combine with new observations")
	}
	*now = now.Add(9 * time.Second)
	if h.Observe([]ConnInfo{a, b}) || len(h.List(ClassMedium)) != 1 {
		t.Fatal("without a post-gap request, an old connection must remain unknown")
	}
	a.Upload++
	b.Upload++
	h.Observe([]ConnInfo{a, b}) // 新的上传增量开始新的等待窗口
	*now = now.Add(9 * time.Second)
	if !h.Observe([]ConnInfo{a, b}) || len(h.List(ClassMedium)) != 0 {
		t.Fatal("upload activity observed after the gap should still be protected")
	}
}

func TestGuardRebaselinesWhenConnectionIdentityChanges(t *testing.T) {
	for _, change := range []string{"route", "counter rollback", "start time"} {
		t.Run(change, func(t *testing.T) {
			h, now := guardHeavy(t)
			start := *now
			a := gconn("a", "img.cf-site.test", 600, 0, start, viaMedium...)
			b := gconn("b", "img.cf-site.test", 600, 0, start, viaMedium...)
			h.Observe([]ConnInfo{a, b})
			*now = now.Add(11 * time.Second)
			switch change {
			case "route":
				a.Chains = append([]string(nil), a.Chains...)
				b.Chains = append([]string(nil), b.Chains...)
				a.Chains[0], b.Chains[0] = "replacement-node", "replacement-node"
			case "counter rollback":
				a.Upload, b.Upload = 300, 300
			case "start time":
				a.StartRaw, b.StartRaw = start.Add(time.Second).Format(time.RFC3339Nano), start.Add(time.Second).Format(time.RFC3339Nano)
			}
			h.Observe([]ConnInfo{a, b})
			if len(h.gevents) != 0 || len(h.toKill) != 0 || len(h.toBan) != 0 || len(h.List(ClassMedium)) != 1 {
				t.Fatalf("old evidence crossed a connection identity change: events=%v kill=%v ban=%v list=%v", h.gevents, h.toKill, h.toBan, h.List(ClassMedium))
			}
		})
	}
}

func TestGuardDropsTrackWhenRouteChainsDisappear(t *testing.T) {
	h, now := guardHeavy(t)
	start := *now
	a := gconn("a", "img.cf-site.test", 600, 0, start, viaMedium...)
	b := gconn("b", "img.cf-site.test", 600, 0, start, viaMedium...)
	h.Observe([]ConnInfo{a, b})
	*now = now.Add(time.Second)
	a.Chains, b.Chains = nil, nil
	h.Observe([]ConnInfo{a, b})
	if len(h.tracks) != 0 {
		t.Fatalf("tracks with unclassifiable route chains were retained: %v", h.tracks)
	}
	*now = now.Add(11 * time.Second)
	a.Chains, b.Chains = viaMedium, viaMedium
	h.Observe([]ConnInfo{a, b})
	if len(h.gevents) != 0 || len(h.toKill) != 0 || len(h.toBan) != 0 || len(h.List(ClassMedium)) != 1 {
		t.Fatalf("old stall evidence survived missing route metadata: events=%v kill=%v ban=%v", h.gevents, h.toKill, h.toBan)
	}
}

func TestGuardDropsFutureEventsFromWindows(t *testing.T) {
	h, now := guardHeavy(t)
	future := now.Add(time.Minute)
	h.gevents["img.cf-site.test"] = []gEvent{
		{at: future, key: "img.cf-site.test", node: "node-a"},
		{at: future, key: "img.cf-site.test", node: "node-b"},
	}
	h.nfails["node-c"] = []gEvent{
		{at: future, key: "a.example", node: "node-c"},
		{at: future, key: "b.example", node: "node-c"},
		{at: future, key: "c.example", node: "node-c"},
		{at: future, key: "d.example", node: "node-c"},
	}
	if h.Observe(nil) {
		t.Fatal("future-dated guard events must not change a site list")
	}
	if len(h.gevents) != 0 || len(h.nfails) != 0 || len(h.toKill) != 0 || len(h.toBan) != 0 || len(h.List(ClassMedium)) != 1 {
		t.Fatalf("future events affected guard decisions: site=%v failures=%v kill=%v ban=%v", h.gevents, h.nfails, h.toKill, h.toBan)
	}
}

func TestGuardStartupDoesNotImmediatelyJudgeOldConnections(t *testing.T) {
	h, now := guardHeavy(t)
	h.guardRebaseline = true
	a := gconn("a", "img.cf-site.test", 600, 4<<20, now.Add(-time.Hour), viaMedium...)
	b := gconn("b", "img.cf-site.test", 600, 4<<20, now.Add(-time.Hour), viaMedium...)
	idle := gconn("idle", "img.cf-site.test", 600, 4<<20, now.Add(-time.Hour), viaMedium...)
	if h.Observe([]ConnInfo{a, b, idle}) || len(h.List(ClassMedium)) != 1 || len(h.toKill) > 0 || len(h.gevents) > 0 {
		t.Fatal("startup must not treat historical bytes as a current response")
	}
	*now = now.Add(9 * time.Second)
	if h.Observe([]ConnInfo{a, b}) || len(h.List(ClassMedium)) != 1 || len(h.gevents) > 0 || len(h.toKill) > 0 {
		t.Fatal("an old idle/closed connection must not be judged from historic counters or age")
	}
	a.Upload++
	b.Upload++
	h.Observe([]ConnInfo{a, b}) // 观察到新的上传增量后，才开始判断等待时间
	*now = now.Add(9 * time.Second)
	if !h.Observe([]ConnInfo{a, b}) || len(h.List(ClassMedium)) != 0 {
		t.Fatal("post-start upload activity without a response should still trigger protection")
	}
}

func TestGuardStartupAcceptsNewResponseBytes(t *testing.T) {
	h, now := guardHeavy(t)
	h.guardRebaseline = true
	c := gconn("a", "img.cf-site.test", 8<<10, 4<<20, now.Add(-time.Hour), viaMedium...)
	h.Observe([]ConnInfo{c}) // 仅建立基线
	*now = now.Add(2 * time.Second)
	c.Upload++
	c.Download += 2 << 10
	h.Observe([]ConnInfo{c})
	events := h.gevents["img.cf-site.test"]
	if len(events) != 1 || !events[0].ok {
		t.Fatalf("newly observed response should count as success: %+v", events)
	}
	*now = now.Add(10 * time.Second)
	h.Observe([]ConnInfo{c})
	if len(h.List(ClassMedium)) != 1 || len(h.toKill) != 0 {
		t.Fatal("a response observed after startup must protect the site from a stale-timeout judgment")
	}
}

func TestGuardEmptyStartupSnapshotDoesNotTrustStaleConnectionStart(t *testing.T) {
	h, now := guardHeavy(t)
	h.guardRebaseline = true
	if h.Observe(nil) {
		t.Fatal("an empty first snapshot should only establish the baseline")
	}
	baseline := *now
	a := gconn("a", "img.cf-site.test", 600, 0, baseline.Add(-time.Hour), viaMedium...)
	b := gconn("b", "img.cf-site.test", 600, 0, baseline.Add(-time.Hour), viaMedium...)
	h.Observe([]ConnInfo{a, b}) // 旧 start 不能证明它们是在空快照后创建的
	*now = now.Add(9 * time.Second)
	h.Observe([]ConnInfo{a, b})
	if len(h.gevents) != 0 || len(h.toKill) != 0 || len(h.List(ClassMedium)) != 1 {
		t.Fatal("a stale connection appearing after an empty startup snapshot must remain unknown")
	}
	a.Upload++
	b.Upload++
	h.Observe([]ConnInfo{a, b}) // 观察到新的上传增量后才开始等待
	*now = now.Add(9 * time.Second)
	if !h.Observe([]ConnInfo{a, b}) || len(h.List(ClassMedium)) != 0 {
		t.Fatal("post-baseline upload activity without a response should still trigger protection")
	}
}
