package main

import (
	"context"
	"errors"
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
	// 整个网站直连时卡住 2 次 → 撤回并暂停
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

func TestNormLoc(t *testing.T) {
	if normLoc("a.com", "https://www.a.com/x/") != normLoc("a.com", "http://a.com/x") {
		t.Fatal("www/scheme/trailing slash should not matter")
	}
	if normLoc("a.com", "/cn/") == normLoc("a.com", "/us/") {
		t.Fatal("different paths must differ")
	}
}
