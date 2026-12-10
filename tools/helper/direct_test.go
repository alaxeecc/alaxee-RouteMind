package main

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"
)

type fakeProbe struct {
	direct map[string]probeRes
	proxy  map[string]probeRes
	calls  int
}

func (f *fakeProbe) probe(_ context.Context, port int, host string) probeRes {
	f.calls++
	m := f.direct
	if port != 47897 {
		m = f.proxy
	}
	if r, ok := m[host]; ok {
		return r
	}
	return probeRes{err: errors.New("connection reset")}
}

func newTestDirect(now *time.Time, fp *fakeProbe) *Direct {
	d := NewDirect(DefaultDirectConfig(), "", func(string, ...any) {})
	d.now = func() time.Time { return *now }
	d.gap = 0
	d.Probe = fp.probe
	return d
}

func drain(d *Direct) {
	for {
		d.mu.Lock()
		if len(d.queue) == 0 {
			d.mu.Unlock()
			return
		}
		site := d.queue[0]
		d.queue = d.queue[1:]
		d.mu.Unlock()
		d.verify(context.Background(), site)
	}
}

func ok200(ms int) probeRes { return probeRes{status: 200, dur: time.Duration(ms) * time.Millisecond} }

func TestRacerTroubleNeedsShare(t *testing.T) {
	now := time.Date(2026, 11, 22, 20, 0, 0, 0, time.UTC)
	r := &Racer{now: func() time.Time { return now }}
	for i := 0; i < 100; i++ {
		r.noteTrouble("a.example", "a.example", i < 2)
	}
	for i := 0; i < 4; i++ {
		r.noteTrouble("b.example", "b.example", i < 3)
	}
	r.noteTrouble("c.example", "c.example", true)
	got := r.TroubleSites()
	if len(got) != 1 || got[0].Site != "b.example" || got[0].Bad != 3 {
		t.Fatalf("got %+v", got)
	}
	now = now.Add(25 * time.Hour)
	if got := r.TroubleSites(); len(got) != 0 {
		t.Fatalf("after 25h got %+v", got)
	}
}

func TestDirectLegOnlyAfterVerification(t *testing.T) {
	now := time.Date(2026, 11, 22, 20, 0, 0, 0, time.UTC)
	fp := &fakeProbe{
		direct: map[string]probeRes{
			"ok.example":     ok200(300),
			"slow.example":   ok200(4000),
			"region.example": {status: 403, dur: 200 * time.Millisecond},
			"geo.example":    {status: 302, loc: "https://geo.example/cn/", dur: 200 * time.Millisecond},
		},
		proxy: map[string]probeRes{
			"ok.example":     ok200(900),
			"region.example": ok200(900),
			"geo.example":    {status: 302, loc: "https://www.geo.example/us/", dur: 900 * time.Millisecond},
		},
	}
	d := newTestDirect(&now, fp)
	for _, h := range []string{"ok.example", "slow.example", "region.example", "geo.example", "blocked.example"} {
		if d.Leg(h, h) {
			t.Fatalf("%s: direct leg before verification", h)
		}
	}
	drain(d)
	want := map[string]bool{"ok.example": true}
	for _, h := range []string{"ok.example", "slow.example", "region.example", "geo.example", "blocked.example"} {
		if got := d.Leg(h, h); got != want[h] {
			t.Fatalf("%s: leg = %v", h, got)
		}
	}
	if d.Sites["region.example"].State != dsDiffers || d.Sites["geo.example"].State != dsDiffers {
		t.Fatal("region/geo redirect differences not detected")
	}
	if d.Sites["blocked.example"].State != dsBad || d.Sites["slow.example"].State != dsBad {
		t.Fatal("blocked/slow not marked bad")
	}
	// 没在队列里：被拒绝的不会马上重试
	if len(d.queue) != 0 {
		t.Fatalf("queue %v", d.queue)
	}
	// 6 小时后再试
	now = now.Add(7 * time.Hour)
	d.Leg("blocked.example", "blocked.example")
	if len(d.queue) != 1 {
		t.Fatal("bad site not retried after cooldown")
	}
}

func TestDirectVerificationRequiresStableRedirect(t *testing.T) {
	now := time.Date(2026, 11, 22, 20, 0, 0, 0, time.UTC)
	d := newTestDirect(&now, &fakeProbe{})
	directCalls := 0
	d.Probe = func(_ context.Context, port int, _ string) probeRes {
		if port == d.cfg.Port {
			directCalls++
			loc := "https://unstable.example/region-a/"
			if directCalls == 2 {
				loc = "https://unstable.example/region-b/"
			}
			return probeRes{status: 302, loc: loc, dur: 200 * time.Millisecond}
		}
		return probeRes{status: 302, loc: "https://unstable.example/region-a/", dur: 300 * time.Millisecond}
	}
	d.Leg("unstable.example", "unstable.example")
	drain(d)
	if s := d.Sites["unstable.example"]; s == nil || s.State == dsOK {
		t.Fatal("inconsistent direct redirects must not pass verification")
	}
	if d.Leg("unstable.example", "unstable.example") {
		t.Fatal("unstable direct target must not be raced")
	}
}

