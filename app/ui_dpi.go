//go:build windows

package main

import (
	"sync"
	"syscall"
	"unsafe"
)

// Application layouts use 96-DPI logical units. Screen positions and Win32
// window/control rectangles use device pixels. Only this boundary scales them;
// text and vector paths are rasterized directly into a native-resolution DC.
const uiBaseDPI uint32 = 96

type uiFontKey struct {
	base syscall.Handle
	dpi  uint32
}
type uiFontDescription struct {
	Height, Width, Escapement, Orientation, Weight int32
	Italic, Underline, StrikeOut, CharSet          byte
	OutPrecision, ClipPrecision, Quality, Family   byte
	Face                                           [32]uint16
}
type uiMargins struct{ left, right int }
type uiWindowLayout struct {
	parent  syscall.Handle
	child   bool
	rect    RECT // Logical client coordinates, including the main chrome offset.
	dpi     uint32
	font    syscall.Handle // Original logical font, never its scaled clone.
	margins *uiMargins
	columns map[int]int
}

var (
	uiDPIMu       sync.RWMutex
	uiLayouts     = map[syscall.Handle]uiWindowLayout{}
	uiFontCache   = map[uiFontKey]syscall.Handle{}
	uiDPIChanging = map[syscall.Handle]bool{}
	uiSubclass    uintptr

	uiShcore                   = syscall.NewLazyDLL("shcore.dll")
	procUIGetDpiForWindow      = user32.NewProc("GetDpiForWindow")
	procUIGetDpiForSystem      = user32.NewProc("GetDpiForSystem")
	procUIGetDpiForMonitor     = uiShcore.NewProc("GetDpiForMonitor")
	procUIMonitorFromPoint     = user32.NewProc("MonitorFromPoint")
	procUIGetAncestor          = user32.NewProc("GetAncestor")
	procUIIsChild              = user32.NewProc("IsChild")
	procUIIsWindow             = user32.NewProc("IsWindow")
	procUISetWindowSubclass    = comctl32.NewProc("SetWindowSubclass")
	procUIRemoveWindowSubclass = comctl32.NewProc("RemoveWindowSubclass")
	procUIDefSubclassProc      = comctl32.NewProc("DefSubclassProc")
	procUISaveDC               = gdi32.NewProc("SaveDC")
	procUIRestoreDC            = gdi32.NewProc("RestoreDC")
	procUISetMapMode           = gdi32.NewProc("SetMapMode")
	procUISetWindowExtEx       = gdi32.NewProc("SetWindowExtEx")
	procUISetViewportExtEx     = gdi32.NewProc("SetViewportExtEx")
	procUISetWindowOrgEx       = gdi32.NewProc("SetWindowOrgEx")
	procUIGetObjectW           = gdi32.NewProc("GetObjectW")
	procUICreateFontIndirectW  = gdi32.NewProc("CreateFontIndirectW")
)

func uiValidDPI(dpi uint32) uint32 {
	if dpi == 0 {
		return uiBaseDPI
	}
	return dpi
}

func uiMulDiv(value int, numerator, denominator uint32) int {
	denominator = uiValidDPI(denominator)
	n := int64(value) * int64(numerator)
	half := int64(denominator) / 2
	if n < 0 {
		return int((n - half) / int64(denominator))
	}
	return int((n + half) / int64(denominator))
}

func uiScale(value int, dpi uint32) int {
	return uiMulDiv(value, uiValidDPI(dpi), uiBaseDPI)
}

func uiUnscale(value int, dpi uint32) int {
	return uiMulDiv(value, uiBaseDPI, uiValidDPI(dpi))
}

func uiScaleRect(rect RECT, dpi uint32) RECT {
	// Scale edges, not x and width separately: adjacent fractional-DPI controls
	// must share exactly the same device-pixel edge.
	return RECT{
		Left: int32(uiScale(int(rect.Left), dpi)), Top: int32(uiScale(int(rect.Top), dpi)),
		Right: int32(uiScale(int(rect.Right), dpi)), Bottom: int32(uiScale(int(rect.Bottom), dpi)),
	}
}

