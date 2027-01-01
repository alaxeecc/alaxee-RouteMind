package main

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
	"strings"
	"sync"
	"time"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

type Ctl struct {
	base   string
	secret string
	rt     roundTripFunc
	openFn func(context.Context) (io.ReadWriteCloser, error)
	Desc   string
	// configPath is populated for discovered local cores whose generated
	// config can be read without exposing it through the control API.
	configPath string
}

type ProxyPorts struct {
	MixedPort int `json:"mixedPort"`
	HTTPPort  int `json:"httpPort"`
}

func newHTTPCtl(base, secret string) *Ctl {
	cl := &http.Client{Timeout: 10 * time.Second}
	return &Ctl{base: strings.TrimRight(base, "/"), secret: secret, rt: cl.Do, Desc: "HTTP " + base}
}

const maxControllerBody = 32 << 20

func newStreamCtl(desc string, open func(context.Context) (io.ReadWriteCloser, error)) *Ctl {
	rt := func(req *http.Request) (*http.Response, error) {
		ctx, cancel := context.WithTimeout(req.Context(), 10*time.Second)
		defer cancel()
		conn, err := open(ctx)
		if err != nil {
			return nil, err
		}
		if conn == nil {
			return nil, errors.New("控制接口打开了空连接")
		}
		var once sync.Once
		closeConn := func() { once.Do(func() { _ = conn.Close() }) }
		stop := context.AfterFunc(ctx, closeConn)
		defer func() { stop(); closeConn() }()
		req = req.WithContext(ctx)
		req.Close = true
		req.Header.Set("Connection", "close")
		if err := req.Write(conn); err != nil {
			return nil, err
		}
		resp, err := http.ReadResponse(bufio.NewReader(conn), req)
		if err != nil {
			return nil, err
		}
		body, err := io.ReadAll(io.LimitReader(resp.Body, maxControllerBody+1))
		resp.Body.Close()
		if err != nil {
			return nil, err
		}
		if len(body) > maxControllerBody {
			return nil, errors.New("控制器响应过大")
		}
		resp.Body = io.NopCloser(bytes.NewReader(body))
		return resp, nil
	}
	return &Ctl{base: "http://mihomo", rt: rt, openFn: open, Desc: desc}
}

func (c *Ctl) do(ctx context.Context, method, path string, out any) error {
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, nil)
	if err != nil {
		return err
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
		return fmt.Errorf("%s %s: HTTP %d", method, path, resp.StatusCode)
	}
	if out == nil {
		return nil
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

func (c *Ctl) Version() (string, error) {
	var v struct {
		Version string `json:"version"`
	}
	err := c.do(context.Background(), http.MethodGet, "/version", &v)
	return v.Version, err
}

func (c *Ctl) LocalProxyPorts(ctx context.Context) (ProxyPorts, error) {
	var v struct {
		MixedPort int `json:"mixed-port"`
		HTTPPort  int `json:"port"`
	}
	if err := c.do(ctx, http.MethodGet, "/configs", &v); err != nil {
		return ProxyPorts{}, err
	}
	if v.MixedPort < 0 || v.MixedPort > math.MaxUint16 || v.HTTPPort < 0 || v.HTTPPort > math.MaxUint16 {
		return ProxyPorts{}, errors.New("内核返回了无效的本地代理端口")
	}
	if v.MixedPort == 0 && v.HTTPPort == 0 {
		return ProxyPorts{}, errors.New("内核没有启用 mixed-port 或 HTTP port")
	}
	return ProxyPorts{MixedPort: v.MixedPort, HTTPPort: v.HTTPPort}, nil
}
