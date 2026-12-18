package main

// 通过测速入口（mihomo 的 listener，固定走 RM-测速 分组）真实下载一段数据，量出吞吐量。

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type ProbeResult struct {
	Mbps  float64
	Bytes int64
	TTFB  time.Duration
	Err   error
}

type ProbeSpec struct {
	ProxyURL string        // http://127.0.0.1:47890
	TestURL  string        // 大文件地址
	Streams  int           // 并发连接数（模拟 IDM 的多线程）
	MaxBytes int64         // 本次最多下载多少字节
	MaxDur   time.Duration // 本次最长下载多久
	Timeout  time.Duration // 建立连接 + 首字节的超时
}

// warmupBytes：吞吐量从收到这么多字节之后才开始算，跳过 TCP 慢启动阶段。
const warmupBytes = 384 << 10

func Probe(ctx context.Context, s ProbeSpec) ProbeResult {
	if ctx == nil {
		return ProbeResult{Err: errors.New("测速上下文无效")}
	}
	if s.Streams <= 0 || s.MaxBytes <= 0 || s.MaxDur <= 0 || s.Timeout <= 0 {
		return ProbeResult{Err: errors.New("测速参数必须为正数")}
	}
	pu, err := url.Parse(s.ProxyURL)
	if err != nil {
		return ProbeResult{Err: err}
	}
	if !strings.EqualFold(pu.Scheme, "http") || pu.Host == "" {
		return ProbeResult{Err: errors.New("测速入口必须是有效的 HTTP 代理地址")}
	}
	target, err := url.Parse(s.TestURL)
	if err != nil {
		return ProbeResult{Err: err}
	}
	if !(strings.EqualFold(target.Scheme, "http") || strings.EqualFold(target.Scheme, "https")) || target.Host == "" {
		return ProbeResult{Err: errors.New("测速地址必须是有效的 HTTP 或 HTTPS 地址")}
	}
	tr := &http.Transport{
		Proxy:                 http.ProxyURL(pu),
		DialContext:           (&net.Dialer{Timeout: s.Timeout}).DialContext,
		TLSHandshakeTimeout:   s.Timeout,
		ResponseHeaderTimeout: s.Timeout,
		MaxConnsPerHost:       s.Streams,
		DisableCompression:    true,
		ForceAttemptHTTP2:     false,
	}
	defer tr.CloseIdleConnections()
	client := &http.Client{Transport: tr}

	parent := ctx
	ctx, cancel := context.WithTimeout(parent, s.Timeout+s.MaxDur)
	defer cancel()

	var completed atomic.Bool
	var total atomic.Int64
	var firstByte atomic.Int64 // unix nano
	var warmAt atomic.Int64    // unix nano
	var warmBytes atomic.Int64
	start := time.Now()
	deadline := atomic.Int64{}
	errs := make(chan error, s.Streams)
	var wg sync.WaitGroup

	for i := 0; i < s.Streams; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			req, err := http.NewRequestWithContext(ctx, "GET", s.TestURL, nil)
			if err != nil {
				errs <- err
				return
			}
			req.Header.Set("User-Agent", "Mozilla/5.0 RouteMind-Probe")
			req.Header.Set("Cache-Control", "no-cache")
			resp, err := client.Do(req)
			if err != nil {
				errs <- err
				return
			}
			defer resp.Body.Close()
			if resp.StatusCode/100 != 2 {
				errs <- fmt.Errorf("HTTP %d", resp.StatusCode)
				return
			}
			buf := make([]byte, 64<<10)
			for {
				n, err := resp.Body.Read(buf)
				if n > 0 {
					now := time.Now().UnixNano()
					firstByte.CompareAndSwap(0, now)
					deadline.CompareAndSwap(0, now+int64(s.MaxDur))
					t := total.Add(int64(n))
					if t >= warmupBytes && warmAt.CompareAndSwap(0, now) {
						warmBytes.Store(t)
					}
					if t >= s.MaxBytes || now >= deadline.Load() {
						completed.Store(true)
						cancel()
						return
					}
				}
				if err != nil {
					if !errors.Is(err, io.EOF) && ctx.Err() == nil {
						errs <- err
					}
					return
				}
			}
		}()
	}
	wg.Wait()
	end := time.Now()
	close(errs)

	res := ProbeResult{Bytes: total.Load()}
	if fb := firstByte.Load(); fb > 0 {
		res.TTFB = time.Unix(0, fb).Sub(start)
	}
	// A partial burst ending in unexpected EOF is not a throughput sample.
	// Only ignore cancellations we issued after meeting the measurement budget.
	if err := parent.Err(); err != nil {
		res.Err = err
		return res
	}
	for err := range errs {
		if completed.Load() && errors.Is(err, context.Canceled) {
			continue
		}
		res.Err = err
		return res
	}
	if ctx.Err() != nil && !completed.Load() {
		res.Err = ctx.Err()
		return res
	}
	if res.Bytes < 64<<10 {
		res.Err = errors.New("几乎没下载到数据")
		return res
	}
	// 吞吐量：优先用跳过慢启动之后的那一段；那一段太短（< 0.3 秒）就用整体
	from, fromBytes := time.Unix(0, firstByte.Load()), int64(0)
	if w := warmAt.Load(); w > 0 && end.Sub(time.Unix(0, w)) >= 300*time.Millisecond {
		from, fromBytes = time.Unix(0, w), warmBytes.Load()
	}
	dur := end.Sub(from).Seconds()
	if dur <= 0 {
		dur = 0.001
	}
	res.Mbps = float64(res.Bytes-fromBytes) * 8 / dur / 1e6
	return res
}
