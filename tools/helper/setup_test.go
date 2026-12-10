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
	if Version != strconv.Itoa(OverrideVersion) {
		t.Fatalf("assistant version %s and override version %d do not match", Version, OverrideVersion)
	}
	if !strings.Contains(overrideJS, "const OVERRIDE_VERSION = 24") || OverrideVersion != 24 {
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
		{name: "canonical-current-version", px: map[string]ProxyInfo{"RM-覆写版本-24": {}}, want: 24},
		{name: "plus-sign-is-not-owned-marker", px: map[string]ProxyInfo{"RM-覆写版本-+24": {}}, want: 0},
		{name: "leading-zero-is-not-owned-marker", px: map[string]ProxyInfo{"RM-覆写版本-024": {}}, want: 0},
		{name: "negative-version-is-not-owned-marker", px: map[string]ProxyInfo{"RM-覆写版本--1": {}}, want: 0},
		{name: "malformed-newer-name-does-not-override-valid-old-marker", px: map[string]ProxyInfo{"RM-覆写版本-22": {}, "RM-覆写版本-+24": {}}, want: 22},
		{name: "newer-marker-does-not-mask-older-override", px: map[string]ProxyInfo{"RM-覆写版本-23": {}, "RM-覆写版本-24": {}}, want: 23},
		{name: "all-conflict-aware-markers-pass", px: map[string]ProxyInfo{"RM-覆写版本-24": {}, "RM-覆写版本-25": {}}, want: 24},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := overrideVersionIn(tc.px); got != tc.want {
				t.Fatalf("overrideVersionIn(%v) = %d, want %d", tc.px, got, tc.want)
			}
		})
	}
}

func TestVPSAFromOldOverride(t *testing.T) {
	dir := t.TempDir()
	ov := filepath.Join(dir, "ov")
	_ = os.MkdirAll(ov, 0o755)
	_ = os.WriteFile(filepath.Join(ov, "a.js"), []byte("const VPSA = { host: '__HOST__', uuid: '__UUID__', path: '__WSPATH__' }"), 0o644)
	_ = os.WriteFile(filepath.Join(ov, "b.js"), []byte("  const VPSA = { host: 'h.example', uuid: '11111111-2222-3333-4444-555555555555', path: '/p' }"), 0o644)
	old := overrideDirs
	overrideDirs = func() []string { return []string{ov} }
	defer func() { overrideDirs = old; vpsaDone, vpsaVal = false, nil }()
	vpsaDone, vpsaVal = false, nil
	s := OverrideScript(dir)
	if !strings.Contains(s, "host: 'h.example', uuid: '11111111-2222-3333-4444-555555555555', path: '/p'") {
		t.Fatal("没填进 VPS-A-CF")
	}
	if _, err := os.Stat(filepath.Join(dir, "vpsa.json")); err != nil {
		t.Fatal("没存 vpsa.json")
	}
	// 没找到时保持占位符
	vpsaDone, vpsaVal = false, nil
	overrideDirs = func() []string { return nil }
	if s := OverrideScript(t.TempDir()); !strings.Contains(s, "'__UUID__'") {
		t.Fatal("找不到时应保留占位符")
	}
}

func TestAdvice(t *testing.T) {
	if a := Advice(map[string]ProxyInfo{"RM-覆写版本-24": {}}, nil); !strings.Contains(a, "没有") {
		t.Fatal(a)
	}
	if a := Advice(map[string]ProxyInfo{"RM-覆写版本-23": {}}, nil); !strings.Contains(a, "刷新") {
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
