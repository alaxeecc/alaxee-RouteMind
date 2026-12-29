package main

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestShellPortConcurrentStartupAndShutdown(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var discoveries atomic.Int32
	var configs atomic.Int32
	read := proxyPortReader(func(*Ctl) (*Ctl, ProxyPorts, error) {
		discoveries.Add(1)
		return probeController(&Ctl{base: "http://test", rt: func(r *http.Request) (*http.Response, error) {
			body := `{"version":"fixture"}`
			if r.URL.Path == "/configs" {
				configs.Add(1)
				body = `{"port":17890}`
			}
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
		}})
	})
	stopped := make(chan error, 1)
	go func() { stopped <- serveShellPort(ctx, ln, read) }()
	const clients = 6
	results := make(chan bool, clients)
	client := &http.Client{Timeout: 3 * time.Second}
	for i := 0; i < clients; i++ {
		go func() {
			resp, err := client.Get("http://" + ln.Addr().String() + "/shell-port")
			if err != nil {
				results <- false
				return
			}
			defer resp.Body.Close()
			body, err := io.ReadAll(resp.Body)
			results <- err == nil && resp.StatusCode == 200 && string(body) == "17890"
		}()
	}
	for i := 0; i < clients; i++ {
		if !<-results {
			t.Error("shell startup failed")
		}
	}
	if discoveries.Load() != 1 || configs.Load() != clients {
		t.Errorf("expected shared discovery and one config read per client, got %d discoveries, %d reads", discoveries.Load(), configs.Load())
	}
	cancel()
	select {
	case <-stopped:
	case <-time.After(3 * time.Second):
		t.Fatal("shell server did not stop after cancellation")
	}
}

func TestLocalProxyPortsPrefersMixedAndFallsBackToHTTP(t *testing.T) {
	for _, tc := range []struct {
		name string
		body string
		want ProxyPorts
		bad  bool
	}{
		{"mixed and http", `{"mixed-port":7890,"port":7891}`, ProxyPorts{MixedPort: 7890, HTTPPort: 7891}, false},
		{"http only", `{"mixed-port":0,"port":7891}`, ProxyPorts{HTTPPort: 7891}, false},
		{"no proxy", `{"mixed-port":0,"port":0}`, ProxyPorts{}, true},
		{"out of range", `{"mixed-port":65536,"port":0}`, ProxyPorts{}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != "/configs" {
					t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
					http.NotFound(w, r)
					return
				}
				_, _ = io.WriteString(w, tc.body)
			}))
			defer server.Close()
			got, err := newHTTPCtl(server.URL, "").LocalProxyPorts(context.Background())
			if (err != nil) != tc.bad || (!tc.bad && got != tc.want) {
				t.Fatalf("LocalProxyPorts() = %+v, %v; want %+v, bad=%v", got, err, tc.want, tc.bad)
			}
		})
	}
}

