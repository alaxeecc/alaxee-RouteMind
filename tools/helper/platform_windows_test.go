//go:build windows

package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sync"
	"syscall"
	"testing"
	"time"
	"unsafe"
)

// Never probe or acquire the user's session mutex in setup tests.
func testSession(t *testing.T) string {
	t.Helper()
	return fmt.Sprintf(`Local\RouteMindTest-%d-%p`, os.Getpid(), t)
}

func holdTestMarker(t *testing.T, key string) func() {
	t.Helper()
	release, err := holdReadyMarker(key)
	if err != nil {
		t.Fatal(err)
	}
	closeOnce := sync.OnceFunc(release)
	t.Cleanup(closeOnce)
	return closeOnce
}

func holdTestRun(t *testing.T, session, dst string) func() {
	t.Helper()
	key, err := helperRunMarker(dst)
	if err != nil {
		t.Fatal(err)
	}
	endSession := holdTestMarker(t, session)
	endRun := holdTestMarker(t, key)
	return func() { endRun(); endSession() }
}

func TestOnlyInstalledBackgroundRunPublishesIdentity(t *testing.T) {
	dir := t.TempDir()
	dst := filepath.Join(dir, exeName)
	version := filepath.Join(dir, "version.txt")
	if _, err := helperRunMarker(dst); !os.IsNotExist(err) {
		t.Fatalf("missing executable: %v", err)
	}
	if err := os.WriteFile(dst, []byte("build"), 0o600); err != nil {
		t.Fatal(err)
	}
	key, err := helperRunMarker(dst)
	if err != nil || !regexp.MustCompile(`^Local\\RouteMindHelperRun-[0-9a-f]{8}-[0-9a-f]{16}-[0-9a-f]{8}-[0-9a-f]{16}$`).MatchString(key) {
		t.Fatalf("invalid run marker: %q, %v", key, err)
	}
	// Same file in another data directory, and a renamed copy in this one.
	other := filepath.Join(t.TempDir(), exeName)
	if err := os.Link(dst, other); err != nil {
		t.Fatal(err)
	}
	standalone := filepath.Join(dir, "standalone.exe")
	if err := os.WriteFile(standalone, []byte("build"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, self := range []string{other, standalone, dst} {
		ownKey, err := helperRunMarker(self)
		if err != nil || (ownKey == key) != (self == dst) {
			t.Fatalf("wrong directory or image identity: %q, %v", ownKey, err)
		}
		release, err := markBackgroundRun(dir, self, self == dst) // --once for the installed image
		if err != nil || markerVisible(t, key) || markerVisible(t, ownKey) {
			t.Errorf("unexpected run marker for %s: %v", self, err)
		}
		release()
		if _, err := os.Stat(version); !os.IsNotExist(err) {
			t.Fatalf("%s wrote the installed version", self)
		}
	}
	release, err := markBackgroundRun(dir, dst, false)
	if err != nil || !markerVisible(t, key) || installedVersion(Config{DataDir: dir}) != Version {
		t.Errorf("installed --run did not publish both markers: %v", err)
	}
	release()
	if markerVisible(t, key) {
		t.Fatal("run marker survived exit")
	}
	if err := os.WriteFile(version, []byte("stale"), 0o600); err != nil {
		t.Fatal(err)
	}
	lockForReading(t, version)
	release, err = markBackgroundRun(dir, dst, false)
	defer release()
	if err == nil || !markerVisible(t, key) {
		t.Fatal("a locked version file must not hide the installed instance")
	}
}

func TestInstalledRunRequiresBothMarkers(t *testing.T) {
	session := testSession(t)
	dst := filepath.Join(t.TempDir(), exeName)
	if err := os.WriteFile(dst, []byte("build"), 0o600); err != nil {
		t.Fatal(err)
	}
	key, err := helperRunMarker(dst)
	if err != nil {
		t.Fatal(err)
	}
	endSession := holdTestMarker(t, session)
	if err := waitForInstalledRun(dst, session, 0); !errors.Is(err, errHelperConflict) {
		t.Fatalf("session alone: %v", err)
	}
	ready := make(chan error, 1)
	go func() { ready <- waitForInstalledRun(dst, session, 2*time.Second) }()
	time.Sleep(20 * time.Millisecond) // The run marker follows acquisition of the lock.
	holdTestMarker(t, key)
	if err := <-ready; err != nil {
		t.Fatal(err)
	}
	endSession()
	if err := waitForInstalledRun(dst, session, 0); !errors.Is(err, errHelperStartTimeout) {
		t.Fatalf("run marker alone: %v", err)
	}
}

func TestPreviousRunRequiresLiveProcessAndSession(t *testing.T) {
	// A test process can stand in for a legacy child without starting any helper.
	session := testSession(t)
	if err := waitForPreviousRun(os.Getpid(), session, 0); err == nil {
		t.Fatal("a live process without the session lock was accepted")
	}
	holdTestMarker(t, session)
	if err := waitForPreviousRun(0, session, 0); err == nil {
		t.Fatal("the session lock was accepted without a valid process")
	}
	if err := waitForPreviousRun(os.Getpid(), session, time.Second); err != nil {
		t.Fatalf("legacy startup with a live process and lock: %v", err)
	}
}

func TestInstalledBuildMatches(t *testing.T) {
	cfg := Config{DataDir: t.TempDir()}
	src := filepath.Join(cfg.DataDir, "bundled.exe")
	dst := filepath.Join(cfg.DataDir, exeName)
	version := filepath.Join(cfg.DataDir, "version.txt")
	write := func(path, contents string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(version, Version)
	write(src, "new")
	if installedBuildMatches(cfg, src) {
		t.Fatal("missing installed file matched")
	}
	write(dst, "old")
	if installedBuildMatches(cfg, src) {
		t.Fatal("same version and size must not reuse a different build")
	}
	write(dst, "new")
	if !installedBuildMatches(cfg, src) {
		t.Fatal("identical build should start without replacing the backup")
	}
	write(dst+".previous", "new")
	if installedBuildMatches(cfg, dst+".previous") {
		t.Fatal("rollback must bypass the shortcut")
	}
	write(version, "old")
	if installedBuildMatches(cfg, src) {
		t.Fatal("wrong version matched")
	}
}

func TestRepeatedInstallPreservesRunningBuildAndRollback(t *testing.T) {
	for _, marker := range []string{Version, "stale"} {
		t.Run(marker, func(t *testing.T) { checkRepeatedInstall(t, marker) })
	}
}

func checkRepeatedInstall(t *testing.T, marker string) {
	t.Helper()
	dir := t.TempDir()
	src, dst := filepath.Join(dir, "bundled.exe"), filepath.Join(dir, exeName)
	version := filepath.Join(dir, "version.txt")
	for path, data := range map[string]string{
		src: "new", dst: "old", dst + ".previous": "older", version: marker,
	} {
		if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if marker != Version {
		lockForReading(t, version) // Startup could not update the version marker.
	}
	session := testSession(t)
	starts, registrations := 0, 0
	start := func(_ string, previous bool) error {
		if previous {
			t.Fatal("new builds must require the installed run marker")
		}
		starts++
		return nil
	}
	register := func(string) error { registrations++; return nil }
	stop := func() error { t.Fatal("unexpected interruption of the running helper"); return nil }
	// Two panels saw the old build. By the time the second gets the setup
	// mutex, the first has already installed and started the new build.
	for i, live := range []bool{false, true, false} {
		endRun := func() {}
		if live {
			endRun = holdTestRun(t, session, dst)
		}
		err := replaceHelper(src, dst, session, start, register, stop)
		endRun()
		if i > 0 && marker != Version {
			// The identical build is already installed, but its marker is still locked.
			if err == nil {
				t.Fatal("reported a successful repair of a locked stale marker")
			}
			if data, readErr := os.ReadFile(version); readErr != nil || string(data) != marker {
				t.Fatalf("damaged locked marker: %q, %v", data, readErr)
			}
		} else if err != nil {
			t.Fatal(err)
		}
		if data, err := os.ReadFile(dst + ".previous"); err != nil || string(data) != "old" {
			t.Fatalf("lost rollback target: %q, %v", data, err)
		}
		if live && starts != 1 {
			t.Fatalf("restarted a matching live build: %d starts", starts)
		}
	}
	if starts != 2 || registrations != 1 {
		t.Fatalf("expected one install and one plain restart; starts=%d registrations=%d", starts, registrations)
	}
	startOld := func(_ string, previous bool) error {
		if !previous {
			t.Fatal("rollback must support helpers without run markers")
		}
		if marker != Version {
			return nil // Still locked; the old helper cannot write either.
		}
		return os.WriteFile(version, []byte("old"), 0o600)
	}
	if err := replaceHelper(dst+".previous", dst, session, startOld, register, stop); err != nil {
		t.Fatal(err)
	}
	if marker == Version {
		marker = "old"
	}
	for path, want := range map[string]string{dst: "old", dst + ".previous": "new", version: marker} {
		if data, err := os.ReadFile(path); err != nil || string(data) != want {
			t.Fatalf("after rollback %s: got %q, %v; want %q", filepath.Base(path), data, err, want)
		}
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 4 {
		t.Fatalf("unexpected installation leftovers: %v, %v", entries, err)
	}
}

func TestMatchingHelperRepairsVersionMarker(t *testing.T) {
	startFailure := errors.New("start failed")
	for _, tc := range []struct {
		name, marker      string
		readOnly, stopped bool
		startErr, wantErr error
		repaired          bool
	}{
		{name: "missing", repaired: true},
		{name: "stale", marker: "old", repaired: true},
		{name: "read-only-stale", marker: "old", readOnly: true, wantErr: syscall.ERROR_ACCESS_DENIED},
		{name: "read-only-current", marker: Version + "\r\n", readOnly: true},
		{name: "restart", marker: "old", stopped: true, repaired: true},
		{name: "failed-start", marker: "old", stopped: true, startErr: startFailure, wantErr: startFailure},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			src, dst := filepath.Join(dir, "bundled.exe"), filepath.Join(dir, exeName)
			version := filepath.Join(dir, "version.txt")
			files := map[string]string{src: "new", dst: "new", dst + ".previous": "old"}
			if tc.marker != "" {
				files[version] = tc.marker
			}
			for path, data := range files {
				if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if tc.readOnly {
				if err := os.Chmod(version, 0o400); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = os.Chmod(version, 0o600) })
			}
			session := testSession(t)
			if !tc.stopped {
				holdTestRun(t, session, dst)
			}
			starts := 0
			start := func(string, bool) error { starts++; return tc.startErr }
			register := func(string) error {
				t.Fatal("matching build must not register")
				return nil
			}
			stop := func() error { t.Fatal("unexpected stop"); return nil }
			err := replaceHelper(src, dst, session, start, register, stop)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("repair error = %v, want %v", err, tc.wantErr)
			}
			if starts != 1 && tc.stopped || starts != 0 && !tc.stopped {
				t.Fatalf("unexpected starts: %d", starts)
			}
			if tc.repaired {
				files[version] = Version
			}
			checkHelperFiles(t, dir, files)
		})
	}
}

func lockForReading(t *testing.T, path string) {
	t.Helper()
	// Allow a backup read but deny replacement even if os.Open changes its share mode.
	name, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		t.Fatal(err)
	}
	h, err := syscall.CreateFile(name, syscall.GENERIC_READ, syscall.FILE_SHARE_READ, nil, syscall.OPEN_EXISTING, syscall.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { syscall.CloseHandle(h) })
}