func uiLogicalRect(rect RECT, dpi uint32) RECT {
	return RECT{
		Left: int32(uiUnscale(int(rect.Left), dpi)), Top: int32(uiUnscale(int(rect.Top), dpi)),
		Right: int32(uiUnscale(int(rect.Right), dpi)), Bottom: int32(uiUnscale(int(rect.Bottom), dpi)),
	}
}

func uiNativeWindowDPI(hwnd syscall.Handle) uint32 {
	if hwnd != 0 && procUIGetDpiForWindow.Find() == nil {
		if dpi, _, _ := procUIGetDpiForWindow.Call(uintptr(hwnd)); dpi != 0 {
			return uint32(dpi)
		}
	}
	if procUIGetDpiForSystem.Find() == nil {
		if dpi, _, _ := procUIGetDpiForSystem.Call(); dpi != 0 {
			return uint32(dpi)
		}
	}
	return uiBaseDPI
}

func uiWindowDPI(hwnd syscall.Handle) uint32 {
	if hwnd == 0 {
		return uiNativeWindowDPI(0)
	}
	root, _, _ := procUIGetAncestor.Call(uintptr(hwnd), 2) // GA_ROOT; owners are not parents.
	if root == 0 {
		root = uintptr(hwnd)
	}
	uiDPIMu.RLock()
	layout, known := uiLayouts[syscall.Handle(root)]
	uiDPIMu.RUnlock()
	if known && layout.dpi != 0 {
		return layout.dpi
	}
	return uiNativeWindowDPI(hwnd)
}

func uiDPIForPoint(x, y int) uint32 {
	// POINT is passed by value as two signed 32-bit coordinates on Windows x64.
	packed := uint64(uint32(int32(x))) | uint64(uint32(int32(y)))<<32
	monitor, _, _ := procUIMonitorFromPoint.Call(uintptr(packed), 2)
	if monitor != 0 && procUIGetDpiForMonitor.Find() == nil {
		var xdpi, ydpi uint32
		if result, _, _ := procUIGetDpiForMonitor.Call(monitor, 0, uintptr(unsafe.Pointer(&xdpi)), uintptr(unsafe.Pointer(&ydpi))); result == 0 && xdpi != 0 {
			return xdpi
		}
	}
	return uiNativeWindowDPI(0)
}

// Top-level x/y are always physical screen positions, including negative monitor
// coordinates. Child x/y and all requested widths/heights are logical units.
func uiPrepareCreate(parent syscall.Handle, style uint32, x, y, w, h int) (int, int, int, int) {
	if style&WS_CHILD != 0 {
		r := uiScaleRect(RECT{int32(x), int32(y), int32(x + w), int32(y + h)}, uiWindowDPI(parent))
		return int(r.Left), int(r.Top), int(r.Right - r.Left), int(r.Bottom - r.Top)
	}
	dpi := uiDPIForPoint(x, y)
	if parent != 0 {
		dpi = uiWindowDPI(parent)
	}
	return x, y, uiScale(w, dpi), uiScale(h, dpi)
}

// Call after CreateWindowEx returns, with the original logical coordinates.
// Child controls can be rescaled without recreating them or losing input/state.
func uiTrackWindow(hwnd, parent syscall.Handle, style uint32, x, y, w, h int) {
	if hwnd == 0 {
		return
	}
	layout := uiWindowLayout{
		parent: parent, child: style&WS_CHILD != 0,
		rect: RECT{int32(x), int32(y), int32(x + w), int32(y + h)},
		dpi:  uiNativeWindowDPI(hwnd),
	}
	uiDPIMu.Lock()
	uiLayouts[hwnd] = layout
	if uiSubclass == 0 {
		uiSubclass = syscall.NewCallback(uiDPIWindowSubclass)
	}
	callback := uiSubclass
	uiDPIMu.Unlock()
	procUISetWindowSubclass.Call(uintptr(hwnd), callback, 0x4a545344, 0)
	if layout.child {
		uiApplyChildViewport(hwnd)
	}
}

