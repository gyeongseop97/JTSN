//go:build windows

package main

import (
	"embed"
	"fmt"
	"runtime"
	"sync"
	"syscall"
	"unsafe"
)

//go:embed fonts/*.ttf fonts/OFL.txt
var installerFontFiles embed.FS

const (
	uiWhite       = 0xFFFFFF
	uiSurface     = 0xF7F9FC
	uiInk         = 0x1E293B
	uiMuted       = 0x64748B
	uiBorder      = 0xE0E6EF
	uiBlue        = 0x2563EB
	uiBlueHover   = 0x1D4ED8
	uiBluePressed = 0x1E40AF
	wmDPIChanged  = 0x02E0
)

var uiUser = syscall.NewLazyDLL("user32.dll")
var uiGDI = syscall.NewLazyDLL("gdi32.dll")
var uiKernel = syscall.NewLazyDLL("kernel32.dll")
var uiPlus = syscall.NewLazyDLL("gdiplus.dll")
var uiCommon = syscall.NewLazyDLL("comctl32.dll")
var uiResourceOnce sync.Once
var uiGraphicsToken uintptr
var uiFontMemories []uintptr
var uiFontBuffers [][]byte
var uiBrushes = map[uint32]uintptr{}
var uiPaints = map[uintptr]*installerPaint{}
var uiTextStyles = map[uintptr]installerTextStyle{}
var uiHotButtons = map[uintptr]bool{}
var uiButtonCallback uintptr
var uiProgressCallback uintptr
var uiModalSequence uint32

func colorRef(rgb uint32) uintptr {
	return uintptr((rgb & 0xFF00) | (rgb >> 16) | ((rgb & 0xFF) << 16))
}
func scaled(value int, dpi uint32) int { return (value*int(dpi) + 48) / 96 }

func configureInstallerDPI() {
	if proc := uiUser.NewProc("SetProcessDpiAwarenessContext"); proc.Find() == nil {
		if ok, _, _ := proc.Call(^uintptr(3)); ok != 0 {
			return
		}
	}
	if proc := uiUser.NewProc("SetProcessDPIAware"); proc.Find() == nil {
		proc.Call()
	}
}

func ensureInstallerUIResources() {
	uiResourceOnce.Do(func() {
		entries, _ := installerFontFiles.ReadDir("fonts")
		for _, entry := range entries {
			if entry.Name() == "OFL.txt" {
				continue
			}
			data, err := installerFontFiles.ReadFile("fonts/" + entry.Name())
			if err != nil || len(data) == 0 {
				continue
			}
			var count uint32
			handle, _, _ := uiGDI.NewProc("AddFontMemResourceEx").Call(uintptr(unsafe.Pointer(&data[0])), uintptr(len(data)), 0, uintptr(unsafe.Pointer(&count)))
			if handle != 0 {
				uiFontMemories = append(uiFontMemories, handle)
				uiFontBuffers = append(uiFontBuffers, data)
			}
		}
		input := struct {
			Version                        uint32
			Callback                       uintptr
			SuppressThread, SuppressCodecs int32
		}{Version: 1}
		uiPlus.NewProc("GdiplusStartup").Call(uintptr(unsafe.Pointer(&uiGraphicsToken)), uintptr(unsafe.Pointer(&input)), 0)
		uiCommon.NewProc("InitCommonControls").Call()
	})
}

func closeInstallerUIResources() {
	for _, brush := range uiBrushes {
		uiGDI.NewProc("DeleteObject").Call(brush)
	}
	for _, handle := range uiFontMemories {
		uiGDI.NewProc("RemoveFontMemResourceEx").Call(handle)
	}
	if uiGraphicsToken != 0 {
		uiPlus.NewProc("GdiplusShutdown").Call(uiGraphicsToken)
	}
	runtime.KeepAlive(uiFontBuffers)
}

func uiBrush(color uint32) uintptr {
	if brush := uiBrushes[color]; brush != 0 {
		return brush
	}
	brush, _, _ := uiGDI.NewProc("CreateSolidBrush").Call(colorRef(color))
	uiBrushes[color] = brush
	return brush
}

