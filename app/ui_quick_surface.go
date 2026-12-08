//go:build windows

package main

import (
	"math"
	"syscall"
	"unsafe"
)

var procQuickUpdateLayeredWindow = user32.NewProc("UpdateLayeredWindow")
var procQuickCreateDIBSection = gdi32.NewProc("CreateDIBSection")
var procQuickGdiFlush = gdi32.NewProc("GdiFlush")

type quickBlend struct{ Op, Flags, Alpha, Format byte }
type quickSize struct{ X, Y int32 }

// quickRingCoverage gives the window a one-device-pixel antialiased silhouette.
// Unlike SetWindowRgn, the inner and outer edges retain partial alpha coverage.
func quickRingCoverage(x, y int, dpi uint32) byte {
	scale := float64(dpi) / 96
	cx := float64(quickOuterDiameter) * scale / 2
	d := math.Hypot(float64(x)+0.5-cx, float64(y)+0.5-cx)
	coverage := math.Min(float64(quickOuterRadius)*scale-d+0.5, d-float64(quickInnerRadius)*scale+0.5)
	if coverage <= 0 {
		return 0
	}
	if coverage >= 1 {
		return 255
	}
	return byte(math.Round(coverage * 255))
}

func presentQuickLauncher(hwnd syscall.Handle) bool {
	dpi := uiWindowDPI(hwnd)
	side := uiScale(quickOuterDiameter, dpi)
	screen, _, _ := procGetDC.Call(0)
	if screen == 0 {
		return false
	}
	defer procReleaseDC.Call(0, screen)
	dc, _, _ := procCreateCompatibleDC.Call(screen)
	if dc == 0 {
		return false
	}
	defer procDeleteDC.Call(dc)
	info := BITMAPINFO{BmiHeader: BITMAPINFOHEADER{BiSize: uint32(unsafe.Sizeof(BITMAPINFOHEADER{})), BiWidth: int32(side), BiHeight: -int32(side), BiPlanes: 1, BiBitCount: 32}}
	var bits uintptr
	bitmap, _, _ := procQuickCreateDIBSection.Call(screen, uintptr(unsafe.Pointer(&info)), DIB_RGB_COLORS, uintptr(unsafe.Pointer(&bits)), 0, 0)
	if bitmap == 0 || bits == 0 {
		return false
	}
	old, _, _ := procSelectObject.Call(dc, bitmap)
	defer func() { procSelectObject.Call(dc, old); procDeleteObject.Call(bitmap) }()
	restore := uiBeginPaintScale(syscall.Handle(dc), hwnd)
	drawQuickLauncherContent(syscall.Handle(dc))
	restore()
	procQuickGdiFlush.Call()
	pixels := unsafe.Slice((*byte)(winPtr(bits)), side*side*4)
	quickApplySurfaceAlpha(pixels, side, dpi)
	var rect RECT
	procGetWindowRect.Call(uintptr(hwnd), uintptr(unsafe.Pointer(&rect)))
	destination := POINT{rect.Left, rect.Top}
	source := POINT{}
	size := quickSize{int32(side), int32(side)}
	blend := quickBlend{Alpha: 255, Format: 1}
	ok, _, _ := procQuickUpdateLayeredWindow.Call(uintptr(hwnd), screen, uintptr(unsafe.Pointer(&destination)), uintptr(unsafe.Pointer(&size)), dc, uintptr(unsafe.Pointer(&source)), 0, uintptr(unsafe.Pointer(&blend)), 2)
	return ok != 0
}

// GDI draws opaque RGB; the layered window requires premultiplied BGRA. Apply
// coverage only after all icons and native text have been composited on the ring.
func quickApplySurfaceAlpha(pixels []byte, side int, dpi uint32) {
	for y := 0; y < side; y++ {
		for x := 0; x < side; x++ {
			i := (y*side + x) * 4
			a := uint32(quickRingCoverage(x, y, dpi))
			for c := 0; c < 3; c++ {
				pixels[i+c] = byte((uint32(pixels[i+c])*a + 127) / 255)
			}
			pixels[i+3] = byte(a)
		}
	}
}
