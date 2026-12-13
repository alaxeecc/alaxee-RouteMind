package main

import (
	"fmt"
	"math"
	"time"
)

type raceSample struct {
	delays         []float64
	failures, slow int
}

func (s *raceSample) add(delay float64, cfg RaceConfig) {
	if delay <= 0 {
		s.failures++
		delay = ms(cfg.Cap)
	}
	if delay >= ms(cfg.SlowMark) {
		s.slow++
	}
	s.delays = append(s.delays, delay)
}

// 每个时段只投一票，避免一次高并发访问主导判断。平局也计入总数。
func consistent(wins, total int) bool {
	prob := 0.0
	for i := wins; i <= total; i++ {
		prob += math.Ldexp(binomial(total, i), -total)
	}
	return prob <= 0.025
}

func binomial(n, k int) float64 {
	v := 1.0
	for i := 1; i <= k; i++ {
		v *= float64(n-i+1) / float64(i)
	}
	return v
}

func evaluateRace(recs []raceRec, now time.Time, cfg RaceConfig) string {
	type pair struct{ base, race raceSample }
	blocks := map[int64]*pair{}
	end := now.Add(-cfg.Cap).Truncate(15 * time.Minute)
	for _, rec := range recs {
		if rec.At.Before(now.Add(-cfg.Keep)) || !rec.At.Before(end) || (rec.Arm != "base" && rec.Arm != "race") {
			continue
		}
		key := rec.At.Unix() / 900
		if blocks[key] == nil {
			blocks[key] = &pair{}
		}
		if rec.Arm == "base" {
			blocks[key].base.add(rec.Actual, cfg)
		} else {
			blocks[key].race.add(rec.Actual, cfg)
		}
	}
	var base, race raceSample
	wins, losses, count := 0, 0, 0
	for _, block := range blocks {
		if len(block.base.delays) < 10 || len(block.race.delays) < 20 {
			continue
		}
		count++
		b, r := percentile(block.base.delays, .9), percentile(block.race.delays, .9)
		if r <= .9*b {
			wins++
		} else if r >= 1.1*b {
			losses++
		}
		base.delays = append(base.delays, block.base.delays...)
		race.delays = append(race.delays, block.race.delays...)
		base.failures += block.base.failures
		race.failures += block.race.failures
		base.slow += block.base.slow
		race.slow += block.race.slow
	}
	nb, nr := len(base.delays), len(race.delays)
	if count < 12 || nb < 120 || nr < 500 {
		return fmt.Sprintf("网页 A/B · 样本不足    有效时段 %d/12    原路径 %d/120    竞速 %d/500", count, nb, nr)
	}
	b, r := percentile(base.delays, .9), percentile(race.delays, .9)
	fb, fr := pct(base.failures, nb), pct(race.failures, nr)
	sb, sr := pct(base.slow, nb), pct(race.slow, nr)
	verdict := "收益未确定"
	switch {
	case r >= 1.1*b && consistent(losses, count):
		verdict = "握手变慢"
	case fr > fb || sr > sb:
		verdict = "失败或慢连接增加"
	case r <= .9*b && consistent(wins, count):
		verdict = "握手改善"
	}
	return fmt.Sprintf("网页 A/B · %s    P90 %.0f → %.0f ms    失败 %.1f%% → %.1f%%    慢连接 %.1f%% → %.1f%%\r\n  有效时段 %d，改善 %d，变慢 %d。原路径 %d 条，竞速 %d 条。", verdict, b, r, fb, fr, sb, sr, count, wins, losses, nb, nr)
}
