//go:build windows

package main

import (
	"fmt"
	"runtime"
	"syscall"
	"testing"
	"unsafe"
)

func TestUIQuickSurfaceHasPremultipliedSmoothInnerAndOuterEdges(t *testing.T) {
	for _, dpi := range []uint32{96, 120, 144, 192, 288} {
		side := uiScale(quickOuterDiameter, dpi)
		pixels := make([]byte, side*side*4)
		for i := 0; i < len(pixels); i += 4 {
			pixels[i], pixels[i+1], pixels[i+2] = 250, 252, 255
		}
		quickApplySurfaceAlpha(pixels, side, dpi)
		partial := 0
		for i := 0; i < len(pixels); i += 4 {
			a := pixels[i+3]
			if pixels[i] > a || pixels[i+1] > a || pixels[i+2] > a {
				t.Fatalf("%d DPI has non-premultiplied RGB at pixel %d", dpi, i/4)
			}
			if a > 0 && a < 255 {
				partial++
			}
		}
		if partial < 100 {
			t.Fatalf("%d DPI has a binary jagged ring silhouette", dpi)
		}
		if quickRingCoverage(side/2, side/2, dpi) != 0 || quickRingCoverage(0, 0, dpi) != 0 {
			t.Fatalf("%d DPI filled the transparent center or corners", dpi)
		}
		if quickRingCoverage(side/2, uiScale(30, dpi), dpi) != 255 {
			t.Fatalf("%d DPI lost its opaque ring body", dpi)
		}
	}
}

func uiToolTestWindow(t *testing.T, width, height int) syscall.Handle {
	t.Helper()
	hInst, _, _ := procGetModuleHandleW.Call(0)
	raw, _, _ := procCreateWindowExW.Call(0, uintptr(unsafe.Pointer(p16("STATIC"))), 0, WS_POPUP, 0, 0, uintptr(width), uintptr(height), 0, 0, hInst, 0)
	if raw == 0 {
		t.Fatal("could not create hidden test window")
	}
	hwnd := syscall.Handle(raw)
	uiTrackWindow(hwnd, 0, WS_POPUP, 0, 0, width, height)
	t.Cleanup(func() { procDestroyWindow.Call(raw) })
	return hwnd
}

func TestUIQuickLauncherRebuildsItsNativeSurfaceOnDPIChange(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	oldHWND, oldTools, oldHover := quickHWND, quickMenuTools, quickHover
	defer func() { quickHWND, quickMenuTools, quickHover = oldHWND, oldTools, oldHover }()
	if !ensureQuickLauncherClass() {
		t.Fatal("could not register ring test class")
	}
	quickMenuTools = []int{ID_NAV_PDF, ID_NAV_OCR}
	hwnd := createWindow(0x00080000, quickClassName, "", WS_POPUP, 0, 0, quickOuterDiameter, quickOuterDiameter, 0, 0)
	if hwnd == 0 {
		t.Fatal("could not create hidden layered ring")
	}
	defer procDestroyWindow.Call(uintptr(hwnd))
	quickHWND = hwnd
	for _, dpi := range []uint32{96, 144, 192, 120} {
		side := int32(uiScale(quickOuterDiameter, dpi))
		suggested := RECT{10, 10, 10 + side, 10 + side}
		procSendMessageW.Call(uintptr(hwnd), WM_DPICHANGED, uintptr(dpi)|uintptr(dpi)<<16, uintptr(unsafe.Pointer(&suggested)))
		if got := uiWindowDPI(hwnd); got != dpi {
			t.Fatalf("ring kept stale %d DPI after transition to %d", got, dpi)
		}
		var rect RECT
		procGetWindowRect.Call(uintptr(hwnd), uintptr(unsafe.Pointer(&rect)))
		if rect.Right-rect.Left != side || rect.Bottom-rect.Top != side {
			t.Fatalf("%d DPI ring surface resized incorrectly: %+v", dpi, rect)
		}
		if !presentQuickLauncher(hwnd) {
			t.Fatalf("%d DPI layered surface could not be presented", dpi)
		}
		// Device coordinates must still select the same logical segment.
		x, y := uiScale(195, dpi), uiScale(65, dpi)
		procSendMessageW.Call(uintptr(hwnd), quickWMMouseMove, 0, uintptr(uint32(uint16(x)))|uintptr(uint32(uint16(y)))<<16)
		if quickHover != 0 {
			t.Fatalf("%d DPI pointer missed the visible top segment", dpi)
		}
		procSendMessageW.Call(uintptr(hwnd), quickWMMouseLeave, 0, 0)
		if quickHover != -1 {
			t.Fatal("ring hover did not clear when the pointer left")
		}
	}
}

