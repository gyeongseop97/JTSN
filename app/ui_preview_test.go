//go:build windows

package main

import (
	"image"
	"image/png"
	"os"
	"path/filepath"
	"runtime"
	"syscall"
	"testing"
	"unsafe"
)

// Opt-in renderer artifact; uses the production GDI+/font functions without
// launching the app, reading user content, or driving the Windows desktop.
func TestUIComponentPreview(t *testing.T) {
	dir := os.Getenv("JTSN_UI_SNAPSHOT_DIR")
	if dir == "" {
		t.Skip("optional visual artifact")
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	for _, name := range []string{"Regular", "Medium", "SemiBold"} {
		data, err := os.ReadFile(filepath.Join("fonts", "NotoSansKR-"+name+".ttf"))
		if err != nil {
			t.Fatal(err)
		}
		var count uint32
		font, _, _ := procAddFontMemResourceEx.Call(uintptr(unsafe.Pointer(&data[0])), uintptr(len(data)), 0, uintptr(unsafe.Pointer(&count)))
		if font == 0 {
			t.Fatalf("font registration %s", name)
		}
		defer procRemoveFontMemResourceEx.Call(font)
	}
	initFonts()
	const width, height = 1100, 750
	screen, _, _ := procGetDC.Call(0)
	defer procReleaseDC.Call(0, screen)
	dc, _, _ := procCreateCompatibleDC.Call(screen)
	defer procDeleteDC.Call(dc)
	info := BITMAPINFO{BmiHeader: BITMAPINFOHEADER{BiSize: uint32(unsafe.Sizeof(BITMAPINFOHEADER{})), BiWidth: width, BiHeight: -height, BiPlanes: 1, BiBitCount: 32}}
	var bits uintptr
	bitmap, _, _ := procQuickCreateDIBSection.Call(screen, uintptr(unsafe.Pointer(&info)), 0, uintptr(unsafe.Pointer(&bits)), 0, 0)
	if bitmap == 0 {
		t.Fatal("DIB allocation")
	}
	old, _, _ := procSelectObject.Call(dc, bitmap)
	defer func() { procSelectObject.Call(dc, old); procDeleteObject.Call(bitmap) }()
	hdc := syscall.Handle(dc)
	uiFill(hdc, RECT{0, 0, width, height}, uiCanvasColor)
	drawSettingsText(hdc, "잡툴사니", RECT{40, 28, 1040, 76}, fontTitle, uiTextColor)
	drawSettingsText(hdc, "Noto Sans KR · 공통 컴포넌트 렌더링", RECT{40, 78, 1040, 106}, fontNormal, uiMutedColor)
	for i, id := range allLauncherTools() {
		x := int32(40 + (i%4)*258)
		y := int32(136 + (i/4)*132)
		drawSmoothRect(hdc, RECT{x, y, x + 238, y + 112}, 10, uiSurfaceColor, uiBorderColor, 1)
		drawToolBitmap(hdc, id, x+18, y+18, 40)
		drawSettingsText(hdc, toolName(id), RECT{x + 18, y + 64, x + 220, y + 96}, fontButton, uiTextColor)
	}
	drawSettingsText(hdc, "상태와 조작", RECT{40, 548, 1040, 578}, fontLauncherSection, uiTextColor)
	labels := []string{"기본 버튼", "마우스 오버", "선택한 도구", "실행하기"}
	fills := []uintptr{uiSurfaceColor, uiAccentSoftColor, uiAccentSoftColor, uiAccentColor}
	for i, label := range labels {
		x := int32(40 + i*258)
		text := uiTextColor
		if i == 3 {
			text = uiSurfaceColor
		}
		drawSmoothRect(hdc, RECT{x, 598, x + 238, 648}, 8, fills[i], uiBorderColor, 1)
		drawSettingsText(hdc, label, RECT{x + 20, 600, x + 218, 646}, fontButton, text)
	}
	drawSettingsText(hdc, "실제 그리기 코드에서 출력한 중간 미리보기 · 실행 창 캡처 아님", RECT{40, 686, 1050, 716}, fontSmall, uiMutedColor)
	procQuickGdiFlush.Call()
	data := unsafe.Slice((*byte)(winPtr(bits)), width*height*4)
	out := image.NewRGBA(image.Rect(0, 0, width, height))
	for i := 0; i < len(data); i += 4 {
		out.Pix[i], out.Pix[i+1], out.Pix[i+2], out.Pix[i+3] = data[i+2], data[i+1], data[i], 255
	}
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}
	f, err := os.Create(filepath.Join(dir, "ui-components-progress.png"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := png.Encode(f, out); err != nil {
		t.Fatal(err)
	}
}
