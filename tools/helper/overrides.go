package main

import (
	"context"
	_ "embed"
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

func overrideHandler() http.Handler {
	mux := http.NewServeMux()
	for path, script := range map[string]string{"/RouteMind.js": overrideJS, "/DNS-off.js": dnsOffJS} {
		mux.HandleFunc(path, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
			w.Header().Set("Cache-Control", "no-store")
			_, _ = w.Write([]byte(script))
		})
	}
	return mux
}

// serveOverrides 在本机提供覆写脚本；不参与选路或连接观测。
func serveOverrides(ctx context.Context, logf func(string, ...any)) <-chan struct{} {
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
	srv := &http.Server{Handler: overrideHandler(), ReadHeaderTimeout: 5 * time.Second}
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
