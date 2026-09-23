//go:build windows

package main

import (
	"bytes"
	"context"
	_ "embed"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"image/png"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

const wmConversionDone = WM_APP + 61

//go:embed conversion_office.ps1
var officeConversionScript []byte

type conversionResult struct {
	Source string
	Output string
	Notice string
	Err    error
}

var conversionMu sync.Mutex
var conversionMailbox []conversionResult
var conversionControls []syscall.Handle

func renderFileConversion() {
	conversionControls = nil
	toolHeader("파일 형식 변환", "Word · PPT · Excel을 PDF로, 이미지를 PDF · PNG · JPG로 변환합니다.")
	panelLabel("변환할 파일 / 처리 결과", 44, 132, 570, 28, false)
	panelSmall("파일을 아래 영역으로 끌어다 놓으세요. 원본 파일은 보존됩니다.", 44, 162, 580, 22, true)
	editMain = panelEdit("", 44, 194, 580, 360, true, true, ID_EDIT_MAIN)
	conversionControls = append(conversionControls,
		panelButton("+ 파일 추가", 44, 574, 125, 38, ID_BTN_ADD, BTN_PRIMARY),
		panelButton("출력 폴더", 179, 574, 112, 38, ID_BTN_FOLDER, BTN_SECONDARY),
		panelButton("목록 비우기", 301, 574, 112, 38, ID_BTN_CLEAR, BTN_SECONDARY))
	panelLabel("변환 설정", 660, 132, 160, 30, false)
	panelSmall("출력 형식", 660, 190, 100, 22, true)
	comboMain = panelCombo(660, 214, 316, 130, ID_COMBO_MAIN)
	for _, format := range []string{"PDF", "PNG", "JPG"} {
		comboAdd(comboMain, format)
	}
	comboSelect(comboMain, 0)
	panelSmall("이미지 크기 (문서에는 적용 안 함)", 660, 270, 316, 22, true)
	editA = panelEdit("100", 660, 294, 138, 34, false, false, ID_EDIT_A)
	panelSmall("% · 1~800", 808, 301, 155, 22, true)
	panelSmall("PDF: Word · PPT · Excel · 이미지\nPNG / JPG: PNG · JPG · GIF 이미지\nGIF는 첫 번째 프레임을 변환합니다.", 660, 345, 316, 72, true)
	panelSmall("문서 변환에는 해당 Microsoft Office 앱이 필요합니다.", 660, 431, 316, 48, true)
	editD = panelSmall("출력: 원본과 같은 폴더\n같은 이름이 있으면 새 이름으로 저장", 660, 492, 316, 62, true)
	runButton = panelButton("변환 실행", 660, 574, 316, 42, ID_BTN_RUN, BTN_PRIMARY)
	conversionControls = append(conversionControls, comboMain, editA)
	makeStatus("파일을 추가하고 출력 형식을 선택하세요.")
}

func conversionInputKind(path string) string {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".png", ".jpg", ".jpeg", ".gif":
		return "image"
	case ".doc", ".docx", ".docm", ".rtf":
		return "word"
	case ".ppt", ".pptx", ".pptm", ".pps", ".ppsx":
		return "powerpoint"
	case ".xls", ".xlsx", ".xlsm":
		return "excel"
	default:
		return ""
	}
}

func addConversionFiles(paths []string) {
	if busy {
		return
	}
	skipped := 0
	for _, path := range paths {
		st, err := os.Stat(path)
		if err != nil || !st.Mode().IsRegular() || conversionInputKind(path) == "" {
			skipped++
			continue
		}
		currentFiles = appendUnique(currentFiles, path)
	}
	refreshFileList()
	setStatus(fmt.Sprintf("%d개 파일 준비 · 지원하지 않거나 읽을 수 없는 항목 %d개 제외", len(currentFiles), skipped))
}

