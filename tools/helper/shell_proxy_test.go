package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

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
			got, err := newHTTPCtl(server.URL, "").LocalProxyPorts()
			if (err != nil) != tc.bad || (!tc.bad && got != tc.want) {
				t.Fatalf("LocalProxyPorts() = %+v, %v; want %+v, bad=%v", got, err, tc.want, tc.bad)
			}
		})
	}
}

func TestShellPortUsesActiveMixedPortAndReturnsServiceError(t *testing.T) {
	handler := overrideHandler(func() (ProxyPorts, error) { return ProxyPorts{MixedPort: 17890, HTTPPort: 17891}, nil })
	portRec := httptest.NewRecorder()
	handler.ServeHTTP(portRec, httptest.NewRequest(http.MethodGet, "/shell-port", nil))
	if portRec.Code != http.StatusOK || portRec.Body.String() != "17890" ||
		portRec.Header().Get("Content-Type") != "text/plain; charset=us-ascii" ||
		portRec.Header().Get("Cache-Control") != "no-store" ||
		portRec.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("active-port endpoint = %d %q", portRec.Code, portRec.Body.String())
	}

	httpOnly := overrideHandler(func() (ProxyPorts, error) { return ProxyPorts{HTTPPort: 17891}, nil })
	fallbackRec := httptest.NewRecorder()
	httpOnly.ServeHTTP(fallbackRec, httptest.NewRequest(http.MethodGet, "/shell-port", nil))
	if fallbackRec.Code != http.StatusOK || fallbackRec.Body.String() != "17891" {
		t.Fatalf("HTTP-only fallback = %d %q", fallbackRec.Code, fallbackRec.Body.String())
	}

	errHandler := overrideHandler(func() (ProxyPorts, error) { return ProxyPorts{}, io.EOF })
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
			invalid := overrideHandler(func() (ProxyPorts, error) { return ports, nil })
			rec := httptest.NewRecorder()
			invalid.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/shell-port", nil))
			if rec.Code != http.StatusServiceUnavailable {
				t.Fatalf("invalid port status = %d %q", rec.Code, rec.Body.String())
			}
		})
	}

	nilRec := httptest.NewRecorder()
	overrideHandler(nil).ServeHTTP(nilRec, httptest.NewRequest(http.MethodGet, "/shell-port", nil))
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

func TestOverrideServeUsesReplacedController(t *testing.T) {
	first, second := &Ctl{}, &Ctl{}
	current := first
	ports := func() (ProxyPorts, error) {
		if current == first {
			return ProxyPorts{MixedPort: 17001}, nil
		}
		return ProxyPorts{MixedPort: 17002}, nil
	}
	handler := overrideHandler(ports)
	for _, want := range []string{"17001", "17002"} {
		if want == "17002" {
			current = second
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/shell-port", nil))
		if rec.Code != http.StatusOK || rec.Body.String() != want {
			t.Fatalf("port after controller update = %d %q; want %s", rec.Code, rec.Body.String(), want)
		}
	}
}
