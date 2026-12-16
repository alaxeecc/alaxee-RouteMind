package main

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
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
	return startAssignedRacer(t, nil, backups, ents...)
}

func startAssignedRacer(t *testing.T, control func() bool, backups []string, ents ...*fakeEntrance) *Racer {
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
	r.control = control
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); r.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("racer shutdown timed out")
		}
	})
	for i := 0; i < 50; i++ {
		if c, err := net.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", cfg.Port)); err == nil {
			c.Close()
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	return r
}

// Minimal TLS 1.2 ClientHello: 32-byte random, empty session ID, one suite.
var fakeHello = func() []byte {
	b := []byte{0x16, 3, 1, 0, 47, 1, 0, 0, 43, 3, 3}
	b = append(b, make([]byte, 32)...)
	return append(b, 0, 0, 2, 0, 0x2f, 1, 0, 0, 0)
}()

func TestReadHelloRecordBoundaries(t *testing.T) {
	record := func(b []byte) []byte {
		return append([]byte{0x16, 3, 1, byte(len(b) >> 8), byte(len(b))}, b...)
	}
	payload := fakeHello[5:]
	fragmented := append(record(payload[:2]), record(payload[2:19])...)
	fragmented = append(fragmented, record(payload[19:])...)
	app := []byte{0x17, 3, 3, 0, 2, 'o', 'k'}
	for _, tc := range []struct {
		name        string
		wire, extra []byte
		race        bool
	}{
		{"one", fakeHello, app, true},
		{"fragmented", fragmented, app, true},
		{"partial", fragmented[:len(fragmented)-2], nil, false},
		{"wrong type", record([]byte{2, 0, 0, 1, 0}), nil, false},
		{"interrupted", record(payload[:20]), app, false},
		{"excess", record(append(bytes.Clone(payload), 0)), nil, false},
		{"oversize", []byte{0x16, 3, 1, 0x41, 0, 1}, nil, false},
		{"record limit", append(record(payload[:4]), bytes.Repeat(record([]byte{1}), 41)...), nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server, client := net.Pipe()
			defer server.Close()
			defer client.Close()
			input := append(bytes.Clone(tc.wire), tc.extra...)
			br := bufio.NewReaderSize(bytes.NewReader(input), 16)
			got, race := readHello(server, br, time.Second)
			rest, err := io.ReadAll(br)
			if err != nil || race != tc.race || (race && !bytes.Equal(got, tc.wire)) || !bytes.Equal(append(got, rest...), input) {
				t.Fatalf("incorrect race or byte boundary: race=%t, read=%d, remaining=%d, err=%v", race, len(got), len(rest), err)
			}
		})
	}
}

// browse：像浏览器一样经过竞速入口连 target，发 first，返回收到的第一段回应和耗时。
func browse(t *testing.T, r *Racer, target string, first []byte) (string, time.Duration) {
	return browseWithHeaders(t, r, target, first, "")
}

func browseWithHeaders(t *testing.T, r *Racer, target string, first []byte, headers string) (string, time.Duration) {
	c, err := net.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", r.cfg.Port))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	fmt.Fprintf(c, "CONNECT %s HTTP/1.1\r\nHost: %s\r\n%s\r\n", target, target, headers)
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

func TestRacerRunWaitsForActiveTunnelShutdown(t *testing.T) {
	smart := startEntrance(t, "smart", "ok", 10*time.Millisecond)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	cfg := DefaultRaceConfig()
	cfg.Port, cfg.MediumPort, cfg.PathPorts, cfg.Cap = port, 0, []int{smart.port}, 10*time.Second
	r := NewRacer(cfg, t.TempDir(), t.Logf, nil)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		r.Run(ctx)
		close(done)
	}()
	defer func() {
		cancel()
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Error("racer did not stop")
		}
	}()

	var client net.Conn
	for i := 0; i < 100; i++ {
		client, err = net.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", port))
		if err == nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err != nil {
		t.Fatalf("connect to racer: %v", err)
	}
	defer client.Close()
	if _, err := fmt.Fprintf(client, "CONNECT example.com:443 HTTP/1.1\r\nHost: example.com:443\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	br := bufio.NewReader(client)
	resp, err := http.ReadResponse(br, &http.Request{Method: "CONNECT"})
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("CONNECT response: %v, %v", resp, err)
	}
	if _, err := client.Write(fakeHello); err != nil {
		t.Fatal(err)
	}
	_ = client.SetReadDeadline(time.Now().Add(2 * time.Second))
	got := make([]byte, len("hello-from-smart"))
	if _, err := io.ReadFull(br, got); err != nil || string(got) != "hello-from-smart" {
		t.Fatalf("first tunneled response %q: %v", got, err)
	}
	_ = client.SetReadDeadline(time.Time{})

	cancel() // keep browser socket open; Run must close the accepted tunnel and await its handler
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("racer shutdown waited on an active tunnel")
	}
	r.mu.Lock()
	active := r.active
	r.mu.Unlock()
	if active != 0 {
		t.Fatalf("Run returned with %d active handlers", active)
	}
}

