//go:build windows

package main

import (
	"fmt"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"syscall"
	"testing"
	"time"
	"unsafe"
)

// This optional visual integration test builds the real controls on hidden
// windows. It never enters the application WM_CREATE, runs a command, registers
// a clipboard listener/hotkey, checks updates, or displays a desktop window.
// Only the print screen performs its normal read-only printer enumeration.
// Run with JTSN_UI_MODES_DIR set to an output directory.
func TestUIModesPreview(t *testing.T) {
	dir := os.Getenv("JTSN_UI_MODES_DIR")
	if dir == "" {
		t.Skip("optional native UI visual integration artifact")
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	t.Setenv("LOCALAPPDATA", t.TempDir())
	t.Setenv("APPDATA", t.TempDir())
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}
	if setDPI := user32.NewProc("SetThreadDpiAwarenessContext"); setDPI.Find() == nil {
		old, _, _ := setDPI.Call(^uintptr(3))
		if old != 0 {
			defer setDPI.Call(old)
		}
	}
	icc := INITCOMMONCONTROLSEX{DwSize: uint32(unsafe.Sizeof(INITCOMMONCONTROLSEX{})), DwICC: 0x21}
	procInitCommonControlsEx.Call(uintptr(unsafe.Pointer(&icc)))
	loadEmbeddedFont()
	initFonts()
	brushBg, brushPanel, brushSidebar = solidBrush(247, 249, 252), solidBrush(255, 255, 255), solidBrush(255, 255, 255)
	appIconBig, appIconSmall, appIconBrand = loadEmbeddedAppIcons()
	appBrandBitmap, toolBitmaps = loadEmbeddedBrandBitmap(), loadEmbeddedToolBitmaps()
	eyedropperIcon = loadEmbeddedEyedropperIcon(64)
	launcherRecentLoaded, launcherRecent = true, []int{ID_NAV_PDF, ID_NAV_IMAGE, ID_NAV_OCR}
	launcherHotkey = "Ctrl + Shift + Space"
	clipLoaded, clipConfig = true, defaultClipboardConfig()
	clipRecords = []clipboardRecord{
		{ID: "preview-text", Kind: "text", Text: "미리보기용 한국어 클립보드 기록입니다.", Favorite: true, Created: time.Date(2026, 1, 2, 10, 30, 0, 0, time.Local)},
		{ID: "preview-url", Kind: "url", Text: "https://example.com", Created: time.Date(2026, 1, 2, 10, 25, 0, 0, time.Local)},
	}

	instance, _, _ := procGetModuleHandleW.Call(0)
	class := p16(fmt.Sprintf("JTSNUIModesPreview_%d", os.Getpid()))
	printerReady := false
	settingsPreview := false
	ownerDraws := 0
	wnd := func(hwnd syscall.Handle, msg uint32, wParam, lParam uintptr) uintptr {
		switch msg {
		case WM_CREATE:
			return 0 // Deliberately exclude all real application startup.
		case WM_DRAWITEM, WM_CTLCOLORSTATIC, WM_CTLCOLOREDIT:
			if msg == WM_DRAWITEM {
				ownerDraws++
			}
			if settingsPreview {
				return settingsWndProc(hwnd, msg, wParam, lParam)
			}
			return wndProc(hwnd, msg, wParam, lParam)
		case WM_APP_PRINTERS:
			// Observe completion without copying machine-specific printer names.
			printerReady = true
			return 0
		case WM_PAINT:
			user32.NewProc("ValidateRect").Call(uintptr(hwnd), 0)
			return 0
		case WM_ERASEBKGND:
			return 1
		case 0x0318: // WM_PRINTCLIENT: production frame, arbitrary offscreen DC.
			restore := uiBeginPaintScale(syscall.Handle(wParam), hwnd)
			defer restore()
			if settingsPreview {
				paintSettingsFrame(hwnd, wParam, uiContentRect(hwnd))
			} else {
				paintWindowFrame(hwnd, wParam, uiClientRect(hwnd))
			}
			return 0
		case WM_COMMAND, WM_TIMER, WM_NOTIFY:
			return 0 // No commands, background capture, or native notification actions.
		}
		r, _, _ := procDefWindowProcW.Call(uintptr(hwnd), uintptr(msg), wParam, lParam)
		return r
	}
	wc := WNDCLASSEX{CbSize: uint32(unsafe.Sizeof(WNDCLASSEX{})), LpfnWndProc: syscall.NewCallback(wnd), HInstance: syscall.Handle(instance), LpszClassName: class, HbrBackground: brushBg}
	if ok, _, err := procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc))); ok == 0 {
		t.Fatalf("register preview window: %v", err)
	}
	defer user32.NewProc("UnregisterClassW").Call(uintptr(unsafe.Pointer(class)), instance)

	type screen struct {
		name                     string
		width, height, tool, pdf int
		mini, compact, settings  bool
	}
	screens := []screen{
		{name: "launcher-standard", width: 1160, height: 760 + APP_CHROME_HEIGHT},
		{name: "launcher-mini", width: 430, height: 790 + APP_CHROME_HEIGHT, mini: true},
		{name: "launcher-compact", width: 660, height: 690 + APP_CHROME_HEIGHT, compact: true},
	}
	for _, tool := range allLauncherTools() {
		if tool == ID_NAV_PDF {
			for _, mode := range []struct {
				name string
				id   int
			}{{"merge", PDF_MODE_MERGE}, {"split", PDF_MODE_SPLIT}, {"extract", PDF_MODE_EXTRACT}} {
				screens = append(screens, screen{name: "tool-pdf-" + mode.name, width: 1040, height: 800 + APP_CHROME_HEIGHT, tool: tool, pdf: mode.id})
			}
			continue
		}
		width, height := 1040, 800+APP_CHROME_HEIGHT
		if tool == ID_NAV_COLOR {
			width, height = 438, 550+APP_CHROME_HEIGHT
		}
		screens = append(screens, screen{name: fmt.Sprintf("tool-%d", tool), width: width, height: height, tool: tool})
	}
	screens = append(screens, screen{name: "settings", width: 560, height: 610, settings: true})
	for _, dpi := range []uint32{96, 144, 192} {
		for _, s := range screens {
			// At 200%, also exercise native scrolling on a small work area.
			if dpi == 192 && (s.settings || s.tool != 0 && s.tool != ID_NAV_IMAGE) {
				continue
			}
			t.Run(fmt.Sprintf("%s-%d", s.name, dpi*100/96), func(t *testing.T) {
				runtime.LockOSThread()
				defer runtime.UnlockOSThread()
				if setDPI := user32.NewProc("SetThreadDpiAwarenessContext"); setDPI.Find() == nil {
					old, _, _ := setDPI.Call(^uintptr(3))
					if old != 0 {
						defer setDPI.Call(old)
					}
				}
				launcherMini, launcherCompact = s.mini, s.compact
				launcherCategory, launcherSearchQuery, launcherSearchHandle = ID_SIDE_FAVORITES, "", 0
				launcherFavoriteEditing, launcherBuilt = false, false
				launcherControls, dynamicControls, inputFrames = nil, nil, nil
				settingsPreview, printerReady = s.settings, false
				launchMode = ""
				if s.tool != 0 {
					launchMode = "preview"
				}
				width, height := uiScale(s.width, dpi), uiScale(s.height, dpi)
				if dpi == 192 {
					width, height = min(width, 1080), min(height, 760)
				}
				h, _, err := procCreateWindowExW.Call(0, uintptr(unsafe.Pointer(class)), uintptr(unsafe.Pointer(p16("JTSN hidden renderer"))), WS_POPUP,
					0, 0, uintptr(width), uintptr(height), 0, 0, instance, 0)
				if h == 0 {
					t.Fatalf("create hidden window: %v", err)
				}
				hwnd := syscall.Handle(h)
				defer func() {
					if s.tool == ID_NAV_CLIP {
						shutdownClipboardTool()
					}
					procDestroyWindow.Call(h)
					uiDPIMu.Lock()
					for child, layout := range uiLayouts {
						if child == hwnd || layout.parent == hwnd {
							delete(uiLayouts, child)
						}
					}
					delete(uiScrollWindows, hwnd)
					uiDPIMu.Unlock()
					mainHWND, settingsHWND = 0, 0
				}()
				uiDPIMu.Lock()
				uiLayouts[hwnd] = uiWindowLayout{rect: RECT{0, 0, int32(s.width), int32(s.height)}, dpi: dpi}
				uiDPIMu.Unlock()
				if s.settings {
					mainHWND, settingsHWND = 0, hwnd
					// This settings-only constructor creates controls; unlike the app
					// WM_CREATE it starts no monitors, services, or global hotkeys.
					settingsWndProc(hwnd, WM_CREATE, 0, 0)
				} else {
					mainHWND = hwnd
					if s.tool == 0 {
						buildLauncher(hwnd)
					} else {
						pdfMode = s.pdf
						renderTool(s.tool)
						if s.tool == ID_NAV_CLIP {
							procKillTimer.Call(h, ID_TIMER_CLIPBOARD)
						}
						if s.tool == ID_NAV_PRINT {
							previewAwaitPrinter(t, &printerReady)
							comboReset(comboMain)
							comboAdd(comboMain, "예시 프린터")
							comboSelect(comboMain, 0)
							setText(statusHandle, "프린터를 선택하고 인쇄할 파일을 추가하세요.")
						}
					}
				}
				if visible, _, _ := procIsWindowVisible.Call(h); visible != 0 {
					t.Fatal("preview window must remain hidden")
				}
				children := previewChildren(hwnd)
				if len(children) == 0 {
					t.Fatal("production builder created no controls")
				}
				for _, child := range children {
					if !previewOwnVisible(child) {
						continue
					}
					r := previewChildRect(child, hwnd)
					if r.Left < 0 || r.Top < 0 || r.Right > int32(uiScale(s.width, dpi))+1 || r.Bottom > int32(uiScale(s.height, dpi))+1 {
						t.Errorf("control %q id=%d clips design canvas: %+v", getText(child), buttonIDs[child], r)
					}
				}
				if dpi == 192 {
					uiEnableScrollWindow(hwnd, APP_CHROME_HEIGHT)
				}
				for _, end := range []bool{false, true} {
					if end && dpi != 192 {
						break
					}
					suffix := ""
					if dpi == 192 {
						suffix = "-scroll-top"
						if end {
							uiSetScrollOffset(hwnd, 100000, 100000)
							suffix = "-scroll-bottom"
						}
					}
					path := filepath.Join(dir, fmt.Sprintf("%s-%d%s.png", s.name, dpi*100/96, suffix))
					previewCapture(t, hwnd, children, &ownerDraws, path)
				}
			})
		}
	}
}

