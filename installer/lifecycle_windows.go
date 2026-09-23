//go:build windows

package main

import (
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unsafe"
)

const processQueryLimitedInformation = 0x1000

func samePath(a, b string) bool {
	a, aErr := filepath.Abs(a)
	b, bErr := filepath.Abs(b)
	return aErr == nil && bErr == nil && strings.EqualFold(filepath.Clean(a), filepath.Clean(b))
}

func installedProcessPath(path, launcher string) bool {
	if samePath(path, launcher) {
		return true
	}
	return samePath(filepath.Dir(path), filepath.Join(filepath.Dir(launcher), "core")) &&
		strings.HasPrefix(strings.ToLower(filepath.Base(path)), "jtsn_core_v") &&
		strings.EqualFold(filepath.Ext(path), ".exe")
}

func processImagePath(pid uint32) (string, error) {
	handle, err := syscall.OpenProcess(processQueryLimitedInformation, false, pid)
	if err != nil {
		return "", err
	}
	defer syscall.CloseHandle(handle)
	buffer := make([]uint16, 32768)
	size := uint32(len(buffer))
	result, _, callErr := syscall.NewLazyDLL("kernel32.dll").NewProc("QueryFullProcessImageNameW").Call(
		uintptr(handle), 0, uintptr(unsafe.Pointer(&buffer[0])), uintptr(unsafe.Pointer(&size)))
	if result == 0 {
		return "", callErr
	}
	return syscall.UTF16ToString(buffer[:size]), nil
}

func installedProcessIDs(launcher string) ([]uint32, error) {
	snapshot, err := syscall.CreateToolhelp32Snapshot(0x00000002, 0)
	if err != nil {
		return nil, err
	}
	defer syscall.CloseHandle(snapshot)
	entry := syscall.ProcessEntry32{Size: uint32(unsafe.Sizeof(syscall.ProcessEntry32{}))}
	var ids []uint32
	for err = syscall.Process32First(snapshot, &entry); err == nil; err = syscall.Process32Next(snapshot, &entry) {
		if entry.ProcessID == uint32(os.Getpid()) {
			continue
		}
		name := strings.ToLower(syscall.UTF16ToString(entry.ExeFile[:]))
		if name != strings.ToLower(filepath.Base(launcher)) && !strings.HasPrefix(name, "jtsn_core_v") {
			continue
		}
		path, pathErr := processImagePath(entry.ProcessID)
		if pathErr == nil && installedProcessPath(path, launcher) {
			ids = append(ids, entry.ProcessID)
		}
	}
	if err != syscall.ERROR_NO_MORE_FILES {
		return nil, err
	}
	return ids, nil
}

type ownedWindow struct {
	handle       uintptr
	pid          uint32
	class, title string
}

func processWindows(pid uint32) ([]ownedWindow, error) {
	user := syscall.NewLazyDLL("user32.dll")
	var windows []ownedWindow
	callback := syscall.NewCallback(func(hwnd, _ uintptr) uintptr {
		var owner uint32
		user.NewProc("GetWindowThreadProcessId").Call(hwnd, uintptr(unsafe.Pointer(&owner)))
		if owner != pid {
			return 1
		}
		class, title := make([]uint16, 256), make([]uint16, 512)
		user.NewProc("GetClassNameW").Call(hwnd, uintptr(unsafe.Pointer(&class[0])), uintptr(len(class)))
		user.NewProc("GetWindowTextW").Call(hwnd, uintptr(unsafe.Pointer(&title[0])), uintptr(len(title)))
		windows = append(windows, ownedWindow{hwnd, owner, syscall.UTF16ToString(class), syscall.UTF16ToString(title)})
		return 1
	})
	result, _, err := user.NewProc("EnumWindows").Call(callback, 0)
	if result == 0 {
		return nil, err
	}
	return windows, nil
}

func isMainLauncherWindow(window ownedWindow, pid uint32) bool {
	return window.pid == pid && window.class == "JTSNUtilityWindow" && window.title == "JTSN · 잡툴사니"
}

func requestProcessClose(pid uint32, launcherOnly bool) error {
	windows, err := processWindows(pid)
	if err != nil {
		return err
	}
	posted := false
	post := syscall.NewLazyDLL("user32.dll").NewProc("PostMessageW")
	for _, window := range windows {
		main := isMainLauncherWindow(window, pid)
		if launcherOnly && !main {
			continue
		}
		if !main && window.class != "JTSNUtilityWindow" {
			continue
		}
		messageID := uintptr(wmClose)
		if main {
			messageID = wmAppUpdateExit
		}
		var currentOwner uint32
		syscall.NewLazyDLL("user32.dll").NewProc("GetWindowThreadProcessId").Call(window.handle, uintptr(unsafe.Pointer(&currentOwner)))
		if currentOwner != pid {
			continue
		}
		ok, _, postErr := post.Call(window.handle, messageID, 0, 0)
		if ok == 0 {
			return postErr
		}
		posted = true
	}
	if !posted {
		// It may have exited between the process snapshot and window enumeration.
		if err := waitProcess(pid, 0); err == nil {
			return nil
		}
		return fmt.Errorf("JTSN 프로세스(%d)를 안전하게 종료할 수 없습니다. 열려 있는 JTSN 창과 업데이트 창을 닫고 다시 시도해 주세요", pid)
	}
	return nil
}

