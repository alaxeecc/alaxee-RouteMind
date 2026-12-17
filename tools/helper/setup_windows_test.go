package main

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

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
	ok := func(string) error { return nil }
	failed := func(string) error { return errors.New("could not start") }
	stop := func() { t.Fatal("unexpected stop") }
	if err := replaceHelper(next, old, false, failed, ok, stop); err == nil {
		t.Fatal("missing start error")
	}
	check("old")
	if _, err := os.Stat(old + ".previous"); !os.IsNotExist(err) {
		t.Fatal("failed start must not create a rollback target")
	}
	registerErr := errors.New("could not register")
	failRegister := func(string) error { return registerErr }
	stops := 0
	if err := replaceHelper(next, old, false, ok, failRegister, func() { stops++ }); !errors.Is(err, registerErr) || stops != 1 {
		t.Fatalf("expected failed registration and one stop, got %v and %d stops", err, stops)
	}
	check("old")
	if _, err := os.Stat(old + ".previous"); !os.IsNotExist(err) {
		t.Fatal("failed registration must not leave a new rollback target")
	}
	if err := replaceHelper(next, old, false, ok, ok, stop); err != nil {
		t.Fatal(err)
	}
	check("new")
	if err := replaceHelper(old+".previous", old, false, ok, ok, stop); err != nil {
		t.Fatal(err)
	}
	check("old")
	if data, err := os.ReadFile(old + ".previous"); err != nil || string(data) != "new" {
		t.Fatalf("rollback must preserve the replaced build, got %q: %v", data, err)
	}
}
