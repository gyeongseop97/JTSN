//go:build windows

package main

import (
	"bytes"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"
)

const (
	launcherVersion = "5.64"
	releaseAPI      = "https://api.github.com/repos/gyeongseop97/JTSN/releases/latest"
	appFolderName   = "JTSN"
	installedName   = "JTSN.exe"
	expectedCoreSHA = "7f59ff58369d5327da70e9ecc7d5b1e17a68edddd7f45b831220f4cacd874a5f"
	wmAppUpdateExit = 0x8000 + 60
)

//go:embed core/*.exe
var embeddedCore embed.FS

//go:embed assets/JTSN.ico
var appIcon []byte

type asset struct {
	Name   string `json:"name"`
	URL    string `json:"browser_download_url"`
	Digest string `json:"digest"`
}

type release struct {
	Tag    string  `json:"tag_name"`
	Body   string  `json:"body"`
	Assets []asset `json:"assets"`
	EXE    string  `json:"-"`
	SUM    string  `json:"-"`
	HASH   string  `json:"-"`
}

var client = &http.Client{Timeout: 5 * time.Minute}

const (
	wmDestroy        = 0x0002
	wmCommand        = 0x0111
	wmClose          = 0x0010
	wmSetFont        = 0x0030
	wmCtlColorEdit   = 0x0133
	wmCtlColorStatic = 0x0138
	wmDrawItem       = 0x002B
	wmAppProgress    = 0x8001
	wmAppDone        = 0x8002
	wmUpdateStep     = 0x8003
	wmUpdateDone     = 0x8004
	pbmSetRange32    = 0x0406
	pbmSetPos        = 0x0402
	pbmSetBarColor   = 0x0409
	pbmSetBkColor    = 0x2001
	idInstall        = 1001
	idCancel         = 1002
	bsOwnerDraw      = 0x0000000B
	odsSelected      = 0x0001
	dtCenter         = 0x0001
	dtVCenter        = 0x0004
	dtSingleLine     = 0x0020
)

var (
	installing     bool
	installOK      bool
	installDone    bool
	installerHWND  uintptr
	progressHWND   uintptr
	statusHWND     uintptr
	installBtnHWND uintptr
	cancelBtnHWND  uintptr
	installerSelf  string
	installerWant  string
	updateHWND     uintptr
	updateBarHWND  uintptr
	updateTextHWND uintptr
	updatePctHWND  uintptr
	updateMu       sync.Mutex
	updateStatus   string
	updateErr      error
	updateCorePID  int
	installErrMu   sync.Mutex
	installErr     error
)

func p16(s string) *uint16 { p, _ := syscall.UTF16PtrFromString(s); return p }

func loadInstallerBrandIcon(size int) uintptr {
	if len(appIcon) == 0 {
		return 0
	}
	dir := filepath.Join(os.TempDir(), "JTSN")
	if err := os.MkdirAll(dir, 0755); err != nil {
		return 0
	}
	iconPath := filepath.Join(dir, "installer_brand.ico")
	if err := os.WriteFile(iconPath, appIcon, 0644); err != nil {
		return 0
	}
	u := syscall.NewLazyDLL("user32.dll")
	h, _, _ := u.NewProc("LoadImageW").Call(0, uintptr(unsafe.Pointer(p16(iconPath))), 1, uintptr(size), uintptr(size), 0x0010)
	return h
}

func message(text string, flags uintptr) uintptr {
	return showInstallerDialog("JTSN · 잡툴사니", text, flags)
}

func askUpdate(title, content string) bool {
	return showInstallerDialog(title, content, 0x00000004|0x00000020) == 6
}

func main() {
	runtime.LockOSThread()
	configureInstallerDPI()
	defer closeInstallerUIResources()
	if len(os.Args) >= 3 && os.Args[1] == "--background-update-check" {
		pid, _ := strconv.Atoi(os.Args[2])
		withUpdateCheckLock(func() { backgroundUpdateCheck(pid) })
		return
	}
	if len(os.Args) >= 3 && os.Args[1] == "--manual-update-check" {
		pid, _ := strconv.Atoi(os.Args[2])
		withUpdateCheckLock(func() { manualUpdateCheck(pid) })
		return
	}
	if len(os.Args) >= 4 && os.Args[1] == "--apply-update" {
		applyUpdate(os.Args[2], os.Args[3])
		return
	}
	if len(os.Args) >= 4 && os.Args[1] == "--cleanup-source" {
		cleanupSource(os.Args[2], os.Args[3])
		return
	}
	if len(os.Args) >= 2 && os.Args[1] == "--uninstall" {
		startUninstall()
		return
	}
	if len(os.Args) >= 4 && os.Args[1] == "--finish-uninstall" {
		finishUninstall(os.Args[2], os.Args[3])
		return
	}
	if len(os.Args) >= 3 && os.Args[1] == "--post-update" {
		cleanupUpdateBackup(os.Args[2])
		refreshBranding()
		os.Args = os.Args[:1]
	}
	if !ensureInstalled() {
		return
	}
	// Launch-first policy: JTSN must open even when GitHub/update checks fail.
	// The running core performs the update check shortly after startup.
	launchCore()
}

