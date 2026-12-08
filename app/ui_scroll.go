//go:build windows

package main

import (
	"syscall"
	"unsafe"
)

type uiScrollInfo struct {
	Size, Mask      uint32
	Min, Max        int32
	Page            uint32
	Position, Track int32
}
type uiScrollState struct {
	chrome, x, y int
	pageW, pageH int
	maxX, maxY   int
}

var (
	uiScrollWindows              = map[syscall.Handle]uiScrollState{}
	uiViewportBusy               = map[syscall.Handle]bool{}
	uiPendingDesign              []RECT
	procUIShowScrollBar          = user32.NewProc("ShowScrollBar")
	procUISetScrollInfo          = user32.NewProc("SetScrollInfo")
	procUIGetScrollInfo          = user32.NewProc("GetScrollInfo")
	procUIGetSystemMetricsForDpi = user32.NewProc("GetSystemMetricsForDpi")
	procUIGetSystemMetrics       = user32.NewProc("GetSystemMetrics")
	procUIMonitorFromRect        = user32.NewProc("MonitorFromRect")
	procUICreateRectRgn          = gdi32.NewProc("CreateRectRgn")
)

func uiPushCreationDesign(style uint32, x, y, w, h int) func() {
	if style&WS_CHILD != 0 {
		return func() {}
	}
	uiDPIMu.Lock()
	uiPendingDesign = append(uiPendingDesign, RECT{int32(x), int32(y), int32(x + w), int32(y + h)})
	uiDPIMu.Unlock()
	return func() {
		uiDPIMu.Lock()
		uiPendingDesign = uiPendingDesign[:len(uiPendingDesign)-1]
		uiDPIMu.Unlock()
	}
}

// WM_CREATE runs before CreateWindowEx returns, so initial launcher layout needs
// the original design size before its top-level HWND has been tracked.
func uiInitCreatingWindow(hwnd syscall.Handle) {
	dpi := uiNativeWindowDPI(hwnd)
	uiDPIMu.Lock()
	defer uiDPIMu.Unlock()
	if len(uiPendingDesign) != 0 {
		uiLayouts[hwnd] = uiWindowLayout{rect: uiPendingDesign[len(uiPendingDesign)-1], dpi: dpi}
	}
}

func uiClampBounds(x, y, w, h int, work RECT) (int, int, int, int) {
	w = min(w, max(1, int(work.Right-work.Left)))
	h = min(h, max(1, int(work.Bottom-work.Top)))
	x = max(int(work.Left), min(x, int(work.Right)-w))
	y = max(int(work.Top), min(y, int(work.Bottom)-h))
	return x, y, w, h
}

func uiFitTopLevelBounds(x, y, w, h int) (int, int, int, int) {
	rect := RECT{int32(x), int32(y), int32(x + w), int32(y + h)}
	monitor, _, _ := procUIMonitorFromRect.Call(uintptr(unsafe.Pointer(&rect)), 2)
	info := MONITORINFO{CbSize: uint32(unsafe.Sizeof(MONITORINFO{}))}
	if monitor != 0 {
		if ok, _, _ := procGetMonitorInfoW.Call(monitor, uintptr(unsafe.Pointer(&info))); ok != 0 {
			return uiClampBounds(x, y, w, h, info.RcWork)
		}
	}
	return x, y, w, h
}

func uiEnableScrollWindow(hwnd syscall.Handle, chrome int) {
	uiDPIMu.Lock()
	uiScrollWindows[hwnd] = uiScrollState{chrome: chrome}
	uiDPIMu.Unlock()
	uiUpdateScrollViewport(hwnd)
}

func uiIsViewportUpdating(hwnd syscall.Handle) bool {
	uiDPIMu.RLock()
	defer uiDPIMu.RUnlock()
	return uiViewportBusy[hwnd]
}

func uiScrollOffset(hwnd syscall.Handle) (int, int) {
	uiDPIMu.RLock()
	state := uiScrollWindows[hwnd]
	uiDPIMu.RUnlock()
	return state.x, state.y
}

func uiContentRect(hwnd syscall.Handle) RECT {
	actual := uiClientRect(hwnd)
	uiDPIMu.RLock()
	layout := uiLayouts[hwnd]
	uiDPIMu.RUnlock()
	if !layout.child {
		actual.Right = int32(max(int(actual.Right), int(layout.rect.Right-layout.rect.Left)))
		actual.Bottom = int32(max(int(actual.Bottom), int(layout.rect.Bottom-layout.rect.Top)))
	}
	return actual
}

