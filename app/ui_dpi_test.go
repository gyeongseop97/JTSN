//go:build windows

package main

import (
	"runtime"
	"syscall"
	"testing"
	"unsafe"
)

func TestDPIScalingPreservesSharedEdgesAndNegativeCoordinates(t *testing.T) {
	for _, dpi := range []uint32{96, 120, 144, 168, 192, 240} {
		left := uiScaleRect(RECT{1, -73, 102, 39}, dpi)
		right := uiScaleRect(RECT{102, -73, 203, 39}, dpi)
		if left.Right != right.Left {
			t.Fatalf("%d DPI opened a gap between adjacent controls", dpi)
		}
		for _, value := range []int{-1920, -120, -17, -1, 0, 1, 17, 120, 1920} {
			if got := uiUnscale(uiScale(value, dpi), dpi); got != value {
				t.Fatalf("%d DPI drifted %d to %d", dpi, value, got)
			}
		}
	}
	if uiScale(-17, 144) != -26 || uiScale(17, 144) != 26 {
		t.Fatal("font heights must round symmetrically")
	}
}

func TestDPIPaintUsesNativeResolutionMappingAndRestoresDC(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	rawDC, _, _ := procCreateCompatibleDC.Call(0)
	if rawDC == 0 {
		t.Fatal("could not create test DC")
	}
	defer procDeleteDC.Call(rawDC)
	procSetViewportOrgEx.Call(rawDC, 9, 11, 0)
	restore := uiBeginPaintScaleAtDPI(syscall.Handle(rawDC), 144)
	point := POINT{X: 128, Y: 116}
	procLPtoDP := gdi32.NewProc("LPtoDP")
	procLPtoDP.Call(rawDC, uintptr(unsafe.Pointer(&point)), 1)
	if point != (POINT{X: 192, Y: 174}) {
		t.Fatalf("logical paths were not mapped to native pixels: %+v", point)
	}
	restore()
	point = POINT{X: 128, Y: 116}
	procLPtoDP.Call(rawDC, uintptr(unsafe.Pointer(&point)), 1)
	if point != (POINT{X: 137, Y: 127}) {
		t.Fatalf("final presentation would inherit paint transforms: %+v", point)
	}
}

func TestDPINativeFontIsScaledOnceFromLogicalFont(t *testing.T) {
	base := createFont(-17, 400, "Arial")
	if base == 0 {
		t.Fatal("could not create test font")
	}
	defer procDeleteObject.Call(uintptr(base))
	scaled := uiFontAtDPI(base, 144)
	if scaled == base {
		t.Fatal("native control did not get a DPI-specific font")
	}
	var logical, native uiFontDescription
	procUIGetObjectW.Call(uintptr(base), unsafe.Sizeof(logical), uintptr(unsafe.Pointer(&logical)))
	procUIGetObjectW.Call(uintptr(scaled), unsafe.Sizeof(native), uintptr(unsafe.Pointer(&native)))
	if logical.Height != -17 || native.Height != -26 || native.Quality != 6 {
		t.Fatalf("logical/native fonts: %+v / %+v", logical, native)
	}
	if uiFontAtDPI(base, 144) != scaled {
		t.Fatal("DPI font clones should be shared, not allocated for each repaint")
	}
	// Remove this test's cache entry before releasing the base handle, which GDI
	// can recycle for another font later in the same test process.
	uiDPIMu.Lock()
	delete(uiFontCache, uiFontKey{base: base, dpi: 144})
	uiDPIMu.Unlock()
	procDeleteObject.Call(uintptr(scaled))
}

