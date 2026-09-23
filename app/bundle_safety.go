//go:build windows

package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"
)

func validateBundleMove(src, dst string) (os.FileInfo, error) {
	if !filepath.IsAbs(src) || !filepath.IsAbs(dst) {
		return nil, fmt.Errorf("원본과 대상의 전체 경로가 필요합니다")
	}
	if filePathKey(src) == filePathKey(dst) {
		return nil, fmt.Errorf("원본과 대상이 같습니다")
	}
	st, err := os.Lstat(src)
	if err != nil {
		return nil, err
	}
	if isReparseFile(st) || (!st.IsDir() && !st.Mode().IsRegular()) {
		return nil, fmt.Errorf("링크 또는 특수 파일은 이동하지 않습니다: %s", src)
	}
	if pathContains(dst, src) || st.IsDir() && pathContains(src, dst) {
		return nil, fmt.Errorf("원본과 대상 폴더가 서로 포함되어 있어 이동할 수 없습니다")
	}
	return st, nil
}

func replaceBundlePath(src, dst string) error {
	return replaceBundlePathWithMove(src, dst, moveBundlePath)
}

func replaceBundlePathWithMove(src, dst string, move func(string, string) error) error {
	if _, err := validateBundleMove(src, dst); err != nil {
		return err
	}
	if _, err := os.Lstat(dst); os.IsNotExist(err) {
		return move(src, dst)
	} else if err != nil {
		return err
	}
	backupDir, err := os.MkdirTemp(filepath.Dir(dst), ".jtsn-backup-")
	if err != nil {
		return err
	}
	backup := filepath.Join(backupDir, "original")
	if err = renameNoReplace(dst, backup); err != nil {
		_ = os.Remove(backupDir)
		return err
	}
	if err = move(src, dst); err != nil {
		if _, statErr := os.Lstat(dst); os.IsNotExist(statErr) {
			if restoreErr := renameNoReplace(backup, dst); restoreErr == nil {
				_ = os.Remove(backupDir)
				return err
			} else {
				return fmt.Errorf("이동 실패: %v; 원본 대상 보관 위치 %s (복원 실패: %v)", err, backup, restoreErr)
			}
		}
		// A copy can finish while source cleanup fails. Preserve both the new
		// destination and the old destination instead of overwriting either.
		return fmt.Errorf("%v; 기존 대상은 다음 위치에 보관했습니다: %s", err, backup)
	}
	// This directory was created by this operation and contains only the old
	// destination whose replacement the user explicitly authorized.
	if err = os.RemoveAll(backupDir); err != nil {
		return fmt.Errorf("이동 완료, 이전 대상 정리 실패: %s: %w", backupDir, err)
	}
	return nil
}

func moveBundlePath(src, dst string) error {
	st, err := validateBundleMove(src, dst)
	if err != nil {
		return err
	}
	if err = renameNoReplace(src, dst); err == nil {
		return nil
	}
	// Permission errors, locks, missing parents and collisions must never fall
	// through to a truncating copy. Only cross-volume moves require copying.
	if !errors.Is(err, syscall.Errno(17)) {
		return err
	} // ERROR_NOT_SAME_DEVICE
	stageDir, err := os.MkdirTemp(filepath.Dir(dst), ".jtsn-move-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(stageDir) // private staging area, never a user directory
	stage := filepath.Join(stageDir, "item")
	if st.IsDir() {
		err = copyBundleDir(src, stage)
	} else {
		err = copyBundleFile(src, stage, st.Mode())
	}
	if err != nil {
		return err
	}
	if err = renameNoReplace(stage, dst); err != nil {
		return err
	}
	if st.IsDir() {
		err = removeCopiedBundleDirectory(src, dst)
	} else {
		err = removeVerifiedBundleFile(src, dst)
	}
	if err != nil {
		return fmt.Errorf("대상 복사 완료, 원본은 일부 또는 전부 남겨두었습니다: %w", err)
	}
	return nil
}

func copyBundleFile(src, dst string, mode os.FileMode) error {
	in, err := openDuplicateFile(src, false)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode.Perm())
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(out, in)
	if copyErr == nil {
		copyErr = out.Sync()
	}
	closeErr := out.Close()
	if copyErr == nil {
		copyErr = closeErr
	}
	if copyErr != nil {
		_ = os.Remove(dst)
	}
	return copyErr
}

