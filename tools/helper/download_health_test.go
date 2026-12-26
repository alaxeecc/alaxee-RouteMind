package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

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
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/proxies" {
			http.NotFound(w, r)
			return
		}
		_, _ = fmt.Fprint(w, `{"proxies":{
			"node-a":{"type":"VLESS","server":"edge-a.example","port":443},
			"node-b":{"type":"VLESS","server":"edge-b.example","port":8443}
		}}`)
	}))
	defer server.Close()

	e := testEngine(t, now)
	e.ctl = newHTTPCtl(server.URL, "")
	e.wake = make(chan struct{}, 1)
	e.topSnap.Store([]string{"node-a", "node-a", "node-b", "node-a", "node-b", "node-a"})
	logLine := func(srcPort, endpoint string) string {
		return fmt.Sprintf("[TCP] dial 下载优选 (match rule) 127.0.0.1:%s(IDMan.exe) --> edge-a.example:443 error: %s connect error: dial tcp %s: i/o timeout", srcPort, endpoint, endpoint)
	}

	// Node names appearing only in destination/error text must not override endpoint attribution.
	e.observeDownloadLog(logLine("51001", "edge-b.example:8443") + " node-a")
	if e.isDLBanned("node-a") || e.isDLBanned("node-b") || e.dlObs["node-b"] == nil || e.dlObs["node-b"].failures != 1 {
		t.Fatalf("failure was not attributed only to the actual outbound endpoint: obs=%+v bannedA=%t bannedB=%t", e.dlObs, e.isDLBanned("node-a"), e.isDLBanned("node-b"))
	}

	// Several warning lines for the same source socket are one attempt.
	line := logLine("51002", "edge-a.example:443")
	e.observeDownloadLog(line)
	e.observeDownloadLog(line)
	e.observeDownloadLog(line)
	if e.isDLBanned("node-a") {
		t.Fatal("duplicate warnings for one source socket counted as multiple failures")
	}

	// Distinct inbound source sockets count once each; duplicated pool slots do not multiply them.
	e.observeDownloadLog(logLine("51003", "edge-a.example:443"))
	if e.isDLBanned("node-a") {
		t.Fatal("node banned before three distinct attempts")
	}
	e.observeDownloadLog(logLine("51004", "edge-a.example:443"))
	if !e.isDLBanned("node-a") {
		t.Fatal("three distinct failures did not ban the exact endpoint's pool node")
	}
	if e.isDLBanned("node-b") {
		t.Fatal("unrelated node was banned")
	}
}

func TestObserveDownloadLogIgnoresOtherProcessesAndRoutes(t *testing.T) {
	now := time.Now()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprint(w, `{"proxies":{"node-a":{"server":"edge-a.example","port":443}}}`)
	}))
	defer server.Close()
	e := testEngine(t, now)
	e.ctl = newHTTPCtl(server.URL, "")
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
