package main

// 和 mihomo 内核的控制接口（external controller）通信。
// Windows 上 Clash Party 用命名管道（-ext-ctl-pipe）暴露这个接口，不需要 secret；
// 也支持普通 HTTP 地址 + secret（测试用，或用户自己开了「外部控制」）。

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

type Ctl struct {
	base   string // 例如 http://127.0.0.1:9090 ；管道模式下是 http://mihomo
	secret string
	rt     roundTripFunc
	Desc   string // 日志里显示用，不含 secret
}

type ProxyInfo struct {
	Name     string   `json:"name"`
	Type     string   `json:"type"`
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
		base:   strings.TrimRight(base, "/"),
		secret: secret,
		rt:     cl.Do,
		Desc:   "HTTP " + base,
	}
}

// newStreamCtl：每个请求单独打开一次连接（管道），发完请求读完响应就关。
func newStreamCtl(desc string, open func() (io.ReadWriteCloser, error)) *Ctl {
	rt := func(req *http.Request) (*http.Response, error) {
		conn, err := open()
		if err != nil {
			return nil, err
		}
		defer conn.Close()
		req.Close = true
		req.Header.Set("Connection", "close")
		if err := req.Write(conn); err != nil {
			return nil, err
		}
		resp, err := http.ReadResponse(bufio.NewReader(conn), req)
		if err != nil {
			return nil, err
		}
		body, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
		resp.Body.Close()
		if err != nil {
			return nil, err
		}
		resp.Body = io.NopCloser(bytes.NewReader(body))
		return resp, nil
	}
	return &Ctl{base: "http://mihomo", rt: rt, Desc: desc}
}

func (c *Ctl) do(method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, _ := json.Marshal(in)
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, c.base+path, body)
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
		return fmt.Errorf("%s %s: HTTP %d %s", method, path, resp.StatusCode, strings.TrimSpace(string(b)))
	}
	if out != nil {
		return json.NewDecoder(resp.Body).Decode(out)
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

// Proxies：GET /proxies 只含配置里直接写的节点和分组；订阅源（proxy-providers）里的节点
// 要从 GET /providers/proxies 取，这里合并成一张表。
func (c *Ctl) Proxies() (map[string]ProxyInfo, error) {
	var v struct {
		Proxies map[string]ProxyInfo `json:"proxies"`
	}
	if err := c.do("GET", "/proxies", nil, &v); err != nil {
		return nil, err
	}
	if v.Proxies == nil {
		return nil, errors.New("内核返回的节点列表为空")
	}
	var pv struct {
		Providers map[string]struct {
			VehicleType string      `json:"vehicleType"`
			Proxies     []ProxyInfo `json:"proxies"`
		} `json:"providers"`
	}
	if err := c.do("GET", "/providers/proxies", nil, &pv); err == nil {
		for pname, p := range pv.Providers {
			if strings.EqualFold(p.VehicleType, "Compatible") {
				continue // 分组自带的「兼容」provider，成员已经在 /proxies 里
			}
			for _, n := range p.Proxies {
				if _, exists := v.Proxies[n.Name]; !exists {
					n.Provider = pname
					v.Proxies[n.Name] = n
				}
			}
		}
	}
	return v.Proxies, nil
}

// Select 只用在 select 类型的分组上（RM-测速、测速第N名），不碰 Smart 分组。
func (c *Ctl) Select(group, name string) error {
	return c.do("PUT", "/proxies/"+url.PathEscape(group), map[string]string{"name": name}, nil)
}

// DownloadTotal：内核启动以来的总下载字节数（GET /connections）。
func (c *Ctl) DownloadTotal() (int64, error) {
	var v struct {
		DownloadTotal int64 `json:"downloadTotal"`
	}
	err := c.do("GET", "/connections", nil, &v)
	return v.DownloadTotal, err
}

// UserActivity：当前所有连接里，不属于测速助手的那些（chains 里没有 RM-测速）
// 每条连接已下载的字节数（连接 id → 字节）。用来判断「用户是不是正在用网」，
// 不会把测速自己的流量算进去。
func (c *Ctl) UserActivity() (map[string]int64, error) {
	var v struct {
		Connections []struct {
			ID       string   `json:"id"`
			Download int64    `json:"download"`
			Chains   []string `json:"chains"`
			Metadata struct {
				InboundName string `json:"inboundName"`
			} `json:"metadata"`
		} `json:"connections"`
	}
	if err := c.do("GET", "/connections", nil, &v); err != nil {
		return nil, err
	}
	out := map[string]int64{}
	for _, cn := range v.Connections {
		probe := cn.Metadata.InboundName == "rm-probe"
		for _, ch := range cn.Chains {
			if ch == GroupProbe {
				probe = true
			}
		}
		if !probe {
			out[cn.ID] = cn.Download
		}
	}
	return out, nil
}

// activityDelta：两次快照之间，用户连接新下载的字节数（新出现的连接算全部）。
func activityDelta(a, b map[string]int64) int64 {
	var d int64
	for id, nb := range b {
		if na, ok := a[id]; ok {
			if nb > na {
				d += nb - na
			}
		} else {
			d += nb + 1 // 新连接：哪怕还没下载数据，也说明用户刚打开了什么
		}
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
		Network     string `json:"network"`
		Host        string `json:"host"`
		SniffHost   string `json:"sniffHost"`
		Process     string `json:"process"`
		InboundName string `json:"inboundName"`
	} `json:"metadata"`
}

// Start：连接开始的时间（解析不了时为零）。
func (c ConnInfo) Start() time.Time {
	t, _ := time.Parse(time.RFC3339Nano, c.StartRaw)
	return t
}

// Connections：当前所有连接。
func (c *Ctl) Connections() ([]ConnInfo, error) {
	var v struct {
		Connections []ConnInfo `json:"connections"`
	}
	err := c.do("GET", "/connections", nil, &v)
	return v.Connections, err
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

// CloseConnection：关掉一条连接（DELETE /connections/<id>）。
func (c *Ctl) CloseConnection(id string) error {
	return c.do("DELETE", "/connections/"+url.PathEscape(id), nil, nil)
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
