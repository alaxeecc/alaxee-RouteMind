package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func TestBuildStrategyPolicyCreatesIndependentHealthyFallbackGroups(t *testing.T) {
	policy, err := BuildStrategyPolicy(StrategyOptions{
		WebDomains:   []string{"example.com"},
		IDMProcesses: []string{"IDMan64.exe"},
		HealthURL:    "https://health.invalid/204",
	}, []string{"Node B", "DIRECT", "Node A"})
	if err != nil {
		t.Fatal(err)
	}
	if len(policy.Groups) != 2 {
		t.Fatalf("got %d groups", len(policy.Groups))
	}
	web, idm := policy.Groups[0], policy.Groups[1]
	if web.Name != webStrategyGroup || idm.Name != idmStrategyGroup || web.Type != "fallback" || idm.Type != "fallback" {
		t.Fatalf("unexpected groups: %+v %+v", web, idm)
	}
	if web.EmptyFallback != "DIRECT" || idm.EmptyFallback != "DIRECT" || web.URL == "" || web.Interval <= 0 || web.Timeout <= 0 {
		t.Fatalf("missing health or fallback settings: %+v", web)
	}
	web.Proxies[0] = "changed"
	if idm.Proxies[0] == "changed" {
		t.Fatal("web and IDM groups share selection state")
	}
	if strings.Join(policy.Rules, "|") != "GEOSITE,CN,DIRECT|GEOIP,CN,DIRECT|PROCESS-NAME,IDMan64.exe,RouteMind-IDM|PROCESS-NAME,chrome.exe,RouteMind-Web|PROCESS-NAME,msedge.exe,RouteMind-Web|PROCESS-NAME,firefox.exe,RouteMind-Web|DOMAIN-SUFFIX,example.com,RouteMind-Web" {
		t.Fatalf("unexpected rules: %v", policy.Rules)
	}
}

func TestBuildStrategyPolicyRejectsEmptyCandidates(t *testing.T) {
	if _, err := BuildStrategyPolicy(DefaultStrategyOptions(), nil); err == nil {
		t.Fatal("empty candidates must fail before configuration write")
	}
}

