package main

// 更易用（第 22 版）：
//   - 覆写由助手在本机提供：http://127.0.0.1:47891/RouteMind.js。Clash Party「覆写」页导入一次这个网址，
//     以后助手升级带来新覆写时，status.txt 最上面会提醒，在覆写卡片上点一下刷新即可（不用再复制粘贴长脚本）。
//   - VPS-A-CF 的连接信息不放进程序（程序在 Git 里）：第一次需要时从你原来的覆写文件里读出来（只读，不改），
//     存在本机 %LOCALAPPDATA%\RouteMind\vpsa.json。
//   - status.txt 最上面一段「需要你做的事」：一切正常时只写一句「不需要你做什么」。

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
)

//go:embed override.js
var overrideJS string

// OverrideVersion：内置覆写的版本（和 override.js 里的 OVERRIDE_VERSION 一致，测试检查）。
const OverrideVersion = 22

const OverrideURL = "http://127.0.0.1:47891/RouteMind.js"

type vpsaInfo struct {
	Host string `json:"host"`
	UUID string `json:"uuid"`
	Path string `json:"path"`
}

var (
	vpsaMu   sync.Mutex
	vpsaDone bool
	vpsaVal  *vpsaInfo
	vpsaRe   = regexp.MustCompile(`host:\s*'([^'_][^']*)',\s*uuid:\s*'([0-9a-fA-F-]{36})',\s*path:\s*'([^'_][^']*)'`)
)

// overrideDirs：Clash Party 存覆写文件的地方（安装版在 %APPDATA%\mihomo-party\override）。
var overrideDirs = func() []string {
	var out []string
	if a := os.Getenv("APPDATA"); a != "" {
		for _, n := range []string{"mihomo-party", "clash-party", "Clash Party"} {
			out = append(out, filepath.Join(a, n, "override"))
		}
	}
	return out
}

// loadVPSA：先看本机保存的；没有就从原来的覆写文件里找（只读）。
func loadVPSA(dataDir string) *vpsaInfo {
	vpsaMu.Lock()
	defer vpsaMu.Unlock()
	if vpsaDone {
		return vpsaVal
	}
	p := filepath.Join(dataDir, "vpsa.json")
	if b, err := os.ReadFile(p); err == nil {
		var v vpsaInfo
		if json.Unmarshal(b, &v) == nil && v.UUID != "" {
			vpsaVal, vpsaDone = &v, true
			return vpsaVal
		}
	}
	for _, dir := range overrideDirs() {
		files, _ := filepath.Glob(filepath.Join(dir, "*.js"))
		sort.Strings(files)
		for _, f := range files {
			b, err := os.ReadFile(f)
			if err != nil || len(b) > 1<<20 {
				continue
			}
			if m := vpsaRe.FindStringSubmatch(string(b)); m != nil {
				v := &vpsaInfo{Host: m[1], UUID: m[2], Path: m[3]}
				if out, err := json.Marshal(v); err == nil && dataDir != "" {
					_ = os.WriteFile(p, out, 0o600)
				}
				vpsaVal = v
				vpsaDone = true
				return vpsaVal
			}
		}
	}
	vpsaDone = true // 找不到：不加 VPS-A-CF（其余照常）。重启助手会再找一次
	return nil
}

// OverrideScript：给 Clash Party 的覆写脚本（填好 VPS-A-CF，找不到就保持占位符 → 覆写会跳过它）。
func OverrideScript(dataDir string) string {
	s := overrideJS
	if v := loadVPSA(dataDir); v != nil {
		s = strings.NewReplacer("'__HOST__'", "'"+v.Host+"'", "'__UUID__'", "'"+v.UUID+"'", "'__WSPATH__'", "'"+v.Path+"'").Replace(s)
	}
	return s
}

// overrideVersionIn：内核里正在用的覆写版本（看隐藏的版本标记分组；没有 = v21 或更早）。
func overrideVersionIn(px map[string]ProxyInfo) int {
	best := 0
	for name := range px {
		if strings.HasPrefix(name, "RM-覆写版本-") {
			if n, err := strconv.Atoi(strings.TrimPrefix(name, "RM-覆写版本-")); err == nil && n > best {
				best = n
			}
		}
	}
	return best
}

// Advice：status.txt 最上面「需要你做的事」。
func Advice(px map[string]ProxyInfo, pxErr error) string {
	var todo []string
	if pxErr != nil {
		todo = append(todo, "现在连不上 Clash Party：确认 Clash Party 开着、能上网。（刚开机时出现这句是正常的，过一会儿会自动消失）")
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
