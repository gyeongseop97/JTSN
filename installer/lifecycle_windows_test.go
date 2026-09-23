//go:build windows

package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestUpdateTargetsOnlyRequestedLauncher(t *testing.T) {
	cases := []struct {
		name   string
		window ownedWindow
		want   bool
	}{
		{"requested launcher", ownedWindow{pid: 10, class: "JTSNUtilityWindow", title: "JTSN · 잡툴사니"}, true},
		{"unrelated launcher PID", ownedWindow{pid: 11, class: "JTSNUtilityWindow", title: "JTSN · 잡툴사니"}, false},
		{"working tool", ownedWindow{pid: 10, class: "JTSNUtilityWindow", title: "JTSN · 파일 묶기"}, false},
		{"other class", ownedWindow{pid: 10, class: "Other", title: "JTSN · 잡툴사니"}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := isMainLauncherWindow(tc.window, 10); got != tc.want {
				t.Fatalf("target=%v, want %v", got, tc.want)
			}
		})
	}
}

func TestInstalledProcessPathRejectsSiblingAndOtherExecutables(t *testing.T) {
	launcher := `C:\Users\test\Programs\JTSN\JTSN.exe`
	for _, path := range []string{launcher, `c:\users\test\programs\jtsn\core\JTSN_core_v5.80.exe`} {
		if !installedProcessPath(path, launcher) {
			t.Fatalf("owned path rejected: %s", path)
		}
	}
	for _, path := range []string{`C:\Users\test\Programs\JTSN-other\JTSN.exe`, `C:\Users\test\Programs\JTSN\core\unrelated.exe`, `C:\Elsewhere\JTSN_core_v5.80.exe`} {
		if installedProcessPath(path, launcher) {
			t.Fatalf("unrelated path accepted: %s", path)
		}
	}
}

func TestEnsureCoreRepairsSameSizeCorruption(t *testing.T) {
	path := filepath.Join(t.TempDir(), "core.exe")
	if err := os.WriteFile(path, []byte("wrong"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := ensureCoreFile(path, []byte("valid")); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "valid" {
		t.Fatalf("corrupt cached core retained: %q", data)
	}
	if err := ensureCoreFile(path, []byte("valid")); err != nil {
		t.Fatal(err)
	}
}

func TestReplacementStagesBeforeChangingInstalledFile(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "installed.exe")
	backup := target + ".bak"
	if err := os.WriteFile(target, []byte("old-valid"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := replaceWithBackup(filepath.Join(dir, "missing-download.exe"), target, backup); err == nil {
		t.Fatal("missing source accepted")
	}
	data, err := os.ReadFile(target)
	if err != nil || string(data) != "old-valid" {
		t.Fatalf("failed stage damaged installation: %q, %v", data, err)
	}
	source := filepath.Join(dir, "download.exe")
	if err := os.WriteFile(source, []byte("new-valid"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := replaceWithBackup(source, target, backup); err != nil {
		t.Fatal(err)
	}
	data, err = os.ReadFile(target)
	if err != nil || string(data) != "new-valid" {
		t.Fatalf("replacement failed: %q, %v", data, err)
	}
	if err := restoreBackup(backup, target); err != nil {
		t.Fatal(err)
	}
	data, err = os.ReadFile(target)
	if err != nil || string(data) != "old-valid" {
		t.Fatalf("rollback failed: %q, %v", data, err)
	}
}

func TestRejectMalformedParentPID(t *testing.T) {
	for _, value := range []string{"", "0", "-1", "42junk", "4294967296"} {
		if _, err := strconvPID(value); err == nil {
			t.Fatalf("accepted PID %q", value)
		}
	}
	if pid, err := strconvPID("42"); err != nil || pid != 42 {
		t.Fatalf("valid PID rejected: %d %v", pid, err)
	}
}