func TestDirectRaceFailuresPause(t *testing.T) {
	now := time.Date(2026, 11, 22, 20, 0, 0, 0, time.UTC)
	fp := &fakeProbe{direct: map[string]probeRes{"x.example": ok200(200)}, proxy: map[string]probeRes{"x.example": ok200(800)}}
	d := newTestDirect(&now, fp)
	d.Leg("x.example", "x.example")
	drain(d)
	d.Result("x.example", -1, false, true, false)
	d.Result("x.example", -1, false, true, false)
	d.Result("x.example", 300*time.Millisecond, false, true, false) // 成功一次就清零
	d.Result("x.example", -1, false, true, false)
	d.Result("x.example", -1, false, true, false)
	if !d.Leg("x.example", "x.example") {
		t.Fatal("paused too early")
	}
	d.Result("x.example", -1, false, true, false)
	if d.Leg("x.example", "x.example") {
		t.Fatal("not paused after 3 consecutive failures")
	}
	if u := d.Sites["x.example"].Until.Sub(now); u < 6*time.Hour-time.Minute || u > 6*time.Hour+time.Minute {
		t.Fatalf("pause %v", u)
	}
	// 可疑放弃 → 马上暂停，第二次 1 天
	now = now.Add(7 * time.Hour)
	d.Leg("x.example", "x.example")
	drain(d)
	if !d.Leg("x.example", "x.example") {
		t.Fatal("not re-verified")
	}
	d.Result("x.example", 0, false, false, true)
	if d.Leg("x.example", "x.example") || d.Sites["x.example"].Until.Sub(now) < 23*time.Hour {
		t.Fatal("give-up did not pause for a day")
	}
}

func TestDirectWholeSiteOnlyWhenProxyBroken(t *testing.T) {
	now := time.Date(2026, 11, 22, 20, 0, 0, 0, time.UTC)
	fp := &fakeProbe{
		direct: map[string]probeRes{"cf.example": ok200(300), "fine.example": ok200(300), "flaky.example": ok200(300)},
		proxy:  map[string]probeRes{"cf.example": {status: 403, dur: time.Second}, "fine.example": ok200(700), "flaky.example": ok200(700)},
	}
	d := newTestDirect(&now, fp)
	for _, h := range []string{"cf.example", "fine.example", "flaky.example"} {
		d.Leg(h, h)
	}
	drain(d)
	for i := 0; i < 8; i++ {
		d.Result("flaky.example", 200*time.Millisecond, true, true, false) // Smart 一直没回应
		d.Result("fine.example", 200*time.Millisecond, false, true, false)
	}
	d.promote()
	l := d.List()
	if len(l) != 2 || l[0] != "cf.example" || l[1] != "flaky.example" {
		t.Fatalf("whole list %v", l)
	}
	if !d.TakeChanged() {
		t.Fatal("change not flagged")
	}
	// 整个网站直连时卡住 2 次 → 撤回并暂停；模拟助手已稳定观察一段时间。
	d.rebaseline = false
	conn := func(id string) ConnInfo {
		c := ConnInfo{ID: id, Upload: 600, RulePayload: RuleSetDirect, StartRaw: now.Format(time.RFC3339Nano)}
		c.Metadata.Host = "cf.example"
		return c
	}
	d.Observe([]ConnInfo{conn("1")})
	now = now.Add(9 * time.Second)
	d.Observe([]ConnInfo{conn("1")})
	d.Observe([]ConnInfo{conn("2")})
	now = now.Add(9 * time.Second)
	d.Observe([]ConnInfo{conn("2")})
	if l := d.List(); len(l) != 1 || l[0] != "flaky.example" {
		t.Fatalf("after stalls %v", l)
	}
	if d.Leg("cf.example", "cf.example") {
		t.Fatal("stalled site still raced direct")
	}
	// 1 天后整个网站直连到期
	now = now.Add(25 * time.Hour)
	d.promote()
	if l := d.List(); len(l) != 0 {
		t.Fatalf("whole not expired: %v", l)
	}
	// 重新验证（代理正常）后不再整个网站直连，但仍参加直连竞速
	drain(d)
	d.promote()
	if l := d.List(); len(l) != 0 || !d.Leg("flaky.example", "flaky.example") {
		t.Fatalf("after re-verify %v", l)
	}
}

