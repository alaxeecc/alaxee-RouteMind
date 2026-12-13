package main

import (
	"errors"
	"testing"
	"time"
)

func TestQuietObservationRestartsAfterGapOrCounterRollback(t *testing.T) {
	base := time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name string
		at   time.Time
		down int64
	}{
		{name: "gap", at: base.Add(3 * time.Minute), down: 110},
		{name: "counter rollback", at: base.Add(time.Minute), down: 99},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := testEngine(t, base)
			e.cfg.Tick = time.Minute
			e.cfg.QuietRate = 50
			e.prevTotal = 100
			e.prevAt = base
			e.quietSince = base.Add(-10 * time.Minute)

			if rate := e.observeQuietTrafficTotal(tc.down, tc.at); rate != 0 {
				t.Fatalf("invalid observation window produced rate %v", rate)
			}
			if !e.quietSince.Equal(tc.at) {
				t.Fatalf("quiet period should restart at %v, got %v", tc.at, e.quietSince)
			}
		})
	}
}

func TestQuietObservationUsesValidAdjacentWindow(t *testing.T) {
	base := time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)
	e := testEngine(t, base)
	e.cfg.Tick = time.Minute
	e.cfg.QuietRate = 50
	e.prevTotal = 100
	e.prevAt = base
	e.quietSince = base.Add(-10 * time.Minute)

	at := base.Add(time.Minute)
	if rate := e.observeQuietTrafficTotal(1300, at); rate != 20 {
		t.Fatalf("rate=%v, want 20 bytes/s", rate)
	}
	if !e.quietSince.Equal(base.Add(-10 * time.Minute)) {
		t.Fatalf("low-rate valid window should preserve quiet start, got %v", e.quietSince)
	}
}

func TestInstantTrafficGateRestartsOrClearsQuietPeriod(t *testing.T) {
	base := time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)
	t.Run("active", func(t *testing.T) {
		e := testEngine(t, base)
		e.cfg.IdleRate = 100
		e.quietSince = base.Add(-10 * time.Minute)
		if e.acceptQuietTrafficRate(101, nil, base) {
			t.Fatal("high instantaneous rate must defer measurement")
		}
		if !e.quietSince.Equal(base) {
			t.Fatalf("high-rate sample should restart quiet period, got %v", e.quietSince)
		}
	})
	t.Run("unknown", func(t *testing.T) {
		e := testEngine(t, base)
		e.quietSince = base.Add(-10 * time.Minute)
		e.prevAt = base.Add(-time.Minute)
		if e.acceptQuietTrafficRate(0, errors.New("counter unavailable"), base) {
			t.Fatal("unknown rate must defer measurement")
		}
		if !e.quietSince.IsZero() || !e.prevAt.IsZero() {
			t.Fatalf("unknown sample must clear quiet baseline: quiet=%v prev=%v", e.quietSince, e.prevAt)
		}
	})
	t.Run("low rate", func(t *testing.T) {
		e := testEngine(t, base)
		quiet := base.Add(-10 * time.Minute)
		e.quietSince = quiet
		if !e.acceptQuietTrafficRate(99, nil, base) {
			t.Fatal("low rate should pass the instantaneous gate")
		}
		if !e.quietSince.Equal(quiet) {
			t.Fatalf("low rate should preserve the quiet start, got %v", e.quietSince)
		}
	})
}
