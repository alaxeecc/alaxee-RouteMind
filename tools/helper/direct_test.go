package main

import (
	"context"
	"errors"
	"testing"
	"time"
)

func newTestDirect(now *time.Time) *Direct {
	d := NewDirect(DefaultDirectConfig(), "", func(string, ...any) {})
	d.now = func() time.Time { return *now }
	d.SetTun(false)
	return d
}

func TestRacerTroubleNeedsShare(t *testing.T) {
	now := time.Date(2026, 11, 22, 20, 0, 0, 0, time.UTC)
	r := &Racer{now: func() time.Time { return now }}
	// 普通网站：100 次里 2 次打不开 → 不算
	for i := 0; i < 100; i++ {
		r.noteTrouble("a.example", "a.example", i < 2)
	}
	// 问题网站：4 次里 3 次打不开
	for i := 0; i < 4; i++ {
		r.noteTrouble("b.example", "b.example", i < 3)
	}
	// 只出过一次问题
	r.noteTrouble("c.example", "c.example", true)
	got := r.TroubleSites()
	if len(got) != 1 || got[0].Site != "b.example" || got[0].Bad != 3 {
		t.Fatalf("got %+v", got)
	}
	// 25 小时后都忘了
	now = now.Add(25 * time.Hour)
	if got := r.TroubleSites(); len(got) != 0 {
		t.Fatalf("after 25h got %+v", got)
	}
}

func TestDirectAddsOnlyWhenDirectWorks(t *testing.T) {
	now := time.Date(2026, 11, 22, 20, 0, 0, 0, time.UTC)
	d := newTestDirect(&now)
	d.Trouble = func() []TroubleSite {
		return []TroubleSite{{Site: "ok.example", Host: "ok.example", Bad: 3}, {Site: "blocked.example", Host: "blocked.example", Bad: 5}, {Site: "slow.example", Host: "slow.example", Bad: 2}}
	}
	d.Probe = func(ctx context.Context, host string) (time.Duration, error) {
		switch host {
		case "ok.example":
			return 400 * time.Millisecond, nil
		case "slow.example":
			return 4 * time.Second, nil
		}
		return 0, errors.New("x509: certificate is valid for other.example")
	}
	d.Round(context.Background(), 0)
	if l := d.List(); len(l) != 1 || l[0] != "ok.example" {
		t.Fatalf("list %v", l)
	}
	if !d.TakeChanged() || d.Failed != 2 {
		t.Fatalf("changed/failed wrong: %d", d.Failed)
	}
	// 试过不行的 3 天内不再试
	calls := 0
	d.Probe = func(ctx context.Context, host string) (time.Duration, error) {
		if host != "ok.example" { // ok.example 到了复查时间，会被复查
			calls++
		}
		return time.Millisecond, nil
	}
	now = now.Add(24 * time.Hour)
	d.Round(context.Background(), 0)
	if calls != 0 {
		t.Fatalf("retried avoided sites: %d calls", calls)
	}
}

func TestDirectOffUnderTun(t *testing.T) {
	now := time.Now()
	d := newTestDirect(&now)
	d.Sites["x.example"] = &directSite{Host: "x.example", Checked: now}
	d.SetTun(true)
	d.Trouble = func() []TroubleSite { return []TroubleSite{{Site: "y.example", Host: "y.example", Bad: 3}} }
	d.Probe = func(context.Context, string) (time.Duration, error) { return time.Millisecond, nil }
	d.Round(context.Background(), 0)
	if len(d.List()) != 0 {
		t.Fatalf("TUN on but list %v", d.List())
	}
	// 不知道 TUN 开没开时也不试
	d2 := NewDirect(DefaultDirectConfig(), "", func(string, ...any) {})
	d2.Trouble = d.Trouble
	d2.Probe = d.Probe
	d2.Round(context.Background(), 0)
	if len(d2.List()) != 0 {
		t.Fatal("ran before TUN state known")
	}
}

func TestDirectRemovedOnStalls(t *testing.T) {
	now := time.Date(2026, 11, 22, 20, 0, 0, 0, time.UTC)
	d := newTestDirect(&now)
	d.Sites["+.cdn.example"] = &directSite{Host: "img.cdn.example", Checked: now}
	conn := func(id string) ConnInfo {
		c := ConnInfo{ID: id, Upload: 600, Download: 0, RulePayload: RuleSetDirect, StartRaw: now.Format(time.RFC3339Nano)}
		c.Metadata.Host = "img7.cdn.example"
		return c
	}
	d.Observe([]ConnInfo{conn("1")})
	now = now.Add(9 * time.Second)
	d.Observe([]ConnInfo{conn("1")}) // 第 1 次卡住
	if len(d.List()) != 1 {
		t.Fatal("removed after a single stall")
	}
	d.Observe([]ConnInfo{conn("2")})
	now = now.Add(9 * time.Second)
	d.Observe([]ConnInfo{conn("2")}) // 第 2 次
	if len(d.List()) != 0 {
		t.Fatalf("not removed: %v", d.List())
	}
	if a := d.Avoid["+.cdn.example"]; a == nil || a.Until.Sub(now) < 72*time.Hour-time.Minute {
		t.Fatalf("avoid %+v", a)
	}
}

func TestDirectRecheckRemoves(t *testing.T) {
	now := time.Date(2026, 11, 22, 20, 0, 0, 0, time.UTC)
	d := newTestDirect(&now)
	d.Sites["z.example"] = &directSite{Host: "z.example", Checked: now}
	d.Probe = func(context.Context, string) (time.Duration, error) { return 0, errors.New("reset") }
	now = now.Add(time.Hour)
	d.Round(context.Background(), 0)
	if len(d.List()) != 1 {
		t.Fatal("rechecked too early")
	}
	now = now.Add(6 * time.Hour)
	d.Round(context.Background(), 0)
	if len(d.List()) != 0 {
		t.Fatal("recheck failure did not remove")
	}
}
