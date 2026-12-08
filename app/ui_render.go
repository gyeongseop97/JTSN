//go:build windows

package main

import (
	"math"
	"sync"
	"syscall"
	"time"
	"unsafe"
)

// Shared desktop palette. Colors use GDI COLORREF, so existing callers can use rgb().
var (
	uiCanvasColor     = rgb(247, 249, 252)
	uiSurfaceColor    = rgb(255, 255, 255)
	uiBorderColor     = rgb(224, 230, 239)
	uiTextColor       = rgb(30, 41, 59)
	uiMutedColor      = rgb(100, 116, 139)
	uiAccentColor     = rgb(37, 99, 235)
	uiAccentSoftColor = rgb(235, 242, 255)
)

const uiNoColor = ^uintptr(0)
const uiHoverTimer = 0x7F12

var (
	uiGdip               = syscall.NewLazyDLL("gdiplus.dll")
	uiGdipOnce           sync.Once
	uiGdipToken          uintptr
	uiGdipCreateGraphics = uiGdip.NewProc("GdipCreateFromHDC")
	uiGdipDeleteGraphics = uiGdip.NewProc("GdipDeleteGraphics")
	uiGdipCreatePath     = uiGdip.NewProc("GdipCreatePath")
	uiGdipDeletePath     = uiGdip.NewProc("GdipDeletePath")
	uiGdipAddArc         = uiGdip.NewProc("GdipAddPathArc")
	uiGdipAddRectangle   = uiGdip.NewProc("GdipAddPathRectangle")
	uiGdipAddEllipse     = uiGdip.NewProc("GdipAddPathEllipse")
	uiGdipAddPolygon     = uiGdip.NewProc("GdipAddPathPolygonI")
	uiGdipClosePath      = uiGdip.NewProc("GdipClosePathFigure")
	uiGdipFillPath       = uiGdip.NewProc("GdipFillPath")
	uiGdipDrawPath       = uiGdip.NewProc("GdipDrawPath")
	uiGdipCreateBrush    = uiGdip.NewProc("GdipCreateSolidFill")
	uiGdipDeleteBrush    = uiGdip.NewProc("GdipDeleteBrush")
	uiGdipCreatePen      = uiGdip.NewProc("GdipCreatePen1")
	uiGdipDeletePen      = uiGdip.NewProc("GdipDeletePen")
	uiGdipDrawLine       = uiGdip.NewProc("GdipDrawLine")
	uiSaveDC             = gdi32.NewProc("SaveDC")
	uiRestoreDC          = gdi32.NewProc("RestoreDC")
	uiLPtoDP             = gdi32.NewProc("LPtoDP")
	uiSetMapMode         = gdi32.NewProc("SetMapMode")
	uiSetWindowOrg       = gdi32.NewProc("SetWindowOrgEx")
	uiSetGraphicsMode    = gdi32.NewProc("SetGraphicsMode")
	uiSetWorldTransform  = gdi32.NewProc("SetWorldTransform")
	uiGetParent          = user32.NewProc("GetParent")
)

type uiGdiplusInput struct {
	Version                        uint32
	DebugCallback                  uintptr
	SuppressThread, SuppressCodecs int32
}
type uiAffine struct{ M11, M12, M21, M22, Dx, Dy float32 }
type uiGraphics struct {
	hdc             syscall.Handle
	saved, graphics uintptr
}

func uiFloat(value float32) uintptr { return uintptr(math.Float32bits(value)) }
func uiARGB(color uintptr) uintptr {
	return 0xff000000 | ((color & 255) << 16) | (color & 0xff00) | ((color >> 16) & 255)
}

func uiStartGDIPlus() bool {
	uiGdipOnce.Do(func() {
		input := uiGdiplusInput{Version: 1}
		result, _, _ := uiGdip.NewProc("GdiplusStartup").Call(uintptr(unsafe.Pointer(&uiGdipToken)), uintptr(unsafe.Pointer(&input)), 0)
		if result != 0 {
			uiGdipToken = 0
		}
	})
	return uiGdipToken != 0
}