func uiDPI(hwnd uintptr) uint32 {
	if hwnd != 0 {
		if proc := uiUser.NewProc("GetDpiForWindow"); proc.Find() == nil {
			if value, _, _ := proc.Call(hwnd); value > 0 {
				return uint32(value)
			}
		}
	}
	if proc := uiUser.NewProc("GetDpiForSystem"); proc.Find() == nil {
		if value, _, _ := proc.Call(); value > 0 {
			return uint32(value)
		}
	}
	return 96
}

type installerRect struct{ Left, Top, Right, Bottom int32 }
type installerPoint struct{ X, Y int32 }
type installerMessage struct {
	HWND           uintptr
	Message        uint32
	WParam, LParam uintptr
	Time           uint32
	Point          installerPoint
	Private        uint32
}
type installerWindowClass struct {
	Size, Style                        uint32
	Procedure                          uintptr
	ClassExtra, WindowExtra            int32
	Instance, Icon, Cursor, Background uintptr
	MenuName, ClassName, IconSmall     uintptr
}
type drawItemStruct struct {
	CtlType, CtlID, ItemID, ItemAction, ItemState uint32
	HwndItem, HDC                                 uintptr
	Left, Top, Right, Bottom                      int32
	ItemData                                      uintptr
}
type installerTextStyle struct{ Text, Background uint32 }
type installerPaint struct {
	Kind    string
	Primary bool
	DPI     uint32
	Percent int
}
type installerControl struct {
	Handle                                uintptr
	X, Y, Width, Height, FontSize, Weight int
	Icon                                  bool
}
type installerSurface struct {
	Handle        uintptr
	Width, Height int
	DPI           uint32
	Controls      []installerControl
	Fonts         map[string]uintptr
	Icons         []uintptr
}

func newInstallerSurface(hwnd uintptr, width, height int) *installerSurface {
	return &installerSurface{Handle: hwnd, Width: width, Height: height, DPI: uiDPI(hwnd), Fonts: map[string]uintptr{}}
}

func (surface *installerSurface) font(size, weight int) uintptr {
	key := fmt.Sprintf("%d/%d/%d", size, weight, surface.DPI)
	if value := surface.Fonts[key]; value != 0 {
		return value
	}
	height := int32(-scaled(size, surface.DPI))
	font, _, _ := uiGDI.NewProc("CreateFontW").Call(uintptr(height), 0, 0, 0, uintptr(weight), 0, 0, 0, 1, 0, 0, 6, 0, uintptr(unsafe.Pointer(p16("Noto Sans KR"))))
	surface.Fonts[key] = font
	return font
}

func (surface *installerSurface) add(class, text string, style uintptr, x, y, width, height, size, weight int, id uintptr, textColor, background uint32) uintptr {
	handle, _, _ := uiUser.NewProc("CreateWindowExW").Call(0, uintptr(unsafe.Pointer(p16(class))), uintptr(unsafe.Pointer(p16(text))), style|0x40000000|0x10000000,
		uintptr(scaled(x, surface.DPI)), uintptr(scaled(y, surface.DPI)), uintptr(scaled(width, surface.DPI)), uintptr(scaled(height, surface.DPI)), surface.Handle, id, 0, 0)
	uiUser.NewProc("SendMessageW").Call(handle, wmSetFont, surface.font(size, weight), 1)
	surface.Controls = append(surface.Controls, installerControl{Handle: handle, X: x, Y: y, Width: width, Height: height, FontSize: size, Weight: weight})
	uiTextStyles[handle] = installerTextStyle{textColor, background}
	return handle
}

func (surface *installerSurface) label(text string, x, y, width, height, size, weight int, muted bool) uintptr {
	color := uint32(uiInk)
	if muted {
		color = uiMuted
	}
	return surface.add("STATIC", text, 0, x, y, width, height, size, weight, 0, color, uiWhite)
}

func (surface *installerSurface) button(text string, x, y, width, height int, id uintptr, primary bool) uintptr {
	handle := surface.add("BUTTON", text, bsOwnerDraw|0x00010000, x, y, width, height, 15, 500, id, uiInk, uiWhite)
	uiPaints[handle] = &installerPaint{Kind: "button", Primary: primary, DPI: surface.DPI}
	subclassInstallerButton(handle)
	return handle
}

func (surface *installerSurface) card(text string, x, y, width, height int) uintptr {
	handle := surface.add("STATIC", text, 0x0000000D, x, y, width, height, 14, 400, 0, uiInk, uiSurface)
	uiPaints[handle] = &installerPaint{Kind: "card", DPI: surface.DPI}
	return handle
}

