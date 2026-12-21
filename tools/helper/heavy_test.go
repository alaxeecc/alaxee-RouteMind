package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestIndependentOverrides(t *testing.T) {
	handler := new(Heavy).ruleHandler()
	for path, script := range map[string]string{"/RouteMind.js": overrideJS, "/DNS-off.js": dnsOffJS} {
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		if w.Code != 200 || w.Body.String() != script || !strings.Contains(script, "function main") {
			t.Fatalf("wrong override served for %s", path)
		}
	}
}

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

func TestIDMProcessIdentityHandlesExecutablePathsAndUnknowns(t *testing.T) {
	for _, tc := range []struct {
		name       string
		process    string
		identified bool
		idm        bool
	}{
		{name: "basename", process: "IDMan.exe", identified: true, idm: true},
		{name: "Windows path", process: `C:\Program Files\Internet Download Manager\IDMan.exe`, identified: true, idm: true},
		{name: "slash path and case", process: "/opt/idm/idman.EXE", identified: true, idm: true},
		{name: "browser", process: "chrome.exe", identified: true},
		{name: "empty", process: ""},
		{name: "unknown", process: "unknown"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := processIdentified(tc.process); got != tc.identified {
				t.Fatalf("processIdentified(%q) = %v, want %v", tc.process, got, tc.identified)
			}
			c := conn("process", "download.example", 0, "node", "RM-均衡1", "均衡优选")
			c.Metadata.Process = tc.process
			if got := isIDMProcess(tc.process); got != tc.idm {
				t.Fatalf("isIDMProcess(%q) = %v, want %v", tc.process, got, tc.idm)
			}
			if got := skipConn(c); got != tc.idm {
				t.Fatalf("skipConn for %q = %v, want %v", tc.process, got, tc.idm)
			}
		})
	}
}

func TestHeavyDoesNotClassifyConnectionsWithoutRouteChains(t *testing.T) {
	base := time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)
	cfg := DefaultHeavyConfig()
	cfg.Window = 2 * time.Minute
	cfg.Bytes = 20 << 20
	cfg.Medium = 0
	h := NewHeavy(cfg, t.TempDir(), nil, t.Logf)
	now := base
	h.now = func() time.Time { return now }
	c := conn("unknown-route", "video.example", 0)
	h.Observe([]ConnInfo{c})
	now = now.Add(time.Second)
	c.Download = 30 << 20
	if h.Observe([]ConnInfo{c}) || len(h.List()) != 0 {
		t.Fatalf("traffic without route-chain provenance must not classify a site: %v", h.List())
	}
}

func TestHeavyPersist(t *testing.T) {
	dir := t.TempDir()
	h := NewHeavy(DefaultHeavyConfig(), dir, nil, t.Logf)
	h.Observe([]ConnInfo{conn("v", "rr1---sn-a1.googlevideo.com", 0, "n", "SMART-NEXUS")}) // 首份快照只建立基线
	h.Observe([]ConnInfo{conn("v", "rr1---sn-a1.googlevideo.com", 30<<20, "n", "SMART-NEXUS")})
	h.save()
	h2 := NewHeavy(DefaultHeavyConfig(), dir, nil, t.Logf)
	if l := h2.List(); len(l) != 1 || l[0] != "+.googlevideo.com" {
		t.Fatalf("reloaded list = %v", l)
	}
}

