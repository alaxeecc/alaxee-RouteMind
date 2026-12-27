package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func setNodeEndpointConfig(t *testing.T, e *Engine, body string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	e.ctl = newHTTPCtl("http://127.0.0.1:1", "")
	e.ctl.configPath = func() string { return path }
}

func TestStreamLogsUsesUnboundedHTTPClient(t *testing.T) {
	called := false
	ctl := &Ctl{
		base: "http://controller",
		streamRT: func(req *http.Request) (*http.Response, error) {
			called = true
			if _, ok := req.Context().Deadline(); ok {
				t.Fatal("stream request unexpectedly has a client timeout deadline")
			}
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     make(http.Header),
				Body:       http.NoBody,
				Request:    req,
			}, nil
		},
	}
	err := ctl.StreamLogs(context.Background(), "warning", func(string, string) {})
	if !called {
		t.Fatal("stream transport was not used")
	}
	if err == nil || !strings.Contains(err.Error(), "EOF") {
		t.Fatalf("StreamLogs() error = %v, want stream EOF", err)
	}
}

func TestStreamLogsCancellationClosesHTTPStream(t *testing.T) {
	started := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintln(w, `{"type":"warning","payload":"first"}`)
		w.(http.Flusher).Flush()
		close(started)
		<-r.Context().Done()
	}))
	defer server.Close()

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- newHTTPCtl(server.URL, "").StreamLogs(ctx, "warning", func(string, string) {})
	}()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("server did not start streaming")
	}
	// The normal HTTP client has a 10-second total timeout. Keep this stream
	// alive beyond that duration and verify it remains subscribed.
	select {
	case err := <-done:
		t.Fatalf("stream ended before cancellation: %v", err)
	case <-time.After(10500 * time.Millisecond):
	}
	cancel()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("StreamLogs() returned nil after context cancellation")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("StreamLogs() did not stop after context cancellation")
	}
}

func TestObserveDownloadLogAttributesAndDeduplicatesAttempts(t *testing.T) {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	e := testEngine(t, now)
	setNodeEndpointConfig(t, e, `proxies:
  - {name: node-a, type: vless, server: edge-a.example, port: 443}
  - {name: node-b, type: vless, server: edge-b.example, port: 8443}
`)
	e.wake = make(chan struct{}, 1)
	e.topSnap.Store([]string{"node-a", "node-a", "node-b", "node-a", "node-b", "node-a"})
	logLine := func(srcPort, endpoint string) string {
		return fmt.Sprintf("[TCP] dial 下载优选 (match rule) 127.0.0.1:%s(IDMan.exe) --> edge-a.example:443 error: %s connect error: dial tcp %s: i/o timeout", srcPort, endpoint, endpoint)
	}

	// Node names appearing only in destination/error text must not override endpoint attribution.
	e.observeDownloadLog(logLine("51001", "edge-b.example:8443") + " node-a")
	if e.isDLBanned("node-a") || !e.isDLBanned("node-b") {
		t.Fatalf("failure was not attributed only to the actual outbound endpoint: obs=%+v bannedA=%t bannedB=%t", e.dlObs, e.isDLBanned("node-a"), e.isDLBanned("node-b"))
	}

	// A real dial failure bans the exact node immediately; repeated warnings do
	// not alter attribution or extend the cooldown.
	line := logLine("51002", "edge-a.example:443")
	e.observeDownloadLog(line)
	e.observeDownloadLog(line)
	e.observeDownloadLog(line)
	if !e.isDLBanned("node-a") {
		t.Fatal("one confirmed dial failure did not ban the exact endpoint's pool node")
	}
}

func TestObserveDownloadLogIgnoresOtherProcessesAndRoutes(t *testing.T) {
	now := time.Now()
	e := testEngine(t, now)
	setNodeEndpointConfig(t, e, `proxies:
  - {name: node-a, type: vless, server: edge-a.example, port: 443}
`)
	e.topSnap.Store([]string{"node-a", "node-a"})
	for _, line := range []string{
		"[TCP] dial PROXY (match rule) 127.0.0.1:51001(IDMan.exe) --> x:443 error: edge-a.example:443 connect error: timeout",
		"[TCP] dial 下载优选 (match rule) 127.0.0.1:51001(msedge.exe) --> x:443 error: edge-a.example:443 connect error: timeout",
		"[TCP] dial 下载优选 (match rule) 127.0.0.1:51001(IDMan.exe) --> x:443 error: node-a:443 connect error: timeout",
	} {
		e.observeDownloadLog(line)
	}
	if len(e.dlObs) != 0 || e.isDLBanned("node-a") {
		t.Fatalf("unqualified logs changed download health state: %+v", e.dlObs)
	}
}

// Smart Mihomo's /proxies response omits server and port. Attribution must
// not silently fall back to a controller payload that happens to include them
// when the generated config is unavailable.
func TestObserveDownloadLogDoesNotUseProxiesEndpointForEndpoints(t *testing.T) {
	now := time.Now()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/proxies" {
			http.NotFound(w, r)
			return
		}
		_, _ = fmt.Fprint(w, `{"proxies":{"node-a":{"type":"VLESS","server":"edge-a.example","port":443}}}`)
	}))
	defer server.Close()
	e := testEngine(t, now)
	e.ctl = newHTTPCtl(server.URL, "")
	e.topSnap.Store([]string{"node-a", "node-a", "node-a"})
	for port := 51001; port <= 51003; port++ {
		e.observeDownloadLog(fmt.Sprintf("[TCP] dial 下载优选 (match rule) 127.0.0.1:%d(IDMan.exe) --> edge-a.example:443 error: edge-a.example:443 connect error: dial tcp edge-a.example:443: i/o timeout", port))
	}
	if len(e.dlObs) != 0 || e.isDLBanned("node-a") {
		t.Fatalf("attribution used /proxies endpoints instead of the generated config: obs=%+v", e.dlObs)
	}
}

