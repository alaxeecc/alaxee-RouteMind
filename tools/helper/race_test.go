package main

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// fakeEntrance：模拟内核的一个入口（listener）。mode：ok = delay 后回应；hang = 连上但永远不回应；fail = 502。
type fakeEntrance struct {
	port  int
	mode  string
	delay time.Duration
	name  string
	conns atomic.Int32
}

func startEntrance(t *testing.T, name, mode string, delay time.Duration) *fakeEntrance {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	f := &fakeEntrance{port: ln.Addr().(*net.TCPAddr).Port, mode: mode, delay: delay, name: name}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			f.conns.Add(1)
			go func(c net.Conn) {
				defer c.Close()
				br := bufio.NewReader(c)
				if _, err := http.ReadRequest(br); err != nil {
					return
				}
				if f.mode == "fail" {
					io.WriteString(c, "HTTP/1.1 502 Bad Gateway\r\n\r\n")
					return
				}
				io.WriteString(c, "HTTP/1.1 200 Connection established\r\n\r\n")
				buf := make([]byte, 64<<10)
				if _, err := br.Read(buf); err != nil {
					return
				}
				if f.mode == "hang" {
					io.Copy(io.Discard, br)
					return
				}
				time.Sleep(f.delay)
				io.WriteString(c, "hello-from-"+f.name)
				io.Copy(c, br) // 之后原样回显
			}(c)
		}
	}()
	return f
}

func startRacer(t *testing.T, backups []string, ents ...*fakeEntrance) *Racer {
	cfg := DefaultRaceConfig()
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	cfg.Port = ln.Addr().(*net.TCPAddr).Port
	ln.Close()
	ln, _ = net.Listen("tcp", "127.0.0.1:0")
	cfg.MediumPort = ln.Addr().(*net.TCPAddr).Port
	ln.Close()
	cfg.PathPorts = nil
	for _, e := range ents {
		cfg.PathPorts = append(cfg.PathPorts, e.port)
	}
	cfg.Cap = 2 * time.Second
	r := NewRacer(cfg, t.TempDir(), t.Logf, func() []string { return backups })
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go r.Run(ctx)
	for i := 0; i < 50; i++ {
		if c, err := net.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", cfg.Port)); err == nil {
			c.Close()
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	return r
}

var fakeHello = append([]byte{0x16, 0x03, 0x01, 0x00, 0x05}, []byte("HELLO")...)

// browse：像浏览器一样经过竞速入口连 target，发 first，返回收到的第一段回应和耗时。
func browse(t *testing.T, r *Racer, target string, first []byte) (string, time.Duration) {
	c, err := net.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", r.cfg.Port))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	fmt.Fprintf(c, "CONNECT %s HTTP/1.1\r\nHost: %s\r\n\r\n", target, target)
	br := bufio.NewReader(c)
	resp, err := http.ReadResponse(br, &http.Request{Method: "CONNECT"})
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("connect: %v %v", resp, err)
	}
	t0 := time.Now()
	c.Write(first)
	c.SetReadDeadline(time.Now().Add(5 * time.Second))
	buf := make([]byte, 256)
	n, _ := br.Read(buf)
	got := string(buf[:n])
	// 之后的数据要能正常往返
	if strings.HasPrefix(got, "hello-from-") {
		c.Write([]byte("ping"))
		m, _ := io.ReadFull(br, buf[:4])
		if string(buf[:m]) != "ping" {
			t.Fatalf("echo after race = %q", buf[:m])
		}
	}
	return got, time.Since(t0)
}