func TestBusySessionPreservesInstallation(t *testing.T) {
	stopFailure := errors.New("stop failed")
	for _, tc := range []struct {
		name, candidate  string
		stopErr, wantErr error
	}{
		{"matching", "current", nil, errHelperConflict}, // Legacy helper or --once.
		{"foreign", "current", nil, errHelperConflict},  // Same build in another directory.
		{"upgrade", "new", nil, errHelperConflict},
		{"stop-failed", "new", stopFailure, stopFailure},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, session := t.TempDir(), testSession(t)
			src, dst := filepath.Join(dir, "bundled.exe"), filepath.Join(dir, exeName)
			files := map[string]string{
				src: tc.candidate, dst: "current", dst + ".previous": "older", filepath.Join(dir, "version.txt"): "stale",
			}
			for path, data := range files {
				if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			switch tc.name {
			case "matching":
				holdTestMarker(t, session)
			case "foreign", "upgrade":
				other := filepath.Join(t.TempDir(), exeName)
				if err := os.WriteFile(other, []byte("current"), 0o600); err != nil {
					t.Fatal(err)
				}
				holdTestRun(t, session, other)
			default:
				holdTestRun(t, session, dst)
			}
			start := func(string, bool) error { t.Fatal("unexpected start"); return nil }
			register := func(string) error { t.Fatal("unexpected registration"); return nil }
			stops := 0
			stop := func() error { stops++; return tc.stopErr }
			err := replaceHelper(src, dst, session, start, register, stop)
			if !errors.Is(err, tc.wantErr) || !markerVisible(t, session) {
				t.Fatalf("busy session: %v, want %v and the original lock", err, tc.wantErr)
			}
			wantStops := 0
			if tc.candidate != files[dst] {
				wantStops = 1
			}
			if stops != wantStops {
				t.Fatalf("stops = %d, want %d", stops, wantStops)
			}
			checkHelperFiles(t, dir, files)
		})
	}
}

