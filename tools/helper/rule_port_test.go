package main

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// Exercise the real binding lifecycle without publishing a Windows marker or
// requesting the production port. Only the shutdown test needs an accept loop.
func bindTestRules(t *testing.T, h *Heavy, ctx context.Context, release func()) *ruleListener {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	rules := h.bindRules(ctx, ln, release)
	t.Cleanup(func() { _ = rules.Close() })
	return rules
}

func mockBoundRules(t *testing.T, h *Heavy) *ruleListener {
	t.Helper()
	return bindTestRules(t, h, context.Background(), func() {})
}

func waitRuleSignal(t *testing.T, ch <-chan struct{}, event string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for %s", event)
	}
}

func checkRulesRequeued(t *testing.T, h *Heavy) {
	t.Helper()
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.rules != nil {
		t.Error("listener still registered after close")
	}
	for _, name := range []string{RuleSetDirect, RuleSetHeavy, RuleSetMedium} {
		if !h.pending[name] {
			t.Errorf("listener close did not queue %s", name)
		}
	}
}

func TestRuleRefreshRequiresDefaultListener(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("unbound helper contacted controller: %s %s", r.Method, r.URL.Path)
		w.WriteHeader(http.StatusForbidden)
	}))
	defer server.Close()
	logs := make(chan string, 1)
	h := NewHeavy(DefaultHeavyConfig(), t.TempDir(), newHTTPCtl(server.URL, ""), func(format string, args ...any) {
		msg := fmt.Sprintf(format, args...)
		if strings.Contains(msg, "监听失败") || strings.Contains(msg, "自定义端口") {
			logs <- msg
		}
	})
	h.markAllPending()
	checkBlocked := func() {
		t.Helper()
		if h.activeRules() != nil || h.notify() || h.notifyRules(RuleSetHeavy) {
			t.Fatal("refresh authorized without the override listener")
		}
		for _, name := range []string{RuleSetDirect, RuleSetHeavy, RuleSetMedium} {
			if !h.pending[name] {
				t.Fatalf("lost pending refresh for %s", name)
			}
		}
	}
	checkBlocked() // Configuration alone does not establish ownership.

	// Only use OS-assigned test ports, never the configured production listener.
	busy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Close()
	port := busy.Addr().(*net.TCPAddr).Port
	if port == overridePort {
		t.Skip("OS assigned the override port")
	}
	for _, tc := range []struct {
		port int
		want string
	}{{port, "监听失败"}, {0, "自定义端口"}} {
		h.cfg.Port = tc.port
		ctx, cancel := context.WithCancel(context.Background())
		t.Cleanup(cancel)
		done := h.startRules(ctx)
		// Binding and its diagnostic are synchronous. Only shutdown needs a timeout.
		select {
		case msg := <-logs:
			if !strings.Contains(msg, tc.want) || !strings.Contains(msg, strconv.Itoa(tc.port)) {
				t.Errorf("unexpected listener diagnostic: %s", msg)
			}
		default:
			t.Fatalf("missing listener diagnostic for port %d", tc.port)
		}
		checkBlocked()
		if tc.port == port {
			select {
			case <-done:
			default:
				t.Error("failed bind did not signal completion before cancellation")
			}
		}
		cancel()
		waitRuleSignal(t, done, "rule server shutdown")
		checkBlocked()
	}
}

func TestRuleListenerLostDuringProviderCheck(t *testing.T) {
	h := NewHeavy(DefaultHeavyConfig(), t.TempDir(), nil, t.Logf)
	h.pending[RuleSetHeavy] = true
	var releases, reads atomic.Int32
	rules := bindTestRules(t, h, context.Background(), func() { releases.Add(1) })
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/proxies" {
			t.Errorf("unexpected refresh after listener loss: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusForbidden)
			return
		}
		if reads.Add(1) == 2 { // The last controller check before PUT.
			if err := rules.Close(); err != nil {
				t.Error(err)
			}
		}
		_, _ = w.Write([]byte(`{"proxies":{"RM-覆写版本-25":{}}}`))
	}))
	defer server.Close()
	h.ctl = newHTTPCtl(server.URL, "")
	if h.notify() || h.activeRules() != nil || reads.Load() != 2 {
		t.Fatal("refresh must fail if the listener stops during preflight")
	}
	_ = rules.Close() // The HTTP server may close the underlying listener again.
	if releases.Load() != 1 || h.notify() || reads.Load() != 2 {
		t.Fatal("readiness must be revoked exactly once and stay revoked")
	}
	checkRulesRequeued(t, h)
}

