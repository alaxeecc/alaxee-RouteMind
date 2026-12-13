package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const aiGroup = "RM-AI-Claude"

func aiFixture() map[string]ProxyInfo {
	slot := func(node string) ProxyInfo {
		return ProxyInfo{Type: "Selector", All: []string{"REJECT", "first", "second"}, Now: node}
	}
	return map[string]ProxyInfo{
		aiGroup + "-v1": {Type: "Selector", Hidden: true, All: []string{"REJECT"}},
		aiGroup:         {Type: "Selector", All: []string{aiGroup + "-主", aiGroup + "-备"}, Now: aiGroup + "-主"},
		aiGroup + "-主":  slot("first"),
		aiGroup + "-备":  slot("second"),
		"first":         {Name: "first", Type: "Http"},
		"second":        {Name: "second", Type: "Http"},
	}
}

func TestAIOnlyPinnedLeaves(t *testing.T) {
	for _, typ := range []string{"", "Direct", "Smart", "Reject", "Selector", "LoadBalance", "Pass"} {
		px := aiFixture()
		px["second"] = ProxyInfo{Name: "second", Type: typ}
		if _, ok := aiRouteFor(px, aiGroup); ok {
			t.Fatalf("accepted %q", typ)
		}
	}
	px := aiFixture()
	px[aiGroup+"-备"] = px[aiGroup+"-主"]
	if _, ok := aiRouteFor(px, aiGroup); ok {
		t.Fatal("identical exits")
	}
	slot := px[aiGroup+"-备"]
	slot.Now = "REJECT"
	px[aiGroup+"-备"] = slot
	if route, ok := aiRouteFor(px, aiGroup); !ok || route.backup != "" {
		t.Fatal("single pinned exit should work")
	}
	group := px[aiGroup]
	group.Now = aiGroup + "-备"
	px[aiGroup] = group
	if _, ok := aiRouteFor(px, aiGroup); ok {
		t.Fatal("must respect an active REJECT")
	}
	if !skipConn(ConnInfo{Chains: []string{"first", aiGroup + "-主", aiGroup}}) {
		t.Fatal("AI traffic must not enter web learning or protection")
	}
}

func TestAIFailureStreak(t *testing.T) {
	route, _ := aiRouteFor(aiFixture(), aiGroup)
	var h aiHealth
	var backup int
	probe := func(slot, _ string) (int, bool) {
		if slot == route.other {
			return backup, true
		}
		return 0, true
	}
	for i := 0; i < 3; i++ {
		if _, change := h.check(route, "", probe); change {
			t.Fatal("unhealthy backup selected")
		}
	}
	backup = 5
	for _, delay := range []int{0, 7} {
		h.check(route, "", func(string, string) (int, bool) { return delay, delay > 0 })
		if h.fails != 0 {
			t.Fatal("unknown or successful check did not break streak")
		}
		h.check(route, "", probe)
		h.check(route, "", probe)
	}
	route.providers[0] = "new subscription"
	if _, change := h.check(route, "", probe); change || h.fails != 1 {
		t.Fatal("stale route failures carried forward")
	}
}