func updateSnoozePath() string {
	base, err := os.UserCacheDir()
	if err != nil {
		base = os.TempDir()
	}
	return filepath.Join(base, "JTSN", "update_snooze.txt")
}

func updateSnoozed(tag string) bool {
	b, err := os.ReadFile(updateSnoozePath())
	if err != nil {
		return false
	}
	parts := strings.SplitN(strings.TrimSpace(string(b)), "|", 2)
	if len(parts) != 2 || parts[0] != tag {
		return false
	}
	until, err := strconv.ParseInt(parts[1], 10, 64)
	return err == nil && time.Now().Unix() < until
}

func snoozeUpdate(tag string) {
	p := updateSnoozePath()
	_ = os.MkdirAll(filepath.Dir(p), 0755)
	_ = os.WriteFile(p, []byte(tag+"|"+strconv.FormatInt(time.Now().Add(6*time.Hour).Unix(), 10)), 0644)
}

func updateCheckFailurePath() string {
	base, err := os.UserCacheDir()
	if err != nil {
		base = os.TempDir()
	}
	return filepath.Join(base, "JTSN", "update_check_failure.txt")
}

func reportBackgroundUpdateError(err error) {
	if err == nil {
		return
	}
	p := updateCheckFailurePath()
	if b, readErr := os.ReadFile(p); readErr == nil {
		parts := strings.SplitN(strings.TrimSpace(string(b)), "|", 2)
		if len(parts) > 0 {
			if last, parseErr := strconv.ParseInt(parts[0], 10, 64); parseErr == nil && time.Now().Unix()-last < 24*60*60 {
				return
			}
		}
	}
	_ = os.MkdirAll(filepath.Dir(p), 0755)
	_ = os.WriteFile(p, []byte(strconv.FormatInt(time.Now().Unix(), 10)+"|"+err.Error()), 0644)
	message("자동 업데이트 확인에 실패했습니다.\n\n인터넷 연결 또는 GitHub 접속 상태를 확인해 주세요.\n설정의 '업데이트 확인' 버튼으로 즉시 다시 시도할 수 있습니다.\n\n"+err.Error(), 0x10)
}

func manualUpdateCheck(corePID int) {
	rel, err := latest()
	if err != nil {
		message("최신 버전을 확인하지 못했습니다.\n\n인터넷 연결 또는 GitHub 접속 상태를 확인해 주세요.\n\n"+err.Error(), 0x10)
		return
	}
	if !newer(rel.Tag, launcherVersion) {
		message(fmt.Sprintf("현재 v%s은 최신 버전입니다.\n\n설치된 JTSN을 그대로 사용하시면 됩니다.", launcherVersion), 0x40)
		return
	}
	body := strings.TrimSpace(rel.Body)
	if len([]rune(body)) > 480 {
		body = string([]rune(body)[:480]) + "…"
	}
	content := fmt.Sprintf("현재 버전 v%s  →  최신 버전 %s\n\n새 버전이 있습니다. 지금 업데이트하시겠습니까?", launcherVersion, rel.Tag)
	if body != "" {
		content += "\n\n" + body
	}
	if !askUpdate("새로운 JTSN을 사용할 수 있습니다", content) {
		return
	}
	updateCorePID = corePID
	if err := runUpdateProgress(rel); err != nil {
		message("업데이트에 실패했습니다. 실행 중인 버전은 그대로 유지됩니다.\n\n"+err.Error(), 0x10)
	}
}

