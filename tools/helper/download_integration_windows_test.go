package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math/rand"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	dlSize = 1<<20 + 137
	dlCut  = 273123 // deliberately not aligned with a read buffer
	dlETag = `"fixture-v1"`
)

// The only HTTP peers are the controller and two loopback nodes. Both nodes
// serve the same absolute URL as HTTP proxies, without forwarding any request.
type downloadFixture struct {
	e       *Engine
	nodes   map[string]*httptest.Server
	payload []byte
}

func (f *downloadFixture) warning(port int) string {
	addr := f.nodes["A"].Listener.Addr()
	return fmt.Sprintf("[TCP] dial 下载优选 (match rule) 127.0.0.1:%d(IDMan.exe) --> %s error: %s connect error: dial tcp %s: i/o timeout",
		port, f.nodes["B"].Listener.Addr(), addr, addr)
}

func newDownloadFixture(t *testing.T) *downloadFixture {
	t.Helper()
	f := &downloadFixture{nodes: make(map[string]*httptest.Server), payload: make([]byte, dlSize)}
	_, _ = rand.New(rand.NewSource(2603)).Read(f.payload)
	var mu sync.Mutex
	px := map[string]ProxyInfo{
		GroupProbe: {All: []string{"A", "B"}, Now: "B"},
		"SMART":    {Type: "Smart"},
	}
	nodeAddrs := make(map[string]*net.TCPAddr)
	for _, g := range TopGroups {
		px[g] = ProxyInfo{All: []string{"SMART", "A", "B"}, Now: "SMART"}
	}
	for _, name := range []string{"A", "B"} {
		node := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !r.URL.IsAbs() || r.Method != http.MethodGet {
				http.Error(w, "expected HTTP proxy GET", http.StatusBadRequest)
				return
			}
			w.Header().Set("X-Node", name)
			w.Header().Set("ETag", dlETag)
			w.Header().Set("Content-Type", "application/octet-stream")
			// Include a small fixture delay: loopback TTFB can be below the
			// Windows timer resolution and Engine.record truncates to whole ms.
			time.Sleep(3 * time.Millisecond)
			switch r.URL.Path {
			case "/file":
				if name == "A" {
					w.Header().Set("Content-Length", strconv.Itoa(dlSize))
					_, _ = w.Write(f.payload[:dlCut]) // net/http closes the short response
					return
				}
			case "/probe":
				mu.Lock()
				selected := px[GroupProbe].Now
				mu.Unlock()
				if selected != name {
					http.Error(w, "wrong probe selector", http.StatusBadGateway)
					return
				}
			default:
				http.NotFound(w, r)
				return
			}
			http.ServeContent(w, r, "fixture.bin", time.Time{}, bytes.NewReader(f.payload))
		}))
		t.Cleanup(node.Close)
		f.nodes[name] = node
		addr := node.Listener.Addr().(*net.TCPAddr)
		nodeAddrs[name] = addr
		px[name] = ProxyInfo{Name: name, Type: "Http"}
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /proxies", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{"proxies": px})
	})
	mux.HandleFunc("PUT /proxies/{group}", func(w http.ResponseWriter, r *http.Request) {
		var body struct{ Name string }
		mu.Lock()
		defer mu.Unlock()
		group := r.PathValue("group")
		p := px[group]
		if json.NewDecoder(r.Body).Decode(&body) != nil || !slices.Contains(p.All, body.Name) {
			http.Error(w, "invalid selection", http.StatusBadRequest)
			return
		}
		p.Now = body.Name
		px[group] = p
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("GET /providers/proxies", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"providers":{}}`)
	})
	mux.HandleFunc("GET /connections", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"connections":[]}`)
	})
	mux.HandleFunc("GET /logs", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("level") != "warning" {
			http.Error(w, "wrong subscription", http.StatusBadRequest)
			return
		}
		for _, port := range []int{51001, 51001, 51002, 51003} {
			_ = json.NewEncoder(w).Encode(LogEvent{Type: "warning", Payload: f.warning(port)})
			w.(http.Flusher).Flush()
		}
		<-r.Context().Done()
	})
	controller := httptest.NewServer(mux)
	t.Cleanup(controller.Close)
	cfg := DefaultConfig()
	cfg.DataDir, cfg.LatencyURL = t.TempDir(), ""
	cfg.TestURLs = []string{f.nodes["B"].URL + "/probe"}
	cfg.ProbePort = nodeAddrs["A"].Port // dedicated retest listener for A only
	cfg.TopK, cfg.Explore, cfg.Streams, cfg.Gap = 1, 0, 1, time.Millisecond
	cfg.QuickBytes = dlSize
	f.e = NewEngine(cfg, newHTTPCtl(controller.URL, ""), log.New(io.Discard, "", 0))
	// Exercise the same attribution path as the real Smart core: /proxies does
	// not expose server/port, so endpoint data must come from generated config.
	configPath := filepath.Join(t.TempDir(), "config.yaml")
	config := fmt.Sprintf("proxies:\n  - name: A\n    type: http\n    server: %s\n    port: %d\n  - name: B\n    type: http\n    server: %s\n    port: %d\n",
		nodeAddrs["A"].IP, nodeAddrs["A"].Port, nodeAddrs["B"].IP, nodeAddrs["B"].Port)
	if err := os.WriteFile(configPath, []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	f.e.ctl.configPath = func() string { return configPath }
	// Seed the incumbent deterministically; the recovery round measures real HTTP.
	f.e.record("A", ProbeResult{Mbps: 2})
	f.e.record("B", ProbeResult{Mbps: 1})
	if err := f.e.Steer(nil); err != nil {
		t.Fatal(err)
	}
	return f
}