func TestRuleProviderHandlerExpiryRefreshesEmptyHeavyList(t *testing.T) {
	now := time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)
	cfg := DefaultHeavyConfig()
	cfg.TTL = time.Hour
	h := NewHeavy(cfg, t.TempDir(), nil, t.Logf)
	h.now = func() time.Time { return now }
	h.sites["video.example"] = &heavySite{Class: ClassHeavy, Last: now.Add(-cfg.TTL)}
	h.sites["image.example"] = &heavySite{Class: ClassMedium, Last: now}
	h.pending = map[string]bool{}
	handler := h.ruleHandler()
	check := func(path, want string) {
		t.Helper()
		r := httptest.NewRequest(http.MethodGet, path, nil)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != http.StatusOK || w.Body.String() != want {
			t.Fatalf("GET %s: status=%d body=%q, want status=%d body=%q", path, w.Code, w.Body.String(), http.StatusOK, want)
		}
		if got := w.Header().Get("Content-Type"); got != "text/plain; charset=utf-8" {
			t.Fatalf("GET %s Content-Type=%q, want text/plain; charset=utf-8", path, got)
		}
		if got := w.Header().Get("Cache-Control"); got != "no-store" {
			t.Fatalf("GET %s Cache-Control=%q, want no-store", path, got)
		}
	}
	check("/heavy.txt", "video.example\n")
	check("/medium.txt", "image.example\n")
	check("/direct.txt", "")

	// A callback between polls must not serve an expired entry or consume its refresh.
	now = now.Add(time.Nanosecond)
	check("/heavy.txt", "")
	if !h.Observe(nil) || len(h.List(ClassHeavy)) != 0 || len(h.List(ClassMedium)) != 1 {
		t.Fatalf("expired heavy site not removed: heavy=%v medium=%v", h.List(ClassHeavy), h.List(ClassMedium))
	}
	if !h.pending[RuleSetHeavy] || h.pending[RuleSetMedium] {
		t.Fatalf("pending refreshes = %v", h.pending)
	}
	// 空列表应是成功的空响应，不返回旧成员。
	check("/heavy.txt", "")
	check("/medium.txt", "image.example\n")

	var refreshes int
	ctlServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/proxies" {
			_, _ = w.Write([]byte(`{"proxies":{"RM-覆写版本-25":{}}}`))
			return
		}
		if r.Method != http.MethodPut || r.URL.Path != "/providers/rules/rm-heavy" {
			t.Errorf("unexpected controller request: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		refreshes++
		w.WriteHeader(http.StatusNoContent)
	}))
	defer ctlServer.Close()
	h.ctl = newHTTPCtl(ctlServer.URL, "")
	mockBoundRules(t, h)
	if !h.notify() || h.pending[RuleSetHeavy] || refreshes != 1 {
		t.Fatalf("refresh result: pending=%v requests=%d", h.pending, refreshes)
	}
}

func TestHeavyExpiryAcrossFailedSnapshots(t *testing.T) {
	dir := t.TempDir()
	const saved = `{
		"old.example.com":{"last":"2026-01-01T10:00:00Z","last_trial":"2026-01-01T10:00:00Z"},
		"video.example.com":{"class":"heavy","last":"2026-01-01T11:30:00Z"},
		"old-image.example.com":{"class":"medium","last":"2026-01-01T10:00:00Z"},
		"image.example.com":{"class":"medium","last":"2026-01-01T12:00:00Z"}
	}`
	if err := os.WriteFile(filepath.Join(dir, "heavy.json"), []byte(saved), 0o600); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	cfg := DefaultHeavyConfig()
	cfg.TTL, cfg.Poll = time.Hour, time.Millisecond
	h := NewHeavy(cfg, dir, nil, t.Logf)
	h.now = func() time.Time { return now }
	handler := h.ruleHandler()
	get := func(path string) string {
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		if w.Code != http.StatusOK {
			t.Errorf("GET %s: status=%d", path, w.Code)
		}
		return w.Body.String()
	}
	// The listener can be read before poll starts or any snapshot succeeds.
	if get("/heavy.txt") != "video.example.com\n" || get("/medium.txt") != "image.example.com\n" {
		t.Fatalf("unexpected restored lists: %v", h.List())
	}
	mockBoundRules(t, h)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	reads, puts := 0, 0
	h.ctl = &Ctl{base: "http://controller.example.com", rt: func(r *http.Request) (*http.Response, error) {
		w := httptest.NewRecorder()
		switch r.Method + " " + r.URL.Path {
		case "GET /connections":
			reads++
			if reads == 2 {
				now = now.Add(31 * time.Minute) // first PUT succeeded; a new expiry must requeue it
			}
			if reads == 4 {
				cancel() // stop before rediscovery
			}
			w.WriteHeader(http.StatusServiceUnavailable)
		case "GET /proxies":
			fmt.Fprintf(w, `{"proxies":{"RM-覆写版本-%d":{}}}`, OverrideVersion)
		case "PUT /providers/rules/rm-heavy":
			puts++
			want := ""
			if reads == 1 {
				want = "video.example.com\n"
			}
			if got := get("/heavy.txt"); got != want || puts != reads {
				t.Errorf("gap %d PUT %d: callback=%q, want %q", reads, puts, got, want)
			}
			if puts == 2 {
				w.WriteHeader(http.StatusServiceUnavailable) // retry the empty list on the next gap
			} else {
				w.WriteHeader(http.StatusNoContent)
			}
		default:
			t.Errorf("unexpected request during gap: %s %s", r.Method, r.URL.Path)
			cancel()
			w.WriteHeader(http.StatusForbidden)
		}
		return w.Result(), nil
	}}
	h.poll(ctx)
	if puts != 3 || h.pending[RuleSetHeavy] || !h.pending[RuleSetMedium] || !h.pending[RuleSetDirect] {
		t.Fatalf("puts=%d pending=%v", puts, h.pending)
	}
	restored := NewHeavy(cfg, dir, nil, t.Logf)
	if len(restored.sites) != 1 || restored.sites["image.example.com"] == nil || restored.trialDue("old.example.com", now) {
		t.Fatal("expiry did not persist the remaining site and independent trial cooldown")
	}
}

