package main

import (
	"bufio"
	"context"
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

// Discover respects an explicitly selected controller. Otherwise try the
// Windows named pipes before reading the generated configuration files.
func Discover(stale *Ctl) (*Ctl, ProxyPorts, error) {
	if flagController != "" {
		return probeController(newHTTPCtl(flagController, flagSecret))
	}
	return discoverFrom(stale, platformCandidates, configFileCandidates)
}

// A restarting core can still answer /version. Return the validated ports
// with the controller so the first request need not fetch /configs twice.
func probeController(c *Ctl) (*Ctl, ProxyPorts, error) {
	if _, err := c.Version(); err != nil {
		return nil, ProxyPorts{}, err
	}
	ports, err := c.LocalProxyPorts(context.Background())
	if err != nil {
		return nil, ProxyPorts{}, err
	}
	return c, ports, nil
}

func discoverFrom(stale *Ctl, sources ...func() []*Ctl) (*Ctl, ProxyPorts, error) {
	var retry *Ctl
	for _, source := range sources {
		for _, c := range source() {
			// Discovery recreates the objects. Retry the failed address last,
			// unless the configuration now supplies different credentials.
			if stale != nil && c.Desc == stale.Desc && c.secret == stale.secret {
				retry = c
				continue
			}
			if ctl, ports, err := probeController(c); err == nil {
				return ctl, ports, nil
			}
		}
	}
	if retry != nil {
		return probeController(retry)
	}
	return nil, ProxyPorts{}, errors.New("未找到提供有效本地代理端口的 Clash Party 内核")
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