func TestShellPortUsesActiveMixedPortAndReturnsServiceError(t *testing.T) {
	handler := shellHandler(func() (ProxyPorts, error) { return ProxyPorts{MixedPort: 17890, HTTPPort: 17891}, nil })
	portRec := httptest.NewRecorder()
	handler.ServeHTTP(portRec, httptest.NewRequest(http.MethodGet, "/shell-port", nil))
	if portRec.Code != http.StatusOK || portRec.Body.String() != "17890" ||
		portRec.Header().Get("Content-Type") != "text/plain; charset=us-ascii" ||
		portRec.Header().Get("Cache-Control") != "no-store" ||
		portRec.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("active-port endpoint = %d %q", portRec.Code, portRec.Body.String())
	}

	httpOnly := shellHandler(func() (ProxyPorts, error) { return ProxyPorts{HTTPPort: 17891}, nil })
	fallbackRec := httptest.NewRecorder()
	httpOnly.ServeHTTP(fallbackRec, httptest.NewRequest(http.MethodGet, "/shell-port", nil))
	if fallbackRec.Code != http.StatusOK || fallbackRec.Body.String() != "17891" {
		t.Fatalf("HTTP-only fallback = %d %q", fallbackRec.Code, fallbackRec.Body.String())
	}

	errHandler := shellHandler(func() (ProxyPorts, error) { return ProxyPorts{}, io.EOF })
	errRec := httptest.NewRecorder()
	errHandler.ServeHTTP(errRec, httptest.NewRequest(http.MethodGet, "/shell-port", nil))
	if errRec.Code != http.StatusServiceUnavailable || strings.Contains(errRec.Body.String(), io.EOF.Error()) {
		t.Fatalf("expected explicit unavailable response, got %d %q", errRec.Code, errRec.Body.String())
	}

	for name, ports := range map[string]ProxyPorts{
		"zero":      {},
		"negative":  {MixedPort: -1, HTTPPort: 17891},
		"too large": {MixedPort: 65536, HTTPPort: 17891},
	} {
		t.Run(name, func(t *testing.T) {
			invalid := shellHandler(func() (ProxyPorts, error) { return ports, nil })
			rec := httptest.NewRecorder()
			invalid.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/shell-port", nil))
			if rec.Code != http.StatusServiceUnavailable {
				t.Fatalf("invalid port status = %d %q", rec.Code, rec.Body.String())
			}
		})
	}

	nilRec := httptest.NewRecorder()
	shellHandler(nil).ServeHTTP(nilRec, httptest.NewRequest(http.MethodGet, "/shell-port", nil))
	if nilRec.Code != http.StatusServiceUnavailable {
		t.Fatalf("nil port source status = %d %q", nilRec.Code, nilRec.Body.String())
	}

	methodRec := httptest.NewRecorder()
	handler.ServeHTTP(methodRec, httptest.NewRequest(http.MethodPost, "/shell-port", nil))
	if methodRec.Code != http.StatusMethodNotAllowed || methodRec.Header().Get("Allow") != http.MethodGet {
		t.Fatalf("POST status = %d allow=%q, want 405 GET", methodRec.Code, methodRec.Header().Get("Allow"))
	}

	// The helper must never serve executable PowerShell text.
	scriptRec := httptest.NewRecorder()
	handler.ServeHTTP(scriptRec, httptest.NewRequest(http.MethodGet, "/shell-proxy.ps1", nil))
	if scriptRec.Code != http.StatusNotFound {
		t.Fatalf("removed script endpoint status = %d, want 404", scriptRec.Code)
	}
}

func testController(t *testing.T, configs http.HandlerFunc) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /version", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"version":"fixture"}`)
	})
	mux.HandleFunc("GET /configs", configs)
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	return server
}

func TestShellPortRediscoversReplacedController(t *testing.T) {
	first := testController(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"mixed-port":17001}`)
	})
	second := testController(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"port":17002}`)
	})
	discoveries := 0
	handler := shellHandler(proxyPortReader(func(stale *Ctl) (*Ctl, ProxyPorts, error) {
		discoveries++
		return discoverFrom(stale, func() []*Ctl {
			switch discoveries {
			case 1:
				return []*Ctl{newHTTPCtl(first.URL, "")}
			case 2:
				return []*Ctl{newHTTPCtl(second.URL, "")}
			}
			return nil
		})
	}))
	check := func(status int, port string, calls int) {
		t.Helper()
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/shell-port", nil))
		if rec.Code != status || (port != "" && rec.Body.String() != port) || discoveries != calls {
			t.Fatalf("got %d %q after %d discoveries, want %d %q after %d", rec.Code, rec.Body.String(), discoveries, status, port, calls)
		}
	}
	check(200, "17001", 1)
	check(200, "17001", 1)
	first.Close()
	check(200, "17002", 2)
	second.Close()
	check(503, "", 3)
	check(503, "", 3)
}

func TestShellPortSkipsVersionOnlyController(t *testing.T) {
	var offline atomic.Bool
	var reads atomic.Int32
	old := testController(t, func(w http.ResponseWriter, r *http.Request) {
		if offline.Load() {
			http.Error(w, "restarting", http.StatusServiceUnavailable)
			return
		}
		_, _ = io.WriteString(w, `{"mixed-port":17001}`)
	})
	next := testController(t, func(w http.ResponseWriter, r *http.Request) {
		reads.Add(1)
		_, _ = io.WriteString(w, `{"port":17002}`)
	})
	discover := func(stale *Ctl) (*Ctl, ProxyPorts, error) {
		return discoverFrom(stale, func() []*Ctl { return []*Ctl{newHTTPCtl(old.URL, "")} },
			func() []*Ctl { return []*Ctl{newHTTPCtl(next.URL, "")} })
	}
	read := proxyPortReader(discover)
	if ports, err := read(); err != nil || ports.MixedPort != 17001 || reads.Load() != 0 {
		t.Fatalf("unexpected initial discovery: %+v, %v", ports, err)
	}
	offline.Store(true)
	for i, get := range []func() (ProxyPorts, error){read, proxyPortReader(discover)} {
		if ports, err := get(); err != nil || ports.HTTPPort != 17002 || reads.Load() != int32(i+1) {
			t.Fatalf("request %d: got %+v, %v after %d replacement reads", i+1, ports, err, reads.Load())
		}
	}
}

