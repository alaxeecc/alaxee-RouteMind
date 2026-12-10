package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func localFixture() ([]byte, controlledFixture) {
	body := bytes.Repeat([]byte("synthetic only"), 8192)
	return body, controlledFixture{Target: "local-synthetic", Bytes: int64(len(body)), Digest: sha256.Sum256(body)}
}

func TestLocalProbeCompleteButNeverTrustedForSelection(t *testing.T) {
	body, fixture := localFixture()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Accept-Encoding") != "identity" || !strings.Contains(r.Header.Get("Cache-Control"), "no-store") {
			t.Error("missing request guard")
		}
		_, _ = w.Write(body)
	}))
	defer srv.Close()
	trial, err := localProbe(context.Background(), localProbeSpec{URL: srv.URL, Fixture: fixture, Timeout: time.Second * 3})
	if err != nil || trial.Censored || trial.Digest != fixture.Digest || trial.Bytes != fixture.Bytes {
		t.Fatalf("trial %+v %v", trial, err)
	}
	if trial.VerifiedRoute || trial.QuietVerified || !trial.Cached {
		t.Fatal("real route, network quiet and cache are unknown")
	}
	// 本机结果即使被错误地附加了节点和上下文，仍不得用于比较。
	trials := []controlledTrial{trial, trial, trial, trial}
	for i := range trials {
		trials[i].Context = "test"
		if i == 0 || i == 3 {
			trials[i].Node = "a"
		} else {
			trials[i].Node = "b"
		}
	}
	if _, err := compareControlled(trials, fixture, time.Now()); err == nil {
		t.Fatal("unknown evidence must not compare")
	}
}

func TestLocalProbeRejectsInvalidResponses(t *testing.T) {
	body, fixture := localFixture()
	var followed atomic.Int32
	tests := []struct {
		name    string
		handler http.HandlerFunc
	}{
		{"bad status", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(502) }},
		{"redirect", func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/other" {
				followed.Add(1)
				_, _ = w.Write(body)
				return
			}
			http.Redirect(w, r, "/other", http.StatusFound)
		}},
		{"wrong content", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(bytes.Repeat([]byte{'x'}, len(body))) }},
		{"truncated", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(body[:len(body)-1]) }},
		{"oversized", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(append(append([]byte{}, body...), 1)) }},
		{"compressed", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Encoding", "gzip")
			_, _ = w.Write(body)
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := httptest.NewServer(tt.handler)
			defer srv.Close()
			trial, err := localProbe(context.Background(), localProbeSpec{URL: srv.URL, Fixture: fixture, Timeout: 3 * time.Second})
			if err == nil || !trial.Censored {
				t.Fatalf("invalid response accepted: %+v %v", trial, err)
			}
		})
	}
	if followed.Load() != 0 {
		t.Fatal("redirect followed")
	}
}

func TestLocalProbeRejectsExternalURLAndSecretsBeforeRequest(t *testing.T) {
	body, fixture := localFixture()
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { hits.Add(1); _, _ = w.Write(body) }))
	defer srv.Close()
	for _, target := range []string{"http://example.invalid:80/x", "http://localhost:1234/x", "https://127.0.0.1:1234/x", srv.URL + "?secret=x", srv.URL + "#x", strings.Replace(srv.URL, "http://", "http://u:p@", 1)} {
		if _, err := localProbe(context.Background(), localProbeSpec{URL: target, Fixture: fixture, Timeout: time.Second}); err == nil {
			t.Fatalf("should reject %q", target)
		}
	}
	if hits.Load() != 0 {
		t.Fatal("request sent before validation")
	}
}

func TestLocalProbeCancellationAndLimits(t *testing.T) {
	body, fixture := localFixture()
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Length", fmt.Sprint(len(body)))
		_, _ = w.Write(body[:1])
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		<-r.Context().Done()
	}))
	defer srv.Close()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := localProbe(ctx, localProbeSpec{URL: srv.URL, Fixture: fixture, Timeout: time.Second}); err == nil {
		t.Fatal("cancelled context")
	}
	if hits.Load() != 0 {
		t.Fatal("cancelled request was sent")
	}
	if _, err := localProbe(context.Background(), localProbeSpec{URL: srv.URL, Fixture: fixture, Timeout: 30 * time.Millisecond}); err == nil {
		t.Fatal("stalled response")
	}
	bad := fixture
	bad.Bytes = comparisonMaxBytes + 1
	if _, err := localProbe(context.Background(), localProbeSpec{URL: srv.URL, Fixture: bad, Timeout: time.Second}); err == nil {
		t.Fatal("excessive fixture")
	}
	if hits.Load() != 1 {
		t.Fatalf("unexpected request count: %d", hits.Load())
	}
}

func TestLocalProbeABBAEndToEndStillRequiresTrust(t *testing.T) {
	body, fixture := localFixture()
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		_, _ = w.Write(body)
	}))
	defer srv.Close()
	order, err := controlledOrder("synthetic-a", "synthetic-b", false)
	if err != nil {
		t.Fatal(err)
	}
	var trials []controlledTrial
	for _, node := range order {
		trial, err := localProbe(context.Background(), localProbeSpec{URL: srv.URL, Fixture: fixture, Timeout: 3 * time.Second})
		if err != nil {
			t.Fatal(err)
		}
		trial.Node, trial.Context = node, "synthetic-test"
		trials = append(trials, trial)
	}
	if calls.Load() != 4 {
		t.Fatalf("expected four local requests, got %d", calls.Load())
	}
	for i, trial := range trials {
		if trial.Bytes != fixture.Bytes || trial.Censored || trial.Digest != fixture.Digest {
			t.Fatalf("invalid sample %d", i)
		}
		if i > 0 && trial.Start.Before(trials[i-1].End) {
			t.Fatal("local requests overlap")
		}
	}
	if _, err := compareControlled(trials, fixture, time.Now()); err == nil {
		t.Fatal("unknown route and cache must block comparison")
	}
	// 即便其它证据从合成测试中获得，每个缺失的可信条件都必须单独拒绝。
	baseline, trustedFixture, now := testControlledTrials()
	for _, missing := range []string{"route", "quiet", "cache"} {
		copyTrials := append([]controlledTrial(nil), baseline...)
		switch missing {
		case "route":
			copyTrials[1].VerifiedRoute = false
		case "quiet":
			copyTrials[1].QuietVerified = false
		case "cache":
			copyTrials[1].Cached = true
		}
		if _, err := compareControlled(copyTrials, trustedFixture, now); err == nil {
			t.Fatalf("missing %s accepted", missing)
		}
	}
}

func TestLocalProbeChunkedExcessReadIsBounded(t *testing.T) {
	body, fixture := localFixture()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		// 先发头使长度未知；之后写超过限制的数据。
		w.WriteHeader(http.StatusOK)
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		_, _ = w.Write(body)
		_, _ = w.Write(bytes.Repeat([]byte{'x'}, 16<<10))
	}))
	defer srv.Close()
	trial, err := localProbe(context.Background(), localProbeSpec{URL: srv.URL, Fixture: fixture, Timeout: 3 * time.Second})
	if err == nil || !trial.Censored || trial.Bytes > fixture.Bytes+1 {
		t.Fatalf("chunked excess not bounded: %+v %v", trial, err)
	}
}