func closeCoreForUpdate(pid uint32) error {
	path, err := processImagePath(pid)
	if err != nil {
		if waitProcess(pid, 0) == nil {
			return nil
		}
		return fmt.Errorf("업데이트할 JTSN 프로세스를 확인하지 못했습니다: %w", err)
	}
	if !installedProcessPath(path, installedPath()) || samePath(path, installedPath()) {
		return fmt.Errorf("업데이트 종료 대상이 설치된 JTSN 본체가 아닙니다")
	}
	if err := requestProcessClose(pid, true); err != nil {
		return err
	}
	return waitProcess(pid, 15*time.Second)
}

func closeInstalledLaunchers(launcher string) error {
	ids, err := installedProcessIDs(launcher)
	if err != nil {
		return err
	}
	for _, pid := range ids {
		windows, err := processWindows(pid)
		if err != nil {
			return err
		}
		for _, window := range windows {
			if !isMainLauncherWindow(window, pid) {
				continue
			}
			if err := requestProcessClose(pid, true); err != nil {
				return err
			}
			if err := waitProcess(pid, 15*time.Second); err != nil {
				return err
			}
			break
		}
	}
	return nil
}
func stopRunningJTSN(launcher string) error {
	ids, err := installedProcessIDs(launcher)
	if err != nil {
		return fmt.Errorf("실행 중인 JTSN을 확인하지 못했습니다: %w", err)
	}
	for _, pid := range ids {
		// Tool windows receive their normal close event, preserving the existing
		// confirmation for active work. Never terminate a process by force.
		if err := requestProcessClose(pid, false); err != nil {
			return err
		}
	}
	deadline := time.Now().Add(20 * time.Second)
	for _, pid := range ids {
		remaining := time.Until(deadline)
		if remaining < 0 {
			remaining = 0
		}
		if err := waitProcess(pid, remaining); err != nil {
			return err
		}
	}
	remaining, err := installedProcessIDs(launcher)
	if err != nil {
		return err
	}
	if len(remaining) != 0 {
		return fmt.Errorf("JTSN이 아직 실행 중입니다. 작업을 마치고 모든 JTSN 창을 닫은 뒤 다시 시도해 주세요")
	}
	return nil
}

func waitProcess(pid uint32, timeout time.Duration) error {
	if pid == 0 {
		return fmt.Errorf("잘못된 프로세스 ID입니다")
	}
	handle, err := syscall.OpenProcess(0x00100000, false, pid)
	if err != nil {
		if err == syscall.Errno(87) {
			return nil
		} // The process no longer exists.
		return fmt.Errorf("JTSN 종료 상태를 확인하지 못했습니다: %w", err)
	}
	defer syscall.CloseHandle(handle)
	result, _, waitErr := syscall.NewLazyDLL("kernel32.dll").NewProc("WaitForSingleObject").Call(uintptr(handle), uintptr(timeout/time.Millisecond))
	switch result {
	case 0:
		return nil
	case 258:
		return fmt.Errorf("JTSN이 아직 실행 중입니다. 작업을 마치고 창을 닫은 뒤 다시 시도해 주세요")
	default:
		return fmt.Errorf("JTSN 종료 대기에 실패했습니다: %v", waitErr)
	}
}

func finishUninstall(dir, pidText string) {
	pid, err := strconvPID(pidText)
	if err == nil && !samePath(dir, installDir()) {
		err = fmt.Errorf("제거 경로가 설치 경로와 다릅니다")
	}
	if err == nil {
		err = waitProcess(pid, 20*time.Second)
	}
	if err == nil {
		err = stopRunningJTSN(filepath.Join(dir, installedName))
	}
	if err == nil {
		err = os.RemoveAll(dir)
	}
	if err != nil {
		message("JTSN을 완전히 제거하지 못했습니다. 실행 중인 작업을 마치고 다시 시도해 주세요.\n\n"+err.Error(), 0x10)
		return
	}
	for _, key := range []string{`HKCU\Software\Classes\*\shell\JTSNBundle`, `HKCU\Software\Classes\Directory\shell\JTSNBundle`} {
		if queryErr := runHidden("reg.exe", "query", key); queryErr == nil {
			if err = runHidden("reg.exe", "delete", key, "/f"); err != nil {
				message("프로그램 파일은 제거했지만 탐색기 메뉴를 정리하지 못했습니다.\n\n"+err.Error(), 0x10)
				return
			}
		}
	}
	if err := removeDesktopShortcut(); err != nil {
		message("바로가기를 정리하지 못했습니다.\n\n"+err.Error(), 0x10)
		return
	}
	if err := runHidden("reg.exe", "delete", `HKCU\Software\Microsoft\Windows\CurrentVersion\Uninstall\JTSN`, "/f"); err != nil {
		message("프로그램 파일은 제거했지만 앱 목록을 정리하지 못했습니다.\n\n"+err.Error(), 0x10)
		return
	}
	message("잡툴사니가 제거되었습니다.", 0x40)
}

