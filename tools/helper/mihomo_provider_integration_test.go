//go:build mihomo_integration

package main

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const mihomoConflictMarker = "RM-RouteMind-ProviderConflict-rm-heavy"

type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.String()
}

func freeLoopbackPort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	if err := ln.Close(); err != nil {
		t.Fatal(err)
	}
	return port
}

func freeLoopbackUDPPort(t *testing.T) int {
	t.Helper()
	conn, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := conn.LocalAddr().(*net.UDPAddr).Port
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}
	return port
}

// The integration test must never fall through to public DNS. Mihomo only sees
// local test names, and this tiny DNS stub maps every A query to loopback.
func loopbackDNSAnswer(query []byte) []byte {
	if len(query) < 12 || binary.BigEndian.Uint16(query[4:6]) != 1 {
		return nil
	}
	i := 12
	for {
		if i >= len(query) {
			return nil
		}
		label := int(query[i])
		switch {
		case label == 0:
			i++
		case label&0xc0 == 0xc0:
			if i+1 >= len(query) {
				return nil
			}
			i += 2
		default:
			if label > 63 || i+1+label > len(query) {
				return nil
			}
			i += 1 + label
			continue
		}
		break
	}
	if i+4 > len(query) {
		return nil
	}
	qtype := binary.BigEndian.Uint16(query[i : i+2])
	questionEnd := i + 4
	response := append([]byte(nil), query[:questionEnd]...)
	flags := binary.BigEndian.Uint16(query[2:4]) | 0x8000 | 0x0080 // QR, RA
	flags &^= 0x0200                                               // not truncated
	binary.BigEndian.PutUint16(response[2:4], flags)
	binary.BigEndian.PutUint16(response[6:8], 0)
	binary.BigEndian.PutUint16(response[8:10], 0)
	binary.BigEndian.PutUint16(response[10:12], 0)
	if qtype != 1 { // AAAA and other queries return NOERROR with no answers.
		return response
	}
	response = append(response,
		0xc0, 0x0c, // name pointer to the question
		0x00, 0x01, // type A
		0x00, 0x01, // class IN
		0x00, 0x00, 0x00, 0x3c, // TTL 60s
		0x00, 0x04, // address length
		127, 0, 0, 1,
	)
	binary.BigEndian.PutUint16(response[6:8], 1)
	return response
}

func startLoopbackDNS(t *testing.T) string {
	t.Helper()
	conn, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	go func() {
		buf := make([]byte, 1500)
		for {
			n, addr, err := conn.ReadFrom(buf)
			if err != nil {
				return
			}
			response := loopbackDNSAnswer(buf[:n])
			if len(response) != 0 {
				_, _ = conn.WriteTo(response, addr)
			}
		}
	}()
	return conn.LocalAddr().String()
}

func waitForHTTP(t *testing.T, client *http.Client, target string, timeout time.Duration) bool {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		resp, err := client.Get(target)
		if err == nil {
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode >= 200 && resp.StatusCode < 300 {
				return true
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	return false
}

func requireLoopbackHTTPURL(t *testing.T, target *url.URL) {
	t.Helper()
	ip := net.ParseIP(target.Hostname())
	if ip == nil || !ip.IsLoopback() {
		t.Fatalf("test HTTP endpoint %q is not a loopback IP", target)
	}
}

func requestViaMihomo(proxyAddr, targetHost string, targetPort int) (int, string, error) {
	proxyURL := &url.URL{Scheme: "http", Host: proxyAddr}
	transport := &http.Transport{Proxy: http.ProxyURL(proxyURL), DisableKeepAlives: true}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: 3 * time.Second}
	target := fmt.Sprintf("http://%s:%d/check", targetHost, targetPort)
	resp, err := client.Get(target)
	if err != nil {
		return 0, "", err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1024))
	if err != nil {
		return resp.StatusCode, string(body), err
	}
	return resp.StatusCode, string(body), nil
}