func TestRacerShutdownClosesActiveTunnel(t *testing.T) {
	smart := startEntrance(t, "smart", "ok", 10*time.Millisecond)
	r := NewRacer(DefaultRaceConfig(), t.TempDir(), t.Logf, nil)
	r.cfg.PathPorts = []int{smart.port}
	r.cfg.Cap = 500 * time.Millisecond

	ctx, cancel := context.WithCancel(context.Background())
	server, client := net.Pipe()
	done := make(chan struct{})
	go func() {
		r.handle(ctx, server, false)
		close(done)
	}()
	defer func() {
		cancel()
		_ = client.Close()
		select {
		case <-done:
		case <-time.After(time.Second):
			t.Error("active tunnel handler did not stop")
		}
	}()

	if _, err := fmt.Fprintf(client, "CONNECT example.com:443 HTTP/1.1\r\nHost: example.com:443\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	br := bufio.NewReader(client)
	resp, err := http.ReadResponse(br, &http.Request{Method: "CONNECT"})
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("CONNECT response: %v, %v", resp, err)
	}
	if _, err := client.Write(fakeHello); err != nil {
		t.Fatal(err)
	}
	_ = client.SetReadDeadline(time.Now().Add(2 * time.Second))
	got := make([]byte, len("hello-from-smart"))
	if _, err := io.ReadFull(br, got); err != nil || string(got) != "hello-from-smart" {
		t.Fatalf("first tunneled response %q: %v", got, err)
	}
	// A completed handshake must not leave the short dial deadline attached.
	time.Sleep(r.cfg.Cap + 100*time.Millisecond)
	_ = client.SetDeadline(time.Now().Add(2 * time.Second))
	if _, err := client.Write([]byte("ping")); err != nil {
		t.Fatal("winner closed at handshake timeout:", err)
	}
	if _, err := io.ReadFull(br, got[:4]); err != nil || string(got[:4]) != "ping" {
		t.Fatalf("tunnel after handshake deadline: %q, %v", got[:4], err)
	}
	_ = client.SetDeadline(time.Time{})

	cancel() // keep the browser socket open; shutdown itself must close the tunnel
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("handler remained blocked in tunnel copy after context cancellation")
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

func TestDiagnosticUsesBackupWithoutLearning(t *testing.T) {
	smart := startEntrance(t, "smart", "fail", 0)
	backup := startEntrance(t, "backup", "ok", time.Millisecond)
	r := startAssignedRacer(t, func() bool { return true }, []string{"alt"}, smart, backup)
	got, _ := browseWithHeaders(t, r, "example.com:443", fakeHello, "X-RouteMind-Diagnostic: 1\r\n")
	if got != "hello-from-backup" {
		t.Fatal(got)
	}
	// Wait for the result collector before checking all learning state.
	got, _ = browse(t, r, "example.com:443", fakeHello)
	waitRecs(r, 1)
	r.mu.Lock()
	defer r.mu.Unlock()
	if got != "" || len(r.recs) != 1 || r.recs[0].Arm != "base" || len(r.nodes)+len(r.sites)+len(r.ring) != 0 {
		t.Fatalf("unexpected control or diagnostic state: %q, %+v", got, r.recs)
	}
}

func TestControlSkipsBackup(t *testing.T) {
	smart := startEntrance(t, "smart", "ok", 900*time.Millisecond)
	backup := startEntrance(t, "backup", "ok", 10*time.Millisecond)
	r := startAssignedRacer(t, func() bool { return true }, []string{"backup"}, smart, backup)
	got, _ := browse(t, r, "img.example.com:443", fakeHello)
	waitRecs(r, 1)
	r.mu.Lock()
	defer r.mu.Unlock()
	if got != "hello-from-smart" || len(r.recs) != 1 || r.recs[0].Arm != "base" || r.recs[0].Raced || len(r.sites) != 0 {
		t.Fatalf("control contaminated: %s %+v", got, r.recs)
	}
}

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

func TestImageRaceCleanupIsNotALoss(t *testing.T) {
	const host = "img.example.com"
	for _, mode := range []string{"cancel", "timeout", "fail"} {
		t.Run(mode, func(t *testing.T) {
			smart := startEntrance(t, "smart", "ok", time.Millisecond)
			tierMode := "hang"
			if mode == "fail" {
				tierMode = "fail"
			}
			tier := startEntrance(t, "tier", tierMode, 0)
			r := NewRacer(DefaultRaceConfig(), t.TempDir(), t.Logf, func() []string { return []string{"tier"} })
			r.cfg.PathPorts = []int{smart.port, tier.port}
			r.cfg.HedgeMin = 20 * time.Millisecond
			if mode == "timeout" {
				r.cfg.Cap = 300 * time.Millisecond
			}
			// noteTrouble runs after both the node and image results are recorded.
			r.trouble = map[string]*troubleSite{host: {}}
			server, client := net.Pipe()
			defer client.Close()
			client.SetDeadline(time.Now().Add(2 * time.Second))
			go r.handle(context.Background(), server, true)
			fmt.Fprintf(client, "CONNECT %s:443 HTTP/1.1\r\nHost: %s:443\r\n\r\n", host, host)
			br := bufio.NewReader(client)
			if _, err := http.ReadResponse(br, &http.Request{Method: "CONNECT"}); err != nil {
				t.Fatal(err)
			}
			client.Write(fakeHello)
			buf := make([]byte, len("hello-from-smart"))
			if _, err := io.ReadFull(br, buf); err != nil || string(buf) != "hello-from-smart" {
				t.Fatalf("unexpected winner: %q %v", buf, err)
			}
			if mode == "cancel" {
				client.Close() // ends the short winner; closes the pending socket via AfterFunc
			}
			for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); {
				r.mu.Lock()
				var finished bool
				for _, b := range r.trouble[host].buckets {
					finished = finished || b.n != 0
				}
				x, node := r.images[host], r.nodes["tier"]
				r.mu.Unlock()
				if finished {
					want := 1
					if mode == "cancel" {
						want = 0
					}
					if (node != nil) != (want == 1) || x.losses != want || x.samples != want {
						t.Fatalf("bad loss evidence: %+v, node=%+v", x, node)
					}
					return
				}
				time.Sleep(time.Millisecond)
			}
			t.Fatal("pending race did not finish")
		})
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
	for _, want := range []string{"100 条普通竞速入口 TLS 连接", "同批连接的 Smart 路径", "无有效回应 10 条", "[CF] w1 10 次", "不能确定原因"} {
		if !strings.Contains(rep, want) {
			t.Errorf("report missing %q", want)
		}
	}
}

func TestRacerDropsNullPersistedSiteAndNodeRecords(t *testing.T) {
	dir := t.TempDir()
	data := `{"sites":{"null":null},"nodes":{"null":null}}`
	if err := os.WriteFile(filepath.Join(dir, "race.json"), []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	r := NewRacer(DefaultRaceConfig(), dir, t.Logf, nil)
	if _, ok := r.sites["null"]; ok {
		t.Fatal("null site record was not discarded")
	}
	if _, ok := r.nodes["null"]; ok {
		t.Fatal("null node record was not discarded")
	}
	if report := r.Report(); report == "" {
		t.Fatal("report should remain available after sanitizing state")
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
	if rep := r.Report(); !strings.Contains(rep, "替补节点目前未就绪") {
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

func TestRaceNodeLatencyRejectsFutureSample(t *testing.T) {
	now := time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)
	r := NewRacer(DefaultRaceConfig(), t.TempDir(), func(string, ...any) {}, nil)
	r.now = func() time.Time { return now }
	r.nodes["future"] = &raceNode{Ms: 120, N: raceTrustN + 1, Last: now.Add(time.Minute)}

	if ms, count := r.NodeLatency("future"); ms != 0 || count != 0 {
		t.Fatalf("future-dated latency must be treated as unknown: %v ms, %d samples", ms, count)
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
	for _, want := range []string{"IDM 在下载时：100 条", "超过 5.0 秒的 20.0%", "IDM 没在下载时：100 条，0.0%", "不能确定原因", "晚上 7 点以后"} {
		if !strings.Contains(rep, want) {
			t.Errorf("report missing %q", want)
		}
	}
}

// 主监听端口被占用时，Run 也必须停止自己启动的辅助线程，不等调用方取消。
func TestRaceRunReturnsWhenMainPortOccupied(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	cfg := DefaultRaceConfig()
	cfg.Port = ln.Addr().(*net.TCPAddr).Port
	cfg.MediumPort = 0
	r := NewRacer(cfg, t.TempDir(), t.Logf, nil)
	done := make(chan struct{})
	go func() { defer close(done); r.Run(context.Background()) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return after listen failure")
	}
}

func TestRaceUnknownIDMActivityIsNotRecordedAsIdle(t *testing.T) {
	smart := startEntrance(t, "smart", "ok", 10*time.Millisecond)
	backup := startEntrance(t, "backup", "ok", 10*time.Millisecond)
	r := startRacer(t, []string{"backup", ""}, smart, backup, backup)
	r.IDMBusy = func() (bool, bool) { return false, false }
	if got, _ := browse(t, r, "synthetic.example:443", fakeHello); got != "hello-from-smart" {
		t.Fatalf("response %q", got)
	}
	waitRecs(r, 1)
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.recs) != 1 || r.recs[0].IDM != 0 {
		t.Fatalf("unknown activity recorded as idle: %+v", r.recs)
	}
}
