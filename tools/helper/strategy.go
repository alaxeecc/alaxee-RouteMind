package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	webStrategyGroup = "RouteMind-Web"
	idmStrategyGroup = "RouteMind-IDM"
	defaultHealthURL = "https://www.gstatic.com/generate_204"
)

var defaultWebProbeURLs = []string{
	"https://www.gstatic.com/generate_204",
	"https://github.com/robots.txt",
	"https://www.cloudflare.com/cdn-cgi/trace",
}

// StrategyOptions describes only the policy RouteMind owns. The caller must
// explicitly invoke ApplyStrategy before any running Mihomo configuration is
// changed.
type StrategyOptions struct {
	WebDomains     []string `json:"webDomains,omitempty"`
	WebProcesses   []string `json:"webProcesses,omitempty"`
	IDMProcesses   []string `json:"idmProcesses,omitempty"`
	IDMDomains     []string `json:"idmDomains,omitempty"`
	IDMRules       []string `json:"idmRules,omitempty"`
	WebFallback    string   `json:"webFallback,omitempty"`
	IDMFallback    string   `json:"idmFallback,omitempty"`
	HealthURL      string   `json:"healthUrl,omitempty"`
	WebHealthURL   string   `json:"webHealthUrl,omitempty"`
	WebProbeURLs   []string `json:"webProbeUrls,omitempty"`
	IDMHealthURL   string   `json:"idmHealthUrl,omitempty"`
	Interval       int      `json:"interval,omitempty"`
	Timeout        int      `json:"timeout,omitempty"`
	MaxFailedTimes int      `json:"maxFailedTimes,omitempty"`
}

func DefaultStrategyOptions() StrategyOptions {
	return StrategyOptions{
		WebProcesses:   []string{"chrome.exe", "msedge.exe", "firefox.exe"},
		IDMProcesses:   []string{"IDMan.exe", "IDMan64.exe"},
		HealthURL:      defaultHealthURL,
		Interval:       300,
		Timeout:        5000,
		MaxFailedTimes: 5,
	}
}

type ProxyGroupConfig struct {
	Name            string   `json:"name"`
	Type            string   `json:"type"`
	Proxies         []string `json:"proxies"`
	URL             string   `json:"url"`
	Interval        int      `json:"interval"`
	Lazy            bool     `json:"lazy"`
	DefaultSelected string   `json:"default-selected,omitempty"`
	EmptyFallback   string   `json:"empty-fallback,omitempty"`
	Timeout         int      `json:"timeout"`
	MaxFailedTimes  int      `json:"max-failed-times"`
	ExpectedStatus  string   `json:"expected-status"`
}

type StrategyPolicy struct {
	Groups []ProxyGroupConfig `json:"groups"`
	Rules  []string           `json:"rules"`
}

func normalizedStrategyOptions(options StrategyOptions) StrategyOptions {
	defaults := DefaultStrategyOptions()
	if options.HealthURL == "" {
		options.HealthURL = defaults.HealthURL
	}
	if options.WebHealthURL == "" {
		options.WebHealthURL = options.HealthURL
	}
	if options.IDMHealthURL == "" {
		options.IDMHealthURL = options.HealthURL
	}
	if options.Interval <= 0 {
		options.Interval = defaults.Interval
	}
	if options.Timeout <= 0 {
		options.Timeout = defaults.Timeout
	}
	if options.MaxFailedTimes <= 0 {
		options.MaxFailedTimes = defaults.MaxFailedTimes
	}
	if len(options.WebProcesses) == 0 {
		options.WebProcesses = defaults.WebProcesses
	}
	if len(options.IDMProcesses) == 0 {
		options.IDMProcesses = defaults.IDMProcesses
	}
	return options
}

func chooseSelected(preferred string, candidates []string) string {
	if preferred != "" {
		for _, candidate := range candidates {
			if candidate == preferred {
				return preferred
			}
		}
	}
	return candidates[0]
}

func chooseEmptyFallback(preferred string) string {
	if preferred != "" {
		return preferred
	}
	return "DIRECT"
}

func isConcreteProxy(name string) bool {
	upper := strings.ToUpper(strings.TrimSpace(name))
	if upper == "DIRECT" || upper == "REJECT" || upper == "PASS" {
		return false
	}
	if strings.HasPrefix(upper, "REJECT-") || strings.HasPrefix(upper, "PASS-") {
		return false
	}
	return true
}

func filterConcreteCandidates(candidates []string) []string {
	var out []string
	for _, candidate := range uniqueNonEmpty(candidates) {
		if isConcreteProxy(candidate) {
			out = append(out, candidate)
		}
	}
	return out
}

func buildStrategyPolicy(options StrategyOptions, webCandidates, idmCandidates []string) (StrategyPolicy, error) {
	options = normalizedStrategyOptions(options)
	webCandidates = filterConcreteCandidates(webCandidates)
	idmCandidates = filterConcreteCandidates(idmCandidates)
	if len(webCandidates) == 0 || len(idmCandidates) == 0 {
		return StrategyPolicy{}, errors.New("没有通过健康探测的网页或 IDM 代理节点")
	}
	webSelected := chooseSelected(options.WebFallback, webCandidates)
	idmSelected := chooseSelected(options.IDMFallback, idmCandidates)
	web := ProxyGroupConfig{
		Name:            webStrategyGroup,
		Type:            "fallback",
		Proxies:         append([]string(nil), webCandidates...),
		URL:             options.WebHealthURL,
		Interval:        options.Interval,
		Lazy:            false,
		DefaultSelected: webSelected,
		EmptyFallback:   chooseEmptyFallback(options.WebFallback),
		Timeout:         options.Timeout,
		MaxFailedTimes:  options.MaxFailedTimes,
		ExpectedStatus:  "204",
	}
	idm := web
	idm.Name = idmStrategyGroup
	idm.URL = options.IDMHealthURL
	idm.Proxies = append([]string(nil), idmCandidates...)
	idm.DefaultSelected = idmSelected
	idm.EmptyFallback = chooseEmptyFallback(options.IDMFallback)
	rules := strategyRules(options)
	return StrategyPolicy{Groups: []ProxyGroupConfig{web, idm}, Rules: rules}, nil
}

// BuildStrategyPolicy keeps the pure policy builder useful to callers that
// already supplied an ordered candidate list. BuildStrategy performs live
// health ranking before calling this function.
func BuildStrategyPolicy(options StrategyOptions, candidates []string) (StrategyPolicy, error) {
	return buildStrategyPolicy(options, candidates, candidates)
}

func strategyRules(options StrategyOptions) []string {
	options = normalizedStrategyOptions(options)
	rules := []string{"GEOSITE,CN,DIRECT", "GEOIP,CN,DIRECT"}
	for _, process := range uniqueNonEmpty(options.IDMProcesses) {
		rules = append(rules, "PROCESS-NAME,"+process+","+idmStrategyGroup)
	}
	for _, domain := range uniqueNonEmpty(options.IDMDomains) {
		rules = append(rules, "DOMAIN-SUFFIX,"+domain+","+idmStrategyGroup)
	}
	for _, rule := range uniqueNonEmpty(options.IDMRules) {
		rules = append(rules, strings.TrimSuffix(rule, ",")+","+idmStrategyGroup)
	}
	for _, process := range uniqueNonEmpty(options.WebProcesses) {
		rules = append(rules, "PROCESS-NAME,"+process+","+webStrategyGroup)
	}
	for _, domain := range uniqueNonEmpty(options.WebDomains) {
		rules = append(rules, "DOMAIN-SUFFIX,"+domain+","+webStrategyGroup)
	}
	return rules
}

