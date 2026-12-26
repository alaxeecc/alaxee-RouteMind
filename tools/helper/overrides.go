package main

import (
	"context"
	_ "embed"
	"errors"
	"net"
	"net/http"
	"strconv"
	"time"
)

//go:embed override.js
var overrideJS string

//go:embed DNS-off.js
var dnsOffJS string

const overridePort = 47891

func overrideHandler(shellProxy func() (ProxyPorts, error)) http.Handler {
	mux := http.NewServeMux()
	for path, script := range map[string]string{"/RouteMind.js": overrideJS, "/DNS-off.js": dnsOffJS} {
		mux.HandleFunc(path, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
			w.Header().Set("Cache-Control", "no-store")
			_, _ = w.Write([]byte(script))
		})
	}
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

// serveOverrides 在本机提供覆写脚本；不参与选路或连接观测。
func serveOverrides(ctx context.Context, currentController func() *Ctl, logf func(string, ...any)) <-chan struct{} {
	stopped := make(chan struct{})
	ln, err := net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(overridePort))
	if err != nil {
		if logf != nil {
			logf("覆写服务端口 %d 监听失败：%v", overridePort, err)
		}
		close(stopped)
		return stopped
	}
	release, err := signalOverrideReady()
	if err != nil && logf != nil {
		logf("无法发布覆写就绪标志，面板将禁用地址复制：%v", err)
	}
	srv := &http.Server{Handler: overrideHandler(func() (ProxyPorts, error) {
		ctl := currentController()
		if ctl == nil {
			return ProxyPorts{}, errors.New("no active Mihomo controller")
		}
		return ctl.LocalProxyPorts()
	}), ReadHeaderTimeout: 5 * time.Second}
	go func() {
		defer close(stopped)
		defer srv.Close()
		stop := context.AfterFunc(ctx, func() {
			_ = ln.Close()
			if release != nil {
				release()
			}
		})
		defer stop()
		if err := srv.Serve(ln); err != nil && ctx.Err() == nil && logf != nil {
			logf("覆写服务停止：%v", err)
		}
	}()
	return stopped
}
