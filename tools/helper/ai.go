package main

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
)

// Default endpoints. HTTPS reachability says nothing about account/model access.
var aiTargets = map[string]string{
	"RM-AI-Claude":     "https://claude.ai/robots.txt",
	"RM-AI-OpenAI":     "https://chatgpt.com/robots.txt",
	"RM-AI-OpenCode":   "https://opencode.ai/robots.txt",
	"RM-Magpie-Claude": "https://api.anthropic.com/",
	"RM-Magpie-OpenAI": "https://api.openai.com/",
}

type aiRoute struct {
	group, current, other, node, backup string
	providers                           [2]string
}

// Only the two leaf slots chosen in Clash Party may carry AI traffic. No Smart,
// download pool, direct route or guessing from a subscription's node names.
func aiRouteFor(px map[string]ProxyInfo, name string) (aiRoute, bool) {
	marker := px[name+"-v1"]
	if marker.Type != "Selector" || !marker.Hidden || !slices.Equal(marker.All, []string{"REJECT"}) {
		return aiRoute{}, false
	}
	g := px[name]
	slots := []string{name + "-主", name + "-备"}
	if aiTargets[name] == "" || g.Type != "Selector" || !slices.Equal(g.All, slots) || !slices.Contains(slots, g.Now) {
		return aiRoute{}, false
	}
	if g.Now == slots[1] {
		slots[0], slots[1] = slots[1], slots[0]
	}
	var nodes [2]string
	for i, slot := range slots {
		s := px[slot]
		if s.Type != "Selector" || len(s.All) == 0 || s.All[0] != "REJECT" || !slices.Contains(s.All, s.Now) {
			return aiRoute{}, false
		}
		if s.Now == "REJECT" {
			continue
		}
		if !aiLeaf(s.Now, px[s.Now]) {
			return aiRoute{}, false
		}
		nodes[i] = s.Now
	}
	if nodes[0] == "" || nodes[0] == nodes[1] {
		return aiRoute{}, false
	}
	return aiRoute{name, slots[0], slots[1], nodes[0], nodes[1], [2]string{px[nodes[0]].Provider, px[nodes[1]].Provider}}, true
}

const aiUnexpected = "目标返回了非预期状态"

// Only a timeout or a failed URL test reported by the core counts as a failure.
// A disconnected controller, unknown node or malformed reply is inconclusive.
func (c *Ctl) aiDelay(node, target string) (int, bool) {
	delay, known, _ := c.aiDelayDetail(context.Background(), node, target)
	return delay, known
}

// Same probe, with a short reason when the exit did not answer. The reason is
// shown to the user, so it must describe only what the core actually reported.
func (c *Ctl) aiDelayDetail(ctx context.Context, node, target string) (int, bool, string) {
	expected := "200"
	if strings.HasPrefix(node, "RM-Magpie-") {
		// A public HEAD on an API root may have no resource or no HEAD handler.
		expected = "200-299/404/405"
	}
	return c.aiDelayExpected(ctx, node, target, expected)
}

func (c *Ctl) aiDelayExpected(ctx context.Context, node, target, expected string) (int, bool, string) {
	q := url.Values{"url": {target}, "timeout": {"5000"}, "expected": {expected}}
	var result struct {
		Delay int `json:"delay"`
	}
	path := "/proxies/" + url.PathEscape(node)
	started := time.Now()
	if err := c.doContext(ctx, "GET", path+"/delay?"+q.Encode(), nil, &result); err != nil {
		var failure *controllerError
		if errors.As(err, &failure) {
			switch failure.status {
			case http.StatusGatewayTimeout:
				return 0, true, "检测超时"
			case http.StatusServiceUnavailable:
				return 0, true, "核心报告连接检测失败"
			}
		}
		return 0, false, "控制器未返回结果"
	}
	// Mihomo returns a positive delay even for a 403. Only the URL-specific
	// history records whether the expected HTTP status was actually received.
	var slot struct {
		Extra map[string]struct {
			History []struct {
				Time  time.Time `json:"time"`
				Delay *uint16   `json:"delay"`
			} `json:"history"`
		} `json:"extra"`
	}
	if result.Delay <= 0 || c.doContext(ctx, "GET", path, nil, &slot) != nil {
		return 0, false, "未能读取检测记录"
	}
	history := slot.Extra[target].History
	if len(history) == 0 {
		return 0, false, "暂无该目标的检测记录"
	}
	last := history[len(history)-1]
	if last.Delay == nil || last.Time.Before(started) || last.Time.After(time.Now()) {
		return 0, false, "检测记录不是本次结果"
	}
	// A status mismatch (including 401/403/429) is neither a transport
	// failure on the current slot nor a reason to accept the backup.
	if *last.Delay == 0 {
		return 0, false, aiUnexpected
	}
	if int(*last.Delay) != result.Delay {
		return 0, false, "检测记录不匹配"
	}
	return result.Delay, true, ""
}

