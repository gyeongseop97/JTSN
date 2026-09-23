//go:build windows

package main

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"unsafe"
)

func filePathKey(path string) string { return strings.ToLower(filepath.Clean(path)) }

func pathContains(parent, child string) bool {
	parent, child = filePathKey(parent), filePathKey(child)
	return parent == child || strings.HasPrefix(child, strings.TrimRight(parent, string(os.PathSeparator))+string(os.PathSeparator))
}

// MoveFile refuses an existing destination, unlike os.Rename on Windows.
func renameNoReplace(src, dst string) error {
	from, err := syscall.UTF16PtrFromString(src)
	if err != nil {
		return err
	}
	to, err := syscall.UTF16PtrFromString(dst)
	if err != nil {
		return err
	}
	if err = syscall.MoveFile(from, to); err != nil {
		return &os.LinkError{Op: "move without overwrite", Old: src, New: dst, Err: err}
	}
	return nil
}

func validWindowsBase(name string) bool {
	if name == "" || name == "." || name == ".." || strings.TrimRight(name, " .") != name || strings.ContainsAny(name, "<>:\"/\\|?*\x00") {
		return false
	}
	for _, r := range name {
		if r < 32 {
			return false
		}
	}
	stem := strings.ToUpper(strings.SplitN(name, ".", 2)[0])
	if stem == "CON" || stem == "PRN" || stem == "AUX" || stem == "NUL" {
		return false
	}
	if len(stem) == 4 && (strings.HasPrefix(stem, "COM") || strings.HasPrefix(stem, "LPT")) && stem[3] >= '1' && stem[3] <= '9' {
		return false
	}
	return true
}

func batchRenameByMode(items []string, mode, value, replacement string) ([]string, []error) {
	return batchRenameWithMove(items, mode, value, replacement, renameNoReplace)
}

func batchRenameWithMove(items []string, mode, value, replacement string, move func(string, string) error) ([]string, []error) {
	type plan struct {
		src, dst, temp, tempDir string
		staged, committed       bool
	}
	out := append([]string(nil), items...)
	plans := make([]plan, len(items))
	sources, targets := map[string]bool{}, map[string]bool{}
	var errs []error
	for _, item := range items {
		key := filePathKey(item)
		if sources[key] {
			errs = append(errs, fmt.Errorf("원본이 중복되었습니다: %s", item))
		}
		sources[key] = true
	}
	for i, item := range items {
		st, err := os.Lstat(item)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		for j, other := range items {
			if i != j && st.IsDir() && pathContains(item, other) {
				errs = append(errs, fmt.Errorf("폴더와 그 안의 항목을 함께 변경할 수 없습니다: %s", item))
			}
		}
		name, ext := filepath.Base(item), ""
		base := name
		if !st.IsDir() {
			ext = filepath.Ext(name)
			base = strings.TrimSuffix(name, ext)
		}
		newBase := base
		switch mode {
		case "새 이름 + 자동 번호":
			newBase = value + strconv.Itoa(i+1)
		case "기존 이름 앞에 붙이기":
			newBase = value + base
		case "기존 이름 뒤에 붙이기":
			newBase = base + value
		case "원하는 문구 바꾸기":
			if value == "" {
				errs = append(errs, fmt.Errorf("바꿀 문구가 비어 있습니다"))
				continue
			}
			newBase = strings.ReplaceAll(base, value, replacement)
		default:
			errs = append(errs, fmt.Errorf("알 수 없는 변경 방식: %s", mode))
			continue
		}
		if !validWindowsBase(newBase + ext) {
			errs = append(errs, fmt.Errorf("사용할 수 없는 이름: %s", newBase+ext))
			continue
		}
		dst := filepath.Join(filepath.Dir(item), newBase+ext)
		key := filePathKey(dst)
		if targets[key] {
			errs = append(errs, fmt.Errorf("변경 이름 중복: %s", dst))
		}
		targets[key] = true
		if _, err := os.Lstat(dst); err == nil && !sources[key] {
			errs = append(errs, fmt.Errorf("이미 존재: %s", dst))
		} else if err != nil && !os.IsNotExist(err) {
			errs = append(errs, err)
		}
		plans[i] = plan{src: item, dst: dst}
	}
	// Validate the complete plan before making any filesystem changes.
	if len(errs) > 0 {
		return out, errs
	}
	defer func() {
		for _, p := range plans {
			if p.tempDir != "" {
				_ = os.Remove(p.tempDir)
			}
		}
	}()
	rollback := func() {
		// First vacate every committed destination, including rename cycles.
		for i := len(plans) - 1; i >= 0; i-- {
			p := &plans[i]
			if p.committed {
				if err := move(p.dst, p.temp); err != nil {
					errs = append(errs, fmt.Errorf("복원 준비 실패, 파일 위치 %s: %w", p.dst, err))
					out[i] = p.dst
					continue
				}
				p.committed = false
				p.staged = true
			}
		}
		for i := len(plans) - 1; i >= 0; i-- {
			p := &plans[i]
			if p.staged {
				if err := move(p.temp, p.src); err != nil {
					errs = append(errs, fmt.Errorf("원본 복원 실패, 파일 보관 위치 %s: %w", p.temp, err))
					out[i] = p.temp
				} else {
					p.staged = false
					out[i] = p.src
				}
			}
		}
	}
	for i := range plans {
		p := &plans[i]
		if p.src == p.dst {
			continue
		}
		dir, err := os.MkdirTemp(filepath.Dir(p.src), ".jtsn-rename-")
		if err != nil {
			errs = append(errs, err)
			rollback()
			return out, errs
		}
		p.tempDir, p.temp = dir, filepath.Join(dir, "item")
		if err = move(p.src, p.temp); err != nil {
			errs = append(errs, err)
			rollback()
			return out, errs
		}
		p.staged = true
	}
	for i := range plans {
		p := &plans[i]
		if !p.staged {
			continue
		}
		if err := move(p.temp, p.dst); err != nil {
			errs = append(errs, err)
			rollback()
			return out, errs
		}
		p.staged = false
		p.committed = true
		out[i] = p.dst
	}
	return out, errs
}