// Read back the controller's selectors, not just the engine's desired pool.
func (f *downloadFixture) pool(t *testing.T) []string {
	t.Helper()
	v, err := f.e.view()
	if err != nil {
		t.Fatal(err)
	}
	var selected []string
	for _, g := range TopGroups {
		selected = append(selected, v.topNow[g])
	}
	if !slices.Equal(selected, f.e.st.Top) || !slices.Equal(selected, f.e.loadState().Top) {
		t.Fatalf("controller=%v, engine=%v, saved=%v", selected, f.e.st.Top, f.e.loadState().Top)
	}
	return selected
}

func TestDownloadIntegrationIDMIsolationResumeAndRecovery(t *testing.T) {
	f := newDownloadFixture(t)
	e := f.e
	file := filepath.Join(t.TempDir(), "download.part")
	// This test client stands in for IDM. RouteMind selects the node; the
	// client, not the engine, owns the file and requests the missing bytes.
	fetch := func(wantNode string, offset int64) {
		t.Helper()
		selected := f.pool(t)[0]
		if selected != wantNode {
			t.Fatalf("selected %q, want %q", selected, wantNode)
		}
		proxy, err := url.Parse(f.nodes[selected].URL)
		if err != nil {
			t.Fatal(err)
		}
		client := &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(proxy), DisableKeepAlives: true}, Timeout: 5 * time.Second}
		req, err := http.NewRequest(http.MethodGet, f.nodes["B"].URL+"/file", nil)
		if err != nil {
			t.Fatal(err)
		}
		status, contentRange := http.StatusOK, ""
		if offset != 0 {
			req.Header.Set("Range", fmt.Sprintf("bytes=%d-", offset))
			req.Header.Set("If-Range", dlETag)
			status = http.StatusPartialContent
			contentRange = fmt.Sprintf("bytes %d-%d/%d", offset, dlSize-1, dlSize)
		}
		out, err := os.OpenFile(file, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
		if err != nil {
			t.Fatal(err)
		}
		defer out.Close()
		start := time.Now()
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != status || resp.Header.Get("X-Node") != selected || resp.Header.Get("ETag") != dlETag ||
			resp.Header.Get("Content-Range") != contentRange || resp.ContentLength != dlSize-offset {
			t.Fatalf("offset=%d: unexpected HTTP %d headers=%v", offset, resp.StatusCode, resp.Header)
		}
		var first [1]byte
		if _, err := io.ReadFull(resp.Body, first[:]); err != nil {
			t.Fatal(err)
		}
		ttfb := time.Since(start)
		n, err := io.Copy(out, io.MultiReader(bytes.NewReader(first[:]), resp.Body))
		elapsed := time.Since(start)
		if (offset == 0 && (n != dlCut || !errors.Is(err, io.ErrUnexpectedEOF))) ||
			(offset > 0 && (n != dlSize-offset || err != nil)) {
			t.Fatalf("offset=%d: read %d bytes, err=%v", offset, n, err)
		}
		if ttfb <= 0 || elapsed < ttfb {
			t.Fatalf("invalid loopback timings: TTFB=%s elapsed=%s", ttfb, elapsed)
		}
		throughput := float64(n) * 8 / elapsed.Seconds() / 1e6
		if throughput <= 0 {
			t.Fatalf("invalid throughput %v for %d bytes in %s", throughput, n, elapsed)
		}
		t.Logf("node=%s status=%d offset=%d size=%d TTFB=%s elapsed=%s throughput=%.2f Mbps",
			selected, status, offset, n, ttfb, elapsed, throughput)
	}
	fetch("A", 0)
	partial, err := os.Stat(file)
	if err != nil {
		t.Fatal(err)
	}
	if partial.Size() != dlCut {
		t.Fatalf("partial size=%d, want %d", partial.Size(), dlCut)
	}
	// A truncated body is not dial evidence. Only the subsequent simulated
	// IDM connect failures on /logs should wake the engine for re-steering.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		e.watchDownloadLogs(ctx)
	}()
	select {
	case <-e.wakeCh():
	case <-ctx.Done():
		t.Fatal("no re-steer notification from warning stream")
	}
	cancel()
	<-done
	if !e.topHasDLBanned() || !e.isDLBanned("A") || e.isDLBanned("B") {
		t.Fatalf("wrong isolation after IDM failures: %v", e.dlBanned)
	}
	if err := e.Steer(nil); err != nil {
		t.Fatal(err)
	}
	for _, n := range f.pool(t) {
		if n != "B" {
			t.Fatalf("expected only B during isolation, got %v", e.st.Top)
		}
	}
	fetch("B", partial.Size())
	saved, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if len(saved) != dlSize || sha256.Sum256(saved) != sha256.Sum256(f.payload) {
		t.Fatalf("resumed file corrupted: bytes=%d sha256=%x", len(saved), sha256.Sum256(saved))
	}
	t.Logf("resumed bytes=%d sha256=%x", len(saved), sha256.Sum256(saved))

	// A failed probe removes A's speed score. With only one quick slot, it
	// can beat healthy B to a real retest only through isolation priority.
	r := Probe(context.Background(), e.spec(f.nodes["B"].URL+"/file", dlSize, 3*time.Second, 1))
	if !errors.Is(r.Err, io.ErrUnexpectedEOF) || r.Bytes != dlCut {
		t.Fatalf("truncated probe: %+v", r)
	}
	e.record("A", r)
	if !e.isDLBanned("A") || e.Score("A") != 0 {
		t.Fatal("short probe incorrectly restored A")
	}
	if err := e.Round(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	a := e.st.Nodes["A"]
	if e.isDLBanned("A") || a.Samples != 2 || a.LastMbps <= 0 || a.TTFBMs <= 0 || f.pool(t)[0] != "A" {
		t.Fatalf("successful priority retest did not restore A: %+v pool=%v", a, e.st.Top)
	}
	t.Logf("recovery probe: TTFB=%.0f ms throughput=%.2f Mbps", a.TTFBMs, a.LastMbps)
}