func strconvPID(text string) (uint32, error) {
	pid, err := strconv.ParseUint(text, 10, 32)
	if err != nil || pid == 0 {
		return 0, fmt.Errorf("잘못된 프로세스 ID입니다")
	}
	return uint32(pid), nil
}

func withUpdateCheckLock(check func()) {
	kernel := syscall.NewLazyDLL("kernel32.dll")
	handle, _, err := kernel.NewProc("CreateMutexW").Call(0, 0, uintptr(unsafe.Pointer(p16("Local\\JTSN_Update_Check_v1"))))
	if handle == 0 {
		message("업데이트 확인을 시작하지 못했습니다.\n\n"+err.Error(), 0x10)
		return
	}
	defer kernel.NewProc("CloseHandle").Call(handle)
	if err == syscall.Errno(183) {
		return
	}
	check()
}
func applyUpdate(target, pidText string) {
	pid, err := strconvPID(pidText)
	if err == nil && !samePath(target, installedPath()) {
		err = fmt.Errorf("업데이트 대상이 설치된 JTSN 경로와 다릅니다")
	}
	if err == nil {
		err = waitProcess(pid, 25*time.Second)
	}
	if err == nil {
		// Older updaters could leave the main launcher running. Close only the
		// installed main launcher; versioned tool processes may finish their work.
		err = closeInstalledLaunchers(target)
	}
	self, selfErr := os.Executable()
	if err == nil {
		err = selfErr
	}
	backup := target + ".bak"
	if err == nil {
		err = replaceWithBackup(self, target, backup)
	}
	if err != nil {
		message("업데이트를 적용하지 못했습니다. 아래 오류를 확인해 주세요.\n\n"+err.Error(), 0x10)
		if samePath(target, installedPath()) {
			_ = exec.Command(target).Start()
		}
		return
	}
	command := exec.Command(target, "--post-update", backup)
	command.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	if err = command.Start(); err != nil {
		restoreErr := restoreBackup(backup, target)
		if restoreErr == nil {
			_ = exec.Command(target).Start()
		}
		message(fmt.Sprintf("새 버전을 시작하지 못했습니다: %v\n복구 결과: %v", err, restoreErr), 0x10)
	}
}

func stagedCopy(src, dir string) (string, error) {
	in, err := os.Open(src)
	if err != nil {
		return "", err
	}
	defer in.Close()
	out, err := os.CreateTemp(dir, ".jtsn-install-*.exe")
	if err != nil {
		return "", err
	}
	path := out.Name()
	_, copyErr := io.Copy(out, in)
	if copyErr == nil {
		copyErr = out.Sync()
	}
	closeErr := out.Close()
	if copyErr == nil {
		copyErr = closeErr
	}
	if copyErr != nil {
		_ = os.Remove(path)
		return "", copyErr
	}
	return path, nil
}

func replaceWithBackup(src, target, backup string) error {
	staged, err := stagedCopy(src, filepath.Dir(target))
	if err != nil {
		return err
	}
	defer os.Remove(staged)
	if err := os.Remove(backup); err != nil && !os.IsNotExist(err) {
		return err
	}
	if err := renameWithRetry(target, backup); err != nil {
		return err
	}
	if err := renameWithRetry(staged, target); err != nil {
		if restoreErr := restoreBackup(backup, target); restoreErr != nil {
			return fmt.Errorf("새 파일 교체 실패: %v; 기존 파일 복구 실패: %v (백업: %s)", err, restoreErr, backup)
		}
		return err
	}
	return nil
}

func restoreBackup(backup, target string) error {
	return renameWithRetry(backup, target)
}

func ensureCoreFile(path string, data []byte) error {
	if cached, err := os.ReadFile(path); err == nil && sha256.Sum256(cached) == sha256.Sum256(data) {
		return nil
	}
	file, err := os.CreateTemp(filepath.Dir(path), ".jtsn-core-*.exe")
	if err != nil {
		return err
	}
	staged := file.Name()
	defer os.Remove(staged)
	_, writeErr := file.Write(data)
	if writeErr == nil {
		writeErr = file.Sync()
	}
	closeErr := file.Close()
	if writeErr == nil {
		writeErr = closeErr
	}
	if writeErr != nil {
		return writeErr
	}
	return os.Rename(staged, path)
}