type duplicateScanResult struct {
	Groups  []duplicateGroup
	Skipped int
	Errors  []string
}

func compareFileReaders(a, b io.Reader) (bool, error) {
	left, right := make([]byte, 128*1024), make([]byte, 128*1024)
	for {
		na, ea := io.ReadFull(a, left)
		nb, eb := io.ReadFull(b, right)
		if ea != nil && ea != io.EOF && ea != io.ErrUnexpectedEOF {
			return false, ea
		}
		if eb != nil && eb != io.EOF && eb != io.ErrUnexpectedEOF {
			return false, eb
		}
		if na != nb || !bytes.Equal(left[:na], right[:nb]) {
			return false, nil
		}
		if ea != nil || eb != nil {
			return ea == eb, nil
		}
	}
}

// Read handles prevent contents from changing. Keeper handles also prevent
// rename/deletion until the whole selected group has finished recycling.
func openDuplicateFile(path string, allowDelete bool) (*os.File, error) {
	p, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	share := uint32(syscall.FILE_SHARE_READ)
	if allowDelete {
		share |= 0x00000004
	} // FILE_SHARE_DELETE
	h, err := syscall.CreateFile(p, syscall.GENERIC_READ, share, nil, syscall.OPEN_EXISTING, 0x00200000|0x08000000, 0)
	if err != nil {
		return nil, &os.PathError{Op: "open stable duplicate", Path: path, Err: err}
	}
	f := os.NewFile(uintptr(h), path)
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() || isReparseFile(st) {
		f.Close()
		if err == nil {
			err = fmt.Errorf("일반 파일만 검사할 수 있습니다: %s", path)
		}
		return nil, err
	}
	return f, nil
}

func isReparseFile(st os.FileInfo) bool {
	if st == nil {
		return false
	}
	if st.Mode()&os.ModeSymlink != 0 {
		return true
	}
	if data, ok := st.Sys().(*syscall.Win32FileAttributeData); ok {
		return data.FileAttributes&0x400 != 0
	}
	return false
}

func equalFileContents(a, b string) (bool, error) {
	left, err := openDuplicateFile(a, false)
	if err != nil {
		return false, err
	}
	defer left.Close()
	right, err := openDuplicateFile(b, false)
	if err != nil {
		return false, err
	}
	defer right.Close()
	return compareFileReaders(left, right)
}

