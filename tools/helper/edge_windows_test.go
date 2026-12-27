package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"image/png"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// Node drives one disposable Edge session. Only Go can switch the test core
// or stop it; newline checkpoints avoid racing browser requests against either.
type edgeSession struct {
	cmd    *exec.Cmd
	input  io.WriteCloser
	output *bufio.Scanner
}

func startEdge(t *testing.T, ctx context.Context, src string, mixed int, fixture *tls.Config) *edgeSession {
	t.Helper()
	// The original REJECT trap remains independent. Only explicitly expected
	// browser paths can reach this separate DIRECT server, even on retries.
	direct := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/favicon.ico" {
			w.WriteHeader(204)
			return
		}
		allowed := r.Host == "child.allowed.example" && (r.URL.Path == "/edge/normal-allow" ||
			r.URL.Path == "/edge/smart-allow" || r.URL.Path == "/edge/offline-allow")
		trial := r.Host == "learned.example" && r.URL.Path == "/edge/trial"
		if !allowed && !trial {
			t.Errorf("unexpected Edge DIRECT request: %s %s", r.Host, r.URL.Path)
			w.WriteHeader(403)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Connection", "close")
		w.Header().Set("Content-Type", "text/plain")
		fmt.Fprint(w, "direct:"+r.URL.Path)
	}))
	direct.TLS = &tls.Config{Certificates: fixture.Certificates}
	direct.StartTLS()
	t.Cleanup(direct.Close)
	// Trust only this loopback fixture's public key in the disposable browser.
	key := sha256.Sum256(direct.Certificate().RawSubjectPublicKeyInfo)
	port := direct.Listener.Addr().(*net.TCPAddr).Port
	cmd := exec.CommandContext(ctx, "node", "e2e/edge/run.mjs", src, t.TempDir(),
		strconv.Itoa(mixed), strconv.Itoa(port), base64.StdEncoding.EncodeToString(key[:]))
	cmd.Stderr = os.Stderr
	input, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	output, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	return &edgeSession{cmd: cmd, input: input, output: bufio.NewScanner(output)}
}

func (e *edgeSession) checkpoint(t *testing.T, want string) {
	t.Helper()
	if !e.output.Scan() || e.output.Text() != want {
		t.Fatalf("Edge: expected %q, got %q (%v)", want, e.output.Text(), e.output.Err())
	}
	t.Log("Edge + Mihomo:", want)
}

func (e *edgeSession) resume(t *testing.T, phase string) {
	t.Helper()
	if _, err := fmt.Fprintln(e.input, phase); err != nil {
		t.Fatal(err)
	}
}

func (e *edgeSession) finish(t *testing.T) {
	t.Helper()
	e.input.Close()
	if err := e.cmd.Wait(); err != nil {
		t.Fatal(err)
	}
}

func (e *edgeSession) close() {
	if e.cmd.ProcessState == nil {
		e.input.Close()
		e.cmd.Wait()
	}
}

