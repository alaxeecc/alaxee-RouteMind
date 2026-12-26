package main

import (
	"bufio"
	"errors"
	"os"
	"path/filepath"
	"strings"
)

// 命令行参数 / 环境变量指定的控制地址（测试用）
var (
	flagController string
	flagSecret     string
)

// Discover：找到 mihomo 内核的控制接口。
// 顺序：命令行指定 → Windows 命名管道（Clash Party 默认方式）→ 配置文件里的 external-controller。
func Discover() (*Ctl, error) {
	if flagController != "" {
		c := newHTTPCtl(flagController, flagSecret)
		if _, err := c.Version(); err != nil {
			return nil, err
		}
		return c, nil
	}
	for _, c := range platformCandidates() {
		if _, err := c.Version(); err == nil {
			return c, nil
		}
	}
	for _, c := range configFileCandidates() {
		if _, err := c.Version(); err == nil {
			return c, nil
		}
	}
	return nil, errors.New("没找到 Clash Party 的内核（Clash Party 没开，或者内核没在运行）")
}

// configFileCandidates：读 Clash Party 生成的内核配置，找 external-controller 和 secret。
// 只在用户自己打开了「外部控制」时才有用。
func configFileCandidates() []*Ctl {
	var dirs []string
	if ad := os.Getenv("APPDATA"); ad != "" {
		for _, name := range []string{"mihomo-party", "clash-party", "Clash Party"} {
			dirs = append(dirs, filepath.Join(ad, name, "work"))
		}
	}
	var out []*Ctl
	for _, d := range dirs {
		files, _ := filepath.Glob(filepath.Join(d, "config.yaml"))
		more, _ := filepath.Glob(filepath.Join(d, "*", "config.yaml"))
		for _, f := range append(files, more...) {
			ctl, sec := readControllerFromYAML(f)
			if ctl == "" {
				continue
			}
			if strings.HasPrefix(ctl, ":") {
				ctl = "127.0.0.1" + ctl
			}
			ctl = strings.Replace(ctl, "0.0.0.0", "127.0.0.1", 1)
			c := newHTTPCtl("http://"+ctl, sec)
			configFile := f
			c.configPath = func() string { return configFile }
			out = append(out, c)
		}
	}
	return out
}

// clashPartyConfigForCore maps the running core executable to the generated
// configuration it is serving. Portable installs keep data next to the app;
// regular installs use APPDATA. Ambiguous layouts return no path.
func clashPartyConfigForCore(exePath, appData string) string {
	if exePath == "" {
		return ""
	}
	exe := filepath.Clean(exePath)
	parent := filepath.Dir(exe)
	root := filepath.Dir(filepath.Dir(parent))
	if filepath.Base(parent) == "sidecar" && filepath.Base(filepath.Dir(parent)) == "resources" {
		if _, err := os.Stat(filepath.Join(root, "PORTABLE")); err == nil {
			return filepath.Join(root, "data", "work", "config.yaml")
		}
		if appData == "" {
			return ""
		}
		var found []string
		for _, name := range []string{"mihomo-party", "Clash Party", "clash-party"} {
			dir := filepath.Join(appData, name)
			if info, err := os.Stat(filepath.Join(dir, "profile.yaml")); err == nil && info.Mode().IsRegular() {
				found = append(found, dir)
			}
		}
		if len(found) != 1 {
			return ""
		}
		return filepath.Join(found[0], "work", "config.yaml")
	}
	return ""
}

func readControllerFromYAML(path string) (ctl, secret string) {
	f, err := os.Open(path)
	if err != nil {
		return
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		line := sc.Text()
		if strings.HasPrefix(line, " ") || strings.HasPrefix(line, "\t") {
			continue // 只看顶层字段
		}
		k, v, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		v = strings.Trim(strings.TrimSpace(v), `'"`)
		switch strings.TrimSpace(k) {
		case "external-controller":
			ctl = v
		case "secret":
			secret = v
		}
	}
	return
}