// Capture the HDC's logical-to-device transform before resetting the GDI state.
// GDI+ receives that transform explicitly, including per-monitor DPI and the
// content viewport below the title bar. Text stays native GDI/ClearType.
func uiBeginGraphics(hdc syscall.Handle) *uiGraphics {
	if hdc == 0 || !uiStartGDIPlus() {
		return nil
	}
	points := [3]POINT{{0, 0}, {1024, 0}, {0, 1024}}
	if ok, _, _ := uiLPtoDP.Call(uintptr(hdc), uintptr(unsafe.Pointer(&points[0])), 3); ok == 0 {
		return nil
	}
	saved, _, _ := uiSaveDC.Call(uintptr(hdc))
	if saved == 0 {
		return nil
	}
	uiSetMapMode.Call(uintptr(hdc), 1)
	uiSetWindowOrg.Call(uintptr(hdc), 0, 0, 0)
	procSetViewportOrgEx.Call(uintptr(hdc), 0, 0, 0)
	uiSetGraphicsMode.Call(uintptr(hdc), 2)
	identity := uiAffine{M11: 1, M22: 1}
	uiSetWorldTransform.Call(uintptr(hdc), uintptr(unsafe.Pointer(&identity)))
	g := &uiGraphics{hdc: hdc, saved: saved}
	if status, _, _ := uiGdipCreateGraphics.Call(uintptr(hdc), uintptr(unsafe.Pointer(&g.graphics))); status != 0 {
		uiRestoreDC.Call(uintptr(hdc), saved)
		return nil
	}
	uiGdip.NewProc("GdipSetPageUnit").Call(g.graphics, 2)
	uiGdip.NewProc("GdipSetSmoothingMode").Call(g.graphics, 4)
	uiGdip.NewProc("GdipSetPixelOffsetMode").Call(g.graphics, 4)
	uiGdip.NewProc("GdipSetCompositingQuality").Call(g.graphics, 2)
	var matrix uintptr
	status, _, _ := uiGdip.NewProc("GdipCreateMatrix2").Call(
		uiFloat(float32(points[1].X-points[0].X)/1024), uiFloat(float32(points[1].Y-points[0].Y)/1024),
		uiFloat(float32(points[2].X-points[0].X)/1024), uiFloat(float32(points[2].Y-points[0].Y)/1024),
		uiFloat(float32(points[0].X)), uiFloat(float32(points[0].Y)), uintptr(unsafe.Pointer(&matrix)))
	if status != 0 {
		g.close()
		return nil
	}
	status, _, _ = uiGdip.NewProc("GdipSetWorldTransform").Call(g.graphics, matrix)
	uiGdip.NewProc("GdipDeleteMatrix").Call(matrix)
	if status != 0 {
		g.close()
		return nil
	}
	return g
}
func (g *uiGraphics) close() {
	uiGdipDeleteGraphics.Call(g.graphics)
	uiRestoreDC.Call(uintptr(g.hdc), g.saved)
}
func uiNewPath() uintptr {
	var p uintptr
	uiGdipCreatePath.Call(0, uintptr(unsafe.Pointer(&p)))
	return p
}
func (g *uiGraphics) paintPath(path, fill, border uintptr, width float32) {
	if path == 0 {
		return
	}
	if fill != uiNoColor {
		var brush uintptr
		uiGdipCreateBrush.Call(uiARGB(fill), uintptr(unsafe.Pointer(&brush)))
		if brush != 0 {
			uiGdipFillPath.Call(g.graphics, brush, path)
			uiGdipDeleteBrush.Call(brush)
		}
	}
	if border != uiNoColor && width > 0 {
		pen := uiNewPen(border, width)
		if pen != 0 {
			uiGdipDrawPath.Call(g.graphics, pen, path)
			uiGdipDeletePen.Call(pen)
		}
	}
}
func uiNewPen(color uintptr, width float32) uintptr {
	var pen uintptr
	uiGdipCreatePen.Call(uiARGB(color), uiFloat(width), 2, uintptr(unsafe.Pointer(&pen)))
	if pen != 0 {
		uiGdip.NewProc("GdipSetPenLineJoin").Call(pen, 2)
		uiGdip.NewProc("GdipSetPenStartCap").Call(pen, 2)
		uiGdip.NewProc("GdipSetPenEndCap").Call(pen, 2)
	}
	return pen
}
func (g *uiGraphics) rect(x, y, w, h, radius float32, fill, border uintptr, width float32) {
	inset := float32(0)
	if border != uiNoColor && width > 0 {
		inset = width / 2
	}
	x += inset
	y += inset
	w -= inset * 2
	h -= inset * 2
	if w <= 0 || h <= 0 {
		return
	}
	if radius > w/2 {
		radius = w / 2
	}
	if radius > h/2 {
		radius = h / 2
	}
	p := uiNewPath()
	if p == 0 {
		return
	}
	defer uiGdipDeletePath.Call(p)
	if radius <= 0 {
		uiGdipAddRectangle.Call(p, uiFloat(x), uiFloat(y), uiFloat(w), uiFloat(h))
	} else {
		d := radius * 2
		arcs := [][3]float32{{x, y, 180}, {x + w - d, y, 270}, {x + w - d, y + h - d, 0}, {x, y + h - d, 90}}
		for _, a := range arcs {
			uiGdipAddArc.Call(p, uiFloat(a[0]), uiFloat(a[1]), uiFloat(d), uiFloat(d), uiFloat(a[2]), uiFloat(90))
		}
		uiGdipClosePath.Call(p)
	}
	g.paintPath(p, fill, border, width)
}
func drawSmoothRect(hdc syscall.Handle, rc RECT, radius float32, fill, border uintptr, strokeWidth float32) {
	g := uiBeginGraphics(hdc)
	if g == nil {
		uiFallbackShape(hdc, rc, radius, fill, border, strokeWidth, false)
		return
	}
	defer g.close()
	g.rect(float32(rc.Left), float32(rc.Top), float32(rc.Right-rc.Left), float32(rc.Bottom-rc.Top), radius, fill, border, strokeWidth)
}
func (g *uiGraphics) ellipse(x, y, w, h float32, fill, border uintptr, width float32) {
	inset := float32(0)
	if border != uiNoColor && width > 0 {
		inset = width / 2
	}
	p := uiNewPath()
	if p == 0 {
		return
	}
	defer uiGdipDeletePath.Call(p)
	uiGdipAddEllipse.Call(p, uiFloat(x+inset), uiFloat(y+inset), uiFloat(w-2*inset), uiFloat(h-2*inset))
	g.paintPath(p, fill, border, width)
}
func drawSmoothEllipse(hdc syscall.Handle, rc RECT, fill, border uintptr, strokeWidth float32) {
	g := uiBeginGraphics(hdc)
	if g == nil {
		uiFallbackShape(hdc, rc, 0, fill, border, strokeWidth, true)
		return
	}
	defer g.close()
	g.ellipse(float32(rc.Left), float32(rc.Top), float32(rc.Right-rc.Left), float32(rc.Bottom-rc.Top), fill, border, strokeWidth)
}
func (g *uiGraphics) line(x1, y1, x2, y2 float32, color uintptr, width float32) {
	pen := uiNewPen(color, width)
	if pen == 0 {
		return
	}
	defer uiGdipDeletePen.Call(pen)
	uiGdipDrawLine.Call(g.graphics, pen, uiFloat(x1), uiFloat(y1), uiFloat(x2), uiFloat(y2))
}
func drawSmoothLine(hdc syscall.Handle, x1, y1, x2, y2 float32, color uintptr, strokeWidth float32) {
	g := uiBeginGraphics(hdc)
	if g == nil {
		return
	}
	defer g.close()
	g.line(x1, y1, x2, y2, color, strokeWidth)
}
func drawSmoothPolygon(hdc syscall.Handle, points []POINT, fill, border uintptr, strokeWidth float32) {
	if len(points) < 3 {
		return
	}
	g := uiBeginGraphics(hdc)
	if g == nil {
		return
	}
	defer g.close()
	p := uiNewPath()
	if p == 0 {
		return
	}
	defer uiGdipDeletePath.Call(p)
	uiGdipAddPolygon.Call(p, uintptr(unsafe.Pointer(&points[0])), uintptr(len(points)))
	g.paintPath(p, fill, border, strokeWidth)
}
func uiFallbackShape(hdc syscall.Handle, rc RECT, radius float32, fill, border uintptr, width float32, ellipse bool) {
	saved, _, _ := uiSaveDC.Call(uintptr(hdc))
	if saved == 0 {
		return
	}
	var ownedBrush, ownedPen uintptr
	defer func() {
		// GDI objects must be deselected before deletion, including fallback paths.
		uiRestoreDC.Call(uintptr(hdc), saved)
		if ownedBrush != 0 {
			procDeleteObject.Call(ownedBrush)
		}
		if ownedPen != 0 {
			procDeleteObject.Call(ownedPen)
		}
	}()
	brush := stockHollowBrush()
	if fill != uiNoColor {
		brush, _, _ = procCreateSolidBrush.Call(fill)
		ownedBrush = brush
	}
	pen, _, _ := procGetStockObject.Call(8)
	if border != uiNoColor && width > 0 {
		pen, _, _ = procCreatePen.Call(PS_SOLID, uintptr(max(1, int(width))), border)
		ownedPen = pen
	}
	procSelectObject.Call(uintptr(hdc), brush)
	procSelectObject.Call(uintptr(hdc), pen)
	if ellipse {
		procEllipse.Call(uintptr(hdc), uintptr(rc.Left), uintptr(rc.Top), uintptr(rc.Right), uintptr(rc.Bottom))
	} else {
		procRoundRect.Call(uintptr(hdc), uintptr(rc.Left), uintptr(rc.Top), uintptr(rc.Right), uintptr(rc.Bottom), uintptr(radius*2), uintptr(radius*2))
	}
}
func uiMix(a, b uintptr, amount float32) uintptr {
	if amount < 0 {
		amount = 0
	}
	if amount > 1 {
		amount = 1
	}
	channel := func(shift uint) byte {
		return byte(float32((a>>shift)&255)*(1-amount) + float32((b>>shift)&255)*amount + 0.5)
	}
	return rgb(channel(0), channel(8), channel(16))
}