func backgroundUpdateCheck(corePID int) {
	rel, err := latest()
	if err != nil {
		reportBackgroundUpdateError(err)
		return
	}
	if !newer(rel.Tag, launcherVersion) || updateSnoozed(rel.Tag) {
		return
	}
	body := strings.TrimSpace(rel.Body)
	if len([]rune(body)) > 320 {
		body = string([]rune(body)[:320]) + "…"
	}
	content := fmt.Sprintf("현재 버전 v%s  →  최신 버전 %s\n\n최신 버전이 있습니다. 지금 업데이트하시겠습니까?", launcherVersion, rel.Tag)
	if body != "" {
		content += "\n\n" + body
	}
	if !askUpdate("새로운 JTSN을 사용할 수 있습니다", content) {
		snoozeUpdate(rel.Tag)
		return
	}
	updateCorePID = corePID
	if err := runUpdateProgress(rel); err != nil {
		message("업데이트에 실패했습니다. 실행 중인 버전은 그대로 유지됩니다.\n\n"+err.Error(), 0x10)
	}
}

func cleanupUpdateBackup(path string) {
	for i := 0; i < 30; i++ {
		err := os.Remove(path)
		if err == nil || os.IsNotExist(err) {
			return
		}
		time.Sleep(300 * time.Millisecond)
	}
}

func installDir() string {
	base := os.Getenv("LOCALAPPDATA")
	if base == "" {
		base, _ = os.UserCacheDir()
	}
	return filepath.Join(base, "Programs", appFolderName)
}

func installedPath() string { return filepath.Join(installDir(), installedName) }

func setInstallError(err error) {
	installErrMu.Lock()
	installErr = err
	installErrMu.Unlock()
}

func getInstallError() error {
	installErrMu.Lock()
	defer installErrMu.Unlock()
	return installErr
}

func ensureInstalled() bool {
	self, err := os.Executable()
	if err != nil {
		return true
	}
	want := installedPath()
	a, _ := filepath.Abs(self)
	b, _ := filepath.Abs(want)
	if strings.EqualFold(a, b) {
		return true
	}
	if !runInstallWizard(self, want) {
		return false
	}
	refreshBranding()
	cmd := exec.Command(want, "--cleanup-source", self, strconv.Itoa(os.Getpid()))
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	if err := cmd.Start(); err != nil {
		message("설치는 완료됐지만 자동 실행에 실패했습니다. 바탕화면의 JTSN 바로가기를 실행해 주세요.", 0x40)
	}
	return false
}

func setUpdateResult(status string, err error) {
	updateMu.Lock()
	updateStatus = status
	updateErr = err
	updateMu.Unlock()
}

func getUpdateResult() (string, error) {
	updateMu.Lock()
	defer updateMu.Unlock()
	return updateStatus, updateErr
}

func copyFileProgress(src, dst string, progress func(int)) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	info, err := in.Stat()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0755); err != nil {
		return err
	}
	tmp := dst + ".installing"
	out, err := os.Create(tmp)
	if err != nil {
		return err
	}
	buf := make([]byte, 1024*1024)
	var done int64
	for {
		n, readErr := in.Read(buf)
		if n > 0 {
			if _, err = out.Write(buf[:n]); err != nil {
				out.Close()
				_ = os.Remove(tmp)
				return err
			}
			done += int64(n)
			if info.Size() > 0 {
				progress(int(done * 100 / info.Size()))
			}
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			out.Close()
			_ = os.Remove(tmp)
			return readErr
		}
	}
	if err = out.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := replaceInstalledFile(tmp, dst); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

func renameWithRetry(oldPath, newPath string) error {
	var lastErr error
	for i := 0; i < 30; i++ {
		if err := os.Rename(oldPath, newPath); err == nil {
			return nil
		} else {
			lastErr = err
		}
		time.Sleep(200 * time.Millisecond)
	}
	return lastErr
}

func replaceInstalledFile(tmp, dst string) error {
	backup := dst + ".install-backup"
	_ = os.Remove(backup)

	oldExists := false
	if _, err := os.Stat(dst); err == nil {
		oldExists = true
		if err := stopRunningJTSN(dst); err != nil {
			return err
		}
		if err := renameWithRetry(dst, backup); err != nil {
			return fmt.Errorf("기존 JTSN 실행 파일을 닫거나 백업하지 못했습니다: %w", err)
		}
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("설치 대상 파일을 확인하지 못했습니다: %w", err)
	}

	if err := renameWithRetry(tmp, dst); err != nil {
		if oldExists {
			_ = renameWithRetry(backup, dst)
		}
		return fmt.Errorf("새 JTSN 실행 파일을 설치하지 못했습니다: %w", err)
	}
	if oldExists {
		_ = os.Remove(backup)
	}
	return nil
}

