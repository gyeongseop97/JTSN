//go:build windows

package main

import (
	"bytes"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func conversionFixture(t *testing.T, dir, name string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	img := image.NewNRGBA(image.Rect(0, 0, 40, 20))
	for y := 0; y < 20; y++ {
		for x := 0; x < 40; x++ {
			img.Set(x, y, color.NRGBA{uint8(x * 6), uint8(y * 12), 100, 255})
		}
	}
	if err := png.Encode(f, img); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestConversionPreservesSourceAndExistingOutput(t *testing.T) {
	dir := t.TempDir()
	source := conversionFixture(t, dir, "보고서.png")
	before, _ := os.ReadFile(source)
	existing := filepath.Join(dir, "보고서.jpg")
	if err := os.WriteFile(existing, []byte("KEEP EXISTING"), 0600); err != nil {
		t.Fatal(err)
	}
	output, err := convertOneFile(source, "", "jpg", 50)
	if err != nil {
		t.Fatal(err)
	}
	if output == existing || !strings.Contains(output, "_converted_01") {
		t.Fatalf("output collision not resolved: %s", output)
	}
	after, _ := os.ReadFile(source)
	kept, _ := os.ReadFile(existing)
	if !bytes.Equal(before, after) || string(kept) != "KEEP EXISTING" {
		t.Fatal("original or existing destination was changed")
	}
	f, err := os.Open(output)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	cfg, format, err := image.DecodeConfig(f)
	if err != nil || format != "jpeg" || cfg.Width != 20 || cfg.Height != 10 {
		t.Fatalf("not a resized JPEG: %v %s %+v", err, format, cfg)
	}
}

func TestConversionPublishesUniqueOutputsConcurrently(t *testing.T) {
	dir := t.TempDir()
	source := conversionFixture(t, dir, "sample.png")
	var wg sync.WaitGroup
	outputs := make(chan string, 4)
	errs := make(chan error, 4)
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			out, err := convertOneFile(source, dir, "png", 100)
			if err != nil {
				errs <- err
			} else {
				outputs <- out
			}
		}()
	}
	wg.Wait()
	close(outputs)
	close(errs)
	for err := range errs {
		t.Error(err)
	}
	seen := map[string]bool{}
	for out := range outputs {
		if seen[out] || out == source {
			t.Errorf("overlapping result path: %s", out)
		}
		seen[out] = true
	}
	if len(seen) != 4 {
		t.Fatalf("wanted four preserved results, got %d", len(seen))
	}
}

func TestImagePDFIsSelfContainedAndHasValidCrossReferences(t *testing.T) {
	dir := t.TempDir()
	source := conversionFixture(t, dir, "사진.png")
	output, err := convertOneFile(source, "", "pdf", 100)
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(output)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.HasPrefix(data, []byte("%PDF-1.4")) ||
		!bytes.Contains(data, []byte("/Subtype /Image")) ||
		!bytes.Contains(data, []byte("/MediaBox [0 0 30.0000 15.0000]")) ||
		!bytes.HasSuffix(data, []byte("%%EOF\n")) {
		t.Fatal("image PDF is incomplete or changed the aspect ratio")
	}
	// Parse xref entries and verify they point to actual numbered objects.
	xrefAt := bytes.Index(data, []byte("xref\n0 6\n"))
	if xrefAt < 0 {
		t.Fatal("missing cross-reference table")
	}
	lines := strings.Split(string(data[xrefAt:]), "\n")
	for n := 1; n <= 5; n++ {
		var offset int
		if _, err := fmt.Sscanf(lines[n+2], "%d", &offset); err != nil {
			t.Fatal(err)
		}
		want := fmt.Sprintf("%d 0 obj", n)
		if offset < 0 || offset >= len(data) || !bytes.HasPrefix(data[offset:], []byte(want)) {
			t.Fatalf("invalid xref for object %d at %d", n, offset)
		}
	}
}

func TestFailedConversionsLeaveNoPartialOutput(t *testing.T) {
	dir := t.TempDir()
	input := filepath.Join(dir, "broken.png")
	if err := os.WriteFile(input, []byte("not an image"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := convertOneFile(input, "", "pdf", 100); err == nil {
		t.Fatal("corrupt image should fail")
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 || entries[0].Name() != "broken.png" {
		t.Fatalf("partial outputs left behind: %+v / %v", entries, err)
	}
}

func TestDocumentCannotBeDisguisedAsImageByChangingExtension(t *testing.T) {
	dir := t.TempDir()
	doc := filepath.Join(dir, "report.docx")
	if err := os.WriteFile(doc, []byte("fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := convertOneFile(doc, "", "jpg", 100); err == nil {
		t.Fatal("unsupported document-to-image conversion must be rejected")
	}
}