func TestBuildStrategyRanksWebAndIDMCandidatesIndependently(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/proxies" {
			_, _ = io.WriteString(w, `{"proxies":{"Node A":{"name":"Node A","type":"Vmess","alive":true},"Node B":{"name":"Node B","type":"Vmess","alive":true},"COMPATIBLE":{"name":"COMPATIBLE","type":"Compatible","alive":true},"PASS-RULE":{"name":"PASS-RULE","type":"PassRule","alive":true},"REJECT-DROP":{"name":"REJECT-DROP","type":"RejectDrop","alive":true},"DIRECT":{"name":"DIRECT","type":"Direct","alive":true}}}`)
			return
		}
		if strings.HasPrefix(r.URL.Path, "/proxies/") && strings.HasSuffix(r.URL.Path, "/delay") {
			candidate := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/proxies/"), "/delay")
			delay := 0
			if r.URL.Query().Get("url") == "web-health" {
				delay = map[string]int{"Node A": 20, "Node B": 40}[candidate]
			} else {
				delay = map[string]int{"Node A": 80, "Node B": 10}[candidate]
			}
			if delay == 0 {
				http.Error(w, "probe failed", http.StatusBadGateway)
				return
			}
			_, _ = io.WriteString(w, fmt.Sprintf(`{"delay":%d}`, delay))
			return
		}
		http.NotFound(w, r)
	}))
	defer server.Close()

	policy, err := newHTTPCtl(server.URL, "").BuildStrategy(context.Background(), StrategyOptions{
		HealthURL:    "web-health",
		WebHealthURL: "web-health",
		IDMHealthURL: "idm-health",
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(policy.Groups[0].Proxies, "|"); got != "Node A|Node B" || policy.Groups[0].DefaultSelected != "Node A" {
		t.Fatalf("web ranking was not latency based: %s selected=%s", got, policy.Groups[0].DefaultSelected)
	}
	if got := strings.Join(policy.Groups[1].Proxies, "|"); got != "Node B|Node A" || policy.Groups[1].DefaultSelected != "Node B" {
		t.Fatalf("IDM ranking was not independent: %s selected=%s", got, policy.Groups[1].DefaultSelected)
	}
	if policy.Groups[0].URL == policy.Groups[1].URL {
		t.Fatal("web and IDM groups must retain independent health URLs")
	}
}

func TestBuildStrategyUsesMultiSiteWebApplicationScoring(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/proxies" {
			_, _ = io.WriteString(w, `{"proxies":{"Node A":{"name":"Node A","type":"Vmess","alive":true},"Node B":{"name":"Node B","type":"Vmess","alive":true}}}`)
			return
		}
		if strings.HasPrefix(r.URL.Path, "/proxies/") && strings.HasSuffix(r.URL.Path, "/delay") {
			candidate := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/proxies/"), "/delay")
			probe := r.URL.Query().Get("url")
			if probe == "web-c" && candidate == "Node B" {
				http.Error(w, "probe failed", http.StatusBadGateway)
				return
			}
			delays := map[string]map[string]int{
				"Node A": {"web-a": 30, "web-b": 40, "web-c": 50},
				"Node B": {"web-a": 10, "web-b": 20},
			}
			delay := delays[candidate][probe]
			if delay == 0 {
				http.Error(w, "probe failed", http.StatusBadGateway)
				return
			}
			_, _ = io.WriteString(w, fmt.Sprintf(`{"delay":%d}`, delay))
			return
		}
		http.NotFound(w, r)
	}))
	defer server.Close()

	policy, err := newHTTPCtl(server.URL, "").BuildStrategy(context.Background(), StrategyOptions{
		WebProbeURLs: []string{"web-a", "web-b", "web-c"},
		IDMHealthURL: "web-a",
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(policy.Groups[0].Proxies, "|"); got != "Node A|Node B" {
		t.Fatalf("web scoring must prefer all-site success over one-site low delay: %s", got)
	}
}

func TestBuildStrategyWebApplicationScoringUsesDeterministicNameTieBreak(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/proxies" {
			_, _ = io.WriteString(w, `{"proxies":{"Node Z":{"name":"Node Z","type":"Vmess","alive":true},"Node A":{"name":"Node A","type":"Vmess","alive":true}}}`)
			return
		}
		if strings.HasPrefix(r.URL.Path, "/proxies/") && strings.HasSuffix(r.URL.Path, "/delay") {
			_, _ = io.WriteString(w, `{"delay":25}`)
			return
		}
		http.NotFound(w, r)
	}))
	defer server.Close()

	policy, err := newHTTPCtl(server.URL, "").BuildStrategy(context.Background(), StrategyOptions{
		WebProbeURLs: []string{"web-a", "web-b"},
		IDMHealthURL: "web-a",
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(policy.Groups[0].Proxies, "|"); got != "Node A|Node Z" {
		t.Fatalf("web ties must be deterministic by node name: %s", got)
	}
}

func TestBuildStrategyFailsWhenNoCandidatePassesHealthProbe(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/proxies" {
			_, _ = io.WriteString(w, `{"proxies":{"Node":{"name":"Node","type":"Vmess","alive":true}}}`)
			return
		}
		if strings.HasPrefix(r.URL.Path, "/proxies/") && strings.HasSuffix(r.URL.Path, "/delay") {
			http.Error(w, "probe failed", http.StatusBadGateway)
			return
		}
		http.NotFound(w, r)
	}))
	defer server.Close()

	_, err := newHTTPCtl(server.URL, "").BuildStrategy(context.Background(), DefaultStrategyOptions())
	if err == nil || !strings.Contains(err.Error(), "没有通过网页应用层探测") {
		t.Fatalf("unhealthy candidates must fail explicitly: %v", err)
	}
}