func TestHeavyExpiresBeforeRelearning(t *testing.T) {
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	h := NewHeavy(DefaultHeavyConfig(), t.TempDir(), nil, t.Logf)
	h.now = func() time.Time { return now }
	h.Observe(nil) // establish baseline
	const host = "media.example.com"
	h.sites[host] = &heavySite{Class: ClassHeavy, Last: now.Add(-h.cfg.TTL - time.Second)}
	if !h.Observe([]ConnInfo{conn("new", host, h.cfg.Medium, "node", "SMART-NEXUS")}) ||
		len(h.List(ClassMedium)) != 1 || !h.pending[RuleSetHeavy] || !h.pending[RuleSetMedium] {
		t.Fatalf("fresh medium traffic must not renew expired heavy status: heavy=%v medium=%v pending=%v", h.List(ClassHeavy), h.List(ClassMedium), h.pending)
	}
}

func TestTrialRestoresWithoutGoodSnapshot(t *testing.T) {
	for _, mode := range []string{"malformed", "stalled", "no tick"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			cfg := DefaultHeavyConfig()
			cfg.Port, cfg.Poll = 0, 10*time.Millisecond
			if mode == "no tick" {
				cfg.Poll = time.Hour
			}
			h := NewHeavy(cfg, t.TempDir(), nil, t.Logf)
			const host = "images.example.com"
			var reads, puts atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				switch req.Method + " " + req.URL.Path {
				case "GET /connections":
					if reads.Add(1) >= 4 { // stop before controller rediscovery even on failure
						cancel()
					}
					if mode == "stalled" {
						select {
						case <-req.Context().Done():
						case <-ctx.Done():
						}
					}
					fmt.Fprint(w, `{}`)
				case "GET /proxies":
					fmt.Fprint(w, `{"proxies":{"RM-覆写版本-25":{}}}`)
				case "PUT /providers/rules/rm-heavy":
					if list := h.List(ClassHeavy); len(list) != 1 || list[0] != host {
						t.Errorf("refresh still excludes the trial host: %v", list)
					}
					if puts.Add(1) == 1 && mode == "malformed" {
						w.WriteHeader(http.StatusServiceUnavailable)
						return
					}
					w.WriteHeader(http.StatusNoContent)
					cancel()
				default:
					t.Errorf("unexpected action: %s %s", req.Method, req.URL.Path)
					cancel()
				}
			}))
			defer srv.Close()
			h.ctl = newHTTPCtl(srv.URL, "")
			h.sites[host] = &heavySite{Class: ClassHeavy, Last: time.Now()}
			h.trial = transferTrial{host: host, start: time.Now().Add(-transferTrialLimit + 200*time.Millisecond)}
			mockBoundRules(t, h) // Exercise polling without listening on the production port.
			h.poll(ctx)
			if ctx.Err() == context.DeadlineExceeded || h.pending[RuleSetHeavy] || h.trial.host != "" || puts.Load() == 0 ||
				(mode == "malformed" && puts.Load() != 2) || (mode == "stalled" && reads.Load() == 0) {
				t.Fatalf("trial was not restored: reads=%d puts=%d pending=%v", reads.Load(), puts.Load(), h.pending)
			}
		})
	}
}

// Provider tests emulate a bound rule server; constructing Heavy alone must not
// authorize refreshes, even when configured for the default port.
func newProviderTestHeavy(t *testing.T, url string, logf func(string, ...any)) *Heavy {
	t.Helper()
	h := NewHeavy(DefaultHeavyConfig(), t.TempDir(), newHTTPCtl(url, ""), logf)
	mockBoundRules(t, h)
	return h
}