func TestDirectPromotePersistsWholeSiteTransitions(t *testing.T) {
	now := time.Date(2026, 11, 22, 20, 0, 0, 0, time.UTC)
	dir := t.TempDir()
	cfg := DefaultDirectConfig()
	d := NewDirect(cfg, dir, func(string, ...any) {})
	d.now = func() time.Time { return now }
	d.Sites["proxy-broken.example"] = &dsite{Host: "proxy-broken.example", State: dsOK, Until: now.Add(time.Hour), ProxyBad: true}
	d.promote()
	until := d.Sites["proxy-broken.example"].Whole
	if until.IsZero() {
		t.Fatal("site should be promoted to whole-site direct")
	}

	reopened := NewDirect(cfg, dir, func(string, ...any) {})
	reopened.now = func() time.Time { return now }
	reopenedSite := reopened.Sites["proxy-broken.example"]
	if reopenedSite == nil || !reopenedSite.Whole.Equal(until) {
		var got time.Time
		if reopenedSite != nil {
			got = reopenedSite.Whole
		}
		t.Fatalf("promotion was not persisted: got %v want %v", got, until)
	}

	now = until.Add(time.Second)
	reopened.promote()
	reopenedAgain := NewDirect(cfg, dir, func(string, ...any) {})
	if site := reopenedAgain.Sites["proxy-broken.example"]; site == nil || !site.Whole.IsZero() {
		var got time.Time
		if site != nil {
			got = site.Whole
		}
		t.Fatalf("expired whole-site direct rule was not persisted as removed: %v", got)
	}
}

func TestDirectFutureStallTimestampDoesNotRevokeWholeSite(t *testing.T) {
	now := time.Date(2026, 11, 22, 20, 0, 0, 0, time.UTC)
	d := NewDirect(DefaultDirectConfig(), "", t.Logf)
	d.now = func() time.Time { return now }
	d.Sites["example.test"] = &dsite{Host: "example.test", State: dsOK, Whole: now.Add(time.Hour)}
	d.stalls["example.test"] = []time.Time{now.Add(time.Hour)}

	d.mu.Lock()
	d.stallLocked("example.test", now)
	d.mu.Unlock()
	if d.Sites["example.test"].Whole.IsZero() || len(d.stalls["example.test"]) != 1 || !d.stalls["example.test"][0].Equal(now) {
		t.Fatalf("future stall timestamp triggered revocation: site=%+v stalls=%v", d.Sites["example.test"], d.stalls)
	}
}

func TestNormLoc(t *testing.T) {
	if normLoc("a.com", "https://www.a.com/x/") != normLoc("a.com", "http://a.com/x") {
		t.Fatal("www/scheme/trailing slash should not matter")
	}
	if normLoc("a.com", "/cn/") == normLoc("a.com", "/us/") {
		t.Fatal("different paths must differ")
	}
}

func TestDirectObservationGapRebaseline(t *testing.T) {
	for _, remain := range []bool{false, true} {
		t.Run(fmt.Sprintf("connections-remain-%v", remain), func(t *testing.T) {
			now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
			d := NewDirect(DefaultDirectConfig(), "", t.Logf)
			d.now = func() time.Time { return now }
			d.Sites["example.test"] = &dsite{Host: "example.test", State: dsOK, Until: now.Add(time.Hour), Whole: now.Add(time.Hour)}
			mk := func(id string) ConnInfo {
				c := ConnInfo{ID: id, Upload: 600, StartRaw: now.Format(time.RFC3339Nano), RulePayload: RuleSetDirect}
				c.Metadata.Host = "example.test"
				return c
			}
			a, b := mk("a"), mk("b")
			d.Observe([]ConnInfo{a, b})
			d.stalls["example.test"] = []time.Time{now}
			d.observationGap()
			now = now.Add(20 * time.Second)
			var snapshot []ConnInfo
			if remain {
				snapshot = []ConnInfo{a, b}
			}
			d.Observe(snapshot)
			if len(d.List()) != 1 || len(d.stalls) != 0 || d.TakeChanged() {
				t.Fatalf("gap must not revoke direct: list=%v", d.List())
			}
			if remain {
				now = now.Add(9 * time.Second)
				d.Observe(snapshot)
				if len(d.List()) != 1 || d.TakeChanged() {
					t.Fatal("old idle connections after a gap should remain unknown")
				}
				a.Upload++
				b.Upload++
				snapshot = []ConnInfo{a, b}
				d.Observe(snapshot)
				now = now.Add(9 * time.Second)
				d.Observe(snapshot)
				if len(d.List()) != 0 || !d.TakeChanged() {
					t.Fatal("unanswered upload activity observed after the gap should revoke direct")
				}
			}
		})
	}
}