func TestProxyCandidatesExcludesBuiltinProxyTypes(t *testing.T) {
	states := map[string]ProxyState{
		"Node":          {Name: "Node", Type: "Vless"},
		"DIRECT":        {Name: "DIRECT", Type: "Direct"},
		"COMPATIBLE":    {Name: "COMPATIBLE", Type: "Compatible"},
		"PASS-RULE":     {Name: "PASS-RULE", Type: "PassRule"},
		"REJECT-DROP":   {Name: "REJECT-DROP", Type: "RejectDrop"},
		"MANUAL-SELECT": {Name: "MANUAL-SELECT", Type: "Selector"},
	}
	got := proxyCandidates(states)
	if strings.Join(got, "|") != "Node" {
		t.Fatalf("builtin proxy types must be excluded: %v", got)
	}
}

func TestMergeStrategyRulesPreservesExistingRulesAndPlacesGeneratedBeforeMatch(t *testing.T) {
	got := mergeStrategyRules([]string{
		"DOMAIN-SUFFIX,internal.invalid,DIRECT",
		"PROCESS-NAME,old.exe,RouteMind-Web",
		"MATCH,DIRECT",
	}, []string{"PROCESS-NAME,IDMan.exe,RouteMind-IDM"})
	want := []string{
		"PROCESS-NAME,IDMan.exe,RouteMind-IDM",
		"DOMAIN-SUFFIX,internal.invalid,DIRECT",
		"MATCH,DIRECT",
	}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestApplyStrategyUsesAuthenticatedMihomoConfigAPI(t *testing.T) {
	var method, path, auth, payload string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth = r.Header.Get("Authorization")
		method, path = r.Method, r.URL.String()
		if r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/proxies/") && strings.HasSuffix(r.URL.Path, "/delay") {
			_, _ = io.WriteString(w, `{"delay":25}`)
			return
		}
		switch r.URL.Path {
		case "/proxies":
			_, _ = io.WriteString(w, `{"proxies":{"Node":{"name":"Node","type":"Vmess","alive":true},"DIRECT":{"name":"DIRECT","type":"DIRECT","alive":true}}}`)
		case "/configs":
			if r.Method == http.MethodGet {
				_, _ = io.WriteString(w, `{"rules":["MATCH,DIRECT"],"proxy-groups":[{"name":"old","type":"select","proxies":["Node"]}]}`)
				return
			}
			data, _ := io.ReadAll(r.Body)
			payload = string(data)
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	ctl := newHTTPCtl(server.URL, "secret")
	if err := ctl.ApplyStrategy(context.Background(), StrategyOptions{IDMProcesses: []string{"IDMan.exe"}}); err != nil {
		t.Fatal(err)
	}
	if method != http.MethodPut || path != "/configs?force=true" || auth != "Bearer secret" {
		t.Fatalf("unexpected API call %s %s %q", method, path, auth)
	}
	if !strings.Contains(payload, `RouteMind-Web`) || !strings.Contains(payload, `RouteMind-IDM`) || !strings.Contains(payload, `PROCESS-NAME,IDMan.exe,RouteMind-IDM`) {
		t.Fatalf("strategy payload missing generated policy: %s", payload)
	}
}

func TestStrategyStatusExplainsCurrentFailureAndFallback(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/proxies" {
			http.NotFound(w, r)
			return
		}
		_, _ = io.WriteString(w, `{"proxies":{
"RouteMind-Web":{"name":"RouteMind-Web","type":"Fallback","now":"Node A","fixed":"Node A","all":["Node A","Node B"],"emptyFallback":"DIRECT"},
"RouteMind-IDM":{"name":"RouteMind-IDM","type":"Fallback","now":"Node B","all":["Node A","Node B"],"emptyFallback":"DIRECT"},
"Node A":{"name":"Node A","type":"Vmess","alive":false},
"Node B":{"name":"Node B","type":"Vmess","alive":false},
"DIRECT":{"name":"DIRECT","type":"DIRECT","alive":true}}}`)
	}))
	defer server.Close()
	status, err := newHTTPCtl(server.URL, "").StrategyStatus(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(status.Web.Failure, `当前选择 "Node A" 健康检查失败`) || !strings.Contains(status.IDM.Failure, `当前选择 "Node B" 健康检查失败`) {
		t.Fatalf("failure explanation missing: %+v", status)
	}
	if len(status.Web.Unavailable) != 2 || len(status.IDM.Unavailable) != 2 {
		t.Fatalf("unavailable nodes missing: %+v", status)
	}
}

