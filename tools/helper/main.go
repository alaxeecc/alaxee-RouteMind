// RouteMind PowerShell 会话代理助手。
//
// 这个进程发现正在运行的 Mihomo，并在 127.0.0.1:47891 提供
// /shell-port 和显式调用的策略控制接口。PowerShell profile 的公共入口不变。

package main

import (
	"bytes"
	"context"
	"flag"
	"io"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
)

const title = "RouteMind PowerShell 助手"
const exeName = "routemind-helper.exe"
const Version = "26.12"

func main() {
	run := flag.Bool("run", false, "后台运行")
	uninstallFlag := flag.Bool("uninstall", false, "卸载")
	installFlag := flag.Bool("install", false, "安装或升级")
	rollback := flag.Bool("rollback", false, "恢复上一版本")
	flag.StringVar(&flagController, "controller", "", "HTTP 控制地址")
	flag.StringVar(&flagSecret, "secret", "", "控制接口 secret")
	flag.Parse()
	cfg := Config{DataDir: dataDir()}
	_ = os.MkdirAll(cfg.DataDir, 0o755)
	self, _ := os.Executable()

	switch {
	case *run:
		runBackground(cfg, self)
	case *uninstallFlag:
		doUninstall(cfg, self)
	case *installFlag || *rollback:
		if *rollback {
			self = filepath.Join(cfg.DataDir, exeName+".previous")
		}
		if err := install(self); err != nil {
			messageBox(title, err.Error(), false)
			os.Exit(1)
		}
	default:
		interactive(cfg, self)
	}
}

func newLogger(cfg Config, alsoStdout bool) *log.Logger {
	p := filepath.Join(cfg.DataDir, "log.txt")
	if fi, err := os.Stat(p); err == nil && fi.Size() > 2<<20 {
		_ = os.Rename(p, p+".old")
	}
	f, err := os.OpenFile(p, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	var w io.Writer = io.Discard
	if err == nil {
		w = f
	}
	if alsoStdout {
		w = io.MultiWriter(w, os.Stdout)
	}
	return log.New(w, "", log.LstdFlags)
}

func sameHelperBuild(self, dst string) bool {
	if strings.HasSuffix(strings.ToLower(self), ".previous") {
		return false
	}
	digest := func(path string) []byte {
		f, err := os.Open(path)
		if err != nil {
			return nil
		}
		defer f.Close()
		var b bytes.Buffer
		if _, err := io.Copy(&b, f); err != nil {
			return nil
		}
		return b.Bytes()
	}
	return len(digest(self)) > 0 && bytes.Equal(digest(self), digest(dst))
}

func installedVersion(cfg Config) string {
	b, err := os.ReadFile(filepath.Join(cfg.DataDir, "version.txt"))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

func installedBuildMatches(cfg Config, self string) bool {
	return installedVersion(cfg) == Version && sameHelperBuild(self, filepath.Join(cfg.DataDir, exeName))
}

func markBackgroundRun(dir, self string, once bool) (func(), error) {
	if once {
		return func() {}, nil
	}
	release, err := signalInstalledRun(dir, self)
	if err != nil || release == nil {
		return func() {}, err
	}
	return release, ensureVersionMarker(dir)
}

func runBackground(cfg Config, self string) {
	ok, release := acquireSingleInstance()
	if !ok {
		return
	}
	defer release()
	logger := newLogger(cfg, false)
	// Setup must never observe a ready marker for a failed bind.
	ln, err := listenShellPort()
	if err != nil {
		logger.Printf("PowerShell 端口 %d 监听失败：%v", shellPort, err)
		return
	}
	releaseRun, err := markBackgroundRun(cfg.DataDir, self, false)
	if releaseRun != nil {
		defer releaseRun()
	}
	if err != nil {
		logger.Printf("更新运行或版本标记失败：%v", err)
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	strategyStatePath := filepath.Join(cfg.DataDir, "strategy-state.json")
	if err := serveShellPortWithStrategyState(ctx, ln, proxyPortReader(Discover), Discover, strategyStatePath); err != nil && ctx.Err() == nil {
		logger.Printf("PowerShell 端口服务停止：%v", err)
	}
}

func interactive(cfg Config, self string) {
	if installedRunning(filepath.Join(cfg.DataDir, exeName)) && installedBuildMatches(cfg, self) {
		switch messageBox3(title, "PowerShell 助手正在运行。是：打开状态。否：卸载。取消：关闭。") {
		case 1:
			openStatus(cfg)
		case 2:
			doUninstall(cfg, self)
		}
		return
	}
	if !messageBox(title, "安装或升级 RouteMind PowerShell 助手并开启登录自启？\n它不会修改 Clash 配置或 IDM 设置。", true) {
		return
	}
	if err := install(self); err != nil {
		messageBox(title, err.Error(), false)
		return
	}
	messageBox(title, "PowerShell 助手已启动。请在助手面板中复制当前代理命令，或启用 PowerShell profile 自动接入。", false)
}

func doUninstall(cfg Config, self string) {
	if err := uninstall(self); err != nil {
		messageBox(title, "卸载时出错："+err.Error(), false)
		return
	}
	messageBox(title, "已卸载 PowerShell 助手。Clash 配置、IDM 配置和 PowerShell profile 未被自动修改。", false)
}

func ensureVersionMarker(dir string) error {
	path := filepath.Join(dir, "version.txt")
	if data, err := os.ReadFile(path); err == nil && strings.TrimSpace(string(data)) == Version {
		return nil
	}
	tmp, err := os.CreateTemp(dir, ".version-*.tmp")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer os.Remove(name)
	if _, err = tmp.WriteString(Version); err != nil {
		_ = tmp.Close()
		return err
	}
	if err = tmp.Close(); err != nil {
		return err
	}
	return os.Rename(name, path)
}