func TestRouteMindOverrideLoadsInIsolatedMihomo(t *testing.T) {
	core := os.Getenv("RM_TEST_CORE")
	if core == "" {
		t.Skip("RM_TEST_CORE not configured")
	}
	core, err := filepath.Abs(core)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(core); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	controller, mixed, probe := reserveTCPPort(t), reserveTCPPort(t), reserveTCPPort(t)
	ctl := newHTTPCtl(fmt.Sprintf("http://127.0.0.1:%d", controller), "testsecret")

	// Query the real route while the request is open. A successful response
	// alone cannot distinguish a PROCESS-NAME hit from GEOSITE or MATCH.
	checkRoute := func(host, proc string) error {
		var lastErr error
		for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); time.Sleep(30 * time.Millisecond) {
			conns, err := ctl.Connections()
			if err != nil {
				lastErr = err
				continue
			}
			for _, c := range conns {
				if c.Metadata.Host != host {
					continue
				}
				if c.Rule == "ProcessName" && strings.EqualFold(c.RulePayload, proc) &&
					strings.EqualFold(c.Metadata.Process, proc) && slices.Equal(c.Chains, []string{"Alaxee-VPS-B", "SMART-NEXUS", "PROXY"}) {
					return nil
				}
				return fmt.Errorf("%s: process=%q rule=%s,%s chains=%v", host, c.Metadata.Process, c.Rule, c.RulePayload, c.Chains)
			}
			lastErr = fmt.Errorf("no active connection for %s", host)
		}
		return lastErr
	}

	healthTarget := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/health" {
			http.NotFound(w, r)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(healthTarget.Close)
	httpTarget := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host == "shell.example" {
			if err := checkRoute(r.Host, strings.TrimPrefix(r.URL.Path, "/")); err != nil {
				t.Error(err)
				http.Error(w, err.Error(), http.StatusBadGateway)
				return
			}
			_, _ = io.WriteString(w, "process-route")
			return
		}
		if r.Host != "sniff-http.example" || r.URL.Path != "/domain-restored" {
			http.NotFound(w, r)
			return
		}
		_, _ = io.WriteString(w, "http-domain-restored")
	}))
	t.Cleanup(httpTarget.Close)
	tlsTarget := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.TLS.ServerName != "example.com" || r.Host != "example.com" || r.URL.Path != "/sni-restored" {
			http.NotFound(w, r)
			return
		}
		_, _ = io.WriteString(w, "tls-sni-restored")
	}))
	t.Cleanup(tlsTarget.Close)
	media := mediaFixture(t, checkRoute)

	// The only possible upstreams are the test's own loopback listeners.
	upstreams := map[string]net.Addr{
		"sniff-http.example:80": httpTarget.Listener.Addr(),
		"example.com:443":       tlsTarget.Listener.Addr(),
		"shell.example:80":      httpTarget.Listener.Addr(),
		"192.0.2.10:80":         httpTarget.Listener.Addr(),
		"192.0.2.11:443":        media.Listener.Addr(),
		fmt.Sprintf("127.0.0.1:%d", healthTarget.Listener.Addr().(*net.TCPAddr).Port): healthTarget.Listener.Addr(),
	}
	httpProxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect {
			http.Error(w, "CONNECT required", http.StatusMethodNotAllowed)
			return
		}
		addr, ok := upstreams[r.Host]
		if !ok {
			http.Error(w, "unknown test destination: "+r.Host, http.StatusForbidden)
			return
		}
		upstream, err := net.DialTimeout("tcp", addr.String(), 3*time.Second)
		if err != nil {
			http.Error(w, "upstream unavailable", http.StatusBadGateway)
			return
		}
		client, rw, err := w.(http.Hijacker).Hijack()
		if err != nil {
			upstream.Close()
			return
		}
		_, _ = rw.WriteString("HTTP/1.1 200 Connection Established\r\n\r\n")
		_ = rw.Flush()
		go func() { _, _ = io.Copy(upstream, rw.Reader); _ = upstream.Close() }()
		_, _ = io.Copy(client, upstream)
		_ = client.Close()
		_ = upstream.Close()
	}))
	t.Cleanup(httpProxy.Close)

	port := func(s *httptest.Server) string { return strconv.Itoa(s.Listener.Addr().(*net.TCPAddr).Port) }
	nodePort := httpProxy.Listener.Addr().(*net.TCPAddr).Port
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "node", "e2e/gen.js", "override.js", dir,
		strconv.Itoa(mixed), strconv.Itoa(controller), strconv.Itoa(probe), strconv.Itoa(nodePort), port(healthTarget))
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("generate isolated config: %v\n%s", err, out)
	}
	process := exec.CommandContext(ctx, core, "-d", dir, "-f", filepath.Join(dir, "config.yaml"))
	process.Dir = dir
	process.Stdout = os.Stderr
	process.Stderr = os.Stderr
	if err := process.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { defer close(done); done <- process.Wait() }()
	t.Cleanup(func() { cancel(); <-done })
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := ctl.Version(); err == nil {
			break
		}
		select {
		case err := <-done:
			t.Fatalf("isolated Mihomo exited early: %v", err)
		case <-time.After(100 * time.Millisecond):
		}
	}
	if _, err := ctl.Version(); err != nil {
		t.Fatalf("isolated Mihomo did not start: %v", err)
	}
	// Smart Mihomo's /proxies response omits server/port. Verify the real
	// response shape and resolve endpoints from the generated config, which is
	// the same path used for IDM failure attribution.
	var rawProxies struct {
		Proxies map[string]map[string]json.RawMessage `json:"proxies"`
	}
	if err := ctl.do("GET", "/proxies", nil, &rawProxies); err != nil {
		t.Fatal(err)
	}
	rawNode, ok := rawProxies.Proxies["Alaxee-VPS-B"]
	if !ok {
		t.Fatal("isolated /proxies response is missing Alaxee-VPS-B")
	}
	for _, field := range []string{"server", "port"} {
		if _, ok := rawNode[field]; ok {
			t.Fatalf("real Smart /proxies unexpectedly exposes %s: %v", field, rawNode)
		}
	}
	ctl.configPath = func() string { return filepath.Join(dir, "config.yaml") }
	endpoints, err := ctl.NodeEndpoints()
	if err != nil {
		t.Fatal(err)
	}
	if ep := endpoints["Alaxee-VPS-B"]; ep.Server != "127.0.0.1" || ep.Port != nodePort {
		t.Fatalf("NodeEndpoints(Alaxee-VPS-B) = %+v, want 127.0.0.1:%d", ep, nodePort)
	}
	px, err := ctl.Proxies()
	if err != nil {
		t.Fatal(err)
	}
	if !overrideRevisionCurrent(px) || px["SMART-NEXUS"].Type != "Smart" || px["RM-下载池"].Type != "LoadBalance" {
		t.Fatalf("missing revision marker, Smart group or round-robin download pool: marker=%v smart=%v pool=%v", px["RM-覆写版本-26"], px["SMART-NEXUS"], px["RM-下载池"])
	}
	for _, name := range []string{"下载优选", "RM-第2名"} {
		if _, ok := px[name]; !ok {
			t.Fatalf("missing generated group %q", name)
		}
	}
	if err := ctl.Select("PROXY", "SMART-NEXUS"); err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(tlsTarget.Certificate())
	for _, tc := range []struct {
		name, host, path, want string
		port                   int
		roots                  *x509.CertPool
	}{
		{"HTTP Host recovers domain", "sniff-http.example", "/domain-restored", "http-domain-restored", 80, nil},
		{"TLS SNI recovers domain", "example.com", "/sni-restored", "tls-sni-restored", 443, roots},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := requestThroughSOCKS(mixed, tc.port, tc.host, tc.path, tc.roots)
			if err != nil || got != tc.want {
				t.Fatalf("got %q, err=%v; want %q", got, err, tc.want)
			}
		})
	}
	for _, shell := range []string{"powershell.exe", "pwsh.exe"} {
		t.Run(shell, func(t *testing.T) {
			command := fmt.Sprintf("$ErrorActionPreference='Stop'; $r=Invoke-WebRequest -UseBasicParsing -Proxy 'http://127.0.0.1:%d' -Uri 'http://shell.example/%s'; if($r.Content -ne 'process-route'){throw ('wrong response: '+$r.Content)}", mixed, shell)
			psCtx, stop := context.WithTimeout(ctx, 15*time.Second)
			defer stop()
			if out, err := exec.CommandContext(psCtx, shell, "-NoProfile", "-NonInteractive", "-Command", command).CombinedOutput(); err != nil {
				t.Fatalf("real PowerShell request failed: %v %s", err, out)
			}
		})
	}
	t.Run("Edge HTTPS page image video", func(t *testing.T) {
		if os.Getenv("RM_TEST_EDGE") != "1" {
			t.Skip("set RM_TEST_EDGE=1 after npm ci in e2e/edge")
		}
		key := sha256.Sum256(media.Certificate().RawSubjectPublicKeyInfo)
		out, err := exec.CommandContext(ctx, "node", "e2e/edge/media.mjs", strconv.Itoa(mixed), base64.StdEncoding.EncodeToString(key[:])).CombinedOutput()
		t.Logf("%s", out)
		if err != nil {
			t.Fatal(err)
		}
	})
}

