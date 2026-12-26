// RouteMind 测速助手
//
// 在电脑空闲时，经过每个节点真实下载一小段数据并量一次新连接的延迟：
//   - 下载（IDM）：「测速第1名 / RM-第2名 / RM-第3名」设成下载最快的节点；
//   - 网页、视频、图片按用户规则和系统兜底；不再做网站分档、网页竞速、自动直连或 AI 专线。
// 助手没在运行时，这些分组默认就是 SMART-NEXUS。
//
// 用法（Windows）：
//   双击                → 安装（复制到 %LOCALAPPDATA%\RouteMind，设为开机自动运行，并马上在后台启动）
//   已安装时再双击      → 是 = 打开状态报告，否 = 卸载
//   --run               → 后台运行（开机自动运行时用的就是这个）
//   --once              → 立即做一次完整测速后退出（调试用）
//   --controller URL --secret S  → 不找命名管道，直接连这个 HTTP 控制地址（测试用）

package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"flag"
	"io"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

const title = "RouteMind 测速助手"
const exeName = "routemind-helper.exe"

// Version：每次改动行为都 +1。安装时写进 version.txt，新版双击时据此判断是「升级」还是「卸载」。
const Version = "26.4"

func main() {
	var (
		run       = flag.Bool("run", false, "后台运行")
		once      = flag.Bool("once", false, "做一次完整测速后退出")
		doUninst  = flag.Bool("uninstall", false, "卸载")
		doInstall = flag.Bool("install", false, "安装或升级")
		rollback  = flag.Bool("rollback", false, "恢复上一版本")
		testURLs  = flag.String("test-url", "", "测试文件地址，多个用逗号分开")
		probePort = flag.Int("probe-port", 0, "测速入口端口（默认 47890）")
		fast      = flag.Bool("fast", false, "测试用：缩短所有间隔")
		latURL    = flag.String("latency-url", "", "量延迟用的网址（默认 https://www.gstatic.com/generate_204）")
	)
	flag.StringVar(&flagController, "controller", "", "HTTP 控制地址，例如 http://127.0.0.1:9090")
	flag.StringVar(&flagSecret, "secret", "", "控制接口 secret")
	flag.Parse()

	cfg := DefaultConfig()
	cfg.DataDir = dataDir()
	if *testURLs != "" {
		cfg.TestURLs = strings.Split(*testURLs, ",")
	}
	if *latURL != "" {
		cfg.LatencyURL = *latURL
	}
	if *probePort > 0 {
		cfg.ProbePort = *probePort
	}
	if *fast {
		cfg.StartupDelay, cfg.Tick, cfg.QuickEvery, cfg.ActiveBytes = 0, 2*time.Second, 5*time.Second, 0
		cfg.Gap = 500 * time.Millisecond
		cfg.QuietFor = 0
	}
	_ = os.MkdirAll(cfg.DataDir, 0o755)
	self, _ := os.Executable()

	switch {
	case *run || *once:
		runBackground(cfg, self, *once)
	case *doUninst:
		doUninstall(cfg, self)
	case *doInstall || *rollback:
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

// Called only after taking the session lock. Neither a one-shot probe nor a
// standalone copy may advertise the installed build or change its version.
func markBackgroundRun(dir, self string, once bool) (func(), error) {
	if once {
		return func() {}, nil
	}
	release, err := signalInstalledRun(dir, self)
	if err != nil || release == nil {
		return func() {}, err
	}
	// Keep the identity visible even if a locked version.txt needs later repair.
	return release, ensureVersionMarker(dir)
}

func runBackground(cfg Config, self string, once bool) {
	ok, release := acquireSingleInstance()
	if !ok {
		if once {
			os.Exit(2)
		}
		return // 已经有一个在跑
	}
	defer release()
	logger := newLogger(cfg, once)
	logger.Printf("==== 测速助手第 %s 版启动（数据目录 %s）====", Version, cfg.DataDir)
	clearRun, err := markBackgroundRun(cfg.DataDir, self, once)
	defer clearRun()
	if err != nil {
		logger.Print("更新助手运行或版本标记失败，请检查安装目录后重试安装")
	}

	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()

	var ctl *Ctl
	for {
		c, err := Discover()
		if err == nil {
			ctl = c
			break
		}
		if once {
			logger.Printf("%v", err)
			os.Exit(2)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(30 * time.Second):
		}
	}
	logger.Printf("已连上内核：%s", ctl.Desc)
	e := NewEngine(cfg, ctl, logger)
	if !once {
		stopped := serveOverrides(ctx, e.controller, logger.Printf)
		defer func() {
			cancel()
			<-stopped // 进程退出前等内核完成在途的规则读取。
		}()
		e.statusExtra = func() string {
			ctl := e.controller()
			if ctl == nil {
				return Advice(nil, errors.New("控制器未连接"))
			}
			px, err := ctl.BaseProxies()
			return Advice(px, err)
		}
	}
	if once {
		e.yield = false
		if err := e.Round(ctx, true); err != nil {
			logger.Printf("测速失败：%v", err)
			os.Exit(1)
		}
		return
	}
	e.Run(ctx)
	logger.Printf("收到退出信号，尝试恢复助手调整过的分组")
	e.Reset()
}

// Different builds of the same version may not support the same panel features.
func installedBuildMatches(cfg Config, self string) bool {
	return installedVersion(cfg) == Version && sameHelperBuild(self, filepath.Join(cfg.DataDir, exeName))
}

// The version marker may be stale even after a successful start. Compare the
// actual files, but never skip an explicit rollback.
func sameHelperBuild(self, dst string) bool {
	if strings.HasSuffix(self, ".previous") {
		return false
	}
	digest := func(path string) []byte {
		f, err := os.Open(path)
		if err != nil {
			return nil
		}
		defer f.Close()
		h := sha256.New()
		if _, err := io.Copy(h, f); err != nil {
			return nil
		}
		return h.Sum(nil)
	}
	src := digest(self)
	return src != nil && bytes.Equal(src, digest(dst))
}

func interactive(cfg Config, self string) {
	if installedRunning(filepath.Join(cfg.DataDir, exeName)) && installedBuildMatches(cfg, self) {
		switch messageBox3(title, "后台助手正在运行。是：打开报告。否：卸载助手。取消：关闭。") {
		case 1:
			openStatus(cfg)
		case 2:
			if messageBox(title, "请先关闭 RouteMind 和 DNS-off 覆写。确定卸载助手吗？", true) {
				doUninstall(cfg, self)
			}
		}
		return
	}
	if !messageBox(title, "安装或升级到 "+Version+" 并开启登录自启？后台测速消耗流量，网页直连可能向网站暴露真实 IP。", true) {
		return
	}
	if err := install(self); err != nil {
		messageBox(title, err.Error(), false)
		return
	}
	messageBox(title, "助手已启动。首次使用请在 Clash Party 全局启用覆写：\n"+OverrideURL, false)
}

func doUninstall(cfg Config, self string) {
	if err := uninstall(self); err != nil {
		messageBox(title, "卸载时出错："+err.Error(), false)
		return
	}
	if ctl, err := Discover(); err == nil {
		e := &Engine{cfg: Config{}, ctl: ctl, logf: func(string, ...any) {}, now: time.Now, st: &State{Nodes: map[string]*NodeStat{}}} // 不写文件（目录正在删除）
		e.Reset()
	}
	messageBox(title, "已执行卸载，并尝试恢复助手调整过的分组；无法确认每个分组是否恢复成功。\n\n若网络出现异常，可在 Clash Party 的覆写页关闭 RouteMind 覆写。", false)
}

// Startup and a repeated install can overlap. Never truncate the old marker
// in place or require write access when it already reports the right version.
func ensureVersionMarker(dir string) error {
	path := filepath.Join(dir, "version.txt")
	var lastErr error
	for attempt := 0; attempt < 3; attempt++ {
		if attempt > 0 {
			time.Sleep(10 * time.Millisecond)
		}
		data, err := os.ReadFile(path)
		if err != nil && !os.IsNotExist(err) {
			return err
		}
		if strings.TrimSpace(string(data)) == Version {
			return nil
		}
		tmp, err := os.CreateTemp(dir, ".version-*.tmp")
		if err != nil {
			return err
		}
		_, err = tmp.WriteString(Version)
		if err = errors.Join(err, tmp.Close()); err == nil {
			err = os.Rename(tmp.Name(), path)
		}
		if err == nil {
			return nil
		}
		// A racing startup may have repaired the marker meanwhile, and a reader
		// of the old file briefly blocks the rename on Windows. Recheck first.
		_ = os.Remove(tmp.Name())
		lastErr = err
	}
	return lastErr
}

func installedVersion(cfg Config) string {
	b, err := os.ReadFile(filepath.Join(cfg.DataDir, "version.txt"))
	if err != nil {
		return "1" // 第 1 版还不写这个文件
	}
	return strings.TrimSpace(string(b))
}
