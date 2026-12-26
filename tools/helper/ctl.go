package main

// 和 mihomo 内核的控制接口（external controller）通信。
// Windows 上 Clash Party 用命名管道（-ext-ctl-pipe）暴露这个接口，不需要 secret；
// 也支持普通 HTTP 地址 + secret（测试用，或用户自己开了「外部控制」）。

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

type Ctl struct {
	base       string // 例如 http://127.0.0.1:9090 ；管道模式下是 http://mihomo
	secret     string
	rt         roundTripFunc
	openFn     func(context.Context) (io.ReadWriteCloser, error) // 管道模式：用于 /logs 这类长连接流
	streamRT   roundTripFunc                                     // HTTP /logs 专用：不能继承普通请求的总时限
	Desc       string                                            // 日志里显示用，不含 secret
	configPath func() string                                     // 当前核心生成的 Clash Party 配置路径（只读节点端点）
}

type ProxyInfo struct {
	ID       string   `json:"id"`
	Name     string   `json:"name"`
	Type     string   `json:"type"`
	Server   string   `json:"server"`
	Port     int      `json:"port"`
	All      []string `json:"all"`
	Now      string   `json:"now"`
	Alive    *bool    `json:"alive"`
	Hidden   bool     `json:"hidden"`
	TestURL  string   `json:"testUrl"`
	Provider string   `json:"-"` // 来自哪个订阅源（直接写在配置里的节点为空）
	History  []struct {
		Delay int `json:"delay"`
	} `json:"history"`
}

type ProxyPorts struct {
	MixedPort int `json:"mixedPort"`
	HTTPPort  int `json:"httpPort"`
}

func (p ProxyInfo) IsAlive() bool { return p.Alive == nil || *p.Alive }

func (p ProxyInfo) LastDelay() int {
	if len(p.History) == 0 {
		return 0
	}
	return p.History[len(p.History)-1].Delay
}

func newHTTPCtl(base, secret string) *Ctl {
	cl := &http.Client{Timeout: 10 * time.Second}
	return &Ctl{
		base:     strings.TrimRight(base, "/"),
		secret:   secret,
		rt:       cl.Do,
		streamRT: (&http.Client{}).Do,
		Desc:     "HTTP " + base,
	}
}

const (
	streamCtlTimeout      = 10 * time.Second
	maxStreamResponseSize = 32 << 20
)

func readBoundedControllerBody(r io.Reader, max int64) ([]byte, error) {
	if max < 0 || max == math.MaxInt64 {
		return nil, errors.New("控制器响应上限无效")
	}
	b, err := io.ReadAll(io.LimitReader(r, max+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > max {
		return nil, fmt.Errorf("控制器响应超过 %d 字节上限", max)
	}
	return b, nil
}

// newStreamCtl：每个请求单独打开一次连接（管道），发完请求读完响应就关。
func newStreamCtl(desc string, open func(context.Context) (io.ReadWriteCloser, error)) *Ctl {
	return newStreamCtlWithTimeout(desc, open, streamCtlTimeout)
}

func newStreamCtlWithTimeout(desc string, open func(context.Context) (io.ReadWriteCloser, error), timeout time.Duration) *Ctl {
	rt := func(req *http.Request) (*http.Response, error) {
		if timeout <= 0 {
			return nil, errors.New("控制接口超时必须为正数")
		}
		ctx, cancel := context.WithTimeout(req.Context(), timeout)
		defer cancel()
		req = req.WithContext(ctx)
		conn, err := open(ctx)
		if err != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return nil, ctxErr
			}
			return nil, err
		}
		if conn == nil {
			return nil, errors.New("控制接口打开了空连接")
		}
		var closeOnce sync.Once
		closeConn := func() { closeOnce.Do(func() { _ = conn.Close() }) }
		// Unix socket 可直接设读写 deadline；命名管道等非 net.Conn 在
		// context 到期时主动关闭，尽量打断阻塞 I/O。
		if d, ok := conn.(interface{ SetDeadline(time.Time) error }); ok {
			if deadline, ok := ctx.Deadline(); ok {
				_ = d.SetDeadline(deadline)
			}
		}
		stopClose := context.AfterFunc(ctx, closeConn)
		defer func() {
			stopClose()
			closeConn()
		}()
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		req.Close = true
		req.Header.Set("Connection", "close")
		if err := req.Write(conn); err != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return nil, ctxErr
			}
			return nil, err
		}
		resp, err := http.ReadResponse(bufio.NewReader(conn), req)
		if err != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return nil, ctxErr
			}
			return nil, err
		}
		body, err := readBoundedControllerBody(resp.Body, maxStreamResponseSize)
		resp.Body.Close()
		if err != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return nil, ctxErr
			}
			return nil, err
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		resp.Body = io.NopCloser(bytes.NewReader(body))
		return resp, nil
	}
	return &Ctl{base: "http://mihomo", rt: rt, openFn: open, Desc: desc}
}