func mediaFixture(t *testing.T, checkRoute func(string, string) error) *httptest.Server {
	t.Helper()
	var picture bytes.Buffer
	if err := png.Encode(&picture, image.NewRGBA(image.Rect(0, 0, 96, 64))); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var clip []byte
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host != "media.example" {
			http.NotFound(w, r)
			return
		}
		if err := checkRoute(r.Host, "msedge.exe"); err != nil {
			t.Error(err)
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		switch r.URL.Path {
		case "/":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			io.WriteString(w, `<!doctype html><title>RouteMind</title><img src="/image.png"><video muted playsinline></video>`)
		case "/image.png":
			w.Header().Set("Content-Type", "image/png")
			w.Write(picture.Bytes())
		case "/clip.webm":
			// Edge records a small synthetic clip; playback must fetch it over HTTPS.
			mu.Lock()
			defer mu.Unlock()
			if r.Method == "POST" {
				data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 2<<20))
				if err != nil || len(data) == 0 {
					http.Error(w, "invalid video", 400)
					return
				}
				clip = data
				w.WriteHeader(http.StatusCreated)
				return
			}
			w.Header().Set("Content-Type", "video/webm")
			http.ServeContent(w, r, "clip.webm", time.Time{}, bytes.NewReader(clip))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	return server
}