func (surface *installerSurface) progress(x, y, width, height int) uintptr {
	handle := surface.add("STATIC", "", 0x0000000D, x, y, width, height, 14, 400, 0, uiInk, uiWhite)
	uiPaints[handle] = &installerPaint{Kind: "progress", DPI: surface.DPI}
	if uiProgressCallback == 0 {
		uiProgressCallback = syscall.NewCallback(func(hwnd uintptr, message uint32, wp, lp, id, ref uintptr) uintptr {
			if message == pbmSetPos {
				if paint := uiPaints[hwnd]; paint != nil {
					paint.Percent = int(wp)
					if paint.Percent < 0 {
						paint.Percent = 0
					}
					if paint.Percent > 100 {
						paint.Percent = 100
					}
				}
				uiUser.NewProc("InvalidateRect").Call(hwnd, 0, 0)
				return 0
			}
			if message == pbmSetRange32 || message == pbmSetBarColor || message == pbmSetBkColor {
				return 0
			}
			result, _, _ := uiCommon.NewProc("DefSubclassProc").Call(hwnd, uintptr(message), wp, lp)
			return result
		})
	}
	uiCommon.NewProc("SetWindowSubclass").Call(handle, uiProgressCallback, 1, 0)
	return handle
}

func (surface *installerSurface) logo(x, y, size int) uintptr {
	handle := surface.add("STATIC", "", 0x00000043, x, y, size, size, 14, 400, 0, uiInk, uiWhite)
	surface.Controls[len(surface.Controls)-1].Icon = true
	if icon := loadInstallerBrandIcon(scaled(size, surface.DPI)); icon != 0 {
		surface.Icons = append(surface.Icons, icon)
		uiUser.NewProc("SendMessageW").Call(handle, 0x0170, icon, 0)
	}
	return handle
}

func (surface *installerSurface) release() {
	for _, control := range surface.Controls {
		delete(uiPaints, control.Handle)
		delete(uiTextStyles, control.Handle)
		delete(uiHotButtons, control.Handle)
	}
	for _, font := range surface.Fonts {
		uiGDI.NewProc("DeleteObject").Call(font)
	}
	for _, icon := range surface.Icons {
		uiUser.NewProc("DestroyIcon").Call(icon)
	}
}

func (surface *installerSurface) dpiChanged(wp, lp uintptr) {
	dpi := uint32(wp & 0xffff)
	if dpi == 0 {
		return
	}
	surface.DPI = dpi
	var bounds installerRect
	uiKernel.NewProc("RtlMoveMemory").Call(uintptr(unsafe.Pointer(&bounds)), lp, unsafe.Sizeof(bounds))
	uiUser.NewProc("SetWindowPos").Call(surface.Handle, 0, uintptr(bounds.Left), uintptr(bounds.Top), uintptr(bounds.Right-bounds.Left), uintptr(bounds.Bottom-bounds.Top), 0x0014)
	for _, control := range surface.Controls {
		uiUser.NewProc("SetWindowPos").Call(control.Handle, 0, uintptr(scaled(control.X, dpi)), uintptr(scaled(control.Y, dpi)), uintptr(scaled(control.Width, dpi)), uintptr(scaled(control.Height, dpi)), 0x0014)
		uiUser.NewProc("SendMessageW").Call(control.Handle, wmSetFont, surface.font(control.FontSize, control.Weight), 1)
		if paint := uiPaints[control.Handle]; paint != nil {
			paint.DPI = dpi
		}
		if control.Icon {
			if icon := loadInstallerBrandIcon(scaled(control.Width, dpi)); icon != 0 {
				surface.Icons = append(surface.Icons, icon)
				uiUser.NewProc("SendMessageW").Call(control.Handle, 0x0170, icon, 0)
			}
		}
	}
	uiUser.NewProc("RedrawWindow").Call(surface.Handle, 0, 0, 0x0185)
}

func installerControlColor(dc, hwnd uintptr) uintptr {
	style, ok := uiTextStyles[hwnd]
	if !ok {
		style = installerTextStyle{uiInk, uiWhite}
	}
	uiGDI.NewProc("SetTextColor").Call(dc, colorRef(style.Text))
	uiGDI.NewProc("SetBkColor").Call(dc, colorRef(style.Background))
	return uiBrush(style.Background)
}

