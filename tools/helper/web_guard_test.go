package main

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"testing"
	"time"
)

func TestImageProtectionScopeAndExpiry(t *testing.T) {
	r := NewRacer(DefaultRaceConfig(), t.TempDir(), t.Logf, nil)
	now := time.Now()
	r.now = func() time.Time { return now }
	const host = "thumbnail.example.com"
	for i := 0; i < 15; i++ {
		r.noteImage(host, "tier", time.Second, 400*time.Millisecond)
	}
	if r.originalFirst(host, "tier") {
		t.Fatal("one burst dominated the vote")
	}
	for i := 0; i < 2; i++ {
		now = now.Add(10 * time.Second)
		r.noteImage(host, "tier", time.Second, 400*time.Millisecond)
	}
	if !r.originalFirst(host, "tier") || r.originalFirst(host, "other") || r.originalFirst("original.example.com", "tier") {
		t.Fatal("decision not isolated to host and node")
	}
	now = now.Add(31 * time.Minute)
	if r.originalFirst(host, "tier") {
		t.Fatal("temporary preference never expired")
	}
}

func TestImageOriginalPathActuallyWins(t *testing.T) {
	smart := startEntrance(t, "smart", "ok", 5*time.Millisecond)
	tier := startEntrance(t, "tier", "ok", 80*time.Millisecond)
	r := NewRacer(DefaultRaceConfig(), t.TempDir(), t.Logf, func() []string { return []string{"tier"} })
	r.cfg.PathPorts = []int{smart.port, tier.port}
	r.cfg.HedgeMin = 40 * time.Millisecond
	const host = "thumbnail.example.com"
	r.images = map[string]imageTrial{host: {node: "tier", last: time.Now(), originalUntil: time.Now().Add(time.Minute)}}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	server, client := net.Pipe()
	defer client.Close()
	client.SetDeadline(time.Now().Add(3 * time.Second))
	go r.handle(ctx, server, true)
	fmt.Fprintf(client, "CONNECT %s:443 HTTP/1.1\r\nHost: %s:443\r\n\r\n", host, host)
	br := bufio.NewReader(client)
	if resp, err := http.ReadResponse(br, &http.Request{Method: "CONNECT"}); err != nil || resp.StatusCode != 200 {
		t.Fatal("CONNECT failed", err)
	}
	client.Write(fakeHello)
	buf := make([]byte, len("hello-from-smart"))
	if _, err := io.ReadFull(br, buf); err != nil || string(buf) != "hello-from-smart" {
		t.Fatalf("wrong selected path: %q %v", buf, err)
	}
}

func TestLargeTransferRetreat(t *testing.T) {
	for _, mode := range []string{"degraded", "paused", "multi", "fast", "gap", "idm", "ai"} {
		t.Run(mode, func(t *testing.T) {
			h := NewHeavy(DefaultHeavyConfig(), t.TempDir(), nil, t.Logf)
			now := time.Now()
			h.now = func() time.Time { return now }
			const host = "files.example.com"
			c := gconn("before", host, 800, 10000, now, "node", "SMART-NEXUS")
			c.Metadata.Network = "tcp"
			h.Observe([]ConnInfo{c})
			for i := 0; i < 5; i++ {
				now = now.Add(2 * time.Second)
				c.Download += 4 << 20
				h.Observe([]ConnInfo{c})
			}
			if len(h.List(ClassHeavy)) != 1 {
				t.Fatal("site was not promoted")
			}
			if mode == "gap" {
				h.observationGap()
			}
			c = gconn("after", host, 800, 10000, now, "tier", "RM-大流量1", "大流量优选")
			c.Metadata.Network = "tcp"
			if mode == "idm" {
				c.Metadata.Process = "IDMan.exe"
			}
			if mode == "ai" {
				c.Metadata.InboundName = "rm-magpie-openai"
			}
			for i := 0; i < 6; i++ {
				now = now.Add(2 * time.Second)
				switch mode {
				case "fast":
					c.Download += 3 << 20
				case "paused":
				default:
					c.Download += 512 << 10
				}
				rows := []ConnInfo{c}
				if mode == "multi" {
					other := c
					other.ID = "parallel"
					rows = append(rows, other)
				}
				h.Observe(rows)
			}
			if h.avoided(host, now) != (mode == "degraded") || len(h.toKill) != 0 || len(h.toBan) != 0 {
				t.Fatalf("unexpected action: avoided=%v kill=%v ban=%v", h.avoid, h.toKill, h.toBan)
			}
			if mode == "degraded" && (len(h.List()) != 0 || !h.pending[RuleSetHeavy] || h.avoided(host, now.Add(31*time.Minute))) {
				t.Fatal("failed to release tier temporarily")
			}
		})
	}
}

func TestExistingHeavyHostTrial(t *testing.T) {
	for _, mode := range []string{"better", "same", "no-traffic", "gap", "blocked"} {
		t.Run(mode, func(t *testing.T) {
			const host = "images.example.com"
			now := time.Now()
			h := NewHeavy(DefaultHeavyConfig(), t.TempDir(), nil, t.Logf)
			h.now = func() time.Time { return now }
			h.providerStateKnown = true
			h.providerDisabled[RuleSetHeavy] = mode == "blocked"
			h.sites[host] = &heavySite{Class: ClassHeavy, Last: now, Hits: 30}
			c := gconn("old", host, 700, 4096, now, "node", "大流量优选")
			c.Metadata.Network = "tcp"
			feed := func(bytes int64, n int) {
				for i := 0; i < n; i++ {
					now = now.Add(2 * time.Second)
					c.Download += bytes
					h.Observe([]ConnInfo{c})
				}
			}
			feed(512<<10, 6)
			if mode == "blocked" {
				if h.trial.host != "" || len(h.List(ClassHeavy)) != 1 {
					t.Fatal("trial despite provider conflict")
				}
				return
			}
			if h.trial.host != host || len(h.List(ClassHeavy)) != 0 || !h.pending[RuleSetHeavy] {
				t.Fatal("no temporary baseline trial")
			}
			h.pending[RuleSetHeavy] = false
			now = now.Add(time.Second)
			c = gconn("new", host, 700, 4096, now, "other", "SMART-NEXUS")
			c.Metadata.Network = "tcp"
			switch mode {
			case "better":
				feed(3<<20, 5)
			case "same":
				feed(512<<10, 5)
			case "no-traffic":
				now = now.Add(3 * time.Minute)
				h.Observe(nil)
			case "gap":
				h.observationGap()
			}
			if h.trial.host != "" || !h.pending[RuleSetHeavy] || h.avoided(host, now) != (mode == "better") || len(h.toKill) != 0 {
				t.Fatalf("incorrect trial result: %+v, %+v", h.trial, h.avoid)
			}
			if mode != "better" && len(h.List(ClassHeavy)) != 1 {
				t.Fatal("original tier not restored")
			}
		})
	}
}