func TestStrategyHandlerExposesStatusAndKeepsShellHandlerSeparate(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/proxies" {
			http.NotFound(w, r)
			return
		}
		_, _ = io.WriteString(w, `{"proxies":{"RouteMind-Web":{"type":"Fallback","now":"Node","all":["Node"],"emptyFallback":"DIRECT"},"RouteMind-IDM":{"type":"Fallback","now":"Node","all":["Node"],"emptyFallback":"DIRECT"},"Node":{"type":"Vmess","alive":true},"DIRECT":{"type":"DIRECT","alive":true}}}`)
	}))
	defer server.Close()
	discover := func(*Ctl) (*Ctl, ProxyPorts, error) { return newHTTPCtl(server.URL, ""), ProxyPorts{}, nil }
	handler := shellHandler(func() (ProxyPorts, error) { return ProxyPorts{MixedPort: 17890}, nil })
	handler.Handle("/strategy/", strategyHandler(discover, t.TempDir()+"\\strategy-state.json"))
	status := httptest.NewRecorder()
	handler.ServeHTTP(status, httptest.NewRequest(http.MethodGet, "/strategy/status", nil))
	if status.Code != http.StatusOK || !strings.Contains(status.Body.String(), `"current":"Node"`) {
		t.Fatalf("unexpected status response %d %q", status.Code, status.Body.String())
	}
	shell := httptest.NewRecorder()
	handler.ServeHTTP(shell, httptest.NewRequest(http.MethodGet, "/shell-port", nil))
	if shell.Code != http.StatusOK || shell.Body.String() != "17890" {
		t.Fatalf("shell entry changed: %d %q", shell.Code, shell.Body.String())
	}
}