func uiDPIWindowSubclass(hwnd syscall.Handle, msg uint32, wParam, lParam, id, refData uintptr) uintptr {
	if msg == 0x0082 { // WM_NCDESTROY: discard recycled HWNDs and their old geometry.
		uiDPIMu.Lock()
		delete(uiLayouts, hwnd)
		delete(uiDPIChanging, hwnd)
		delete(uiScrollWindows, hwnd)
		delete(uiViewportBusy, hwnd)
		uiDPIMu.Unlock()
		procUIRemoveWindowSubclass.Call(uintptr(hwnd), uiSubclass, id)
	}
	if handled, result := uiScrollWindowMessage(hwnd, msg, wParam, lParam); handled {
		return result
	}
	if msg == WM_SIZE && !uiIsDPIChanging(hwnd) {
		uiUpdateScrollViewport(hwnd)
	}
	if msg == 0x0007 {
		uiRevealFocusedChild(hwnd)
	} // WM_SETFOCUS
	result, _, _ := procUIDefSubclassProc.Call(uintptr(hwnd), uintptr(msg), wParam, lParam)
	return result
}

func uiClientRect(hwnd syscall.Handle) RECT {
	var rect RECT
	procGetClientRect.Call(uintptr(hwnd), uintptr(unsafe.Pointer(&rect)))
	return uiLogicalRect(rect, uiWindowDPI(hwnd))
}

func uiMousePoint(hwnd syscall.Handle, lParam uintptr) (int32, int32) {
	dpi := uiWindowDPI(hwnd)
	x, y := int(int16(lParam&0xffff)), int(int16((lParam>>16)&0xffff))
	return int32(uiUnscale(x, dpi)), int32(uiUnscale(y, dpi))
}

// The DC still targets a device-resolution bitmap/window. GDI scales vectors
// and realizes TrueType glyphs at the destination DPI, not as an enlarged image.
// Always restore before a final 1:1 BitBlt/UpdateLayeredWindow presentation.
func uiBeginPaintScale(hdc, hwnd syscall.Handle) func() {
	return uiBeginPaintScaleAtDPI(hdc, uiWindowDPI(hwnd))
}

func uiBeginPaintScaleAtDPI(hdc syscall.Handle, dpi uint32) func() {
	saved, _, _ := procUISaveDC.Call(uintptr(hdc))
	if saved == 0 {
		return func() {}
	}
	procUISetMapMode.Call(uintptr(hdc), 8) // MM_ANISOTROPIC
	procUISetWindowExtEx.Call(uintptr(hdc), uintptr(uiBaseDPI), uintptr(uiBaseDPI), 0)
	procUISetViewportExtEx.Call(uintptr(hdc), uintptr(uiValidDPI(dpi)), uintptr(uiValidDPI(dpi)), 0)
	procUISetWindowOrgEx.Call(uintptr(hdc), 0, 0, 0)
	procSetViewportOrgEx.Call(uintptr(hdc), 0, 0, 0)
	return func() { procUIRestoreDC.Call(uintptr(hdc), saved) }
}

func uiSetContentOrigin(hdc, hwnd syscall.Handle, logicalY int) {
	// Viewport origin is specified in device pixels even in MM_ANISOTROPIC.
	x, y := uiScrollOffset(hwnd)
	dpi := uiWindowDPI(hwnd)
	procSetViewportOrgEx.Call(uintptr(hdc), uintptr(uiScale(-x, dpi)), uintptr(uiScale(logicalY-y, dpi)), 0)
}

func uiOwnerDraw(dis *DRAWITEMSTRUCT) (*DRAWITEMSTRUCT, func()) {
	if dis == nil {
		return nil, func() {}
	}
	logical := *dis
	logical.RcItem = uiLogicalRect(dis.RcItem, uiWindowDPI(dis.HwndItem))
	return &logical, uiBeginPaintScale(dis.HDC, dis.HwndItem)
}

func uiFontForWindow(hwnd, baseFont syscall.Handle) syscall.Handle {
	return uiFontAtDPI(baseFont, uiWindowDPI(hwnd))
}

