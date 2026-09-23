//go:build windows

package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
	"unsafe"
)

var (
	procClipCreateMutex         = clipKernel32.NewProc("CreateMutexW")
	procClipWaitForSingleObject = clipKernel32.NewProc("WaitForSingleObject")
	procClipReleaseMutex        = clipKernel32.NewProc("ReleaseMutex")
)

// A named mutex covers all launcher/tool processes. Mutex ownership is tied to
// the Windows thread, so do not allow Go to move this transaction to another one.
func withClipboardStoreLock(dir string, action func() error) error {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	name := "Local\\JTSNClipboardRecords-" + clipHash([]byte(strings.ToLower(filepath.Clean(dir))))
	h, _, err := procClipCreateMutex.Call(0, 0, uintptr(unsafe.Pointer(p16(name))))
	if h == 0 {
		return fmt.Errorf("기록 잠금 생성 실패: %v", err)
	}
	defer procCloseHandleClip.Call(h)
	wait, _, _ := procClipWaitForSingleObject.Call(h, 3000)
	if wait != 0 && wait != 0x80 { // WAIT_OBJECT_0 or abandoned mutex acquired
		return fmt.Errorf("클립보드 기록이 사용 중입니다. 다시 시도해 주세요")
	}
	defer procClipReleaseMutex.Call(h)
	return action()
}

func updateClipboardStore(dir string, change func([]clipboardRecord) ([]clipboardRecord, error)) ([]clipboardRecord, error) {
	var result []clipboardRecord
	err := withClipboardStoreLock(dir, func() error {
		if err := os.MkdirAll(dir, 0700); err != nil {
			return err
		}
		path := filepath.Join(dir, "records.json")
		var before []clipboardRecord
		if b, err := os.ReadFile(path); err == nil {
			if err := json.Unmarshal(b, &before); err != nil {
				return fmt.Errorf("기존 클립보드 기록을 읽을 수 없습니다: %w", err)
			}
		} else if !os.IsNotExist(err) {
			return err
		}
		// Preserve the old references even when the mutation edits its slice.
		next, err := change(append([]clipboardRecord(nil), before...))
		if err != nil {
			return err
		}
		result = next
		b, err := json.Marshal(result)
		if err != nil {
			return err
		}
		tmp, err := os.CreateTemp(dir, "records-*.tmp")
		if err != nil {
			return err
		}
		tmpPath := tmp.Name()
		defer os.Remove(tmpPath)
		if _, err = tmp.Write(b); err != nil {
			tmp.Close()
			return err
		}
		if err = tmp.Sync(); err != nil {
			tmp.Close()
			return err
		}
		if err = tmp.Close(); err != nil {
			return err
		}
		if err = os.Rename(tmpPath, path); err != nil {
			return err
		}
		// Remove a blob only after its last reference has been committed away.
		for _, image := range unusedClipboardImages(before, result) {
			_ = os.Remove(filepath.Join(dir, image))
		}
		return nil
	})
	// Read the committed snapshot for the caller; the lock protects mutation,
	// but returning it directly avoids a second unlocked disk read.
	return result, err
}

func unusedClipboardImages(before, after []clipboardRecord) []string {
	referenced := make(map[string]bool)
	for _, r := range after {
		referenced[r.Image] = true
	}
	var unused []string
	for _, r := range before {
		name := r.Image
		if name == "" || name == "." || filepath.Base(name) != name || filepath.IsAbs(name) || referenced[name] {
			continue
		}
		unused = append(unused, name)
		referenced[name] = true
	}
	return unused
}

func pruneClipboardRecords(records []clipboardRecord, config clipboardConfig, now time.Time) []clipboardRecord {
	cutoff := now.AddDate(0, 0, -config.RetentionDays)
	keep := make([]clipboardRecord, 0, len(records))
	for _, record := range records {
		if !record.Favorite && (record.Created.Before(cutoff) || len(keep) >= config.MaxItems) {
			continue
		}
		keep = append(keep, record)
	}
	return keep
}

func insertClipboardRecord(records []clipboardRecord, rec clipboardRecord, config clipboardConfig) []clipboardRecord {
	if config.RemoveDuplicate {
		for i, old := range records {
			if old.Hash == rec.Hash {
				rec.Favorite = old.Favorite
				records = append(records[:i], records[i+1:]...)
				break
			}
		}
	}
	return pruneClipboardRecords(append([]clipboardRecord{rec}, records...), config, time.Now())
}

// Called with the process-local clipMu held; the store takes the process-wide lock.
func changeClipboardRecordsLocked(change func([]clipboardRecord) ([]clipboardRecord, error)) {
	records, err := updateClipboardStore(clipboardDir(), change)
	if err != nil {
		postError("클립보드 기록 저장 실패: " + err.Error())
		return
	}
	clipRecords = records
	// Force the UI timer to refresh: another process may save immediately after
	// our transaction, so a later stat must not label this snapshot as newer.
	clipLastMod = time.Time{}
}