func previewCapture(t *testing.T, hwnd syscall.Handle, children []syscall.Handle, draws *int, path string) {
	t.Helper()
	var client RECT
	procGetClientRect.Call(uintptr(hwnd), uintptr(unsafe.Pointer(&client)))
	canvas := newPreviewDIB(t, int(client.Right), int(client.Bottom))
	defer canvas.close()
	procSendMessageW.Call(uintptr(hwnd), 0x0318, canvas.dc, 0)
	// Preserve the actual frame pixels under transparent native labels.
	for _, child := range children {
		if !previewOwnVisible(child) {
			continue
		}
		r := previewChildRect(child, hwnd)
		w, h := int(r.Right-r.Left), int(r.Bottom-r.Top)
		if w < 1 || h < 1 {
			continue
		}
		clip := RECT{Right: int32(w), Bottom: int32(h)}
		region, _, _ := procUICreateRectRgn.Call(0, 0, 0, 0)
		kind, _, _ := user32.NewProc("GetWindowRgn").Call(uintptr(child), region)
		if kind != 0 {
			gdi32.NewProc("GetRgnBox").Call(region, uintptr(unsafe.Pointer(&clip)))
		}
		procDeleteObject.Call(region)
		if clip.Right <= clip.Left || clip.Bottom <= clip.Top {
			continue
		}
		if r.Top+clip.Top < int32(uiScale(APP_CHROME_HEIGHT, uiWindowDPI(hwnd))) && hwnd == mainHWND {
			uiDPIMu.RLock()
			_, scrolling := uiScrollWindows[hwnd]
			uiDPIMu.RUnlock()
			if scrolling {
				t.Errorf("native control %q region overlaps fixed chrome", getText(child))
			}
		}
		part := newPreviewDIB(t, w, h)
		procBitBlt.Call(part.dc, 0, 0, uintptr(w), uintptr(h), canvas.dc, uintptr(r.Left), uintptr(r.Top), SRCCOPY)
		before := *draws
		// PRF_CLIENT|PRF_ERASEBKGND|PRF_CHILDREN. Omit PRF_CHECKVISIBLE
		// so the real native controls can print while their parent stays hidden.
		procSendMessageW.Call(uintptr(child), 0x0317, part.dc, 4|8|16)
		if _, owner := buttonKinds[child]; owner && *draws == before {
			t.Errorf("owner drawing was not invoked for %q", getText(child))
		}
		procBitBlt.Call(canvas.dc, uintptr(r.Left+clip.Left), uintptr(r.Top+clip.Top), uintptr(clip.Right-clip.Left), uintptr(clip.Bottom-clip.Top), part.dc, uintptr(clip.Left), uintptr(clip.Top), SRCCOPY)
		part.close()
	}
	canvas.save(t, path)
	t.Logf("%s: %d native controls, %dx%d pixels", path, len(children), canvas.width, canvas.height)
}