func TestAIController(t *testing.T) {
	const base = "/proxies/" + aiGroup
	for _, scenario := range []string{"switch", "disabled", "missing provider", "duplicate", "unknown", "unexpected status", "stale", "manual", "paused", "reconnected"} {
		t.Run(scenario, func(t *testing.T) {
			e := testEngine(t, time.Now())
			var puts, probes, snapshots atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/proxies":
					px := aiFixture()
					delete(px, "second") // only available from the subscription
					if scenario == "disabled" {
						delete(px, aiGroup+"-v1")
					}
					if snapshots.Add(1) == 4 && scenario == "manual" {
						delete(px, aiGroup+"-备")
					}
					json.NewEncoder(w).Encode(map[string]any{"proxies": px})
				case "/providers/proxies":
					if scenario == "disabled" {
						t.Error("provider request without opt-in")
					}
					if scenario == "missing provider" {
						w.WriteHeader(503)
						return
					}
					extra := ""
					if scenario == "duplicate" {
						extra = `,{"name":"first","type":"Http"}`
					}
					fmt.Fprintf(w, `{"providers":{"feed":{"vehicleType":"HTTP","proxies":[{"name":"second","type":"Http"}%s]}}}`, extra)
				case base + "-主/delay":
					probes.Add(1)
					if r.URL.Query().Get("url") != aiTargets[aiGroup] || r.URL.Query().Get("expected") != "200" {
						t.Error("wrong test URL or expected status")
					}
					if scenario == "unknown" {
						w.WriteHeader(404)
					} else {
						w.WriteHeader(504)
					}
				case base + "-备/delay":
					if probes.Load() != 3 || scenario == "unknown" {
						t.Error("unwarranted backup check")
					}
					fmt.Fprint(w, `{"delay":12}`)
				case base + "-备":
					stamp, delay := time.Now(), 12
					switch scenario {
					case "unexpected status":
						delay = 0
					case "stale":
						stamp = stamp.Add(-time.Hour)
					case "paused":
						if err := os.WriteFile(filepath.Join(e.cfg.DataDir, "pause-probes"), nil, 0600); err != nil {
							t.Error(err)
						}
					case "reconnected":
						e.setController(nil)
					}
					fmt.Fprintf(w, `{"extra":{%q:{"history":[{"time":%q,"delay":%d}]}}}`, aiTargets[aiGroup], stamp.Format(time.RFC3339Nano), delay)
				case base:
					var body map[string]string
					if r.Method != "PUT" || json.NewDecoder(r.Body).Decode(&body) != nil || body["name"] != aiGroup+"-备" {
						t.Error("only switch to the approved slot")
					}
					puts.Add(1)
					w.WriteHeader(204)
				default:
					t.Errorf("unexpected controller request: %s", r.URL.Path)
					w.WriteHeader(404)
				}
			}))
			defer srv.Close()
			ctl := newHTTPCtl(srv.URL, "")
			e.setController(ctl)
			health := map[string]*aiHealth{}
			for i := 1; i <= 3; i++ {
				e.checkAI(context.Background(), ctl, health)
				var want int32
				if i == 3 && scenario == "switch" {
					want = 1
				}
				if puts.Load() != want {
					t.Fatalf("round %d: got %d writes, want %d", i, puts.Load(), want)
				}
			}
			if (scenario == "disabled" || scenario == "missing provider" || scenario == "duplicate") && probes.Load() != 0 {
				t.Fatal("probed an unverified route")
			}
		})
	}
}

func TestMagpieTransport(t *testing.T) {
	for _, group := range []string{"RM-Magpie-Claude", "RM-Magpie-OpenAI"} {
		px := aiFixture()
		for _, suffix := range []string{"-主", "-备", "-v1"} {
			px[group+suffix] = px[aiGroup+suffix]
		}
		px[group] = ProxyInfo{Type: "Selector", All: []string{group + "-主", group + "-备"}, Now: group + "-主"}
		route, ok := aiRouteFor(px, group)
		if !ok || route.group != group || !skipConn(ConnInfo{Chains: []string{"first", group}}) {
			t.Fatal("Magpie selectors must be isolated from website routes")
		}
		var inbound ConnInfo
		inbound.Metadata.InboundName = strings.ToLower(group)
		inbound.Chains = []string{"first"}
		if !skipConn(inbound) {
			t.Fatal("missing group in chain did not isolate Magpie inbound")
		}
		target := aiTargets[group]
		if !strings.HasPrefix(target, "https://api.") {
			t.Fatal("expected API host")
		}
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/proxies/" + route.current + "/delay":
				if r.URL.Query().Get("url") != target || r.URL.Query().Get("expected") != "200-299/404/405" {
					t.Error("unexpected Magpie probe")
				}
				fmt.Fprint(w, `{"delay":10}`)
			case "/proxies/" + route.current:
				fmt.Fprintf(w, `{"extra":{%q:{"history":[{"time":%q,"delay":0}]}}}`, target, time.Now().Format(time.RFC3339Nano))
			default:
				t.Error("unexpected backup probe after HTTP response")
				w.WriteHeader(404)
			}
		}))
		ctl := newHTTPCtl(srv.URL, "")
		h := aiHealth{route: route, fails: 2}
		delay, change := h.check(route, target, ctl.aiDelay)
		srv.Close()
		if delay != 0 || change || h.fails != 0 {
			t.Fatal("HTTP status mismatch must break transport failure streak")
		}
	}
}

func TestAIOverrides(t *testing.T) {
	handler := new(Heavy).ruleHandler()
	resp := httptest.NewRecorder()
	handler.ServeHTTP(resp, httptest.NewRequest("GET", "/Magpie.js", nil))
	if resp.Code != 200 || resp.Body.String() != magpieJS || !strings.Contains(magpieJS, "RM-Magpie-OpenAI") {
		t.Fatal("missing Magpie override")
	}
	for _, service := range []string{"Claude", "OpenAI", "OpenCode"} {
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest("GET", "/AI-"+service+".js", nil))
		if w.Code != 200 || !strings.Contains(w.Body.String(), "const service = '"+service+"'") || strings.Contains(w.Body.String(), "__SERVICE__") {
			t.Fatalf("invalid template for %s", service)
		}
	}
}
