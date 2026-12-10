package main

// 实验性 Mihomo 快照解码，仅处理 rm-probe；不调用控制器，不更改组，也不作为真实路线证明。
import (
	"encoding/json"
	"errors"
	"net"
	"strconv"
	"time"
)

var errRouteSnapshot = errors.New("路线快照不完整或格式不支持")

func decodeRouteSnapshot(data []byte, selector, inbound string, at time.Time) (routeSnapshot, error) {
	var out routeSnapshot
	if len(data) == 0 || len(data) > 8<<20 || selector == "" || inbound == "" || at.IsZero() {
		return out, errRouteSnapshot
	}
	var envelope struct {
		Connections json.RawMessage `json:"connections"`
	}
	if err := json.Unmarshal(data, &envelope); err != nil || len(envelope.Connections) == 0 {
		return out, errRouteSnapshot
	}
	var connections []struct {
		ID       string   `json:"id"`
		Start    string   `json:"start"`
		Chains   []string `json:"chains"`
		Metadata struct {
			Network    string `json:"network"`
			Host       string `json:"host"`
			Inbound    string `json:"inboundName"`
			SourceIP   string `json:"sourceIP"`
			SourcePort string `json:"sourcePort"` // 测试的 mihomo 1.19.34 返回字符串
		} `json:"metadata"`
	}
	if err := json.Unmarshal(envelope.Connections, &connections); err != nil || len(connections) > 4096 {
		return out, errRouteSnapshot
	}
	out.At, out.Selector = at, selector
	for _, c := range connections {
		if c.Metadata.Inbound != inbound {
			continue
		}
		port, err := strconv.Atoi(c.Metadata.SourcePort)
		start, timeErr := time.Parse(time.RFC3339Nano, c.Start)
		ip := net.ParseIP(c.Metadata.SourceIP)
		if err != nil || port < 1 || port > 65535 || timeErr != nil || c.ID == "" || c.Metadata.Network == "" || c.Metadata.Host == "" || ip == nil || len(c.Chains) == 0 {
			return routeSnapshot{}, errRouteSnapshot
		}
		out.Connections = append(out.Connections, routeObservation{ID: c.ID, Host: c.Metadata.Host, Inbound: c.Metadata.Inbound, Network: c.Metadata.Network,
			SourceIP: c.Metadata.SourceIP, SourcePort: port, Start: start, Chains: append([]string(nil), c.Chains...)})
	}
	return out, nil
}
