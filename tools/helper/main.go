// RouteMind 测速助手
//
// 在电脑空闲时，经过每个节点真实下载一小段数据、并量一次新连接的延迟：
//   - 下载（IDM）：「测速第1名 / RM-第2名 / RM-第3名」设成下载最快的三个节点；
//   - 网站分档（第 5 版起，见 heavy.go / tiers.go）：按实际下载量自动把网站分成「均衡」（图片类）和「大流量」（视频、大文件），
//     各档按「新连接延迟 + 典型大小 ÷ 下载速度」最短挑节点（覆写 v16 的「均衡优选」「大流量优选」）；普通网页仍由 Smart 选。
//   - 能连上优先（第 7 版起，见 guard.go）：走这两档的网站一卡住就马上交还给 Smart；经常卡住的节点、
//     连不上 Cloudflare 上的网站的节点，都不放进这两档。
//   - 网页竞速（第 8 版起，见 race.go，配合覆写 v17）：每条加密网页连接先走 Smart，迟迟没回应就马上经过替补节点再发一次，
//     谁先回应用谁；并量出每条连接的等待时间，写进 status.txt 的「网页体检」。
//   - 直连竞速（第 21 版起，见 direct.go，配合覆写 v21）：经 Clash 直连出口做过证书校验和 HEAD 状态/跳转比较的网站，
//     网页连接可同时尝试直连和 Smart，首个回应路径可能胜出；这里只比较响应特征，不核对页面正文。直连会暴露真实 IP。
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
	"context"
	"errors"
	"flag"
	"fmt"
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

var flagHeavyPort *int

// Version：每次改动行为都 +1。安装时写进 version.txt，新版双击时据此判断是「升级」还是「卸载」。
const Version = "24"

