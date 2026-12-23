package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// Terminate CONNECT inside the fixture. Never dial a destination supplied by a client.
type magpieNode struct {
	name   string
	tls    *tls.Config
	resume chan struct{}
	region atomic.Value // synthetic country returned only by the isolated TLS trace
	status atomic.Int32 // zero closes the tunnel to simulate a transport failure
	probes atomic.Int32
	hits   atomic.Int32
	relay  atomic.Int32
	slow   atomic.Bool
}

func (n *magpieNode) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != "CONNECT" || r.Host == "127.0.0.1:18080" { // unrelated Smart health check
		w.WriteHeader(502)
		return
	}
	conn, _, err := w.(http.Hijacker).Hijack()
	if err != nil {
		return
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(5 * time.Second))
	io.WriteString(conn, "HTTP/1.1 200 Connection established\r\n\r\n")
	stream := tls.Server(conn, n.tls)
	defer stream.Close()
	req, err := http.ReadRequest(bufio.NewReader(stream))
	if err != nil {
		return
	}
	defer req.Body.Close()
	if req.URL.Path == "/cdn-cgi/trace" {
		body := "loc=" + n.region.Load().(string) + "\n"
		fmt.Fprintf(stream, "HTTP/1.1 200 OK\r\nContent-Length: %d\r\nConnection: close\r\n\r\n%s", len(body), body)
		return
	}
	if req.URL.Path == "/learn" {
		conn.SetDeadline(time.Now().Add(20 * time.Second))
		io.WriteString(stream, "HTTP/1.1 200 OK\r\nContent-Length: 4097\r\nConnection: close\r\n\r\n"+strings.Repeat("a", 4096))
		select {
		case <-n.resume:
			io.WriteString(stream, "z")
		case <-time.After(15 * time.Second):
		}
		return
	}
	if req.URL.Path == "/stream" {
		conn.SetDeadline(time.Now().Add(30 * time.Second))
		io.WriteString(stream, "HTTP/1.1 200 OK\r\nContent-Length: 10\r\nConnection: close\r\n\r\nfirst")
		select {
		case <-n.resume:
			io.WriteString(stream, "final")
		case <-time.After(25 * time.Second):
		}
		return
	}
	code := int32(200)
	if req.Method == "HEAD" && (req.URL.Path == "/probe" || (req.Host == "example.com" && req.URL.Path == "/")) {
		n.probes.Add(1)
		if req.Host == "example.com" {
			n.relay.Add(1)
		}
		if n.slow.Load() {
			time.Sleep(200 * time.Millisecond)
		}
		code = n.status.Load()
		// Both services see the same nodes. Reachability depends on the target.
		if (req.Host == "example.com") == (n.name == "openai") {
			code = 403
		}
		if code == 0 {
			return
		}
		time.Sleep(10 * time.Millisecond) // a real, nonzero delay even on loopback
	} else {
		n.hits.Add(1)
	}
	body := ""
	if strings.HasPrefix(req.URL.Path, "/edge/") && req.Method == "GET" {
		body = n.name + ":" + req.URL.Path
	}
	fmt.Fprintf(stream, "HTTP/1.1 %d %s\r\nX-Node: %s\r\nContent-Type: text/plain\r\nCache-Control: no-store\r\nContent-Length: %d\r\nConnection: close\r\n\r\n%s", code, http.StatusText(int(code)), n.name, len(body), body)
}

