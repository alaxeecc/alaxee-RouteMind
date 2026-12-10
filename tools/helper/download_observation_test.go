package main

import (
	"strings"
	"testing"
	"time"
)

func obsConn(id string, n int64) ConnInfo {
	return ConnInfo{ID: id, Download: n, Chains: []string{"node", GroupDL}}
}

func TestDownloadObservationCoverage(t *testing.T) {
	var o downloadObservation
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	// 首次观察时已有的数据不计入任何窗口。
	o.observe(t0, []ConnInfo{obsConn("a", 1000)})
	o.observe(t0.Add(2*time.Second), []ConnInfo{obsConn("a", 1200)})
	if o.bytes != 200 || o.activeSeconds != 2 || o.eligibleWindows != 1 {
		t.Fatalf("stable window: %+v", o)
	}
	// 新连接、消失、计数重置、过长间隔、时间倒退均不算。
	o.observe(t0.Add(4*time.Second), []ConnInfo{obsConn("a", 1300), obsConn("b", 50000)})
	o.observe(t0.Add(6*time.Second), []ConnInfo{obsConn("a", 1400)})
	o.observe(t0.Add(8*time.Second), []ConnInfo{obsConn("a", 5)})
	o.observe(t0.Add(20*time.Second), []ConnInfo{obsConn("a", 500)})
	o.observe(t0.Add(19*time.Second), []ConnInfo{obsConn("a", 600)})
	if o.bytes != 200 || o.skippedWindows != 5 {
		t.Fatalf("excluded windows: %+v", o)
	}
	o.observe(t0.Add(21*time.Second), []ConnInfo{obsConn("a", 1000)}) // 时钟倒退后重新建立基线
	o.observe(t0.Add(23*time.Second), []ConnInfo{obsConn("a", 1400)})
	if o.bytes != 600 || o.activeSeconds != 4 || o.eligibleWindows != 2 {
		t.Fatalf("recovery: %+v", o)
	}
}

func TestDownloadObservationMalformedAndRestart(t *testing.T) {
	var o downloadObservation
	t0 := time.Now()
	o.observe(t0, []ConnInfo{obsConn("x", 100)})
	o.observe(t0.Add(time.Second), []ConnInfo{obsConn("x", 200), obsConn("x", 201)})
	o.observe(t0.Add(2*time.Second), []ConnInfo{obsConn("x", 300)})
	if o.bytes != 0 {
		t.Fatal("malformed sample must not become a baseline")
	}
	o.observe(t0.Add(3*time.Second), []ConnInfo{obsConn("x", 400)})
	if o.bytes != 100 {
		t.Fatalf("bytes %d", o.bytes)
	}
	var restarted downloadObservation
	restarted.observe(t0.Add(4*time.Second), []ConnInfo{obsConn("x", 9000)})
	if restarted.bytes != 0 {
		t.Fatal("restart must not count cumulative bytes")
	}
}

func TestDownloadObservationDoesNotControlConnections(t *testing.T) {
	s := newDLSim(t)
	s.open("a", "example.test", "node")
	for i := 0; i < 25; i++ {
		_, kill := s.step(map[string]float64{"a": 1e6})
		if len(kill) != 0 {
			t.Fatalf("default closed connections: %v", kill)
		}
	}
	report := s.w.Report()
	if !strings.Contains(report, "可比较窗口") || !strings.Contains(report, "不是整个下载的平均速度") {
		t.Fatal(report)
	}
}