func TestShellPortCanReplaceUnresponsiveControllerWithinProfileTimeout(t *testing.T) {
	var firstRequest atomic.Bool
	stale := testController(t, func(w http.ResponseWriter, r *http.Request) {
		if !firstRequest.Swap(true) {
			_, _ = io.WriteString(w, `{"mixed-port":17001}`)
			return
		}
		// The stale listener still accepts connections but no longer answers.
		select {
		case <-r.Context().Done():
		case <-time.After(2 * time.Second):
		}
	})
	healthy := testController(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"port":17002}`)
	})
	read := proxyPortReader(func(previous *Ctl) (*Ctl, ProxyPorts, error) {
		// The stalled address is still first in the newly enumerated list.
		return discoverFrom(previous, func() []*Ctl {
			return []*Ctl{newHTTPCtl(stale.URL, ""), newHTTPCtl(healthy.URL, "")}
		})
	})
	if ports, err := read(); err != nil || ports.MixedPort != 17001 {
		t.Fatalf("initial controller: %+v, %v", ports, err)
	}
	start := time.Now()
	ports, err := read()
	elapsed := time.Since(start)
	if err != nil || ports.HTTPPort != 17002 || elapsed >= 900*time.Millisecond {
		t.Fatalf("replacement took %s (profile timeout 900ms): %+v, %v", elapsed, ports, err)
	}
	t.Logf("recovered in %s", elapsed)
}

func TestShellPortCancelsStalledPipeRead(t *testing.T) {
	client, server := net.Pipe()
	defer server.Close()
	blocked := newStreamCtl("fixture", func(context.Context) (io.ReadWriteCloser, error) {
		return client, nil
	})
	// Accept the request but never send the response headers.
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = io.Copy(io.Discard, server)
	}()
	start := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	if _, err := blocked.LocalProxyPorts(ctx); err == nil {
		t.Fatal("accepted a stalled pipe")
	}
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("connection was not closed")
	}
	if elapsed := time.Since(start); elapsed >= 900*time.Millisecond {
		t.Fatalf("pipe read exceeded profile timeout: %s", elapsed)
	}
}

func TestShellPortRetriesOnlyCandidateAndHonorsExplicitController(t *testing.T) {
	var requests atomic.Int32
	core := testController(t, func(w http.ResponseWriter, r *http.Request) {
		switch requests.Add(1) {
		case 1:
			_, _ = io.WriteString(w, `{"mixed-port":17001}`)
		case 3:
			_, _ = io.WriteString(w, `{"port":17002}`)
		default:
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
		}
	})
	read := proxyPortReader(func(stale *Ctl) (*Ctl, ProxyPorts, error) {
		return discoverFrom(stale, func() []*Ctl { return []*Ctl{newHTTPCtl(core.URL, "")} })
	})
	if p, err := read(); err != nil || p.MixedPort != 17001 {
		t.Fatalf("initial discovery: %+v, %v", p, err)
	}
	if p, err := read(); err != nil || p.HTTPPort != 17002 {
		t.Fatalf("same address after restart: %+v, %v", p, err)
	}
	original := flagController
	t.Cleanup(func() { flagController = original })
	flagController = core.URL
	if c, _, err := Discover(nil); err == nil || c != nil || requests.Load() != 4 {
		t.Fatal("explicit controller without a working /configs was accepted")
	}
}

func TestShellPortReadsCurrentPortEveryTime(t *testing.T) {
	var calls atomic.Int32
	core := testController(t, func(w http.ResponseWriter, r *http.Request) {
		body := `{"mixed-port":17890}`
		if calls.Add(1) == 2 {
			body = `{"mixed-port":17892}`
		}
		_, _ = io.WriteString(w, body)
	})
	read := proxyPortReader(func(*Ctl) (*Ctl, ProxyPorts, error) {
		return probeController(newHTTPCtl(core.URL, ""))
	})
	for _, want := range []int{17890, 17892} {
		ports, err := read()
		if err != nil || ports.MixedPort != want {
			t.Fatalf("got %+v, %v; want %d", ports, err, want)
		}
	}
}
