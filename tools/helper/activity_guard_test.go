package main

import (
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func activityCtl(f func(int32) (string, error)) *Ctl {
	var calls atomic.Int32
	return &Ctl{base: "http://test", rt: func(*http.Request) (*http.Response, error) {
		body, err := f(calls.Add(1))
		if err != nil {
			return nil, err
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}, nil
	}}
}

func TestUserActivityInvalidIsUnknown(t *testing.T) {
	for _, body := range []string{"{}", `{"connections":{}}`, `{"connections":[{"id":"","download":5}]}`, `{"connections":[{"id":"a"}]}`, `{"connections":[{"id":"a","download":null}]}`, `{"connections":[{"id":"a","download":"5"}]}`, `{"connections":[{"id":"a","download":-1}]}`, `{"connections":[{"id":"a"},{"id":"a"}]}`} {
		ctl := activityCtl(func(int32) (string, error) { return body, nil })
		if _, err := ctl.UserActivity(); err == nil {
			t.Fatalf("invalid response accepted: %s", body)
		}
	}
	for _, body := range []string{`{"connections":null}`, `{"connections":[]}`} {
		ctl := activityCtl(func(int32) (string, error) { return body, nil })
		if _, err := ctl.UserActivity(); err != nil {
			t.Fatalf("valid empty: %s %v", body, err)
		}
	}
	ctl := activityCtl(func(int32) (string, error) {
		return `{"connections":[{"metadata":{"inboundName":"rm-probe"}}]}`, nil
	})
	if got, err := ctl.UserActivity(); err != nil || len(got) != 0 {
		t.Fatalf("the helper's own probe should be excluded: %v %v", got, err)
	}
}

func TestUserBusyFailsClosed(t *testing.T) {
	for _, failAt := range []int32{1, 2} {
		t.Run(string(rune('0'+failAt)), func(t *testing.T) {
			e := testEngine(t, time.Now())
			e.cfg.Gap = time.Millisecond
			e.ctl = activityCtl(func(n int32) (string, error) {
				if n == failAt {
					return "", errors.New("unavailable")
				}
				return `{"connections":[]}`, nil
			})
			if !e.userBusy(context.Background()) {
				t.Fatal("unknown activity must defer")
			}
		})
	}
	t.Run("missing counter", func(t *testing.T) {
		e := testEngine(t, time.Now())
		e.cfg.Gap = time.Millisecond
		e.ctl = activityCtl(func(int32) (string, error) {
			return `{"connections":[{"id":"user"}]}`, nil
		})
		if !e.userBusy(context.Background()) {
			t.Fatal("a connection without a download counter must be treated as unknown")
		}
	})
}

func TestPauseDuringShortProbe(t *testing.T) {
	e := testEngine(t, time.Now())
	e.yield = true
	e.ctl = activityCtl(func(int32) (string, error) { return `{"connections":[]}`, nil })
	pause := filepath.Join(e.cfg.DataDir, "pause-probes")
	if !e.guardedOperation(context.Background(), func(context.Context) {
		if err := os.WriteFile(pause, nil, 0644); err != nil {
			t.Fatal(err)
		}
	}) {
		t.Fatal("accepted paused sample")
	}
	e.guardedOperation(context.Background(), func(context.Context) { t.Fatal("started while paused") })
}

func TestGuardedProbeFailsClosedBeforeStart(t *testing.T) {
	e := testEngine(t, time.Now())
	e.yield = true
	e.ctl = activityCtl(func(int32) (string, error) { return "", errors.New("unavailable") })
	var called bool
	e.probe = func(context.Context, ProbeSpec) ProbeResult { called = true; return ProbeResult{Mbps: 100} }
	r, yielded := e.guardedProbe(context.Background(), ProbeSpec{})
	if called || !yielded || r.Err == nil {
		t.Fatalf("unsafe start: %v %v %+v", called, yielded, r)
	}
}

func TestGuardedProbeCancelsOnMonitorError(t *testing.T) {
	e := testEngine(t, time.Now())
	e.yield = true
	e.ctl = activityCtl(func(n int32) (string, error) {
		if n > 1 {
			return "", errors.New("lost control")
		}
		return `{"connections":[]}`, nil
	})
	e.probe = func(ctx context.Context, _ ProbeSpec) ProbeResult { <-ctx.Done(); return ProbeResult{Err: ctx.Err()} }
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	r, yielded := e.guardedProbe(ctx, ProbeSpec{})
	if !yielded || r.Err == nil {
		t.Fatalf("must discard on lost monitor: %+v %v", r, yielded)
	}
}

func TestGuardedProbeShortRunFinalCheck(t *testing.T) {
	e := testEngine(t, time.Now())
	e.yield = true
	e.ctl = activityCtl(func(n int32) (string, error) {
		if n == 1 {
			return `{"connections":[]}`, nil
		}
		return `{"connections":[{"id":"user","download":20000}]}`, nil
	})
	e.probe = func(context.Context, ProbeSpec) ProbeResult { return ProbeResult{Mbps: 100} }
	r, yielded := e.guardedProbe(context.Background(), ProbeSpec{})
	if !yielded || r.Err == nil {
		t.Fatalf("short probe should detect observed user activity: %+v %v", r, yielded)
	}
}

func TestGuardedProbeQuietAndReset(t *testing.T) {
	quiet := `{"connections":[{"id":"user","download":30000}]}`
	t.Run("quiet", func(t *testing.T) {
		e := testEngine(t, time.Now())
		e.yield = true
		e.ctl = activityCtl(func(int32) (string, error) { return quiet, nil })
		e.probe = func(context.Context, ProbeSpec) ProbeResult { return ProbeResult{Mbps: 7} }
		r, yielded := e.guardedProbe(context.Background(), ProbeSpec{})
		if yielded || r.Mbps != 7 {
			t.Fatalf("quiet test: %+v %v", r, yielded)
		}
	})
	t.Run("counter reset", func(t *testing.T) {
		e := testEngine(t, time.Now())
		e.yield = true
		e.ctl = activityCtl(func(n int32) (string, error) {
			if n == 1 {
				return quiet, nil
			}
			return `{"connections":[{"id":"user","download":1}]}`, nil
		})
		e.probe = func(context.Context, ProbeSpec) ProbeResult { return ProbeResult{Mbps: 7} }
		r, yielded := e.guardedProbe(context.Background(), ProbeSpec{})
		if !yielded || r.Err == nil {
			t.Fatalf("reset must discard: %+v %v", r, yielded)
		}
	})
}

func TestGuardedProbeCancelsOnObservedActivity(t *testing.T) {
	e := testEngine(t, time.Now())
	e.yield = true
	e.ctl = activityCtl(func(n int32) (string, error) {
		if n == 1 {
			return `{"connections":[]}`, nil
		}
		return `{"connections":[{"id":"user","download":50000}]}`, nil
	})
	var cancelled atomic.Bool
	e.probe = func(ctx context.Context, _ ProbeSpec) ProbeResult {
		<-ctx.Done()
		cancelled.Store(true)
		return ProbeResult{Err: ctx.Err()}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_, yielded := e.guardedProbe(ctx, ProbeSpec{})
	if !yielded || !cancelled.Load() {
		t.Fatal("observed activity must cancel the probe")
	}
}

func TestGuardedProbeAllowsIdleConnectionChurn(t *testing.T) {
	e := testEngine(t, time.Now())
	e.yield = true
	e.ctl = activityCtl(func(n int32) (string, error) {
		if n == 1 {
			return `{"connections":[{"id":"idle","download":100}]}`, nil
		}
		return `{"connections":[{"id":"idle","download":100},{"id":"new","download":0}]}`, nil
	})
	e.probe = func(context.Context, ProbeSpec) ProbeResult { return ProbeResult{Mbps: 12} }
	r, yielded := e.guardedProbe(context.Background(), ProbeSpec{})
	if yielded || r.Mbps != 12 {
		t.Fatal("an idle new connection should not starve measurement")
	}
}

func TestPickURLDoesNotProbeOrSelectWhenActivityUnknown(t *testing.T) {
	e := testEngine(t, time.Now())
	e.yield = true
	var requests atomic.Int32
	e.ctl = &Ctl{base: "http://test", rt: func(req *http.Request) (*http.Response, error) {
		requests.Add(1)
		if req.Method != http.MethodGet || req.URL.Path != "/connections" {
			t.Errorf("unexpected request %s %s", req.Method, req.URL.Path)
		}
		return nil, errors.New("unavailable")
	}}
	var probed bool
	e.probe = func(context.Context, ProbeSpec) ProbeResult { probed = true; return ProbeResult{Mbps: 1} }
	_, err := e.pickURLNow(context.Background(), []string{"node"})
	if !errors.Is(err, ErrYield) || probed || requests.Load() != 1 {
		t.Fatalf("unknown activity must stop before changing the test selector: %v %v %d", err, probed, requests.Load())
	}
}

func TestGuardedProbeFinalMonitorFailureDiscards(t *testing.T) {
	e := testEngine(t, time.Now())
	e.yield = true
	e.ctl = activityCtl(func(n int32) (string, error) {
		if n > 1 {
			return "", errors.New("lost")
		}
		return `{"connections":null}`, nil
	})
	e.probe = func(context.Context, ProbeSpec) ProbeResult { return ProbeResult{Mbps: 42} }
	r, yielded := e.guardedProbe(context.Background(), ProbeSpec{})
	if !yielded || r.Err == nil {
		t.Fatalf("final activity unavailable: %+v %v", r, yielded)
	}
}

func TestActivityResetDistinguishesChurnFromRollback(t *testing.T) {
	cases := []struct {
		name string
		prev map[string]int64
		cur  map[string]int64
		want bool
	}{
		{name: "stable counters", prev: map[string]int64{"a": 10}, cur: map[string]int64{"a": 11}},
		{name: "new connection", prev: map[string]int64{"a": 10}, cur: map[string]int64{"a": 10, "b": 0}},
		{name: "closed connection", prev: map[string]int64{"a": 10}, cur: map[string]int64{}},
		{name: "same count but replacement", prev: map[string]int64{"a": 10}, cur: map[string]int64{"b": 0}},
		{name: "counter rollback", prev: map[string]int64{"a": 10}, cur: map[string]int64{"a": 9}, want: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := activityReset(tc.prev, tc.cur); got != tc.want {
				t.Fatalf("activityReset=%v want %v", got, tc.want)
			}
		})
	}
}

func TestActivityDeltaSaturatesOnOverflow(t *testing.T) {
	max := int64(^uint64(0) >> 1)
	if got := activityDelta(nil, map[string]int64{"a": max}); got != max {
		t.Fatalf("new connection overflow: %d", got)
	}
	if got := activityDelta(nil, map[string]int64{"a": max - 1, "b": 10}); got != max {
		t.Fatalf("sum overflow: %d", got)
	}
	if got := activityDelta(map[string]int64{"a": 1}, map[string]int64{"a": -1}); got != max {
		t.Fatalf("negative counter must be unknown: %d", got)
	}
}

func TestConnectionsRejectsAmbiguousSnapshots(t *testing.T) {
	for _, body := range []string{
		`{}`, `{"connections":{}}`, `{"connections":[null]}`,
		`{"connections":[{"id":"","upload":0,"download":0}]}`,
		`{"connections":[{"id":"a","upload":0}]}`,
		`{"connections":[{"id":"a","upload":null,"download":0}]}`,
		`{"connections":[{"id":"a","upload":-1,"download":0}]}`,
		`{"connections":[{"id":"a","upload":0,"download":-1}]}`,
		`{"connections":[{"id":"a","upload":0,"download":0},{"id":"a","upload":0,"download":0}]}`,
	} {
		ctl := activityCtl(func(int32) (string, error) { return body, nil })
		if _, err := ctl.Connections(); err == nil {
			t.Errorf("invalid snapshot accepted: %s", body)
		}
	}
	for _, body := range []string{`{"connections":null}`, `{"connections":[]}`} {
		ctl := activityCtl(func(int32) (string, error) { return body, nil })
		if conns, err := ctl.Connections(); err != nil || len(conns) != 0 {
			t.Errorf("valid empty %s: %v %v", body, conns, err)
		}
	}
	ctl := activityCtl(func(int32) (string, error) {
		return `{"connections":[{"id":"x","upload":123,"download":456,"chains":["node","均衡优选"],"metadata":{"host":"example.test","process":"app.exe"}}]}`, nil
	})
	c, err := ctl.Connections()
	if err != nil || len(c) != 1 || c[0].Upload != 123 || c[0].Download != 456 || c[0].Metadata.Host != "example.test" || !hasChain(c[0], "均衡优选") {
		t.Fatalf("valid snapshot: %v %v", c, err)
	}
}

func TestMissingConnectionsDoesNotSimulateClosedConnections(t *testing.T) {
	h, now := guardHeavy(t)
	h.Observe([]ConnInfo{gconn("a", "img.cf-site.test", 600, 0, *now, viaMedium...), gconn("b", "img.cf-site.test", 600, 0, *now, viaMedium...)})
	*now = now.Add(2 * time.Second)
	ctl := activityCtl(func(int32) (string, error) { return `{}`, nil })
	// Heavy.poll 的约定：只有读取成功才调用 Observe。
	if conns, err := ctl.Connections(); err == nil {
		h.Observe(conns)
	}
	if len(h.List(ClassMedium)) != 1 || len(h.toBan) != 0 || len(h.toKill) != 0 {
		t.Fatalf("invalid snapshot must not demote: list=%v bans=%v kill=%v", h.List(ClassMedium), h.toBan, h.toKill)
	}
}
