//go:build windows

package main

import (
	"runtime"
	"syscall"
	"testing"
	"unsafe"
)

func TestSmallWorkAreaKeepsEveryModeReachableAtHighDPI(t *testing.T) {
	work := RECT{-1920, 0, 0, 1040}
	modes := []struct {
		name string
		w, h int
	}{
		{"normal", 1160, 802}, {"compact", 660, 732}, {"mini", 430, 832}, {"tool", 1040, 842},
	}
	for _, dpi := range []uint32{96, 120, 144, 192, 240} {
		for _, mode := range modes {
			x, y, w, h := uiClampBounds(-1700, 80, uiScale(mode.w, dpi), uiScale(mode.h, dpi), work)
			if x < int(work.Left) || y < int(work.Top) || x+w > int(work.Right) || y+h > int(work.Bottom) {
				t.Fatalf("%s at %d DPI escapes monitor: %d %d %d %d", mode.name, dpi, x, y, w, h)
			}
			bar := uiScale(17, dpi)
			hs, vs := uiRequiredScrollbars(w, h-uiScale(42, dpi), uiScale(mode.w, dpi), uiScale(mode.h-42, dpi), bar, bar)
			pageW, pageH := w, h
			if hs {
				pageH -= bar
			}
			if vs {
				pageW -= bar
			}
			state := uiScrollState{chrome: 42, x: max(0, mode.w-pageW*96/int(dpi)), y: max(0, mode.h-pageH*96/int(dpi))}
			// A bottom-right action remains wholly reachable, including its
			// border, even when the physical work area is smaller than its UI.
			button := RECT{int32(mode.w - 144), int32(mode.h - 62), int32(mode.w - 24), int32(mode.h - 22)}
			device, clip := uiScrolledChildRect(button, dpi, state, RECT{Right: int32(pageW), Bottom: int32(pageH)})
			if clip != (RECT{Right: device.Right - device.Left, Bottom: device.Bottom - device.Top}) {
				t.Fatalf("%s at %d DPI cannot reveal final action: device=%+v clip=%+v", mode.name, dpi, device, clip)
			}
		}
	}
}

func TestScrollbarDependencyAndNoOverflow(t *testing.T) {
	for _, tc := range []struct {
		w, h, cw, ch         int
		horizontal, vertical bool
	}{
		{640, 480, 640, 480, false, false},
		{640, 480, 641, 480, true, true}, // horizontal bar itself requires vertical
		{640, 480, 640, 481, true, true},
		{640, 480, 600, 800, false, true},
		{640, 480, 800, 400, true, false},
	} {
		h, v := uiRequiredScrollbars(tc.w, tc.h, tc.cw, tc.ch, 17, 17)
		if h != tc.horizontal || v != tc.vertical {
			t.Fatalf("%+v: got %v,%v", tc, h, v)
		}
	}
}

func TestScrollingClipsChildrenBelowFixedChrome(t *testing.T) {
	for _, dpi := range []uint32{120, 144, 192} {
		state := uiScrollState{chrome: 42, x: 30, y: 80}
		device, clip := uiScrolledChildRect(RECT{20, 100, 220, 140}, dpi, state, uiScaleRect(RECT{Right: 300, Bottom: 240}, dpi))
		if device.Left+clip.Left < 0 || device.Top+clip.Top < int32(uiScale(42, dpi)) {
			t.Fatalf("native child can cover chrome: %+v %+v", device, clip)
		}
		if clip.Bottom <= clip.Top {
			t.Fatal("partially visible child was completely hidden")
		}
		_, outside := uiScrolledChildRect(RECT{20, 44, 220, 64}, dpi, state, uiScaleRect(RECT{Right: 300, Bottom: 240}, dpi))
		if outside != (RECT{}) {
			t.Fatalf("offscreen control still receives clicks over chrome: %+v", outside)
		}
	}
}

func TestNativeViewportPreservesEditAndFocusAcrossScrollAndDPI(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	inst, _, _ := procGetModuleHandleW.Call(0)
	top, _, _ := procCreateWindowExW.Call(0, uintptr(unsafe.Pointer(p16("STATIC"))), 0, WS_POPUP, 0, 0, 360, 280, 0, 0, inst, 0)
	if top == 0 {
		t.Fatal("hidden top window failed")
	}
	defer procDestroyWindow.Call(top)
	hwnd := syscall.Handle(top)
	uiTrackWindow(hwnd, 0, WS_POPUP, 0, 0, 640, 520)
	uiEnableScrollWindow(hwnd, 42)
	edit := createWindow(0, "EDIT", "unchanged input", WS_CHILD|ES_AUTOHSCROLL, 400, 450, 100, 34, hwnd, 0)
	if edit == 0 {
		t.Fatal("hidden input failed")
	}
	procSendMessageW.Call(uintptr(edit), 0x00b1, 2, 8)
	original := RECT{400, 450, 500, 484}
	for _, dpi := range []uint32{144, 192, 120, 96} {
		uiHandleDPIChange(hwnd, uintptr(dpi), 0)
		uiSetScrollOffset(hwnd, 0, 0)
		// Keyboard navigation reveals a hidden input without rebuilding it.
		uiRevealFocusedChild(edit)
		uiDPIMu.RLock()
		state := uiScrollWindows[hwnd]
		logical := uiLayouts[edit].rect
		uiDPIMu.RUnlock()
		if logical != original {
			t.Fatalf("scroll/DPI changed original logical geometry: %+v", logical)
		}
		if state.x <= 0 || state.y <= 0 {
			t.Fatalf("focus did not reveal the input: %+v", state)
		}
		var client RECT
		procGetClientRect.Call(top, uintptr(unsafe.Pointer(&client)))
		device, clip := uiScrolledChildRect(original, dpi, state, client)
		if clip != (RECT{Right: device.Right - device.Left, Bottom: device.Bottom - device.Top}) {
			t.Fatalf("focused input remains clipped at %d DPI: %+v %+v", dpi, device, clip)
		}
		if getText(edit) != "unchanged input" {
			t.Fatal("scroll/DPI replaced user input")
		}
		var start, end uint32
		procSendMessageW.Call(uintptr(edit), 0x00b0, uintptr(unsafe.Pointer(&start)), uintptr(unsafe.Pointer(&end)))
		if start != 2 || end != 8 {
			t.Fatalf("scroll/DPI reset text selection: %d..%d", start, end)
		}
		// Custom PDF hit testing and native child position use one transform.
		point := POINT{X: int32(uiScale(420-state.x, dpi)), Y: int32(uiScale(465-state.y, dpi))}
		packed := uintptr(uint32(uint16(point.X)) | uint32(uint16(point.Y))<<16)
		px, py := uiContentMousePoint(hwnd, packed)
		if px != 420 || py != 423 {
			t.Fatalf("canvas hit test differs from displayed input: %d,%d", px, py)
		}
	}
}
