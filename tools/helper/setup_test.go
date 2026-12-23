package main

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestOverrideEmbedVersion(t *testing.T) {
	if strings.Split(Version, ".")[0] != strconv.Itoa(OverrideVersion) {
		t.Fatalf("assistant version %s and override version %d do not match", Version, OverrideVersion)
	}
	if !strings.Contains(overrideJS, "const OVERRIDE_VERSION = 25") || OverrideVersion != 25 || Version != "25.2" {
		t.Fatal("内置覆写版本和 OverrideVersion 不一致")
	}
	if !strings.Contains(overrideJS, "const PROVIDER_CONFLICT_PREFIX = '"+overrideProviderConflictPrefix+"'") {
		t.Fatal("覆写冲突标记前缀和助手识别逻辑不一致")
	}
	if !strings.Contains(overrideJS, "function main") {
		t.Fatal("内置覆写缺 main")
	}
}

func TestOverrideVersionOnlyAcceptsCanonicalNumericMarkers(t *testing.T) {
	for _, tc := range []struct {
		name string
		px   map[string]ProxyInfo
		want int
	}{
		{name: "canonical-previous-version", px: map[string]ProxyInfo{"RM-覆写版本-23": {}}, want: 23},
		{name: "canonical-current-version", px: map[string]ProxyInfo{"RM-覆写版本-25": {}}, want: 25},
		{name: "plus-sign-is-not-owned-marker", px: map[string]ProxyInfo{"RM-覆写版本-+25": {}}, want: 0},
		{name: "leading-zero-is-not-owned-marker", px: map[string]ProxyInfo{"RM-覆写版本-025": {}}, want: 0},
		{name: "negative-version-is-not-owned-marker", px: map[string]ProxyInfo{"RM-覆写版本--1": {}}, want: 0},
		{name: "malformed-newer-name-does-not-override-valid-old-marker", px: map[string]ProxyInfo{"RM-覆写版本-22": {}, "RM-覆写版本-+25": {}}, want: 22},
		{name: "newer-marker-does-not-mask-older-override", px: map[string]ProxyInfo{"RM-覆写版本-23": {}, "RM-覆写版本-25": {}}, want: 23},
		{name: "all-conflict-aware-markers-pass", px: map[string]ProxyInfo{"RM-覆写版本-25": {}, "RM-覆写版本-26": {}}, want: 25},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := overrideVersionIn(tc.px); got != tc.want {
				t.Fatalf("overrideVersionIn(%v) = %d, want %d", tc.px, got, tc.want)
			}
		})
	}
}

func TestAdvice(t *testing.T) {
	current := map[string]ProxyInfo{"RM-覆写版本-25": {Type: "Selector", Hidden: true, All: []string{"REJECT", "DIRECT", "PASS"}}}
	if !overrideRevisionCurrent(current) {
		t.Fatal("v25.2 marker not recognized")
	}
	if a := Advice(current, nil); !strings.Contains(a, "没有") {
		t.Fatal(a)
	}
	for _, px := range []map[string]ProxyInfo{
		{"RM-覆写版本-25": {Type: "Selector", Hidden: true, All: []string{"DIRECT"}}},
		{"RM-覆写版本-25": {Type: "Selector", Hidden: true, All: []string{"DIRECT", "REJECT"}}},
		{"RM-覆写版本-25": {Type: "Selector", Hidden: true, All: []string{"DIRECT", "REJECT", "REJECT"}}},
		{"RM-覆写版本-25": {}},
		{"RM-覆写版本-25": {Type: "Selector", All: []string{"REJECT", "DIRECT", "PASS"}}},
		{"RM-覆写版本-25": {Type: "Fallback", Hidden: true, All: []string{"REJECT", "DIRECT", "PASS"}}},
		{"RM-覆写版本-25": {Type: "Selector", Hidden: true, All: []string{"REJECT"}}},
		{"RM-覆写版本-25": {Type: "Selector", Hidden: true, All: []string{"DIRECT", "other"}}},
		{"RM-覆写版本-25": current["RM-覆写版本-25"], "RM-覆写版本-26": {}},
	} {
		if overrideRevisionCurrent(px) {
			t.Fatalf("incorrectly accepted v25: %v", px)
		}
		a := Advice(px, nil)
		if !strings.Contains(a, "刷新 RouteMind.js") || !strings.Contains(a, "v25") || !strings.Contains(a, "从原始配置重载") {
			t.Fatalf("unconfirmed revision %v: %s", px, a)
		}
	}
	if a := Advice(map[string]ProxyInfo{"RM-覆写版本-23": {}}, nil); !strings.Contains(a, "刷新") || !strings.Contains(a, "现在是 v23") {
		t.Fatal(a)
	}
	if a := Advice(map[string]ProxyInfo{"RM-覆写版本-26": {}}, nil); !strings.Contains(a, "更新面板和助手") || strings.Contains(a, "刷新") {
		t.Fatal(a)
	}
	if a := Advice(map[string]ProxyInfo{}, nil); !strings.Contains(a, OverrideURL) {
		t.Fatal(a)
	}
	if a := Advice(nil, errors.New("x")); !strings.Contains(a, "无法读取 Clash Party 控制状态") {
		t.Fatal(a)
	}
	conflicts := map[string]ProxyInfo{
		"RM-RouteMind-ProviderConflict-rm-heavy":  {},
		"RM-RouteMind-ProviderConflict-rm-direct": {},
		"RM-RouteMind-ProviderConflict-user-rule": {},
	}
	advice := Advice(conflicts, nil)
	if !strings.Contains(advice, "rm-heavy") || !strings.Contains(advice, "rm-direct") || strings.Contains(advice, "user-rule") {
		t.Fatalf("provider conflict markers must yield actionable advice only for RouteMind names: %s", advice)
	}
	if got := providerConflictsIn(conflicts); !got[RuleSetHeavy] || !got[RuleSetDirect] || got[RuleSetMedium] {
		t.Fatalf("parsed conflicts = %v", got)
	}
	invalidContainer := map[string]ProxyInfo{"RM-RouteMind-ProviderConflict-all": {}}
	if got := providerConflictsIn(invalidContainer); !got[RuleSetHeavy] || !got[RuleSetMedium] || !got[RuleSetDirect] {
		t.Fatalf("invalid container must disable all RouteMind providers: %v", got)
	}
	if !providerContainerInvalidIn(invalidContainer) || !strings.Contains(Advice(invalidContainer, nil), "不会刷新任何 RouteMind provider") {
		t.Fatal("invalid provider container must produce explicit fail-closed advice")
	}
}

// 内置的 override.js 必须和 overrides/smart-priority.js 一模一样（改了覆写要再 cp 一次）
func TestOverrideEmbedInSync(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("..", "..", "overrides", "smart-priority.js"))
	if err != nil {
		t.Skip(err)
	}
	if string(b) != overrideJS {
		t.Fatal("tools/helper/override.js 和 overrides/smart-priority.js 不一致：cp overrides/smart-priority.js tools/helper/override.js")
	}
}
