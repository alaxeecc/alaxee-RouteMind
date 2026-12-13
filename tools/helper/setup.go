package main

// 更易用（第 22 版）：
//   - 覆写由助手在本机提供：http://127.0.0.1:47891/RouteMind.js。Clash Party「覆写」页导入一次这个网址，
//     以后助手升级带来新覆写时，status.txt 最上面会提醒，在覆写卡片上点一下刷新即可（不用再复制粘贴长脚本）。
//   - status.txt 最上面一段「需要你做的事」：一切正常时只写一句「不需要你做什么」。

import (
	_ "embed"
	"fmt"
	"sort"
	"strconv"
	"strings"
)

//go:embed override.js
var overrideJS string

//go:embed DNS-off.js
var dnsOffJS string

//go:embed ai.js
var aiJS string

//go:embed magpie.js
var magpieJS string

// OverrideVersion：内置覆写的版本（和 override.js 里的 OVERRIDE_VERSION 一致，测试检查）。
const OverrideVersion = 24

const OverrideURL = "http://127.0.0.1:47891/RouteMind.js"
const overrideProviderConflictPrefix = "RM-RouteMind-ProviderConflict-"

func providerConflictsIn(px map[string]ProxyInfo) map[string]bool {
	conflicts := make(map[string]bool)
	for name := range px {
		if !strings.HasPrefix(name, overrideProviderConflictPrefix) {
			continue
		}
		provider := strings.TrimPrefix(name, overrideProviderConflictPrefix)
		switch provider {
		case "all":
			conflicts[RuleSetHeavy], conflicts[RuleSetMedium], conflicts[RuleSetDirect] = true, true, true
		case RuleSetHeavy, RuleSetMedium, RuleSetDirect:
			conflicts[provider] = true
		}
	}
	return conflicts
}

func providerContainerInvalidIn(px map[string]ProxyInfo) bool {
	_, ok := px[overrideProviderConflictPrefix+"all"]
	return ok
}

func providerConflictNames(px map[string]ProxyInfo) []string {
	conflicts := providerConflictsIn(px)
	names := make([]string, 0, len(conflicts))
	for name := range conflicts {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// overrideVersionIn：只识别规范十进制隐藏标记；多标记时返回最低版本以避免旧覆写被掩盖。
func overrideVersionIn(px map[string]ProxyInfo) int {
	version, found := 0, false
	const prefix = "RM-覆写版本-"
	for name := range px {
		if !strings.HasPrefix(name, prefix) {
			continue
		}
		raw := strings.TrimPrefix(name, prefix)
		n, err := strconv.Atoi(raw)
		if err != nil || n < 0 || strconv.Itoa(n) != raw {
			continue
		}
		// Multiple distinct version markers indicate stacked/stale overrides.
		// Use the oldest recognized version so a newer marker cannot mask an
		// older active override that lacks the provider-conflict safeguards.
		if !found || n < version {
			version, found = n, true
		}
	}
	return version
}

// Advice：status.txt 最上面「需要你做的事」。
func Advice(px map[string]ProxyInfo, pxErr error) string {
	var todo []string
	if pxErr != nil {
		todo = append(todo, "现在无法读取 Clash Party 控制状态：确认 Clash Party 正在运行。刚开机时可能暂时出现；如果持续出现，请查看助手日志。")
	} else {
		switch v := overrideVersionIn(px); {
		case v == 0:
			todo = append(todo, "换成助手提供的覆写（只要做一次）：Clash Party「覆写」页顶部「输入覆写 URL」框里粘贴\r\n"+
				"     "+OverrideURL+"\r\n"+
				"     点「导入」，在新出现的 RouteMind.js 卡片上打开「全局启用」，再把原来那个覆写的「全局启用」关掉。")
		case v < OverrideVersion:
			todo = append(todo, fmt.Sprintf("覆写需要更新（现在是 v%d，最新 v%d）：Clash Party「覆写」页，在 RouteMind.js 卡片右上角点一下刷新按钮（圆形箭头）。", v, OverrideVersion))
		}
	}
	if providerContainerInvalidIn(px) {
		todo = append(todo, "rule-providers 容器格式无效：RouteMind 不改写原容器，也不注入动态规则；助手不会刷新任何 RouteMind provider。请检查配置格式。")
	} else {
		for _, name := range providerConflictNames(px) {
			todo = append(todo, fmt.Sprintf("规则集 %s 与 RouteMind 本机动态列表同名但配置不兼容：RouteMind 不会新增引用它的自动规则，助手不会刷新此 provider。原有规则按原样保留；如它们仍引用此名称，请核对配置来源。", name))
		}
	}
	var b strings.Builder
	if len(todo) == 0 {
		b.WriteString("需要你做的事：没有，一切正常。\r\n")
		return b.String()
	}
	b.WriteString("需要你做的事：\r\n")
	for i, t := range todo {
		fmt.Fprintf(&b, "  %d. %s\r\n", i+1, t)
	}
	return b.String()
}
