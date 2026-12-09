package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestOverrideEmbedVersion(t *testing.T) {
	if !strings.Contains(overrideJS, "const OVERRIDE_VERSION = 22") || OverrideVersion != 22 {
		t.Fatal("内置覆写版本和 OverrideVersion 不一致")
	}
	if !strings.Contains(overrideJS, "function main") {
		t.Fatal("内置覆写缺 main")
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
	if a := Advice(map[string]ProxyInfo{"RM-覆写版本-22": {}}, nil); !strings.Contains(a, "没有") {
		t.Fatal(a)
	}
	if a := Advice(map[string]ProxyInfo{"RM-覆写版本-21": {}}, nil); !strings.Contains(a, "刷新") {
		t.Fatal(a)
	}
	if a := Advice(map[string]ProxyInfo{}, nil); !strings.Contains(a, OverrideURL) {
		t.Fatal(a)
	}
	if a := Advice(nil, errors.New("x")); !strings.Contains(a, "连不上") {
		t.Fatal(a)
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
