//go:build windows

package main

import (
	"fmt"
	"runtime"
	"syscall"
	"testing"
	"unsafe"
)

// These checks draw into an isolated memory bitmap, never a visible app window.
func uiTestCanvas(t *testing.T, width, height int32) (syscall.Handle, func(int, int) uintptr) {
	t.Helper()
	screen, _, _ := procGetDC.Call(0)
	if screen == 0 {
		t.Fatal("could not acquire a display-compatible DC")
	}
	defer procReleaseDC.Call(0, screen)
	dc, _, _ := procCreateCompatibleDC.Call(screen)
	if dc == 0 {
		t.Fatal("could not create memory DC")
	}
	info := BITMAPINFO{BmiHeader: BITMAPINFOHEADER{
		BiSize: uint32(unsafe.Sizeof(BITMAPINFOHEADER{})), BiWidth: width,
		BiHeight: -height, BiPlanes: 1, BiBitCount: 32,
	}}
	var bits uintptr
	bitmap, _, _ := gdi32.NewProc("CreateDIBSection").Call(screen, uintptr(unsafe.Pointer(&info)), 0, uintptr(unsafe.Pointer(&bits)), 0, 0)
	if bitmap == 0 {
		procDeleteDC.Call(dc)
		t.Fatal("could not allocate a test bitmap")
	}
	old, _, _ := procSelectObject.Call(dc, bitmap)
	t.Cleanup(func() {
		procSelectObject.Call(dc, old)
		procDeleteObject.Call(bitmap)
		procDeleteDC.Call(dc)
	})
	data := unsafe.Slice((*byte)(winPtr(bits)), int(width*height*4))
	uiFill(syscall.Handle(dc), RECT{0, 0, width, height}, rgb(255, 255, 255))
	return syscall.Handle(dc), func(x, y int) uintptr {
		gdi32.NewProc("GdiFlush").Call()
		i := (y*int(width) + x) * 4
		return rgb(data[i+2], data[i+1], data[i])
	}
}

func TestUISmoothShapesHaveAntialiasedBoundaries(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if !uiStartGDIPlus() {
		t.Fatal("GDI+ is unavailable")
	}
	shapes := map[string]func(syscall.Handle){
		"rounded rectangle": func(dc syscall.Handle) { drawSmoothRect(dc, RECT{12, 12, 60, 60}, 13, rgb(0, 0, 0), uiNoColor, 0) },
		"ellipse":           func(dc syscall.Handle) { drawSmoothEllipse(dc, RECT{12, 12, 60, 60}, rgb(0, 0, 0), uiNoColor, 0) },
		"polygon": func(dc syscall.Handle) {
			drawSmoothPolygon(dc, []POINT{{12, 14}, {59, 27}, {31, 59}}, rgb(0, 0, 0), uiNoColor, 0)
		},
		"line": func(dc syscall.Handle) { drawSmoothLine(dc, 12, 12, 60, 49, rgb(0, 0, 0), 2) },
	}
	for name, draw := range shapes {
		t.Run(name, func(t *testing.T) {
			dc, pixel := uiTestCanvas(t, 72, 72)
			draw(dc)
			partial, black := 0, 0
			for y := 8; y < 64; y++ {
				for x := 8; x < 64; x++ {
					color := pixel(x, y)
					if color == 0 {
						black++
					} else if color != rgb(255, 255, 255) {
						partial++
					}
				}
			}
			if black == 0 || partial < 12 {
				t.Fatalf("shape was missing or had hard edges: opaque=%d partially covered=%d", black, partial)
			}
			if pixel(0, 0) != rgb(255, 255, 255) {
				t.Fatal("drawing escaped its bounds")
			}
		})
	}
}

func TestUISmoothDrawingUsesDPIAndViewportWithoutChangingTextMapping(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	for _, dpi := range []uint32{96, 120, 144, 192} {
		t.Run(fmt.Sprint(dpi), func(t *testing.T) {
			dc, pixel := uiTestCanvas(t, 192, 192)
			restore := uiBeginPaintScaleAtDPI(dc, dpi)
			defer restore()
			procSetViewportOrgEx.Call(uintptr(dc), 11, 19, 0)
			before := POINT{40, 40}
			uiLPtoDP.Call(uintptr(dc), uintptr(unsafe.Pointer(&before)), 1)
			drawSmoothRect(dc, RECT{20, 20, 60, 60}, 8, uiAccentColor, uiNoColor, 0)
			after := POINT{40, 40}
			uiLPtoDP.Call(uintptr(dc), uintptr(unsafe.Pointer(&after)), 1)
			if after != before {
				t.Fatalf("drawing changed text mapping: before=%+v after=%+v", before, after)
			}
			if color := pixel(int(before.X), int(before.Y)); color != uiAccentColor {
				t.Fatalf("shape did not reach its DPI-mapped center: color=%06x at %+v", color, before)
			}
			outsideX := 11 + uiScale(65, dpi)
			if color := pixel(outsideX, int(before.Y)); color != rgb(255, 255, 255) {
				t.Fatalf("shape was scaled twice or offset incorrectly: color=%06x outside right edge", color)
			}
			insideX := 11 + uiScale(58, dpi)
			if color := pixel(insideX, int(before.Y)); color != uiAccentColor {
				t.Fatalf("shape used incorrect scale or viewport: color=%06x inside right edge", color)
			}
		})
	}
}

func TestUINotoSansKRSelectedForAllWeightsAndContainsKorean(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if loadEmbeddedFont() == 0 {
		t.Fatal("embedded Noto Sans KR registration failed")
	}
	dc, _ := uiTestCanvas(t, 32, 32)
	for _, weight := range []uintptr{400, 500, 600} {
		font := createFont(-17, weight, "Noto Sans KR")
		if font == 0 {
			t.Fatalf("could not create weight %d", weight)
		}
		old, _, _ := procSelectObject.Call(uintptr(dc), uintptr(font))
		var face [64]uint16
		gdi32.NewProc("GetTextFaceW").Call(uintptr(dc), uintptr(len(face)), uintptr(unsafe.Pointer(&face[0])))
		text := syscall.StringToUTF16("파일 형식 변환 즐겨찾기 중복 검색")
		glyphs := make([]uint16, len(text)-1)
		result, _, _ := gdi32.NewProc("GetGlyphIndicesW").Call(uintptr(dc), uintptr(unsafe.Pointer(&text[0])), uintptr(len(glyphs)), uintptr(unsafe.Pointer(&glyphs[0])), 1)
		procSelectObject.Call(uintptr(dc), old)
		procDeleteObject.Call(uintptr(font))
		if got := syscall.UTF16ToString(face[:]); got != "Noto Sans KR" {
			t.Errorf("weight %d selected %q instead of embedded Noto Sans KR", weight, got)
		}
		if uint32(result) == 0xffffffff {
			t.Fatalf("glyph lookup failed at weight %d", weight)
		}
		for i, glyph := range glyphs {
			if glyph == 0xffff {
				t.Errorf("weight %d lacks Korean UI character %q", weight, rune(text[i]))
			}
		}
	}
}