func TestMagpieCore(t *testing.T) {
	core := os.Getenv("RM_TEST_CORE")
	if core == "" {
		t.Skip("requires isolated Windows runner and pinned Smart core")
	}
	const claude, openai = "RM-Magpie-Claude", "RM-Magpie-OpenAI"
	dir := t.TempDir()
	// DIRECT must be distinguishable from a correctly rejected request.
	origin := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("unexpected DIRECT request: %s", r.URL.Path)
	}))
	defer origin.Close()
	roots := x509.NewCertPool()
	roots.AddCert(origin.Certificate())
	cert := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: origin.Certificate().Raw})
	nodes := map[string]*magpieNode{}
	ports := map[string]int{}
	for _, name := range []string{"primary", "backup", "openai", "ordinary", "api"} {
		n := &magpieNode{name: name, resume: make(chan struct{}), tls: &tls.Config{Certificates: origin.TLS.Certificates}}
		n.status.Store(204)
		n.region.Store("US")
		if name == "openai" {
			n.region.Store("GL") // OpenAI only; must never receive a Claude probe.
		}
		srv := httptest.NewServer(n)
		defer srv.Close()
		nodes[name] = n
		ports[name] = srv.Listener.Addr().(*net.TCPAddr).Port
	}
	input, err := json.Marshal(map[string]any{"nodes": ports, "cert": string(cert), "script": magpieJS, "override": overrideJS})
	if err != nil {
		t.Fatal(err)
	}
	gen := exec.Command("node", "e2e/magpie.js", dir)
	gen.Stdin = bytes.NewReader(input)
	if out, err := gen.CombinedOutput(); err != nil {
		t.Fatalf("profile: %v: %s", err, out)
	}
	pipe := fmt.Sprintf("rm-test-%d-%d", os.Getpid(), time.Now().UnixNano())
	path := `\\.\pipe\` + pipe
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, core, "-d", dir, "-ext-ctl-pipe", path)
	var logs bytes.Buffer
	cmd.Dir, cmd.Stdout, cmd.Stderr = dir, &logs, &logs
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		cancel()
		if cmd.ProcessState == nil {
			cmd.Wait()
		}
		if t.Failed() {
			t.Log(logs.String())
		}
	}()
	ctl := pipeCtl(path)
	deadline := time.Now().Add(15 * time.Second)
	for {
		if version, err := ctl.Version(); err == nil {
			t.Log("Smart controller ready:", version)
			break
		} else if time.Now().After(deadline) {
			t.Fatal(err)
		}
		time.Sleep(100 * time.Millisecond)
	}
	base, err := ctl.BaseProxies()
	if err != nil {
		t.Fatal(err)
	}
	if !overrideRevisionCurrent(base) {
		t.Fatal("Smart did not expose the current v25.1 marker to the helper")
	}
	t.Log("Smart returned the embedded RouteMind.js v25.1 marker")
	e := testEngine(t, time.Now())
	e.logf = t.Logf
	e.now = time.Now
	e.cfg.aiGeo = geoEndpoint{origin.URL + "/cdn-cgi/trace", &tls.Config{RootCAs: roots}}
	e.cfg.aiBootstrapURL = origin.URL + "/probe" // isolated bootstrap, never a public endpoint
	// Generic scoring must run against the isolated fixture, never public hosts.
	e.cfg.aiGenericProbes = []aiProbeEndpoint{{origin.URL + "/probe", false}}
	e.setController(ctl)
	panel := func(state string) {
		t.Helper()
		p := exec.CommandContext(ctx, "python", "-X", "utf8", "-m", "tools.helper.e2e.magpie_panel", pipe, strconv.Itoa(cmd.Process.Pid), state, e.cfg.DataDir)
		p.Dir = "../.."
		if out, err := p.CombinedOutput(); err != nil {
			t.Fatalf("panel (%s): %v: %s", state, err, out)
		}
	}
	request := func(port int, target, want string) {
		t.Helper()
		proxy := &url.URL{Scheme: "http", Host: fmt.Sprintf("127.0.0.1:%d", port)}
		client := http.Client{Timeout: 4 * time.Second, Transport: &http.Transport{
			Proxy: http.ProxyURL(proxy), DisableKeepAlives: true, TLSClientConfig: &tls.Config{RootCAs: roots},
		}}
		resp, err := client.Get(target)
		if err != nil {
			if want == "REJECT" {
				return
			}
			t.Fatalf("port %d → %s: %v", port, want, err)
		}
		resp.Body.Close()
		if got := resp.Header.Get("X-Node"); got != want || resp.StatusCode != 200 {
			t.Fatalf("port %d: got %q HTTP %d, want %q", port, got, resp.StatusCode, want)
		}
	}
	// Replay the extension's PAC decision against the loopback TLS fixture.
	// Never resolve the synthetic browser hostname or contact a public origin.
	browserPort := 17890
	src := os.Getenv("RM_TEST_PROXY")
	if src == "" && os.Getenv("GITHUB_ACTIONS") == "true" {
		t.Fatal("missing pinned Proxy source")
	}
	if src != "" {
		pac := exec.CommandContext(ctx, "node", "e2e/proxy_contract.test.js", src, dir)
		out, err := pac.CombinedOutput()
		if err != nil {
			t.Fatalf("Proxy PAC: %v: %s", err, out)
		}
		var port int
		if err := json.Unmarshal(out, &port); err != nil || port != browserPort {
			t.Fatalf("unexpected Proxy PAC port: %s", out)
		}
		browserPort = port
		t.Logf("Proxy PAC agrees on mixed port %d; manual rules preserved", port)
	}
	ordinary := func() {
		request(browserPort, origin.URL+"/browser", "ordinary")
		request(17890, "https://127.0.0.1:24441/deepseek", "api")
		request(17890, "https://127.0.0.1:24442/qwen", "api")
	}
	panel("reject")
	request(47898, origin.URL, "REJECT")
	request(47899, origin.URL, "REJECT")
	for name, node := range nodes {
		if node.hits.Load() != 0 {
			t.Fatalf("REJECT leaked to %s", name)
		}
	}
	ordinary()
	old := aiTargets
	defer func() { aiTargets = old }()
	aiTargets = map[string]string{claude: origin.URL + "/probe", openai: origin.URL + "/probe"}
	health := map[string]*aiHealth{}
	primary, backup := nodes["primary"], nodes["backup"]
	panel("configure") // Only a relay origin for Claude; no file at all for OpenAI.
	backup.status.Store(403)
	e.checkAI(ctx, ctl, health)
	if health[claude] == nil || health[openai] == nil || health[claude].pool.route.lanes != 4 || health[openai].pool.route.lanes != 4 {
		t.Fatal("missing independent cold-start lanes")
	}
	panel("auto")
	request(47898, origin.URL, "primary")
	request(47899, origin.URL, "openai")
	if primary.relay.Load() == 0 || nodes["openai"].probes.Load() <= nodes["openai"].relay.Load() ||
		nodes["ordinary"].probes.Load()+nodes["api"].probes.Load() != 0 {
		t.Fatal("wrong target or node outside group probed")
	}
	if nodes["openai"].relay.Load() != 0 {
		t.Fatal("out-of-region node received a Claude target probe")
	}
	if err := ctl.Select(claude, "backup"); err == nil {
		t.Fatal("outer selector accepted a direct leaf pin")
	}
	pin := aiCandidate{"backup", "fixture", "Http"}
	backup.status.Store(204)
	saveTestPool(t, e, claude, aiPoolConfig{Target: "https://example.com/", Pin: &pin})
	e.checkAI(ctx, ctl, health)
	panel("fixed")
	request(47898, origin.URL, "backup")
	backup.region.Store("CN")
	e.checkAI(ctx, ctl, health)
	request(47898, origin.URL, "REJECT")
	request(47899, origin.URL, "openai")
	backup.region.Store("US")
	backup.status.Store(403)
	saveTestPool(t, e, claude, aiPoolConfig{Target: "https://example.com/"})
	clear(health)
	e.checkAI(ctx, ctl, health)
	request(47898, origin.URL, "primary")
	t.Log("regional eligibility verified: separate policies, provider pin, rejected region change and auto recovery")

	// Keep the same browser and extension session across the actual switch.
	var edge *edgeSession
	if os.Getenv("GITHUB_ACTIONS") == "true" {
		edge = startEdge(t, ctx, src, browserPort, origin.TLS)
		defer edge.close()
		edge.checkpoint(t, "before-switch")
	}

	round := func(status int32, fails int, want string) {
		t.Helper()
		primary.status.Store(status)
		before := primary.relay.Load()
		e.checkAI(ctx, ctl, health)
		px, err := ctl.aiSnapshot()
		if err != nil {
			t.Fatal(err)
		}
		if primary.relay.Load() != before+1 || health[openai] == nil || px[openai+aiGeoAuto].Now != "openai" || px[openai].Now != openai+aiGeoAuto {
			t.Fatalf("probe missing or OpenAI affected: %+v", px[openai+aiGeoAuto])
		}
		if h := health[claude]; h == nil || h.pool.fails != fails || px[claude].Now != claude+aiGeoAuto || px[claude+aiGeoAuto].Now != want {
			t.Fatalf("status %d: expected %s, streak %d; got %+v, %+v", status, want, fails, px[claude+aiGeoAuto], h)
		}
	}
	for _, status := range []int32{401, 403, 429} {
		round(0, 1, "primary")
		round(0, 2, "primary")
		round(status, 0, "primary")
	}
	t.Log("401/403/429 each broke a two-failure streak")
	round(0, 1, "primary")
	round(0, 2, "primary")
	round(0, 3, "primary")
	round(204, 0, "primary")
	backup.status.Store(404)
	round(0, 1, "primary")
	round(0, 2, "primary")
	// Hold an actual TLS response across the failover, not just a browser session.
	streamClient := http.Client{Timeout: 25 * time.Second, Transport: &http.Transport{
		Proxy: http.ProxyURL(&url.URL{Scheme: "http", Host: "127.0.0.1:47898"}),
		TLSClientConfig: &tls.Config{RootCAs: roots},
	}}
	response, err := streamClient.Get(origin.URL + "/stream")
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	chunk := make([]byte, 5)
	if _, err := io.ReadFull(response.Body, chunk); err != nil || string(chunk) != "first" {
		t.Fatalf("stream start: %v %q", err, chunk)
	}
	before := backup.relay.Load()
	round(0, 0, "backup")
	if backup.relay.Load() != before+1 {
		t.Fatal("backup not freshly verified")
	}
	close(primary.resume)
	if rest, err := io.ReadAll(response.Body); err != nil || string(rest) != "final" {
		t.Fatalf("stream interrupted on switch: %v %q", err, rest)
	}
	t.Log("existing TLS response completed across failover")
	panel("auto")
	request(47898, origin.URL, "backup")
	request(47899, origin.URL, "openai")
	ordinary()
	t.Log("unhealthy candidate blocked; third failure switched only Claude to file-provider backup")
	// Recreate the helper state and clear the automatic output. Both exits
	// are healthy now; the remembered provider node must be re-verified first.
	primary.status.Store(204)
	if err := ctl.Select(claude+aiGeoAuto, "REJECT"); err != nil {
		t.Fatal(err)
	}
	clear(health)
	before = backup.relay.Load()
	e.checkAI(ctx, ctl, health)
	if backup.relay.Load() != before+1 {
		t.Fatal("remembered exit not verified")
	}
	request(47898, origin.URL, "backup")
	clock := e.now()
	e.now = func() time.Time { return clock }
	backup.slow.Store(true)
	for i := 0; i < 8; i++ {
		clock = clock.Add(time.Minute)
		round(204, 0, "backup")
	}
	request(47898, origin.URL, "backup")
	ordinary()
	t.Log("remembered provider exit reverified and retained despite latency; ordinary paths unchanged")
	// The proxy fixture terminates CONNECT locally and has the example.com
	// test certificate. Neither the learner nor the fixture resolves a public name.
	learnClient := http.Client{Timeout: 15 * time.Second, Transport: &http.Transport{
		Proxy: http.ProxyURL(&url.URL{Scheme: "http", Host: "127.0.0.1:47899"}),
		TLSClientConfig: &tls.Config{RootCAs: roots},
	}}
	learnResp, err := learnClient.Get("https://example.com/learn")
	if err != nil {
		t.Fatal(err)
	}
	defer learnResp.Body.Close()
	if _, err := io.CopyN(io.Discard, learnResp.Body, 4096); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		clock = clock.Add(2 * time.Second)
		rows, err := ctl.Connections()
		if err != nil {
			t.Fatal(err)
		}
		e.learning.observe(clock, rows)
	}
	if x := e.learning.get(openai, clock); x.origin != "https://example.com/" || x.exit.Name != "openai" {
		t.Fatal("did not learn the loopback fixture's destination on the OpenAI inlet")
	}
	before = nodes["openai"].relay.Load()
	e.checkAI(ctx, ctl, health)
	if nodes["openai"].relay.Load() <= before || health[openai].pool.route.source != "learned" {
		t.Fatal("learned host was not actually probed")
	}
	if health[openai].pool.fails != 0 || health[openai].pool.route.current != "openai" {
		t.Fatal("anonymous rejection moved the active stream")
	}
	// Model the state after switching a working manual pin back to automatic.
	// Only the observed exit passes the neutral 204; the relay rejects its HEAD.
	if err := ctl.Select(openai+aiGeoAuto, "REJECT"); err != nil {
		t.Fatal(err)
	}
	clear(health)
	e.checkAI(ctx, ctl, health)
	if health[openai] == nil || health[openai].pool.route.current != "openai" || len(health[openai].pool.history["openai"]) != 0 {
		t.Fatal("failed to restore verified provisional node without scoring the HTTP rejection")
	}
	request(47899, origin.URL, "openai")
	t.Log("anonymous rejection: rechecked previous live exit without claiming API success")
	close(nodes["openai"].resume)
	if rest, err := io.ReadAll(learnResp.Body); err != nil || string(rest) != "z" {
		t.Fatal("learning interrupted the stream")
	}
	t.Log("automatic target: bootstrap, actual connection metadata, relay probe and uninterrupted stream verified")
	clock = clock.Add(6 * time.Minute)
	if err := ctl.Select(openai+aiGeoAuto, "REJECT"); err != nil {
		t.Fatal(err)
	}
	e.checkAI(ctx, ctl, health)
	if h := health[openai]; h == nil || !h.pool.route.bootstrap || h.pool.route.current != "openai" {
		t.Fatal("idle pin did not recover through fresh neutral verification")
	}
	request(47899, origin.URL, "openai")
	t.Log("idle pin: restored automatic routing after six minutes without learning traffic")
	if edge != nil {
		edge.resume(t, "switched")
		edge.checkpoint(t, "after-switch")
		if err := cmd.Process.Kill(); err != nil {
			t.Fatal(err)
		}
		// Windows termination is asynchronous. Don't start the offline probes
		// until the test core has exited and released the mixed listener.
		cmd.Wait()
		edge.resume(t, "offline")
		edge.checkpoint(t, "offline-checked")
		edge.finish(t)
	}
}