func TestDirectStartupDoesNotImmediatelyJudgeOldConnections(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	d := NewDirect(DefaultDirectConfig(), "", t.Logf)
	d.now = func() time.Time { return now }
	d.Sites["example.test"] = &dsite{Host: "example.test", State: dsOK, Until: now.Add(time.Hour), Whole: now.Add(time.Hour)}
	mk := func(id string) ConnInfo {
		c := ConnInfo{ID: id, Upload: 600, Download: 4 << 20, StartRaw: now.Add(-time.Hour).Format(time.RFC3339Nano), RulePayload: RuleSetDirect}
		c.Metadata.Host = "example.test"
		return c
	}
	list := []ConnInfo{mk("a"), mk("b"), mk("idle")}
	d.Observe(list)
	if len(d.List()) != 1 || d.TakeChanged() || len(d.stalls) != 0 {
		t.Fatal("startup must not infer success or failure from historical bytes")
	}
	now = now.Add(9 * time.Second)
	list = list[:2] // 旧的、可能已完成/空闲的连接消失，不当成新失败
	d.Observe(list)
	if len(d.List()) != 1 || d.TakeChanged() || len(d.stalls) != 0 {
		t.Fatal("an old idle/closed connection must remain unknown")
	}
	list[0].Upload++
	list[1].Upload++
	d.Observe(list) // 观察到新的上传增量后，才开始判断等待时间
	now = now.Add(9 * time.Second)
	d.Observe(list)
	if len(d.List()) != 0 || !d.TakeChanged() {
		t.Fatal("a post-start unanswered request should still trigger protection")
	}
}

func TestDirectStartupAcceptsNewResponseBytes(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	d := NewDirect(DefaultDirectConfig(), "", t.Logf)
	d.now = func() time.Time { return now }
	d.Sites["example.test"] = &dsite{Host: "example.test", State: dsOK, Until: now.Add(time.Hour), Whole: now.Add(time.Hour)}
	c := ConnInfo{ID: "a", Upload: 8 << 10, Download: 4 << 20, StartRaw: now.Add(-time.Hour).Format(time.RFC3339Nano), RulePayload: RuleSetDirect}
	c.Metadata.Host = "example.test"
	d.Observe([]ConnInfo{c}) // 仅建立基线
	now = now.Add(2 * time.Second)
	c.Upload++
	c.Download += 2 << 10
	d.Observe([]ConnInfo{c})
	if len(d.List()) != 1 || d.TakeChanged() || len(d.stalls) != 0 {
		t.Fatal("post-start response bytes should count as success")
	}
	now = now.Add(10 * time.Second)
	d.Observe([]ConnInfo{c})
	if len(d.List()) != 1 || d.TakeChanged() || len(d.stalls) != 0 {
		t.Fatal("a post-start response must prevent stale-timeout judgment")
	}
}

func TestDirectEmptyStartupSnapshotDoesNotTrustStaleConnectionStart(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	d := NewDirect(DefaultDirectConfig(), "", t.Logf)
	d.now = func() time.Time { return now }
	d.Sites["example.test"] = &dsite{Host: "example.test", State: dsOK, Until: now.Add(time.Hour), Whole: now.Add(time.Hour)}
	d.Observe(nil) // 空的首份快照也要留下基线时刻
	baseline := now
	mk := func(id string) ConnInfo {
		c := ConnInfo{ID: id, Upload: 600, RulePayload: RuleSetDirect, StartRaw: baseline.Add(-time.Hour).Format(time.RFC3339Nano)}
		c.Metadata.Host = "example.test"
		return c
	}
	a, b := mk("a"), mk("b")
	d.Observe([]ConnInfo{a, b}) // 旧 start 不能证明它们是在空快照后创建的
	now = now.Add(9 * time.Second)
	d.Observe([]ConnInfo{a, b})
	if len(d.List()) != 1 || d.TakeChanged() || len(d.stalls) != 0 {
		t.Fatal("stale connections appearing after an empty startup snapshot must remain unknown")
	}
	a.Upload++
	b.Upload++
	d.Observe([]ConnInfo{a, b}) // 观察到新的上传增量后才开始等待
	now = now.Add(9 * time.Second)
	d.Observe([]ConnInfo{a, b})
	if len(d.List()) != 0 || !d.TakeChanged() {
		t.Fatal("post-baseline unanswered upload activity should still revoke direct")
	}
}
