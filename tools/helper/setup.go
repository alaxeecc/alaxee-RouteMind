package main

// 覆写由助手在本机提供；status.txt 最上面一段「需要你做的事」提示升级或刷新。

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
)

// OverrideVersion：内置覆写的版本（和 override.js 里的 OVERRIDE_VERSION 一致，测试检查）。
const OverrideVersion = 26

const OverrideURL = "http://127.0.0.1:47891/RouteMind.js"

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
			todo = append(todo, "未确认 v26 覆写：请在 Clash Party「覆写」页刷新 RouteMind.js 卡片（右上角圆形箭头）。"+
				"旧修订可能保留 AI 专线或网站分档规则。如有重复的 RouteMind.js 卡片，请关闭旧卡片并从原始配置重载。")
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

func overrideVersionIn(px map[string]ProxyInfo) int {
	version, _ := overrideMarkersIn(px)
	return version
}

// 当前 v26 修订（26.5 助手，覆写仍为 26.4）：唯一 v26 标记，且形状为 PASS,REJECT,DIRECT（隐藏 Selector）。
func overrideRevisionCurrent(px map[string]ProxyInfo) bool {
	version, count := overrideMarkersIn(px)
	if version != OverrideVersion || count != 1 {
		return false
	}
	info, ok := px[fmt.Sprintf("RM-覆写版本-%d", OverrideVersion)]
	return ok && info.Type == "Selector" && info.Hidden && slices.Equal(info.All, []string{"PASS", "REJECT", "DIRECT"})
}
