//go:build windows

package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"
	"unsafe"
)

const (
	createNoWindow        = 0x08000000
	detachedProcess       = 0x00000008
	createNewProcessGroup = 0x00000200
	errorPipeBusy         = syscall.Errno(231)
	errorAlreadyExists    = syscall.Errno(183)
	mutexName             = `Local\RouteMindHelper`
	runKey                = `HKCU\Software\Microsoft\Windows\CurrentVersion\Run`
	runValue              = "RouteMind"
	exeName               = "routemind-helper.exe"
)

var (
	kernel32         = syscall.NewLazyDLL("kernel32.dll")
	user32           = syscall.NewLazyDLL("user32.dll")
	procCreateMutexW = kernel32.NewProc("CreateMutexW")
	procOpenMutexW   = kernel32.NewProc("OpenMutexW")
	procMessageBoxW  = user32.NewProc("MessageBoxW")
)

func hidden(cmd *exec.Cmd) *exec.Cmd {
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: createNoWindow}
	return cmd
}

func dataDir() string {
	if d := os.Getenv("RM_DATA_DIR"); d != "" {
		return d
	}
	base := os.Getenv("LOCALAPPDATA")
	if base == "" {
		base, _ = os.UserConfigDir()
	}
	return filepath.Join(base, "RouteMind")
}

// ---------- 找 Clash Party 的命名管道 ----------

