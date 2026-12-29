//go:build windows

package main

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

// These binaries use the real Windows session mutex. Never run them as part of
// ordinary go test, on a developer machine, or on a self-hosted runner.
func TestHelperProcesses(t *testing.T) {
	current, legacy := os.Getenv("RM_TEST_HELPER"), os.Getenv("RM_TEST_LEGACY")
	if current == "" && legacy == "" {
		t.Skip("requires the Windows packaging step")
	}
	temp := os.Getenv("RUNNER_TEMP")
	if os.Getenv("GITHUB_ACTIONS") != "true" || os.Getenv("RUNNER_ENVIRONMENT") != "github-hosted" ||
		!filepath.IsAbs(temp) || !filepath.IsAbs(current) || !filepath.IsAbs(legacy) {
		t.Fatal("requires both builds on an isolated GitHub-hosted runner")
	}
	checkSession := func() {
		t.Helper()
		if mutexExists(mutexName) || mutexExists(mutexName+"Setup") || len(listPipes()) != 0 {
			t.Fatal("expected an empty helper session with no core")
		}
		if err := exec.Command("powershell.exe", "-NoProfile", "-NonInteractive", "-Command",
			`if (Get-Process -Name 'mihomo*','routemind-helper' -ErrorAction SilentlyContinue) { exit 1 }; exit 0`).Run(); err != nil {
			t.Fatal("expected no running helper or core")
		}
		if err, ok := exec.Command("reg.exe", "query", runKey, "/v", runValue).Run().(*exec.ExitError); !ok || err.ExitCode() != 1 {
			t.Fatal("expected no helper login entry")
		}
	}
	checkSession()
	t.Cleanup(checkSession)
	t.Setenv("TMP", temp)
	t.Setenv("TEMP", temp)

	// Exercise the real replacement, launch and stop paths, but never write HKCU.
	noRegister := func(string) error { return errors.New("unexpected same-build registration") }

	for _, mode := range []string{"foreign", "legacy", "standalone", "once"} {
		t.Run(mode, func(t *testing.T) {
			dst := prepareProcessInstall(t, current, legacy)
			image, data, arg := dst, dataDir(), "--run"
			var probing chan struct{}
			switch mode {
			case "foreign", "legacy":
				data = t.TempDir()
				image = filepath.Join(data, exeName)
				src := current
				if mode == "legacy" {
					src = legacy
				}
				copyProcessImage(t, src, image)
			case "standalone":
				image = filepath.Join(data, "standalone.exe")
				copyProcessImage(t, current, image)
			case "once":
				// Only the legacy helper supports --once. Never let it reach a real core.
				image = filepath.Join(t.TempDir(), exeName)
				copyProcessImage(t, legacy, image)
				arg = "--once"
				// Keep a plain --once invocation in discovery, before any measurement.
				probing = make(chan struct{}, 1)
				release := make(chan struct{})
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.URL.Path != "/version" {
						t.Errorf("unexpected request: %s", r.URL.Path)
					}
					select {
					case probing <- struct{}{}:
					default:
					}
					<-release
				}))
				t.Cleanup(func() { close(release); server.Close() })
				work := filepath.Join(os.Getenv("APPDATA"), "mihomo-party", "work")
				if err := os.MkdirAll(work, 0o700); err != nil {
					t.Fatal(err)
				}
				config := "external-controller: " + server.Listener.Addr().String() + "\n"
				if err := os.WriteFile(filepath.Join(work, "config.yaml"), []byte(config), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			pid := runProcessImage(t, image, data, arg)
			if mode == "once" {
				select {
				case <-probing:
				case <-time.After(10 * time.Second):
					t.Fatal("--once did not reach the isolated controller")
				}
			}
			if mode == "foreign" {
				if err := waitForInstalledRun(image, mutexName, 5*time.Second); err != nil {
					t.Fatal(err)
				}
			}
			if err := replaceHelper(current, dst, mutexName, startHelper, noRegister, stopRunning); !errors.Is(err, errHelperConflict) {
				t.Fatalf("expected a same-build conflict, got %v", err)
			}
			if err := stopAndWait(mutexName, stopRunning); err == nil {
				t.Fatal("setup accepted an unrelated session as stopped")
			}
			if err := waitForPreviousRun(pid, mutexName, time.Second); err != nil {
				t.Fatalf("setup interrupted the other process: %v", err)
			}
			checkProcessInstall(t, current, legacy, "busy", "stale")
		})
	}

	t.Run("core-restart", func(t *testing.T) {
		dst := prepareProcessInstall(t, current, legacy)
		work := filepath.Join(os.Getenv("APPDATA"), "mihomo-party", "work")
		startCore := func(dir, ports string) (*httptest.Server, func()) {
			t.Helper()
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			var offline atomic.Bool
			core := testController(t, func(w http.ResponseWriter, r *http.Request) {
				if offline.Load() {
					http.Error(w, "restarting", http.StatusServiceUnavailable)
					return
				}
				_, _ = io.WriteString(w, ports)
			})
			config := filepath.Join(dir, "config.yaml")
			if err := os.WriteFile(config, []byte("external-controller: "+core.Listener.Addr().String()+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			return core, func() { offline.Store(true) }
		}
		client := &http.Client{Timeout: 5 * time.Second}
		defer client.CloseIdleConnections()
		check := func(status int, port string) {
			t.Helper()
			resp, err := client.Get("http://127.0.0.1:47891/shell-port")
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			body, err := io.ReadAll(resp.Body)
			if err != nil || resp.StatusCode != status || (port != "" && string(body) != port) {
				t.Fatalf("got status %d, body %q, err %v; want %d %s", resp.StatusCode, body, err, status, port)
			}
		}
		pid := runProcessImage(t, dst, dataDir(), "--run")
		checkProcessInstall(t, current, legacy, "live", Version)
		check(http.StatusServiceUnavailable, "")
		first, _ := startCore(work, `{"mixed-port":17001}`)
		time.Sleep(1100 * time.Millisecond) // Failed discovery has a one-second cooldown.
		check(http.StatusOK, "17001")
		// Allocate a different address while the first is still bound.
		_, disableSecond := startCore(work, `{"port":17002}`)
		first.Close()
		check(http.StatusOK, "17002")
		// Leave the second address listed first with a working /version only.
		startCore(filepath.Join(work, "new"), `{"mixed-port":17003}`)
		disableSecond()
		check(http.StatusOK, "17003")
		if err := waitForPreviousRun(pid, mutexName, time.Second); err != nil {
			t.Fatal("core restart interrupted the helper process:", err)
		}
	})

	t.Run("occupied-port", func(t *testing.T) {
		dst := prepareProcessInstall(t, current, legacy)
		ln, err := listenShellPort()
		if err != nil {
			t.Fatal(err)
		}
		defer ln.Close()
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := exec.CommandContext(ctx, dst, "--run").Run(); err != nil {
			t.Fatal(err)
		}
		checkProcessInstall(t, current, legacy, "stopped", "stale")
	})

	t.Run("reinstall", func(t *testing.T) {
		dst := prepareProcessInstall(t, current, legacy)
		pid := runProcessImage(t, dst, dataDir(), "--run")
		checkProcessInstall(t, current, legacy, "live", Version)
		marker := filepath.Join(dataDir(), "version.txt")
		for _, change := range []string{"stale", "missing", "current"} {
			switch change {
			case "stale":
				if err := os.WriteFile(marker, []byte("stale"), 0o600); err != nil {
					t.Fatal(err)
				}
			case "missing":
				if err := os.Remove(marker); err != nil {
					t.Fatal(err)
				}
			}
			if err := replaceHelper(current, dst, mutexName, startHelper, noRegister, stopRunning); err != nil {
				t.Fatalf("%s marker: %v", change, err)
			}
			if err := waitForPreviousRun(pid, mutexName, time.Second); err != nil {
				t.Fatalf("reinstall restarted the running process: %v", err)
			}
			checkProcessInstall(t, current, legacy, "live", Version)
		}
		if err := stopAndWait(mutexName, stopRunning); err != nil {
			t.Fatal(err)
		}
		checkProcessInstall(t, current, legacy, "stopped", Version)
	})

	t.Run("upgrade-rollback", func(t *testing.T) {
		dst := prepareProcessInstall(t, legacy, current)
		runProcessImage(t, dst, dataDir(), "--run")
		checkProcessInstall(t, legacy, current, "busy", "24.10")
		registrations := 0
		register := func(path string) error {
			if path != dst {
				t.Fatalf("unexpected login target: %s", path)
			}
			registrations++
			return nil
		}
		if err := replaceHelper(current, dst, mutexName, startHelper, register, stopRunning); err != nil {
			t.Fatal(err)
		}
		checkProcessInstall(t, current, legacy, "live", Version)
		if err := replaceHelper(dst+".previous", dst, mutexName, startHelper, register, stopRunning); err != nil {
			t.Fatal(err)
		}
		checkProcessInstall(t, legacy, current, "busy", "24.10")
		if registrations != 2 {
			t.Fatalf("expected two registration calls, got %d", registrations)
		}
	})

	for _, stage := range []string{"start", "register"} {
		t.Run("recover-"+stage, func(t *testing.T) {
			dst := prepareProcessInstall(t, legacy, current)
			runProcessImage(t, dst, dataDir(), "--run")
			checkProcessInstall(t, legacy, current, "busy", "24.10")
			candidate := current
			registrationErr := errors.New("test registration failure")
			if stage == "start" {
				candidate = filepath.Join(t.TempDir(), "invalid.exe")
				if err := os.WriteFile(candidate, []byte("not a PE image"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			// Fail at the registration boundary, never change login settings.
			register := func(string) error {
				if stage != "register" {
					t.Fatal("invalid candidate reached registration")
				}
				checkProcessInstall(t, current, legacy, "live", Version)
				return registrationErr
			}
			err := replaceHelper(candidate, dst, mutexName, startHelper, register, stopRunning)
			if stage == "start" {
				// CreateProcess can report bad format (193) or machine mismatch (216).
				var launch *os.PathError
				if !errors.As(err, &launch) || launch.Op != "fork/exec" || launch.Path != dst ||
					(!errors.Is(launch.Err, syscall.Errno(193)) && !errors.Is(launch.Err, syscall.Errno(216))) {
					t.Errorf("expected Windows to reject the invalid installed image, got %v", err)
				}
			} else if !errors.Is(err, registrationErr) {
				t.Errorf("expected %v, got %v", registrationErr, err)
			}
			checkProcessInstall(t, legacy, current, "busy", "24.10")
		})
	}
}

func copyProcessImage(t *testing.T, src, dst string) {
	t.Helper()
	data, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dst, data, 0o700); err != nil {
		t.Fatal(err)
	}
}

func prepareProcessInstall(t *testing.T, image, previous string) string {
	t.Helper()
	base := filepath.Join(t.TempDir(), "isolated profile")
	t.Setenv("LOCALAPPDATA", base)
	t.Setenv("APPDATA", filepath.Join(base, "roaming"))
	t.Setenv("RM_DATA_DIR", filepath.Join(base, "RouteMind"))
	if err := os.MkdirAll(dataDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	dst := installedPath()
	copyProcessImage(t, image, dst)
	copyProcessImage(t, previous, dst+".previous")
	if err := os.WriteFile(filepath.Join(dataDir(), "version.txt"), []byte("stale"), 0o600); err != nil {
		t.Fatal(err)
	}
	// After the direct child is reaped, stop any detached replacement started
	// by setup, before restoring the environment or deleting the temp tree.
	t.Cleanup(func() {
		if mutexExists(mutexName) {
			if err := stopAndWait(mutexName, stopRunning); err != nil {
				t.Errorf("cleanup: %v", err)
			}
		}
		if key, err := helperRunMarker(dst); err != nil || mutexExists(key) || mutexExists(mutexName+"Setup") {
			t.Errorf("missing installation or leaked setup/run marker: %v", err)
		}
	})
	return dst
}

func runProcessImage(t *testing.T, image, data string, args ...string) int {
	t.Helper()
	cmd := exec.Command(image, args...)
	cmd.Env = append(os.Environ(), "RM_DATA_DIR="+data)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill() // An upgrade may already have stopped this child.
		_ = cmd.Wait()
	})
	if err := waitForPreviousRun(cmd.Process.Pid, mutexName, 5*time.Second); err != nil {
		t.Fatal(err)
	}
	return cmd.Process.Pid
}

func checkProcessInstall(t *testing.T, image, previous, state, version string) {
	t.Helper()
	dst := installedPath()
	if !sameHelperBuild(image, dst) || !sameHelperBuild(previous, dst+".previous") {
		t.Fatal("unexpected installed or rollback image")
	}
	// The run marker is published just before version.txt is repaired.
	deadline := time.Now().Add(3 * time.Second)
	for {
		got := installedVersion(Config{DataDir: dataDir()})
		if got == version {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("version.txt: got %q, want %q", got, version)
		}
		time.Sleep(25 * time.Millisecond)
	}
	if installedRunning(dst) != (state == "live") || mutexExists(mutexName) != (state != "stopped") {
		t.Fatalf("helper disagrees with expected state %s", state)
	}
	cmd := exec.Command("python", "-I", "-X", "utf8", "e2e/helper_panel.py")
	out, err := cmd.CombinedOutput()
	if err != nil || strings.TrimSpace(string(out)) != state+" "+version {
		t.Fatalf("panel: %q, %v; want %s %s", out, err, state, version)
	}
}
