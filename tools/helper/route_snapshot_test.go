package main

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// 结构参考本机 mihomo 测试，但全部为合成标识，不包含真实用户数据。
func TestDecodeRouteSnapshotAndCorroboration(t *testing.T) {
	w, _, _ := routeFixture()
	body := fmt.Sprintf(`{"connections":[{"id":"synthetic","start":%q,"chains":["test-node","RM-测速"],"metadata":{"network":"tcp","host":"fixture.example","sourceIP":"127.0.0.1","sourcePort":"32101","inboundName":"rm-probe"}}]}`, w.Start.Add(time.Millisecond).Format(time.RFC3339Nano))
	a, err := decodeRouteSnapshot([]byte(body), w.Node, w.Inbound, w.Start.Add(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	b, err := decodeRouteSnapshot([]byte(body), w.Node, w.Inbound, w.Start.Add(3*time.Second))
	if err != nil || !corroborateRoute(w, a, b) {
		t.Fatalf("synthetic evidence: %v", err)
	}
	b.Selector = "other-node"
	if corroborateRoute(w, a, b) {
		t.Fatal("selector switched during observed connection")
	}
}

func TestDecodeRouteSnapshotFailsClosed(t *testing.T) {
	now := time.Now()
	for _, body := range []string{
		`{}`, `{"connections":{}}`, `{"connections":[{"id":"x","metadata":{"inboundName":"rm-probe"}}]}`,
		`{"connections":[{"metadata":{"inboundName":"rm-probe","sourcePort":32101}}]}`,
	} {
		if _, err := decodeRouteSnapshot([]byte(body), "node", "rm-probe", now); err == nil {
			t.Fatalf("accepted incomplete data: %s", body)
		}
	}
	if _, err := decodeRouteSnapshot([]byte(strings.Repeat(" ", (8<<20)+1)), "node", "rm-probe", now); err == nil {
		t.Fatal("oversized snapshot")
	}
	for _, body := range []string{`{"connections":null}`, `{"connections":[]}`} {
		s, err := decodeRouteSnapshot([]byte(body), "node", "rm-probe", now)
		if err != nil || len(s.Connections) != 0 {
			t.Fatalf("empty snapshot: %v %+v", err, s)
		}
	}
}