func TestStrategyStatusDistinguishesDisabledFromMissingGroups(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"proxies":{}}`)
	}))
	defer server.Close()
	statePath := filepath.Join(t.TempDir(), "strategy-state.json")
	discover := func(*Ctl) (*Ctl, ProxyPorts, error) { return newHTTPCtl(server.URL, ""), ProxyPorts{}, nil }
	handler := strategyHandler(discover, statePath)
	for _, applied := range []bool{false, true} {
		if applied {
			if err := saveStrategyState(statePath, StrategySnapshot{RulesPresent: true, Rules: []string{"MATCH,DIRECT"}}); err != nil {
				t.Fatal(err)
			}
		}
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/strategy/status", nil))
		var status StrategyStatus
		if err := json.Unmarshal(recorder.Body.Bytes(), &status); err != nil {
			t.Fatal(err)
		}
		if status.Applied != applied || (status.Failure != "") != applied {
			t.Fatalf("unexpected status for applied=%t: %+v", applied, status)
		}
	}
}

func TestStrategyHandlerRequiresLoopbackTokenWhenConfigured(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/proxies" {
			_, _ = io.WriteString(w, `{"proxies":{"RouteMind-Web":{"type":"Fallback","now":"Node","all":["Node"],"emptyFallback":"DIRECT"},"RouteMind-IDM":{"type":"Fallback","now":"Node","all":["Node"],"emptyFallback":"DIRECT"},"Node":{"type":"Vmess","alive":true}}}`)
			return
		}
		http.NotFound(w, r)
	}))
	defer server.Close()
	discover := func(*Ctl) (*Ctl, ProxyPorts, error) { return newHTTPCtl(server.URL, ""), ProxyPorts{}, nil }
	handler := strategyHandler(discover, t.TempDir()+"\\strategy-state.json", "secret")

	unauthorized := httptest.NewRecorder()
	unauthorizedRequest := httptest.NewRequest(http.MethodGet, "/strategy/status", nil)
	unauthorizedRequest.RemoteAddr = "127.0.0.1:12345"
	handler.ServeHTTP(unauthorized, unauthorizedRequest)
	if unauthorized.Code != http.StatusForbidden {
		t.Fatalf("missing token was accepted: %d %q", unauthorized.Code, unauthorized.Body.String())
	}

	nonLoopback := httptest.NewRecorder()
	nonLoopbackRequest := httptest.NewRequest(http.MethodGet, "/strategy/status", nil)
	nonLoopbackRequest.RemoteAddr = "192.0.2.1:12345"
	nonLoopbackRequest.Header.Set("X-RouteMind-Strategy-Token", "secret")
	handler.ServeHTTP(nonLoopback, nonLoopbackRequest)
	if nonLoopback.Code != http.StatusForbidden {
		t.Fatalf("non-loopback request was accepted: %d %q", nonLoopback.Code, nonLoopback.Body.String())
	}

	authorized := httptest.NewRecorder()
	authorizedRequest := httptest.NewRequest(http.MethodGet, "/strategy/status", nil)
	authorizedRequest.RemoteAddr = "127.0.0.1:12345"
	authorizedRequest.Header.Set("X-RouteMind-Strategy-Token", "secret")
	handler.ServeHTTP(authorized, authorizedRequest)
	if authorized.Code != http.StatusOK || !strings.Contains(authorized.Body.String(), `"current":"Node"`) {
		t.Fatalf("valid token was rejected: %d %q", authorized.Code, authorized.Body.String())
	}
}

func TestStrategyHandlerPersistsSnapshotBeforeMihomoWrite(t *testing.T) {
	statePath := filepath.Join(t.TempDir(), "strategy-state.json")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/proxies":
			_, _ = io.WriteString(w, `{"proxies":{"Node":{"name":"Node","type":"Vmess","alive":true},"DIRECT":{"name":"DIRECT","type":"Direct","alive":true}}}`)
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/proxies/") && strings.HasSuffix(r.URL.Path, "/delay"):
			_, _ = io.WriteString(w, `{"delay":25}`)
		case r.Method == http.MethodGet && r.URL.Path == "/configs":
			_, _ = io.WriteString(w, `{"rules":["MATCH,DIRECT"],"proxy-groups":[{"name":"original","type":"select","proxies":["Node"]}]}`)
		case r.Method == http.MethodPut && r.URL.Path == "/configs":
			if _, err := os.Stat(statePath); err != nil {
				t.Errorf("strategy state was not persisted before Mihomo write: %v", err)
			}
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	discover := func(*Ctl) (*Ctl, ProxyPorts, error) { return newHTTPCtl(server.URL, ""), ProxyPorts{}, nil }
	handler := strategyHandler(discover, statePath, "secret")
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPost, "/strategy/apply", strings.NewReader(`{}`))
	request.RemoteAddr = "127.0.0.1:12345"
	request.Header.Set("X-RouteMind-Strategy-Token", "secret")
	handler.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("strategy apply failed: %d %q", recorder.Code, recorder.Body.String())
	}
	if _, err := os.Stat(statePath); err != nil {
		t.Fatalf("strategy state missing after apply: %v", err)
	}
}

func TestApplyStrategyRollsBackAfterMihomoWriteFailure(t *testing.T) {
	putCalls := 0
	var rollbackPayload string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/proxies/") && strings.HasSuffix(r.URL.Path, "/delay"):
			_, _ = io.WriteString(w, `{"delay":25}`)
		case r.Method == http.MethodGet && r.URL.Path == "/proxies":
			_, _ = io.WriteString(w, `{"proxies":{"Node":{"name":"Node","type":"Vmess","alive":true},"DIRECT":{"name":"DIRECT","type":"DIRECT","alive":true}}}`)
		case r.Method == http.MethodGet && r.URL.Path == "/configs":
			_, _ = io.WriteString(w, `{"rules":["MATCH,DIRECT"],"proxy-groups":[{"name":"original","type":"select","proxies":["Node"]}]}`)
		case r.Method == http.MethodPut && r.URL.Path == "/configs":
			putCalls++
			data, _ := io.ReadAll(r.Body)
			if putCalls == 2 {
				rollbackPayload = string(data)
			}
			if putCalls == 1 {
				http.Error(w, "write failed", http.StatusBadGateway)
				return
			}
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	_, err := newHTTPCtl(server.URL, "").ApplyStrategyWithSnapshot(context.Background(), DefaultStrategyOptions())
	if err == nil || putCalls != 2 {
		t.Fatalf("expected failed apply with one rollback, err=%v puts=%d", err, putCalls)
	}
	if !strings.Contains(rollbackPayload, `original`) || strings.Contains(rollbackPayload, `RouteMind-Web`) {
		t.Fatalf("rollback did not restore owned fields: %s", rollbackPayload)
	}
}

func TestStrategyStateRoundTripAndIncompleteConfigError(t *testing.T) {
	path := t.TempDir() + "\\strategy-state.json"
	want := StrategySnapshot{
		ProxyGroupsPresent: true,
		ProxyGroups:        []any{map[string]any{"name": "original"}},
		RulesPresent:       true,
		Rules:              []string{"MATCH,DIRECT"},
	}
	if err := saveStrategyState(path, want); err != nil {
		t.Fatal(err)
	}
	got, applied, err := loadStrategyState(path)
	if err != nil || !applied || len(got.ProxyGroups) != 1 || got.Rules[0] != "MATCH,DIRECT" {
		t.Fatalf("state round trip failed: %+v applied=%v err=%v", got, applied, err)
	}
	if err := clearStrategyState(path); err != nil {
		t.Fatal(err)
	}
	if _, applied, err := loadStrategyState(path); err != nil || applied {
		t.Fatalf("cleared state remains: applied=%v err=%v", applied, err)
	}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/proxies" {
			_, _ = io.WriteString(w, `{"proxies":{"Node":{"type":"Vmess","alive":true}}}`)
			return
		}
		if r.URL.Path == "/configs" {
			_, _ = io.WriteString(w, `{}`)
			return
		}
		http.NotFound(w, r)
	}))
	defer server.Close()
	if _, err := newHTTPCtl(server.URL, "").ApplyStrategyWithSnapshot(context.Background(), DefaultStrategyOptions()); err == nil {
		t.Fatal("incomplete Mihomo config must fail without a write")
	}
}

func TestMonitorReselectsOnlyAfterConfirmedIndependentDegradation(t *testing.T) {
	statePath := filepath.Join(t.TempDir(), "strategy-state.json")
	options := DefaultStrategyOptions()
	options.WebProbeURLs = []string{"web-a", "web-b", "web-c"}
	options.IDMHealthURL = "idm-health"
	policy, err := BuildStrategyPolicy(options, []string{"A", "B"})
	if err != nil {
		t.Fatal(err)
	}
	if err := saveStrategyRecord(statePath, strategyState{
		Snapshot: StrategySnapshot{RulesPresent: true, Rules: []string{"MATCH,DIRECT"}},
		Policy:   policy,
		Options:  options,
	}); err != nil {
		t.Fatal(err)
	}
	var switched atomic.Bool
	var puts atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/proxies":
			current := "A"
			if switched.Load() {
				current = "B"
			}
			_, _ = io.WriteString(w, fmt.Sprintf(`{"proxies":{
"RouteMind-Web":{"name":"RouteMind-Web","type":"Fallback","now":%q,"fixed":"","all":["A","B"],"emptyFallback":"DIRECT"},
"RouteMind-IDM":{"name":"RouteMind-IDM","type":"Fallback","now":%q,"fixed":"","all":["A","B"],"emptyFallback":"DIRECT"},
"A":{"name":"A","type":"Vmess","alive":true,"history":[{"delay":400}]},
"B":{"name":"B","type":"Vmess","alive":true,"history":[{"delay":100}]}}}`, current, current))
		case r.Method == http.MethodGet && r.URL.Path == "/configs":
			payload, _ := json.Marshal(map[string]any{"rules": policy.Rules})
			_, _ = w.Write(payload)
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/proxies/") && strings.HasSuffix(r.URL.Path, "/delay"):
			candidate := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/proxies/"), "/delay")
			delay := 400
			if candidate == "B" {
				delay = 100
			}
			_, _ = io.WriteString(w, fmt.Sprintf(`{"delay":%d}`, delay))
		case r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, "/proxies/"):
			puts.Add(1)
			switched.Store(true)
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	discover := func(*Ctl) (*Ctl, ProxyPorts, error) { return newHTTPCtl(server.URL, ""), ProxyPorts{}, nil }
	webState := &strategyMonitorGroup{BaselineDelay: 100}
	idmState := &strategyMonitorGroup{BaselineDelay: 100}
	ctx := context.Background()
	for i := 0; i < strategySlowConfirmations; i++ {
		monitorStrategyOnce(ctx, discover, statePath, webState, idmState, filepath.Join(t.TempDir(), "monitor.log"))
	}
	if got := puts.Load(); got != 2 {
		t.Fatalf("web and IDM should each switch once after confirmation, puts=%d", got)
	}
}

func TestStrategyMatchesDetectsExternalReloadedRulesAndGroups(t *testing.T) {
	policy, err := BuildStrategyPolicy(DefaultStrategyOptions(), []string{"A", "B"})
	if err != nil {
		t.Fatal(err)
	}
	valid := true
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/proxies" {
			if valid {
				_, _ = io.WriteString(w, `{"proxies":{"RouteMind-Web":{"type":"Fallback","all":["A","B"],"emptyFallback":"DIRECT"},"RouteMind-IDM":{"type":"Fallback","all":["A","B"],"emptyFallback":"DIRECT"}}}`)
			} else {
				_, _ = io.WriteString(w, `{"proxies":{"RouteMind-Web":{"type":"Fallback","all":["A"],"emptyFallback":"DIRECT"},"RouteMind-IDM":{"type":"Fallback","all":["A","B"],"emptyFallback":"DIRECT"}}}`)
			}
			return
		}
		if r.URL.Path == "/configs" {
			rules := policy.Rules
			if !valid {
				rules = []string{"MATCH,DIRECT"}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"rules": rules})
			return
		}
		http.NotFound(w, r)
	}))
	defer server.Close()
	ctl := newHTTPCtl(server.URL, "")
	matched, err := ctl.StrategyMatches(context.Background(), policy)
	if err != nil || !matched {
		t.Fatalf("valid runtime policy did not match: matched=%v err=%v", matched, err)
	}
	valid = false
	matched, err = ctl.StrategyMatches(context.Background(), policy)
	if err != nil || matched {
		t.Fatalf("external reload was not detected: matched=%v err=%v", matched, err)
	}
}

func TestPatchConfigYAMLPreservesOwnedFieldsAndSeparatesGeneratedRules(t *testing.T) {
	policy, err := BuildStrategyPolicy(StrategyOptions{IDMProcesses: []string{"IDMan.exe"}}, []string{"DIRECT", "Node A"})
	if err != nil {
		t.Fatal(err)
	}
	original := []byte("mode: rule\nproxy-groups:\n  - name: ORIGINAL\n    type: select\n    proxies:\n      - DIRECT\nrules:\n  - DOMAIN-SUFFIX,internal.invalid,DIRECT\n  - MATCH,ORIGINAL\nlog-level: info\n")
	patched, err := patchConfigYAML(original, policy)
	if err != nil {
		t.Fatal(err)
	}
	text := string(patched)
	if !strings.Contains(text, `name: "RouteMind-Web"`) || !strings.Contains(text, `name: "RouteMind-IDM"`) {
		t.Fatalf("generated groups missing: %s", text)
	}
	if !strings.Contains(text, `PROCESS-NAME,IDMan.exe,RouteMind-IDM`) || !strings.Contains(text, `PROCESS-NAME,chrome.exe,RouteMind-Web`) {
		t.Fatalf("generated rules missing: %s", text)
	}
	if strings.Index(text, "rules:\n") > strings.Index(text, `GEOSITE,CN,DIRECT`) {
		t.Fatalf("generated rules must remain under the rules section: %s", text)
	}
	if strings.Index(text, "RouteMind-IDM") > strings.Index(text, "MATCH,ORIGINAL") {
		t.Fatalf("generated rules must precede MATCH: %s", text)
	}
	if !strings.Contains(text, "name: ORIGINAL") || !strings.Contains(text, "log-level: info") {
		t.Fatalf("unowned config was not preserved: %s", text)
	}
}

func TestApplyStrategyUsesLocalConfigWhenConfigsOmitsPolicyFields(t *testing.T) {
	dir := t.TempDir()
	configPath := filepath.Join(dir, "config.yaml")
	original := []byte("mode: rule\nproxy-groups:\n  - name: ORIGINAL\n    type: select\n    proxies:\n      - DIRECT\nrules:\n  - MATCH,ORIGINAL\n")
	if err := os.WriteFile(configPath, original, 0o600); err != nil {
		t.Fatal(err)
	}
	var putPayloads []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/proxies/") && strings.HasSuffix(r.URL.Path, "/delay"):
			_, _ = io.WriteString(w, `{"delay":25}`)
		case r.Method == http.MethodGet && r.URL.Path == "/proxies":
			_, _ = io.WriteString(w, `{"proxies":{"Node A":{"name":"Node A","type":"Vmess","alive":true},"DIRECT":{"name":"DIRECT","type":"DIRECT","alive":true}}}`)
		case r.Method == http.MethodGet && r.URL.Path == "/configs":
			_, _ = io.WriteString(w, `{"mode":"rule","mixed-port":7890}`)
		case r.Method == http.MethodPut && r.URL.Path == "/configs":
			var body struct {
				Payload string `json:"payload"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Fatal(err)
			}
			putPayloads = append(putPayloads, body.Payload)
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	ctl := newHTTPCtl(server.URL, "")
	ctl.configPath = configPath
	snapshot, err := ctl.ApplyStrategyWithSnapshot(context.Background(), DefaultStrategyOptions())
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.ConfigPath != configPath || snapshot.ConfigSHA256 == "" || len(putPayloads) != 1 {
		t.Fatalf("local config snapshot was not used: %+v puts=%d", snapshot, len(putPayloads))
	}
	if !strings.Contains(putPayloads[0], "RouteMind-Web") || !strings.Contains(putPayloads[0], "RouteMind-IDM") {
		t.Fatalf("generated policy missing from full payload: %s", putPayloads[0])
	}
	if string(mustReadFile(t, configPath)) != string(original) {
		t.Fatal("apply changed the permanent config file")
	}
	if err := ctl.RestoreStrategy(context.Background(), snapshot); err != nil {
		t.Fatal(err)
	}
	if len(putPayloads) != 2 || strings.Contains(putPayloads[1], "RouteMind-Web") || strings.Contains(putPayloads[1], "RouteMind-IDM") {
		t.Fatalf("restore payload did not remove generated policy: %s", putPayloads[len(putPayloads)-1])
	}
}

func TestApplyStrategyRejectsIncompleteLocalConfigWithoutWrite(t *testing.T) {
	dir := t.TempDir()
	configPath := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(configPath, []byte("mode: rule\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	puts := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/proxies/") && strings.HasSuffix(r.URL.Path, "/delay") {
			_, _ = io.WriteString(w, `{"delay":25}`)
			return
		}
		if r.Method == http.MethodGet && r.URL.Path == "/proxies" {
			_, _ = io.WriteString(w, `{"proxies":{"Node":{"name":"Node","type":"Vmess","alive":true}}}`)
			return
		}
		if r.Method == http.MethodGet && r.URL.Path == "/configs" {
			_, _ = io.WriteString(w, `{"mode":"rule"}`)
			return
		}
		if r.Method == http.MethodPut {
			puts++
		}
		http.NotFound(w, r)
	}))
	defer server.Close()
	ctl := newHTTPCtl(server.URL, "")
	ctl.configPath = configPath
	if _, err := ctl.ApplyStrategyWithSnapshot(context.Background(), DefaultStrategyOptions()); err == nil || puts != 0 {
		t.Fatalf("incomplete local config must fail before write: err=%v puts=%d", err, puts)
	}
}

func mustReadFile(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}