func main() {
	var (
		run       = flag.Bool("run", false, "后台运行")
		once      = flag.Bool("once", false, "做一次完整测速后退出")
		doUninst  = flag.Bool("uninstall", false, "卸载")
		testURLs  = flag.String("test-url", "", "测试文件地址，多个用逗号分开")
		probePort = flag.Int("probe-port", 0, "测速入口端口（默认 47890）")
		fast      = flag.Bool("fast", false, "测试用：缩短所有间隔")
		latURL    = flag.String("latency-url", "", "量延迟用的网址（默认 https://www.gstatic.com/generate_204）")
		cfURL     = flag.String("cf-url", "", "托管在 Cloudflare 上的小网址（默认 https://cp.cloudflare.com/generate_204；none = 不检查）")
	)
	flagHeavyPort = flag.Int("heavy-port", 0, "大流量网站列表的本机端口（默认 47891）")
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
	if *cfURL == "none" {
		cfg.CFCheckURL = ""
	} else if *cfURL != "" {
		cfg.CFCheckURL = *cfURL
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
		runBackground(cfg, *once)
	case *doUninst:
		doUninstall(cfg, self)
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

func runBackground(cfg Config, once bool) {
	ok, release := acquireSingleInstance()
	if !ok && !once {
		return // 已经有一个在跑
	}
	defer release()
	logger := newLogger(cfg, once)
	logger.Printf("==== 测速助手第 %s 版启动（数据目录 %s）====", Version, cfg.DataDir)
	if !once {
		_ = os.WriteFile(filepath.Join(cfg.DataDir, "version.txt"), []byte(Version), 0o644)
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
		hc := DefaultHeavyConfig()
		if *flagHeavyPort > 0 {
			hc.Port = *flagHeavyPort
		}
		h := NewHeavy(hc, cfg.DataDir, ctl, logger.Printf)
		h.OnBadNode = e.BanNode
		dl := NewDLWatch(DefaultDLWatchConfig(), cfg.DataDir, logger.Printf)
		for n, until := range dl.ActiveBans() {
			e.DLBan(n, until)
		}
		h.DL, h.OnDLBan, h.TopHas = dl, e.DLBan, e.TopHas
		rc := NewRacer(DefaultRaceConfig(), cfg.DataDir, logger.Printf, e.RaceBackups)
		dr := NewDirect(DefaultDirectConfig(), cfg.DataDir, logger.Printf)
		dr.Trouble = rc.TroubleSites
		h.Direct = dr
		rc.Direct = dr
		go h.Run(ctx)
		go dr.Run(ctx)
		e.statusExtra = func() string {
			ctl := e.controller()
			if ctl == nil {
				return Advice(nil, errors.New("控制器未连接"))
			}
			px, err := ctl.BaseProxies()
			return Advice(px, err) + "\r\n" + rc.Report() + "\r\n" + dr.Report() + "\r\n" + h.TransferReport() + "\r\n" + dl.Report()
		}
		e.raceLat = rc.NodeLatency
		rc.IDMBusy = dl.Busy
		go rc.Run(ctx)
		go rc.WakeEntrances(ctx, e.controller)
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

func interactive(cfg Config, self string) {
	if instanceRunning() && installedVersion(cfg) != Version {
		// 正在运行的是旧版：直接换成新版，测速成绩保留
		stopRunning()
		time.Sleep(time.Second)
		if err := install(self); err != nil {
			messageBox(title, "升级失败："+err.Error(), false)
			return
		}
		messageBox(title, "已升级到第 "+Version+" 版，测速成绩、网页体检都保留了。\n\n"+
			"这一版更好用了：覆写改由助手在本机提供，以后不用再复制粘贴长脚本。\n"+
			"接下来会打开状态报告（status.txt），照最上面「需要你做的事」做一次就好。", false)
		openStatus(cfg)
		return
	}
	if instanceRunning() {
		switch messageBox3(title, "测速助手（第 "+Version+" 版）正在后台运行。\n\n"+
			"「是」：打开状态报告（最上面写着需要你做的事）\n"+
			"「否」：卸载（会尝试恢复助手调整过的分组）\n"+
			"「取消」：什么也不做") {
		case 1:
			openStatus(cfg)
		case 2:
			if messageBox(title, "确定要卸载测速助手吗？", true) {
				doUninstall(cfg, self)
			}
		}
		return
	}
	ctl, err := Discover()
	if err != nil {
		messageBox(title, "没连上 Clash Party。\n\n请先打开 Clash Party（确认能正常上网），然后再双击一次这个程序。", false)
		return
	}
	px, err := ctl.Proxies()
	if err == nil {
		if _, ok := px[GroupProbe]; !ok {
			// 还没有覆写：照样装上（助手运行后才能在本机提供覆写），再告诉用户导入网址
			if err := install(self); err != nil {
				messageBox(title, "安装失败："+err.Error(), false)
				return
			}
			messageBox(title, "已安装，在后台运行。还差一步（只要做一次）：\n\n"+
				"Clash Party「覆写」页顶部「输入覆写 URL」框里粘贴\n"+OverrideURL+"\n点「导入」，再打开新卡片 RouteMind.js 的「全局启用」。", false)
			return
		}
	}
	if err := install(self); err != nil {
		messageBox(title, "安装失败："+err.Error(), false)
		return
	}
	messageBox(title, fmt.Sprintf("安装完成，已经在后台运行，以后开机会自动运行。\n\n"+
		"测速会尽量安排在可见下载流量较低时；过程中也会抽样检查，检测到达到保护阈值的下载增量或检查异常时会放弃本次结果。\n"+
		"内核快照有间隔，短连接或未被采到的活动可能漏掉，所以不能保证测速完全不占网或绝不影响浏览、下载。\n"+
		"第一次要把所有节点测一遍，可能要分几次、几个小时才测完；测完一部分就会先用起来。\n"+
		"之后，Clash Party「代理」页面的「测速第1名」分组会显示它选出的最快节点。\n\n"+
		"测速结果：%s\n以后想看状态或卸载：再双击一次这个程序。", filepath.Join(cfg.DataDir, "status.txt")), false)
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

func installedVersion(cfg Config) string {
	b, err := os.ReadFile(filepath.Join(cfg.DataDir, "version.txt"))
	if err != nil {
		return "1" // 第 1 版还不写这个文件
	}
	return strings.TrimSpace(string(b))
}