func TestUIPDFHighResolutionThumbnailKeepsLogicalSize(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	thumb := &pdfThumb{Width: 384, Height: 348, Stride: 384 * 4, Pixels: make([]byte, 384*348*4)}
	for i := 0; i < len(thumb.Pixels); i += 4 {
		thumb.Pixels[i], thumb.Pixels[i+1], thumb.Pixels[i+2], thumb.Pixels[i+3] = 235, 99, 37, 255
	}
	for _, dpi := range []uint32{96, 144, 192, 288} {
		dc, pixel := uiTestCanvas(t, 460, 420)
		restore := uiBeginPaintScaleAtDPI(dc, dpi)
		pdfDrawThumb(dc, thumb, 12, 12)
		restore()
		if pixel(uiScale(70, dpi), uiScale(60, dpi)) != uiAccentColor {
			t.Fatalf("%d DPI PDF preview lost page pixels", dpi)
		}
		if pixel(uiScale(142, dpi), uiScale(60, dpi)) != rgb(255, 255, 255) || pixel(uiScale(70, dpi), uiScale(130, dpi)) != rgb(255, 255, 255) {
			t.Fatalf("%d DPI PDF bitmap escaped its 128x116 logical cell", dpi)
		}
	}
}

func TestUIOCRPreviewPaintDoesNotResizeControlOrConsumeBitmap(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	parent := uiToolTestWindow(t, 440, 240)
	child := createWindow(0, "STATIC", "", WS_CHILD, 0, 0, 400, 200, parent, 0)
	if child == 0 {
		t.Fatal("could not create hidden OCR preview")
	}
	info := BITMAPINFO{BmiHeader: BITMAPINFOHEADER{BiSize: uint32(unsafe.Sizeof(BITMAPINFOHEADER{})), BiWidth: 1200, BiHeight: -600, BiPlanes: 1, BiBitCount: 32}}
	var bits uintptr
	bitmap, _, _ := procQuickCreateDIBSection.Call(0, uintptr(unsafe.Pointer(&info)), 0, uintptr(unsafe.Pointer(&bits)), 0, 0)
	if bitmap == 0 {
		t.Fatal("could not allocate high resolution OCR fixture")
	}
	defer procDeleteObject.Call(bitmap)
	pixels := unsafe.Slice((*byte)(winPtr(bits)), 1200*600*4)
	for i := 0; i < len(pixels); i += 4 {
		pixels[i], pixels[i+1], pixels[i+2], pixels[i+3] = 235, 99, 37, 255
	}
	oldPreview := ocrPreview
	ocrPreview = syscall.Handle(bitmap)
	defer func() { ocrPreview = oldPreview }()
	for _, dpi := range []uint32{96, 144, 192} {
		suggested := RECT{0, 0, int32(uiScale(440, dpi)), int32(uiScale(240, dpi))}
		uiHandleDPIChange(parent, uintptr(dpi), uintptr(unsafe.Pointer(&suggested)))
		var before, after RECT
		procGetClientRect.Call(uintptr(child), uintptr(unsafe.Pointer(&before)))
		dc, pixel := uiTestCanvas(t, 840, 440)
		ocrPaintPreview(dc, child)
		procGetClientRect.Call(uintptr(child), uintptr(unsafe.Pointer(&after)))
		if before != after || after.Right != int32(uiScale(400, dpi)) || after.Bottom != int32(uiScale(200, dpi)) {
			t.Fatalf("OCR bitmap replaced the control layout at %d DPI: %+v -> %+v", dpi, before, after)
		}
		if pixel(uiScale(200, dpi), uiScale(100, dpi)) != uiAccentColor {
			t.Fatalf("OCR preview failed to draw at %d DPI", dpi)
		}
		if pixel(uiScale(402, dpi), uiScale(100, dpi)) != rgb(255, 255, 255) {
			t.Fatal("OCR preview covered neighboring controls")
		}
		if objectType, _, _ := gdi32.NewProc("GetObjectType").Call(bitmap); objectType != 7 { // OBJ_BITMAP
			t.Fatal("painting released the owned OCR bitmap")
		}
	}
}

func TestUIOriginalBrandUsesTransparentHighResolutionAsset(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	dc, pixel := uiTestCanvas(t, 256, 256)
	if !drawGeneratedBrand(dc, 16, 16, 224) {
		t.Fatal("original PNG mark could not be rendered")
	}
	if pixel(0, 0) != rgb(255, 255, 255) {
		t.Fatal("brand painted outside its bounds")
	}
	if uiOriginalBrandRaster.width <= 112 {
		t.Fatal("brand unexpectedly used its low resolution BMP fallback")
	}
}

