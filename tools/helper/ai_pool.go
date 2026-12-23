package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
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

// Stable, unauthenticated HTTPS endpoints for generic reachability. None of
// them depends on a learned target, so a first-use or new domain is ranked
// immediately. Expected statuses are explicit; a mismatch is not a transport
// failure (see aiDelayExpected). Lanes rotate across the list so multiple
// independent HTTPS services contribute to the score.
type aiProbeEndpoint struct {
	url string
	// expect204 requires the exact 204 No Content body of a generate_204
	// endpoint; false accepts any 2xx, 404 or 405, which suits plain files.
	expect204 bool
}

var defaultAIGenericProbes = []aiProbeEndpoint{
	{"https://www.gstatic.com/generate_204", true},
	{"https://clients3.google.com/generate_204", true},
	{"https://www.cloudflare.com/robots.txt", false},
	{"https://www.microsoft.com/robots.txt", false},
}

// Identity for ranking and for reading legacy v2 approvals.
type aiCandidate struct {
	Name     string `json:"name"`
	Provider string `json:"provider"`
	Type     string `json:"type"`
}

type aiPoolConfig struct {
	automatic bool
	Pin       *aiCandidate  `json:"pin,omitempty"`
	Excluded  []aiCandidate `json:"excluded,omitempty"`
	Nodes     []aiCandidate `json:"nodes"`
	Target    string        `json:"target"`
}

// Only a bare HTTPS origin. Never copy an API path, credentials or query into
// the controller's URL history. Keep this grammar in sync with ai_pools.py.
var aiOrigin = regexp.MustCompile(`^https://([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z]{2,63}/$`)

func (e *Engine) poolConfig(service string) aiPoolConfig {
	var cfg aiPoolConfig
	data, err := os.ReadFile(filepath.Join(e.cfg.DataDir, service+".json"))
	if os.IsNotExist(err) {
		return aiPoolConfig{Target: aiTargets[service], automatic: true}
	}
	var saved struct {
		Pin      *aiCandidate    `json:"pin"`
		Excluded []aiCandidate   `json:"excluded"`
		Target   *string         `json:"target"`
		Nodes    json.RawMessage `json:"nodes"`
	}
	if err != nil || json.Unmarshal(data, &saved) != nil || saved.Target == nil {
		return aiPoolConfig{}
	}
	// Invalid legacy approvals must not disable a valid v3 probe target.
	if json.Unmarshal(saved.Nodes, &cfg.Nodes) != nil || len(cfg.Nodes) > 12 {
		cfg.Nodes = nil
	}
	if saved.Pin != nil {
		if saved.Pin.Name == "" || saved.Pin.Type == "" {
			return aiPoolConfig{}
		}
		cfg.Pin = saved.Pin
	}
	cfg.Excluded = saved.Excluded
	cfg.Target = *saved.Target
	if cfg.Target == "" {
		cfg.Target = aiTargets[service]
		cfg.automatic = true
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
	e.writePoolFile(e.hintPath(service), aiHint{id.Name, id.Provider, id.Type, e.now().Unix()})
}

func (e *Engine) writePoolFile(path string, value any) {
	data, err := json.Marshal(value)
	if err != nil {
		return
	}
	tmp, err := os.CreateTemp(e.cfg.DataDir, ".ai-*.tmp")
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
		err = os.Rename(name, path)
	}
	if err != nil {
		os.Remove(name)
	}
}

type aiPoolRoute struct {
	smart      string
	adapterIDs []string
	pin        aiCandidate
	source     string
	bootstrap  bool
	current    string
	lanes      int
	target     string
	nodes      []aiCandidate
	prefer     string // remembered exit, tried first; never part of identity
}

func (r aiPoolRoute) equal(other aiPoolRoute) bool {
	return r.smart == other.smart && r.pin == other.pin && slices.Equal(r.adapterIDs, other.adapterIDs) &&
		r.source == other.source && r.bootstrap == other.bootstrap && r.lanes == other.lanes && r.current == other.current && r.target == other.target && slices.Equal(r.nodes, other.nodes)
}

