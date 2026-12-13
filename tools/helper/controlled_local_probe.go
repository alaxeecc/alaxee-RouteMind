package main

// 仅供本机测试的受控下载原型。它不使用 Mihomo，不进入后台运行，不可访问外网，
// 无法确认真实节点、前台负载或缓存，所以产生的结果不能用于选路。
import (
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

var errLocalProbe = errors.New("本机测试文件不可用或不符合约束")

// localProbeSpec 中的 URL 和内容只能是测试环境自行生成的合成数据，不使用用户网站或文件。
// 固定 1 条连接、固定最大时间、禁用代理/重定向，不读取用户应用数据。
type localProbeSpec struct {
	URL     string
	Fixture controlledFixture
	Timeout time.Duration
}

// localProbe 只请求明确的数字 IPv4/IPv6 回环地址；每次返回的 Trial 始终标记路线、空闲、缓存未知。
// 因此即使本机下载成功，compareControlled 仍然必须拒绝这些样本。
func localProbe(ctx context.Context, spec localProbeSpec) (controlledTrial, error) {
	result := controlledTrial{Target: spec.Fixture.Target, Censored: true, Cached: true}
	if ctx == nil || ctx.Err() != nil || spec.Fixture.Target == "" || spec.Fixture.Digest == ([32]byte{}) ||
		spec.Fixture.Bytes < comparisonMinBytes || spec.Fixture.Bytes > comparisonMaxBytes ||
		spec.Timeout <= 0 || spec.Timeout > comparisonMaxRun {
		return result, errLocalProbe
	}
	u, err := url.Parse(spec.URL)
	if err != nil || u.Scheme != "http" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.Host == "" {
		return result, errLocalProbe
	}
	ip := net.ParseIP(u.Hostname())
	port, err := strconv.Atoi(u.Port())
	if ip == nil || !ip.IsLoopback() || err != nil || port < 1 || port > 65535 {
		return result, errLocalProbe
	}
	// 绑定数字回环地址，避免 DNS 重绑定，也不使用环境代理。
	addr := net.JoinHostPort(ip.String(), strconv.Itoa(port))
	transport := &http.Transport{
		Proxy: nil, DisableKeepAlives: true, DisableCompression: true,
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "tcp", addr)
		},
	}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	ctx, cancel := context.WithTimeout(ctx, spec.Timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return result, errLocalProbe
	}
	req.Header.Set("Accept-Encoding", "identity")
	req.Header.Set("Cache-Control", "no-cache, no-store")
	result.Start = time.Now()
	resp, err := client.Do(req)
	if err != nil {
		result.End = time.Now()
		return result, errLocalProbe
	}
	defer resp.Body.Close()
	result.HTTPStatus = resp.StatusCode
	if resp.StatusCode != http.StatusOK || (resp.ContentLength >= 0 && resp.ContentLength != spec.Fixture.Bytes) ||
		(resp.Header.Get("Content-Encoding") != "" && !strings.EqualFold(resp.Header.Get("Content-Encoding"), "identity")) {
		result.End = time.Now()
		return result, errLocalProbe
	}
	hash := sha256.New()
	result.Bytes, err = io.Copy(hash, io.LimitReader(resp.Body, spec.Fixture.Bytes+1))
	result.End = time.Now()
	if err != nil || ctx.Err() != nil || result.Bytes != spec.Fixture.Bytes || result.End.Sub(result.Start) > spec.Timeout {
		return result, errLocalProbe
	}
	copy(result.Digest[:], hash.Sum(nil))
	if result.Digest != spec.Fixture.Digest {
		return result, errLocalProbe
	}
	result.Censored = false
	return result, nil
}
