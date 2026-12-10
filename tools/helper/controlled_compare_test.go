package main

import (
	"crypto/sha256"
	"math"
	"testing"
	"time"
)

func testControlledTrials() ([]controlledTrial, controlledFixture, time.Time) {
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	content := sha256.Sum256([]byte("synthetic fixture; never user traffic"))
	nodes := []string{"node-a", "node-b", "node-b", "node-a"}
	trials := make([]controlledTrial, 4)
	for i, n := range nodes {
		start := base.Add(time.Duration(i) * 10 * time.Second)
		trials[i] = controlledTrial{Node: n, Target: "fixture", Context: "environment-1", Start: start, End: start.Add(time.Second), Bytes: 128 << 10, Digest: content, HTTPStatus: 200, QuietVerified: true, VerifiedRoute: true}
	}
	return trials, controlledFixture{Target: "fixture", Bytes: 128 << 10, Digest: content}, base.Add(31 * time.Second)
}

func TestControlledComparisonIdenticalAndAsymmetric(t *testing.T) {
	xs, fixture, now := testControlledTrials()
	got, err := compareControlled(xs, fixture, now)
	if err != nil || math.Abs(got.Ratio-1) > 1e-9 {
		t.Fatalf("same speed: %+v %v", got, err)
	}
	// 中间两次用两倍时间取同一份文件，A 的受控速度为 B 的两倍。
	xs[1].End = xs[1].Start.Add(2 * time.Second)
	xs[2].End = xs[2].Start.Add(2 * time.Second)
	got, err = compareControlled(xs, fixture, now)
	if err != nil || math.Abs(got.Ratio-2) > 1e-9 {
		t.Fatalf("2x: %+v %v", got, err)
	}
	// 反向命名/顺序后得到倒数；不向外层做切换建议。
	for i := range xs {
		if xs[i].Node == "node-a" {
			xs[i].Node = "node-b"
		} else {
			xs[i].Node = "node-a"
		}
	}
	got, err = compareControlled(xs, fixture, now)
	if err != nil || got.NodeA != "node-b" || math.Abs(got.Ratio-2) > 1e-9 {
		t.Fatalf("reverse: %+v %v", got, err)
	}
}

func TestControlledComparisonRejectsMissingOrUnsafeEvidence(t *testing.T) {
	tests := []struct {
		name   string
		change func([]controlledTrial) []controlledTrial
	}{
		{"missing", func(x []controlledTrial) []controlledTrial { return x[:3] }},
		{"wrong order", func(x []controlledTrial) []controlledTrial { x[2].Node = "node-a"; return x }},
		{"same node", func(x []controlledTrial) []controlledTrial { x[1].Node = "node-a"; return x }},
		{"different target", func(x []controlledTrial) []controlledTrial { x[1].Target = "different"; return x }},
		{"different network", func(x []controlledTrial) []controlledTrial { x[1].Context = "changed"; return x }},
		{"different content", func(x []controlledTrial) []controlledTrial { x[1].Digest = sha256.Sum256([]byte("other")); return x }},
		{"unknown digest", func(x []controlledTrial) []controlledTrial { x[0].Digest = [32]byte{}; return x }},
		{"incomplete bytes", func(x []controlledTrial) []controlledTrial { x[2].Bytes--; return x }},
		{"too large", func(x []controlledTrial) []controlledTrial {
			for i := range x {
				x[i].Bytes = comparisonMaxBytes + 1
			}
			return x
		}},
		{"too small", func(x []controlledTrial) []controlledTrial {
			for i := range x {
				x[i].Bytes = comparisonMinBytes - 1
			}
			return x
		}},
		{"cache risk", func(x []controlledTrial) []controlledTrial { x[2].Cached = true; return x }},
		{"user load unknown", func(x []controlledTrial) []controlledTrial { x[0].QuietVerified = false; return x }},
		{"route unknown", func(x []controlledTrial) []controlledTrial { x[2].VerifiedRoute = false; return x }},
		{"cancelled", func(x []controlledTrial) []controlledTrial { x[1].Censored = true; return x }},
		{"http error", func(x []controlledTrial) []controlledTrial { x[3].HTTPStatus = 502; return x }},
		{"zero duration", func(x []controlledTrial) []controlledTrial { x[1].End = x[1].Start; return x }},
		{"overlap", func(x []controlledTrial) []controlledTrial { x[1].Start = x[0].Start; return x }},
		{"time reversed", func(x []controlledTrial) []controlledTrial { x[3].End = x[3].Start.Add(-time.Second); return x }},
		{"bad symmetry", func(x []controlledTrial) []controlledTrial {
			x[1].Start = x[0].End
			x[1].End = x[1].Start.Add(time.Second)
			x[2].Start = x[1].End
			x[2].End = x[2].Start.Add(time.Second)
			return x
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			xs, fixture, now := testControlledTrials()
			if _, err := compareControlled(tt.change(xs), fixture, now); err == nil {
				t.Fatal("expected uncomparable")
			}
		})
	}
	xs, fixture, now := testControlledTrials()
	if _, err := compareControlled(xs, fixture, now.Add(comparisonMaxAge+time.Second)); err == nil {
		t.Fatal("stale evidence")
	}
	if _, err := compareControlled(xs, fixture, now.Add(-time.Second)); err == nil {
		t.Fatal("future sample")
	}
}

func TestControlledComparisonDoesNotTreatFailureAsZeroSpeed(t *testing.T) {
	xs, fixture, now := testControlledTrials()
	xs[1].Censored = true
	xs[1].Bytes = 0
	got, err := compareControlled(xs, fixture, now)
	if err == nil || got.Ratio != 0 || got.NodeA != "" || got.NodeB != "" {
		t.Fatalf("failure must be unknown, not a ranking: %+v %v", got, err)
	}
}

func TestControlledOrderAndIndependentReference(t *testing.T) {
	order, err := controlledOrder("a", "b", false)
	if err != nil || order[0] != "a" || order[1] != "b" || order[2] != "b" || order[3] != "a" {
		t.Fatalf("order %v %v", order, err)
	}
	reverse, err := controlledOrder("a", "b", true)
	if err != nil || reverse[0] != "b" || reverse[1] != "a" || reverse[2] != "a" || reverse[3] != "b" {
		t.Fatalf("reverse %v %v", reverse, err)
	}
	if _, err := controlledOrder("a", "a", false); err == nil {
		t.Fatal("same node cannot be compared")
	}
	xs, fixture, now := testControlledTrials()
	fixture.Digest = sha256.Sum256([]byte("trusted but different fixture"))
	if _, err := compareControlled(xs, fixture, now); err == nil {
		t.Fatal("a shared wrong response must not validate itself")
	}
}

func TestControlledComparisonLinearDrift(t *testing.T) {
	xs, fixture, now := testControlledTrials()
	// 各采样中点等间隔，合成一个随时间指数变化的共同速度；两路径本身相同。
	base := xs[0].Start
	for i := range xs {
		mid := base.Add(time.Duration(i)*10*time.Second + time.Second)
		d := time.Duration(float64(time.Second) / math.Exp(float64(i)*0.2))
		xs[i].Start = mid.Add(-d / 2)
		xs[i].End = xs[i].Start.Add(d)
	}
	got, err := compareControlled(xs, fixture, now.Add(time.Second))
	if err != nil || math.Abs(got.Ratio-1) > 1e-6 {
		t.Fatalf("symmetric time drift: %+v %v", got, err)
	}
}