func requestThroughSOCKS(proxyPort, targetPort int, host, requestPath string, roots *x509.CertPool) (string, error) {
	conn, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", proxyPort), 3*time.Second)
	if err != nil {
		return "", err
	}
	defer conn.Close()
	if err := conn.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
		return "", err
	}
	if _, err := conn.Write([]byte{5, 1, 0}); err != nil {
		return "", err
	}
	var greeting [2]byte
	if _, err := io.ReadFull(conn, greeting[:]); err != nil {
		return "", err
	}
	if greeting != [2]byte{5, 0} {
		return "", fmt.Errorf("SOCKS greeting rejected: %v", greeting)
	}
	if _, err := conn.Write([]byte{5, 1, 0, 1, 127, 0, 0, 1, byte(targetPort >> 8), byte(targetPort)}); err != nil {
		return "", err
	}
	var reply [4]byte
	if _, err := io.ReadFull(conn, reply[:]); err != nil {
		return "", err
	}
	if reply[1] != 0 {
		return "", fmt.Errorf("SOCKS connect status %d", reply[1])
	}
	addrLen := 4
	switch reply[3] {
	case 1:
		addrLen = 4
	case 3:
		var size [1]byte
		if _, err := io.ReadFull(conn, size[:]); err != nil {
			return "", err
		}
		addrLen = int(size[0])
	case 4:
		addrLen = 16
	default:
		return "", fmt.Errorf("unknown SOCKS address type %d", reply[3])
	}
	if _, err := io.CopyN(io.Discard, conn, int64(addrLen+2)); err != nil {
		return "", err
	}
	var stream net.Conn = conn
	if roots != nil {
		tlsConn := tls.Client(conn, &tls.Config{ServerName: host, RootCAs: roots})
		if err := tlsConn.Handshake(); err != nil {
			return "", err
		}
		stream = tlsConn
	}
	if _, err := fmt.Fprintf(stream, "GET %s HTTP/1.1\r\nHost: %s\r\nConnection: close\r\n\r\n", requestPath, host); err != nil {
		return "", err
	}
	response, err := http.ReadResponse(bufio.NewReader(stream), &http.Request{Method: http.MethodGet})
	if err != nil {
		return "", err
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		return "", err
	}
	if response.StatusCode != http.StatusOK {
		return string(body), fmt.Errorf("HTTP %d", response.StatusCode)
	}
	return string(body), nil
}

func reserveTCPPort(t *testing.T) int {
	t.Helper()
	for attempt := 0; attempt < 100; attempt++ {
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		port := listener.Addr().(*net.TCPAddr).Port
		packet, err := net.ListenPacket("udp", fmt.Sprintf("127.0.0.1:%d", port))
		_ = listener.Close()
		if err != nil {
			// Windows can reserve/exclude UDP ports independently. Mihomo's
			// mixed listener needs the same port available for both protocols.
			continue
		}
		_ = packet.Close()
		return port
	}
	t.Fatal("could not reserve a loopback port available for TCP and UDP")
	return 0
}