func handleFileConversion(id int) {
	if busy {
		return
	}
	switch id {
	case ID_BTN_ADD:
		addConversionFiles(openFiles("변환할 파일 선택", "문서 및 이미지\x00*.doc;*.docx;*.docm;*.rtf;*.ppt;*.pptx;*.pptm;*.pps;*.ppsx;*.xls;*.xlsx;*.xlsm;*.png;*.jpg;*.jpeg;*.gif\x00모든 파일\x00*.*\x00\x00"))
	case ID_BTN_CLEAR:
		currentFiles = nil
		refreshFileList()
		setStatus("변환할 파일을 추가하세요.")
	case ID_BTN_FOLDER:
		if folder := pickFolder(); folder != "" {
			currentFolder = folder
			setText(editD, "출력: "+folder)
		}
	case ID_BTN_RUN:
		if len(currentFiles) == 0 {
			info("변환할 파일을 먼저 추가해 주세요.")
			return
		}
		pct, err := strconv.Atoi(strings.TrimSpace(getText(editA)))
		if err != nil || pct < 1 || pct > 800 {
			info("이미지 크기는 1~800 사이의 숫자로 입력해 주세요.")
			return
		}
		files := append([]string(nil), currentFiles...)
		out, format := currentFolder, strings.ToLower(comboText(comboMain))
		startBusy("파일 변환을 시작합니다...")
		for _, control := range conversionControls {
			procEnableWindow.Call(uintptr(control), 0)
		}
		go func() {
			results := convertFileBatch(files, out, format, pct, func(done, total int, name string) {
				postProgress(done * 100 / max(1, total))
				postStatus(fmt.Sprintf("파일 변환 중 · %d/%d · %s", done, total, name))
			})
			conversionMu.Lock()
			conversionMailbox = results
			conversionMu.Unlock()
			procPostMessageW.Call(uintptr(mainHWND), wmConversionDone, 0, 0)
		}()
	}
}

func finishFileConversion() {
	conversionMu.Lock()
	results := append([]conversionResult(nil), conversionMailbox...)
	conversionMailbox = nil
	conversionMu.Unlock()
	var lines []string
	succeeded := 0
	for _, result := range results {
		if result.Err != nil {
			lines = append(lines, "[실패] "+filepath.Base(result.Source), "  "+result.Err.Error(), "")
		} else {
			succeeded++
			lines = append(lines, "[완료] "+filepath.Base(result.Source), "  → "+result.Output)
			if result.Notice != "" {
				lines = append(lines, "  "+result.Notice)
			}
			lines = append(lines, "")
		}
	}
	setText(editMain, strings.Join(lines, "\r\n"))
	finishBusy()
	for _, control := range conversionControls {
		procEnableWindow.Call(uintptr(control), 1)
	}
	setStatus(fmt.Sprintf("변환 완료 · %d개 성공 / %d개 실패 · 결과 경로와 오류를 목록에서 확인하세요.", succeeded, len(results)-succeeded))
}

func convertFileBatch(files []string, outDir, format string, pct int, progress func(int, int, string)) []conversionResult {
	results := make([]conversionResult, 0, len(files))
	for i, source := range files {
		if progress != nil {
			progress(i, len(files), filepath.Base(source))
		}
		result := conversionResult{Source: source}
		result.Output, result.Err = convertOneFile(source, outDir, format, pct)
		if result.Err == nil && isShadowCubeProtectedPDF(result.Output) {
			result.Notice = "보안 프로그램으로 보호된 PDF입니다. 해당 보안 환경에서 열어 주세요."
		}
		results = append(results, result)
	}
	if progress != nil {
		progress(len(files), len(files), "완료")
	}
	return results
}

func convertOneFile(source, outDir, format string, pct int) (string, error) {
	kind := conversionInputKind(source)
	if kind == "" {
		return "", fmt.Errorf("지원하지 않는 입력 형식입니다: %s", filepath.Ext(source))
	}
	if format != "pdf" && format != "png" && format != "jpg" {
		return "", fmt.Errorf("지원하지 않는 출력 형식입니다: %s", format)
	}
	if kind != "image" && format != "pdf" {
		return "", fmt.Errorf("문서는 PDF로 변환할 수 있습니다. 출력 형식을 PDF로 선택해 주세요")
	}
	if pct < 1 || pct > 800 {
		return "", fmt.Errorf("이미지 크기는 1~800%% 범위여야 합니다")
	}
	source, err := filepath.Abs(source)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(source)
	if err != nil || !info.Mode().IsRegular() {
		return "", fmt.Errorf("입력 파일을 읽을 수 없습니다")
	}
	if outDir == "" {
		outDir = filepath.Dir(source)
	}
	outDir, err = filepath.Abs(outDir)
	if err != nil {
		return "", err
	}
	stageDir, err := os.MkdirTemp(outDir, ".jtsn-convert-")
	if err != nil {
		return "", fmt.Errorf("출력 폴더에 쓸 수 없습니다: %w", err)
	}
	defer os.RemoveAll(stageDir)
	stage := filepath.Join(stageDir, "converted."+format)
	if kind == "image" {
		err = convertImageFile(source, stage, format, pct)
	} else {
		err = officeFileToPDF(source, stage, kind)
	}
	if err != nil {
		return "", err
	}
	if err := validateConversionOutput(stage, format); err != nil {
		// Office may export through the organization's document-protection driver.
		// Preserve its protected result; never decrypt or strip its envelope.
		if kind == "image" || format != "pdf" || !isShadowCubeProtectedPDF(stage) {
			return "", err
		}
	}
	base := strings.TrimSuffix(filepath.Base(source), filepath.Ext(source))
	return publishConversionFile(stage, outDir, base, "."+format, source)
}

