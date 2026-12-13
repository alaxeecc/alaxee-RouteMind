package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestProxyProviderFailureDoesNotYieldPartialView(t *testing.T) {
	for _, tc := range []struct {
		name string
		code int
		body string
	}{
		{"failure", 500, `failed`}, {"absent", 200, `{}`}, {"null", 200, `{"providers":null}`}, {"invalid", 200, `not json`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var puts atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodPut {
					puts.Add(1)
					w.WriteHeader(204)
					return
				}
				switch r.URL.Path {
				case "/proxies":
					fmt.Fprint(w, `{"proxies":{"RM-测速":{"all":["static","provider-node"]},"测速第1名":{"all":["SMART-NEXUS"]},"static":{"name":"static"}}}`)
				case "/providers/proxies":
					w.WriteHeader(tc.code)
					fmt.Fprint(w, tc.body)
				default:
					w.WriteHeader(404)
				}
			}))
			defer srv.Close()
			e := testEngine(t, time.Now())
			e.ctl = newHTTPCtl(srv.URL, "")
			view, err := e.view()
			if err == nil || view != nil || !strings.Contains(err.Error(), "订阅源") {
				t.Fatalf("view=%v err=%v", view, err)
			}
			if puts.Load() != 0 {
				t.Fatal("partial view must not select a group")
			}
		})
	}
}

func TestProxyProviderValidEmptyAndMerged(t *testing.T) {
	for _, body := range []string{`{"providers":{}}`, `{"providers":{"sub":{"vehicleType":"HTTP","proxies":[{"name":"provider-node","type":"http"}]}}}`} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/proxies":
				fmt.Fprint(w, `{"proxies":{"static":{"name":"static"}}}`)
			case "/providers/proxies":
				fmt.Fprint(w, body)
			default:
				w.WriteHeader(404)
			}
		}))
		px, err := newHTTPCtl(srv.URL, "").Proxies()
		srv.Close()
		if err != nil || px["static"].Name != "static" {
			t.Fatalf("valid provider response: px=%v err=%v", px, err)
		}
		if strings.Contains(body, "provider-node") && px["provider-node"].Provider != "sub" {
			t.Fatalf("provider node missing: %v", px)
		}
	}
}

func TestResetUsesGroupsWithoutProviderEndpoint(t *testing.T) {
	var providers, selected atomic.Int32
	var mu sync.Mutex
	choices := map[string]string{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/proxies":
			fmt.Fprint(w, `{"proxies":{"RM-测速":{"all":["unavailable-node"]},"测速第1名":{"type":"Selector","all":["node","SMART-NEXUS"],"now":"node"},"SMART-NEXUS":{"type":"Smart","all":["node"],"now":"node"},"node":{"name":"node","type":"VLESS"},"RM-均衡1":{"type":"Selector","all":["SMART-NEXUS","node"],"now":"node"},"PROXY":{"type":"Selector","all":["SMART-NEXUS","浏览优选"],"now":"浏览优选"}}}`)
		case r.Method == http.MethodGet && r.URL.Path == "/providers/proxies":
			providers.Add(1)
			w.WriteHeader(500)
		case r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, "/proxies/"):
			var data struct {
				Name string `json:"name"`
			}
			if err := json.NewDecoder(r.Body).Decode(&data); err != nil {
				t.Error(err)
				w.WriteHeader(400)
				return
			}
			mu.Lock()
			choices[strings.TrimPrefix(r.URL.Path, "/proxies/")] = data.Name
			mu.Unlock()
			selected.Add(1)
			w.WriteHeader(204)
		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()
	e := testEngine(t, time.Now())
	e.cfg.DataDir = ""
	e.ctl = newHTTPCtl(srv.URL, "")
	e.Reset()
	if providers.Load() != 0 || selected.Load() != 3 {
		t.Fatalf("provider requests=%d selections=%d", providers.Load(), selected.Load())
	}
	mu.Lock()
	defer mu.Unlock()
	for _, g := range []string{"测速第1名", "RM-均衡1", "PROXY"} {
		if choices[g] != "SMART-NEXUS" {
			t.Fatalf("choices=%v", choices)
		}
	}
}

