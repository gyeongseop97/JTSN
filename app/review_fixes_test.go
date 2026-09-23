//go:build windows

package main

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestClipboardSharedImageLifetime(t *testing.T) {
	dir := t.TempDir()
	image := filepath.Join(dir, "shared.dib")
	if err := os.WriteFile(image, []byte("test image"), 0600); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	_, err := updateClipboardStore(dir, func([]clipboardRecord) ([]clipboardRecord, error) {
		return []clipboardRecord{
			{ID: "favorite", Image: "shared.dib", Favorite: true, Created: now},
			{ID: "ordinary", Image: "shared.dib", Created: now},
		}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	// The ordinary duplicate expires while the favorite must remain usable.
	records, err := updateClipboardStore(dir, func(rs []clipboardRecord) ([]clipboardRecord, error) {
		return pruneClipboardRecords(rs, clipboardConfig{MaxItems: 300, RetentionDays: 7}, now.AddDate(0, 0, 8)), nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(records) != 1 || records[0].ID != "favorite" {
		t.Fatalf("remaining records: %+v", records)
	}
	if b, err := os.ReadFile(image); err != nil || string(b) != "test image" {
		t.Fatalf("favorite lost shared image: %q, %v", b, err)
	}
	if _, err := updateClipboardStore(dir, func([]clipboardRecord) ([]clipboardRecord, error) { return nil, nil }); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(image); !os.IsNotExist(err) {
		t.Fatalf("last reference cleanup: %v", err)
	}
}

func TestClipboardFailedChangePreservesHistory(t *testing.T) {
	dir := t.TempDir()
	_, err := updateClipboardStore(dir, func([]clipboardRecord) ([]clipboardRecord, error) {
		return []clipboardRecord{{ID: "kept", Text: "keep this"}}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "records.json")
	before, _ := os.ReadFile(path)
	_, err = updateClipboardStore(dir, func(rs []clipboardRecord) ([]clipboardRecord, error) {
		rs[0].Text = "must not commit"
		return rs, fmt.Errorf("storage unavailable")
	})
	if err == nil {
		t.Fatal("expected transaction error")
	}
	after, _ := os.ReadFile(path)
	if !bytes.Equal(before, after) {
		t.Fatal("failed change modified history")
	}
	if err := os.WriteFile(path, []byte("broken JSON"), 0600); err != nil {
		t.Fatal(err)
	}
	called := false
	_, err = updateClipboardStore(dir, func(rs []clipboardRecord) ([]clipboardRecord, error) { called = true; return nil, nil })
	if err == nil || called {
		t.Fatal("corrupt history must not be silently overwritten")
	}
}

func TestClipboardStoreMultipleProcesses(t *testing.T) {
	dir := t.TempDir()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	const workers, writes = 3, 12
	commands := make([]*exec.Cmd, workers)
	outputs := make([]bytes.Buffer, workers)
	for i := range commands {
		cmd := exec.Command(exe, "-test.run=^TestClipboardStoreProcessWorker$")
		cmd.Env = append(os.Environ(), "JTSN_CLIP_TEST_DIR="+dir, fmt.Sprintf("JTSN_CLIP_TEST_WORKER=%d", i))
		cmd.Stdout, cmd.Stderr = &outputs[i], &outputs[i]
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		commands[i] = cmd
	}
	for i, cmd := range commands {
		if err := cmd.Wait(); err != nil {
			t.Fatalf("worker %d: %v\n%s", i, err, outputs[i].String())
		}
	}
	records, err := updateClipboardStore(dir, func(rs []clipboardRecord) ([]clipboardRecord, error) { return rs, nil })
	if err != nil {
		t.Fatal(err)
	}
	seen := make(map[string]bool)
	for _, r := range records {
		seen[r.ID] = true
	}
	if len(records) != workers*writes || len(seen) != workers*writes {
		t.Fatalf("concurrent writers lost history: records=%d unique=%d", len(records), len(seen))
	}
}

func TestClipboardStoreProcessWorker(t *testing.T) {
	dir := os.Getenv("JTSN_CLIP_TEST_DIR")
	if dir == "" {
		return
	}
	worker := os.Getenv("JTSN_CLIP_TEST_WORKER")
	for i := 0; i < 12; i++ {
		_, err := updateClipboardStore(dir, func(rs []clipboardRecord) ([]clipboardRecord, error) {
			return append(rs, clipboardRecord{ID: fmt.Sprintf("%s-%d", worker, i)}), nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}

func TestPDFDiscardsResultsFromReplacedDocument(t *testing.T) {
	oldToken := pdfLoadToken.Add(1)
	currentToken := pdfLoadToken.Add(1)
	oldThumb := &pdfThumb{Page: 1, Pixels: []byte("old")}
	newThumb := &pdfThumb{Page: 1, Pixels: []byte("new")}
	pdfPageCount = 0
	pdfThumbs = map[int]*pdfThumb{}
	pdfPending = []pdfAsyncResult{
		{token: currentToken, count: 3, loaded: true, thumbs: map[int]*pdfThumb{1: newThumb}},
		{token: oldToken, count: 99, loaded: true, thumbs: map[int]*pdfThumb{1: oldThumb}},
	}
	if !pdfApplyPendingResults() {
		t.Fatal("new document result was not applied")
	}
	if pdfPageCount != 3 || pdfThumbs[1] != newThumb {
		t.Fatal("late old document replaced current state")
	}
	if len(pdfPending) != 0 {
		t.Fatal("results were not consumed")
	}
}

func TestFavoriteMoveTakesTargetPosition(t *testing.T) {
	for _, tc := range []struct {
		from, to int
		want     []int
	}{
		{0, 1, []int{2, 1, 3, 4}},
		{0, 3, []int{2, 3, 4, 1}},
		{3, 0, []int{4, 1, 2, 3}},
		{2, 2, []int{1, 2, 3, 4}},
	} {
		ids := []int{1, 2, 3, 4}
		moveFavoriteTo(ids, tc.from, tc.to)
		if !reflect.DeepEqual(ids, tc.want) {
			t.Fatalf("move %d -> %d: %v, want %v", tc.from, tc.to, ids, tc.want)
		}
	}
}

func TestQuickLauncherUsesCursorMonitorWorkArea(t *testing.T) {
	cases := []struct {
		x, y int
		work RECT
	}{
		{-1910, 10, RECT{Left: -1920, Top: 0, Right: 0, Bottom: 1040}},
		{3800, 1000, RECT{Left: 1920, Top: 0, Right: 3840, Bottom: 1040}},
		{200, -1000, RECT{Left: 0, Top: -1080, Right: 1920, Bottom: 0}},
	}
	for _, tc := range cases {
		x, y := quickPositionInWorkArea(tc.x, tc.y, tc.work)
		if x < int(tc.work.Left) || y < int(tc.work.Top) || x+quickOuterDiameter > int(tc.work.Right) || y+quickOuterDiameter > int(tc.work.Bottom) {
			t.Fatalf("wheel left cursor monitor: (%d,%d), work=%+v", x, y, tc.work)
		}
	}
}

func TestOCRNumberModeChangesRecognition(t *testing.T) {
	general := ocrTesseractArgs("runtime", "input.bmp", false)
	numeric := ocrTesseractArgs("runtime", "input.bmp", true)
	if reflect.DeepEqual(general, numeric) {
		t.Fatal("number mode has no effect")
	}
	if strings.Contains(strings.Join(general, " "), "char_whitelist") {
		t.Fatal("general text must not be restricted to digits")
	}
	if !strings.Contains(strings.Join(numeric, " "), "tessedit_char_whitelist=0123456789") {
		t.Fatal("number mode does not restrict recognized characters")
	}
}
