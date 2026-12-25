package main

import (
	"reflect"
	"testing"
	"time"
)

func TestPoolQualityReplay(t *testing.T) {
	now := time.Now()
	e := testEngine(t, now)
	v := &groupsView{alive: map[string]bool{}, fallback: "Smart"}
	for _, sample := range []struct {
		name             string
		avg, last, hours float64
	}{
		{"A", 101.6, 131.8, 4}, {"B", 74.8, 71, 1},
		{"drop1", 41.3, .5, 4}, {"stale", 69.1, 69.1, 109},
		{"drop2", 31.5, 1.4, 4}, {"slow", 29.2, 16.9, 1},
	} {
		v.nodes = append(v.nodes, sample.name)
		v.alive[sample.name] = true
		e.st.Nodes[sample.name] = &NodeStat{EWMA: sample.avg, LastMbps: sample.last, Samples: 3,
			LastTested: now.Add(-time.Duration(sample.hours) * time.Hour)}
	}
	e.st.Top = []string{"drop1"}
	if err := e.Steer(v); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(e.st.Top, []string{"A", "B", "A", "B", "A", "B"}) {
		t.Fatal(e.st.Top)
	}
	e.now = func() time.Time { return now.Add(25 * time.Hour) }
	if err := e.Steer(v); err != nil {
		t.Fatal(err)
	}
	for _, k := range e.st.Top {
		if k != "Smart" {
			t.Fatal(e.st.Top)
		}
	}
}

func TestSuddenDropFastRecoveryAndExploration(t *testing.T) {
	e := testEngine(t, time.Now())
	v := &groupsView{nodes: []string{"new", "other", "drop", "ok"}, alive: map[string]bool{"new": true, "other": true, "drop": true, "ok": true}}
	e.record("ok", ProbeResult{Mbps: 50})
	e.record("drop", ProbeResult{Mbps: 100})
	e.record("drop", ProbeResult{Mbps: 1})
	if e.Score("drop") != 0 {
		t.Fatal("drop not excluded")
	}
	if got := e.chooseTargets(v, false); !reflect.DeepEqual(got, []string{"ok", "drop", "new"}) {
		t.Fatal(got)
	}
	e.record("drop", ProbeResult{Mbps: 35})
	if e.Score("drop") != 35 {
		t.Fatal("stale high baseline returned")
	}
	e.record("drop", ProbeResult{Err: errTest})
	if e.Score("drop") != 0 {
		t.Fatal("last failed measurement must be hidden")
	}
	if got := e.chooseTargets(v, false); !reflect.DeepEqual(got, []string{"ok", "drop", "new"}) {
		t.Fatal(got)
	}
	v.alive["drop"] = false
	if got := e.chooseTargets(v, false); !reflect.DeepEqual(got, []string{"ok", "new", "other"}) {
		t.Fatal(got)
	}
}

func TestCurrentMembersAndExactScoreBoundaries(t *testing.T) {
	now := time.Now()
	e := testEngine(t, now)
	e.cfg.HungryMin = 2
	v := &groupsView{alive: map[string]bool{"live": true, "offline": false}}
	for _, n := range []string{"live", "offline", "removed"} {
		e.record(n, ProbeResult{Mbps: 40})
	}
	e.st.Nodes["live"].LastMbps = 10
	if !e.hungry(v) {
		t.Fatal("offline or removed records counted")
	}
	v.alive["offline"] = true
	if e.hungry(v) {
		t.Fatal("exact quarter must qualify")
	}
	for elapsed, want := range map[time.Duration]float64{6 * time.Hour: 40, 24 * time.Hour: 30, 24*time.Hour + time.Second: 0} {
		e.now = func() time.Time { return now.Add(elapsed) }
		if got := e.Score("live"); got != want {
			t.Errorf("age=%v: %v want %v", elapsed, got, want)
		}
	}
}
