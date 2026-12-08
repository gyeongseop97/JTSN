//go:build windows

package main

import (
	"image"
	"image/png"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"unsafe"
)

func TestInstallerSelectsNotoSansKR(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	ensureInstallerUIResources()
	dc, _, _ := uiUser.NewProc("GetDC").Call(0)
	if dc == 0 {
		t.Fatal("could not create a font inspection context")
	}
	defer uiUser.NewProc("ReleaseDC").Call(0, dc)
	surface := newInstallerSurface(0, 680, 500)
	defer surface.release()
	for _, weight := range []int{400, 500, 600} {
		font := surface.font(15, weight)
		previous, _, _ := uiGDI.NewProc("SelectObject").Call(dc, font)
		name := make([]uint16, 128)
		count, _, _ := uiGDI.NewProc("GetTextFaceW").Call(dc, uintptr(len(name)), uintptr(unsafe.Pointer(&name[0])))
		uiGDI.NewProc("SelectObject").Call(dc, previous)
		if count == 0 {
			t.Fatal("GetTextFaceW returned no selected font")
		}
		actual := syscall.UTF16ToString(name)
		if !strings.EqualFold(actual, "Noto Sans KR") {
			t.Fatalf("weight %d selected %q instead of Noto Sans KR", weight, actual)
		}
		t.Logf("weight %d selected %s", weight, actual)
	}
}