func uniqueNonEmpty(values []string) []string {
	seen := make(map[string]struct{}, len(values))
	out := make([]string, 0, len(values))
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}
		if _, ok := seen[value]; ok {
			continue
		}
		seen[value] = struct{}{}
		out = append(out, value)
	}
	return out
}

type ProxyState struct {
	Name          string                      `json:"name"`
	Type          string                      `json:"type"`
	Alive         bool                        `json:"alive"`
	Now           string                      `json:"now"`
	Fixed         string                      `json:"fixed"`
	All           []string                    `json:"all"`
	TestURL       string                      `json:"testUrl"`
	EmptyFallback string                      `json:"emptyFallback"`
	History       []delaySample               `json:"history"`
	Extra         map[string]ProxyHealthState `json:"extra"`
}

type delaySample struct {
	Time  time.Time `json:"time"`
	Delay int       `json:"delay"`
}

type ProxyHealthState struct {
	Alive   bool          `json:"alive"`
	History []delaySample `json:"history"`
}

type StrategyGroupStatus struct {
	Name        string   `json:"name"`
	Type        string   `json:"type"`
	Current     string   `json:"current,omitempty"`
	Fixed       string   `json:"fixed,omitempty"`
	Fallback    string   `json:"fallback,omitempty"`
	Candidates  []string `json:"candidates"`
	Unavailable []string `json:"unavailable,omitempty"`
	Failure     string   `json:"failure,omitempty"`
}

type StrategyStatus struct {
	Applied bool                `json:"applied"`
	Failure string              `json:"failure,omitempty"`
	Web     StrategyGroupStatus `json:"web"`
	IDM     StrategyGroupStatus `json:"idm"`
}

type StrategySnapshot struct {
	ProxyGroupsPresent bool     `json:"proxyGroupsPresent"`
	ProxyGroups        []any    `json:"proxyGroups,omitempty"`
	RulesPresent       bool     `json:"rulesPresent"`
	Rules              []string `json:"rules,omitempty"`
	ConfigPath         string   `json:"configPath,omitempty"`
	ConfigSHA256       string   `json:"configSha256,omitempty"`
	ProxyGroupsYAML    string   `json:"proxyGroupsYaml,omitempty"`
	RulesYAML          string   `json:"rulesYaml,omitempty"`
}

type strategyState struct {
	Version  int              `json:"version"`
	Snapshot StrategySnapshot `json:"snapshot"`
	Policy   StrategyPolicy   `json:"policy,omitempty"`
	Options  StrategyOptions  `json:"options,omitempty"`
}

const (
	strategyStateVersion       = 2
	legacyStrategyStateVersion = 1
	strategyMonitorInterval    = 20 * time.Second
	strategyReselectCooldown   = 5 * time.Minute
	strategySlowConfirmations  = 3
	strategySlowFactor         = 1.5
	strategySlowDelta          = 150
	strategyBetterDelta        = 50
	strategyProbeConcurrency   = 4
)

func (c *Ctl) ProxyStates(ctx context.Context) (map[string]ProxyState, error) {
	var response struct {
		Proxies map[string]ProxyState `json:"proxies"`
	}
	if err := c.do(ctx, http.MethodGet, "/proxies", &response); err != nil {
		return nil, err
	}
	if response.Proxies == nil {
		return nil, errors.New("Mihomo /proxies 响应缺少 proxies")
	}
	for name, state := range response.Proxies {
		if state.Name == "" {
			state.Name = name
			response.Proxies[name] = state
		}
	}
	return response.Proxies, nil
}