func scanDuplicateFiles(root string, progress func(string, int)) duplicateScanResult {
	return scanDuplicateFilesWithHash(root, progress, fileHash)
}

func scanDuplicateFilesWithHash(root string, progress func(string, int), hashFile func(string) (string, error)) duplicateScanResult {
	result := duplicateScanResult{}
	skipped := map[string]bool{}
	skip := func(path string, err error) {
		if !skipped[path] {
			skipped[path] = true
			result.Skipped++
			if len(result.Errors) < 10 {
				result.Errors = append(result.Errors, path+": "+err.Error())
			}
		}
	}
	sizes := map[int64][]string{}
	seen := 0
	_ = filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			skip(path, err)
			return nil
		}
		if d.IsDir() {
			return nil
		}
		st, err := d.Info()
		if err != nil {
			skip(path, err)
			return nil
		}
		if !st.Mode().IsRegular() || isReparseFile(st) {
			skip(path, fmt.Errorf("링크 또는 특수 파일"))
			return nil
		}
		sizes[st.Size()] = append(sizes[st.Size()], path)
		seen++
		if seen%250 == 0 {
			progress(fmt.Sprintf("파일 목록 확인 중 · %d개", seen), 5)
		}
		return nil
	})
	var candidates []string
	for _, paths := range sizes {
		if len(paths) > 1 {
			candidates = append(candidates, paths...)
		}
	}
	buckets := map[string][]string{}
	bucketSizes := map[string]int64{}
	for i, path := range candidates {
		st, err := os.Stat(path)
		if err != nil {
			skip(path, err)
			continue
		}
		hash, err := hashFile(path)
		if err != nil {
			skip(path, err)
			continue
		}
		key := fmt.Sprintf("%d:%s", st.Size(), hash)
		buckets[key] = append(buckets[key], path)
		bucketSizes[key] = st.Size()
		if i%5 == 0 {
			progress(fmt.Sprintf("내용 비교 중 · %d/%d", i+1, len(candidates)), 10+(i+1)*70/max(1, len(candidates)))
		}
	}
	// Hashes only identify candidates. Exact bytes decide the final groups.
	for key, paths := range buckets {
		if len(paths) < 2 {
			continue
		}
		sort.Strings(paths)
		var matches [][]string
		for _, path := range paths {
			placed, failed := false, false
			for i := range matches {
				same, err := equalFileContents(matches[i][0], path)
				if err != nil {
					skip(path, err)
					failed = true
					break
				}
				if same {
					matches[i] = append(matches[i], path)
					placed = true
					break
				}
			}
			if !placed && !failed {
				matches = append(matches, []string{path})
			}
		}
		for _, paths := range matches {
			if len(paths) > 1 {
				result.Groups = append(result.Groups, duplicateGroup{Hash: strings.SplitN(key, ":", 2)[1], Size: bucketSizes[key], Files: paths})
			}
		}
	}
	sort.Slice(result.Groups, func(i, j int) bool {
		if result.Groups[i].Size == result.Groups[j].Size {
			return result.Groups[i].Files[0] < result.Groups[j].Files[0]
		}
		return result.Groups[i].Size > result.Groups[j].Size
	})
	return result
}

var procSafetyVolumePath = kernel32.NewProc("GetVolumePathNameW")
var procSafetyDriveType = kernel32.NewProc("GetDriveTypeW")

func checkRecycleLocation(path string) error {
	if !filepath.IsAbs(path) {
		return fmt.Errorf("전체 경로가 필요합니다: %s", path)
	}
	volume := make([]uint16, 32768)
	if ok, _, err := procSafetyVolumePath.Call(uintptr(unsafe.Pointer(p16(path))), uintptr(unsafe.Pointer(&volume[0])), uintptr(len(volume))); ok == 0 {
		return fmt.Errorf("휴지통 지원 위치를 확인하지 못했습니다: %s: %v", path, err)
	}
	kind, _, _ := procSafetyDriveType.Call(uintptr(unsafe.Pointer(&volume[0])))
	if kind != 3 {
		return fmt.Errorf("네트워크·이동식 드라이브에서는 휴지통 이동을 지원하지 않습니다: %s", path)
	}
	return nil
}

