package main

import (
	"bufio"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/base64"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strconv"
	"testing"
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