func TestDPIChangeKeepsNativeEditTextSelectionAndLogicalLayout(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	hInst, _, _ := procGetModuleHandleW.Call(0)
	top, _, _ := procCreateWindowExW.Call(0, uintptr(unsafe.Pointer(p16("STATIC"))), 0,
		WS_POPUP, 0, 0, 640, 480, 0, 0, hInst, 0)
	if top == 0 {
		t.Fatal("could not create hidden test window")
	}
	hwnd := syscall.Handle(top)
	defer procDestroyWindow.Call(top)
	uiTrackWindow(hwnd, 0, WS_POPUP, 0, 0, 640, 480)
	dpi := uiWindowDPI(hwnd)
	expectedBase := RECT{13, 27, 216, 61}
	device := uiScaleRect(expectedBase, dpi)
	child, _, _ := procCreateWindowExW.Call(0, uintptr(unsafe.Pointer(p16("EDIT"))), 0,
		WS_CHILD|ES_AUTOHSCROLL, uintptr(device.Left), uintptr(device.Top),
		uintptr(device.Right-device.Left), uintptr(device.Bottom-device.Top), top, 0, hInst, 0)
	if child == 0 {
		t.Fatal("could not create hidden test edit")
	}
	edit := syscall.Handle(child)
	uiTrackWindow(edit, hwnd, WS_CHILD, 13, 27, 203, 34)
	setText(edit, "user text stays here")
	const emSetSel, emGetSel = 0x00b1, 0x00b0
	procSendMessageW.Call(child, emSetSel, 5, 9)

	for _, newDPI := range []uint32{144, 192, 120, 96, 144} {
		suggested := RECT{Left: -900, Top: 50, Right: -900 + int32(uiScale(640, newDPI)), Bottom: 50 + int32(uiScale(480, newDPI))}
		uiHandleDPIChange(hwnd, uintptr(newDPI)|uintptr(newDPI)<<16, uintptr(unsafe.Pointer(&suggested)))
		var actual RECT
		procGetClientRect.Call(child, uintptr(unsafe.Pointer(&actual)))
		expected := uiScaleRect(expectedBase, newDPI)
		if actual.Right != expected.Right-expected.Left || actual.Bottom != expected.Bottom-expected.Top {
			t.Fatalf("%d DPI resized edit to %+v, expected %+v", newDPI, actual, expected)
		}
		if getText(edit) != "user text stays here" {
			t.Fatal("monitor change discarded the user's text")
		}
		var selectionStart, selectionEnd uint32
		procSendMessageW.Call(child, emGetSel, uintptr(unsafe.Pointer(&selectionStart)), uintptr(unsafe.Pointer(&selectionEnd)))
		if selectionStart != 5 || selectionEnd != 9 {
			t.Fatalf("monitor change discarded text selection: %d..%d", selectionStart, selectionEnd)
		}
		uiDPIMu.RLock()
		stored := uiLayouts[edit].rect
		uiDPIMu.RUnlock()
		if stored != expectedBase {
			t.Fatalf("DPI transition accumulated rounding into logical layout: %+v", stored)
		}
	}
}

func TestLauncherRebuildDropsDestroyedButtonDPIState(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	inst, _, _ := procGetModuleHandleW.Call(0)
	top, _, _ := procCreateWindowExW.Call(0, uintptr(unsafe.Pointer(p16("STATIC"))), 0, WS_POPUP, 0, 0, 400, 300, 0, 0, inst, 0)
	if top == 0 {
		t.Fatal("hidden parent failed")
	}
	defer procDestroyWindow.Call(top)
	hwnd := syscall.Handle(top)
	uiTrackWindow(hwnd, 0, WS_POPUP, 0, 0, 400, 300)
	button := createOwnerButton(hwnd, "hidden test", 20, 70, 150, 40, 42, BTN_PRIMARY)
	if button == 0 {
		t.Fatal("hidden button failed")
	}
	previous := launcherControls
	launcherControls = []syscall.Handle{button}
	defer func() { launcherControls = previous }()
	clearLauncherControls()
	uiDPIMu.RLock()
	_, tracked := uiLayouts[button]
	uiDPIMu.RUnlock()
	if tracked {
		t.Fatal("destroyed button can be moved by a later DPI or scroll update")
	}
	if _, known := buttonOldProcs[button]; known {
		t.Fatal("destroyed button retains its old subclass pointer")
	}
}