func recycleOneFile(path string) error {
	multi := append(syscall.StringToUTF16(path), 0)
	// Never auto-answer a permanent-deletion warning, and never delete an
	// HTML document's associated resource directory as a connected element.
	op := SHFILEOPSTRUCTW{Hwnd: mainHWND, WFunc: 3, PFrom: &multi[0], FFlags: 0x0004 | 0x0040 | 0x2000 | 0x4000}
	r, _, _ := procSHFileOperationW.Call(uintptr(unsafe.Pointer(&op)))
	if r != 0 {
		return fmt.Errorf("Windows 휴지통 처리 오류 코드: %d", r)
	}
	if op.FAnyOperationsAborted != 0 {
		return fmt.Errorf("휴지통 이동이 취소되었습니다")
	}
	return nil
}

func recycleDuplicateFiles(files []string, groups []duplicateGroup) ([]string, error) {
	return recycleDuplicatesWith(files, groups, checkRecycleLocation, recycleOneFile)
}

func recycleDuplicatesWith(files []string, groups []duplicateGroup, checkLocation func(string) error, recycle func(string) error) ([]string, error) {
	type deletion struct {
		path         string
		file, keeper *os.File
		info         os.FileInfo
	}
	selected := map[string]bool{}
	for _, path := range files {
		selected[filePathKey(path)] = true
	}
	var handles []*os.File
	defer func() {
		for _, f := range handles {
			f.Close()
		}
	}()
	var jobs []deletion
	for _, group := range groups {
		var targets, keepers []string
		for _, path := range group.Files {
			if selected[filePathKey(path)] {
				targets = append(targets, path)
			} else {
				keepers = append(keepers, path)
			}
		}
		if len(targets) == 0 {
			continue
		}
		if len(keepers) == 0 {
			return nil, fmt.Errorf("각 그룹에 실제 파일을 최소 1개 남겨야 합니다")
		}
		var keeper *os.File
		var keeperErr error
		for _, path := range keepers {
			keeper, keeperErr = openDuplicateFile(path, false)
			if keeperErr == nil {
				break
			}
		}
		if keeper == nil {
			return nil, fmt.Errorf("유지할 파일을 확인하지 못했습니다. 다시 검사해 주세요: %v", keeperErr)
		}
		handles = append(handles, keeper)
		for _, path := range targets {
			if err := checkLocation(path); err != nil {
				return nil, err
			}
			target, err := openDuplicateFile(path, true)
			if err != nil {
				return nil, fmt.Errorf("대상 파일이 변경되었습니다. 다시 검사해 주세요: %w", err)
			}
			handles = append(handles, target)
			if _, err = keeper.Seek(0, io.SeekStart); err != nil {
				return nil, err
			}
			same, err := compareFileReaders(keeper, target)
			if err != nil {
				return nil, err
			}
			if !same {
				return nil, fmt.Errorf("검사 이후 내용이 변경되었습니다. 다시 검사해 주세요: %s", path)
			}
			st, err := target.Stat()
			if err != nil {
				return nil, err
			}
			jobs = append(jobs, deletion{path: path, file: target, keeper: keeper, info: st})
		}
	}
	if len(jobs) != len(selected) {
		return nil, fmt.Errorf("검사 결과와 삭제 목록이 일치하지 않습니다. 다시 검사해 주세요")
	}
	var moved []string
	for _, job := range jobs {
		st, err := os.Stat(job.path)
		if err != nil || !os.SameFile(job.info, st) {
			return moved, fmt.Errorf("대상 파일 경로가 변경되었습니다. 다시 검사해 주세요: %s", job.path)
		}
		err = recycle(job.path)
		_, statErr := os.Lstat(job.path)
		if os.IsNotExist(statErr) {
			moved = append(moved, job.path)
		}
		if err != nil {
			return moved, err
		}
		if !os.IsNotExist(statErr) {
			return moved, fmt.Errorf("휴지통 이동을 확인하지 못했습니다: %s", job.path)
		}
	}
	return moved, nil
}