func runHidden(name string, args ...string) error {
	cmd := exec.Command(name, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	return cmd.Run()
}

func createDesktopShortcut() {
	// Resolve the target from the installing user's environment inside
	// PowerShell. This prevents a build-machine profile path from leaking into
	// the desktop shortcut when the installer is packaged elsewhere.
	script := "$d=[Environment]::GetFolderPath('Desktop');$wd=Join-Path $env:LOCALAPPDATA 'Programs\\JTSN';$t=Join-Path $wd 'JTSN.exe';$i=Join-Path $wd 'JTSN_v" + launcherVersion + ".ico';Remove-Item -LiteralPath (Join-Path $d '잡툴사니.lnk') -Force -ErrorAction SilentlyContinue;Remove-Item -LiteralPath (Join-Path $d 'JTSN.lnk') -Force -ErrorAction SilentlyContinue;$w=New-Object -ComObject WScript.Shell;$s=$w.CreateShortcut((Join-Path $d 'JTSN.lnk'));$s.TargetPath=$t;$s.WorkingDirectory=$wd;$s.IconLocation=$i+',0';$s.Description='JTSN · 잡툴사니';$s.Save()"
	_ = runHidden("powershell.exe", "-NoProfile", "-NonInteractive", "-WindowStyle", "Hidden", "-Command", script)
}

func refreshBranding() {
	_ = os.MkdirAll(installDir(), 0755)
	iconPath := filepath.Join(installDir(), "JTSN_v"+launcherVersion+".ico")
	_ = os.WriteFile(iconPath, appIcon, 0644)
	createDesktopShortcut()
	registerUninstall(installedPath())
	repairBundleExplorerMenuIfRegistered()
	_ = runHidden("ie4uinit.exe", "-show")
}
func repairBundleExplorerMenuIfRegistered() {
	target := installedPath()
	command := fmt.Sprintf("\"%s\" --bundle-shell \"%%1\"", target)
	keys := []string{`HKCU\Software\Classes\*\shell\JTSNBundle`, `HKCU\Software\Classes\Directory\shell\JTSNBundle`}
	for _, key := range keys {
		// Recreate the verb instead of editing it in-place. This guarantees that
		// an old version-specific core command cannot survive an update.
		_ = runHidden("reg.exe", "delete", key, "/f")
		_ = runHidden("reg.exe", "add", key, "/v", "MUIVerb", "/d", "JTSN 새 폴더에 넣기", "/f")
		_ = runHidden("reg.exe", "add", key, "/v", "MultiSelectModel", "/d", "Player", "/f")
		_ = runHidden("reg.exe", "add", key, "/v", "Icon", "/d", target+",0", "/f")
		_ = runHidden("reg.exe", "add", key+`\command`, "/ve", "/d", command, "/f")
	}
}

func removeDesktopShortcut() error {
	script := "$d=[Environment]::GetFolderPath('Desktop');Remove-Item -LiteralPath (Join-Path $d 'JTSN.lnk') -Force -ErrorAction SilentlyContinue;Remove-Item -LiteralPath (Join-Path $d '잡툴사니.lnk') -Force -ErrorAction SilentlyContinue"
	return runHidden("powershell.exe", "-NoProfile", "-NonInteractive", "-WindowStyle", "Hidden", "-Command", script)
}

func registerUninstall(target string) {
	key := `HKCU\Software\Microsoft\Windows\CurrentVersion\Uninstall\JTSN`
	_ = runHidden("reg.exe", "add", key, "/v", "DisplayName", "/t", "REG_SZ", "/d", "잡툴사니 (JTSN)", "/f")
	_ = runHidden("reg.exe", "add", key, "/v", "DisplayVersion", "/t", "REG_SZ", "/d", launcherVersion, "/f")
	_ = runHidden("reg.exe", "add", key, "/v", "Publisher", "/t", "REG_SZ", "/d", "JTSN", "/f")
	_ = runHidden("reg.exe", "add", key, "/v", "InstallLocation", "/t", "REG_SZ", "/d", filepath.Dir(target), "/f")
	iconPath := filepath.Join(filepath.Dir(target), "JTSN_v"+launcherVersion+".ico")
	_ = runHidden("reg.exe", "add", key, "/v", "DisplayIcon", "/t", "REG_SZ", "/d", iconPath, "/f")
	_ = runHidden("reg.exe", "add", key, "/v", "UninstallString", "/t", "REG_SZ", "/d", `"`+target+`" --uninstall`, "/f")
	_ = runHidden("reg.exe", "add", key, "/v", "NoModify", "/t", "REG_DWORD", "/d", "1", "/f")
	_ = runHidden("reg.exe", "add", key, "/v", "NoRepair", "/t", "REG_DWORD", "/d", "1", "/f")
}

func cleanupSource(source, pidText string) {
	pid, _ := strconv.Atoi(pidText)
	if err := waitProcess(uint32(pid), 20*time.Second); err != nil {
		return
	}
	time.Sleep(300 * time.Millisecond)
	_ = os.Remove(source + ".bak")
	cmd := exec.Command(installedPath())
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	if err := cmd.Start(); err != nil {
		message("JTSN을 시작하지 못했습니다.\n\n"+err.Error(), 0x10)
	}
}

func startUninstall() {
	if message("잡툴사니를 제거할까요?\n\n프로그램 파일과 바로가기가 삭제됩니다.", 0x00000004|0x00000030) != 6 {
		return
	}
	self, err := os.Executable()
	if err != nil {
		return
	}
	helper := filepath.Join(os.TempDir(), "JTSN-Uninstall.exe")
	if err := copyFile(self, helper); err != nil {
		message("제거 프로그램을 준비하지 못했습니다. 이미 열린 제거 창을 닫고 다시 시도해 주세요.\n\n"+err.Error(), 0x10)
		return
	}
	cmd := exec.Command(helper, "--finish-uninstall", installDir(), strconv.Itoa(os.Getpid()))
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	if err := cmd.Start(); err != nil {
		message("JTSN을 시작하지 못했습니다.\n\n"+err.Error(), 0x10)
	}
}

func request(url string, limit int64) ([]byte, error) {
	return requestProgress(url, limit, nil)
}

func requestProgress(url string, limit int64, progress func(done, total int64)) ([]byte, error) {
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "JTSN-Updater/"+launcherVersion)
	req.Header.Set("Accept", "application/vnd.github+json")
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("서버 응답 코드 %d", resp.StatusCode)
	}
	if resp.ContentLength > limit {
		return nil, fmt.Errorf("다운로드 파일이 허용 크기를 초과했습니다")
	}
	var buf bytes.Buffer
	chunk := make([]byte, 256<<10)
	var done int64
	for {
		n, readErr := resp.Body.Read(chunk)
		if n > 0 {
			done += int64(n)
			if done > limit {
				return nil, fmt.Errorf("다운로드 파일이 허용 크기를 초과했습니다")
			}
			_, _ = buf.Write(chunk[:n])
			if progress != nil {
				progress(done, resp.ContentLength)
			}
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			return nil, readErr
		}
	}
	return buf.Bytes(), nil
}