type controllerError struct {
	status int
	text   string
}

func (e *controllerError) Error() string { return e.text }

func (c *Ctl) do(method, path string, in, out any) error {
	return c.doContext(context.Background(), method, path, in, out)
}

func (c *Ctl) doContext(ctx context.Context, method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, _ := json.Marshal(in)
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, body)
	if err != nil {
		return err
	}
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.secret != "" {
		req.Header.Set("Authorization", "Bearer "+c.secret)
	}
	resp, err := c.rt(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return &controllerError{resp.StatusCode, fmt.Sprintf("%s %s: HTTP %d %s", method, path, resp.StatusCode, strings.TrimSpace(string(b)))}
	}
	if out != nil {
		dec := json.NewDecoder(resp.Body)
		if err := dec.Decode(out); err != nil {
			return err
		}
		var trailing json.RawMessage
		if err := dec.Decode(&trailing); err != io.EOF {
			if err == nil {
				return errors.New("控制器响应包含多余 JSON 数据")
			}
			return fmt.Errorf("读取控制器响应尾部失败：%w", err)
		}
	}
	return nil
}

func (c *Ctl) Version() (string, error) {
	var v struct {
		Version string `json:"version"`
	}
	err := c.do("GET", "/version", nil, &v)
	return v.Version, err
}

// BaseProxies 仅读取配置内节点和分组；不能用作完整节点列表或选路依据。
func (c *Ctl) BaseProxies() (map[string]ProxyInfo, error) {
	var v struct {
		Proxies map[string]json.RawMessage `json:"proxies"`
	}
	if err := c.do("GET", "/proxies", nil, &v); err != nil {
		return nil, err
	}
	if v.Proxies == nil {
		return nil, errors.New("内核返回的节点列表为空")
	}
	proxies := make(map[string]ProxyInfo, len(v.Proxies))
	for name, raw := range v.Proxies {
		raw = bytes.TrimSpace(raw)
		if len(raw) == 0 || raw[0] != '{' {
			return nil, fmt.Errorf("内核返回的节点 %q 不是有效对象", name)
		}
		var info ProxyInfo
		if err := json.Unmarshal(raw, &info); err != nil {
			return nil, fmt.Errorf("解析内核节点 %q 失败：%w", name, err)
		}
		proxies[name] = info
	}
	return proxies, nil
}

// Proxies：合并配置内节点和订阅源节点；任何一端失败均不返回部分结果。
func (c *Ctl) Proxies() (map[string]ProxyInfo, error) {
	proxies, err := c.BaseProxies()
	if err != nil {
		return nil, err
	}
	return c.withProviders(proxies, false)
}

// AI selectors must not confuse two providers' identically named exits.
func (c *Ctl) withProviders(proxies map[string]ProxyInfo, strict bool) (map[string]ProxyInfo, error) {
	var pv struct {
		Providers map[string]struct {
			VehicleType string      `json:"vehicleType"`
			Proxies     []ProxyInfo `json:"proxies"`
		} `json:"providers"`
	}
	// 订阅源查询失败时，/proxies 可能只含配置内节点。不能把不完整列表当成完整快照选路。
	if err := c.do("GET", "/providers/proxies", nil, &pv); err != nil {
		return nil, fmt.Errorf("读取订阅源节点失败：%w", err)
	}
	if pv.Providers == nil {
		return nil, errors.New("内核响应缺少订阅源列表")
	}
	for pname, p := range pv.Providers {
		if strings.EqualFold(p.VehicleType, "Compatible") {
			continue // 分组自带的「兼容」provider，成员已经在 /proxies 里
		}
		for _, n := range p.Proxies {
			if _, exists := proxies[n.Name]; !exists {
				n.Provider = pname
				proxies[n.Name] = n
			} else if strict {
				proxies[n.Name] = ProxyInfo{} // ambiguous: not eligible for automatic switching
			}
		}
	}
	return proxies, nil
}

// Select 只用在 select 类型的分组上（RM-测速、测速第N名），不碰 Smart 分组。
func (c *Ctl) Select(group, name string) error {
	return c.do("PUT", "/proxies/"+url.PathEscape(group), map[string]string{"name": name}, nil)
}

// DownloadTotal：内核启动以来的总下载字节数（GET /connections）。
// 缺失、null 或负值不能等同于零，否则活动门控可能把未知流量当作空闲。
func (c *Ctl) DownloadTotal() (int64, error) {
	var v struct {
		DownloadTotal *int64 `json:"downloadTotal"`
	}
	if err := c.do("GET", "/connections", nil, &v); err != nil {
		return 0, err
	}
	if v.DownloadTotal == nil || *v.DownloadTotal < 0 {
		return 0, errors.New("控制器响应缺少或无效 downloadTotal")
	}
	return *v.DownloadTotal, nil
}