func copyBundleDir(src, dst string) error {
	return filepath.Walk(src, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if isReparseFile(info) {
			return fmt.Errorf("링크가 포함된 폴더는 다른 드라이브로 이동할 수 없습니다: %s", path)
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if info.IsDir() {
			return os.Mkdir(target, info.Mode().Perm())
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("특수 파일은 이동하지 않습니다: %s", path)
		}
		return copyBundleFile(path, target, info.Mode())
	})
}

func removeVerifiedBundleFile(src, dst string) error {
	source, err := openDuplicateFile(src, true)
	if err != nil {
		return err
	}
	defer source.Close()
	target, err := openDuplicateFile(dst, false)
	if err != nil {
		return err
	}
	defer target.Close()
	same, err := compareFileReaders(source, target)
	if err != nil {
		return err
	}
	if !same {
		return fmt.Errorf("복사 중 내용이 변경되어 원본을 유지합니다: %s", src)
	}
	before, err := source.Stat()
	if err != nil {
		return err
	}
	current, err := os.Stat(src)
	if err != nil {
		return err
	}
	if !os.SameFile(before, current) {
		return fmt.Errorf("원본 경로가 변경되어 유지합니다: %s", src)
	}
	return os.Remove(src)
}

func removeCopiedBundleDirectory(src, dst string) error {
	var dirs []string
	// Follow the completed copy, not a fresh source walk: newly created source
	// files must never be removed just because they appeared during the copy.
	err := filepath.Walk(dst, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dst, path)
		if err != nil {
			return err
		}
		source := filepath.Join(src, rel)
		if info.IsDir() {
			dirs = append(dirs, source)
			return nil
		}
		return removeVerifiedBundleFile(source, path)
	})
	if err != nil {
		return err
	}
	for i := len(dirs) - 1; i >= 0; i-- {
		if err = os.Remove(dirs[i]); err != nil {
			return err
		}
	}
	return nil
}

func bundleMoveEntries(entries []bundleEntry, dest string, policy int) []bundleResult {
	failedAll := func(err error) []bundleResult {
		var out []bundleResult
		for _, entry := range entries {
			out = append(out, bundleResult{entry.Path, filepath.Join(dest, filepath.Base(entry.Path)), err.Error()})
		}
		return out
	}
	// Check ancestry and all source paths before creating destinations or
	// moving an existing target out of the way.
	for i, entry := range entries {
		target := filepath.Join(dest, filepath.Base(entry.Path))
		st, err := validateBundleMove(entry.Path, target)
		if err != nil {
			return failedAll(err)
		}
		for j, other := range entries {
			if i == j {
				continue
			}
			if filePathKey(entry.Path) == filePathKey(other.Path) || st.IsDir() && pathContains(entry.Path, other.Path) || pathContains(target, other.Path) {
				return failedAll(fmt.Errorf("대상에 원본이 포함되거나 선택 경로가 겹칩니다: %s", entry.Path))
			}
		}
	}
	if err := os.MkdirAll(dest, 0755); err != nil {
		return failedAll(err)
	}
	results := make([]bundleResult, 0, len(entries))
	for _, entry := range entries {
		target := filepath.Join(dest, filepath.Base(entry.Path))
		var err error
		if _, statErr := os.Lstat(target); statErr == nil {
			switch policy {
			case 0:
				err = replaceBundlePath(entry.Path, target)
			case 1:
				err = fmt.Errorf("건너뜀")
			case 2:
				target = uniqueBundleItemPath(target, entry.IsDir)
				err = moveBundlePath(entry.Path, target)
			default:
				err = fmt.Errorf("대상이 이미 존재하여 이동하지 않았습니다: %s", target)
			}
		} else if !os.IsNotExist(statErr) {
			err = statErr
		} else {
			err = moveBundlePath(entry.Path, target)
		}
		result := bundleResult{Source: entry.Path, Destination: target}
		if err != nil {
			result.Error = err.Error()
		}
		results = append(results, result)
	}
	return results
}