func TestNotifySkipsConflictedProviderAndResumesAfterMarkerRemoval(t *testing.T) {
	for _, blocked := range []string{RuleSetHeavy, RuleSetMedium, RuleSetDirect} {
		t.Run(blocked, func(t *testing.T) {
			conflict := atomic.Bool{}
			conflict.Store(true)
			var mu sync.Mutex
			refreshed := map[string]int{}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet && r.URL.Path == "/proxies" {
					if conflict.Load() {
						_, _ = fmt.Fprintf(w, `{"proxies":{"RM-覆写版本-25":{},"RM-RouteMind-ProviderConflict-%s":{}}}`, blocked)
					} else {
						_, _ = w.Write([]byte(`{"proxies":{"RM-覆写版本-25":{}}}`))
					}
					return
				}
				if r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, "/providers/rules/") {
					name := strings.TrimPrefix(r.URL.Path, "/providers/rules/")
					mu.Lock()
					refreshed[name]++
					mu.Unlock()
					w.WriteHeader(http.StatusNoContent)
					return
				}
				t.Errorf("unexpected controller request: %s %s", r.Method, r.URL.Path)
				w.WriteHeader(http.StatusNotFound)
			}))
			defer server.Close()

			now := time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)
			h := newProviderTestHeavy(t, server.URL, t.Logf)
			h.now = func() time.Time { return now }
			h.pending[RuleSetHeavy], h.pending[RuleSetMedium], h.pending[RuleSetDirect] = true, true, true
			if h.notify() {
				t.Fatal("blocked pending provider must not report a fully successful refresh")
			}
			mu.Lock()
			blockedRefreshes := refreshed[blocked]
			for name, count := range refreshed {
				if name != blocked && count != 1 {
					t.Errorf("unconflicted provider %s refreshed %d times, want 1", name, count)
				}
			}
			mu.Unlock()
			if blockedRefreshes != 0 || !h.pending[blocked] {
				t.Fatalf("conflicted provider %s must remain pending until its latest list is refreshed: count=%d pending=%v", blocked, blockedRefreshes, h.pending)
			}

			// A new local list change during the conflict remains pending but is
			// not refreshed. Once the marker disappears, it must be refreshed.
			h.markPendingLocked(blocked)
			if h.notify() || !h.pending[blocked] {
				t.Fatalf("changed conflicted provider %s must remain deferred: pending=%v", blocked, h.pending)
			}

			conflict.Store(false)
			now = now.Add(time.Second)
			trigger := RuleSetHeavy
			if blocked == RuleSetHeavy {
				trigger = RuleSetMedium
			}
			h.pending[trigger] = true
			if !h.notify() {
				t.Fatal("provider should refresh after conflict marker disappears")
			}
			mu.Lock()
			blockedRefreshes = refreshed[blocked]
			mu.Unlock()
			if blockedRefreshes != 1 || h.pending[blocked] {
				t.Fatalf("provider did not resume after conflict removal: count=%d pending=%v", blockedRefreshes, h.pending)
			}
		})
	}
}

func TestNotifyRechecksConflictBeforeEachProviderPut(t *testing.T) {
	conflict := atomic.Bool{}
	var proxyReads, heavyRefreshes, mediumRefreshes atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/proxies" {
			proxyReads.Add(1)
			if conflict.Load() {
				_, _ = w.Write([]byte(`{"proxies":{"RM-覆写版本-25":{},"RM-RouteMind-ProviderConflict-rm-medium":{}}}`))
			} else {
				_, _ = w.Write([]byte(`{"proxies":{"RM-覆写版本-25":{}}}`))
			}
			return
		}
		if r.Method == http.MethodPut && r.URL.Path == "/providers/rules/rm-heavy" {
			heavyRefreshes.Add(1)
			conflict.Store(true)
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if r.Method == http.MethodPut && r.URL.Path == "/providers/rules/rm-medium" {
			mediumRefreshes.Add(1)
			w.WriteHeader(http.StatusNoContent)
			return
		}
		t.Errorf("unexpected controller request: %s %s", r.Method, r.URL.Path)
		w.WriteHeader(http.StatusNotFound)
	}))
	defer server.Close()

	h := newProviderTestHeavy(t, server.URL, t.Logf)
	h.pending[RuleSetHeavy], h.pending[RuleSetMedium] = true, true
	if h.notify() {
		t.Fatal("a conflict appearing during a refresh batch must make the batch incomplete")
	}
	if proxyReads.Load() != 3 || heavyRefreshes.Load() != 1 || mediumRefreshes.Load() != 0 {
		t.Fatalf("each PUT must have a fresh status check: reads=%d heavy=%d medium=%d", proxyReads.Load(), heavyRefreshes.Load(), mediumRefreshes.Load())
	}
	if h.pending[RuleSetHeavy] || !h.pending[RuleSetMedium] || !h.providerDisabled[RuleSetMedium] {
		t.Fatalf("new conflict must suppress but retain the remaining provider refresh: pending=%v disabled=%v", h.pending, h.providerDisabled)
	}
}