func TestUIClipboardDPIRefreshPreservesSelectionAndVisibleRecord(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	controls := INITCOMMONCONTROLSEX{DwSize: uint32(unsafe.Sizeof(INITCOMMONCONTROLSEX{})), DwICC: 1}
	procInitCommonControlsEx.Call(uintptr(unsafe.Pointer(&controls)))
	parent := uiToolTestWindow(t, 440, 240)
	list := createWindow(0, "SysListView32", "", WS_CHILD|LVS_REPORT|LVS_SHOWSELALWAYS, 0, 0, 400, 210, parent, 0)
	if list == 0 {
		t.Fatal("could not create hidden clipboard ListView")
	}
	for i, label := range []string{"별표", "내용", "종류", "시간", "삭제"} {
		listViewAddColumn(list, i, label, 90)
	}
	oldList, oldSearch, oldToggle, oldStatus := clipList, clipSearch, clipToggleButton, statusHandle
	oldRecords, oldFiltered, oldFilter, oldImages := clipRecords, clipFiltered, clipFilter, clipImageList
	clipList, clipSearch, clipToggleButton, statusHandle = list, 0, 0, 0
	clipRecords, clipFiltered, clipFilter, clipImageList = nil, nil, "all", 0
	defer func() {
		procSendMessageW.Call(uintptr(list), LVM_SETIMAGELIST_CLIP, LVSIL_SMALL_CLIP, 0)
		if clipImageList != 0 {
			procImageListDestroyClip.Call(clipImageList)
		}
		clipList, clipSearch, clipToggleButton, statusHandle = oldList, oldSearch, oldToggle, oldStatus
		clipRecords, clipFiltered, clipFilter, clipImageList = oldRecords, oldFiltered, oldFilter, oldImages
	}()
	for i := 0; i < 40; i++ {
		clipRecords = append(clipRecords, clipboardRecord{ID: fmt.Sprintf("record-%02d", i), Kind: "text", Text: fmt.Sprintf("가상 기록 %d", i)})
	}
	refreshClipboardList()
	selected := LVITEMW{StateMask: 3, State: 3, IItem: 7}
	procSendMessageW.Call(uintptr(list), LVM_SETITEMSTATE, 7, uintptr(unsafe.Pointer(&selected)))
	var row RECT
	procSendMessageW.Call(uintptr(list), 0x100e, 0, uintptr(unsafe.Pointer(&row)))
	procSendMessageW.Call(uintptr(list), 0x1014, 0, uintptr(5*(row.Bottom-row.Top)))
	top, _, _ := procSendMessageW.Call(uintptr(list), 0x1027, 0, 0)
	if top == 0 {
		t.Fatal("fixture did not scroll to a later record")
	}
	topID := clipFiltered[top].ID
	for _, dpi := range []uint32{144, 192, 96} {
		suggested := RECT{0, 0, int32(uiScale(440, dpi)), int32(uiScale(240, dpi))}
		uiHandleDPIChange(parent, uintptr(dpi), uintptr(unsafe.Pointer(&suggested)))
		refreshClipboardList()
		index := selectedClipboardIndex()
		if index < 0 || clipFiltered[index].ID != "record-07" {
			t.Fatalf("%d DPI lost selected clipboard record", dpi)
		}
		top, _, _ = procSendMessageW.Call(uintptr(list), 0x1027, 0, 0)
		if clipFiltered[top].ID != topID {
			t.Fatalf("%d DPI moved visible record from %s to %s", dpi, topID, clipFiltered[top].ID)
		}
		var width, height int32
		comctl32.NewProc("ImageList_GetIconSize").Call(clipImageList, uintptr(unsafe.Pointer(&width)), uintptr(unsafe.Pointer(&height)))
		if width != int32(uiScale(48, dpi)) || height != width {
			t.Fatalf("%d DPI retained stale thumbnail size %dx%d", dpi, width, height)
		}
	}
	clipRecords = append([]clipboardRecord{{ID: "new-record", Kind: "text", Text: "새 가상 기록"}}, clipRecords...)
	refreshClipboardList()
	index := selectedClipboardIndex()
	if index != 8 || clipFiltered[index].ID != "record-07" {
		t.Fatal("incoming records changed selection identity")
	}
	top, _, _ = procSendMessageW.Call(uintptr(list), 0x1027, 0, 0)
	if clipFiltered[top].ID != topID {
		t.Fatal("incoming records changed the visible record")
	}
}