type uiHoverState struct {
	from, to float32
	started  time.Time
}

var uiHovers = map[syscall.Handle]uiHoverState{}

func uiHoverAmount(hwnd syscall.Handle) float32 {
	state, ok := uiHovers[hwnd]
	if !ok {
		if hoveredButtons[hwnd] {
			return 1
		}
		return 0
	}
	elapsed := float32(time.Since(state.started)) / float32(120*time.Millisecond)
	if elapsed >= 1 {
		return state.to
	}
	eased := elapsed * elapsed * (3 - 2*elapsed)
	return state.from + (state.to-state.from)*eased
}
func uiAnimateHover(hwnd syscall.Handle, active bool) {
	target := float32(0)
	if active {
		target = 1
	}
	uiHovers[hwnd] = uiHoverState{from: uiHoverAmount(hwnd), to: target, started: time.Now()}
	procSetTimer.Call(uintptr(hwnd), uiHoverTimer, 16, 0)
}
func uiAdvanceHover(hwnd syscall.Handle) {
	if state, ok := uiHovers[hwnd]; !ok || time.Since(state.started) >= 120*time.Millisecond {
		procKillTimer.Call(uintptr(hwnd), uiHoverTimer)
	}
	procInvalidateRect.Call(uintptr(hwnd), 0, 0)
}
func uiForgetHover(hwnd syscall.Handle) {
	delete(uiHovers, hwnd)
	procKillTimer.Call(uintptr(hwnd), uiHoverTimer)
}
func uiFill(hdc syscall.Handle, rc RECT, color uintptr) {
	brush, _, _ := procCreateSolidBrush.Call(color)
	procFillRect.Call(uintptr(hdc), uintptr(unsafe.Pointer(&rc)), brush)
	procDeleteObject.Call(brush)
}
func uiOwnerBackground(dis *DRAWITEMSTRUCT, kind int) {
	color := uiSurfaceColor
	parent, _, _ := uiGetParent.Call(uintptr(dis.HwndItem))
	if syscall.Handle(parent) == mainHWND && launchMode == "" {
		id := buttonIDs[dis.HwndItem]
		if kind == BTN_LAUNCH_CARD || kind == BTN_FAV_ADD || kind == BTN_FAV_REMOVE || (kind == BTN_RECENT && launcherCompact) || (kind == BTN_LAUNCH_GHOST && id != ID_SIDE_SETTINGS && id != ID_SIDE_INFO && id != ID_SIDE_FAVORITES) {
			color = uiCanvasColor
		}
	}
	uiFill(dis.HDC, dis.RcItem, color)
}
func uiDrawFocus(dis *DRAWITEMSTRUCT) {
	if dis.ItemState&0x10 == 0 || dis.ItemState&0x200 != 0 || dis.ItemState&ODS_DISABLED != 0 {
		return
	}
	rc := dis.RcItem
	rc.Left += 3
	rc.Top += 3
	rc.Right -= 3
	rc.Bottom -= 3
	drawSmoothRect(dis.HDC, rc, 7, uiNoColor, uiMix(uiAccentColor, uiSurfaceColor, 0.22), 1.5)
}
func uiChevron(hdc syscall.Handle, x, y float32, down bool, color uintptr) {
	if down {
		drawSmoothLine(hdc, x-4, y-2, x, y+2, color, 1.5)
		drawSmoothLine(hdc, x, y+2, x+4, y-2, color, 1.5)
	} else {
		drawSmoothLine(hdc, x-2, y-4, x+2, y, color, 1.5)
		drawSmoothLine(hdc, x+2, y, x-2, y+4, color, 1.5)
	}
}

