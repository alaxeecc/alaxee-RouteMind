package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync/atomic"
	"testing"
	"time"
)

func probeTestEngine(t *testing.T, handler http.HandlerFunc) (*Engine, *httptest.Server) {
	t.Helper()
	srv := httptest.NewServer(handler)
	_, p, err := net.SplitHostPort(srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.Atoi(p)
	if err != nil {
		t.Fatal(err)
	}
	e := testEngine(t, time.Now())
	e.yield = true
	e.cfg.ProbePort = port
	e.cfg.LatencyURL = "http://synthetic.invalid/lat"
	e.cfg.CFCheckURL = "http://synthetic.invalid/check"
	return e, srv
}

func TestProbeRejectsInvalidSpecsWithoutPanicking(t *testing.T) {
	base := ProbeSpec{ProxyURL: "http://127.0.0.1:9", TestURL: "https://example.test/file", Streams: 1,
		MaxBytes: 1 << 20, MaxDur: time.Second, Timeout: time.Second}
	cases := []struct {
		name   string
		mutate func(*ProbeSpec)
	}{
		{name: "invalid test url", mutate: func(s *ProbeSpec) { s.TestURL = "%" }},
		{name: "unsupported test scheme", mutate: func(s *ProbeSpec) { s.TestURL = "file:///tmp/test" }},
		{name: "missing proxy", mutate: func(s *ProbeSpec) { s.ProxyURL = "" }},
		{name: "nonpositive streams", mutate: func(s *ProbeSpec) { s.Streams = 0 }},
		{name: "nonpositive byte limit", mutate: func(s *ProbeSpec) { s.MaxBytes = 0 }},
		{name: "nonpositive duration", mutate: func(s *ProbeSpec) { s.MaxDur = 0 }},
		{name: "nonpositive timeout", mutate: func(s *ProbeSpec) { s.Timeout = 0 }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			spec := base
			tc.mutate(&spec)
			if got := Probe(context.Background(), spec); got.Err == nil {
				t.Fatalf("invalid probe spec unexpectedly succeeded: %+v", got)
			}
		})
	}
	if got := Probe(nil, base); got.Err == nil {
		t.Fatal("nil context should return an error")
	}
}

func TestGuardedSmallProbesCancelWithoutNodePenalty(t *testing.T) {
	for _, kind := range []string{"latency", "cf"} {
		t.Run(kind, func(t *testing.T) {
			var cancelled atomic.Bool
			e, srv := probeTestEngine(t, func(w http.ResponseWriter, r *http.Request) { <-r.Context().Done(); cancelled.Store(true) })
			defer srv.Close()
			e.ctl = activityCtl(func(n int32) (string, error) {
				if n > 1 {
					return "", errors.New("monitor lost")
				}
				return `{"connections":[]}`, nil
			})
			e.st.Nodes["node"] = &NodeStat{LatMs: 100, LatFails: 1, CFFails: 1}
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			var yielded bool
			if kind == "latency" {
				yielded = e.latProbe(ctx, "node")
			} else {
				yielded = e.cfProbe(ctx, "node")
			}
			if !yielded {
				t.Fatal("monitor loss should yield")
			}
			// Handler cancellation can arrive slightly after the client returns; server.Close waits for it.
			srv.Close()
			if !cancelled.Load() {
				t.Fatal("probe request was not cancelled")
			}
			n := e.st.Nodes["node"]
			if n.LatFails != 1 || n.LatMs != 100 || n.CFFails != 1 || n.CFBad {
				t.Fatalf("cancelled probe altered node state: %+v", n)
			}
		})
	}
}

func TestGuardedSmallProbeFinalCheckFailsClosed(t *testing.T) {
	for _, kind := range []string{"latency", "cf"} {
		t.Run(kind, func(t *testing.T) {
			e, srv := probeTestEngine(t, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
			defer srv.Close()
			e.ctl = activityCtl(func(n int32) (string, error) {
				if n > 1 {
					return "", errors.New("final check unavailable")
				}
				return `{"connections":null}`, nil
			})
			var yielded bool
			if kind == "latency" {
				yielded = e.latProbe(context.Background(), "node")
			} else {
				yielded = e.cfProbe(context.Background(), "node")
			}
			if !yielded || e.st.Nodes["node"] != nil {
				t.Fatalf("unverified sample was recorded: %v %+v", yielded, e.st.Nodes["node"])
			}
		})
	}
}

func TestGuardedSmallProbeRecordsWhenQuiet(t *testing.T) {
	e, srv := probeTestEngine(t, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	defer srv.Close()
	e.ctl = activityCtl(func(int32) (string, error) { return `{"connections":[]}`, nil })
	if e.latProbe(context.Background(), "node") || e.cfProbe(context.Background(), "node") {
		t.Fatal("quiet checks should complete")
	}
	n := e.st.Nodes["node"]
	if n == nil || n.LatFails != 0 || n.CFFails != 0 || n.CFAt.IsZero() {
		t.Fatalf("no accepted sample: %+v", n)
	}
}

func TestCFRecheckUnknownActivityDoesNotSelect(t *testing.T) {
	e := testEngine(t, time.Now())
	e.yield = true
	var calls atomic.Int32
	e.ctl = &Ctl{base: "http://test", rt: func(r *http.Request) (*http.Response, error) {
		calls.Add(1)
		if r.Method != http.MethodGet || r.URL.Path != "/connections" {
			t.Errorf("unsafe request: %s %s", r.Method, r.URL.Path)
		}
		return nil, fmt.Errorf("unavailable")
	}}
	e.st.Nodes["node"] = &NodeStat{CFFails: 1}
	v := &groupsView{nodes: []string{"node"}, alive: map[string]bool{"node": true}}
	changed, did := e.cfRecheck(context.Background(), v)
	if changed || did || calls.Load() != 1 || e.st.Nodes["node"].CFFails != 1 {
		t.Fatal("unknown activity must not select or record")
	}
}
