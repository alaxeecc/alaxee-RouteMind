package main

// 更易用（第 22 版）：
//   - 覆写由助手在本机提供：http://127.0.0.1:47891/RouteMind.js。Clash Party「覆写」页导入一次这个网址，
//     以后助手升级带来新覆写时，status.txt 最上面会提醒，在覆写卡片上点一下刷新即可（不用再复制粘贴长脚本）。
//   - status.txt 最上面一段「需要你做的事」：一切正常时只写一句「不需要你做什么」。

import (
	_ "embed"
	"fmt"
	"slices"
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
const OverrideVersion = 25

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

// Provider 冲突检查只依赖主版本，兼容旧覆写。
func overrideVersionIn(px map[string]ProxyInfo) int {
	version, _ := overrideMarkersIn(px)
	return version
}

// 只识别规范十进制标记；保留最低版本，避免新标记掩盖旧覆写。
func overrideMarkersIn(px map[string]ProxyInfo) (version, count int) {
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
		if count == 0 || n < version {
			version = n
		}
		count++
	}
	return version, count
}

// 当前 v25.2 修订：唯一 v25 标记，且形状为 REJECT,DIRECT,PASS（隐藏 Selector）。
// 旧 v25.0 的 DIRECT 与 v24 遗留的 DIRECT,REJECT 都需刷新卡片。
func overrideRevisionCurrent(px map[string]ProxyInfo) bool {
	version, count := overrideMarkersIn(px)
	if version != OverrideVersion || count != 1 {
		return false
	}
	info, ok := px[fmt.Sprintf("RM-覆写版本-%d", OverrideVersion)]
	return ok && info.Type == "Selector" && info.Hidden && slices.Equal(info.All, []string{"REJECT", "DIRECT", "PASS"})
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
		case v > OverrideVersion:
			todo = append(todo, fmt.Sprintf("覆写 v%d 比当前助手支持的版本新，请先更新面板和助手。", v))
		case !overrideRevisionCurrent(px):
			todo = append(todo, "未确认 v25.2 覆写：请在 Clash Party「覆写」页刷新 RouteMind.js 卡片（右上角圆形箭头）。"+
				"旧修订可能保留无效 IDM 规则、自动直连或网页竞速规则。如有重复的 RouteMind.js 卡片，请关闭旧卡片并从原始配置重载。")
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