func TestNotifyStopsBatchIfProviderStateReadFailsBetweenPuts(t *testing.T) {
	failReads := atomic.Bool{}
	var proxyReads, heavyRefreshes, mediumRefreshes atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/proxies" {
			proxyReads.Add(1)
			if failReads.Load() {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			_, _ = w.Write([]byte(`{"proxies":{"RM-覆写版本-25":{}}}`))
			return
		}
		if r.Method == http.MethodPut && r.URL.Path == "/providers/rules/rm-heavy" {
			heavyRefreshes.Add(1)
			failReads.Store(true)
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if r.Method == http.MethodPut && r.URL.Path == "/providers/rules/rm-medium" {
			mediumRefreshes.Add(1)
			w.WriteHeader(http.StatusNoContent)
			return
		}
		t.Errorf("unexpected controller request: %s %s", r.Method, r.URL.Path)
		w.WriteHeader(http.StatusNotFound)
	}))
	defer server.Close()

	h := newProviderTestHeavy(t, server.URL, t.Logf)
	h.pending[RuleSetHeavy], h.pending[RuleSetMedium] = true, true
	if h.notify() {
		t.Fatal("status read failure between provider PUTs must make the batch incomplete")
	}
	if proxyReads.Load() != 3 || heavyRefreshes.Load() != 1 || mediumRefreshes.Load() != 0 {
		t.Fatalf("state-read failure must block remaining PUTs: reads=%d heavy=%d medium=%d", proxyReads.Load(), heavyRefreshes.Load(), mediumRefreshes.Load())
	}
	if h.pending[RuleSetHeavy] || !h.pending[RuleSetMedium] {
		t.Fatalf("completed provider should clear pending but unreadable provider stays pending: %v", h.pending)
	}
}

func TestNotifyRechecksDisabledProviderAfterConflictCacheExpires(t *testing.T) {
	conflict := atomic.Bool{}
	conflict.Store(true)
	var now = time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)
	var proxyReads, refreshes atomic.Int32
	var h *Heavy
	var fetchedList atomic.Value
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/proxies" {
			proxyReads.Add(1)
			if conflict.Load() {
				_, _ = w.Write([]byte(`{"proxies":{"RM-覆写版本-25":{},"RM-RouteMind-ProviderConflict-rm-heavy":{}}}`))
			} else {
				_, _ = w.Write([]byte(`{"proxies":{"RM-覆写版本-25":{}}}`))
			}
			return
		}
		if r.Method == http.MethodPut && r.URL.Path == "/providers/rules/rm-heavy" {
			refreshes.Add(1)
			list := httptest.NewRecorder()
			h.ruleHandler().ServeHTTP(list, httptest.NewRequest(http.MethodGet, "/heavy.txt", nil))
			fetchedList.Store(list.Body.String())
			w.WriteHeader(http.StatusNoContent)
			return
		}
		t.Errorf("unexpected controller request: %s %s", r.Method, r.URL.Path)
		w.WriteHeader(http.StatusNotFound)
	}))
	defer server.Close()

	h = newProviderTestHeavy(t, server.URL, t.Logf)
	h.now = func() time.Time { return now }
	h.sites["old.example.test"] = &heavySite{Class: ClassHeavy, First: now, Last: now, Hits: 1}
	if !h.notify() || !h.providerDisabled[RuleSetHeavy] || h.pending[RuleSetHeavy] || proxyReads.Load() != 1 || refreshes.Load() != 0 {
		t.Fatalf("conflict state should be discovered even before a list change: pending=%v disabled=%v reads=%d refreshes=%d", h.pending, h.providerDisabled, proxyReads.Load(), refreshes.Load())
	}
	h.mu.Lock()
	delete(h.sites, "old.example.test")
	h.sites["latest.example.test"] = &heavySite{Class: ClassHeavy, First: now, Last: now, Hits: 1}
	h.markPendingLocked(RuleSetHeavy) // a local group/list change occurs after conflict discovery
	h.mu.Unlock()
	if h.notify() || !h.pending[RuleSetHeavy] || proxyReads.Load() != 1 || refreshes.Load() != 0 {
		t.Fatalf("conflict should suppress refresh but retain the new local list: pending=%v reads=%d refreshes=%d", h.pending, proxyReads.Load(), refreshes.Load())
	}

	conflict.Store(false)
	now = now.Add(29 * time.Second)
	if h.notify() || !h.pending[RuleSetHeavy] || proxyReads.Load() != 1 || refreshes.Load() != 0 {
		t.Fatalf("cached conflict state should remain in effect and report pending before 30 seconds: pending=%v reads=%d refreshes=%d", h.pending, proxyReads.Load(), refreshes.Load())
	}

	now = now.Add(time.Second)
	if !h.notify() || proxyReads.Load() != 3 || refreshes.Load() != 1 || h.pending[RuleSetHeavy] {
		t.Fatalf("provider should resume after the conflict-state cache expires: pending=%v reads=%d refreshes=%d", h.pending, proxyReads.Load(), refreshes.Load())
	}
	if got, _ := fetchedList.Load().(string); got != "latest.example.test\n" {
		t.Fatalf("provider refresh must consume the newest local list, got %q", got)
	}
}