func uiContentMousePoint(hwnd syscall.Handle, lParam uintptr) (int32, int32) {
	x, y := uiMousePoint(hwnd, lParam)
	uiDPIMu.RLock()
	state := uiScrollWindows[hwnd]
	uiDPIMu.RUnlock()
	return x + int32(state.x), y + int32(state.y-state.chrome)
}

func uiBeginContentPaint(hdc, hwnd syscall.Handle) func() {
	restore := uiBeginPaintScale(hdc, hwnd)
	x, y := uiScrollOffset(hwnd)
	dpi := uiWindowDPI(hwnd)
	procSetViewportOrgEx.Call(uintptr(hdc), uintptr(uiScale(-x, dpi)), uintptr(uiScale(-y, dpi)), 0)
	return restore
}

func uiScrollMetrics(dpi uint32) (int, int) {
	if procUIGetSystemMetricsForDpi.Find() == nil {
		x, _, _ := procUIGetSystemMetricsForDpi.Call(2, uintptr(dpi))
		y, _, _ := procUIGetSystemMetricsForDpi.Call(3, uintptr(dpi))
		return int(x), int(y)
	}
	x, _, _ := procUIGetSystemMetrics.Call(2)
	y, _, _ := procUIGetSystemMetrics.Call(3)
	return int(x), int(y)
}

// Enabling one scrollbar reduces the other viewport dimension. Iterate until
// both requirements agree, rather than oscillating at fractional-DPI boundaries.
func uiRequiredScrollbars(viewW, viewH, contentW, contentH, barW, barH int) (bool, bool) {
	horizontal, vertical := false, false
	for i := 0; i < 3; i++ {
		w, h := viewW, viewH
		if vertical {
			w -= barW
		}
		if horizontal {
			h -= barH
		}
		horizontal = horizontal || contentW > w
		vertical = vertical || contentH > h
	}
	return horizontal, vertical
}

func uiUpdateScrollViewport(hwnd syscall.Handle) {
	uiDPIMu.Lock()
	state, enabled := uiScrollWindows[hwnd]
	if !enabled || uiViewportBusy[hwnd] {
		uiDPIMu.Unlock()
		return
	}
	uiViewportBusy[hwnd] = true
	layout := uiLayouts[hwnd]
	uiDPIMu.Unlock()
	defer func() { uiDPIMu.Lock(); delete(uiViewportBusy, hwnd); uiDPIMu.Unlock() }()
	dpi := uiWindowDPI(hwnd)
	procUIShowScrollBar.Call(uintptr(hwnd), 3, 0) // SB_BOTH
	var device RECT
	procGetClientRect.Call(uintptr(hwnd), uintptr(unsafe.Pointer(&device)))
	barW, barH := uiScrollMetrics(dpi)
	designW := int(layout.rect.Right - layout.rect.Left)
	designH := int(layout.rect.Bottom - layout.rect.Top)
	horizontal, vertical := uiRequiredScrollbars(int(device.Right), int(device.Bottom)-uiScale(state.chrome, dpi),
		uiScale(designW, dpi), uiScale(max(0, designH-state.chrome), dpi), barW, barH)
	if horizontal {
		procUIShowScrollBar.Call(uintptr(hwnd), 0, 1)
	}
	if vertical {
		procUIShowScrollBar.Call(uintptr(hwnd), 1, 1)
	}
	procGetClientRect.Call(uintptr(hwnd), uintptr(unsafe.Pointer(&device)))
	// Floor the visible page: rounding up can leave the final control edge
	// permanently clipped by one native pixel at fractional monitor scales.
	state.pageW = max(1, int(device.Right)*int(uiBaseDPI)/int(dpi))
	state.pageH = max(1, int(device.Bottom)*int(uiBaseDPI)/int(dpi)-state.chrome)
	state.maxX = max(0, designW-state.pageW)
	state.maxY = max(0, designH-state.chrome-state.pageH)
	state.x = max(0, min(state.x, state.maxX))
	state.y = max(0, min(state.y, state.maxY))
	uiDPIMu.Lock()
	uiScrollWindows[hwnd] = state
	uiDPIMu.Unlock()
	uiSetScrollPositions(hwnd, state)
	uiApplyViewportChildren(hwnd)
	procInvalidateRect.Call(uintptr(hwnd), 0, 1)
}