func hasPool(px map[string]ProxyInfo, service string) bool {
	_, v2 := px[service+"-v2"]
	_, v3 := px[service+"-v3"]
	_, v4 := px[service+"-v4"]
	return v2 || v3 || v4
}

func poolRoute(px map[string]ProxyInfo, service string, cfg aiPoolConfig) (aiPoolRoute, bool) {
	if _, v4 := px[service+"-v4"]; v4 {
		return regionRoute(px, service, cfg)
	}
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
	r := aiPoolRoute{current: auto.Now, target: cfg.Target, lanes: 1}
	// Older cards have only one probe. Never share a selector between workers.
	for v3 && r.lanes < 4 {
		slot, exists := px[probeSlot(service, r.lanes)]
		if !exists || slot.Type != "Selector" || !slot.Hidden || !slices.Equal(slot.All, probe.All) || !slices.Contains(slot.All, slot.Now) {
			break
		}
		r.lanes++
	}
	seen := map[string]bool{}
	// v3 uses the live group, not the whole subscription or a saved shortlist.
	// Only v2 still requires the old name/provider/type approvals.
	for _, name := range outer.All[1:] {
		n := px[name]
		if cfg.Target == "" || seen[name] || !aiLeaf(name, n) {
			continue
		}
		id := aiCandidate{name, n.Provider, n.Type}
		if (v2 && !slices.Contains(cfg.Nodes, id)) || (v3 && slices.Contains(cfg.Excluded, id)) {
			continue
		}
		seen[name] = true
		r.nodes = append(r.nodes, id)
	}
	return r, true
}

func probeSlot(service string, lane int) string {
	if lane == 0 {
		return service + aiProbe
	}
	return fmt.Sprintf("%s%s%d", service, aiProbe, lane+1)
}

func (c *Ctl) poolDelay(ctx context.Context, slot, name, target string, bootstrap bool) aiResult {
	path := "/proxies/" + url.PathEscape(slot)
	pinned := func() bool {
		var p ProxyInfo
		return c.doContext(ctx, "GET", path, nil, &p) == nil && p.Now == name && p.Hidden && p.Type == "Selector"
	}
	if c.doContext(ctx, "PUT", path, map[string]string{"name": name}, nil) != nil || !pinned() {
		return aiResult{why: "无法确认检测通道"}
	}
	expected := "200-299/404/405"
	if bootstrap {
		expected = "204"
	}
	delay, known, why := c.aiDelayExpected(ctx, slot, target, expected)
	if !pinned() {
		return aiResult{why: "检测通道状态已变化"}
	}
	return aiResult{delay: delay, known: known, why: why}
}

// Reports are local, short-lived observations, not diagnoses of user requests.
// Never store a target URL or raw controller error in the report.
type aiReport struct {
	Source string `json:"source"`
	At     int64  `json:"at"`
	Route  string `json:"route"`
	Reason string `json:"reason"`
	Fails  int    `json:"fails"`
	Lanes  int    `json:"lanes"`
}

