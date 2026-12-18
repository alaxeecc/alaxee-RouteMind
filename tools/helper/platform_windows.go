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
	return acquireMutex(mutexName)
}

func acquireMutex(key string) (bool, func()) {
	name, _ := syscall.UTF16PtrFromString(key)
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

func signalOverrideReady() (func(), error) {
	// The panel looks up the loopback listener's PID in this Windows session.
	return holdReadyMarker(fmt.Sprintf("%sOverride47891-%d", mutexName, os.Getpid()))
}

func holdReadyMarker(key string) (func(), error) {
	name, err := syscall.UTF16PtrFromString(key)
	if err != nil {
		return func() {}, err
	}
	h, _, err := procCreateMutexW.Call(0, 0, uintptr(unsafe.Pointer(name)))
	if h == 0 {
		return func() {}, err
	}
	// Unlike the single-instance lock, an observer may still hold a handle.
	// ERROR_ALREADY_EXISTS also gives us a valid handle to keep until close.
	return func() { syscall.CloseHandle(syscall.Handle(h)) }, nil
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

// Keep each candidate on the destination volume for a single rename. A failed
// recovery may leave its file for manual repair; never reuse that path.
func stageHelper(src, dir string) (string, error) {
	in, err := os.Open(src)
	if err != nil {
		return "", err
	}
	defer in.Close()
	out, err := os.CreateTemp(dir, ".helper-*.tmp")
	if err != nil {
		return "", err
	}
	_, err = io.Copy(out, in)
	if err = errors.Join(err, out.Close()); err != nil {
		_ = os.Remove(out.Name())
		return "", err
	}
	return out.Name(), nil
}

func install(self string) error {
	ok, release := acquireMutex(mutexName + "Setup")
	if !ok {
		return errors.New("另一个安装操作正在进行")
	}
	defer release()
	dst := installedPath()
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	return replaceHelper(self, dst, instanceRunning(), startHelper, registerHelper, stopRunning)
}

func registerHelper(dst string) error {
	cmdline := fmt.Sprintf(`"%s" --run`, dst)
	if out, err := hidden(exec.Command("reg.exe", "add", runKey, "/v", runValue, "/t", "REG_SZ", "/d", cmdline, "/f")).CombinedOutput(); err != nil {
		return fmt.Errorf("设置开机自动运行失败：%v %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

func startHelper(dst string) error {
	cmd := exec.Command(dst, "--run")
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: detachedProcess | createNewProcessGroup}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("启动后台程序失败：%w", err)
	}
	defer cmd.Process.Release()
	for i := 0; i < 50; i++ {
		time.Sleep(100 * time.Millisecond)
		if instanceRunning() {
			return nil
		}
	}
	_ = cmd.Process.Kill()
	return errors.New("启动助手超时")
}

// 仅停止安装目录里的助手，保留用户数据与历史。
func stopRunning() {
	cmd := hidden(exec.Command("powershell.exe", "-NoProfile", "-NonInteractive", "-Command",
		`Get-Process -Name routemind-helper -ErrorAction SilentlyContinue | Where-Object { $_.Path -eq $env:RM_INSTALLED -and $_.Id -ne [int]$env:RM_SELF } | Stop-Process -Force`))
	cmd.Env = append(os.Environ(), "RM_INSTALLED="+installedPath(), fmt.Sprintf("RM_SELF=%d", os.Getpid()))
	_ = cmd.Run()
}

func uninstall(self string) error {
	ok, release := acquireMutex(mutexName + "Setup")
	if !ok {
		return errors.New("另一个安装操作正在进行")
	}
	defer release()
	stopRunning()
	if instanceRunning() {
		return errors.New("后台助手仍在运行")
	}
	if err := hidden(exec.Command("reg.exe", "delete", runKey, "/v", runValue, "/f")).Run(); err != nil && hidden(exec.Command("reg.exe", "query", runKey, "/v", runValue)).Run() == nil {
		return errors.New("移除登录自启失败")
	}
	_ = os.Remove(installedPath() + ".previous")
	_ = os.Remove(filepath.Join(dataDir(), "version.txt"))
	if strings.EqualFold(filepath.Clean(self), installedPath()) {
		return nil
	}
	err := os.Remove(installedPath())
	if os.IsNotExist(err) {
		return nil
	}
	return err
}

// Opening for read alone cannot detect a handle that denies replacement.
// Check without moving .previous: it must survive a failed stop or startup.
func checkRollbackTarget(path string) error {
	name, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	const deleteAccess = 0x00010000 // DELETE, required for replacement on Windows
	h, err := syscall.CreateFile(name, syscall.GENERIC_READ|deleteAccess,
		syscall.FILE_SHARE_READ|syscall.FILE_SHARE_WRITE|syscall.FILE_SHARE_DELETE,
		nil, syscall.OPEN_EXISTING, syscall.FILE_ATTRIBUTE_NORMAL, 0)
	if errors.Is(err, syscall.ERROR_FILE_NOT_FOUND) {
		return nil // First upgrade: there is no previous rollback target.
	}
	if err != nil {
		return err
	}
	defer syscall.CloseHandle(h)
	var info syscall.ByHandleFileInformation
	if err := syscall.GetFileInformationByHandle(h, &info); err != nil {
		return err
	}
	if info.FileAttributes&syscall.FILE_ATTRIBUTE_READONLY != 0 {
		return syscall.ERROR_ACCESS_DENIED
	}
	return nil
}

// Publish the rollback target before touching login settings. Save the previous
// target separately so a failed registration can undo the rotation too.
func rotateHelperBackup(candidate, previous string) (string, error) {
	saved, err := stageHelper(previous, filepath.Dir(previous))
	if err != nil && !os.IsNotExist(err) {
		return "", err
	}
	if err := os.Rename(candidate, previous); err != nil {
		if saved != "" {
			_ = os.Remove(saved)
		}
		return "", err
	}
	return saved, nil
}

func replaceHelper(src, dst string, live bool, start, register func(string) error, stop func()) error {
	dir := filepath.Dir(dst)
	// Recheck under the setup mutex. Another panel may have already installed
	// this build; replacing it again would rotate away the real rollback target.
	if sameHelperBuild(src, dst) {
		if !live {
			if err := start(dst); err != nil {
				return err
			}
		}
		// The matching executable, not the instance mutex, identifies the
		// installed version. Explicit rollbacks must report their own version.
		if err := ensureVersionMarker(dir); err != nil {
			return fmt.Errorf("修复助手版本标记失败：%w", err)
		}
		return nil
	}
	staged, err := stageHelper(src, dir)
	if err != nil {
		return fmt.Errorf("准备新版本失败：%w", err)
	}
	defer os.Remove(staged)

	// Leave .previous intact through replacement and startup: it may also
	// be the source of an explicit rollback.
	backup, err := stageHelper(dst, dir)
	if err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("备份失败：%w", err)
	}
	replaced := false
	defer func() {
		// After replacement either rename the copy or keep it for manual recovery.
		if !replaced && backup != "" {
			_ = os.Remove(backup)
		}
	}()
	if live {
		if backup != "" {
			if err := checkRollbackTarget(dst + ".previous"); err != nil {
				return fmt.Errorf("无法替换回退备份：%w", err)
			}
		}
		stop()
		if instanceRunning() {
			return errors.New("旧助手仍在运行，请退出后重试")
		}
	}
	if err = os.Rename(staged, dst); err != nil {
		if live && backup != "" {
			err = errors.Join(err, start(dst))
		}
		return fmt.Errorf("替换程序失败：%w", err)
	}
	replaced = true
	versionPath := filepath.Join(dir, "version.txt")
	oldVersion, _ := os.ReadFile(versionPath)
	var saved string
	if err = start(dst); err == nil {
		if backup != "" {
			previous := dst + ".previous"
			if saved, err = rotateHelperBackup(backup, previous); err == nil {
				backup = previous // Restore from here if registration fails.
			} else {
				err = fmt.Errorf("保存回退备份失败：%w", err)
			}
		}
		if err == nil {
			if err = register(dst); err == nil {
				if saved != "" {
					_ = os.Remove(saved)
				}
				return nil
			}
		}
		stop()
	}
	if len(oldVersion) > 0 {
		_ = os.WriteFile(versionPath, oldVersion, 0644)
	} else {
		_ = os.Remove(versionPath)
	}
	if backup == "" {
		return errors.Join(err, os.Remove(dst))
	}
	if recovery := os.Rename(backup, dst); recovery != nil {
		err = fmt.Errorf("%w，恢复失败：%w，备份在 %s", err, recovery, backup)
		if saved != "" {
			return fmt.Errorf("%w，原回退备份在 %s", err, saved)
		}
		return err
	}
	if saved != "" {
		if recovery := os.Rename(saved, dst+".previous"); recovery != nil {
			err = errors.Join(err, fmt.Errorf("恢复回退备份失败：%w，备份在 %s", recovery, saved))
		}
	}
	if live {
		err = errors.Join(err, start(dst))
	}
	return fmt.Errorf("安装失败，已恢复原程序：%w", err)
}