// MoveFile (without replacement) makes publication safe even if another process
// creates a file after we chose its name. Work is completed beside the output.
func publishConversionFile(stage, dir, base, ext, source string) (string, error) {
	for i := 0; i < 10000; i++ {
		name := base + ext
		if i > 0 {
			name = fmt.Sprintf("%s_converted_%02d%s", base, i, ext)
		}
		target := filepath.Join(dir, name)
		if strings.EqualFold(filepath.Clean(target), filepath.Clean(source)) {
			continue
		}
		from, err := syscall.UTF16PtrFromString(stage)
		if err != nil {
			return "", err
		}
		to, err := syscall.UTF16PtrFromString(target)
		if err != nil {
			return "", err
		}
		err = syscall.MoveFile(from, to)
		if err == nil {
			return target, nil
		}
		if errors.Is(err, syscall.ERROR_ALREADY_EXISTS) || errors.Is(err, syscall.ERROR_FILE_EXISTS) {
			continue
		}
		return "", fmt.Errorf("결과 파일 저장 실패: %w", err)
	}
	return "", fmt.Errorf("같은 이름의 파일이 너무 많습니다. 다른 출력 폴더를 선택해 주세요")
}

// This envelope was observed on successful Office exports in the test environment.
// Recognition is limited to Office-produced PDFs; arbitrary unknown formats fail.
func isShadowCubeProtectedPDF(path string) bool {
	const prefix = "DS3200807This document is protected by ShadowCube Tech. & Policies."
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() || st.Size() < 512 {
		return false
	}
	header := make([]byte, len(prefix))
	_, err = io.ReadFull(f, header)
	return err == nil && string(header) == prefix
}

func validateConversionOutput(path, format string) error {
	f, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("변환 결과가 생성되지 않았습니다: %w", err)
	}
	defer f.Close()
	if format == "pdf" {
		header := make([]byte, 5)
		if _, err := io.ReadFull(f, header); err != nil || string(header) != "%PDF-" {
			return fmt.Errorf("올바른 PDF 결과를 생성하지 못했습니다")
		}
		st, err := f.Stat()
		if err != nil || st.Size() < 50 {
			return fmt.Errorf("PDF 결과가 비어 있거나 손상되었습니다")
		}
	} else {
		if _, _, err := image.DecodeConfig(f); err != nil {
			return fmt.Errorf("이미지 결과를 확인하지 못했습니다: %w", err)
		}
	}
	return nil
}