func aiLeaf(name string, n ProxyInfo) bool {
	if name == "" || n.Name != name || n.All != nil || strings.HasPrefix(strings.ToUpper(name), "RM-") {
		return false
	}
	switch strings.ToUpper(name) {
	case "REJECT", "REJECT-DROP", "DIRECT", "GLOBAL", "PASS", "COMPATIBLE":
		return false
	}
	switch strings.ToLower(n.Type) {
	case "", "direct", "reject", "rejectdrop", "reject-drop", "pass", "passrule", "compatible", "dns", "smart", "select", "selector", "fallback", "urltest", "url-test", "loadbalance", "load-balance":
		return false
	}
	return true
}

type aiHealth struct {
	regions map[aiCandidate]geoSample
	pool    aiPoolHealth
	route   aiRoute
	fails   int
}

func (h *aiHealth) check(route aiRoute, target string, probe func(string, string) (int, bool)) (int, bool) {
	if h.route != route {
		*h = aiHealth{route: route}
	}
	// Provider-only nodes may not have their own controller endpoint. Test the
	// pinned slot, never the outer group (which could change mid-check).
	delay, known := probe(route.current, target)
	if !known || delay > 0 {
		h.fails = 0
		return delay, false
	}
	h.fails++
	if h.fails < 3 || route.backup == "" {
		return 0, false
	}
	backup, ok := probe(route.other, target)
	return 0, ok && backup > 0
}

func (e *Engine) watchAI(ctx context.Context) {
	health := map[string]*aiHealth{}
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	var previous *Ctl
	for {
		ctl := e.controller()
		if ctl != previous {
			clear(health)
			e.learning.bind(ctl, nil, e.now())
			previous = ctl
		}
		if ctl == nil || e.paused() {
			clear(health)
		} else {
			e.checkAI(ctx, ctl, health)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (c *Ctl) aiSnapshot() (map[string]ProxyInfo, error) {
	px, err := c.BaseProxies()
	if err != nil {
		return nil, err
	}
	for service := range aiTargets {
		_, legacy := px[service+"-v1"]
		if legacy || hasPool(px, service) {
			return c.withProviders(px, true)
		}
	}
	return nil, nil // No opt-in: skip the subscription query and all network tests.
}

func (e *Engine) checkAI(ctx context.Context, ctl *Ctl, health map[string]*aiHealth) {
	px, err := ctl.aiSnapshot()
	if err != nil {
		clear(health)
		return
	}
	e.learning.bind(ctl, px, e.now())
	var pools []string
	for service, target := range aiTargets {
		if ctx.Err() != nil || e.paused() || e.controller() != ctl {
			clear(health)
			return
		}
		if hasPool(px, service) {
			pools = append(pools, service)
			continue
		}
		route, ok := aiRouteFor(px, service)
		if !ok {
			delete(health, service)
			continue
		}
		h := health[service]
		if h == nil {
			h = new(aiHealth)
			health[service] = h
		}
		delay, change := h.check(route, target, ctl.aiDelay)
		if delay > 0 {
			e.logf("AI %s：当前路径 HTTPS %d ms", service, delay)
		} else if h.fails > 0 {
			e.logf("AI %s：当前路径连续 %d 次检测失败", service, h.fails)
		}
		if !change {
			continue
		}
		// The user or a profile reload may have changed either slot during the tests.
		fresh, err := ctl.aiSnapshot()
		now, valid := aiRouteFor(fresh, service)
		if err != nil || !valid || now != route || ctx.Err() != nil || e.paused() || e.controller() != ctl {
			delete(health, service)
			continue
		}
		if err := ctl.Select(route.group, route.other); err == nil {
			delete(health, service)
			e.logf("AI %s：新连接已切换到 %s", service, route.other)
		} else {
			e.logf("AI %s：切换失败，请检查核心分组", service)
		}
	}

	// A cold or unresponsive service must not hold up the other service. Only
	// this goroutine reads or updates the health map; workers own distinct rows.
	type result struct {
		service string
		health  *aiHealth
	}
	done := make(chan result, len(pools))
	for _, service := range pools {
		h := health[service]
		go func() {
			done <- result{service, e.checkPool(ctx, ctl, h, service, px)}
		}()
	}
	for range pools {
		x := <-done
		if x.health == nil {
			delete(health, x.service)
		} else {
			health[x.service] = x.health
		}
	}
}