func uiSetScrollPositions(hwnd syscall.Handle, state uiScrollState) {
	h := uiScrollInfo{Size: uint32(unsafe.Sizeof(uiScrollInfo{})), Mask: 7, Max: int32(state.pageW + state.maxX - 1), Page: uint32(state.pageW), Position: int32(state.x)}
	v := uiScrollInfo{Size: uint32(unsafe.Sizeof(uiScrollInfo{})), Mask: 7, Max: int32(state.pageH + state.maxY - 1), Page: uint32(state.pageH), Position: int32(state.y)}
	procUISetScrollInfo.Call(uintptr(hwnd), 0, uintptr(unsafe.Pointer(&h)), 1)
	procUISetScrollInfo.Call(uintptr(hwnd), 1, uintptr(unsafe.Pointer(&v)), 1)
}

func uiSetScrollOffset(hwnd syscall.Handle, x, y int) {
	uiDPIMu.Lock()
	state, ok := uiScrollWindows[hwnd]
	if !ok {
		uiDPIMu.Unlock()
		return
	}
	state.x = max(0, min(x, state.maxX))
	state.y = max(0, min(y, state.maxY))
	uiScrollWindows[hwnd] = state
	uiDPIMu.Unlock()
	uiSetScrollPositions(hwnd, state)
	uiApplyViewportChildren(hwnd)
	procInvalidateRect.Call(uintptr(hwnd), 0, 1)
}

func uiApplyViewportChildren(hwnd syscall.Handle) {
	var children []syscall.Handle
	uiDPIMu.RLock()
	for child, layout := range uiLayouts {
		if layout.child && layout.parent == hwnd {
			children = append(children, child)
		}
	}
	uiDPIMu.RUnlock()
	for _, child := range children {
		uiApplyChildViewport(child)
	}
}

func uiScrolledChildRect(logical RECT, dpi uint32, state uiScrollState, client RECT) (RECT, RECT) {
	logical.Left -= int32(state.x)
	logical.Right -= int32(state.x)
	logical.Top -= int32(state.y)
	logical.Bottom -= int32(state.y)
	device := uiScaleRect(logical, dpi)
	width, height := device.Right-device.Left, device.Bottom-device.Top
	clip := RECT{
		Left: int32(max(0, -int(device.Left))), Top: int32(max(0, uiScale(state.chrome, dpi)-int(device.Top))),
		Right: int32(min(int(width), int(client.Right-device.Left))), Bottom: int32(min(int(height), int(client.Bottom-device.Top))),
	}
	if clip.Right < clip.Left || clip.Bottom < clip.Top {
		clip = RECT{}
	}
	return device, clip
}

// Clip native child HWNDs to the content viewport. Merely moving them would let
// an edit/list/button cover the fixed custom title bar while scrolling.
func uiApplyChildViewport(hwnd syscall.Handle) {
	uiDPIMu.RLock()
	layout, known := uiLayouts[hwnd]
	state, enabled := uiScrollWindows[layout.parent]
	uiDPIMu.RUnlock()
	if !known || !layout.child || !enabled {
		return
	}
	var client RECT
	procGetClientRect.Call(uintptr(layout.parent), uintptr(unsafe.Pointer(&client)))
	device, clip := uiScrolledChildRect(layout.rect, uiWindowDPI(layout.parent), state, client)
	procSetWindowPos.Call(uintptr(hwnd), 0, uintptr(device.Left), uintptr(device.Top),
		uintptr(device.Right-device.Left), uintptr(device.Bottom-device.Top), SWP_NOZORDER|0x0010)
	full := RECT{Right: device.Right - device.Left, Bottom: device.Bottom - device.Top}
	if clip == full {
		procSetWindowRgn.Call(uintptr(hwnd), 0, 1)
		return
	}
	region, _, _ := procUICreateRectRgn.Call(uintptr(clip.Left), uintptr(clip.Top), uintptr(clip.Right), uintptr(clip.Bottom))
	if region != 0 {
		if ok, _, _ := procSetWindowRgn.Call(uintptr(hwnd), region, 1); ok == 0 {
			procDeleteObject.Call(region)
		}
	}
}