func TestDownloadIntegrationIDMFailureWindowAndExpiry(t *testing.T) {
	f := newDownloadFixture(t)
	e := f.e
	now := time.Now()
	e.now = func() time.Time { return now }
	for _, reason := range []string{"TLS handshake timeout", "HTTP 403", "HTTP 503"} {
		e.observeDownloadLog(strings.Split(f.warning(51000), "connect error:")[0] + reason)
	}
	if len(e.dlObs) != 0 {
		t.Fatal("TLS/HTTP warnings counted as dial failures")
	}
	e.observeDownloadLog(f.warning(51001))
	e.observeDownloadLog(f.warning(51002))
	now = now.Add(2*time.Minute + time.Second)
	e.observeDownloadLog(f.warning(51003))
	e.observeDownloadLog(f.warning(51003))
	e.observeDownloadLog(f.warning(51004))
	if e.isDLBanned("A") {
		t.Fatal("expired attempts or duplicate socket contributed to isolation")
	}
	now = now.Add(2*time.Minute - time.Second)
	e.observeDownloadLog(f.warning(51005))
	now = now.Add(30*time.Minute - time.Second)
	if !e.isDLBanned("A") || e.isDLBanned("B") {
		t.Fatal("isolation should still cover only A after 29m59s")
	}
	now = now.Add(time.Second)
	if e.isDLBanned("A") {
		t.Fatal("isolation did not expire at 30 minutes")
	}
}
