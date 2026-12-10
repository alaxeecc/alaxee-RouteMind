package main

import (
	"testing"
	"time"
)

func routeFixture() (routeExpectation, routeSnapshot, routeSnapshot) {
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	w := routeExpectation{Host: "fixture.example", Inbound: "rm-probe", Node: "test-node", ProbeGroup: "RM-测速", SourceIP: "127.0.0.1", SourcePort: 32101, Start: start, End: start.Add(5 * time.Second)}
	c := routeObservation{ID: "synthetic", Host: w.Host, Inbound: w.Inbound, Network: "tcp", SourceIP: w.SourceIP, SourcePort: w.SourcePort, Start: start.Add(time.Millisecond), Chains: []string{w.Node, w.ProbeGroup}}
	return w, routeSnapshot{At: start.Add(time.Second), Selector: w.Node, Connections: []routeObservation{c}}, routeSnapshot{At: start.Add(3 * time.Second), Selector: w.Node, Connections: []routeObservation{c}}
}

func TestCorroborateRouteRejectsAmbiguity(t *testing.T) {
	w, a, b := routeFixture()
	if !corroborateRoute(w, a, b) {
		t.Fatal("consistent synthetic evidence")
	}
	cases := []struct {
		name   string
		change func(*routeExpectation, *routeSnapshot, *routeSnapshot)
	}{
		{"changed selector", func(_ *routeExpectation, _ *routeSnapshot, b *routeSnapshot) { b.Selector = "other" }},
		{"changed id", func(_ *routeExpectation, _ *routeSnapshot, b *routeSnapshot) { b.Connections[0].ID = "other" }},
		{"changed chain", func(_ *routeExpectation, _ *routeSnapshot, b *routeSnapshot) {
			b.Connections[0].Chains = []string{"other", "RM-测速"}
		}},
		{"wrong source port", func(_ *routeExpectation, _ *routeSnapshot, b *routeSnapshot) { b.Connections[0].SourcePort++ }},
		{"wrong host", func(_ *routeExpectation, _ *routeSnapshot, b *routeSnapshot) { b.Connections[0].Host = "other.example" }},
		{"wrong inbound", func(_ *routeExpectation, _ *routeSnapshot, b *routeSnapshot) { b.Connections[0].Inbound = "other" }},
		{"missing snapshot", func(_ *routeExpectation, _ *routeSnapshot, b *routeSnapshot) { b.Connections = nil }},
		{"duplicate", func(_ *routeExpectation, _ *routeSnapshot, b *routeSnapshot) {
			b.Connections = append(b.Connections, b.Connections[0])
		}},
		{"UDP", func(_ *routeExpectation, _ *routeSnapshot, b *routeSnapshot) { b.Connections[0].Network = "udp" }},
		{"public source", func(w *routeExpectation, _ *routeSnapshot, _ *routeSnapshot) { w.SourceIP = "192.0.2.1" }},
		{"snapshot after completion", func(w *routeExpectation, _ *routeSnapshot, b *routeSnapshot) { b.At = w.End.Add(time.Second) }},
		{"started before test", func(w *routeExpectation, a *routeSnapshot, _ *routeSnapshot) {
			a.Connections[0].Start = w.Start.Add(-time.Second)
		}},
		{"timestamps reversed", func(_ *routeExpectation, a *routeSnapshot, b *routeSnapshot) { b.At = a.At }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w, a, b := routeFixture()
			tc.change(&w, &a, &b)
			if corroborateRoute(w, a, b) {
				t.Fatal("ambiguous evidence accepted")
			}
		})
	}
}
