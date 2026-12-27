package main

import (
	"errors"
	"strconv"
	"strings"
	"testing"
)

func TestOverrideEmbedVersion(t *testing.T) {
	if strings.Split(Version, ".")[0] != strconv.Itoa(OverrideVersion) {
		t.Fatalf("assistant version %s and override version %d do not match", Version, OverrideVersion)
	}
	if !strings.Contains(overrideJS, "const OVERRIDE_VERSION = 26") || OverrideVersion != 26 || Version != "26.5" {
		t.Fatal("内置覆写版本和 OverrideVersion 不一致")
	}
	for _, required := range []string{"'PASS', 'REJECT', 'DIRECT'", "PROCESS-NAME,' + proc", "parse-pure-ip", "HTTP/TLS/QUIC"} {
		if !strings.Contains(overrideJS, required) {
			t.Fatalf("内置覆写缺少 v26.4 修订内容 %q", required)
		}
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
		{name: "canonical-current-version", px: map[string]ProxyInfo{"RM-覆写版本-26": {}}, want: 26},
		{name: "plus-sign-is-not-owned-marker", px: map[string]ProxyInfo{"RM-覆写版本-+25": {}}, want: 0},
		{name: "leading-zero-is-not-owned-marker", px: map[string]ProxyInfo{"RM-覆写版本-025": {}}, want: 0},
		{name: "negative-version-is-not-owned-marker", px: map[string]ProxyInfo{"RM-覆写版本--1": {}}, want: 0},
		{name: "malformed-newer-name-does-not-override-valid-old-marker", px: map[string]ProxyInfo{"RM-覆写版本-22": {}, "RM-覆写版本-+25": {}}, want: 22},
		{name: "newer-marker-does-not-mask-older-override", px: map[string]ProxyInfo{"RM-覆写版本-23": {}, "RM-覆写版本-27": {}}, want: 23},
		{name: "all-conflict-aware-markers-pass", px: map[string]ProxyInfo{"RM-覆写版本-26": {}, "RM-覆写版本-27": {}}, want: 26},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := overrideVersionIn(tc.px); got != tc.want {
				t.Fatalf("overrideVersionIn(%v) = %d, want %d", tc.px, got, tc.want)
			}
		})
	}
}

func TestAdvice(t *testing.T) {
	current := map[string]ProxyInfo{"RM-覆写版本-26": {Type: "Selector", Hidden: true, All: []string{"PASS", "REJECT", "DIRECT"}}}
	if !overrideRevisionCurrent(current) {
		t.Fatal("v26 marker not recognized")
	}
	if a := Advice(current, nil); !strings.Contains(a, "没有") {
		t.Fatal(a)
	}
	for _, px := range []map[string]ProxyInfo{
		{"RM-覆写版本-26": {Type: "Selector", Hidden: true, All: []string{"PASS", "DIRECT", "REJECT"}}},
		{"RM-覆写版本-26": {Type: "Selector", Hidden: true, All: []string{"DIRECT"}}},
		{"RM-覆写版本-26": {Type: "Selector", Hidden: true, All: []string{"DIRECT", "REJECT"}}},
		{"RM-覆写版本-26": {Type: "Selector", Hidden: true, All: []string{"DIRECT", "REJECT", "REJECT"}}},
		{"RM-覆写版本-26": {}},
		{"RM-覆写版本-26": {Type: "Selector", All: []string{"REJECT", "DIRECT", "PASS"}}},
		{"RM-覆写版本-26": {Type: "Fallback", Hidden: true, All: []string{"REJECT", "DIRECT", "PASS"}}},
		{"RM-覆写版本-26": {Type: "Selector", Hidden: true, All: []string{"REJECT"}}},
		{"RM-覆写版本-26": {Type: "Selector", Hidden: true, All: []string{"DIRECT", "other"}}},
		{"RM-覆写版本-26": current["RM-覆写版本-26"], "RM-覆写版本-27": {}},
	} {
		if overrideRevisionCurrent(px) {
			t.Fatalf("incorrectly accepted v26: %v", px)
		}
		a := Advice(px, nil)
		if !strings.Contains(a, "刷新 RouteMind.js") || !strings.Contains(a, "v26") || !strings.Contains(a, "从原始配置重载") {
			t.Fatalf("unconfirmed revision %v: %s", px, a)
		}
	}
	if a := Advice(map[string]ProxyInfo{"RM-覆写版本-23": {}}, nil); !strings.Contains(a, "刷新") || !strings.Contains(a, "现在是 v23") {
		t.Fatal(a)
	}
	if a := Advice(map[string]ProxyInfo{"RM-覆写版本-27": {}}, nil); !strings.Contains(a, "更新面板和助手") || strings.Contains(a, "刷新") {
		t.Fatal(a)
	}
	if a := Advice(map[string]ProxyInfo{}, nil); !strings.Contains(a, OverrideURL) {
		t.Fatal(a)
	}
	if a := Advice(nil, errors.New("x")); !strings.Contains(a, "无法读取 Clash Party 控制状态") {
		t.Fatal(a)
	}
}