func TestResetDoesNotSelectWhenGroupsUnavailable(t *testing.T) {
	var writes atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPut {
			writes.Add(1)
		}
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()
	e := testEngine(t, time.Now())
	e.cfg.DataDir = ""
	e.ctl = newHTTPCtl(srv.URL, "")
	e.Reset()
	if writes.Load() != 0 {
		t.Fatal("unavailable group snapshot must not select")
	}
}

func TestViewRequiresEveryProbeMemberAndRecovers(t *testing.T) {
	var ready atomic.Bool
	var writes atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPut {
			writes.Add(1)
			w.WriteHeader(204)
			return
		}
		switch r.URL.Path {
		case "/proxies":
			fmt.Fprint(w, `{"proxies":{"RM-测速":{"all":["static","sub-node"]},"测速第1名":{"all":["SMART-NEXUS"]},"static":{"name":"static"}}}`)
		case "/providers/proxies":
			if ready.Load() {
				fmt.Fprint(w, `{"providers":{"sub":{"vehicleType":"HTTP","proxies":[{"name":"sub-node"}]}}}`)
			} else {
				fmt.Fprint(w, `{"providers":{}}`)
			}
		default:
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()
	e := testEngine(t, time.Now())
	e.ctl = newHTTPCtl(srv.URL, "")
	if v, err := e.view(); err == nil || v != nil {
		t.Fatalf("inconsistent snapshot should fail, view=%v err=%v", v, err)
	}
	if writes.Load() != 0 {
		t.Fatal("partial snapshot must not select groups")
	}
	ready.Store(true)
	v, err := e.view()
	if err != nil || len(v.nodes) != 2 || v.provider["sub-node"] != "sub" {
		t.Fatalf("complete snapshot should recover: view=%v err=%v", v, err)
	}
}

// 模拟测速期间订阅接口失效：不能用测速开始时的旧快照调整下载/分档。
func TestRoundDoesNotSteerWithStaleView(t *testing.T) {
	var fail atomic.Bool
	var probeSelects, routeSelects atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/proxies":
			fmt.Fprint(w, `{"proxies":{"RM-测速":{"all":["node"]},"测速第1名":{"type":"Selector","all":["SMART-NEXUS","node"],"now":"SMART-NEXUS"},"node":{"name":"node"}}}`)
		case r.Method == http.MethodGet && r.URL.Path == "/providers/proxies":
			if fail.Load() {
				w.WriteHeader(500)
			} else {
				fmt.Fprint(w, `{"providers":{}}`)
			}
		case r.Method == http.MethodPut && r.URL.Path == "/proxies/RM-测速":
			probeSelects.Add(1)
			w.WriteHeader(204)
		case r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, "/proxies/"):
			routeSelects.Add(1)
			w.WriteHeader(204)
		default:
			t.Errorf("unexpected: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()
	e := testEngine(t, time.Now())
	e.ctl = newHTTPCtl(srv.URL, "")
	e.cfg.CFCheckURL = ""
	e.urlOK = "synthetic"
	e.urlAt = e.now()
	e.yield = false
	e.probe = func(context.Context, ProbeSpec) ProbeResult { fail.Store(true); return ProbeResult{Mbps: 20} }
	err := e.Round(context.Background(), false)
	if err == nil || probeSelects.Load() != 1 || routeSelects.Load() != 0 {
		t.Fatalf("err=%v probes=%d route changes=%d", err, probeSelects.Load(), routeSelects.Load())
	}
	if !e.lastSteer.IsZero() {
		t.Fatalf("failed refresh must not delay retry: %v", e.lastSteer)
	}
	fail.Store(false)
	if err := e.Steer(nil); err != nil {
		t.Fatal(err)
	}
	if routeSelects.Load() != 1 || e.lastSteer.IsZero() {
		t.Fatalf("recovered: changes=%d lastSteer=%v", routeSelects.Load(), e.lastSteer)
	}
}
