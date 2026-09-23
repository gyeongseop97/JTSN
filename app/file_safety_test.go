//go:build windows

package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func safetyFixture(t *testing.T, dir, name, content string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}
func safetyWantContent(t *testing.T, path, want string) {
	t.Helper()
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != want {
		t.Fatalf("%s content %q; want %q", path, got, want)
	}
}

func TestRenameSkippedSelectedFileIsNeverOverwritten(t *testing.T) {
	dir := t.TempDir()
	a := safetyFixture(t, dir, "a.txt", "original A")
	b := safetyFixture(t, dir, "ba.txt", "different BA")
	_, errs := batchRenameByMode([]string{a, b}, "원하는 문구 바꾸기", "b", "")
	if len(errs) == 0 {
		t.Fatal("expected collision")
	}
	safetyWantContent(t, a, "original A")
	safetyWantContent(t, b, "different BA")
}
func TestRenameNumberingCyclePreservesBothFiles(t *testing.T) {
	dir := t.TempDir()
	a := safetyFixture(t, dir, "file1.txt", "A")
	b := safetyFixture(t, dir, "file2.txt", "B")
	_, errs := batchRenameByMode([]string{b, a}, "새 이름 + 자동 번호", "file", "")
	if len(errs) > 0 {
		t.Fatal(errs)
	}
	safetyWantContent(t, a, "B")
	safetyWantContent(t, b, "A")
}
func TestRenameRollsBackStagingAndCommitFailures(t *testing.T) {
	for _, failAt := range []int{2, 4} {
		t.Run(string(rune('0'+failAt)), func(t *testing.T) {
			dir := t.TempDir()
			a := safetyFixture(t, dir, "a.txt", "A")
			b := safetyFixture(t, dir, "b.txt", "B")
			calls := 0
			move := func(src, dst string) error {
				calls++
				if calls == failAt {
					return errors.New("injected move failure")
				}
				return renameNoReplace(src, dst)
			}
			_, errs := batchRenameWithMove([]string{a, b}, "기존 이름 앞에 붙이기", "new-", "", move)
			if len(errs) == 0 {
				t.Fatal("expected injected failure")
			}
			safetyWantContent(t, a, "A")
			safetyWantContent(t, b, "B")
			entries, err := os.ReadDir(dir)
			if err != nil {
				t.Fatal(err)
			}
			if len(entries) != 2 {
				t.Fatalf("rollback left extra entries: %v", entries)
			}
		})
	}
}
func TestRenameRejectsParentChildSelectionBeforeMoving(t *testing.T) {
	dir := t.TempDir()
	child := safetyFixture(t, dir, "folder/a.txt", "A")
	parent := filepath.Dir(child)
	_, errs := batchRenameByMode([]string{child, parent}, "기존 이름 앞에 붙이기", "new-", "")
	if len(errs) == 0 {
		t.Fatal("expected overlapping selection error")
	}
	safetyWantContent(t, child, "A")
}
func TestExactByteComparisonRejectsHashCollision(t *testing.T) {
	dir := t.TempDir()
	a := safetyFixture(t, dir, "a.txt", "same")
	b := safetyFixture(t, dir, "b.txt", "same")
	safetyFixture(t, dir, "c.txt", "else")
	result := scanDuplicateFilesWithHash(dir, func(string, int) {}, func(string) (string, error) { return "forced-collision", nil })
	if len(result.Groups) != 1 || len(result.Groups[0].Files) != 2 {
		t.Fatalf("unexpected groups: %+v", result.Groups)
	}
	if result.Groups[0].Files[0] != a || result.Groups[0].Files[1] != b {
		t.Fatalf("incorrect exact-match group: %+v", result.Groups)
	}
}
func TestByteComparisonChecksEntireContent(t *testing.T) {
	a := bytes.Repeat([]byte("x"), 300000)
	b := append([]byte(nil), a...)
	b[len(b)-1] = 'y'
	same, err := compareFileReaders(bytes.NewReader(a), bytes.NewReader(b))
	if err != nil || same {
		t.Fatalf("same=%v err=%v", same, err)
	}
	same, err = compareFileReaders(bytes.NewReader(a), bytes.NewReader(a))
	if err != nil || !same {
		t.Fatalf("same=%v err=%v", same, err)
	}
}
func TestDuplicateScanReportsReadFailures(t *testing.T) {
	dir := t.TempDir()
	safetyFixture(t, dir, "a.txt", "same")
	safetyFixture(t, dir, "b.txt", "same")
	result := scanDuplicateFilesWithHash(dir, func(string, int) {}, func(string) (string, error) { return "", errors.New("read denied") })
	if result.Skipped != 2 || len(result.Errors) != 2 || len(result.Groups) != 0 {
		t.Fatalf("unexpected scan: %+v", result)
	}
}
func TestDuplicateDeletionRejectsStaleContentsAndMissingKeeper(t *testing.T) {
	for _, scenario := range []string{"changed target", "missing keeper"} {
		t.Run(scenario, func(t *testing.T) {
			dir := t.TempDir()
			a := safetyFixture(t, dir, "a.txt", "same")
			b := safetyFixture(t, dir, "b.txt", "same")
			group := []duplicateGroup{{Files: []string{a, b}, Size: 4}}
			if scenario == "changed target" {
				if err := os.WriteFile(b, []byte("else"), 0600); err != nil {
					t.Fatal(err)
				}
			} else {
				if err := os.Remove(a); err != nil {
					t.Fatal(err)
				}
			}
			calls := 0
			moved, err := recycleDuplicatesWith([]string{b}, group, func(string) error { return nil }, func(string) error { calls++; return nil })
			if err == nil || calls != 0 || len(moved) != 0 {
				t.Fatalf("stale deletion allowed: moved=%v calls=%d err=%v", moved, calls, err)
			}
			if _, err := os.Stat(b); err != nil {
				t.Fatal(err)
			}
		})
	}
}
func TestDuplicateDeletionKeepsActualPartialSuccessesAndLocksKeeper(t *testing.T) {
	dir := t.TempDir()
	a := safetyFixture(t, dir, "a.txt", "same")
	b := safetyFixture(t, dir, "b.txt", "same")
	c := safetyFixture(t, dir, "c.txt", "same")
	calls := 0
	moved, err := recycleDuplicatesWith([]string{b, c}, []duplicateGroup{{Files: []string{a, b, c}, Size: 4}}, func(string) error { return nil }, func(path string) error {
		calls++
		if err := os.Remove(a); err == nil {
			t.Fatal("keeper was not protected from deletion")
		}
		if calls == 2 {
			return errors.New("injected shell failure")
		}
		return os.Remove(path)
	})
	if err == nil || len(moved) != 1 || moved[0] != b {
		t.Fatalf("incorrect partial results moved=%v err=%v", moved, err)
	}
	safetyWantContent(t, a, "same")
	safetyWantContent(t, c, "same")
}
func TestDuplicateDeletionLocationFailureIsNonDestructive(t *testing.T) {
	dir := t.TempDir()
	a := safetyFixture(t, dir, "a.txt", "same")
	b := safetyFixture(t, dir, "b.txt", "same")
	calls := 0
	moved, err := recycleDuplicatesWith([]string{b}, []duplicateGroup{{Files: []string{a, b}}}, func(string) error { return errors.New("unsupported volume") }, func(string) error { calls++; return nil })
	if err == nil || calls != 0 || len(moved) != 0 {
		t.Fatalf("unsupported location allowed: %v %v", moved, err)
	}
	safetyWantContent(t, b, "same")
}
func TestPrintExplicitSimplexAndColor(t *testing.T) {
	settings := "," + buildPrintSettings(printOptions{Copies: 1, Duplex: 0, Color: 0}, true) + ","
	if !strings.Contains(settings, ",simplex,") || !strings.Contains(settings, ",color,") {
		t.Fatalf("explicit choices missing: %s", settings)
	}
	settings = buildPrintSettings(printOptions{Copies: 2, Duplex: 2, Color: 1}, true)
	for _, want := range []string{"2x", "duplexshort", "monochrome"} {
		if !strings.Contains(settings, want) {
			t.Fatalf("missing %s in %s", want, settings)
		}
	}
}