func checkHelperFiles(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for path, want := range files {
		if data, err := os.ReadFile(path); err != nil || string(data) != want {
			t.Errorf("%s: got %q, %v; want %q", filepath.Base(path), data, err, want)
		}
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != len(files) {
		t.Fatalf("unexpected installation leftovers: %v, %v", entries, err)
	}
}

func TestLiveUpgradeChecksRollbackBeforeStop(t *testing.T) {
	dir := t.TempDir()
	src, dst := filepath.Join(dir, "bundled.exe"), filepath.Join(dir, exeName)
	previous := dst + ".previous"
	if err := checkRollbackTarget(previous); err != nil {
		t.Fatalf("first upgrade blocked: %v", err)
	}
	files := map[string]string{src: "new", dst: "old", previous: "older", filepath.Join(dir, "version.txt"): Version}
	for path, data := range files {
		if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := checkRollbackTarget(previous); err != nil {
		t.Fatalf("available rollback target blocked: %v", err)
	}
	lockForReading(t, previous)
	session := testSession(t)
	holdTestRun(t, session, dst)
	start := func(string, bool) error { t.Fatal("unexpected start"); return nil }
	register := func(string) error { t.Fatal("unexpected registration"); return nil }
	stop := func() error {
		t.Fatal("stopped the running helper despite a locked rollback target")
		return nil
	}
	for _, candidate := range []string{src, previous} {
		err := replaceHelper(candidate, dst, session, start, register, stop)
		if !errors.Is(err, syscall.Errno(32)) { // ERROR_SHARING_VIOLATION
			t.Fatalf("expected a sharing violation, got %v", err)
		}
	}
	checkHelperFiles(t, dir, files)
}

func TestFailedReinstallPreservesRollback(t *testing.T) {
	for _, mode := range []string{"locked", "start", "rollback", "register", "backup"} {
		t.Run(mode, func(t *testing.T) {
			dir := t.TempDir()
			src := filepath.Join(dir, "bundled.exe")
			dst := filepath.Join(dir, exeName)
			version := filepath.Join(dir, "version.txt")
			files := map[string]string{src: "new", dst: "old", dst + ".previous": "older", version: Version}
			for path, data := range files {
				if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if mode == "rollback" {
				src = dst + ".previous"
			}
			if mode == "locked" {
				lockForReading(t, dst)
			}
			failure := errors.New("simulated failure")
			start := func(path string, previous bool) error {
				if previous != (mode == "rollback") {
					t.Fatalf("unexpected previous flag: %v", previous)
				}
				if mode == "locked" {
					t.Fatal("locked destination was replaced")
				}
				if data, err := os.ReadFile(path); err != nil || string(data) != files[src] {
					t.Fatalf("staged contents: %q, %v", data, err)
				}
				if err := os.WriteFile(version, []byte("changed"), 0o600); err != nil {
					t.Fatal(err)
				}
				if mode == "start" || mode == "rollback" {
					return failure
				}
				if mode == "backup" {
					lockForReading(t, dst+".previous")
				}
				return nil
			}
			register := func(string) error {
				if mode != "register" {
					t.Fatal("unexpected registration")
				}
				if data, err := os.ReadFile(dst + ".previous"); err != nil || string(data) != files[dst] {
					t.Fatalf("rollback target not ready before registration: %q, %v", data, err)
				}
				return failure
			}
			stops := 0
			stop := func() error { stops++; return nil }
			err := replaceHelper(src, dst, testSession(t), start, register, stop)
			if mode == "locked" || mode == "backup" {
				want := dst
				if mode == "backup" {
					want += ".previous"
				}
				var renameErr *os.LinkError
				if !errors.As(err, &renameErr) || renameErr.New != want {
					t.Fatalf("expected rename to %s to fail, got %v", want, err)
				}
			} else if !errors.Is(err, failure) {
				t.Fatalf("expected simulated failure, got %v", err)
			}
			if stops != 0 && stops != 1 || (stops == 1) != (mode == "register" || mode == "backup") {
				t.Fatalf("unexpected stops: %d", stops)
			}
			checkHelperFiles(t, dir, files)
		})
	}
}

func markerVisible(t *testing.T, key string) bool {
	t.Helper()
	name, err := syscall.UTF16PtrFromString(key)
	if err != nil {
		t.Fatal(err)
	}
	h, _, _ := procOpenMutexW.Call(0x00100000, 0, uintptr(unsafe.Pointer(name)))
	if h == 0 {
		return false
	}
	syscall.CloseHandle(syscall.Handle(h))
	return true
}

func TestOverrideReadyMarkerKeepsItsOwnHandle(t *testing.T) {
	// Only use this test process's PID, never the single-instance mutex.
	key := fmt.Sprintf(`Local\RouteMindHelperOverride47891-%d`, os.Getpid())
	if markerVisible(t, key) {
		t.Fatal("unexpected marker before startup")
	}
	observer, err := holdReadyMarker(key)
	if err != nil {
		t.Fatal(err)
	}
	if !markerVisible(t, key) {
		t.Error("new marker is not visible")
	}
	release, err := signalOverrideReady() // ERROR_ALREADY_EXISTS is still a valid handle.
	observer()
	if err != nil {
		t.Fatal(err)
	}
	if !markerVisible(t, key) {
		t.Error("observer closing its handle revoked listener readiness")
	}
	release()
	if markerVisible(t, key) {
		t.Error("marker outlived the last handle")
	}
}

func TestReadyMarkerFailureReturnsSafeRelease(t *testing.T) {
	release, err := holdReadyMarker("bad\x00key")
	if err == nil || release == nil {
		t.Fatal("invalid marker must report failure and allow cleanup")
	}
	release()
}