func TestRuleShutdownAllowsInFlightProviderRead(t *testing.T) {
	h := NewHeavy(DefaultHeavyConfig(), t.TempDir(), nil, t.Logf)
	h.sites["video.example"] = &heavySite{Class: ClassHeavy}
	h.pending[RuleSetHeavy] = true
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	released := make(chan struct{})
	var releases atomic.Int32
	rules := bindTestRules(t, h, ctx, func() {
		if releases.Add(1) == 1 {
			close(released)
		}
	})
	url := "http://" + rules.Addr().String() + "/heavy.txt"
	stopped := h.serveRules(ctx, rules)

	var readOK atomic.Bool
	controller := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /proxies":
			fmt.Fprintf(w, `{"proxies":{"RM-覆写版本-%d":{}}}`, OverrideVersion)
		case "PUT /providers/rules/rm-heavy":
			// Stop mid-PUT. Readiness must disappear before the core responds,
			// but Serve must still accept a new connection for the core's GET.
			cancel()
			select {
			case <-released:
			case <-time.After(3 * time.Second):
				t.Error("readiness was held until the PUT finished")
				w.WriteHeader(http.StatusGatewayTimeout)
				return
			}
			client := &http.Client{Timeout: 3 * time.Second}
			resp, err := client.Get(url)
			if err != nil {
				t.Errorf("provider callback during shutdown: %v", err)
				w.WriteHeader(http.StatusBadGateway)
				return
			}
			defer resp.Body.Close()
			body, err := io.ReadAll(resp.Body)
			if err != nil || resp.StatusCode != http.StatusOK || string(body) != "video.example\n" {
				t.Errorf("provider callback: status=%d body=%q err=%v", resp.StatusCode, body, err)
				w.WriteHeader(http.StatusBadGateway)
				return
			}
			select {
			case <-stopped:
				t.Error("process was allowed to exit before the PUT completed")
			default:
			}
			readOK.Store(true)
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer controller.Close()
	h.ctl = newHTTPCtl(controller.URL, "")
	if h.notify() || !readOK.Load() {
		t.Fatal("the callback must succeed but its late PUT must not authorize Guard")
	}
	waitRuleSignal(t, stopped, "rule server shutdown")
	if releases.Load() != 1 {
		t.Fatalf("readiness released %d times", releases.Load())
	}
	checkRulesRequeued(t, h)
}

func TestGuardRechecksListenerAfterSuccessfulRefresh(t *testing.T) {
	var closed atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodDelete || r.URL.Path != "/connections/test" {
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
		closed.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	h, now := guardHeavy(t)
	h.ctl = newHTTPCtl(server.URL, "")
	c := gconn("test", "img.cf-site.test", 600, 0, *now, viaMedium...)
	c.Metadata.Process = "chrome.exe"
	h.toKill = []string{c.ID}
	h.act([]ConnInfo{c}, true)
	if closed.Load() != 0 || len(h.toKill) != 0 {
		t.Fatal("unbound helper must discard stale close requests")
	}
	mockBoundRules(t, h)
	h.toKill = []string{c.ID}
	h.act([]ConnInfo{c}, true)
	if closed.Load() != 1 {
		t.Fatal("bound helper did not close the eligible connection")
	}
}

func TestGuardStopsBatchWhenListenerClosesDuringDelete(t *testing.T) {
	h, now := guardHeavy(t)
	rules := mockBoundRules(t, h)
	var conns []ConnInfo
	for _, id := range []string{"one", "two"} {
		c := gconn(id, "img.cf-site.test", 600, 0, *now, viaMedium...)
		c.Metadata.Process = "chrome.exe"
		conns = append(conns, c)
		h.toKill = append(h.toKill, id)
	}
	if len(guardClosable(h.toKill, conns)) != 2 {
		t.Fatal("both connections must be eligible for this test")
	}

	started := make(chan struct{})
	var canceled bool
	var requests []string
	// Capture attempts before a real transport could discard an already-canceled
	// request. The second DELETE must never even reach the transport.
	h.ctl = &Ctl{base: "http://test", rt: func(req *http.Request) (*http.Response, error) {
		requests = append(requests, req.Method+" "+req.URL.Path)
		if len(requests) == 1 {
			close(started)
			select {
			case <-req.Context().Done():
				canceled = req.Context().Err() == context.Canceled
				return nil, req.Context().Err()
			case <-time.After(3 * time.Second):
				// Also release act if a locking regression blocks Close itself.
				return nil, context.DeadlineExceeded
			}
		}
		return &http.Response{StatusCode: http.StatusNoContent, Body: http.NoBody}, nil
	}}
	done := make(chan struct{})
	go func() {
		defer close(done)
		h.act(conns, true)
	}()
	waitRuleSignal(t, started, "first DELETE")
	if err := rules.Close(); err != nil {
		t.Fatal(err)
	}
	waitRuleSignal(t, done, "completion of Guard batch")
	if !canceled {
		t.Error("listener shutdown did not cancel the first DELETE")
	}
	if len(requests) != 1 || requests[0] != "DELETE /connections/one" || len(h.toKill) != 0 {
		t.Fatalf("stale batch: requests=%v queued=%v", requests, h.toKill)
	}
	checkRulesRequeued(t, h)
}