// UserActivity：当前所有连接里，不属于测速助手的那些（chains 里没有 RM-测速）
// 每条连接已下载的字节数（连接 id → 字节）。用来判断「用户是不是正在用网」，
// 不会把测速自己的流量算进去。
func (c *Ctl) UserActivity() (map[string]int64, error) {
	var v struct {
		Connections json.RawMessage `json:"connections"`
	}
	if err := c.do("GET", "/connections", nil, &v); err != nil {
		return nil, err
	}
	// 显式 null 是内核表示无连接的合法形式；缺字段或结构不对不是“空闲”。
	if len(v.Connections) == 0 {
		return nil, errors.New("控制器响应缺少 connections")
	}
	var conns []struct {
		ID       string   `json:"id"`
		Download *int64   `json:"download"`
		Chains   []string `json:"chains"`
		Metadata struct {
			InboundName string `json:"inboundName"`
		} `json:"metadata"`
	}
	if err := json.Unmarshal(v.Connections, &conns); err != nil {
		return nil, err
	}
	out := map[string]int64{}
	for _, cn := range conns {
		probe := cn.Metadata.InboundName == "rm-probe"
		for _, ch := range cn.Chains {
			if ch == GroupProbe {
				probe = true
			}
		}
		if !probe {
			if cn.ID == "" || cn.Download == nil || *cn.Download < 0 {
				return nil, errors.New("控制器连接记录无效")
			}
			if _, exists := out[cn.ID]; exists {
				return nil, errors.New("控制器连接 ID 重复")
			}
			out[cn.ID] = *cn.Download
		}
	}
	return out, nil
}

// activityDelta：两次快照之间，用户连接新下载的字节数（新出现的连接算全部）。
func activityDelta(a, b map[string]int64) int64 {
	var d int64
	for id, nb := range b {
		if nb < 0 {
			return math.MaxInt64
		}
		inc := int64(0)
		if na, ok := a[id]; ok {
			if na < 0 {
				return math.MaxInt64
			}
			if nb > na {
				inc = nb - na
			}
		} else {
			if nb == math.MaxInt64 {
				return math.MaxInt64
			}
			inc = nb + 1
		}
		if inc > math.MaxInt64-d {
			return math.MaxInt64
		}
		d += inc
	}
	return d
}

// ConnInfo：GET /connections 里一条连接（只取用得到的字段）。
type ConnInfo struct {
	ID          string   `json:"id"`
	Upload      int64    `json:"upload"`
	Download    int64    `json:"download"`
	StartRaw    string   `json:"start"`
	Chains      []string `json:"chains"`
	Rule        string   `json:"rule"`
	RulePayload string   `json:"rulePayload"`
	Metadata    struct {
		Network         string          `json:"network"`
		Host            string          `json:"host"`
		SniffHost       string          `json:"sniffHost"`
		Process         string          `json:"process"`
		InboundName     string          `json:"inboundName"`
		SourceIP        string          `json:"sourceIP"`
		SourcePort      json.RawMessage `json:"sourcePort"`
		DestinationIP   string          `json:"destinationIP"`
		DestinationPort json.RawMessage `json:"destinationPort"`
	} `json:"metadata"`
}

// Start：连接开始的时间（解析不了时为零）。
func (c ConnInfo) Start() time.Time {
	t, _ := time.Parse(time.RFC3339Nano, c.StartRaw)
	return t
}

// Connections：当前所有连接。缺失或损坏的快照不是“所有连接都已关闭”。
func (c *Ctl) Connections() ([]ConnInfo, error) {
	return c.connectionsContext(context.Background())
}

func (c *Ctl) connectionsContext(ctx context.Context) ([]ConnInfo, error) {
	var v struct {
		Connections json.RawMessage `json:"connections"`
	}
	if err := c.doContext(ctx, "GET", "/connections", nil, &v); err != nil {
		return nil, err
	}
	if len(v.Connections) == 0 {
		return nil, errors.New("控制器响应缺少 connections")
	}
	var rows []struct {
		ConnInfo
		Upload   *int64 `json:"upload"`
		Download *int64 `json:"download"`
	}
	if err := json.Unmarshal(v.Connections, &rows); err != nil {
		return nil, fmt.Errorf("控制器连接快照无效：%w", err)
	}
	var conns []ConnInfo
	seen := make(map[string]bool, len(rows))
	for _, row := range rows {
		if row.ID == "" || row.Upload == nil || row.Download == nil || *row.Download < 0 || *row.Upload < 0 || seen[row.ID] {
			return nil, errors.New("控制器连接记录无效或 ID 重复")
		}
		seen[row.ID] = true
		cn := row.ConnInfo
		cn.Upload, cn.Download = *row.Upload, *row.Download
		conns = append(conns, cn)
	}
	return conns, nil
}