func previewAwaitPrinter(t *testing.T, ready *bool) {
	t.Helper()
	peek := user32.NewProc("PeekMessageW")
	deadline := time.Now().Add(20 * time.Second)
	for !*ready && time.Now().Before(deadline) {
		var msg MSG
		for {
			available, _, _ := peek.Call(uintptr(unsafe.Pointer(&msg)), 0, 0, 0, 1)
			if available == 0 {
				break
			}
			procTranslateMessage.Call(uintptr(unsafe.Pointer(&msg)))
			procDispatchMessageW.Call(uintptr(unsafe.Pointer(&msg)))
		}
		if !*ready {
			time.Sleep(10 * time.Millisecond)
		}
	}
	if !*ready {
		t.Fatal("read-only printer enumeration did not finish in 20 seconds")
	}
}

func previewOwnVisible(hwnd syscall.Handle) bool {
	style, _, _ := procGetWindowLongPtrClip.Call(uintptr(hwnd), ^uintptr(15)) // GWL_STYLE -16
	return uint32(style)&WS_VISIBLE != 0
}

func previewChildren(hwnd syscall.Handle) []syscall.Handle {
	uiDPIMu.RLock()
	defer uiDPIMu.RUnlock()
	var result []syscall.Handle
	for child, layout := range uiLayouts {
		if layout.child && layout.parent == hwnd {
			result = append(result, child)
		}
	}
	// Stable paint order follows geometry rather than randomized Go map order.
	sort.Slice(result, func(i, j int) bool {
		a, b := uiLayouts[result[i]].rect, uiLayouts[result[j]].rect
		if a.Top == b.Top {
			return a.Left < b.Left
		}
		return a.Top < b.Top
	})
	return result
}

