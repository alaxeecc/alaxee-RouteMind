//go:build !windows

package main

import (
	"context"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"time"
)

// 非 Windows：只用于开发和测试。支持 Unix socket（RM_CTL_UNIX 环境变量）。
func platformCandidates() []*Ctl {
	p := os.Getenv("RM_CTL_UNIX")
	if p == "" {
		return nil
	}
	return []*Ctl{newStreamCtl("unix "+p, func(ctx context.Context) (io.ReadWriteCloser, error) {
		dialer := net.Dialer{Timeout: 3 * time.Second}
		return dialer.DialContext(ctx, "unix", p)
	})}
}

func dataDir() string {
	if d := os.Getenv("RM_DATA_DIR"); d != "" {
		return d
	}
	h, _ := os.UserHomeDir()
	return filepath.Join(h, ".routemind")
}

func acquireSingleInstance() (bool, func())             { return true, func() {} }
func installedRunning(string) bool                      { return false }
func signalInstalledRun(string, string) (func(), error) { return nil, nil }
func messageBox(title, text string, yesNo bool) bool {
	fmt.Printf("[%s]\n%s\n", title, text)
	return false
}
func messageBox3(title, text string) int {
	fmt.Printf("[%s]\n%s\n", title, text)
	return 0
}
func openStatus(cfg Config)       { fmt.Println(filepath.Join(cfg.DataDir, "status.txt")) }
func install(self string) error   { return fmt.Errorf("只支持 Windows") }
func uninstall(self string) error { return fmt.Errorf("只支持 Windows") }

func signalOverrideReady() (func(), error) { return func() {}, nil }