func TestNotifySkipsAllProvidersWhenContainerMarkerIsPresent(t *testing.T) {
	invalid := atomic.Bool{}
	invalid.Store(true)
	var mu sync.Mutex
	refreshed := map[string]int{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/proxies" {
			if invalid.Load() {
				_, _ = w.Write([]byte(`{"proxies":{"RM-覆写版本-25":{},"RM-RouteMind-ProviderConflict-all":{}}}`))
			} else {
				_, _ = w.Write([]byte(`{"proxies":{"RM-覆写版本-25":{}}}`))
			}
			return
		}
		if r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, "/providers/rules/") {
			name := strings.TrimPrefix(r.URL.Path, "/providers/rules/")
			mu.Lock()
			refreshed[name]++
			mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer server.Close()

	now := time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)
	h := newProviderTestHeavy(t, server.URL, t.Logf)
	h.now = func() time.Time { return now }
	h.pending[RuleSetHeavy], h.pending[RuleSetMedium], h.pending[RuleSetDirect] = true, true, true
	notifyOK := h.notify()
	mu.Lock()
	refreshedCount := len(refreshed)
	mu.Unlock()
	if notifyOK || refreshedCount != 0 || !h.pending[RuleSetHeavy] || !h.pending[RuleSetMedium] || !h.pending[RuleSetDirect] {
		t.Fatalf("invalid container must disable all refreshes but retain the outstanding lists: pending=%v refreshed=%v", h.pending, refreshed)
	}

	invalid.Store(false)
	now = now.Add(31 * time.Second)
	if !h.notify() {
		t.Fatal("all RouteMind providers should refresh after the container marker disappears")
	}
	mu.Lock()
	defer mu.Unlock()
	for _, name := range []string{RuleSetHeavy, RuleSetMedium, RuleSetDirect} {
		if refreshed[name] != 1 || h.pending[name] {
			t.Errorf("provider %s was not resumed: refreshed=%v pending=%v", name, refreshed, h.pending)
		}
	}
}

func TestNotifyFailsClosedUntilConflictAwareOverrideIsLoaded(t *testing.T) {
	for _, initial := range []struct {
		name       string
		version    int
		marker     string
		hasVersion bool
	}{
		{name: "missing-version"},
		{name: "old-version", version: OverrideVersion - 1, hasVersion: true},
		{name: "noncanonical-version", marker: "RM-覆写版本-+25", hasVersion: true},
	} {
		t.Run(initial.name, func(t *testing.T) {
			version := atomic.Int32{}
			version.Store(int32(initial.version))
			marker := atomic.Value{}
			marker.Store(initial.marker)
			hasVersion := atomic.Bool{}
			hasVersion.Store(initial.hasVersion)
			var proxyReads, refreshes, warnings atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet && r.URL.Path == "/proxies" {
					proxyReads.Add(1)
					if !hasVersion.Load() {
						_, _ = w.Write([]byte(`{"proxies":{}}`))
					} else if name := marker.Load().(string); name != "" {
						_, _ = fmt.Fprintf(w, `{"proxies":{"%s":{}}}`, name)
					} else {
						_, _ = fmt.Fprintf(w, `{"proxies":{"RM-覆写版本-%d":{}}}`, version.Load())
					}
					return
				}
				if r.Method == http.MethodPut && r.URL.Path == "/providers/rules/rm-heavy" {
					refreshes.Add(1)
					w.WriteHeader(http.StatusNoContent)
					return
				}
				t.Errorf("unexpected controller request: %s %s", r.Method, r.URL.Path)
				w.WriteHeader(http.StatusNotFound)
			}))
			defer server.Close()

			now := time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)
			logf := func(format string, args ...any) {
				if strings.Contains(fmt.Sprintf(format, args...), "暂不刷新动态 provider") {
					warnings.Add(1)
				}
			}
			h := newProviderTestHeavy(t, server.URL, logf)
			h.now = func() time.Time { return now }
			h.pending[RuleSetHeavy] = true
			if h.notify() || !h.pending[RuleSetHeavy] || proxyReads.Load() != 1 || refreshes.Load() != 0 || warnings.Load() != 1 {
				t.Fatalf("unverified override must fail closed and warn once: pending=%v reads=%d refreshes=%d warnings=%d", h.pending, proxyReads.Load(), refreshes.Load(), warnings.Load())
			}

			now = now.Add(time.Second)
			if h.notify() || proxyReads.Load() != 1 || refreshes.Load() != 0 || warnings.Load() != 1 {
				t.Fatalf("cached unknown state must continue blocking without warning repeatedly: pending=%v reads=%d refreshes=%d warnings=%d", h.pending, proxyReads.Load(), refreshes.Load(), warnings.Load())
			}

			now = now.Add(29 * time.Second)
			if h.notify() || proxyReads.Load() != 2 || refreshes.Load() != 0 || warnings.Load() != 1 {
				t.Fatalf("a repeated unverified-state check must remain fail-closed and warn only once: pending=%v reads=%d refreshes=%d warnings=%d", h.pending, proxyReads.Load(), refreshes.Load(), warnings.Load())
			}

			hasVersion.Store(true)
			marker.Store("")
			version.Store(int32(OverrideVersion))
			now = now.Add(30 * time.Second)
			if !h.notify() || h.pending[RuleSetHeavy] || proxyReads.Load() != 4 || refreshes.Load() != 1 {
				t.Fatalf("provider should resume after conflict-aware override loads: pending=%v reads=%d refreshes=%d", h.pending, proxyReads.Load(), refreshes.Load())
			}
		})
	}
}