func latest() (release, error) {
	var r release
	b, err := request(releaseAPI, 2<<20)
	if err != nil {
		return r, err
	}
	if err := json.Unmarshal(b, &r); err != nil {
		return r, err
	}
	for _, a := range r.Assets {
		name := strings.ToLower(a.Name)
		if strings.HasSuffix(name, ".exe") && strings.Contains(name, "jtsn") {
			r.EXE = a.URL
			r.HASH = strings.TrimPrefix(strings.ToLower(strings.TrimSpace(a.Digest)), "sha256:")
		}
		if strings.HasSuffix(name, ".sha256") || strings.HasSuffix(name, ".sha256.txt") || strings.Contains(name, "sha256sums") {
			r.SUM = a.URL
		}
	}
	if r.EXE == "" || (r.HASH == "" && r.SUM == "") {
		return r, fmt.Errorf("릴리스 파일이 없습니다")
	}
	return r, nil
}

func newer(remote, current string) bool {
	parse := func(v string) []int {
		v = strings.TrimPrefix(strings.TrimSpace(strings.ToLower(v)), "v")
		parts := strings.Split(v, ".")
		out := make([]int, len(parts))
		for i, p := range parts {
			out[i], _ = strconv.Atoi(strings.SplitN(p, "-", 2)[0])
		}
		return out
	}
	a, b := parse(remote), parse(current)
	n := len(a)
	if len(b) > n {
		n = len(b)
	}
	for i := 0; i < n; i++ {
		av, bv := 0, 0
		if i < len(a) {
			av = a[i]
		}
		if i < len(b) {
			bv = b[i]
		}
		if av != bv {
			return av > bv
		}
	}
	return false
}