func subclassInstallerButton(handle uintptr) {
	if uiButtonCallback == 0 {
		uiButtonCallback = syscall.NewCallback(func(hwnd uintptr, message uint32, wp, lp, id, ref uintptr) uintptr {
			switch message {
			case 0x0200:
				if !uiHotButtons[hwnd] {
					uiHotButtons[hwnd] = true
					tracking := struct {
						Size, Flags uint32
						Window      uintptr
						Hover       uint32
					}{Flags: 2, Window: hwnd}
					tracking.Size = uint32(unsafe.Sizeof(tracking))
					uiUser.NewProc("TrackMouseEvent").Call(uintptr(unsafe.Pointer(&tracking)))
					uiUser.NewProc("InvalidateRect").Call(hwnd, 0, 0)
				}
			case 0x02A3:
				delete(uiHotButtons, hwnd)
				uiUser.NewProc("InvalidateRect").Call(hwnd, 0, 0)
			}
			result, _, _ := uiCommon.NewProc("DefSubclassProc").Call(hwnd, uintptr(message), wp, lp)
			return result
		})
	}
	uiCommon.NewProc("SetWindowSubclass").Call(handle, uiButtonCallback, 1, 0)
}

func drawModernButton(lParam uintptr) bool {
	if lParam == 0 {
		return false
	}
	var item drawItemStruct
	uiKernel.NewProc("RtlMoveMemory").Call(uintptr(unsafe.Pointer(&item)), lParam, unsafe.Sizeof(item))
	paint := uiPaints[item.HwndItem]
	if paint == nil || item.HDC == 0 {
		return false
	}
	bounds := installerRect{item.Left, item.Top, item.Right, item.Bottom}
	uiUser.NewProc("FillRect").Call(item.HDC, uintptr(unsafe.Pointer(&bounds)), uiBrush(uiWhite))
	x, y, w, h := int(item.Left), int(item.Top), int(item.Right-item.Left), int(item.Bottom-item.Top)
	if paint.Kind == "progress" {
		fillRoundedUI(item.HDC, x, y, w, h, h/2, uiBorder)
		if paint.Percent > 0 {
			width := w * paint.Percent / 100
			if width < 1 {
				width = 1
			}
			fillRoundedUI(item.HDC, x, y, width, h, h/2, uiBlue)
		}
		return true
	}
	if paint.Kind == "card" {
		fillRoundedUI(item.HDC, x, y, w, h, scaled(10, paint.DPI), uiSurface)
		font, _, _ := uiUser.NewProc("SendMessageW").Call(item.HwndItem, 0x0031, 0, 0)
		previous, _, _ := uiGDI.NewProc("SelectObject").Call(item.HDC, font)
		defer uiGDI.NewProc("SelectObject").Call(item.HDC, previous)
		uiGDI.NewProc("SetBkMode").Call(item.HDC, 1)
		uiGDI.NewProc("SetTextColor").Call(item.HDC, colorRef(uiInk))
		text := make([]uint16, 32768)
		count, _, _ := uiUser.NewProc("GetWindowTextW").Call(item.HwndItem, uintptr(unsafe.Pointer(&text[0])), uintptr(len(text)))
		bounds.Left += int32(scaled(16, paint.DPI))
		bounds.Right -= int32(scaled(16, paint.DPI))
		uiUser.NewProc("DrawTextW").Call(item.HDC, uintptr(unsafe.Pointer(&text[0])), count, uintptr(unsafe.Pointer(&bounds)), dtVCenter|dtSingleLine|0x4000|0x0800)
		return true
	}
	fill, border, textColor := uint32(uiWhite), uint32(uiBorder), uint32(uiInk)
	if paint.Primary {
		fill, border, textColor = uiBlue, uiBlue, uiWhite
	}
	if uiHotButtons[item.HwndItem] {
		if paint.Primary {
			fill, border = uiBlueHover, uiBlueHover
		} else {
			fill = uiSurface
			border = 0xCBD5E1
		}
	}
	if item.ItemState&odsSelected != 0 {
		if paint.Primary {
			fill, border = uiBluePressed, uiBluePressed
		} else {
			fill = 0xF1F5F9
		}
	}
	if item.ItemState&0x0004 != 0 {
		fill, border, textColor = 0xF1F5F9, uiBorder, 0x94A3B8
	}
	radius := scaled(10, paint.DPI)
	thickness := scaled(1, paint.DPI)
	if thickness < 1 {
		thickness = 1
	}
	if item.ItemState&0x0010 != 0 {
		border = 0x93C5FD
		thickness = scaled(2, paint.DPI)
	}
	fillRoundedUI(item.HDC, x, y, w, h, radius, border)
	fillRoundedUI(item.HDC, x+thickness, y+thickness, w-2*thickness, h-2*thickness, radius-thickness, fill)
	font, _, _ := uiUser.NewProc("SendMessageW").Call(item.HwndItem, 0x0031, 0, 0)
	previous, _, _ := uiGDI.NewProc("SelectObject").Call(item.HDC, font)
	defer uiGDI.NewProc("SelectObject").Call(item.HDC, previous)
	uiGDI.NewProc("SetBkMode").Call(item.HDC, 1)
	uiGDI.NewProc("SetTextColor").Call(item.HDC, colorRef(textColor))
	text := make([]uint16, 256)
	count, _, _ := uiUser.NewProc("GetWindowTextW").Call(item.HwndItem, uintptr(unsafe.Pointer(&text[0])), uintptr(len(text)))
	uiUser.NewProc("DrawTextW").Call(item.HDC, uintptr(unsafe.Pointer(&text[0])), count, uintptr(unsafe.Pointer(&bounds)), dtCenter|dtVCenter|dtSingleLine|0x0800)
	return true
}