func TestNotifyFailsClosedIfProviderStateBecomesUnavailableBeforeRefresh(t *testing.T) {
	failReads := atomic.Bool{}
	var proxyReads, refreshes atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/proxies" {
			proxyReads.Add(1)
			if failReads.Load() {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			_, _ = w.Write([]byte(`{"proxies":{"RM-覆写版本-25":{}}}`))
			return
		}
		if r.Method == http.MethodPut && r.URL.Path == "/providers/rules/rm-heavy" {
			refreshes.Add(1)
			w.WriteHeader(http.StatusNoContent)
			return
		}
		t.Errorf("unexpected controller request: %s %s", r.Method, r.URL.Path)
		w.WriteHeader(http.StatusNotFound)
	}))
	defer server.Close()

	h := newProviderTestHeavy(t, server.URL, t.Logf)
	h.pending[RuleSetHeavy] = true
	if !h.notify() || proxyReads.Load() != 2 || refreshes.Load() != 1 || h.pending[RuleSetHeavy] {
		t.Fatalf("initial known state should allow the pending refresh: pending=%v reads=%d refreshes=%d", h.pending, proxyReads.Load(), refreshes.Load())
	}

	failReads.Store(true)
	h.pending[RuleSetHeavy] = true
	if h.notify() || proxyReads.Load() != 3 || refreshes.Load() != 1 || !h.pending[RuleSetHeavy] {
		t.Fatalf("a fresh status-read failure must block the next PUT: pending=%v reads=%d refreshes=%d", h.pending, proxyReads.Load(), refreshes.Load())
	}
}

func TestNotifyFailsClosedWhenProviderMarkerStateIsUnavailable(t *testing.T) {
	var refreshes atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/proxies" {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		if r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, "/providers/rules/") {
			refreshes.Add(1)
			w.WriteHeader(http.StatusNoContent)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer server.Close()

	h := newProviderTestHeavy(t, server.URL, t.Logf)
	h.pending[RuleSetHeavy] = true
	if h.notify() || !h.pending[RuleSetHeavy] || refreshes.Load() != 0 {
		t.Fatalf("provider status failure must fail closed: pending=%v refreshes=%d", h.pending, refreshes.Load())
	}
}

