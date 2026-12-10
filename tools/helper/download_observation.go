package main

import (
	"math"
	"time"
)

// downloadObservation 只供报告使用，不参与选路或掉速判定。
// 只有连续两次快照含完全相同的下载连接、计数单调递增且采样间隔合理时，
// 才统计该窗口。它仍无法看到两次快照间开始并结束的连接，结果不是完整下载速度。
type downloadObservation struct {
	at              time.Time
	prev            map[string]int64
	bytes           int64
	activeSeconds   float64
	eligibleWindows int
	skippedWindows  int
}

func (o *downloadObservation) observe(now time.Time, conns []ConnInfo) {
	current := make(map[string]int64)
	valid := true
	malformed := false
	for _, c := range conns {
		if !isDLConn(c) || len(c.Chains) == 0 {
			continue
		}
		if c.ID == "" || c.Download < 0 {
			valid, malformed = false, true
			continue
		}
		if _, exists := current[c.ID]; exists {
			valid, malformed = false, true
		}
		current[c.ID] = c.Download
	}
	if o.prev != nil {
		dt := now.Sub(o.at).Seconds()
		valid = valid && dt > 0 && dt < 10 && len(o.prev) == len(current)
		var delta int64
		if valid {
			for id, n := range current {
				old, ok := o.prev[id]
				if !ok || n < old || n-old > math.MaxInt64-delta {
					valid = false
					break
				}
				delta += n - old
			}
		}
		if valid && delta > math.MaxInt64-o.bytes {
			valid = false
		}
		if valid && len(current) > 0 {
			o.eligibleWindows++
			if delta > 0 {
				o.bytes += delta
				o.activeSeconds += dt
			}
		} else if len(current) > 0 || len(o.prev) > 0 {
			o.skippedWindows++
		}
	}
	// 格式错误的快照不成为下个窗口的基线。
	backward := o.prev != nil && !now.After(o.at)
	o.at = now
	if malformed || backward {
		o.prev = nil
	} else {
		o.prev = current
	}
}