func (e *Engine) checkPool(ctx context.Context, ctl *Ctl, health *aiHealth, service string, px map[string]ProxyInfo) *aiHealth {
	r, ok := e.effectivePool(px, service)
	if !ok {
		return nil
	}
	if health == nil {
		health = new(aiHealth)
	}
	// Only the new card has isolated trace listeners. Legacy manual choices
	// remain user-owned; never promote an unverified legacy automatic exit.
	if r.smart == "" {
		if r.current != "REJECT" && ctx.Err() == nil && e.controller() == ctl && !e.paused() {
			if err := ctl.Select(service+aiAuto, "REJECT"); err != nil {
				e.logf("AI %s：旧版自动出口关闭失败", service)
			}
		}
		e.logf("AI %s：请更新并重载 Magpie.js 以启用地区筛选", service)
		return nil
	}
	active := func() bool { return ctx.Err() == nil && !e.paused() && e.controller() == ctl }
	before := r
	now := e.now()
	lookup := func(lane int, name string) string {
		if !active() {
			return ""
		}
		return e.cfg.aiGeo.lookup(ctx, ctl, service, lane, name)
	}
	// Close a disqualified live exit before waiting for a large subscription.
	// Re-read the selector after closing so the same tick can cold-start a backup.
	previous := r.current
	var liveCode string
	if previous != "REJECT" {
		var pinMatches bool
		for _, id := range r.nodes {
			if id.Name == previous {
				pinMatches = r.pin == (aiCandidate{}) || r.pin == id
				liveCode = lookup(0, previous)
				break
			}
		}
		if !pinMatches || !slices.Contains(regionPolicy[service], liveCode) {
			fresh, err := ctl.aiSnapshot()
			latest, valid := e.effectivePool(fresh, service)
			if err != nil || !valid || !before.equal(latest) || !active() {
				return nil
			}
			if err := ctl.Select(service+aiGeoAuto, "REJECT"); err != nil {
				e.logf("AI %s：地区未通过，关闭出口失败", service)
				return nil
			}
			fresh, err = ctl.aiSnapshot()
			r, valid = e.effectivePool(fresh, service)
			if err != nil || !valid || r.smart == "" || r.current != "REJECT" || !active() {
				return nil
			}
			before = r
			delete(health.regions, health.pool.idOf(r, previous))
		}
	}
	r, regions := health.screenRegions(ctx, service, r, now, func(lane int, name string) string {
		if name == previous {
			return liveCode
		}
		return lookup(lane, name)
	})
	if !active() {
		return nil
	}
	h := &health.pool
	if r.current == "REJECT" && r.prefer == "" && r.source != "learning" {
		if hint := e.poolHint(service); slices.Contains(r.nodes, hint) {
			r.prefer = hint.Name
		}
	}
	endpoints := e.cfg.aiGenericProbes
	if len(endpoints) == 0 {
		endpoints = defaultAIGenericProbes
	}
	e.feedFlowEvidence(service, r, h)
	probeCtx, stop := context.WithCancel(ctx)
	defer stop()
	choice, result := h.choose(probeCtx, r, now, func(call context.Context, lane int, name string) aiResult {
		var outer ProxyInfo
		if call.Err() != nil {
			return aiResult{}
		}
		if !active() || ctl.doContext(call, "GET", "/proxies/"+url.PathEscape(service), nil, &outer) != nil || outer.Now != service+aiGeoAuto {
			if call.Err() == nil {
				stop()
			}
			return aiResult{}
		}
		slot := probeSlot(service, lane)
		// Generic reachability is the primary signal for every node, available
		// before any target is learned. Rotate endpoints by lane so multiple
		// independent HTTPS services contribute to the score.
		generic := endpoints[lane%len(endpoints)]
		g := ctl.poolDelay(call, slot, name, generic.url, generic.expect204)
		res := aiResult{knownGeneric: g.known, genericDelay: g.delay}
		// rejected means an anonymous probe got an unexpected HTTP status;
		// it is inconclusive, never a positive candidate score.
		rejected := !g.known && g.why == aiUnexpected
		// The learned target is an extra weighted signal, never the only one.
		// Probe it for every node every round so target evidence never depends
		// on the generic outcome; an unexpected status is inconclusive, not a
		// transport failure (see mergeProbe).
		targetUnexpected := false
		if r.target != "" && !r.bootstrap && r.source != "ambiguous" {
			t := ctl.poolDelay(call, slot, name, r.target, false)
			res = mergeProbe(g, t)
			res.knownGeneric, res.genericDelay = g.known, g.delay
			targetUnexpected = !t.known && t.why == aiUnexpected
			rejected = targetUnexpected
		} else {
			res.delay, res.known, res.why = g.delay, g.known, g.why
		}
		// A status rejection (401/403/429) is inconclusive: an anonymous probe
		// cannot judge account access, so it never grows the failure streak and
		// never moves the user's traffic. Only an explicit transport failure
		// (timeout, refused connection) demotes the current exit; real account
		// problems surface through the traffic evidence loop instead.
		//
		// Coming back from a manual pin, an authenticated relay may reject
		// anonymous HEAD. Only re-test the recently observed, eligible node;
		// never treat the HTTP rejection itself as positive API evidence, and
		// never score the provisional check. A rejection is inconclusive and a
		// generic pass alongside it still carries a positive delay; only an
		// explicit transport failure (known, delay 0) skips the neutral re-test.
		if r.current == "REJECT" && name == r.prefer && rejected && !(res.known && res.delay == 0) && e.observedExit(service, r, name) {
			if neutral := ctl.poolDelay(call, slot, name, e.cfg.aiBootstrapURL, true); neutral.passed() {
				return aiResult{delay: neutral.delay, known: true, why: aiProvisional, knownTransfer: true}
			}
		}
		if name == r.current && r.source == "ambiguous" {
			return aiResult{why: "多个目标同时活跃，保留当前出口"}
		}
		// In-flight transfers are protected from probe noise, but metadata
		// evidence of stalled new connections overrides the protection.
		if name == r.current && res.known && !res.passed() && !h.flowDemoted(r.current, now) && e.recentAITransfer(service, r) {
			if targetUnexpected || !e.observedExit(service, r, name) {
				return aiResult{why: "检测失败，但专线仍在接收数据"}
			}
		}
		return res
	})
	if probeCtx.Err() != nil || !active() {
		return nil
	}
	// A cached backup can be scored, but never activated on stale evidence.
	if choice != "" && choice != "REJECT" {
		id := h.idOf(r, choice)
		s := health.regions[id]
		if !s.at.Equal(now) || e.now().Sub(s.at) >= geoTTL {
			s.code, s.at = lookup(0, choice), e.now()
			health.regions[id] = s
			ok := slices.Contains(regionPolicy[service], s.code)
			regions[geoKey(id)] = geoVerdict{s.code, ok}
			if !ok {
				choice, result.why = "", "候选出口地区复核未通过"
			}
		}
	}
	// Discard the batch on manual selection, profile reload or settings change.
	fresh, err := ctl.aiSnapshot()
	latest, valid := e.effectivePool(fresh, service)
	if err != nil || !valid || !before.equal(latest) || !active() {
		return nil
	}
	source := r.source
	why := result.why
	if result.knownTransfer && choice == r.current && !e.observedExit(service, r, choice) {
		return nil
	}
	if choice != "" && choice != "REJECT" && r.current != "REJECT" && !h.flowDemoted(r.current, now) && e.recentAITransfer(service, r) {
		if !e.observedExit(service, r, r.current) {
			choice, h.fails, why = "", 0, "检测失败，但专线仍在接收数据"
		}
	}
	if r.source == "bootstrap" && r.current != "REJECT" && choice == "" && why == "" && now.Sub(h.started) >= 3*time.Minute {
		why = "尚未识别实际目标，持续失败时可在专线设置指定域名"
	}
	if choice == "" && r.current == "REJECT" && why == "" {
		why = "首轮检测未完成"
	}
	if len(r.nodes) == 0 {
		why = "暂无符合地区要求的节点"
		if r.pin != (aiCandidate{}) {
			why = "固定节点缺失、已排除或地区未通过"
		}
	}
	if choice != "" {
		if ctl.Select(service+aiGeoAuto, choice) != nil {
			why = "智能出口写入失败"
		} else {
			h.route.current, h.fails = choice, 0
			if choice != "REJECT" && !result.knownTransfer {
				why = ""
			}
			e.logf("AI %s：智能优选已更新，%d 个节点，拒绝连接 %t", service, len(r.nodes), choice == "REJECT")
		}
	}
	if why != "" {
		e.logf("AI %s：%s，连续明确失败 %d 次", service, why, h.fails)
	} else if !r.bootstrap && r.source != "learning" && (choice != "" || h.hinted.IsZero() || now.Sub(h.hinted) >= 24*time.Hour) {
		for _, id := range r.nodes {
			if id.Name == h.route.current {
				e.saveHint(service, id)
				h.hinted = now
				break
			}
		}
	}
	stamp := fmt.Sprintf("%x", sha256.Sum256([]byte(h.route.current)))
	report := struct {
		aiReport
		Regions map[string]geoVerdict `json:"regions"`
	}{aiReport{source, e.now().Unix(), stamp, why, h.fails, r.lanes}, regions}
	e.writePoolFile(filepath.Join(e.cfg.DataDir, service+".probe.json"), report)
	return health
}