func waitRecs(r *Racer, n int) {
	for i := 0; i < 400; i++ {
		r.mu.Lock()
		k := len(r.recs)
		r.mu.Unlock()
		if k >= n {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// Smart 回应快：只走 Smart，不叫替补（不多花流量和额度）
func TestRaceSmartFastNoHedge(t *testing.T) {
	smart := startEntrance(t, "smart", "ok", 50*time.Millisecond)
	b1 := startEntrance(t, "b1", "ok", 10*time.Millisecond)
	r := startRacer(t, []string{"B1", ""}, smart, b1, b1)
	got, _ := browse(t, r, "www.example.com:443", fakeHello)
	if got != "hello-from-smart" {
		t.Fatalf("got %q", got)
	}
	if b1.conns.Load() != 0 {
		t.Fatalf("backup dialed %d times, want 0", b1.conns.Load())
	}
}

// Smart 选的节点连上了但不回应（Cloudflare 节点常见）：到时间叫替补，替补的回应交给浏览器
func TestRaceSmartHangs(t *testing.T) {
	smart := startEntrance(t, "smart", "hang", 0)
	b1 := startEntrance(t, "b1", "ok", 100*time.Millisecond)
	b2 := startEntrance(t, "b2", "ok", 100*time.Millisecond)
	r := startRacer(t, []string{"B1", "B2"}, smart, b1, b2)
	got, took := browse(t, r, "img.example.com:443", fakeHello)
	if got != "hello-from-b1" {
		t.Fatalf("got %q", got)
	}
	if took > 1500*time.Millisecond {
		t.Fatalf("took %v, want about hedge (0.7 s) + 0.1 s", took)
	}
	waitRecs(r, 1) // Smart 那一路要等到时间（测试里 2 秒）才记
	r.mu.Lock()
	rec := r.recs[0]
	r.mu.Unlock()
	if rec.Winner != "B1" || rec.Smart >= 0 || !rec.Raced {
		t.Fatalf("rec = %+v", rec)
	}
}

// Smart 那一路直接失败：不等，马上叫替补
func TestRaceSmartFailsFast(t *testing.T) {
	smart := startEntrance(t, "smart", "fail", 0)
	b1 := startEntrance(t, "b1", "ok", 50*time.Millisecond)
	r := startRacer(t, []string{"B1", ""}, smart, b1, b1)
	got, took := browse(t, r, "a.example.com:443", fakeHello)
	if got != "hello-from-b1" || took > 400*time.Millisecond {
		t.Fatalf("got %q in %v", got, took)
	}
}

// 某个网站替补经常赢：以后一开始就两路一起走，谁快用谁
func TestRaceLearnsPerSite(t *testing.T) {
	smart := startEntrance(t, "smart", "ok", 900*time.Millisecond)
	b1 := startEntrance(t, "b1", "ok", 50*time.Millisecond)
	r := startRacer(t, []string{"B1", ""}, smart, b1, b1)
	for i := 0; i < 3; i++ {
		got, _ := browse(t, r, "img.slow.example.com:443", fakeHello)
		if got != "hello-from-b1" {
			t.Fatalf("round %d got %q", i, got)
		}
		waitRecs(r, i+1)
	}
	if d := r.hedgeDelay("img.slow.example.com"); d != 0 {
		t.Fatalf("hedge = %v, want 0 after backups keep winning", d)
	}
	got, took := browse(t, r, "img.slow.example.com:443", fakeHello)
	if got != "hello-from-b1" || took > 400*time.Millisecond {
		t.Fatalf("learned site: got %q in %v", got, took)
	}
	if d := r.hedgeDelay("other.example.com"); d != r.cfg.HedgeDefault {
		t.Fatalf("other site hedge = %v", d)
	}
}

// 不是加密网页（不能安全重发）：只走 Smart
func TestRaceNonTLSSinglePath(t *testing.T) {
	smart := startEntrance(t, "smart", "ok", 10*time.Millisecond)
	b1 := startEntrance(t, "b1", "ok", 10*time.Millisecond)
	r := startRacer(t, []string{"B1", ""}, smart, b1, b1)
	got, _ := browse(t, r, "plain.example.com:443", []byte("GET / HTTP/1.1\r\n\r\n"))
	if got != "hello-from-smart" || b1.conns.Load() != 0 {
		t.Fatalf("got %q, backup conns %d", got, b1.conns.Load())
	}
}

// 图片类网站入口：均衡第 1 名先走，Smart 当替补
func TestRaceMediumBackupFirst(t *testing.T) {
	smart := startEntrance(t, "smart", "ok", 10*time.Millisecond)
	b1 := startEntrance(t, "b1", "ok", 30*time.Millisecond)
	r := startRacer(t, []string{"B1", ""}, smart, b1, b1)
	c, err := net.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", r.cfg.MediumPort))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	fmt.Fprintf(c, "CONNECT img.example.com:443 HTTP/1.1\r\nHost: img.example.com\r\n\r\n")
	br := bufio.NewReader(c)
	if resp, err := http.ReadResponse(br, &http.Request{Method: "CONNECT"}); err != nil || resp.StatusCode != 200 {
		t.Fatal(err)
	}
	c.Write(fakeHello)
	buf := make([]byte, 64)
	n, _ := br.Read(buf)
	if string(buf[:n]) != "hello-from-b1" || smart.conns.Load() != 0 {
		t.Fatalf("got %q, smart conns %d", buf[:n], smart.conns.Load())
	}
}

func TestRaceReport(t *testing.T) {
	r := NewRacer(DefaultRaceConfig(), t.TempDir(), t.Logf, nil)
	now := time.Date(2026, 12, 5, 21, 0, 0, 0, time.Local)
	r.now = func() time.Time { return now }
	for i := 0; i < 100; i++ {
		rec := raceRec{At: now.Add(-time.Duration(i) * time.Minute), Actual: 600, Smart: 700}
		if i%10 == 0 { // 10% Smart 卡住，替补顶上
			rec.Smart, rec.Actual, rec.Winner, rec.Raced = -1, 1300, "[CF] w1", true
		}
		r.recs = append([]raceRec{rec}, r.recs...)
	}
	rep := r.Report()
	t.Log("\n" + rep)
	for _, want := range []string{"100 条网页连接", "只用 Smart", "完全没回应 10 条", "[CF] w1 10 次", "竞速已经把它降到 0.0%"} {
		if !strings.Contains(rep, want) {
			t.Errorf("report missing %q", want)
		}
	}
}

// 第 9 版：还没有替补（助手没测出成绩）时，加密网页照样只走 Smart，但要计时、进体检报告
func TestRaceNoBackupStillRecords(t *testing.T) {
	smart := startEntrance(t, "smart", "ok", 20*time.Millisecond)
	r := startRacer(t, []string{"", ""}, smart, smart, smart)
	got, _ := browse(t, r, "news.example.com:443", fakeHello)
	if got != "hello-from-smart" {
		t.Fatalf("got %q", got)
	}
	waitRecs(r, 1)
	r.mu.Lock()
	n := len(r.recs)
	var rec raceRec
	if n > 0 {
		rec = r.recs[0]
	}
	r.mu.Unlock()
	if n != 1 || rec.Smart <= 0 || rec.Raced || rec.Winner != "" {
		t.Fatalf("recs=%d rec=%+v", n, rec)
	}
	if rep := r.Report(); !strings.Contains(rep, "替补节点还没就绪") {
		t.Fatalf("report should say backups are missing:\n%s", rep)
	}
}

// 第 10 版：替补节点按「自己出发到回应」计时（不含等待叫替补的那段），失败按 5 秒算
func TestRaceNodeLatency(t *testing.T) {
	smart := startEntrance(t, "smart", "hang", 0)
	b1 := startEntrance(t, "b1", "ok", 100*time.Millisecond)
	b2 := startEntrance(t, "b2", "fail", 0)
	r := startRacer(t, []string{"B1", "B2"}, smart, b1, b2)
	if got, _ := browse(t, r, "x.example.com:443", fakeHello); got != "hello-from-b1" {
		t.Fatalf("got %q", got)
	}
	waitRecs(r, 1)
	ms1, n1 := r.NodeLatency("B1")
	if n1 != 1 || ms1 < 90 || ms1 > 400 {
		t.Fatalf("B1 = %.0f ms (%d), want about 100 ms without the hedge delay", ms1, n1)
	}
	// B2 只有在 B1 之后到时间才会叫；叫了就失败 → 5 秒；没叫就没有记录
	if ms2, n2 := r.NodeLatency("B2"); n2 > 0 && ms2 != 5000 {
		t.Fatalf("B2 = %.0f ms (%d)", ms2, n2)
	}
	if ms, n := r.NodeLatency(""); n != 0 || ms != 0 {
		t.Fatal("Smart path must not be scored as a node")
	}
}

// 第 18 版：分开统计 IDM 下载时 / 没下载时、晚上 / 其他时间。
func TestRaceReportSplits(t *testing.T) {
	r := NewRacer(DefaultRaceConfig(), t.TempDir(), t.Logf, nil)
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.Local)
	r.now = func() time.Time { return now }
	for i := 0; i < 200; i++ {
		rec := raceRec{At: now.Add(-time.Duration(i) * 5 * time.Minute), Actual: 600, Smart: 700, IDM: 1}
		if i%2 == 0 {
			rec.IDM = 2
			if i%10 == 0 { // IDM 下载时 10% 卡住
				rec.Actual, rec.Smart = 6000, 6000
			}
		}
		r.recs = append([]raceRec{rec}, r.recs...)
	}
	rep := r.Report()
	t.Log("\n" + rep)
	for _, want := range []string{"IDM 在下载时：100 条", "超过 5.0 秒的 20.0%", "IDM 没在下载时：100 条，0.0%", "IDM 下载时网页卡住明显更多", "晚上 7 点以后"} {
		if !strings.Contains(rep, want) {
			t.Errorf("report missing %q", want)
		}
	}
}