// This renders actual installer controls to an offscreen bitmap. It never
// installs JTSN, checks updates, or opens a visible window.
func TestInstallerUISnapshot(t *testing.T) {
	directory := os.Getenv("JTSN_UI_SNAPSHOT_DIR")
	if directory == "" {
		t.Skip("set JTSN_UI_SNAPSHOT_DIR for offscreen visual inspection")
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	configureInstallerDPI()
	ensureInstallerUIResources()
	if err := os.MkdirAll(directory, 0755); err != nil {
		t.Fatal(err)
	}
	for _, dpi := range []uint32{96, 144} {
		for _, variant := range []string{"installer", "updater"} {
			suffix := map[uint32]string{96: "100", 144: "150"}[dpi]
			t.Run(variant+suffix, func(t *testing.T) {
				callback := syscall.NewCallback(func(hwnd uintptr, message uint32, wp, lp uintptr) uintptr {
					switch message {
					case wmDrawItem:
						if drawModernButton(lp) {
							return 1
						}
					case wmCtlColorStatic, wmCtlColorEdit:
						return installerControlColor(wp, lp)
					}
					result, _, _ := uiUser.NewProc("DefWindowProcW").Call(hwnd, uintptr(message), wp, lp)
					return result
				})
				width, height := 680, 500
				if variant == "updater" {
					width, height = 620, 326
				}
				surface, err := createInstallerWindow("JTSNUIRender"+variant+suffix, "JTSN installer snapshot", width, height, 0, callback)
				if err != nil {
					t.Fatal(err)
				}
				defer surface.release()
				defer uiUser.NewProc("DestroyWindow").Call(surface.Handle)
				surface.DPI = dpi
				if variant == "installer" {
					layoutInstallWizard(surface, `C:\Users\사용자\AppData\Local\Programs\JTSN\JTSN.exe`)
					uiUser.NewProc("SendMessageW").Call(progressHWND, pbmSetPos, 42, 0)
				} else {
					layoutUpdateProgress(surface, release{Tag: "v5.83"})
					uiUser.NewProc("SendMessageW").Call(updateBarHWND, pbmSetPos, 64, 0)
					uiUser.NewProc("SetWindowTextW").Call(updatePctHWND, uintptr(unsafe.Pointer(p16("64%"))))
				}
				captureInstallerSurface(t, surface, filepath.Join(directory, variant+"-ui-"+suffix+".png"), variant)
			})
		}
	}
}

func captureInstallerSurface(t *testing.T, surface *installerSurface, path, variant string) {
	t.Helper()
	dpi := surface.DPI
	width, height := scaled(surface.Width, dpi), scaled(surface.Height, dpi)
	uiUser.NewProc("SetWindowPos").Call(surface.Handle, 0, 0, 0, uintptr(width+32), uintptr(height+64), 0x0016)
	screen, _, _ := uiUser.NewProc("GetDC").Call(0)
	defer uiUser.NewProc("ReleaseDC").Call(0, screen)
	dc, _, _ := uiGDI.NewProc("CreateCompatibleDC").Call(screen)
	if dc == 0 {
		t.Fatal("memory DC failed")
	}
	defer uiGDI.NewProc("DeleteDC").Call(dc)
	bitmapInfo := struct {
		Size                         uint32
		Width, Height                int32
		Planes, BitCount             uint16
		Compression, SizeImage       uint32
		XPelsPerMeter, YPelsPerMeter int32
		ColorsUsed, ColorsImportant  uint32
	}{Size: 40, Width: int32(width), Height: -int32(height), Planes: 1, BitCount: 32}
	var pixels uintptr
	bitmap, _, _ := uiGDI.NewProc("CreateDIBSection").Call(dc, uintptr(unsafe.Pointer(&bitmapInfo)), 0, uintptr(unsafe.Pointer(&pixels)), 0, 0)
	if bitmap == 0 || pixels == 0 {
		t.Fatal("offscreen bitmap failed")
	}
	defer uiGDI.NewProc("DeleteObject").Call(bitmap)
	previous, _, _ := uiGDI.NewProc("SelectObject").Call(dc, bitmap)
	defer uiGDI.NewProc("SelectObject").Call(dc, previous)
	bounds := installerRect{Right: int32(width), Bottom: int32(height)}
	uiUser.NewProc("FillRect").Call(dc, uintptr(unsafe.Pointer(&bounds)), uiBrush(uiWhite))
	var windowRect installerRect
	var clientOrigin installerPoint
	uiUser.NewProc("GetWindowRect").Call(surface.Handle, uintptr(unsafe.Pointer(&windowRect)))
	uiUser.NewProc("ClientToScreen").Call(surface.Handle, uintptr(unsafe.Pointer(&clientOrigin)))
	uiGDI.NewProc("SetViewportOrgEx").Call(dc, uintptr(windowRect.Left-clientOrigin.X), uintptr(windowRect.Top-clientOrigin.Y), 0)
	uiUser.NewProc("SendMessageW").Call(surface.Handle, 0x0317, dc, 0x001C)
	uiGDI.NewProc("GdiFlush").Call()
	raw := make([]byte, width*height*4)
	uiKernel.NewProc("RtlMoveMemory").Call(uintptr(unsafe.Pointer(&raw[0])), pixels, uintptr(len(raw)))
	canvas := image.NewRGBA(image.Rect(0, 0, width, height))
	for i := 0; i < len(raw); i += 4 {
		canvas.Pix[i], canvas.Pix[i+1], canvas.Pix[i+2], canvas.Pix[i+3] = raw[i+2], raw[i+1], raw[i], 255
	}
	sampleX, sampleY := 540, 450
	if variant == "updater" {
		sampleX, sampleY = 100, 248
	}
	sample := canvas.RGBAAt(scaled(sampleX, dpi), scaled(sampleY, dpi))
	if sample.R != 0x25 || sample.G != 0x63 || sample.B != 0xEB {
		t.Fatalf("control did not render at its expected position: %v", sample)
	}
	if variant == "installer" {
		partial := 0
		for y := scaled(434, dpi); y < scaled(444, dpi); y++ {
			for x := scaled(524, dpi); x < scaled(534, dpi); x++ {
				pixel := canvas.RGBAAt(x, y)
				if pixel.R > 0x25 && pixel.R < 0xFF && pixel.G > 0x63 && pixel.G < 0xFF && pixel.B >= 0xEB {
					partial++
				}
			}
		}
		if partial == 0 {
			t.Fatal("rounded button corner has no antialiased edge pixels")
		}
	}
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	if err = png.Encode(file, canvas); err != nil {
		file.Close()
		t.Fatal(err)
	}
	if err = file.Close(); err != nil {
		t.Fatal(err)
	}
	t.Log(path)
}