func TestObserveDownloadLogRejectsAmbiguousEndpointsAcrossPool(t *testing.T) {
	now := time.Now()
	e := testEngine(t, now)
	setNodeEndpointConfig(t, e, `proxies:
  - {name: node-a, type: vless, server: edge-same.example, port: 443}
  - {name: node-b, type: vless, server: edge-same.example, port: 443}
`)
	e.topSnap.Store([]string{"node-a", "node-b"})
	for port := 51001; port <= 51004; port++ {
		e.observeDownloadLog(fmt.Sprintf("[TCP] dial 下载优选 (match rule) 127.0.0.1:%d(IDMan.exe) --> edge-same.example:443 error: edge-same.example:443 connect error: dial tcp edge-same.example:443: i/o timeout", port))
	}
	if len(e.dlObs) != 0 || e.isDLBanned("node-a") || e.isDLBanned("node-b") {
		t.Fatalf("ambiguous endpoint mapping was attributed: obs=%+v", e.dlObs)
	}
}

func TestObserveDownloadLogUsesStrictEndpointEncodedInProviderNodeName(t *testing.T) {
	now := time.Date(2026, 12, 27, 1, 3, 0, 0, time.UTC)
	e := testEngine(t, now)
	// Simulate Clash Party refreshing its local provider cache before the
	// running Mihomo provider snapshot. The current config no longer contains
	// this node, but its selected name still carries the exact server:port.
	setNodeEndpointConfig(t, e, "proxies: []\nproxy-providers: {}\n")
	node := "[Alaxee] 天诚优选1 | 泡菜欧巴 | KR | 168.107.24.181:443"
	e.topSnap.Store([]string{node, node, node})
	for i := 1; i <= dlFailureLimit; i++ {
		e.observeDownloadLog(fmt.Sprintf(
			"[TCP] dial 下载优选 (match rule) 127.0.0.1:%d(IDMan.exe) --> us.aws.cdn.hf.co:443 error: 168.107.24.181:443 connect error: dial tcp 168.107.24.181:443: i/o timeout",
			51000+i,
		))
	}
	if !e.isDLBanned(node) {
		t.Fatalf("selected stale provider endpoint was not isolated: obs=%+v", e.dlObs)
	}
}

func TestEndpointFromProxyNameRequiresExactHostPortSuffix(t *testing.T) {
	for _, name := range []string{
		"plain node",
		"[Alaxee] node | public-ip-example",
		"[Alaxee] node | public-ip-example:0",
		"[Alaxee] node | public-ip-example:65536",
		"[Alaxee] node | public-ip-example:443 extra",
	} {
		if ep, ok := endpointFromProxyName(name); ok {
			t.Errorf("endpointFromProxyName(%q) = %+v, true; want rejection", name, ep)
		}
	}
	ep, ok := endpointFromProxyName("[Alaxee] node | public-ip-example:443")
	if !ok || ep != (NodeEndpoint{Server: "public-ip-example", Port: 443}) {
		t.Fatalf("endpointFromProxyName() = %+v, %t", ep, ok)
	}
}

func TestObserveDownloadLogPrefersEndpointEncodedInStaleSelectedName(t *testing.T) {
	now := time.Date(2026, 12, 27, 1, 3, 0, 0, time.UTC)
	e := testEngine(t, now)
	node := "[Alaxee] 天诚优选1 | 泡菜欧巴 | KR | public-ip-tafnso:443"
	// The provider cache has already rotated this name to another server;
	// Mihomo's active connection still dials the endpoint embedded in the name.
	setNodeEndpointConfig(t, e, "proxies:\n  - {name: \"[Alaxee] 天诚优选1 | 泡菜欧巴 | KR | public-ip-tafnso:443\", type: trojan, server: replacement.example, port: 443}\n")
	e.topSnap.Store([]string{node, node, node})
	for i := 1; i <= dlFailureLimit; i++ {
		e.observeDownloadLog(fmt.Sprintf(
			"[TCP] dial 下载优选 (match rule) 127.0.0.1:%d(IDMan.exe) --> us.aws.cdn.hf.co:443 error: public-ip-tafnso:443 connect error: dial tcp public-ip-tafnso:443: i/o timeout",
			52000+i,
		))
	}
	if !e.isDLBanned(node) {
		t.Fatalf("stale selected endpoint was not isolated: obs=%+v", e.dlObs)
	}
}

func TestSuccessfulProbeClearsDownloadBanAndObservations(t *testing.T) {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	e := testEngine(t, now)
	e.dlBanned = map[string]time.Time{"node-a": now.Add(time.Hour)}
	e.dlObs = map[string]*dlObs{"node-a": {windowStart: now, failures: 2, attempts: map[string]time.Time{"127.0.0.1:51001": now}}}
	e.record("node-a", ProbeResult{Mbps: 12})
	if e.isDLBanned("node-a") {
		t.Fatal("successful probe did not clear download ban")
	}
	if _, ok := e.dlObs["node-a"]; ok {
		t.Fatal("successful probe did not clear failure observations")
	}
}