func fillRoundedUI(dc uintptr, x, y, width, height, radius int, color uint32) {
	if width <= 0 || height <= 0 {
		return
	}
	if radius > width/2 {
		radius = width / 2
	}
	if radius > height/2 {
		radius = height / 2
	}
	if radius < 0 {
		radius = 0
	}
	if uiGraphicsToken == 0 {
		rect := installerRect{int32(x), int32(y), int32(x + width), int32(y + height)}
		uiUser.NewProc("FillRect").Call(dc, uintptr(unsafe.Pointer(&rect)), uiBrush(color))
		return
	}
	var graphics, path, brush uintptr
	if result, _, _ := uiPlus.NewProc("GdipCreateFromHDC").Call(dc, uintptr(unsafe.Pointer(&graphics))); result != 0 {
		return
	}
	defer uiPlus.NewProc("GdipDeleteGraphics").Call(graphics)
	uiPlus.NewProc("GdipSetSmoothingMode").Call(graphics, 4)
	uiPlus.NewProc("GdipSetPixelOffsetMode").Call(graphics, 4)
	uiPlus.NewProc("GdipCreatePath").Call(0, uintptr(unsafe.Pointer(&path)))
	if path == 0 {
		return
	}
	defer uiPlus.NewProc("GdipDeletePath").Call(path)
	uiPlus.NewProc("GdipCreateSolidFill").Call(uintptr(0xFF000000|color), uintptr(unsafe.Pointer(&brush)))
	if brush == 0 {
		return
	}
	defer uiPlus.NewProc("GdipDeleteBrush").Call(brush)
	line := func(x1, y1, x2, y2 int) {
		uiPlus.NewProc("GdipAddPathLineI").Call(path, uintptr(x1), uintptr(y1), uintptr(x2), uintptr(y2))
	}
	curve := func(x1, y1, x2, y2, x3, y3, x4, y4 int) {
		uiPlus.NewProc("GdipAddPathBezierI").Call(path, uintptr(x1), uintptr(y1), uintptr(x2), uintptr(y2), uintptr(x3), uintptr(y3), uintptr(x4), uintptr(y4))
	}
	right, bottom := x+width, y+height
	c := (radius*5523 + 5000) / 10000
	line(x+radius, y, right-radius, y)
	curve(right-radius, y, right-radius+c, y, right, y+radius-c, right, y+radius)
	line(right, y+radius, right, bottom-radius)
	curve(right, bottom-radius, right, bottom-radius+c, right-radius+c, bottom, right-radius, bottom)
	line(right-radius, bottom, x+radius, bottom)
	curve(x+radius, bottom, x+radius-c, bottom, x, bottom-radius+c, x, bottom-radius)
	line(x, bottom-radius, x, y+radius)
	curve(x, y+radius, x, y+radius-c, x+radius-c, y, x+radius, y)
	uiPlus.NewProc("GdipClosePathFigure").Call(path)
	uiPlus.NewProc("GdipFillPath").Call(graphics, brush, path)
}
