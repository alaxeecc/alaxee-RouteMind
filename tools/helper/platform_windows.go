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
	"sync"
	"syscall"
	"time"
	"unsafe"
)

const (
	createNoWindow        = 0x08000000
	detachedProcess       = 0x00000008
	createNewProcessGroup = 0x00000200
	synchronizeAccess     = 0x00100000 // SYNCHRONIZE
	waitTimeout           = 0x00000102 // WAIT_TIMEOUT
	errorPipeBusy         = syscall.Errno(231)
	errorAlreadyExists    = syscall.Errno(183)
	mutexName             = `Local\RouteMindHelper`
	runKey                = `HKCU\Software\Microsoft\Windows\CurrentVersion\Run`
	runValue              = "RouteMind"
)

var (
	kernel32                        = syscall.NewLazyDLL("kernel32.dll")
	user32                          = syscall.NewLazyDLL("user32.dll")
	procCreateMutexW                = kernel32.NewProc("CreateMutexW")
	procOpenMutexW                  = kernel32.NewProc("OpenMutexW")
	procMessageBoxW                 = user32.NewProc("MessageBoxW")
	procGetNamedPipeServerProcessId = kernel32.NewProc("GetNamedPipeServerProcessId")
	procQueryFullProcessImageNameW  = kernel32.NewProc("QueryFullProcessImageNameW")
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
	c := newStreamCtl("pipe "+path, func(ctx context.Context) (io.ReadWriteCloser, error) {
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
	var mu sync.Mutex
	var configPath string
	c.configPath = func() string {
		mu.Lock()
		defer mu.Unlock()
		if configPath == "" {
			configPath = pipeConfigPath(path)
		}
		return configPath
	}
	return c
}

// pipeConfigPath resolves the generated Clash Party config for the core
// process serving this pipe. The core executable has no config path argument,
// so derive it from the process image and the Clash Party layout.
func pipeConfigPath(path string) string {
	var f *os.File
	var err error
	for i := 0; i < 5; i++ {
		f, err = os.OpenFile(path, os.O_RDWR|syscall.FILE_FLAG_OVERLAPPED, 0)
		if err == nil {
			break
		}
		if !errors.Is(err, errorPipeBusy) {
			return ""
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err != nil {
		return ""
	}
	defer f.Close()
	var pid uint32
	ok, _, _ := procGetNamedPipeServerProcessId.Call(uintptr(syscall.Handle(f.Fd())), uintptr(unsafe.Pointer(&pid)))
	if ok == 0 || pid == 0 {
		return ""
	}
	process, err := syscall.OpenProcess(0x1000, false, pid) // PROCESS_QUERY_LIMITED_INFORMATION
	if err != nil {
		return ""
	}
	defer syscall.CloseHandle(process)
	buf := make([]uint16, 32768)
	size := uint32(len(buf))
	ok, _, _ = procQueryFullProcessImageNameW.Call(uintptr(process), 0, uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&size)))
	if ok == 0 || size == 0 || size > uint32(len(buf)) {
		return ""
	}
	return clashPartyConfigForCore(syscall.UTF16ToString(buf[:size]), os.Getenv("APPDATA"))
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

// The session lock is shared by --once, standalone copies and older helpers.
// Bind --run to both file identities; desktop._run_marker uses the same format.
func helperRunMarker(dst string) (string, error) {
	identity := func(path string) (string, error) {
		f, err := os.Open(path)
		if err != nil {
			return "", err
		}
		defer f.Close()
		var info syscall.ByHandleFileInformation
		if err := syscall.GetFileInformationByHandle(syscall.Handle(f.Fd()), &info); err != nil {
			return "", err
		}
		return fmt.Sprintf("%08x-%08x%08x", info.VolumeSerialNumber, info.FileIndexHigh, info.FileIndexLow), nil
	}
	dir, err := identity(filepath.Dir(dst))
	if err != nil {
		return "", err
	}
	image, err := identity(dst)
	if err != nil {
		return "", err
	}
	return mutexName + "Run-" + dir + "-" + image, nil
}

func signalInstalledRun(dir, self string) (func(), error) {
	if !strings.EqualFold(filepath.Base(self), exeName) {
		return nil, nil
	}
	data, err := os.Stat(dir)
	if err != nil {
		return nil, err
	}
	parent, err := os.Stat(filepath.Dir(self))
	if err != nil || !os.SameFile(data, parent) {
		return nil, err
	}
	key, err := helperRunMarker(self)
	if err != nil {
		return nil, err
	}
	return holdReadyMarker(key)
}

func installedRunning(dst string) bool {
	return waitForInstalledRun(dst, mutexName, 0) == nil
}

var (
	errHelperConflict     = errors.New("其他助手或单次测速正在占用，请退出后重试")
	errHelperStartTimeout = errors.New("启动助手超时")
)

// The session lock precedes the run marker. Give a concurrent startup time to
// publish it, without waiting for the core or the override listener.
func waitForInstalledRun(dst, session string, timeout time.Duration) error {
	key, err := helperRunMarker(dst)
	if err != nil {
		return err
	}
	deadline := time.Now().Add(timeout)
	for {
		live := mutexExists(session)
		if live && mutexExists(key) {
			return nil
		}
		if !time.Now().Before(deadline) {
			if live {
				return errHelperConflict
			}
			return errHelperStartTimeout
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func mutexExists(key string) bool {
	name, err := syscall.UTF16PtrFromString(key)
	if err != nil {
		return false
	}
	h, _, _ := procOpenMutexW.Call(synchronizeAccess, 0, uintptr(unsafe.Pointer(name)))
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
	return replaceHelper(self, dst, mutexName, startHelper, registerHelper, stopRunning)
}

func registerHelper(dst string) error {
	cmdline := fmt.Sprintf(`"%s" --run`, dst)
	if out, err := hidden(exec.Command("reg.exe", "add", runKey, "/v", runValue, "/t", "REG_SZ", "/d", cmdline, "/f")).CombinedOutput(); err != nil {
		return fmt.Errorf("设置开机自动运行失败：%v %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// A rollback or failure recovery can start a build predating the run marker.
// Require the actual child to stay alive across two observations of the lock.
func waitForPreviousRun(pid int, session string, timeout time.Duration) error {
	h, err := syscall.OpenProcess(synchronizeAccess, false, uint32(pid))
	if err != nil {
		return err
	}
	defer syscall.CloseHandle(h)
	deadline := time.Now().Add(timeout)
	for {
		live := mutexExists(session)
		result, err := syscall.WaitForSingleObject(h, 150)
		if err != nil {
			return err
		}
		if result != waitTimeout {
			if mutexExists(session) {
				return errHelperConflict
			}
			return errors.New("原助手启动后已退出")
		}
		if live && mutexExists(session) {
			return nil
		}
		if !time.Now().Before(deadline) {
			return errors.New("启动原助手超时")
		}
	}
}

func startHelper(dst string, previous bool) error {
	if previous && mutexExists(mutexName) {
		return errHelperConflict
	}
	cmd := exec.Command(dst, "--run")
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: detachedProcess | createNewProcessGroup}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("启动后台程序失败：%w", err)
	}
	var err error
	if previous {
		err = waitForPreviousRun(cmd.Process.Pid, mutexName, 5*time.Second)
	} else {
		err = waitForInstalledRun(dst, mutexName, 5*time.Second)
	}
	if err != nil && cmd.Process.Kill() == nil {
		_ = cmd.Wait() // Release the executable before restoring the backup.
	} else {
		_ = cmd.Process.Release()
	}
	return err
}

// Older builds have no run marker. Match the installed background process, not
// an unrelated holder of the session lock, before stopping it for an upgrade.
func stopRunning() error {
	cmd := hidden(exec.Command("powershell.exe", "-NoProfile", "-NonInteractive", "-Command", `
		$ErrorActionPreference = 'Stop'
		$session = (Get-Process -Id $PID).SessionId
		foreach ($p in (Get-Process -Name routemind-helper -ErrorAction SilentlyContinue)) {
			if ($p.Id -eq [int]$env:RM_SELF -or $p.SessionId -ne $session) { continue }
			try { $path = $p.Path } catch { continue }
			if ($path -ne $env:RM_INSTALLED) { continue }
			$info = Get-CimInstance Win32_Process -Filter "ProcessId=$($p.Id)"
			if ($p.HasExited) { continue }
			# Only the background invocation used by setup and login is ours to stop.
			if ($info.CommandLine -notmatch '^\s*(?:"[^"]+"|\S+)\s+--?run\s*$') { exit 1 }
			try { $p.Kill() } catch { if (-not $p.HasExited) { throw } }
			if (-not $p.WaitForExit(2000)) { exit 1 }
		}
		exit 0`))
	cmd.Env = append(os.Environ(), "RM_INSTALLED="+installedPath(), fmt.Sprintf("RM_SELF=%d", os.Getpid()))
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("无法停止安装目录中的后台助手，请退出后重试：%w", err)
	}
	return nil
}

// A successful process lookup does not guarantee the session lock is free.
// Allow observers to close their handles, but never stop another copy.
func stopAndWait(session string, stop func() error) error {
	if err := stop(); err != nil {
		return err
	}
	deadline := time.Now().Add(500 * time.Millisecond)
	for mutexExists(session) {
		if !time.Now().Before(deadline) {
			return errHelperConflict
		}
		time.Sleep(25 * time.Millisecond)
	}
	return nil
}

func uninstall(self string) error {
	ok, release := acquireMutex(mutexName + "Setup")
	if !ok {
		return errors.New("另一个安装操作正在进行")
	}
	defer release()
	if err := stopAndWait(mutexName, stopRunning); err != nil {
		return err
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

func replaceHelper(src, dst, session string, start func(string, bool) error, register func(string) error, stop func() error) error {
	dir := filepath.Dir(dst)
	// Recheck under the setup mutex. Another panel may have already installed
	// this build; replacing it again would rotate away the real rollback target.
	if sameHelperBuild(src, dst) {
		// Matching bytes identify the file, not the holder of the session lock.
		// Never repair version.txt for a foreign copy or a one-shot probe.
		live := mutexExists(session)
		if live {
			err := waitForInstalledRun(dst, session, 250*time.Millisecond)
			if err != nil && !errors.Is(err, errHelperStartTimeout) {
				return err
			}
			live = err == nil // The shared lock may have disappeared while waiting.
		}
		if !live {
			if err := start(dst, false); err != nil {
				return err
			}
		}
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
	live := mutexExists(session)
	if live {
		if backup != "" {
			if err := checkRollbackTarget(dst + ".previous"); err != nil {
				return fmt.Errorf("无法替换回退备份：%w", err)
			}
		}
		if err := stopAndWait(session, stop); err != nil {
			return err
		}
	}
	if err = os.Rename(staged, dst); err != nil {
		if live && backup != "" {
			err = errors.Join(err, start(dst, true))
		}
		return fmt.Errorf("替换程序失败：%w", err)
	}
	replaced = true
	versionPath := filepath.Join(dir, "version.txt")
	oldVersion, _ := os.ReadFile(versionPath)
	var saved string
	if err = start(dst, src == dst+".previous"); err == nil {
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
		if stopErr := stopAndWait(session, stop); stopErr != nil {
			// Don't stamp the old version onto a candidate that is still running.
			err = errors.Join(err, stopErr)
			if backup != "" {
				err = fmt.Errorf("%w，备份在 %s", err, backup)
			}
			if saved != "" {
				err = fmt.Errorf("%w，原回退备份在 %s", err, saved)
			}
			return err
		}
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
		err = errors.Join(err, start(dst, true))
	}
	return fmt.Errorf("安装失败，已恢复原程序：%w", err)
}
