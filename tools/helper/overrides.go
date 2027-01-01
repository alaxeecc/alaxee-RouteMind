package main

import (
	"context"
	"net"
	"net/http"
	"os"
	"strconv"
	"sync"
	"time"
)

const shellPort = 47891

func shellHandler(shellProxy func() (ProxyPorts, error)) *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("/shell-port", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", http.MethodGet)
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if shellProxy == nil {
			http.Error(w, "RouteMind helper is not ready", http.StatusServiceUnavailable)
			return
		}
		ports, err := shellProxy()
		if err != nil {
			// Do not expose controller error responses on the unauthenticated endpoint.
			http.Error(w, "RouteMind could not read Mihomo proxy ports", http.StatusServiceUnavailable)
			return
		}
		port := ports.MixedPort
		if port == 0 {
			port = ports.HTTPPort
		}
		if port < 1 || port > 65535 {
			http.Error(w, "invalid local proxy port", http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "text/plain; charset=us-ascii")
		_, _ = w.Write([]byte(strconv.Itoa(port)))
	})
	return mux
}

// Cache the controller, never its proxy port. A core restart may change the pipe
// or HTTP address. Share discovery across concurrent shell startups and bound
// each request to one discovery, including the retry after a stale connection.
func proxyPortReader(discover func(*Ctl) (*Ctl, ProxyPorts, error)) func() (ProxyPorts, error) {
	var mu sync.Mutex
	var current *Ctl
	var lastErr error
	var retryAfter time.Time
	return func() (ProxyPorts, error) {
		mu.Lock()
		ctl := current
		mu.Unlock()
		if ctl != nil {
			// Reserve time in the 900 ms profile window for rediscovery. A
			// freshly discovered controller still gets the normal read timeout.
			ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
			ports, err := ctl.LocalProxyPorts(ctx)
			cancel()
			if err == nil {
				return ports, nil
			}
		}
		mu.Lock()
		if current != nil && current != ctl {
			// Another request finished discovery while this read was in flight.
			replacement := current
			mu.Unlock()
			return replacement.LocalProxyPorts(context.Background())
		}
		defer mu.Unlock()
		if lastErr != nil && time.Now().Before(retryAfter) {
			return ProxyPorts{}, lastErr
		}
		var ports ProxyPorts
		current, ports, lastErr = discover(ctl)
		if lastErr != nil {
			current = nil
			retryAfter = time.Now().Add(time.Second)
		}
		return ports, lastErr
	}
}

func listenShellPort() (net.Listener, error) {
	return net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(shellPort))
}

// serveShellPort 在本机提供 PowerShell 所需的数字端口；不参与选路或连接观测。
func serveShellPort(ctx context.Context, ln net.Listener, readPorts func() (ProxyPorts, error)) error {
	return serveShellPortWithStrategy(ctx, ln, readPorts, nil)
}

func serveShellPortWithStrategy(ctx context.Context, ln net.Listener, readPorts func() (ProxyPorts, error), discover func(*Ctl) (*Ctl, ProxyPorts, error)) error {
	return serveShellPortWithStrategyState(ctx, ln, readPorts, discover, "")
}

func serveShellPortWithStrategyState(ctx context.Context, ln net.Listener, readPorts func() (ProxyPorts, error), discover func(*Ctl) (*Ctl, ProxyPorts, error), statePath string) error {
	handler := shellHandler(readPorts)
	if discover != nil {
		token, err := ensureStrategyAuthToken(strategyAuthTokenPath(statePath))
		if err != nil {
			return err
		}
		if token != "" {
			defer func() { _ = os.Remove(strategyAuthTokenPath(statePath)) }()
		}
		strategyMu := &sync.Mutex{}
		strategy := strategyHandlerWithMutex(discover, statePath, strategyMu, token)
		handler.Handle("/strategy/", strategy)
		go monitorStrategy(ctx, discover, statePath, strategyMu)
	}
	srv := &http.Server{Handler: handler, ReadHeaderTimeout: 5 * time.Second}
	defer srv.Close()
	stop := context.AfterFunc(ctx, func() { _ = ln.Close() })
	defer stop()
	return srv.Serve(ln)
}