func pipeCtl(path string) *Ctl {
	return newStreamCtl("pipe "+path, func(ctx context.Context) (io.ReadWriteCloser, error) {
		var lastErr error
		for i := 0; i < 20; i++ {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			// Overlapped handles let os.File.Close cancel a blocked pipe Read/Write.
			f, err := os.OpenFile(path, os.O_RDWR|syscall.FILE_FLAG_OVERLAPPED, 0)
			if err == nil {
				return f, nil
			}
			lastErr = err
			if !errors.Is(err, errorPipeBusy) {
				return nil, err
			}
			timer := time.NewTimer(50 * time.Millisecond)
			select {
			case <-ctx.Done():
				timer.Stop()
				return nil, ctx.Err()
			case <-timer.C:
			}
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		return nil, lastErr
	})
}

func listPipes() []string {
	var out []string
	pattern, _ := syscall.UTF16PtrFromString(`\\.\pipe\*`)
	var fd syscall.Win32finddata
	h, err := syscall.FindFirstFile(pattern, &fd)
	if err != nil {
		return nil
	}
	defer syscall.FindClose(h)
	for {
		name := syscall.UTF16ToString(fd.FileName[:])
		if strings.Contains(strings.ToLower(name), "mihomo") {
			out = append(out, `\\.\pipe\`+name)
		}
		if err := syscall.FindNextFile(h, &fd); err != nil {
			break
		}
	}
	return out
}

var pipeArgRe = regexp.MustCompile(`-ext-ctl-pipe\s+"?([^"\s]+)`)

func pipesFromProcessCmdline() []string {
	ps := `Get-CimInstance Win32_Process -Filter "Name like 'mihomo%'" | ForEach-Object { $_.CommandLine }`
	out, err := hidden(exec.Command("powershell.exe", "-NoProfile", "-NonInteractive", "-Command", ps)).Output()
	if err != nil {
		return nil
	}
	var res []string
	for _, m := range pipeArgRe.FindAllStringSubmatch(string(out), -1) {
		res = append(res, m[1])
	}
	return res
}

func platformCandidates() []*Ctl {
	seen := map[string]bool{}
	var out []*Ctl
	add := func(paths []string) {
		for _, p := range paths {
			if !seen[p] {
				seen[p] = true
				out = append(out, pipeCtl(p))
			}
		}
	}
	add(listPipes())
	if len(out) == 0 {
		add(pipesFromProcessCmdline())
	}
	return out
}

// ---------- 单实例 ----------

func acquireSingleInstance() (bool, func()) {
	name, _ := syscall.UTF16PtrFromString(mutexName)
	h, _, err := procCreateMutexW.Call(0, 0, uintptr(unsafe.Pointer(name)))
	if h == 0 {
		return false, func() {}
	}
	if errors.Is(err, errorAlreadyExists) {
		syscall.CloseHandle(syscall.Handle(h))
		return false, func() {}
	}
	return true, func() { syscall.CloseHandle(syscall.Handle(h)) }
}

func instanceRunning() bool {
	name, _ := syscall.UTF16PtrFromString(mutexName)
	h, _, _ := procOpenMutexW.Call(0x00100000, 0, uintptr(unsafe.Pointer(name)))
	if h != 0 {
		syscall.CloseHandle(syscall.Handle(h))
		return true
	}
	return false
}

// ---------- 弹窗 ----------

func messageBox(title, text string, yesNo bool) bool {
	t, _ := syscall.UTF16PtrFromString(title)
	m, _ := syscall.UTF16PtrFromString(text)
	flags := uintptr(0x40) // MB_ICONINFORMATION
	if yesNo {
		flags = 0x04 | 0x20 // MB_YESNO | MB_ICONQUESTION
	}
	r, _, _ := procMessageBoxW.Call(0, uintptr(unsafe.Pointer(m)), uintptr(unsafe.Pointer(t)), flags)
	return r == 6 // IDYES
}

// messageBox3：是 / 否 / 取消。返回 1 = 是，2 = 否，0 = 取消。
func messageBox3(title, text string) int {
	t, _ := syscall.UTF16PtrFromString(title)
	m, _ := syscall.UTF16PtrFromString(text)
	r, _, _ := procMessageBoxW.Call(0, uintptr(unsafe.Pointer(m)), uintptr(unsafe.Pointer(t)), 0x03|0x20) // MB_YESNOCANCEL | MB_ICONQUESTION
	switch r {
	case 6:
		return 1
	case 7:
		return 2
	}
	return 0
}

// openStatus：用记事本打开 status.txt。
func openStatus(cfg Config) {
	p := filepath.Join(cfg.DataDir, "status.txt")
	if _, err := os.Stat(p); err != nil {
		_ = os.WriteFile(p, []byte("测速助手刚开始运行，几分钟后再看。\r\n\r\n"+Advice(nil, errors.New("未连接"))), 0o644)
	}
	_ = exec.Command("notepad.exe", p).Start()
}

// ---------- 安装 / 卸载 ----------

func installedPath() string { return filepath.Join(dataDir(), exeName) }

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	tmp := dst + ".new"
	out, err := os.Create(tmp)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	out.Close()
	_ = os.Remove(dst)
	return os.Rename(tmp, dst)
}

func install(self string) error {
	dst := installedPath()
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	if !strings.EqualFold(filepath.Clean(self), filepath.Clean(dst)) {
		var err error
		for i := 0; i < 8; i++ { // 刚结束的旧版可能还没完全退出，文件被占用，多试几次
			if err = copyFile(self, dst); err == nil {
				break
			}
			time.Sleep(time.Second)
		}
		if err != nil {
			return fmt.Errorf("复制程序失败：%w", err)
		}
	}
	cmdline := fmt.Sprintf(`"%s" --run`, dst)
	if out, err := hidden(exec.Command("reg.exe", "add", runKey, "/v", runValue, "/t", "REG_SZ", "/d", cmdline, "/f")).CombinedOutput(); err != nil {
		return fmt.Errorf("设置开机自动运行失败：%v %s", err, strings.TrimSpace(string(out)))
	}
	cmd := exec.Command(dst, "--run")
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: detachedProcess | createNewProcessGroup}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("启动后台程序失败：%w", err)
	}
	_ = cmd.Process.Release()
	return nil
}

// stopRunning：结束正在后台运行的助手（不包括自己）。
func stopRunning() {
	_ = hidden(exec.Command("taskkill.exe", "/F", "/IM", exeName, "/FI", fmt.Sprintf("PID ne %d", os.Getpid()))).Run()
}

func uninstall(self string) error {
	stopRunning()
	_ = hidden(exec.Command("reg.exe", "delete", runKey, "/v", runValue, "/f")).Run()
	dir := dataDir()
	if strings.HasPrefix(strings.ToLower(filepath.Clean(self)), strings.ToLower(filepath.Clean(dir))+`\`) {
		// 自己就在安装目录里：退出后再删
		c := hidden(exec.Command("cmd.exe", "/C", fmt.Sprintf(`ping 127.0.0.1 -n 3 > nul & rmdir /S /Q "%s"`, dir)))
		return c.Start()
	}
	return os.RemoveAll(dir)
}