func proxyCandidates(states map[string]ProxyState) []string {
	var names []string
	for name, state := range states {
		if !isConcreteProxyState(name, state) {
			continue
		}
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func isConcreteProxyState(name string, state ProxyState) bool {
	if state.Type == "" || isPolicyGroup(state.Type) || !isConcreteProxy(name) {
		return false
	}
	typeName := strings.ToLower(strings.NewReplacer("-", "", "_", "", " ", "").Replace(state.Type))
	switch typeName {
	case "direct", "reject", "pass", "passrule", "rejectdrop", "compatible":
		return false
	default:
		return true
	}
}

func isPolicyGroup(kind string) bool {
	switch strings.ToLower(kind) {
	case "selector", "urltest", "url-test", "fallback", "loadbalance", "load-balance", "relay", "smart":
		return true
	default:
		return false
	}
}

func (c *Ctl) BuildStrategy(ctx context.Context, options StrategyOptions) (StrategyPolicy, error) {
	options = normalizedStrategyOptions(options)
	states, err := c.ProxyStates(ctx)
	if err != nil {
		return StrategyPolicy{}, err
	}
	candidates := proxyCandidates(states)
	if len(candidates) == 0 {
		return StrategyPolicy{}, errors.New("没有可用于 RouteMind 策略组的真实代理节点")
	}
	webCandidates, err := c.rankWebCandidates(ctx, candidates, webProbeURLs(options), options.Timeout)
	if err != nil {
		return StrategyPolicy{}, err
	}
	idmCandidates, err := c.rankCandidates(ctx, candidates, options.IDMHealthURL, options.Timeout, "IDM")
	if err != nil {
		return StrategyPolicy{}, err
	}
	return buildStrategyPolicy(options, webCandidates, idmCandidates)
}

type candidateScore struct {
	name    string
	delay   int
	success int
	probes  int
}

func webProbeURLs(options StrategyOptions) []string {
	if len(options.WebProbeURLs) > 0 {
		return uniqueNonEmpty(options.WebProbeURLs)
	}
	if options.WebHealthURL != "" && options.WebHealthURL != defaultHealthURL {
		return []string{options.WebHealthURL}
	}
	return append([]string(nil), defaultWebProbeURLs...)
}

func medianInt(values []int) int {
	if len(values) == 0 {
		return 0
	}
	sorted := append([]int(nil), values...)
	sort.Ints(sorted)
	return sorted[(len(sorted)-1)/2]
}

// rankWebCandidates measures each concrete node through several real HTTPS
// responses exposed by Mihomo's delay API. This is application-layer timing,
// rather than one ICMP-like probe, and requires a majority of probes to pass.
func (c *Ctl) rankWebCandidates(ctx context.Context, candidates, probeURLs []string, timeout int) ([]string, error) {
	scores, err := c.rankWebCandidateScores(ctx, candidates, probeURLs, timeout, 1)
	if err != nil {
		return nil, err
	}
	ordered := make([]string, 0, len(scores))
	for _, score := range scores {
		ordered = append(ordered, score.name)
	}
	return ordered, nil
}

func (c *Ctl) rankWebCandidateScores(ctx context.Context, candidates, probeURLs []string, timeout, concurrency int) ([]candidateScore, error) {
	probeURLs = uniqueNonEmpty(probeURLs)
	if len(probeURLs) == 0 {
		return nil, errors.New("网页应用层探测 URL 为空")
	}
	if len(candidates) == 0 {
		return nil, errors.New("没有可探测的网页代理节点")
	}
	if concurrency < 1 {
		concurrency = 1
	}
	if concurrency > len(candidates) {
		concurrency = len(candidates)
	}
	minimumSuccess := (len(probeURLs) + 1) / 2
	scores := make([]candidateScore, 0, len(candidates))
	results := make(chan candidateScore, len(candidates))
	jobs := make(chan string)
	var workers sync.WaitGroup
	for worker := 0; worker < concurrency; worker++ {
		workers.Add(1)
		go func() {
			defer workers.Done()
			for candidate := range jobs {
				delays := make([]int, 0, len(probeURLs))
				for _, probeURL := range probeURLs {
					delay, err := c.proxyDelay(ctx, candidate, probeURL, timeout)
					if err == nil && delay > 0 {
						delays = append(delays, delay)
					}
				}
				if len(delays) >= minimumSuccess {
					results <- candidateScore{name: candidate, delay: medianInt(delays), success: len(delays), probes: len(probeURLs)}
				}
			}
		}()
	}
	for _, candidate := range candidates {
		jobs <- candidate
	}
	close(jobs)
	workers.Wait()
	close(results)
	for score := range results {
		scores = append(scores, score)
	}
	if len(scores) == 0 {
		return nil, errors.New("没有通过网页应用层探测的代理节点")
	}
	sort.SliceStable(scores, func(i, j int) bool {
		if scores[i].success != scores[j].success {
			return scores[i].success > scores[j].success
		}
		if scores[i].delay != scores[j].delay {
			return scores[i].delay < scores[j].delay
		}
		return scores[i].name < scores[j].name
	})
	return scores, nil
}

func (c *Ctl) rankCandidates(ctx context.Context, candidates []string, healthURL string, timeout int, label string) ([]string, error) {
	scores, err := c.rankCandidateScores(ctx, candidates, healthURL, timeout, label, 1)
	if err != nil {
		return nil, err
	}
	ordered := make([]string, 0, len(scores))
	for _, score := range scores {
		ordered = append(ordered, score.name)
	}
	return ordered, nil
}

func (c *Ctl) rankCandidateScores(ctx context.Context, candidates []string, healthURL string, timeout int, label string, concurrency int) ([]candidateScore, error) {
	if len(candidates) == 0 {
		return nil, fmt.Errorf("没有可探测的%s代理节点", label)
	}
	if concurrency < 1 {
		concurrency = 1
	}
	if concurrency > len(candidates) {
		concurrency = len(candidates)
	}
	scores := make([]candidateScore, 0, len(candidates))
	results := make(chan candidateScore, len(candidates))
	jobs := make(chan string)
	var workers sync.WaitGroup
	for worker := 0; worker < concurrency; worker++ {
		workers.Add(1)
		go func() {
			defer workers.Done()
			for candidate := range jobs {
				delay, err := c.proxyDelay(ctx, candidate, healthURL, timeout)
				if err == nil && delay > 0 {
					results <- candidateScore{name: candidate, delay: delay, success: 1, probes: 1}
				}
			}
		}()
	}
	for _, candidate := range candidates {
		jobs <- candidate
	}
	close(jobs)
	workers.Wait()
	close(results)
	for score := range results {
		scores = append(scores, score)
	}
	if len(scores) == 0 {
		return nil, fmt.Errorf("没有通过%s健康延迟探测的代理节点", label)
	}
	sort.SliceStable(scores, func(i, j int) bool {
		if scores[i].delay == scores[j].delay {
			return scores[i].name < scores[j].name
		}
		return scores[i].delay < scores[j].delay
	})
	return scores, nil
}

func (c *Ctl) proxyDelay(ctx context.Context, candidate, healthURL string, timeout int) (int, error) {
	query := url.Values{}
	query.Set("url", healthURL)
	query.Set("timeout", strconv.Itoa(timeout))
	path := "/proxies/" + url.PathEscape(candidate) + "/delay?" + query.Encode()
	var response struct {
		Delay int `json:"delay"`
	}
	if err := c.do(ctx, http.MethodGet, path, &response); err != nil {
		return 0, err
	}
	if response.Delay <= 0 {
		return 0, errors.New("代理延迟探测返回无效结果")
	}
	return response.Delay, nil
}

func (c *Ctl) ApplyStrategy(ctx context.Context, options StrategyOptions) error {
	_, err := c.ApplyStrategyWithSnapshot(ctx, options)
	return err
}

// CaptureStrategySnapshot reads the fields RouteMind owns without changing
// Mihomo. Callers can persist the result before applying a policy so a helper
// restart still has enough information to restore the original configuration.
func (c *Ctl) CaptureStrategySnapshot(ctx context.Context) (StrategySnapshot, error) {
	var config map[string]any
	if err := c.do(ctx, http.MethodGet, "/configs", &config); err != nil {
		return StrategySnapshot{}, err
	}
	if config == nil {
		return StrategySnapshot{}, errors.New("Mihomo /configs 响应为空")
	}
	groupsRaw, groupsPresent := config["proxy-groups"]
	rulesRaw, rulesPresent := config["rules"]
	if !groupsPresent && !rulesPresent {
		if c.configPath == "" {
			return StrategySnapshot{}, errors.New("Mihomo /configs 未返回 proxy-groups 或 rules，且未找到核心配置文件")
		}
		original, readErr := os.ReadFile(c.configPath)
		if readErr != nil {
			return StrategySnapshot{}, fmt.Errorf("无法读取 Mihomo 核心配置文件：%w", readErr)
		}
		groupsSection, groupsPresent := topLevelSection(string(original), "proxy-groups")
		rulesSection, rulesPresent := topLevelSection(string(original), "rules")
		if !groupsPresent && !rulesPresent {
			return StrategySnapshot{}, errors.New("Mihomo 核心配置文件未包含可保留的 proxy-groups 或 rules")
		}
		return StrategySnapshot{
			ProxyGroupsPresent: groupsPresent,
			RulesPresent:       rulesPresent,
			ConfigPath:         c.configPath,
			ConfigSHA256:       configSHA256(original),
			ProxyGroupsYAML:    groupsSection,
			RulesYAML:          rulesSection,
		}, nil
	}
	snapshot := StrategySnapshot{ProxyGroupsPresent: groupsPresent, RulesPresent: rulesPresent}
	if groupsPresent {
		var ok bool
		snapshot.ProxyGroups, ok = groupsRaw.([]any)
		if !ok {
			return StrategySnapshot{}, errors.New("Mihomo /configs 的 proxy-groups 格式不完整")
		}
	}
	if rulesPresent {
		encoded, marshalErr := json.Marshal(rulesRaw)
		if marshalErr != nil {
			return StrategySnapshot{}, marshalErr
		}
		if unmarshalErr := json.Unmarshal(encoded, &snapshot.Rules); unmarshalErr != nil {
			return StrategySnapshot{}, errors.New("Mihomo /configs 的 rules 格式不完整")
		}
	}
	return snapshot, nil
}

// ApplyStrategyWithSnapshot updates only the running Mihomo configuration and
// returns the owned fields needed for a later restore.
func (c *Ctl) ApplyStrategyWithSnapshot(ctx context.Context, options StrategyOptions) (StrategySnapshot, error) {
	policy, err := c.BuildStrategy(ctx, options)
	if err != nil {
		return StrategySnapshot{}, err
	}
	return c.applyStrategyWithPolicy(ctx, policy)
}

// ApplyStrategyPolicy writes an already-ranked policy without replacing the
// caller's original recovery snapshot.
func (c *Ctl) ApplyStrategyPolicy(ctx context.Context, policy StrategyPolicy) error {
	_, err := c.applyStrategyWithPolicy(ctx, policy)
	return err
}

func (c *Ctl) applyStrategyWithPolicy(ctx context.Context, policy StrategyPolicy) (StrategySnapshot, error) {
	var config map[string]any
	if err := c.do(ctx, http.MethodGet, "/configs", &config); err != nil {
		return StrategySnapshot{}, err
	}
	if config == nil {
		return StrategySnapshot{}, errors.New("Mihomo /configs 响应为空")
	}
	groupsRaw, groupsPresent := config["proxy-groups"]
	rulesRaw, rulesPresent := config["rules"]
	if !groupsPresent && !rulesPresent {
		if c.configPath == "" {
			return StrategySnapshot{}, errors.New("Mihomo /configs 未返回 proxy-groups 或 rules，且未找到核心配置文件")
		}
		original, readErr := os.ReadFile(c.configPath)
		if readErr != nil {
			return StrategySnapshot{}, fmt.Errorf("无法读取 Mihomo 核心配置文件：%w", readErr)
		}
		groupsSection, groupsPresent := topLevelSection(string(original), "proxy-groups")
		rulesSection, rulesPresent := topLevelSection(string(original), "rules")
		if !groupsPresent && !rulesPresent {
			return StrategySnapshot{}, errors.New("Mihomo 核心配置文件未包含可保留的 proxy-groups 或 rules")
		}
		payload, patchErr := patchConfigYAML(original, policy)
		if patchErr != nil {
			return StrategySnapshot{}, patchErr
		}
		snapshot := StrategySnapshot{
			ProxyGroupsPresent: groupsPresent,
			RulesPresent:       rulesPresent,
			ConfigPath:         c.configPath,
			ConfigSHA256:       configSHA256(original),
			ProxyGroupsYAML:    groupsSection,
			RulesYAML:          rulesSection,
		}
		body := map[string]string{"path": "", "payload": string(payload)}
		if err := c.doJSON(ctx, http.MethodPut, "/configs?force=true", body, nil); err != nil {
			return StrategySnapshot{}, err
		}
		return snapshot, nil
	}
	snapshot := StrategySnapshot{ProxyGroupsPresent: groupsPresent, RulesPresent: rulesPresent}
	if groupsPresent {
		var ok bool
		snapshot.ProxyGroups, ok = groupsRaw.([]any)
		if !ok {
			return StrategySnapshot{}, errors.New("Mihomo /configs 的 proxy-groups 格式不完整")
		}
	}
	if rulesPresent {
		encoded, marshalErr := json.Marshal(rulesRaw)
		if marshalErr != nil {
			return StrategySnapshot{}, marshalErr
		}
		if unmarshalErr := json.Unmarshal(encoded, &snapshot.Rules); unmarshalErr != nil {
			return StrategySnapshot{}, errors.New("Mihomo /configs 的 rules 格式不完整")
		}
	}
	groups := make([]any, 0)
	if groupsPresent {
		groups = append(groups, snapshot.ProxyGroups...)
	}
	filteredGroups := groups[:0]
	for _, raw := range groups {
		var group struct {
			Name string `json:"name"`
		}
		encoded, marshalErr := json.Marshal(raw)
		if marshalErr != nil {
			return StrategySnapshot{}, marshalErr
		}
		if unmarshalErr := json.Unmarshal(encoded, &group); unmarshalErr != nil {
			return StrategySnapshot{}, unmarshalErr
		}
		if group.Name != webStrategyGroup && group.Name != idmStrategyGroup {
			filteredGroups = append(filteredGroups, raw)
		}
	}
	for _, group := range policy.Groups {
		filteredGroups = append(filteredGroups, group)
	}
	config["proxy-groups"] = filteredGroups
	config["rules"] = mergeStrategyRules(config["rules"], policy.Rules)
	payload, err := json.Marshal(config)
	if err != nil {
		return StrategySnapshot{}, err
	}
	body := map[string]string{"path": "", "payload": string(payload)}
	if err := c.doJSON(ctx, http.MethodPut, "/configs?force=true", body, nil); err != nil {
		if rollbackErr := c.restoreStrategySnapshot(ctx, snapshot); rollbackErr != nil {
			return StrategySnapshot{}, fmt.Errorf("应用策略失败：%w，回滚失败：%v", err, rollbackErr)
		}
		return StrategySnapshot{}, err
	}
	return snapshot, nil
}

func (c *Ctl) restoreStrategySnapshot(ctx context.Context, snapshot StrategySnapshot) error {
	if snapshot.ConfigPath != "" {
		current, err := os.ReadFile(snapshot.ConfigPath)
		if err != nil {
			return fmt.Errorf("无法读取 Mihomo 核心配置文件：%w", err)
		}
		if snapshot.ConfigSHA256 != "" && configSHA256(current) != snapshot.ConfigSHA256 {
			return errors.New("Mihomo 核心配置文件在策略应用后发生变化，拒绝覆盖恢复")
		}
		payload, err := restoreConfigYAML(current, snapshot)
		if err != nil {
			return err
		}
		return c.doJSON(ctx, http.MethodPut, "/configs?force=true", map[string]string{"path": "", "payload": string(payload)}, nil)
	}
	var config map[string]any
	if err := c.do(ctx, http.MethodGet, "/configs", &config); err != nil {
		return err
	}
	if snapshot.ProxyGroupsPresent {
		config["proxy-groups"] = snapshot.ProxyGroups
	} else {
		delete(config, "proxy-groups")
	}
	if snapshot.RulesPresent {
		config["rules"] = snapshot.Rules
	} else {
		delete(config, "rules")
	}
	payload, err := json.Marshal(config)
	if err != nil {
		return err
	}
	return c.doJSON(ctx, http.MethodPut, "/configs?force=true", map[string]string{"path": "", "payload": string(payload)}, nil)
}

func (c *Ctl) RestoreStrategy(ctx context.Context, snapshot StrategySnapshot) error {
	return c.restoreStrategySnapshot(ctx, snapshot)
}

func configSHA256(data []byte) string {
	sum := sha256.Sum256(data)
	return fmt.Sprintf("%x", sum[:])
}

func topLevelSection(text, key string) (string, bool) {
	start, end, ok := topLevelSectionRange(text, key)
	if !ok {
		return "", false
	}
	return text[start:end], true
}

func topLevelSectionRange(text, key string) (int, int, bool) {
	lines := strings.SplitAfter(text, "\n")
	start := -1
	offset := 0
	for _, line := range lines {
		name, ok := topLevelKey(line)
		if ok && name == key {
			start = offset
			break
		}
		offset += len(line)
	}
	if start < 0 {
		return 0, 0, false
	}
	offset = start + len(linesAt(text, start))
	for offset < len(text) {
		line := lineAt(text, offset)
		_, ok := topLevelKey(line)
		if ok && offset > start {
			return start, offset, true
		}
		offset += len(line)
	}
	return start, len(text), true
}

func linesAt(text string, offset int) string {
	end := strings.IndexByte(text[offset:], '\n')
	if end < 0 {
		return text[offset:]
	}
	return text[offset : offset+end+1]
}

func lineAt(text string, offset int) string {
	return linesAt(text, offset)
}

func topLevelKey(line string) (string, bool) {
	trimmed := strings.TrimRight(line, "\r\n")
	if trimmed == "" || trimmed[0] == ' ' || trimmed[0] == '\t' {
		return "", false
	}
	colon := strings.IndexByte(trimmed, ':')
	if colon <= 0 || strings.ContainsAny(trimmed[:colon], " \t") {
		return "", false
	}
	return trimmed[:colon], true
}

func lineEnding(text string) string {
	if strings.Contains(text, "\r\n") {
		return "\r\n"
	}
	return "\n"
}

func replaceTopLevelSection(text, key, replacement string) (string, error) {
	start, end, ok := topLevelSectionRange(text, key)
	if !ok {
		return text, fmt.Errorf("配置文件缺少 %s 区块", key)
	}
	return text[:start] + replacement + text[end:], nil
}

func removeTopLevelSection(text, key string) (string, error) {
	start, end, ok := topLevelSectionRange(text, key)
	if !ok {
		return text, nil
	}
	return text[:start] + text[end:], nil
}

func yamlString(value string) string {
	return strconv.Quote(value)
}

func generatedGroupsYAML(policy StrategyPolicy, newline string) string {
	var b strings.Builder
	b.WriteString("proxy-groups:")
	b.WriteString(newline)
	for _, group := range policy.Groups {
		b.WriteString("  - name: ")
		b.WriteString(yamlString(group.Name))
		b.WriteString(newline)
		b.WriteString("    type: ")
		b.WriteString(yamlString(group.Type))
		b.WriteString(newline)
		b.WriteString("    proxies:")
		b.WriteString(newline)
		for _, proxy := range group.Proxies {
			b.WriteString("      - ")
			b.WriteString(yamlString(proxy))
			b.WriteString(newline)
		}
		b.WriteString("    url: ")
		b.WriteString(yamlString(group.URL))
		b.WriteString(newline)
		b.WriteString("    interval: ")
		b.WriteString(strconv.Itoa(group.Interval))
		b.WriteString(newline)
		b.WriteString("    lazy: ")
		b.WriteString(strconv.FormatBool(group.Lazy))
		b.WriteString(newline)
		b.WriteString("    default-selected: ")
		b.WriteString(yamlString(group.DefaultSelected))
		b.WriteString(newline)
		b.WriteString("    empty-fallback: ")
		b.WriteString(yamlString(group.EmptyFallback))
		b.WriteString(newline)
		b.WriteString("    timeout: ")
		b.WriteString(strconv.Itoa(group.Timeout))
		b.WriteString(newline)
		b.WriteString("    max-failed-times: ")
		b.WriteString(strconv.Itoa(group.MaxFailedTimes))
		b.WriteString(newline)
		b.WriteString("    expected-status: ")
		b.WriteString(strconv.Itoa(parseExpectedStatus(group.ExpectedStatus)))
		b.WriteString(newline)
	}
	return b.String()
}

func parseExpectedStatus(value string) int {
	parsed, err := strconv.Atoi(value)
	if err != nil || parsed <= 0 {
		return 204
	}
	return parsed
}

func generatedRulesYAML(rules []string, newline string) string {
	var b strings.Builder
	b.WriteString("rules:")
	b.WriteString(newline)
	for _, rule := range rules {
		b.WriteString("  - ")
		b.WriteString(yamlString(rule))
		b.WriteString(newline)
	}
	return b.String()
}

func filterGroupSection(section, newline string) string {
	lines := strings.SplitAfter(section, "\n")
	if len(lines) == 0 {
		return section
	}
	var out []string
	var current []string
	keep := true
	flush := func() {
		if keep {
			out = append(out, current...)
		}
		current = nil
	}
	for i, line := range lines {
		if i == 0 {
			out = append(out, line)
			continue
		}
		trimmed := strings.TrimLeft(line, " \t")
		if strings.HasPrefix(trimmed, "- name:") {
			flush()
			current = []string{line}
			name := strings.TrimSpace(strings.TrimPrefix(trimmed, "- name:"))
			keep = name != yamlString(webStrategyGroup) && name != yamlString(idmStrategyGroup) && name != webStrategyGroup && name != idmStrategyGroup
			continue
		}
		current = append(current, line)
	}
	flush()
	result := strings.Join(out, "")
	if !strings.HasSuffix(result, newline) {
		result += newline
	}
	return result
}

func filterRulesSection(section, newline string) string {
	lines := strings.SplitAfter(section, "\n")
	if len(lines) == 0 {
		return section
	}
	var out []string
	for i, line := range lines {
		if i == 0 || (!strings.Contains(line, ","+webStrategyGroup) && !strings.Contains(line, ","+idmStrategyGroup)) {
			out = append(out, line)
		}
	}
	result := strings.Join(out, "")
	if !strings.HasSuffix(result, newline) {
		result += newline
	}
	return result
}

func mergeFileGroups(original string, policy StrategyPolicy, newline string) string {
	filtered := filterGroupSection(original, newline)
	trimmed := strings.TrimRight(filtered, "\r\n")
	generated := strings.TrimRight(generatedGroupsYAML(policy, newline), "\r\n")
	if trimmed == "" {
		return generated + newline
	}
	return trimmed + newline + generated[strings.IndexByte(generated, ':')+1:] + newline
}

func mergeFileRules(original string, policy StrategyPolicy, newline string) string {
	filtered := filterRulesSection(original, newline)
	lines := strings.SplitAfter(filtered, "\n")
	generated := strings.TrimRight(generatedRulesYAML(policy.Rules, newline), "\r\n")
	generatedBody := generated[strings.IndexByte(generated, ':')+1:]
	generatedBody = strings.TrimPrefix(generatedBody, newline)
	merged := make([]string, 0, len(lines)+1)
	if len(lines) > 0 {
		merged = append(merged, lines[0])
	}
	merged = append(merged, generatedBody+newline)
	if len(lines) > 1 {
		merged = append(merged, lines[1:]...)
	}
	result := strings.Join(merged, "")
	if !strings.HasSuffix(result, newline) {
		result += newline
	}
	return result
}

func patchConfigYAML(original []byte, policy StrategyPolicy) ([]byte, error) {
	text := string(original)
	newline := lineEnding(text)
	groups, groupsPresent := topLevelSection(text, "proxy-groups")
	rules, rulesPresent := topLevelSection(text, "rules")
	if !groupsPresent && !rulesPresent {
		return nil, errors.New("配置文件未包含 proxy-groups 或 rules")
	}
	if groupsPresent {
		var err error
		text, err = replaceTopLevelSection(text, "proxy-groups", mergeFileGroups(groups, policy, newline))
		if err != nil {
			return nil, err
		}
	} else {
		text = strings.TrimRight(text, "\r\n") + newline + generatedGroupsYAML(policy, newline)
	}
	if rulesPresent {
		rules, _ = topLevelSection(text, "rules")
		var err error
		text, err = replaceTopLevelSection(text, "rules", mergeFileRules(rules, policy, newline))
		if err != nil {
			return nil, err
		}
	} else {
		text = strings.TrimRight(text, "\r\n") + newline + generatedRulesYAML(policy.Rules, newline)
	}
	return []byte(text), nil
}

func restoreConfigYAML(current []byte, snapshot StrategySnapshot) ([]byte, error) {
	text := string(current)
	newline := lineEnding(text)
	if snapshot.ProxyGroupsPresent {
		var err error
		text, err = replaceTopLevelSection(text, "proxy-groups", snapshot.ProxyGroupsYAML)
		if err != nil {
			return nil, err
		}
	} else {
		text, _ = removeTopLevelSection(text, "proxy-groups")
	}
	if snapshot.RulesPresent {
		var err error
		text, err = replaceTopLevelSection(text, "rules", snapshot.RulesYAML)
		if err != nil {
			return nil, err
		}
	} else {
		text, _ = removeTopLevelSection(text, "rules")
	}
	if !bytes.HasSuffix([]byte(text), []byte(newline)) {
		text += newline
	}
	return []byte(text), nil
}

func loadStrategyState(path string) (StrategySnapshot, bool, error) {
	state, applied, err := loadStrategyRecord(path)
	return state.Snapshot, applied, err
}

func loadStrategyRecord(path string) (strategyState, bool, error) {
	if path == "" {
		return strategyState{}, false, nil
	}
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return strategyState{}, false, nil
	}
	if err != nil {
		return strategyState{}, false, err
	}
	var state strategyState
	if err := json.Unmarshal(data, &state); err != nil || (state.Version != strategyStateVersion && state.Version != legacyStrategyStateVersion) {
		return strategyState{}, false, errors.New("RouteMind 策略状态文件格式无效")
	}
	return state, true, nil
}

func saveStrategyState(path string, snapshot StrategySnapshot) error {
	return saveStrategyRecord(path, strategyState{Version: strategyStateVersion, Snapshot: snapshot})
}

func saveStrategyRecord(path string, state strategyState) error {
	if path == "" {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".strategy-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	state.Version = strategyStateVersion
	data, err := json.MarshalIndent(state, "", "  ")
	if err == nil {
		_, err = tmp.Write(append(data, '\n'))
	}
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(tmpName, path)
}

func clearStrategyState(path string) error {
	err := os.Remove(path)
	if os.IsNotExist(err) {
		return nil
	}
	return err
}

func strategyAuthTokenPath(statePath string) string {
	if statePath == "" {
		return ""
	}
	return filepath.Join(filepath.Dir(statePath), "strategy-auth.token")
}

func ensureStrategyAuthToken(path string) (string, error) {
	if path == "" {
		return "", nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return "", err
	}
	bytes := make([]byte, 32)
	if _, err := rand.Read(bytes); err != nil {
		return "", err
	}
	token := hex.EncodeToString(bytes)
	tmp, err := os.CreateTemp(filepath.Dir(path), ".strategy-auth-*.tmp")
	if err != nil {
		return "", err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return "", err
	}
	if _, err := tmp.WriteString(token + "\n"); err != nil {
		_ = tmp.Close()
		return "", err
	}
	if err := tmp.Close(); err != nil {
		return "", err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return "", err
	}
	return token, nil
}

func mergeStrategyRules(raw any, generated []string) []string {
	var existing []string
	encoded, err := json.Marshal(raw)
	if err == nil {
		_ = json.Unmarshal(encoded, &existing)
	}
	filtered := make([]string, 0, len(existing)+len(generated))
	for _, rule := range existing {
		if strings.HasSuffix(strings.TrimSpace(rule), ","+webStrategyGroup) || strings.HasSuffix(strings.TrimSpace(rule), ","+idmStrategyGroup) {
			continue
		}
		filtered = append(filtered, rule)
	}
	merged := make([]string, 0, len(filtered)+len(generated))
	merged = append(merged, generated...)
	merged = append(merged, filtered...)
	return merged
}

var errNoStrategyGroups = errors.New("Mihomo 未提供 RouteMind 策略组状态")

func (c *Ctl) StrategyStatus(ctx context.Context) (StrategyStatus, error) {
	states, err := c.ProxyStates(ctx)
	if err != nil {
		return StrategyStatus{}, err
	}
	web, okWeb := states[webStrategyGroup]
	idm, okIDM := states[idmStrategyGroup]
	if !okWeb && !okIDM {
		return StrategyStatus{}, errNoStrategyGroups
	}
	if !okWeb || !okIDM {
		return StrategyStatus{}, errors.New("Mihomo 的 RouteMind 策略组不完整")
	}
	return StrategyStatus{
		Web: explainStrategyGroup(web, states),
		IDM: explainStrategyGroup(idm, states),
	}, nil
}

func explainStrategyGroup(group ProxyState, states map[string]ProxyState) StrategyGroupStatus {
	status := StrategyGroupStatus{
		Name:       group.Name,
		Type:       group.Type,
		Current:    group.Now,
		Fixed:      group.Fixed,
		Fallback:   group.EmptyFallback,
		Candidates: append([]string(nil), group.All...),
	}
	if status.Current == "" {
		status.Current = group.Fixed
	}
	for _, candidate := range group.All {
		if state, ok := states[candidate]; ok && !state.Alive {
			status.Unavailable = append(status.Unavailable, candidate)
		}
	}
	if status.Current == "" {
		status.Failure = "没有当前可用节点，Mihomo 将使用故障回退"
	} else if state, ok := states[status.Current]; ok && !state.Alive {
		status.Failure = fmt.Sprintf("当前选择 %q 健康检查失败，回退到 %q", status.Current, status.Fallback)
	} else if len(status.Unavailable) == len(status.Candidates) && len(status.Candidates) > 0 {
		status.Failure = fmt.Sprintf("所有候选均不可用，回退到 %q", status.Fallback)
	}
	return status
}

func policyGroup(policy StrategyPolicy, name string) (ProxyGroupConfig, bool) {
	for _, group := range policy.Groups {
		if group.Name == name {
			return group, true
		}
	}
	return ProxyGroupConfig{}, false
}

func equalStrings(left, right []string) bool {
	if len(left) != len(right) {
		return false
	}
	for index := range left {
		if left[index] != right[index] {
			return false
		}
	}
	return true
}

// StrategyMatches checks the live group definitions before treating the
// persisted enabled state as valid. Mihomo builds that omit proxy-groups and
// rules from /configs are still checked through /proxies, which is the runtime
// source of truth for the two groups and their candidates.
func (c *Ctl) StrategyMatches(ctx context.Context, policy StrategyPolicy) (bool, error) {
	states, err := c.ProxyStates(ctx)
	if err != nil {
		return false, err
	}
	for _, name := range []string{webStrategyGroup, idmStrategyGroup} {
		expected, ok := policyGroup(policy, name)
		if !ok {
			return false, nil
		}
		actual, ok := states[name]
		if !ok || strings.ToLower(actual.Type) != expected.Type {
			return false, nil
		}
		if !equalStrings(actual.All, expected.Proxies) || actual.EmptyFallback != expected.EmptyFallback {
			return false, nil
		}
	}
	var config map[string]any
	if err := c.do(ctx, http.MethodGet, "/configs", &config); err != nil {
		return false, err
	}
	if raw, ok := config["rules"]; ok {
		var rules []string
		encoded, marshalErr := json.Marshal(raw)
		if marshalErr != nil || json.Unmarshal(encoded, &rules) != nil {
			return false, errors.New("Mihomo /configs 的 rules 格式不完整")
		}
		generated := policy.Rules
		if len(rules) < len(generated) || !equalStrings(rules[:len(generated)], generated) {
			return false, nil
		}
	} else {
		matches, err := c.runtimeRulesMatch(ctx, policy.Rules)
		if err != nil {
			return false, err
		}
		if !matches {
			return false, nil
		}
	}
	return true, nil
}

func (c *Ctl) runtimeRulesMatch(ctx context.Context, expected []string) (bool, error) {
	var response struct {
		Rules []struct {
			Type    string `json:"type"`
			Payload string `json:"payload"`
			Proxy   string `json:"proxy"`
		} `json:"rules"`
	}
	if err := c.do(ctx, http.MethodGet, "/rules", &response); err != nil {
		return false, err
	}
	if len(response.Rules) < len(expected) {
		return false, nil
	}
	for index, rule := range expected {
		parts := strings.SplitN(rule, ",", 3)
		if len(parts) != 3 {
			return false, nil
		}
		actualType := strings.ToLower(strings.ReplaceAll(response.Rules[index].Type, "-", ""))
		expectedType := strings.ToLower(strings.ReplaceAll(parts[0], "-", ""))
		actualPayload := response.Rules[index].Payload
		expectedPayload := parts[1]
		if expectedType == "geoip" || expectedType == "geosite" {
			actualPayload = strings.ToLower(actualPayload)
			expectedPayload = strings.ToLower(expectedPayload)
		}
		if actualType != expectedType || actualPayload != expectedPayload || response.Rules[index].Proxy != parts[2] {
			return false, nil
		}
	}
	return true, nil
}

func (c *Ctl) SelectProxy(ctx context.Context, group, candidate string) error {
	path := "/proxies/" + url.PathEscape(group)
	return c.doJSON(ctx, http.MethodPut, path, map[string]string{"name": candidate}, nil)
}

type strategyMonitorGroup struct {
	BaselineDelay int
	SlowCount     int
	LastSwitch    time.Time
}

func latestProxyDelay(state ProxyState, testURL string) int {
	if extra, ok := state.Extra[testURL]; ok && len(extra.History) > 0 {
		return extra.History[len(extra.History)-1].Delay
	}
	if len(state.History) == 0 {
		return 0
	}
	return state.History[len(state.History)-1].Delay
}

func slowerThanBaseline(sample, baseline int) bool {
	if sample <= 0 || baseline <= 0 {
		return false
	}
	threshold := int(float64(baseline) * strategySlowFactor)
	if baseline+strategySlowDelta > threshold {
		threshold = baseline + strategySlowDelta
	}
	return sample >= threshold
}

func betterScore(current, best candidateScore, web bool) bool {
	if best.name == "" || best.name == current.name {
		return false
	}
	if web && best.success != current.success {
		return best.success > current.success
	}
	return best.delay+strategyBetterDelta <= current.delay
}

func scoreFor(scores []candidateScore, name string) (candidateScore, bool) {
	for _, score := range scores {
		if score.name == name {
			return score, true
		}
	}
	return candidateScore{}, false
}

func (c *Ctl) monitorGroup(ctx context.Context, name string, group ProxyState, options StrategyOptions, state *strategyMonitorGroup, logPath string) error {
	current := group.Now
	if current == "" {
		current = group.Fixed
	}
	if current == "" || len(group.All) == 0 {
		return nil
	}
	currentState, exists := stateForProxy(c, ctx, current)
	healthy := exists && currentState.Alive
	if extra, ok := currentState.Extra[group.TestURL]; ok {
		healthy = extra.Alive
	}
	if !healthy {
		state.SlowCount = strategySlowConfirmations
	} else {
		delay := latestProxyDelay(currentState, group.TestURL)
		if delay > 0 && state.BaselineDelay == 0 {
			state.BaselineDelay = delay
		}
		if slowerThanBaseline(delay, state.BaselineDelay) {
			state.SlowCount++
		} else {
			state.SlowCount = 0
			if delay > 0 && (state.BaselineDelay == 0 || delay < state.BaselineDelay) {
				state.BaselineDelay = delay
			}
		}
	}
	if state.SlowCount < strategySlowConfirmations || time.Since(state.LastSwitch) < strategyReselectCooldown {
		return nil
	}
	candidates := filterConcreteCandidates(group.All)
	if len(candidates) < 2 {
		return nil
	}
	probeCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	var scores []candidateScore
	var err error
	if name == webStrategyGroup {
		scores, err = c.rankWebCandidateScores(probeCtx, candidates, webProbeURLs(options), options.Timeout, strategyProbeConcurrency)
	} else {
		scores, err = c.rankCandidateScores(probeCtx, candidates, options.IDMHealthURL, options.Timeout, "IDM", strategyProbeConcurrency)
	}
	if err != nil {
		return err
	}
	currentScore, currentOK := scoreFor(scores, current)
	if !currentOK {
		currentScore = candidateScore{name: current, delay: int(^uint(0) >> 1), probes: 1}
		currentOK = true
	}
	if !currentOK || len(scores) == 0 || !betterScore(currentScore, scores[0], name == webStrategyGroup) {
		return nil
	}
	before := currentScore
	if err := c.SelectProxy(probeCtx, name, scores[0].name); err != nil {
		return err
	}
	states, err := c.ProxyStates(probeCtx)
	if err != nil {
		return err
	}
	actual := states[name].Now
	if actual == "" {
		actual = states[name].Fixed
	}
	if actual != scores[0].name {
		return fmt.Errorf("Mihomo 未确认 %s 切换到 %q", name, scores[0].name)
	}
	state.LastSwitch = time.Now()
	state.SlowCount = 0
	state.BaselineDelay = scores[0].delay
	writeMonitorEvent(logPath, name, current, scores[0], before)
	return nil
}

func stateForProxy(c *Ctl, ctx context.Context, name string) (ProxyState, bool) {
	states, err := c.ProxyStates(ctx)
	if err != nil {
		return ProxyState{}, false
	}
	value, ok := states[name]
	return value, ok
}

func writeMonitorEvent(path, group, before string, after, previous candidateScore) {
	if path == "" {
		return
	}
	entry := map[string]any{
		"time": time.Now().UTC(), "group": group, "before": before,
		"after": after.name, "beforeDelay": previous.delay, "afterDelay": after.delay,
		"beforeSuccess": previous.success, "afterSuccess": after.success,
	}
	data, err := json.Marshal(entry)
	if err != nil {
		return
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	defer file.Close()
	_, _ = file.Write(append(data, '\n'))
}

func monitorStrategy(ctx context.Context, discover func(*Ctl) (*Ctl, ProxyPorts, error), statePath string, strategyMu *sync.Mutex) {
	webState := &strategyMonitorGroup{}
	idmState := &strategyMonitorGroup{}
	logPath := ""
	if statePath != "" {
		logPath = filepath.Join(filepath.Dir(statePath), "strategy-monitor.log")
	}
	tick := time.NewTicker(strategyMonitorInterval)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			strategyMu.Lock()
			monitorStrategyOnce(ctx, discover, statePath, webState, idmState, logPath)
			strategyMu.Unlock()
		}
	}
}

func monitorStrategyOnce(ctx context.Context, discover func(*Ctl) (*Ctl, ProxyPorts, error), statePath string, webState, idmState *strategyMonitorGroup, logPath string) {
	record, applied, err := loadStrategyRecord(statePath)
	if err != nil || !applied || len(record.Policy.Groups) == 0 {
		return
	}
	ctl, _, err := discover(nil)
	if err != nil {
		return
	}
	matches, err := ctl.StrategyMatches(ctx, record.Policy)
	if err != nil || !matches {
		return
	}
	states, err := ctl.ProxyStates(ctx)
	if err != nil {
		return
	}
	options := normalizedStrategyOptions(record.Options)
	if group, ok := states[webStrategyGroup]; ok {
		_ = ctl.monitorGroup(ctx, webStrategyGroup, group, options, webState, logPath)
	}
	if group, ok := states[idmStrategyGroup]; ok {
		_ = ctl.monitorGroup(ctx, idmStrategyGroup, group, options, idmState, logPath)
	}
}

func (c *Ctl) doJSON(ctx context.Context, method, path string, body any, out any) error {
	data, err := json.Marshal(body)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, strings.NewReader(string(data)))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if c.secret != "" {
		req.Header.Set("Authorization", "Bearer "+c.secret)
	}
	resp, err := c.rt(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		detail, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		message := strings.TrimSpace(string(detail))
		if message == "" {
			return fmt.Errorf("%s %s: HTTP %d", method, path, resp.StatusCode)
		}
		return fmt.Errorf("%s %s: HTTP %d: %s", method, path, resp.StatusCode, message)
	}
	if out == nil {
		return nil
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

func strategyHandler(discover func(*Ctl) (*Ctl, ProxyPorts, error), statePath string, tokens ...string) http.Handler {
	return strategyHandlerWithMutex(discover, statePath, &sync.Mutex{}, tokens...)
}

func strategyHandlerWithMutex(discover func(*Ctl) (*Ctl, ProxyPorts, error), statePath string, strategyMu *sync.Mutex, tokens ...string) http.Handler {
	mux := http.NewServeMux()
	token := ""
	if len(tokens) > 0 {
		token = tokens[0]
	}
	authorize := func(w http.ResponseWriter, r *http.Request) bool {
		if token == "" {
			return true
		}
		host, _, err := net.SplitHostPort(r.RemoteAddr)
		if err != nil || net.ParseIP(host) == nil || !net.ParseIP(host).IsLoopback() || r.Header.Get("X-RouteMind-Strategy-Token") != token {
			http.Error(w, "forbidden", http.StatusForbidden)
			return false
		}
		return true
	}
	mux.HandleFunc("/strategy/status", func(w http.ResponseWriter, r *http.Request) {
		if !authorize(w, r) {
			return
		}
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", http.MethodGet)
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		record, applied, stateErr := loadStrategyRecord(statePath)
		ctl, _, err := discover(nil)
		if err != nil {
			http.Error(w, "Mihomo 不可用，无法读取策略状态", http.StatusServiceUnavailable)
			return
		}
		status, statusErr := ctl.StrategyStatus(r.Context())
		status.Applied = applied
		if stateErr != nil {
			status.Failure = stateErr.Error()
		} else if statusErr != nil && applied && errors.Is(statusErr, errNoStrategyGroups) {
			status.Failure = "Mihomo 策略已丢失或被外部配置重载，请重新启用"
		} else if statusErr != nil && (applied || !errors.Is(statusErr, errNoStrategyGroups)) {
			status.Failure = statusErr.Error()
		} else if applied && len(record.Policy.Groups) > 0 {
			matches, matchErr := ctl.StrategyMatches(r.Context(), record.Policy)
			if matchErr != nil {
				status.Failure = "无法核对 Mihomo 策略：" + matchErr.Error()
			} else if !matches {
				status.Failure = "Mihomo 策略已丢失或被外部配置重载，请重新启用"
			}
		} else if applied {
			status.Failure = "旧版策略状态无法完整核对，请重新启用"
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(status)
	})
	mux.HandleFunc("/strategy/apply", func(w http.ResponseWriter, r *http.Request) {
		if !authorize(w, r) {
			return
		}
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", http.MethodPost)
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		strategyMu.Lock()
		defer strategyMu.Unlock()
		defer r.Body.Close()
		var options StrategyOptions
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&options); err != nil && !errors.Is(err, io.EOF) {
			http.Error(w, "invalid strategy options", http.StatusBadRequest)
			return
		}
		record, applied, err := loadStrategyRecord(statePath)
		if err != nil {
			http.Error(w, "RouteMind 策略状态不可读", http.StatusServiceUnavailable)
			return
		}
		if applied && len(record.Options.WebProcesses) > 0 && len(options.WebProcesses) == 0 && len(options.IDMProcesses) == 0 && options.HealthURL == "" && options.WebHealthURL == "" && options.IDMHealthURL == "" {
			options = record.Options
		}
		ctl, _, err := discover(nil)
		if err == nil && applied && len(record.Policy.Groups) > 0 {
			matches, matchErr := ctl.StrategyMatches(r.Context(), record.Policy)
			if matchErr == nil && matches {
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]bool{"applied": true, "alreadyApplied": true})
				return
			}
		}
		if err == nil && applied {
			policy, buildErr := ctl.BuildStrategy(r.Context(), options)
			if buildErr == nil {
				err = ctl.ApplyStrategyPolicy(r.Context(), policy)
				if err == nil {
					record.Policy = policy
					record.Options = normalizedStrategyOptions(options)
					err = saveStrategyRecord(statePath, record)
				}
			}
		} else if err == nil {
			var snapshot StrategySnapshot
			snapshotReady := false
			snapshot, err = ctl.CaptureStrategySnapshot(r.Context())
			snapshotReady = err == nil
			if err == nil {
				policy, buildErr := ctl.BuildStrategy(r.Context(), options)
				err = buildErr
				if err == nil {
					record = strategyState{Version: strategyStateVersion, Snapshot: snapshot, Policy: policy, Options: normalizedStrategyOptions(options)}
					err = saveStrategyRecord(statePath, record)
				}
				if err == nil {
					err = ctl.ApplyStrategyPolicy(r.Context(), policy)
				}
			}
			if err != nil && snapshotReady {
				if rollbackErr := ctl.RestoreStrategy(r.Context(), snapshot); rollbackErr != nil {
					err = fmt.Errorf("应用策略失败：%w，恢复失败：%v", err, rollbackErr)
				} else if clearErr := clearStrategyState(statePath); clearErr != nil {
					err = fmt.Errorf("应用策略失败：%w，清理状态失败：%v", err, clearErr)
				}
			}
		}
		if err != nil {
			http.Error(w, "RouteMind 无法应用策略："+err.Error(), http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]bool{"applied": true, "alreadyApplied": false})
	})
	mux.HandleFunc("/strategy/restore", func(w http.ResponseWriter, r *http.Request) {
		if !authorize(w, r) {
			return
		}
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", http.MethodPost)
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		strategyMu.Lock()
		defer strategyMu.Unlock()
		snapshot, applied, err := loadStrategyState(statePath)
		if err != nil {
			http.Error(w, "RouteMind 策略状态不可读", http.StatusServiceUnavailable)
			return
		}
		if !applied {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		ctl, _, err := discover(nil)
		if err == nil {
			err = ctl.RestoreStrategy(r.Context(), snapshot)
		}
		if err != nil {
			http.Error(w, "RouteMind 无法恢复 Mihomo 原策略", http.StatusServiceUnavailable)
			return
		}
		if err := clearStrategyState(statePath); err != nil {
			http.Error(w, "RouteMind 无法清理策略状态", http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	return mux
}