func convertImageFile(source, output, format string, pct int) error {
	in, err := os.Open(source)
	if err != nil {
		return err
	}
	defer in.Close()
	cfg, _, err := image.DecodeConfig(in)
	if err != nil {
		return fmt.Errorf("이미지를 읽을 수 없습니다: %w", err)
	}
	// Refuse allocations that would otherwise terminate the whole GUI process.
	const maxPixels = int64(50000000)
	scaledW := max(1, cfg.Width*pct/100)
	scaledH := max(1, cfg.Height*pct/100)
	if int64(cfg.Width)*int64(cfg.Height) > maxPixels || int64(scaledW)*int64(scaledH) > maxPixels {
		return fmt.Errorf("변환 이미지가 너무 큽니다. 이미지 크기를 줄여 주세요 (최대 5천만 화소)")
	}
	if _, err = in.Seek(0, io.SeekStart); err != nil {
		return err
	}
	img, _, err := image.Decode(in)
	if err != nil {
		return err
	}
	if pct != 100 {
		img = fastResize(img, pct)
	}
	out, err := os.OpenFile(output, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	switch format {
	case "png":
		err = png.Encode(out, img)
	case "jpg":
		err = jpeg.Encode(out, flattenWhite(img), &jpeg.Options{Quality: 92})
	case "pdf":
		err = writeImagePDF(out, img)
	default:
		err = fmt.Errorf("지원하지 않는 이미지 출력 형식")
	}
	closeErr := out.Close()
	if err != nil {
		return err
	}
	return closeErr
}

// A single-page PDF with the original aspect ratio and a flattened JPEG stream.
func writeImagePDF(out io.Writer, img image.Image) error {
	var jpegData bytes.Buffer
	if err := jpeg.Encode(&jpegData, flattenWhite(img), &jpeg.Options{Quality: 92}); err != nil {
		return err
	}
	w, h := img.Bounds().Dx(), img.Bounds().Dy()
	scale := math.Min(1, 14000/(float64(max(w, h))*0.75))
	pw, ph := float64(w)*0.75*scale, float64(h)*0.75*scale
	content := fmt.Sprintf("q\n%.4f 0 0 %.4f 0 0 cm\n/Im0 Do\nQ\n", pw, ph)
	var pdf bytes.Buffer
	pdf.WriteString("%PDF-1.4\n%\xe2\xe3\xcf\xd3\n")
	offsets := []int{0}
	object := func(n int, body string) {
		offsets = append(offsets, pdf.Len())
		fmt.Fprintf(&pdf, "%d 0 obj\n%s\nendobj\n", n, body)
	}
	object(1, "<< /Type /Catalog /Pages 2 0 R >>")
	object(2, "<< /Type /Pages /Kids [3 0 R] /Count 1 >>")
	object(3, fmt.Sprintf("<< /Type /Page /Parent 2 0 R /MediaBox [0 0 %.4f %.4f] /Resources << /XObject << /Im0 4 0 R >> >> /Contents 5 0 R >>", pw, ph))
	offsets = append(offsets, pdf.Len())
	fmt.Fprintf(&pdf, "4 0 obj\n<< /Type /XObject /Subtype /Image /Width %d /Height %d /ColorSpace /DeviceRGB /BitsPerComponent 8 /Filter /DCTDecode /Length %d >>\nstream\n", w, h, jpegData.Len())
	pdf.Write(jpegData.Bytes())
	pdf.WriteString("\nendstream\nendobj\n")
	object(5, fmt.Sprintf("<< /Length %d >>\nstream\n%sendstream", len(content), content))
	xref := pdf.Len()
	fmt.Fprintf(&pdf, "xref\n0 6\n0000000000 65535 f \n")
	for _, offset := range offsets[1:] {
		fmt.Fprintf(&pdf, "%010d 00000 n \n", offset)
	}
	fmt.Fprintf(&pdf, "trailer\n<< /Size 6 /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", xref)
	_, err := out.Write(pdf.Bytes())
	return err
}

func officeFileToPDF(source, output, kind string) error {
	scriptDir, err := os.MkdirTemp("", "JTSN-Office-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(scriptDir)
	scriptPath := filepath.Join(scriptDir, "convert.ps1")
	manifestPath := filepath.Join(scriptDir, "operation.json")
	// Windows PowerShell reads non-ASCII source reliably with a UTF-8 BOM.
	script := append([]byte{0xef, 0xbb, 0xbf}, officeConversionScript...)
	if err = os.WriteFile(scriptPath, script, 0600); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "powershell.exe", "-NoLogo", "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-STA", "-File", scriptPath, "-InputPath", source, "-OutputPath", output, "-Kind", kind, "-ManifestPath", manifestPath)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000}
	data, err := cmd.CombinedOutput()
	if ctx.Err() != nil {
		cleanupErr := cleanupOfficeConversion(scriptPath, manifestPath)
		if cleanupErr != nil {
			return fmt.Errorf("문서 변환 시간이 초과되었습니다. 변환용 Office 작업 정리를 확인해 주세요: %v", cleanupErr)
		}
		return fmt.Errorf("문서 변환 시간이 초과되었습니다. Office의 파일 열기·암호 확인 창을 확인해 주세요")
	}
	if err != nil {
		cleanupErr := cleanupOfficeConversion(scriptPath, manifestPath)
		detail := strings.TrimSpace(string(data))
		runes := []rune(detail)
		if len(runes) > 1400 {
			detail = string(runes[:1400])
		}
		if cleanupErr != nil {
			detail += " / Office 작업 정리 확인 필요: " + cleanupErr.Error()
		}
		if detail == "" {
			detail = err.Error()
		}
		return fmt.Errorf("PDF 변환 실패: %s", detail)
	}
	return nil
}

func cleanupOfficeConversion(scriptPath, manifestPath string) error {
	if _, err := os.Stat(manifestPath); os.IsNotExist(err) {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "powershell.exe", "-NoLogo", "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-STA", "-File", scriptPath, "-Cleanup", "-ManifestPath", manifestPath)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000}
	output, err := cmd.CombinedOutput()
	if ctx.Err() != nil {
		return fmt.Errorf("정리 응답 시간 초과")
	}
	if err != nil {
		return fmt.Errorf("%s", strings.TrimSpace(string(output)))
	}
	return nil
}