func previewChildRect(child, parent syscall.Handle) RECT {
	var r RECT
	procGetWindowRect.Call(uintptr(child), uintptr(unsafe.Pointer(&r)))
	user32.NewProc("MapWindowPoints").Call(0, uintptr(parent), uintptr(unsafe.Pointer(&r)), 2)
	return r
}

type previewDIB struct {
	dc, bitmap, old, bits uintptr
	width, height         int
}

func newPreviewDIB(t *testing.T, width, height int) *previewDIB {
	t.Helper()
	screen, _, _ := procGetDC.Call(0)
	defer procReleaseDC.Call(0, screen)
	dc, _, _ := procCreateCompatibleDC.Call(screen)
	info := BITMAPINFO{BmiHeader: BITMAPINFOHEADER{BiSize: uint32(unsafe.Sizeof(BITMAPINFOHEADER{})), BiWidth: int32(width), BiHeight: -int32(height), BiPlanes: 1, BiBitCount: 32}}
	var bits uintptr
	bmp, _, _ := procQuickCreateDIBSection.Call(screen, uintptr(unsafe.Pointer(&info)), 0, uintptr(unsafe.Pointer(&bits)), 0, 0)
	if dc == 0 || bmp == 0 {
		t.Fatal("allocate offscreen DIB")
	}
	old, _, _ := procSelectObject.Call(dc, bmp)
	return &previewDIB{dc: dc, bitmap: bmp, old: old, bits: bits, width: width, height: height}
}
func (d *previewDIB) close() {
	procSelectObject.Call(d.dc, d.old)
	procDeleteObject.Call(d.bitmap)
	procDeleteDC.Call(d.dc)
}
func (d *previewDIB) save(t *testing.T, path string) {
	t.Helper()
	procQuickGdiFlush.Call()
	data := unsafe.Slice((*byte)(winPtr(d.bits)), d.width*d.height*4)
	out := image.NewRGBA(image.Rect(0, 0, d.width, d.height))
	for i := 0; i < len(data); i += 4 {
		out.Pix[i], out.Pix[i+1], out.Pix[i+2], out.Pix[i+3] = data[i+2], data[i+1], data[i], 255
	}
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := png.Encode(f, out); err != nil {
		t.Fatal(err)
	}
}