func uiFontAtDPI(baseFont syscall.Handle, dpi uint32) syscall.Handle {
	dpi = uiValidDPI(dpi)
	if baseFont == 0 || dpi == uiBaseDPI {
		return baseFont
	}
	key := uiFontKey{baseFont, dpi}
	uiDPIMu.Lock()
	defer uiDPIMu.Unlock()
	if cached := uiFontCache[key]; cached != 0 {
		return cached
	}
	var description uiFontDescription
	if n, _, _ := procUIGetObjectW.Call(uintptr(baseFont), unsafe.Sizeof(description), uintptr(unsafe.Pointer(&description))); n == 0 {
		return baseFont
	}
	description.Height = int32(uiScale(int(description.Height), dpi))
	description.Width = int32(uiScale(int(description.Width), dpi))
	description.Quality = 6 // CLEARTYPE_NATURAL_QUALITY, same as the logical font.
	font, _, _ := procUICreateFontIndirectW.Call(uintptr(unsafe.Pointer(&description)))
	if font == 0 {
		return baseFont
	}
	uiFontCache[key] = syscall.Handle(font)
	return syscall.Handle(font)
}

func uiSendFont(hwnd, baseFont syscall.Handle) {
	if hwnd == 0 {
		return
	}
	uiDPIMu.Lock()
	layout := uiLayouts[hwnd]
	layout.font = baseFont
	uiLayouts[hwnd] = layout
	uiDPIMu.Unlock()
	procSendMessageW.Call(uintptr(hwnd), WM_SETFONT, uintptr(uiFontForWindow(hwnd, baseFont)), 1)
}

func uiListColumnWidth(hwnd syscall.Handle, index, width int) int32 {
	uiDPIMu.Lock()
	layout := uiLayouts[hwnd]
	if layout.columns == nil {
		layout.columns = map[int]int{}
	}
	layout.columns[index] = width
	uiLayouts[hwnd] = layout
	uiDPIMu.Unlock()
	return int32(uiScale(width, uiWindowDPI(hwnd)))
}

func uiSetEditMargins(hwnd syscall.Handle, left, right int) {
	uiDPIMu.Lock()
	layout := uiLayouts[hwnd]
	layout.margins = &uiMargins{left, right}
	uiLayouts[hwnd] = layout
	uiDPIMu.Unlock()
	uiApplyMargins(hwnd, left, right)
}

func uiApplyMargins(hwnd syscall.Handle, left, right int) {
	dpi := uiWindowDPI(hwnd)
	packed := uint32(uint16(uiScale(left, dpi))) | uint32(uint16(uiScale(right, dpi)))<<16
	procSendMessageW.Call(uintptr(hwnd), EM_SETMARGINS, EC_LEFTMARGIN|EC_RIGHTMARGIN, uintptr(packed))
}

func uiIsDPIChanging(hwnd syscall.Handle) bool {
	uiDPIMu.RLock()
	defer uiDPIMu.RUnlock()
	return uiDPIChanging[hwnd]
}

// Handle on every application-owned top-level window. Native child controls are
// moved and re-fonted in place; tool selections, file lists and edited text stay.
// After this call the launcher may rebuild its responsive layout; tools should not.
func uiHandleDPIChange(hwnd syscall.Handle, wParam, lParam uintptr) {
	dpi := uiValidDPI(uint32(wParam & 0xffff))
	uiDPIMu.Lock()
	layout := uiLayouts[hwnd]
	layout.dpi = dpi
	uiLayouts[hwnd] = layout
	uiDPIChanging[hwnd] = true
	uiDPIMu.Unlock()
	defer func() {
		uiDPIMu.Lock()
		delete(uiDPIChanging, hwnd)
		uiDPIMu.Unlock()
	}()

	if lParam != 0 {
		rect := *(*RECT)(winPtr(lParam)) // WM_DPICHANGED supplies physical screen coordinates.
		uiDPIMu.RLock()
		_, scrollEnabled := uiScrollWindows[hwnd]
		uiDPIMu.RUnlock()
		if scrollEnabled {
			x, y, w, h := uiFitTopLevelBounds(int(rect.Left), int(rect.Top), int(rect.Right-rect.Left), int(rect.Bottom-rect.Top))
			rect = RECT{int32(x), int32(y), int32(x + w), int32(y + h)}
		}
		procSetWindowPos.Call(uintptr(hwnd), 0, uintptr(rect.Left), uintptr(rect.Top),
			uintptr(rect.Right-rect.Left), uintptr(rect.Bottom-rect.Top), SWP_NOZORDER|0x0010)
	}
	type childLayout struct {
		hwnd syscall.Handle
		uiWindowLayout
	}
	var children []childLayout
	uiDPIMu.RLock()
	for child, entry := range uiLayouts {
		if entry.child {
			children = append(children, childLayout{child, entry})
		}
	}
	uiDPIMu.RUnlock()
	for _, child := range children {
		if yes, _, _ := procUIIsChild.Call(uintptr(hwnd), uintptr(child.hwnd)); yes == 0 {
			continue
		}
		rect := uiScaleRect(child.rect, dpi)
		procSetWindowPos.Call(uintptr(child.hwnd), 0, uintptr(rect.Left), uintptr(rect.Top),
			uintptr(rect.Right-rect.Left), uintptr(rect.Bottom-rect.Top), SWP_NOZORDER|0x0010)
		if child.font != 0 {
			procSendMessageW.Call(uintptr(child.hwnd), WM_SETFONT, uintptr(uiFontAtDPI(child.font, dpi)), 1)
		}
		if child.margins != nil {
			uiApplyMargins(child.hwnd, child.margins.left, child.margins.right)
		}
		for index, width := range child.columns {
			procSendMessageW.Call(uintptr(child.hwnd), 0x101E, uintptr(index), uintptr(uiScale(width, dpi))) // LVM_SETCOLUMNWIDTH
		}
		procInvalidateRect.Call(uintptr(child.hwnd), 0, 1)
	}
	uiUpdateScrollViewport(hwnd)
	procInvalidateRect.Call(uintptr(hwnd), 0, 1)
}