func TestNotifyFailsClosedOnMalformedProviderStatusJSON(t *testing.T) {
	var refreshes atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/proxies" {
			_, _ = w.Write([]byte(`{"proxies":{"RM-覆写版本-25":{}}} trailing`))
			return
		}
		if r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, "/providers/rules/") {
			refreshes.Add(1)
			w.WriteHeader(http.StatusNoContent)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer server.Close()

	h := newProviderTestHeavy(t, server.URL, t.Logf)
	h.pending[RuleSetHeavy] = true
	if h.notify() || !h.pending[RuleSetHeavy] || refreshes.Load() != 0 {
		t.Fatalf("malformed status response containing a valid v24 prefix must fail closed: pending=%v refreshes=%d", h.pending, refreshes.Load())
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

func TestHeavyCapacityWithFutureAndEqualTimes(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, max := range []int{1, 0, -1} {
		h := NewHeavy(HeavyConfig{Window: time.Minute, Bytes: 20 << 20, TTL: time.Hour, Max: max}, t.TempDir(), nil, t.Logf)
		h.now = func() time.Time { return now }
		h.sites["b.example"] = &heavySite{Class: ClassHeavy, Last: now.Add(time.Minute)}
		h.sites["a.example"] = &heavySite{Class: ClassMedium, Last: now.Add(time.Minute)}
		if !h.Observe(nil) {
			t.Fatalf("max %d: expected eviction", max)
		}
		if max == 1 {
			if got := h.List(); len(got) != 1 || got[0] != "b.example" {
				t.Fatalf("tie eviction: %v", got)
			}
			if !h.pending[RuleSetMedium] {
				t.Fatal("eviction must refresh removed class")
			}
		} else if len(h.List()) != 0 {
			t.Fatalf("max %d: expected empty", max)
		}
	}
}

func TestHeavyLoadNullSite(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "heavy.json"), []byte(`{"bad.example":null,"missing.example":{"class":"heavy"}}`), 0600); err != nil {
		t.Fatal(err)
	}
	h := NewHeavy(DefaultHeavyConfig(), dir, nil, t.Logf)
	if len(h.List()) != 0 || !h.dirty {
		t.Fatal("invalid entry should be removed and scheduled for persistence")
	}
	h.Observe(nil)
}

func TestHeavyWindowDropsSamplesFromFutureAfterClockRollback(t *testing.T) {
	base := time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)
	cfg := DefaultHeavyConfig()
	cfg.Window = 2 * time.Minute
	cfg.Bytes = 20 << 20
	cfg.Medium = 0
	h := NewHeavy(cfg, t.TempDir(), nil, t.Logf)
	now := base
	h.now = func() time.Time { return now }
	c := conn("video", "video.example", 0, "node", "SMART-NEXUS")
	h.Observe([]ConnInfo{c}) // startup baseline

	now = base.Add(time.Minute)
	c.Download = 15 << 20
	if h.Observe([]ConnInfo{c}) || len(h.List()) != 0 {
		t.Fatal("15 MB is below the heavy threshold")
	}

	now = base // clock moved backwards; the previous sample is now in the future
	if h.Observe([]ConnInfo{c}) || len(h.List()) != 0 {
		t.Fatalf("future-dated sample must be discarded after clock rollback: %v", h.List())
	}

	now = base.Add(30 * time.Second)
	c.Download += 6 << 20
	if h.Observe([]ConnInfo{c}) || len(h.List()) != 0 {
		t.Fatalf("pre-rollback bytes must not combine with the new window: %v", h.List())
	}
}

func TestHeavyObservationGapDoesNotCountUnobservedBytes(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	h := NewHeavy(DefaultHeavyConfig(), t.TempDir(), nil, t.Logf)
	h.now = func() time.Time { return now }
	mk := func(n int64) ConnInfo { return conn("a", "file.example", n, "node", "SMART-NEXUS") }
	h.Observe([]ConnInfo{mk(1 << 20)})
	h.observationGap()
	now = now.Add(time.Minute)
	if h.Observe([]ConnInfo{mk(100 << 20)}) || len(h.List()) != 0 {
		t.Fatalf("must not classify traffic during the gap: %v", h.List())
	}
	now = now.Add(2 * time.Second)
	if !h.Observe([]ConnInfo{mk(121 << 20)}) || len(h.List(ClassHeavy)) != 1 {
		t.Fatalf("observed post-gap traffic should still classify: %v", h.List())
	}
}

func TestHeavyStartupDoesNotCountExistingConnectionLifetime(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	h := NewHeavy(DefaultHeavyConfig(), t.TempDir(), nil, t.Logf)
	h.now = func() time.Time { return now }
	c := conn("existing", "file.example", 1<<30, "node", "SMART-NEXUS")
	if h.Observe([]ConnInfo{c}) || len(h.List()) != 0 {
		t.Fatal("existing historical bytes must not trigger classification")
	}
	now = now.Add(2 * time.Second)
	c.Download += 21 << 20
	if !h.Observe([]ConnInfo{c}) || len(h.List(ClassHeavy)) != 1 {
		t.Fatal("newly observed traffic should classify")
	}
}
