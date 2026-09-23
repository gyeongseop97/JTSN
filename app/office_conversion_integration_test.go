//go:build windows

package main

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

// Opt-in because Office is not present on normal CI workers. Only the explicit
// synthetic fixture directory is opened; no installed-app user documents are used.
func TestOfficePDFIntegration(t *testing.T) {
	dir := os.Getenv("JTSN_OFFICE_TEST_DIR")
	if dir == "" {
		t.Skip("set JTSN_OFFICE_TEST_DIR to a synthetic fixture directory with Office installed")
	}
	out := filepath.Join(dir, "results")
	if err := os.MkdirAll(out, 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"word_sample.docx", "ppt_sample.pptx", "excel_sample.xlsx"} {
		t.Run(name, func(t *testing.T) {
			source := filepath.Join(dir, name)
			before, err := os.ReadFile(source)
			if err != nil {
				t.Fatal(err)
			}
			output, err := convertOneFile(source, out, "pdf", 100)
			if err != nil {
				t.Fatal(err)
			}
			after, err := os.ReadFile(source)
			if err != nil || !bytes.Equal(before, after) {
				t.Fatal("Office conversion modified the input")
			}
			data, err := os.ReadFile(output)
			if err != nil || len(data) < 1000 || (!bytes.HasPrefix(data, []byte("%PDF-")) && !isShadowCubeProtectedPDF(output)) {
				t.Fatalf("missing or invalid PDF: %s / %v", output, err)
			}
			t.Logf("Office export succeeded; source unchanged; protected=%t: %s", isShadowCubeProtectedPDF(output), output)
		})
	}
}