// Reposition an existing child using logical coordinates and retain its new
// layout for future monitor changes. Unlike createWindow, y already includes chrome.
func uiMoveChildLogical(hwnd syscall.Handle, x, y, width, height int) {
	uiDPIMu.Lock()
	layout := uiLayouts[hwnd]
	layout.rect = RECT{int32(x), int32(y), int32(x + width), int32(y + height)}
	uiLayouts[hwnd] = layout
	uiDPIMu.Unlock()
	rect := uiScaleRect(layout.rect, uiWindowDPI(hwnd))
	procSetWindowPos.Call(uintptr(hwnd), 0, uintptr(rect.Left), uintptr(rect.Top),
		uintptr(rect.Right-rect.Left), uintptr(rect.Bottom-rect.Top), SWP_NOZORDER|0x0010)
	uiApplyChildViewport(hwnd)
}

// Save the selected mode's logical design size, independently of a temporarily
// maximized or work-area-limited physical window.
func uiSetDesignSize(hwnd syscall.Handle, width, height int) {
	uiDPIMu.Lock()
	layout := uiLayouts[hwnd]
	layout.rect.Right = layout.rect.Left + int32(width)
	layout.rect.Bottom = layout.rect.Top + int32(height)
	uiLayouts[hwnd] = layout
	uiDPIMu.Unlock()
}

func uiDrawIcon(hdc, icon syscall.Handle, x, y, width, height int32) {
	points := [2]POINT{{X: x, Y: y}, {X: x + width, Y: y + height}}
	if ok, _, _ := gdi32.NewProc("LPtoDP").Call(uintptr(hdc), uintptr(unsafe.Pointer(&points[0])), 2); ok == 0 {
		return
	}
	saved, _, _ := procUISaveDC.Call(uintptr(hdc))
	if saved == 0 {
		return
	}
	defer procUIRestoreDC.Call(uintptr(hdc), saved)
	procUISetMapMode.Call(uintptr(hdc), 1)
	procUISetWindowOrgEx.Call(uintptr(hdc), 0, 0, 0)
	procSetViewportOrgEx.Call(uintptr(hdc), 0, 0, 0)
	procDrawIconEx.Call(uintptr(hdc), uintptr(points[0].X), uintptr(points[0].Y), uintptr(icon),
		uintptr(points[1].X-points[0].X), uintptr(points[1].Y-points[0].Y), 0, 0, DI_NORMAL)
}

// Check the control's own visibility bit. Its parent can be hidden while a
// complete native-resolution frame is rendered for previews or WM_PRINT.
func uiLocalVisible(hwnd syscall.Handle) bool {
	style, _, _ := user32.NewProc("GetWindowLongPtrW").Call(uintptr(hwnd), ^uintptr(15)) // GWL_STYLE
	return style&WS_VISIBLE != 0
}