func uiRevealFocusedChild(hwnd syscall.Handle) {
	uiDPIMu.RLock()
	layout := uiLayouts[hwnd]
	state, ok := uiScrollWindows[layout.parent]
	uiDPIMu.RUnlock()
	if !ok || uiIsViewportUpdating(layout.parent) {
		return
	}
	x, y := state.x, state.y
	// COMBOBOX layout height includes its closed dropdown; reveal only the
	// currently displayed native control, and align oversized inputs at start.
	visible := layout.rect
	var native RECT
	if ok, _, _ := procGetWindowRect.Call(uintptr(hwnd), uintptr(unsafe.Pointer(&native))); ok != 0 {
		dpi := uiWindowDPI(hwnd)
		visible.Right = int32(min(int(visible.Right), int(visible.Left)+uiUnscale(int(native.Right-native.Left), dpi)))
		visible.Bottom = int32(min(int(visible.Bottom), int(visible.Top)+uiUnscale(int(native.Bottom-native.Top), dpi)))
	}
	if int(visible.Left) < x {
		x = int(visible.Left)
	}
	if int(visible.Right) > x+state.pageW {
		x = min(int(visible.Left), int(visible.Right)-state.pageW)
	}
	top, bottom := int(visible.Top)-state.chrome, int(visible.Bottom)-state.chrome
	if top < y {
		y = top
	}
	if bottom > y+state.pageH {
		y = min(top, bottom-state.pageH)
	}
	if x != state.x || y != state.y {
		uiSetScrollOffset(layout.parent, x, y)
	}
}

func uiScrollWindowMessage(hwnd syscall.Handle, msg uint32, wParam, lParam uintptr) (bool, uintptr) {
	uiDPIMu.RLock()
	state, enabled := uiScrollWindows[hwnd]
	uiDPIMu.RUnlock()
	if !enabled {
		return false, 0
	}
	switch msg {
	case WM_NCHITTEST:
		// Our custom caption handler must not hide the native scrollbar hit areas.
		result, _, _ := procDefWindowProcW.Call(uintptr(hwnd), uintptr(msg), wParam, lParam)
		if result == 6 || result == 7 {
			return true, result
		}
	case 0x0114, 0x0115: // WM_HSCROLL / WM_VSCROLL
		if lParam != 0 {
			return false, 0
		}
		vertical := msg == 0x0115
		value, page, maximum := state.x, state.pageW, state.maxX
		bar := uintptr(0)
		if vertical {
			value, page, maximum = state.y, state.pageH, state.maxY
			bar = 1
		}
		switch uint16(wParam & 0xffff) {
		case 0:
			value -= 24
		case 1:
			value += 24
		case 2:
			value -= max(24, page-24)
		case 3:
			value += max(24, page-24)
		case 4, 5:
			info := uiScrollInfo{Size: uint32(unsafe.Sizeof(uiScrollInfo{})), Mask: 0x10}
			procUIGetScrollInfo.Call(uintptr(hwnd), bar, uintptr(unsafe.Pointer(&info)))
			value = int(info.Track)
		case 6:
			value = 0
		case 7:
			value = maximum
		default:
			return true, 0
		}
		if vertical {
			uiSetScrollOffset(hwnd, state.x, value)
		} else {
			uiSetScrollOffset(hwnd, value, state.y)
		}
		return true, 0
	case WM_MOUSEWHEEL:
		delta := int(int16((wParam >> 16) & 0xffff))
		if delta == 0 {
			return false, 0
		}
		step := -delta * 48 / 120
		if step == 0 {
			if delta > 0 {
				step = -1
			} else {
				step = 1
			}
		}
		if wParam&4 != 0 && state.maxX > 0 {
			uiSetScrollOffset(hwnd, state.x+step, state.y)
			return true, 0
		}
		if state.maxY > 0 {
			uiSetScrollOffset(hwnd, state.x, state.y+step)
			return true, 0
		}
		if state.maxX > 0 {
			uiSetScrollOffset(hwnd, state.x+step, state.y)
			return true, 0
		}
	}
	return false, 0
}

func uiResizeWindowToDesign(hwnd syscall.Handle, width, height int) {
	var rect RECT
	procGetWindowRect.Call(uintptr(hwnd), uintptr(unsafe.Pointer(&rect)))
	dpi := uiWindowDPI(hwnd)
	x, y, w, h := uiFitTopLevelBounds(int(rect.Left), int(rect.Top), uiScale(width, dpi), uiScale(height, dpi))
	procSetWindowPos.Call(uintptr(hwnd), 0, uintptr(x), uintptr(y), uintptr(w), uintptr(h), SWP_NOZORDER|0x0010)
	uiUpdateScrollViewport(hwnd)
}
