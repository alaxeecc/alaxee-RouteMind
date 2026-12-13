package main

import (
	"strings"
	"testing"
	"time"
)

func TestRaceVerdicts(t *testing.T) {
	now := time.Date(2026, 12, 1, 20, 0, 30, 0, time.UTC)
	for _, tc := range []struct {
		want   string
		blocks int
		delay  float64
		fail   bool
	}{
		{"样本不足", 11, 600, false}, {"握手改善", 12, 600, false}, {"握手变慢", 12, 1500, false},
		{"收益未确定", 12, 990, false}, {"失败或慢连接增加", 12, 600, true},
	} {
		var recs []raceRec
		for i := 1; i <= tc.blocks; i++ {
			at := now.Add(-time.Duration(i) * 15 * time.Minute)
			for j := 0; j < 100; j++ {
				arm, delay := "race", tc.delay
				if j < 10 {
					arm, delay = "base", 1000
				} else if j == 10 && tc.fail {
					delay = -1
				}
				recs = append(recs, raceRec{At: at, Arm: arm, Actual: delay}, raceRec{At: at, Actual: 3000})
			}
		}
		if got := evaluateRace(recs, now, DefaultRaceConfig()); !strings.Contains(got, tc.want) {
			t.Fatalf("want %s, got %s", tc.want, got)
		}
	}
}