func install(r release, progress func(int, string)) error {
	report := func(percent int, status string) {
		if progress != nil {
			progress(percent, status)
		}
	}
	report(2, "업데이트 파일을 준비하고 있습니다...")
	exe, err := requestProgress(r.EXE, 300<<20, func(done, total int64) {
		percent := 8
		if total > 0 {
			percent = 5 + int(done*77/total)
			if percent > 82 {
				percent = 82
			}
		}
		status := fmt.Sprintf("업데이트 파일을 다운로드하고 있습니다... %.1f MB", float64(done)/(1<<20))
		if total > 0 {
			status = fmt.Sprintf("업데이트 파일을 다운로드하고 있습니다... %.1f / %.1f MB", float64(done)/(1<<20), float64(total)/(1<<20))
		}
		report(percent, status)
	})
	if err != nil {
		return err
	}
	report(85, "다운로드 파일의 무결성을 확인하고 있습니다...")
	want := r.HASH
	if want == "" {
		sum, err := request(r.SUM, 1<<20)
		if err != nil {
			return err
		}
		f := strings.Fields(string(sum))
		if len(f) == 0 {
			return fmt.Errorf("체크섬이 없습니다")
		}
		want = strings.ToLower(f[0])
	}
	gotRaw := sha256.Sum256(exe)
	got := hex.EncodeToString(gotRaw[:])
	if len(want) != 64 || want != got {
		return fmt.Errorf("SHA-256 검증에 실패했습니다")
	}
	report(92, "업데이트 설치를 준비하고 있습니다...")
	dir := filepath.Join(os.TempDir(), "JTSN-Update")
	if err := os.MkdirAll(dir, 0755); err != nil {
		return err
	}
	p := filepath.Join(dir, "JTSN_"+strings.TrimPrefix(r.Tag, "v")+"_update.exe")
	if err := os.WriteFile(p, exe, 0755); err != nil {
		return err
	}
	report(97, "새 버전을 적용하고 있습니다...")
	if updateCorePID > 0 {
		if err := closeCoreForUpdate(uint32(updateCorePID)); err != nil {
			return err
		}
	}
	self, err := os.Executable()
	if err != nil {
		return err
	}
	cmd := exec.Command(p, "--apply-update", self, strconv.Itoa(os.Getpid()))
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	if err := cmd.Start(); err != nil {
		return err
	}
	report(100, "업데이트를 시작했습니다. 잠시 후 다시 실행됩니다.")
	return nil
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0755)
	if err != nil {
		return err
	}
	_, e := io.Copy(out, in)
	c := out.Close()
	if e != nil {
		return e
	}
	return c
}

func launchCore() {
	entries, err := embeddedCore.ReadDir("core")
	if err != nil {
		message("내장 JTSN 본체를 확인하지 못했습니다.\n\n"+err.Error(), 0x10)
		return
	}
	coreName := ""
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasPrefix(name, "JTSN_v") || !strings.HasSuffix(strings.ToLower(name), ".exe") {
			continue
		}
		if coreName != "" {
			message("설치 패키지 안에 JTSN 본체가 둘 이상 포함되어 있습니다.", 0x10)
			return
		}
		coreName = name
	}
	if coreName == "" {
		message("설치 패키지에서 JTSN 본체를 찾지 못했습니다.", 0x10)
		return
	}
	b, err := embeddedCore.ReadFile("core/" + coreName)
	if err != nil {
		message(err.Error(), 0x10)
		return
	}
	coreHash := sha256.Sum256(b)
	if hex.EncodeToString(coreHash[:]) != expectedCoreSHA {
		message("내장 JTSN 본체의 무결성 검증에 실패했습니다.", 0x10)
		return
	}
	dir := filepath.Join(installDir(), "core")
	if os.MkdirAll(dir, 0755) != nil {
		return
	}
	p := filepath.Join(dir, "JTSN_core_v"+launcherVersion+".exe")
	if err := ensureCoreFile(p, b); err != nil {
		message("JTSN 본체를 준비하지 못했습니다. 실행 중인 도구를 닫고 다시 시도해 주세요.\n\n"+err.Error(), 0x10)
		return
	}
	cmd := exec.Command(p, os.Args[1:]...)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	if err := cmd.Start(); err != nil {
		message("JTSN을 시작하지 못했습니다.\n\n"+err.Error(), 0x10)
	}
}

