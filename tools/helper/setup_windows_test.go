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
	if err := replaceHelper(next, old, false, failed, ok); err == nil {
		t.Fatal("missing start error")
	}
	check("old")
	if err := replaceHelper(next, old, false, ok, ok); err != nil {
		t.Fatal(err)
	}
	check("new")
	if err := replaceHelper(old+".previous", old, false, ok, ok); err != nil {
		t.Fatal(err)
	}
	check("old")
}
