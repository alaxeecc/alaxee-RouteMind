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
	status atomic.Int32 // zero closes the tunnel to simulate a transport failure
	probes atomic.Int32
	hits   atomic.Int32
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
	code := int32(200)
	if req.Method == "HEAD" && req.URL.Path == "/probe" {
		n.probes.Add(1)
		code = n.status.Load()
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
		n := &magpieNode{name: name, tls: &tls.Config{Certificates: origin.TLS.Certificates}}
		n.status.Store(204)
		srv := httptest.NewServer(n)
		defer srv.Close()
		nodes[name] = n
		ports[name] = srv.Listener.Addr().(*net.TCPAddr).Port
	}
	input, err := json.Marshal(map[string]any{"nodes": ports, "cert": string(cert), "script": magpieJS})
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
	panel := func(state string) {
		t.Helper()
		p := exec.CommandContext(ctx, "python", "-X", "utf8", "-m", "tools.helper.e2e.magpie_panel", pipe, strconv.Itoa(cmd.Process.Pid), state)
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
		t.Logf("Proxy ordinary and smart PAC agree on mixed port %d; manual rules preserved", port)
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
	for slot, name := range map[string]string{claude + "-主": "primary", claude + "-备": "backup", openai + "-主": "openai"} {
		if err := ctl.Select(slot, name); err != nil {
			t.Fatal(err)
		}
	}
	panel("主")
	request(47898, origin.URL, "primary")
	request(47899, origin.URL, "openai")
	t.Log("dual listeners, initial REJECT, independent exits and original rules OK")

	// Keep the same browser and extension session across the actual switch.
	var edge *edgeSession
	if os.Getenv("GITHUB_ACTIONS") == "true" {
		edge = startEdge(t, ctx, src, browserPort, origin.TLS)
		defer edge.close()
		edge.checkpoint(t, "before-switch")
	}

	old := aiTargets
	defer func() { aiTargets = old }()
	aiTargets = map[string]string{claude: origin.URL + "/probe", openai: origin.URL + "/probe"}
	e := testEngine(t, time.Now())
	e.logf = t.Logf
	e.setController(ctl)
	health := map[string]*aiHealth{}
	primary, backup := nodes["primary"], nodes["backup"]
	round := func(status int32, fails int, switched bool) {
		t.Helper()
		primary.status.Store(status)
		before := primary.probes.Load()
		e.checkAI(ctx, ctl, health)
		px, err := ctl.aiSnapshot()
		if err != nil {
			t.Fatal(err)
		}
		if primary.probes.Load() != before+1 || health[openai] == nil || health[openai].fails != 0 || px[openai].Now != openai+"-主" {
			t.Fatalf("probe missing or OpenAI affected: Claude=%+v OpenAI=%+v", px[claude], px[openai])
		}
		if switched {
			if px[claude].Now != claude+"-备" || health[claude] != nil {
				t.Fatalf("expected failover, got %+v", px[claude])
			}
		} else if h := health[claude]; h == nil || h.fails != fails || px[claude].Now != claude+"-主" {
			t.Fatalf("status %d: expected primary, streak %d; got %+v, %+v", status, fails, h, px[claude])
		}
	}
	for _, status := range []int32{401, 403, 429} {
		round(0, 1, false)
		round(0, 2, false)
		round(status, 0, false)
	}
	if backup.probes.Load() != 0 {
		t.Fatal("HTTP responses must not trigger backup checks")
	}
	t.Log("401/403/429 each broke a two-failure streak")
	backup.status.Store(403)
	round(0, 1, false)
	round(0, 2, false)
	round(0, 3, false)
	if backup.probes.Load() != 1 {
		t.Fatal("expected one rejected backup check")
	}
	round(204, 0, false)
	backup.status.Store(404)
	round(0, 1, false)
	round(0, 2, false)
	round(0, 0, true)
	if backup.probes.Load() != 2 {
		t.Fatal("backup not rechecked before switching")
	}
	panel("备")
	request(47898, origin.URL, "backup")
	request(47899, origin.URL, "openai")
	ordinary()
	t.Log("unhealthy backup blocked; third failure switched only Claude to file-provider backup")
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
