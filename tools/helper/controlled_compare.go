package main

// 受控比较的纯计算核心（开发中）。本文件不发请求、不驱动代理、不持久化、不参与选路。
// 证据必须来自未来的受控测试适配器；当前仅在离线测试中使用。
import (
	"errors"
	"math"
	"time"
)

const (
	comparisonMinBytes = 64 << 10
	comparisonMaxBytes = 1 << 20 // 实验上限，不是网络或体验的理论最优值
	comparisonMaxRun   = 20 * time.Second
	comparisonMaxSpan  = 2 * time.Minute
	comparisonMaxAge   = 5 * time.Minute
)

// controlledTrial 代表一份完整受控测试文件。Node/Target/Context 是内部标识，
// 不能包含凭据或用户访问网址；本计算不会输出、记录或保存它们。
// Digest 必须由读取完整响应的适配器计算，不能使用用户内容。
// QuietVerified 是外部观测而非保证：必须能确认测试期间无明显争用；未知视为 false。
// VerifiedRoute 需要能确认请求经过指定节点；Censored 包括取消、超时、重定向或不完整响应。
// Cached 表示观察到缓存或无法排除缓存，未知也须为 true；数据源缓存无法可靠判别时不应提供有效样本。
type controlledTrial struct {
	Node, Target, Context string
	Start, End            time.Time
	Bytes                 int64
	Digest                [32]byte
	HTTPStatus            int
	QuietVerified         bool
	VerifiedRoute         bool
	Censored              bool
	Cached                bool
}

// controlledFixture 是预先可信配置的合成测试对象；不能从测试响应中反推期望值。
// 内容哈希一致只证明字节一致，不能单独证明未缓存或线路空闲。
type controlledFixture struct {
	Target string
	Bytes  int64
	Digest [32]byte
}

// controlledOrder 只生成顺序，不会调度测试或触发网络；reverse 应由调用方独立随机确定。
func controlledOrder(a, b string, reverse bool) ([]string, error) {
	if a == "" || b == "" || a == b {
		return nil, errUncomparable
	}
	if reverse {
		a, b = b, a
	}
	return []string{a, b, b, a}, nil
}

// controlledComparison 仅描述同一次受控实验，并不是排名、置信度或切换建议。
// Ratio 是 NodeA 两次下载速度的几何均值 / NodeB 的几何均值。
type controlledComparison struct {
	NodeA, NodeB string
	Ratio        float64
}

var errUncomparable = errors.New("受控样本不可比较")

// compareControlled 接受 ABBA 或 BAAB 四次顺序试验；A 和 B 各测两次且不能并发。
// 这种结构减少部分线性时间漂移，但不能消除非线性波动、目标限速、共享瓶颈或潜在偏差。
// 单次实验不可推断稳定优势、播放缓冲概率，更不得直接用于调整线路。
func compareControlled(trials []controlledTrial, fixture controlledFixture, now time.Time) (controlledComparison, error) {
	var out controlledComparison
	if len(trials) != 4 || now.IsZero() {
		return out, errUncomparable
	}
	a, b := trials[0].Node, trials[1].Node
	if a == "" || b == "" || a == b || trials[2].Node != b || trials[3].Node != a {
		return out, errUncomparable
	}
	first := trials[0]
	if fixture.Target == "" || fixture.Bytes < comparisonMinBytes || fixture.Bytes > comparisonMaxBytes || fixture.Digest == ([32]byte{}) ||
		first.Target != fixture.Target || first.Bytes != fixture.Bytes || first.Digest != fixture.Digest || first.Context == "" {
		return out, errUncomparable
	}
	var speeds [4]float64
	var midpoint [4]time.Time
	for i, x := range trials {
		dur := x.End.Sub(x.Start)
		if x.Target != first.Target || x.Context != first.Context || x.Bytes != first.Bytes || x.Digest != first.Digest ||
			x.Start.IsZero() || x.End.IsZero() || dur <= 0 || dur > comparisonMaxRun ||
			x.HTTPStatus != 200 || !x.QuietVerified || !x.VerifiedRoute || x.Censored || x.Cached ||
			x.End.After(now) || (i > 0 && x.Start.Before(trials[i-1].End)) {
			return out, errUncomparable
		}
		speeds[i] = float64(x.Bytes) / dur.Seconds()
		midpoint[i] = x.Start.Add(dur / 2)
	}
	span := trials[3].End.Sub(trials[0].Start)
	if span <= 0 || span > comparisonMaxSpan || now.Sub(trials[3].End) > comparisonMaxAge {
		return out, errUncomparable
	}
	// ABBA 各自两次采样中心应大致对称，否则其时间漂移不能互相抵消。
	centerA := midpoint[0].Add(midpoint[3].Sub(midpoint[0]) / 2)
	centerB := midpoint[1].Add(midpoint[2].Sub(midpoint[1]) / 2)
	diff := centerA.Sub(centerB)
	if diff < 0 {
		diff = -diff
	}
	if diff > span/8 { // 保守实验门槛，须后续评估，不是准确性的保证
		return out, errUncomparable
	}
	logRatio := (math.Log(speeds[0]) + math.Log(speeds[3]) - math.Log(speeds[1]) - math.Log(speeds[2])) / 2
	ratio := math.Exp(logRatio)
	if math.IsNaN(ratio) || math.IsInf(ratio, 0) || ratio <= 0 {
		return out, errUncomparable
	}
	return controlledComparison{NodeA: a, NodeB: b, Ratio: ratio}, nil
}