// Resolution-independent icon geometry replaces white-backed 112px tool BMPs.
// The original user-supplied application mark is retained separately.
func drawToolVector(hdc syscall.Handle, id int, x, y, size int32) bool {
	switch id {
	case ID_NAV_PRINT, ID_NAV_PDF, ID_NAV_RENAME, ID_NAV_FOLDERS, ID_NAV_DUP, ID_NAV_IMAGE, ID_NAV_COLOR, ID_NAV_TEXT, ID_NAV_CLIP, ID_NAV_BUNDLE, ID_NAV_OCR:
	default:
		return false
	}
	g := uiBeginGraphics(hdc)
	if g == nil {
		return false
	}
	defer g.close()
	_, r, b, c := launcherToolVisual(id)
	accent := rgb(r, b, c)
	scale := float32(size) / 48
	ox, oy := float32(x), float32(y)
	g.rect(ox, oy, float32(size), float32(size), 12*scale, uiMix(accent, uiSurfaceColor, 0.91), uiNoColor, 0)
	line := func(a, b, c, d float32) { g.line(ox+a*scale, oy+b*scale, ox+c*scale, oy+d*scale, accent, 1.8*scale) }
	rect := func(a, b, c, d, r float32) {
		g.rect(ox+a*scale, oy+b*scale, c*scale, d*scale, r*scale, uiNoColor, accent, 1.8*scale)
	}
	dot := func(a, b, r float32) {
		g.ellipse(ox+(a-r)*scale, oy+(b-r)*scale, r*2*scale, r*2*scale, accent, uiNoColor, 0)
	}
	switch id {
	case ID_NAV_PRINT:
		rect(10, 19, 28, 16, 3)
		rect(15, 9, 18, 12, 1)
		rect(15, 28, 18, 12, 1)
		dot(33, 24, 1.3)
		line(19, 33, 29, 33)
		line(19, 36, 26, 36)
	case ID_NAV_PDF:
		rect(14, 8, 22, 32, 3)
		line(28, 8, 28, 17)
		line(28, 17, 36, 17)
		line(19, 25, 29, 25)
		line(19, 30, 29, 30)
		line(19, 35, 25, 35)
	case ID_NAV_RENAME:
		line(10, 14, 24, 14)
		line(17, 14, 17, 35)
		line(11, 35, 22, 35)
		line(27, 31, 37, 15)
		line(27, 31, 26, 37)
		line(26, 37, 31, 34)
		line(31, 34, 40, 19)
		line(37, 15, 40, 19)
	case ID_NAV_FOLDERS:
		rect(9, 17, 31, 23, 3)
		line(9, 18, 9, 12)
		line(9, 12, 21, 12)
		line(21, 12, 26, 17)
		line(19, 28, 30, 28)
		line(24.5, 22.5, 24.5, 33.5)
	case ID_NAV_DUP:
		rect(11, 9, 23, 27, 3)
		rect(17, 15, 23, 27, 3)
		line(22, 23, 34, 23)
		line(22, 29, 34, 29)
		line(22, 35, 30, 35)
	case ID_NAV_IMAGE:
		rect(9, 10, 31, 28, 4)
		dot(18, 19, 2.5)
		line(10, 34, 21, 25)
		line(21, 25, 27, 31)
		line(27, 31, 33, 23)
		line(33, 23, 39, 30)
	case ID_NAV_COLOR:
		line(14, 33, 32, 15)
		line(19, 38, 37, 20)
		line(14, 33, 13, 40)
		line(13, 40, 19, 38)
		line(29, 12, 40, 23)
		line(33, 9, 42, 18)
		line(29, 12, 33, 9)
		line(40, 23, 42, 18)
		line(20, 27, 25, 32)
	case ID_NAV_TEXT:
		line(11, 13, 36, 13)
		line(11, 20, 30, 20)
		line(11, 27, 25, 27)
		line(11, 34, 20, 34)
		line(28, 31, 33, 36)
		line(33, 36, 40, 27)
	case ID_NAV_CLIP:
		rect(12, 11, 26, 31, 3)
		g.rect(ox+19*scale, oy+7*scale, 12*scale, 8*scale, 2*scale, uiMix(accent, uiSurfaceColor, 0.91), accent, 1.8*scale)
		line(18, 23, 32, 23)
		line(18, 29, 32, 29)
		line(18, 35, 27, 35)
	case ID_NAV_BUNDLE:
		line(9, 17, 24, 9)
		line(24, 9, 39, 17)
		line(9, 17, 24, 25)
		line(24, 25, 39, 17)
		line(9, 17, 9, 33)
		line(9, 33, 24, 41)
		line(24, 41, 39, 33)
		line(39, 33, 39, 17)
		line(24, 25, 24, 41)
		line(17, 13, 31, 21)
	case ID_NAV_OCR:
		line(9, 17, 9, 10)
		line(9, 10, 17, 10)
		line(31, 10, 39, 10)
		line(39, 10, 39, 17)
		line(9, 31, 9, 39)
		line(9, 39, 17, 39)
		line(31, 39, 39, 39)
		line(39, 39, 39, 31)
		line(16, 19, 32, 19)
		line(16, 25, 32, 25)
		line(16, 31, 27, 31)
	}
	return true
}
func drawNavigationIcon(hdc syscall.Handle, id int, rc RECT, color uintptr) {
	cx, cy := float32(rc.Left+rc.Right)/2, float32(rc.Top+rc.Bottom)/2
	g := uiBeginGraphics(hdc)
	if g == nil {
		return
	}
	defer g.close()
	line := func(x1, y1, x2, y2 float32) { g.line(cx+x1, cy+y1, cx+x2, cy+y2, color, 1.6) }
	switch id {
	case ID_SIDE_FAVORITES:
		points := [][2]float32{{0, -10}, {3, -3}, {10, -3}, {5, 2}, {7, 9}, {0, 5}, {-7, 9}, {-5, 2}, {-10, -3}, {-3, -3}, {0, -10}}
		for i := 1; i < len(points); i++ {
			line(points[i-1][0], points[i-1][1], points[i][0], points[i][1])
		}
	case ID_SIDE_FILES:
		g.rect(cx-10, cy-5, 20, 14, 2, uiNoColor, color, 1.6)
		line(-10, -5, -10, -9)
		line(-10, -9, -2, -9)
		line(-2, -9, 2, -5)
	case ID_SIDE_IMAGES:
		g.rect(cx-10, cy-9, 20, 18, 2, uiNoColor, color, 1.6)
		line(-9, 7, -2, 0)
		line(-2, 0, 3, 5)
		line(3, 5, 8, -1)
		g.ellipse(cx-5, cy-5, 3, 3, color, uiNoColor, 0)
	case ID_SIDE_PDF:
		g.rect(cx-7, cy-10, 15, 21, 2, uiNoColor, color, 1.6)
		line(-3, -3, 4, -3)
		line(-3, 2, 4, 2)
		line(-3, 7, 2, 7)
	case ID_SIDE_TEXT:
		line(-9, -7, 9, -7)
		line(0, -7, 0, 9)
		line(-4, 9, 4, 9)
		line(-9, -7, -9, -3)
		line(9, -7, 9, -3)
	case ID_SIDE_SETTINGS, ID_SIDE_UTIL:
		g.ellipse(cx-7, cy-7, 14, 14, uiNoColor, color, 1.6)
		g.ellipse(cx-2.5, cy-2.5, 5, 5, uiNoColor, color, 1.6)
		for i := 0; i < 8; i++ {
			a := float64(i) * math.Pi / 4
			line(float32(math.Cos(a))*7, float32(math.Sin(a))*7, float32(math.Cos(a))*10, float32(math.Sin(a))*10)
		}
	case ID_SIDE_INFO:
		g.ellipse(cx-10, cy-10, 20, 20, uiNoColor, color, 1.6)
		g.ellipse(cx-1, cy-6, 2, 2, color, uiNoColor, 0)
		line(0, -1, 0, 6)
	}
}
