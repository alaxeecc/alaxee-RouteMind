package main

import (
	"context"
	"encoding/json"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

const (
	aiAuto  = "-智能优选"
	aiProbe = "-检测"
)

// Identity for ranking and for reading legacy v2 approvals.
type aiCandidate struct {
	Name     string `json:"name"`
	Provider string `json:"provider"`
	Type     string `json:"type"`
}

type aiPoolConfig struct {
	Nodes  []aiCandidate `json:"nodes"`
	Target string        `json:"target"`
}

// Only a bare HTTPS origin. Never copy an API path, credentials or query into
// the controller's URL history. Keep this grammar in sync with ai_pools.py.
var aiOrigin = regexp.MustCompile(`^https://([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z]{2,63}/$`)

func (e *Engine) poolConfig(service string) aiPoolConfig {
	var cfg aiPoolConfig
	data, err := os.ReadFile(filepath.Join(e.cfg.DataDir, service+".json"))
	if os.IsNotExist(err) {
		return aiPoolConfig{Target: aiTargets[service]}
	}
	var saved struct {
		Target *string         `json:"target"`
		Nodes  json.RawMessage `json:"nodes"`
	}
	if err != nil || json.Unmarshal(data, &saved) != nil || saved.Target == nil {
		return aiPoolConfig{}
	}
	// Invalid legacy approvals must not disable a valid v3 probe target.
	if json.Unmarshal(saved.Nodes, &cfg.Nodes) != nil || len(cfg.Nodes) > 12 {
		cfg.Nodes = nil
	}
	cfg.Target = *saved.Target
	if cfg.Target == "" {
		cfg.Target = aiTargets[service]
	} else if len(cfg.Target) > 262 || !aiOrigin.MatchString(cfg.Target) || strings.HasSuffix(cfg.Target, ".localhost/") || strings.HasSuffix(cfg.Target, ".local/") {
		return aiPoolConfig{}
	}
	return cfg
}

// The exit that last worked. Only a hint: it is verified again before use, and
// the provider and adapter type are part of its identity, so a renamed or
// replaced node cannot inherit an old judgement.
type aiHint struct {
	Name     string `json:"name"`
	Provider string `json:"provider"`
	Type     string `json:"type"`
	At       int64  `json:"at"`
}

func (e *Engine) hintPath(service string) string {
	return filepath.Join(e.cfg.DataDir, service+".hint.json")
}

func (e *Engine) poolHint(service string) aiCandidate {
	var hint aiHint
	data, err := os.ReadFile(e.hintPath(service))
	if err != nil || json.Unmarshal(data, &hint) != nil || hint.Name == "" || hint.At <= 0 {
		return aiCandidate{}
	}
	age := e.now().Sub(time.Unix(hint.At, 0))
	if age < 0 || age > 7*24*time.Hour {
		return aiCandidate{}
	}
	return aiCandidate{hint.Name, hint.Provider, hint.Type}
}

func (e *Engine) saveHint(service string, id aiCandidate) {
	if id.Name == "" {
		return
	}
	data, err := json.Marshal(aiHint{id.Name, id.Provider, id.Type, e.now().Unix()})
	if err != nil {
		return
	}
	tmp, err := os.CreateTemp(e.cfg.DataDir, ".hint-*.tmp")
	if err != nil {
		return
	}
	name := tmp.Name()
	if _, err = tmp.Write(data); err == nil {
		err = tmp.Close()
	} else {
		tmp.Close()
	}
	if err == nil {
		err = os.Rename(name, e.hintPath(service))
	}
	if err != nil {
		os.Remove(name)
	}
}

type aiPoolRoute struct {
	current string
	target  string
	nodes   []aiCandidate
	prefer  string // remembered exit, tried first; never part of identity
}

func (r aiPoolRoute) equal(other aiPoolRoute) bool {
	return r.current == other.current && r.target == other.target && slices.Equal(r.nodes, other.nodes)
}

func hasPool(px map[string]ProxyInfo, service string) bool {
	_, v2 := px[service+"-v2"]
	_, v3 := px[service+"-v3"]
	return v2 || v3
}

func poolRoute(px map[string]ProxyInfo, service string, cfg aiPoolConfig) (aiPoolRoute, bool) {
	marker, v3 := px[service+"-v3"]
	legacy, v2 := px[service+"-v2"]
	if v2 == v3 {
		return aiPoolRoute{}, false
	}
	if v2 {
		marker = legacy
	}
	outer := px[service]
	auto, probe := px[service+aiAuto], px[service+aiProbe]
	if !strings.HasPrefix(service, "RM-Magpie-") || aiTargets[service] == "" ||
		marker.Type != "Selector" || !marker.Hidden || !slices.Equal(marker.All, []string{"REJECT"}) ||
		outer.Type != "Selector" || outer.Hidden || outer.Now != service+aiAuto || len(outer.All) == 0 || outer.All[0] != outer.Now {
		return aiPoolRoute{}, false // Includes any user pin, even one outside the automatic pool.
	}
	for _, slot := range []ProxyInfo{auto, probe} {
		if slot.Type != "Selector" || !slot.Hidden || len(slot.All) == 0 || slot.All[0] != "REJECT" ||
			!slices.Equal(slot.All[1:], outer.All[1:]) || !slices.Contains(slot.All, slot.Now) {
			return aiPoolRoute{}, false
		}
	}
	r := aiPoolRoute{current: auto.Now, target: cfg.Target}
	seen := map[string]bool{}
	// v3 uses the live group, not the whole subscription or a saved shortlist.
	// Only v2 still requires the old name/provider/type approvals.
	for _, name := range outer.All[1:] {
		n := px[name]
		if cfg.Target == "" || seen[name] || !aiLeaf(name, n) {
			continue
		}
		id := aiCandidate{name, n.Provider, n.Type}
		if v2 && !slices.Contains(cfg.Nodes, id) {
			continue
		}
		seen[name] = true
		r.nodes = append(r.nodes, id)
	}
	return r, true
}

// Test provider-only nodes via a separate selector. A failed PUT or a profile
// reload is not a network failure and must not count against the candidate.
// The third result explains a failed probe; it is empty on success.
func (c *Ctl) poolDelay(service, name, target string) (int, bool, string) {
	slot := service + aiProbe
	pinned := func() bool {
		var p ProxyInfo
		return c.do("GET", "/proxies/"+url.PathEscape(slot), nil, &p) == nil && p.Now == name && p.Hidden && p.Type == "Selector"
	}
	if c.Select(slot, name) != nil || !pinned() {
		return 0, false, "无法进入检测通道"
	}
	delay, known, why := c.aiDelayDetail(slot, target)
	if !pinned() {
		return 0, false, "检测通道被外部改变"
	}
	return delay, known, why
}

func (e *Engine) checkPool(ctx context.Context, ctl *Ctl, health map[string]*aiHealth, service string, px map[string]ProxyInfo) {
	r, ok := poolRoute(px, service, e.poolConfig(service))
	if !ok || (len(r.nodes) == 0 && r.current == "REJECT") {
		delete(health, service)
		return
	}
	if hint := e.poolHint(service); slices.Contains(r.nodes, hint) {
		r.prefer = hint.Name
	}
	if health[service] == nil {
		health[service] = new(aiHealth)
	}
	h := &health[service].pool
	active := func() bool { return ctx.Err() == nil && !e.paused() && e.controller() == ctl }
	now := e.now()
	budget := 10 * time.Second
	if r.current == "REJECT" {
		budget = 30 * time.Second
	}
	why := ""
	choice := h.choose(r, now, budget, func(name string) (int, bool) {
		var outer ProxyInfo
		if !active() || ctl.do("GET", "/proxies/"+url.PathEscape(service), nil, &outer) != nil || outer.Now != service+aiAuto {
			return 0, false
		}
		d, known, detail := ctl.poolDelay(service, name, r.target)
		if name == r.current && known && d == 0 {
			why = detail
		}
		return d, known
	})
	h.reason = why
	// Discard the entire batch if the profile, approvals or user choice changed.
	fresh, err := ctl.aiSnapshot()
	latest, valid := poolRoute(fresh, service, e.poolConfig(service))
	if err != nil || !valid || !r.equal(latest) || !active() {
		delete(health, service)
		return
	}
	if choice == "" {
		if h.fails == 1 && why != "" {
			e.logf("AI %s：当前出口检测失败（%s），继续使用", service, why)
		}
		return
	}
	if ctl.Select(service+aiAuto, choice) != nil {
		e.logf("AI %s：智能优选写入失败，请检查分组", service)
		return
	}
	if r.current != "REJECT" {
		h.switched = now
	}
	h.route.current, h.fails = choice, 0
	if i := slices.IndexFunc(r.nodes, func(id aiCandidate) bool { return id.Name == choice }); i >= 0 {
		e.saveHint(service, r.nodes[i])
	}
	e.logf("AI %s：智能优选已更新，%d 个节点，拒绝连接 %t", service, len(r.nodes), choice == "REJECT")
}
