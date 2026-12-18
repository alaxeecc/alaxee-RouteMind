package main

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestFailedLiveUpgradeRestartsPreviousBuild(t *testing.T) {
	for _, stage := range []string{"replace", "start", "register"} {
		t.Run(stage, func(t *testing.T) {
			dir, session := t.TempDir(), testSession(t)
			src, dst := filepath.Join(dir, "bundled.exe"), filepath.Join(dir, exeName)
			version := filepath.Join(dir, "version.txt")
			files := map[string]string{src: "new", dst: "old", dst + ".previous": "older", version: "old"}
			for path, data := range files {
				if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if stage == "replace" {
				lockForReading(t, dst)
			}
			// The old build holds only the session lock. The new build must
			// publish its own identity and be stopped before restoring the old one.
			endRun := holdTestMarker(t, session)
			stop := func() error { endRun(); return nil }
			failure := errors.New("simulated failure")
			starts, restored := 0, 0
			start := func(path string, previous bool) error {
				if path != dst || markerVisible(t, session) {
					t.Fatalf("unexpected start path or busy session: %s", path)
				}
				if previous {
					restored++
					if data, err := os.ReadFile(path); err != nil || string(data) != "old" {
						t.Fatalf("restarted wrong image: %q, %v", data, err)
					}
					return nil
				}
				starts++
				if err := os.WriteFile(version, []byte("new"), 0o600); err != nil {
					t.Fatal(err)
				}
				if stage == "start" {
					return failure
				}
				endRun = holdTestRun(t, session, dst)
				return nil
			}
			register := func(string) error { return failure }
			err := replaceHelper(src, dst, session, start, register, stop)
			if stage == "replace" {
				var renameErr *os.LinkError
				if !errors.As(err, &renameErr) || renameErr.New != dst || starts != 0 {
					t.Fatalf("expected blocked replacement, got %v, starts=%d", err, starts)
				}
			} else if !errors.Is(err, failure) || starts != 1 {
				t.Fatalf("expected failed upgrade, got %v, starts=%d", err, starts)
			}
			if restored != 1 {
				t.Fatalf("restarted previous build %d times", restored)
			}
			checkHelperFiles(t, dir, files)
		})
	}
}

func TestFailedRegistrationCannotRelabelRunningCandidate(t *testing.T) {
	dir, session := t.TempDir(), testSession(t)
	src, dst := filepath.Join(dir, "bundled.exe"), filepath.Join(dir, exeName)
	version := filepath.Join(dir, "version.txt")
	for path, data := range map[string]string{src: "new", dst: "old", version: "old"} {
		if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	start := func(path string, previous bool) error {
		if previous || path != dst {
			t.Fatal("must not restart while the candidate is still running")
		}
		holdTestRun(t, session, dst)
		return os.WriteFile(version, []byte("new"), 0o600)
	}
	registerErr, stopErr := errors.New("registration failed"), errors.New("stop failed")
	register := func(string) error { return registerErr }
	stop := func() error { return stopErr }
	err := replaceHelper(src, dst, session, start, register, stop)
	if !errors.Is(err, registerErr) || !errors.Is(err, stopErr) {
		t.Fatalf("expected both registration and stop errors, got %v", err)
	}
	checkHelperFiles(t, dir, map[string]string{src: "new", dst: "new", dst + ".previous": "old", version: "new"})
}

func TestUpgradeAndRollback(t *testing.T) {
	dir := t.TempDir()
	old, next := filepath.Join(dir, "helper.exe"), filepath.Join(dir, "new.exe")
	if err := os.WriteFile(old, []byte("old"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(next, []byte("new"), 0644); err != nil {
		t.Fatal(err)
	}
	check := func(want string) {
		t.Helper()
		data, err := os.ReadFile(old)
		if err != nil || string(data) != want {
			t.Fatalf("expected %s, got %q: %v", want, data, err)
		}
	}
	session := testSession(t)
	register := func(string) error { return nil }
	start := func(path string, previous bool) error {
		if path != old || previous {
			t.Fatalf("expected the new installed build, got %s, previous=%v", path, previous)
		}
		return nil
	}
	failed := func(string, bool) error { return errors.New("could not start") }
	stop := func() error { t.Fatal("unexpected stop"); return nil }
	if err := replaceHelper(next, old, session, failed, register, stop); err == nil {
		t.Fatal("missing start error")
	}
	check("old")
	if _, err := os.Stat(old + ".previous"); !os.IsNotExist(err) {
		t.Fatal("failed start must not create a rollback target")
	}
	registerErr := errors.New("could not register")
	failRegister := func(string) error { return registerErr }
	stops := 0
	stopCandidate := func() error { stops++; return nil }
	if err := replaceHelper(next, old, session, start, failRegister, stopCandidate); !errors.Is(err, registerErr) || stops != 1 {
		t.Fatalf("expected failed registration and one stop, got %v and %d stops", err, stops)
	}
	check("old")
	if _, err := os.Stat(old + ".previous"); !os.IsNotExist(err) {
		t.Fatal("failed registration must not leave a new rollback target")
	}
	if err := replaceHelper(next, old, session, start, register, stop); err != nil {
		t.Fatal(err)
	}
	check("new")
	rollback := func(path string, previous bool) error {
		if path != old || !previous {
			t.Fatalf("expected the previous build at %s, got %s, previous=%v", old, path, previous)
		}
		return nil
	}
	if err := replaceHelper(old+".previous", old, session, rollback, register, stop); err != nil {
		t.Fatal(err)
	}
	check("old")
	if data, err := os.ReadFile(old + ".previous"); err != nil || string(data) != "new" {
		t.Fatalf("rollback must preserve the replaced build, got %q: %v", data, err)
	}
}