func TestBundleOverwriteFailureRestoresDestination(t *testing.T) {
	dir := t.TempDir()
	src := safetyFixture(t, dir, "source/a.txt", "new")
	dst := safetyFixture(t, dir, "destination/a.txt", "old")
	err := replaceBundlePathWithMove(src, dst, func(string, string) error { return errors.New("injected move failure") })
	if err == nil {
		t.Fatal("expected failure")
	}
	safetyWantContent(t, src, "new")
	safetyWantContent(t, dst, "old")
	entries, err := os.ReadDir(filepath.Dir(dst))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Fatalf("unexpected backup remains: %v", entries)
	}
}
func TestBundleOverwriteRejectsSourceInsideDestination(t *testing.T) {
	dir := t.TempDir()
	src := safetyFixture(t, dir, "destination/a.txt", "source")
	dst := filepath.Dir(src)
	calls := 0
	err := replaceBundlePathWithMove(src, dst, func(string, string) error { calls++; return nil })
	if err == nil || calls != 0 {
		t.Fatalf("invalid move not blocked: %v calls=%d", err, calls)
	}
	safetyWantContent(t, src, "source")
}
func TestBundleOverwriteSuccess(t *testing.T) {
	dir := t.TempDir()
	src := safetyFixture(t, dir, "source/a.txt", "new")
	dst := safetyFixture(t, dir, "destination/a.txt", "old")
	if err := replaceBundlePath(src, dst); err != nil {
		t.Fatal(err)
	}
	safetyWantContent(t, dst, "new")
	if _, err := os.Stat(src); !os.IsNotExist(err) {
		t.Fatalf("source remains: %v", err)
	}
}
func TestBundleCopyNeverTruncatesExistingFile(t *testing.T) {
	dir := t.TempDir()
	src := safetyFixture(t, dir, "source.txt", "new")
	dst := safetyFixture(t, dir, "target.txt", "old")
	if err := copyBundleFile(src, dst, 0600); err == nil {
		t.Fatal("expected collision")
	}
	safetyWantContent(t, dst, "old")
	safetyWantContent(t, src, "new")
}
func TestBundleUnexpectedCollisionDoesNotOverwrite(t *testing.T) {
	dir := t.TempDir()
	src := safetyFixture(t, dir, "source/a.txt", "new")
	dst := safetyFixture(t, dir, "destination/a.txt", "old")
	results := bundleMoveEntries([]bundleEntry{{Path: src}}, filepath.Dir(dst), 3)
	if len(results) != 1 || results[0].Error == "" {
		t.Fatalf("unexpected results: %+v", results)
	}
	safetyWantContent(t, dst, "old")
	safetyWantContent(t, src, "new")
}
func TestBundleCopiedDirectoryCleanupPreservesNewSourceFiles(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "source")
	dst := filepath.Join(dir, "copy")
	safetyFixture(t, src, "a.txt", "copied")
	safetyFixture(t, dst, "a.txt", "copied")
	newPath := safetyFixture(t, src, "new.txt", "created after copy")
	if err := removeCopiedBundleDirectory(src, dst); err == nil {
		t.Fatal("expected nonempty source directory to remain")
	}
	safetyWantContent(t, newPath, "created after copy")
	safetyWantContent(t, filepath.Join(dst, "a.txt"), "copied")
}

func TestDirectWordFallbackDoesNotDiscardExplicitPrintOptions(t *testing.T) {
	if canFallbackWordDirect(printOptions{Copies: 1, Duplex: 0, Color: 0}, true) {
		t.Fatal("direct Word fallback cannot guarantee explicit simplex/color")
	}
}

func TestPathContainmentIncludesDriveRoot(t *testing.T) {
	if !pathContains(`C:\`, `C:\folder\file.txt`) {
		t.Fatal("drive root should contain descendants")
	}
	if pathContains(`C:\folder`, `C:\folder-two\file.txt`) {
		t.Fatal("sibling prefix is not containment")
	}
}