func waitForProxyPresence(t *testing.T, ctl *Ctl, name string, wantPresent bool, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	var lastErr error
	var lastPresent bool
	for time.Now().Before(deadline) {
		proxies, err := ctl.BaseProxies()
		if err != nil {
			lastErr = err
		} else {
			_, lastPresent = proxies[name]
			if lastPresent == wantPresent {
				return
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("controller proxy %q presence=%v, want %v (last error: %v)", name, lastPresent, wantPresent, lastErr)
}

func mihomoRuleProviderCount(ctl *Ctl, name string) (int, error) {
	type ruleProvider struct {
		Name      string `json:"name"`
		RuleCount *int   `json:"ruleCount"`
	}
	var response struct {
		Providers map[string]ruleProvider `json:"providers"`
	}
	if err := ctl.do("GET", "/providers/rules", nil, &response); err != nil {
		return 0, err
	}
	provider := response.Providers[name]
	if provider.RuleCount == nil {
		return 0, fmt.Errorf("Mihomo omitted ruleCount for provider %q", name)
	}
	if provider.Name != "" && provider.Name != name {
		return 0, fmt.Errorf("Mihomo returned provider %q while querying %q", provider.Name, name)
	}
	return *provider.RuleCount, nil
}

func TestLoopbackDNSAnswer(t *testing.T) {
	query := make([]byte, 12)
	binary.BigEndian.PutUint16(query[0:2], 0x1234)
	binary.BigEndian.PutUint16(query[2:4], 0x0100) // recursion desired
	binary.BigEndian.PutUint16(query[4:6], 1)
	query = append(query, 5, 'r', 'o', 'u', 't', 'e', 4, 't', 'e', 's', 't', 0, 0, 1, 0, 1)
	answer := loopbackDNSAnswer(query)
	if len(answer) < len(query)+16 || binary.BigEndian.Uint16(answer[0:2]) != 0x1234 || binary.BigEndian.Uint16(answer[6:8]) != 1 {
		t.Fatalf("invalid DNS A response: %v", answer)
	}
	if got := answer[len(answer)-4:]; !bytes.Equal(got, []byte{127, 0, 0, 1}) {
		t.Fatalf("DNS A answer = %v, want loopback", got)
	}

	binary.BigEndian.PutUint16(query[len(query)-4:len(query)-2], 28) // AAAA
	answer = loopbackDNSAnswer(query)
	if binary.BigEndian.Uint16(answer[6:8]) != 0 {
		t.Fatalf("DNS AAAA response should have no answer: %v", answer)
	}
}

// Run explicitly with:
// MIHOMO_BIN=/path/to/mihomo go test -count=1 -tags=mihomo_integration -run '^TestMihomoDynamicRuleProviderRefresh$' .
// It uses only loopback services and fails, rather than skips, when MIHOMO_BIN is unset.
func TestMihomoDynamicRuleProviderRefresh(t *testing.T) {
	binary := strings.TrimSpace(os.Getenv("MIHOMO_BIN"))
	if binary == "" {
		t.Fatal("MIHOMO_BIN is required; this tagged test must run against a real Mihomo binary")
	}
	resolved, err := exec.LookPath(binary)
	if err != nil {
		t.Fatalf("resolve MIHOMO_BIN: %v", err)
	}

	var originHits atomic.Int32
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		originHits.Add(1)
		_, _ = io.WriteString(w, "local-origin-ok")
	}))
	defer origin.Close()
	originURL, err := url.Parse(origin.URL)
	if err != nil {
		t.Fatal(err)
	}
	requireLoopbackHTTPURL(t, originURL)
	originPort, err := strconv.Atoi(originURL.Port())
	if err != nil {
		t.Fatal(err)
	}

	var ruleBody atomic.Value
	ruleBody.Store("+.example.test\n")
	var recoveryRuleBody atomic.Value
	recoveryRuleBody.Store("+.example.test\n")
	var providerFetches atomic.Int32
	var recoveryFetches atomic.Int32
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body string
		switch r.URL.Path {
		case "/heavy.txt":
			body = ruleBody.Load().(string)
		case "/recovery.txt":
			recoveryFetches.Add(1)
			body = recoveryRuleBody.Load().(string)
		default:
			http.NotFound(w, r)
			return
		}
		providerFetches.Add(1)
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = io.WriteString(w, body)
	}))
	defer provider.Close()
	providerURL, err := url.Parse(provider.URL)
	if err != nil {
		t.Fatal(err)
	}
	requireLoopbackHTTPURL(t, providerURL)

	workDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(workDir, "ruleset"), 0o755); err != nil {
		t.Fatal(err)
	}
	mixedPort := freeLoopbackPort(t)
	controllerPort := freeLoopbackPort(t)
	for controllerPort == mixedPort {
		controllerPort = freeLoopbackPort(t)
	}
	dnsAddr := startLoopbackDNS(t)
	dnsListenPort := freeLoopbackUDPPort(t)
	providerPath := filepath.ToSlash(filepath.Join(workDir, "ruleset", "rm-heavy.txt"))
	recoveryPath := filepath.ToSlash(filepath.Join(workDir, "ruleset", "rm-heavy-recovery.txt"))
	config := fmt.Sprintf(`mixed-port: %d
allow-lan: false
bind-address: 127.0.0.1
mode: rule
log-level: info
external-controller: 127.0.0.1:%d
ipv6: false
dns:
  enable: true
  listen: 127.0.0.1:%d
  ipv6: false
  enhanced-mode: redir-host
  nameserver:
    - %q
rule-providers:
  rm-heavy:
    type: http
    behavior: domain
    format: text
    url: %q
    path: %q
    interval: 86400
    proxy: DIRECT
proxy-groups:
  - name: RM-覆写版本-%d
    type: select
    proxies: [DIRECT]
    hidden: true
  - name: %s
    type: select
    proxies: [DIRECT]
    hidden: true
rules:
  - RULE-SET,rm-heavy,DIRECT
  - MATCH,REJECT
`, mixedPort, controllerPort, dnsListenPort, dnsAddr, provider.URL+"/heavy.txt", providerPath, OverrideVersion, mihomoConflictMarker)
	configPath := filepath.Join(workDir, "config.yaml")
	if err := os.WriteFile(configPath, []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}

	cmd := exec.Command(resolved, "-d", workDir, "-f", configPath)
	cmd.Dir = workDir
	logs := &lockedBuffer{}
	cmd.Stdout, cmd.Stderr = logs, logs
	if err := cmd.Start(); err != nil {
		t.Fatalf("start Mihomo: %v", err)
	}
	wait := make(chan error, 1)
	go func() { wait <- cmd.Wait() }()
	stopped := false
	stopMihomo := func() {
		if stopped {
			return
		}
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
		<-wait
		stopped = true
	}
	t.Cleanup(stopMihomo)

	apiURL := fmt.Sprintf("http://127.0.0.1:%d/version", controllerPort)
	if !waitForHTTP(t, &http.Client{Timeout: 500 * time.Millisecond}, apiURL, 20*time.Second) {
		stopMihomo()
		t.Fatalf("Mihomo controller did not become ready; logs:\n%s", logs.String())
	}
	ctl := newHTTPCtl(fmt.Sprintf("http://127.0.0.1:%d", controllerPort), "")
	version, err := ctl.Version()
	if err != nil {
		t.Fatalf("GET /version: %v", err)
	}
	t.Logf("Mihomo version: %s", version)
	px, err := ctl.BaseProxies()
	if err != nil {
		t.Fatalf("GET /proxies: %v", err)
	}
	if _, ok := px[mihomoConflictMarker]; !ok {
		t.Fatalf("hidden marker %q is absent from GET /proxies; groups=%v", mihomoConflictMarker, mapKeys(px))
	}
	if got := overrideVersionIn(px); got < OverrideVersion {
		t.Fatalf("conflict-aware override version is %d, need at least %d", got, OverrideVersion)
	}

	proxyAddr := fmt.Sprintf("127.0.0.1:%d", mixedPort)
	deadline := time.Now().Add(20 * time.Second)
	reachedOrigin := false
	var lastResult string
	for time.Now().Before(deadline) {
		status, body, requestErr := requestViaMihomo(proxyAddr, "route-test.example.test", originPort)
		if requestErr != nil {
			lastResult = "error=" + requestErr.Error()
		} else {
			lastResult = fmt.Sprintf("status=%d body=%q", status, body)
			if status == http.StatusOK && body == "local-origin-ok" {
				reachedOrigin = true
				break
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	if !reachedOrigin || originHits.Load() == 0 {
		stopMihomo()
		t.Fatalf("provider rule did not successfully route a new connection to the loopback origin (last=%s hits=%d); logs:\n%s", lastResult, originHits.Load(), logs.String())
	}
	if providerFetches.Load() == 0 {
		stopMihomo()
		t.Fatalf("Mihomo did not fetch the loopback rule provider; logs:\n%s", logs.String())
	}

	// Exercise the helper's real controller path while the hidden marker is live.
	helper := NewHeavy(DefaultHeavyConfig(), t.TempDir(), ctl, t.Logf)
	mockBoundRules(t, helper) // This fixture serves the provider on its own loopback listener.
	helper.pending[RuleSetHeavy] = true
	fetchesBeforeNotify := providerFetches.Load()
	if helper.notify() {
		t.Fatal("a refresh blocked by a visible conflict marker must not report full success")
	}
	if !helper.pending[RuleSetHeavy] || providerFetches.Load() != fetchesBeforeNotify {
		t.Fatalf("conflict marker did not suppress provider refresh: pending=%v fetches=%d before=%d", helper.pending, providerFetches.Load(), fetchesBeforeNotify)
	}

	// Reload a temporary conflict-free config through Mihomo's real controller.
	// Use a fresh provider path/URL so the reload cannot reuse the first file's cache.
	markerConfig := fmt.Sprintf("  - name: %s\n    type: select\n    proxies: [DIRECT]\n    hidden: true\n", mihomoConflictMarker)
	if strings.Count(config, markerConfig) != 1 || strings.Count(config, provider.URL+"/heavy.txt") != 1 || strings.Count(config, providerPath) != 1 {
		t.Fatal("could not safely derive the temporary conflict-free test config")
	}
	conflictFreeConfig := strings.Replace(config, markerConfig, "", 1)
	conflictFreeConfig = strings.Replace(conflictFreeConfig, provider.URL+"/heavy.txt", provider.URL+"/recovery.txt", 1)
	conflictFreeConfig = strings.Replace(conflictFreeConfig, providerPath, recoveryPath, 1)
	if err := ctl.do("PUT", "/configs?force=true", map[string]string{"payload": conflictFreeConfig}, nil); err != nil {
		t.Fatalf("reload conflict-free temporary config: %v", err)
	}
	waitForProxyPresence(t, ctl, mihomoConflictMarker, false, 10*time.Second)

	// Confirm the reloaded provider is live, then change its body and let the
	// helper's normal conflict-recheck path trigger the recovery refresh.
	recoveryDeadline := time.Now().Add(10 * time.Second)
	recoveryReady := false
	var recoveryCountErr error
	for time.Now().Before(recoveryDeadline) {
		count, countErr := mihomoRuleProviderCount(ctl, RuleSetHeavy)
		if countErr == nil && count == 1 && recoveryFetches.Load() > 0 {
			recoveryReady = true
			break
		}
		if countErr != nil {
			recoveryCountErr = countErr
		}
		time.Sleep(100 * time.Millisecond)
	}
	if !recoveryReady {
		t.Fatalf("conflict-free config did not load the fresh loopback provider (fetches=%d err=%v); logs:\n%s", recoveryFetches.Load(), recoveryCountErr, logs.String())
	}
	recoveryRuleBody.Store("+.example.test\n+.secondary.example.test\n")
	// The helper rechecks idle conflict state on its 30-second cache interval.
	// Advance only that local timestamp so the real-controller test stays fast.
	helper.mu.Lock()
	helper.providerCheckAt = helper.providerCheckAt.Add(-31 * time.Second)
	helper.mu.Unlock()
	fetchesBeforeRecovery := recoveryFetches.Load()
	if !helper.notify() {
		t.Fatal("helper failed to refresh the provider after the conflict marker disappeared")
	}
	if recoveryFetches.Load() <= fetchesBeforeRecovery {
		t.Fatalf("helper did not fetch the local list after conflict resolution: fetches=%d before=%d", recoveryFetches.Load(), fetchesBeforeRecovery)
	}
	countDeadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(countDeadline) {
		count, countErr := mihomoRuleProviderCount(ctl, RuleSetHeavy)
		if countErr == nil && count == 2 {
			break
		}
		if countErr != nil {
			recoveryCountErr = countErr
		}
		time.Sleep(100 * time.Millisecond)
	}
	count, err := mihomoRuleProviderCount(ctl, RuleSetHeavy)
	if err != nil || count != 2 {
		t.Fatalf("provider did not refresh to the recovery list (count=%d err=%v); logs:\n%s", count, err, logs.String())
	}
	if helper.pending[RuleSetHeavy] {
		t.Fatal("helper kept the provider pending after a successful recovery refresh")
	}

	// Directly exercise Mihomo's refresh endpoint: removing the member must make
	// the next new connection fall through to MATCH,REJECT.
	recoveryRuleBody.Store("")
	fetchesBeforeRefresh := providerFetches.Load()
	if err := ctl.RefreshRuleProvider(RuleSetHeavy); err != nil {
		t.Fatalf("PUT /providers/rules/%s: %v", RuleSetHeavy, err)
	}
	fetchDeadline := time.Now().Add(10 * time.Second)
	for providerFetches.Load() <= fetchesBeforeRefresh && time.Now().Before(fetchDeadline) {
		time.Sleep(50 * time.Millisecond)
	}
	if providerFetches.Load() <= fetchesBeforeRefresh {
		t.Fatalf("Mihomo refresh did not fetch the updated list; logs:\n%s", logs.String())
	}

	// Confirm Mihomo parsed the refreshed empty body; do not treat arbitrary
	// request failures or non-200 responses as proof that the rule blocked it.
	ruleCount := -1
	var lastCountErr error
	countDeadline = time.Now().Add(10 * time.Second)
	for time.Now().Before(countDeadline) {
		count, countErr := mihomoRuleProviderCount(ctl, RuleSetHeavy)
		if countErr == nil {
			ruleCount = count
			if count == 0 {
				break
			}
		} else {
			lastCountErr = countErr
		}
		time.Sleep(100 * time.Millisecond)
	}
	if ruleCount != 0 {
		t.Fatalf("Mihomo did not expose an empty rule provider after refresh (count=%d err=%v); logs:\n%s", ruleCount, lastCountErr, logs.String())
	}

	logsBeforeReject := logs.String()
	hitsBeforeReject := originHits.Load()
	status, body, requestErr := requestViaMihomo(proxyAddr, "route-test.example.test", originPort)
	if requestErr != nil {
		t.Fatalf("new connection after empty-list refresh returned a transport error, not an observed MATCH,REJECT response: %v; logs:\n%s", requestErr, logs.String())
	}
	if status != http.StatusBadGateway {
		t.Fatalf("after empty-list refresh, new connection status=%d body=%q; want Mihomo's 502 response for MATCH,REJECT; logs:\n%s", status, body, logs.String())
	}
	if originHits.Load() != hitsBeforeReject {
		t.Fatalf("after empty-list refresh, request reached the local origin: hits before=%d after=%d", hitsBeforeReject, originHits.Load())
	}
	logsAfterReject := logs.String()
	logsSinceReject := strings.TrimPrefix(logsAfterReject, logsBeforeReject)
	if !strings.Contains(strings.ToLower(logsSinceReject), "match match using reject") {
		t.Fatalf("Mihomo did not log the expected MATCH,REJECT rule result for the post-refresh request; logs:\n%s", logsAfterReject)
	}
	stopMihomo()
}

func mapKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	return keys
}