// TunEnabled：Clash 是否开着 TUN（虚拟网卡）。
func (c *Ctl) TunEnabled() (bool, error) {
	var v struct {
		Tun struct {
			Enable bool `json:"enable"`
		} `json:"tun"`
	}
	err := c.do("GET", "/configs", nil, &v)
	return v.Tun.Enable, err
}

// LocalProxyPorts returns the active HTTP-compatible inbound ports for shell clients.
// Prefer mixed-port because it accepts both HTTP and SOCKS proxy handshakes.
func (c *Ctl) LocalProxyPorts() (ProxyPorts, error) {
	var v struct {
		MixedPort int `json:"mixed-port"`
		HTTPPort  int `json:"port"`
	}
	if err := c.do("GET", "/configs", nil, &v); err != nil {
		return ProxyPorts{}, err
	}
	if v.MixedPort < 0 || v.MixedPort > 65535 || v.HTTPPort < 0 || v.HTTPPort > 65535 {
		return ProxyPorts{}, errors.New("内核返回了无效的本地代理端口")
	}
	if v.MixedPort == 0 && v.HTTPPort == 0 {
		return ProxyPorts{}, errors.New("内核没有启用 mixed-port 或 HTTP port")
	}
	return ProxyPorts{MixedPort: v.MixedPort, HTTPPort: v.HTTPPort}, nil
}

// CloseConnection：关掉一条连接（DELETE /connections/<id>）。
func (c *Ctl) CloseConnection(id string) error {
	return c.closeConnectionContext(context.Background(), id)
}

func (c *Ctl) closeConnectionContext(ctx context.Context, id string) error {
	return c.doContext(ctx, "DELETE", "/connections/"+url.PathEscape(id), nil, nil)
}

// CheckProxy：让内核马上测一次这个代理（GET /proxies/<name>/delay），成功后它会被标成可用。
// 只用在助手自己的入口上（入口没开时失败只会让分组暂时改走原路线，正是想要的）。
func (c *Ctl) CheckProxy(name, testURL string) error {
	q := url.Values{"url": {testURL}, "timeout": {"5000"}}
	return c.do("GET", "/proxies/"+url.PathEscape(name)+"/delay?"+q.Encode(), nil, nil)
}

// RefreshRuleProvider：让内核马上重新读取某个规则集（PUT /providers/rules/<name>）。
func (c *Ctl) RefreshRuleProvider(name string) error {
	return c.do("PUT", "/providers/rules/"+url.PathEscape(name), nil, nil)
}

// LogEvent：控制接口 /logs 的一条日志。
type LogEvent struct {
	Type    string `json:"type"`
	Payload string `json:"payload"`
}

// StreamLogs 订阅控制接口 /logs（长连接），每条日志调用 fn。连接断开或 ctx 结束时返回。
// 管道模式用独立的连接，不能走一次性读完整响应的 rt。
func (c *Ctl) StreamLogs(ctx context.Context, level string, fn func(typ, payload string)) error {
	path := "/logs?level=" + url.QueryEscape(level)
	var (
		resp *http.Response
		err  error
	)
	if c.openFn != nil {
		conn, openErr := c.openFn(ctx)
		if openErr != nil {
			return openErr
		}
		var closeOnce sync.Once
		closeConn := func() { closeOnce.Do(func() { _ = conn.Close() }) }
		stopClose := context.AfterFunc(ctx, closeConn)
		defer func() {
			stopClose()
			closeConn()
		}()
		req, reqErr := http.NewRequestWithContext(ctx, "GET", c.base+path, nil)
		if reqErr != nil {
			return reqErr
		}
		req.Close = true
		if writeErr := req.Write(conn); writeErr != nil {
			return writeErr
		}
		resp, err = http.ReadResponse(bufio.NewReader(conn), req)
		if err != nil {
			return err
		}
	} else {
		req, reqErr := http.NewRequestWithContext(ctx, "GET", c.base+path, nil)
		if reqErr != nil {
			return reqErr
		}
		if c.secret != "" {
			req.Header.Set("Authorization", "Bearer "+c.secret)
		}
		rt := c.streamRT
		if rt == nil {
			rt = c.rt
		}
		resp, err = rt(req)
		if err != nil {
			return err
		}
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return &controllerError{resp.StatusCode, fmt.Sprintf("GET %s: HTTP %d %s", path, resp.StatusCode, strings.TrimSpace(string(b)))}
	}
	dec := json.NewDecoder(resp.Body)
	for {
		var ev LogEvent
		if err := dec.Decode(&ev); err != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return ctxErr
			}
			return err
		}
		fn(ev.Type, ev.Payload)
	}
}
