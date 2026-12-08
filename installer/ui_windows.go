//go:build windows

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"unsafe"
)

func createInstallerWindow(className, title string, width, height int, owner, procedure uintptr) (*installerSurface, error) {
	ensureInstallerUIResources()
	instance, _, _ := uiKernel.NewProc("GetModuleHandleW").Call(0)
	cursor, _, _ := uiUser.NewProc("LoadCursorW").Call(0, 32512)
	icon := loadInstallerBrandIcon(32)
	name := p16(className)
	class := installerWindowClass{Size: uint32(unsafe.Sizeof(installerWindowClass{})), Procedure: procedure, Instance: instance, Icon: icon, IconSmall: icon, Cursor: cursor, Background: uiBrush(uiWhite), ClassName: uintptr(unsafe.Pointer(name))}
	if result, _, err := uiUser.NewProc("RegisterClassExW").Call(uintptr(unsafe.Pointer(&class))); result == 0 {
		return nil, fmt.Errorf("창을 준비하지 못했습니다: %v", err)
	}
	style := uintptr(0x02CA0000)
	dpi := uiDPI(owner)
	rect := installerRect{Right: int32(scaled(width, dpi)), Bottom: int32(scaled(height, dpi))}
	if proc := uiUser.NewProc("AdjustWindowRectExForDpi"); proc.Find() == nil {
		proc.Call(uintptr(unsafe.Pointer(&rect)), style, 0, 0, uintptr(dpi))
	} else {
		uiUser.NewProc("AdjustWindowRectEx").Call(uintptr(unsafe.Pointer(&rect)), style, 0, 0)
	}
	work := installerWorkArea(owner)
	outerW, outerH := rect.Right-rect.Left, rect.Bottom-rect.Top
	x, y := work.Left+(work.Right-work.Left-outerW)/2, work.Top+(work.Bottom-work.Top-outerH)/2
	hwnd, _, err := uiUser.NewProc("CreateWindowExW").Call(0, uintptr(unsafe.Pointer(name)), uintptr(unsafe.Pointer(p16(title))), style, uintptr(x), uintptr(y), uintptr(outerW), uintptr(outerH), owner, 0, instance, 0)
	if hwnd == 0 {
		return nil, fmt.Errorf("창을 열지 못했습니다: %v", err)
	}
	surface := newInstallerSurface(hwnd, width, height)
	surface.Icons = append(surface.Icons, icon)
	if surface.DPI != dpi {
		rect = installerRect{Right: int32(scaled(width, surface.DPI)), Bottom: int32(scaled(height, surface.DPI))}
		if proc := uiUser.NewProc("AdjustWindowRectExForDpi"); proc.Find() == nil {
			proc.Call(uintptr(unsafe.Pointer(&rect)), style, 0, 0, uintptr(surface.DPI))
		} else {
			uiUser.NewProc("AdjustWindowRectEx").Call(uintptr(unsafe.Pointer(&rect)), style, 0, 0)
		}
		outerW, outerH = rect.Right-rect.Left, rect.Bottom-rect.Top
		x = work.Left + (work.Right-work.Left-outerW)/2
		y = work.Top + (work.Bottom-work.Top-outerH)/2
		uiUser.NewProc("SetWindowPos").Call(hwnd, 0, uintptr(x), uintptr(y), uintptr(outerW), uintptr(outerH), 0x0014)
	}
	// Let the compositor draw the outside edge. Binary window regions produce
	// stair-stepped corners and disable native rounded-corner treatment.
	dwm := syscall.NewLazyDLL("dwmapi.dll").NewProc("DwmSetWindowAttribute")
	if dwm.Find() == nil {
		corner := uint32(2)
		border := uint32(colorRef(uiBorder))
		caption := uint32(colorRef(uiWhite))
		ink := uint32(colorRef(uiInk))
		dwm.Call(hwnd, 33, uintptr(unsafe.Pointer(&corner)), 4)
		dwm.Call(hwnd, 34, uintptr(unsafe.Pointer(&border)), 4)
		dwm.Call(hwnd, 35, uintptr(unsafe.Pointer(&caption)), 4)
		dwm.Call(hwnd, 36, uintptr(unsafe.Pointer(&ink)), 4)
	}
	return surface, nil
}

func installerWorkArea(owner uintptr) installerRect {
	var monitor uintptr
	if owner != 0 {
		monitor, _, _ = uiUser.NewProc("MonitorFromWindow").Call(owner, 2)
	} else {
		var point installerPoint
		uiUser.NewProc("GetCursorPos").Call(uintptr(unsafe.Pointer(&point)))
		packed := uintptr(uint64(uint32(point.X)) | uint64(uint32(point.Y))<<32)
		monitor, _, _ = uiUser.NewProc("MonitorFromPoint").Call(packed, 2)
	}
	info := struct {
		Size          uint32
		Monitor, Work installerRect
		Flags         uint32
	}{}
	info.Size = uint32(unsafe.Sizeof(info))
	if ok, _, _ := uiUser.NewProc("GetMonitorInfoW").Call(monitor, uintptr(unsafe.Pointer(&info))); ok != 0 {
		return info.Work
	}
	work := installerRect{Right: 1280, Bottom: 800}
	uiUser.NewProc("SystemParametersInfoW").Call(0x0030, 0, uintptr(unsafe.Pointer(&work)), 0)
	return work
}

func dispatchInstallerMessage(message *installerMessage, hwnd, defaultButton, cancelButton uintptr) {
	if message.Message == 0x0100 {
		if message.WParam == 0x1B {
			uiUser.NewProc("SendMessageW").Call(hwnd, wmClose, 0, 0)
			return
		}
		if message.WParam == 0x0D && defaultButton != 0 {
			focus, _, _ := uiUser.NewProc("GetFocus").Call()
			button := defaultButton
			if focus == cancelButton {
				button = cancelButton
			}
			if enabled, _, _ := uiUser.NewProc("IsWindowEnabled").Call(button); enabled != 0 {
				uiUser.NewProc("SendMessageW").Call(button, 0x00F5, 0, 0)
			}
			return
		}
	}
	if handled, _, _ := uiUser.NewProc("IsDialogMessageW").Call(hwnd, uintptr(unsafe.Pointer(message))); handled != 0 {
		return
	}
	uiUser.NewProc("TranslateMessage").Call(uintptr(unsafe.Pointer(message)))
	uiUser.NewProc("DispatchMessageW").Call(uintptr(unsafe.Pointer(message)))
}

func runInstallWizard(self, want string) bool {
	installerSelf, installerWant = self, want
	installing, installOK, installDone = false, false, false
	setInstallError(nil)
	var surface *installerSurface
	setText := uiUser.NewProc("SetWindowTextW")
	enable := uiUser.NewProc("EnableWindow")
	send := uiUser.NewProc("SendMessageW")
	post := uiUser.NewProc("PostMessageW")
	procedure := syscall.NewCallback(func(hwnd uintptr, message uint32, wp, lp uintptr) uintptr {
		switch message {
		case wmDrawItem:
			if drawModernButton(lp) {
				return 1
			}
		case wmCtlColorStatic, wmCtlColorEdit:
			return installerControlColor(wp, lp)
		case wmDPIChanged:
			if surface != nil {
				surface.dpiChanged(wp, lp)
			}
			return 0
		case wmCommand:
			id := int(wp & 0xffff)
			if id == idInstall && installDone {
				uiUser.NewProc("DestroyWindow").Call(hwnd)
				return 0
			}
			if id == idInstall && !installing {
				installing = true
				enable.Call(installBtnHWND, 0)
				enable.Call(cancelBtnHWND, 0)
				setText.Call(statusHWND, uintptr(unsafe.Pointer(p16("설치 파일을 복사하고 있습니다..."))))
				go func() {
					err := copyFileProgress(installerSelf, installerWant, func(percent int) { post.Call(installerHWND, wmAppProgress, uintptr(percent), 0) })
					setInstallError(err)
					if err != nil {
						post.Call(installerHWND, wmAppDone, 0, 0)
						return
					}
					post.Call(installerHWND, wmAppDone, 1, 0)
				}()
				return 0
			}
			if id == idCancel && !installing {
				uiUser.NewProc("DestroyWindow").Call(hwnd)
				return 0
			}
		case wmAppProgress:
			send.Call(progressHWND, pbmSetPos, wp, 0)
			setText.Call(statusHWND, uintptr(unsafe.Pointer(p16(fmt.Sprintf("설치 중... %d%%", wp)))))
			return 0
		case wmAppDone:
			installing = false
			if wp == 1 {
				installOK, installDone = true, true
				send.Call(progressHWND, pbmSetPos, 100, 0)
				setText.Call(statusHWND, uintptr(unsafe.Pointer(p16("설치가 완료되었습니다. 완료를 누르면 JTSN이 실행됩니다."))))
				setText.Call(installBtnHWND, uintptr(unsafe.Pointer(p16("완료"))))
				enable.Call(installBtnHWND, 1)
				uiUser.NewProc("ShowWindow").Call(cancelBtnHWND, 0)
			} else {
				enable.Call(installBtnHWND, 1)
				enable.Call(cancelBtnHWND, 1)
				setText.Call(statusHWND, uintptr(unsafe.Pointer(p16("설치하지 못했습니다. 다시 시도해 주세요."))))
				detail := "알 수 없는 오류"
				if err := getInstallError(); err != nil {
					detail = err.Error()
				}
				messageText := "JTSN 설치에 실패했습니다.\n\n" + detail + "\n\n실행 중인 JTSN을 종료한 뒤 설치 시작을 다시 눌러 주세요."
				showInstallerDialog("설치하지 못했습니다", messageText, 0x10)
			}
			return 0
		case wmClose:
			if !installing {
				uiUser.NewProc("DestroyWindow").Call(hwnd)
			}
			return 0
		case wmDestroy:
			uiUser.NewProc("PostQuitMessage").Call(0)
			return 0
		}
		result, _, _ := uiUser.NewProc("DefWindowProcW").Call(hwnd, uintptr(message), wp, lp)
		return result
	})
	var err error
	surface, err = createInstallerWindow("JTSNInstallerWindow", "JTSN 설치", 680, 500, 0, procedure)
	if err != nil {
		if message("JTSN을 다음 위치에 설치합니다.\n\n"+filepath.Dir(want)+"\n\n설치하시겠습니까?", 0x24) != 6 {
			return false
		}
		if os.MkdirAll(filepath.Dir(want), 0755) != nil {
			return false
		}
		return copyFile(self, want) == nil
	}
	defer surface.release()
	installerHWND = surface.Handle
	layoutInstallWizard(surface, want)
	uiUser.NewProc("ShowWindow").Call(installerHWND, 5)
	uiUser.NewProc("UpdateWindow").Call(installerHWND)
	uiUser.NewProc("SetFocus").Call(installBtnHWND)
	var message installerMessage
	for {
		result, _, _ := uiUser.NewProc("GetMessageW").Call(uintptr(unsafe.Pointer(&message)), 0, 0, 0)
		if int32(result) <= 0 {
			break
		}
		dispatchInstallerMessage(&message, installerHWND, installBtnHWND, cancelBtnHWND)
	}
	installerHWND = 0
	return installOK
}

func runUpdateProgress(release release) error {
	setUpdateResult("업데이트를 준비하고 있습니다...", nil)
	var surface *installerSurface
	setText := uiUser.NewProc("SetWindowTextW")
	send := uiUser.NewProc("SendMessageW")
	procedure := syscall.NewCallback(func(hwnd uintptr, message uint32, wp, lp uintptr) uintptr {
		switch message {
		case wmDrawItem:
			if drawModernButton(lp) {
				return 1
			}
		case wmCtlColorStatic, wmCtlColorEdit:
			return installerControlColor(wp, lp)
		case wmDPIChanged:
			if surface != nil {
				surface.dpiChanged(wp, lp)
			}
			return 0
		case wmUpdateStep:
			status, _ := getUpdateResult()
			send.Call(updateBarHWND, pbmSetPos, wp, 0)
			setText.Call(updateTextHWND, uintptr(unsafe.Pointer(p16(status))))
			setText.Call(updatePctHWND, uintptr(unsafe.Pointer(p16(fmt.Sprintf("%d%%", wp)))))
			return 0
		case wmUpdateDone:
			if wp == 1 {
				send.Call(updateBarHWND, pbmSetPos, 100, 0)
				setText.Call(updatePctHWND, uintptr(unsafe.Pointer(p16("100%"))))
			}
			uiUser.NewProc("DestroyWindow").Call(hwnd)
			return 0
		case wmClose:
			return 0
		case wmDestroy:
			uiUser.NewProc("PostQuitMessage").Call(0)
			return 0
		}
		result, _, _ := uiUser.NewProc("DefWindowProcW").Call(hwnd, uintptr(message), wp, lp)
		return result
	})
	var err error
	surface, err = createInstallerWindow("JTSNUpdateProgressWindow", "JTSN 업데이트", 620, 326, 0, procedure)
	if err != nil {
		return install(release, nil)
	}
	defer surface.release()
	updateHWND = surface.Handle
	layoutUpdateProgress(surface, release)
	if menu, _, _ := uiUser.NewProc("GetSystemMenu").Call(updateHWND, 0); menu != 0 {
		uiUser.NewProc("EnableMenuItem").Call(menu, 0xF060, 0x00000001)
	}
	post := uiUser.NewProc("PostMessageW")
	go func() {
		err := install(release, func(percent int, status string) {
			setUpdateResult(status, nil)
			post.Call(updateHWND, wmUpdateStep, uintptr(percent), 0)
		})
		setUpdateResult("", err)
		if err != nil {
			post.Call(updateHWND, wmUpdateDone, 0, 0)
			return
		}
		post.Call(updateHWND, wmUpdateDone, 1, 0)
	}()
	uiUser.NewProc("ShowWindow").Call(updateHWND, 5)
	uiUser.NewProc("UpdateWindow").Call(updateHWND)
	var message installerMessage
	for {
		result, _, _ := uiUser.NewProc("GetMessageW").Call(uintptr(unsafe.Pointer(&message)), 0, 0, 0)
		if int32(result) <= 0 {
			break
		}
		dispatchInstallerMessage(&message, updateHWND, 0, 0)
	}
	updateHWND = 0
	_, err = getUpdateResult()
	return err
}

func showInstallerDialog(title, body string, flags uintptr) uintptr {
	ensureInstallerUIResources()
	owner := installerHWND
	if owner == 0 {
		owner = updateHWND
	}
	if valid, _, _ := uiUser.NewProc("IsWindow").Call(owner); valid == 0 {
		owner = 0
	}
	yesNo := flags&0x0F == 4
	result := uintptr(1)
	if yesNo {
		result = 7
	}
	done := false
	var surface *installerSurface
	procedure := syscall.NewCallback(func(hwnd uintptr, message uint32, wp, lp uintptr) uintptr {
		switch message {
		case wmDrawItem:
			if drawModernButton(lp) {
				return 1
			}
		case wmCtlColorStatic, wmCtlColorEdit:
			return installerControlColor(wp, lp)
		case wmDPIChanged:
			if surface != nil {
				surface.dpiChanged(wp, lp)
			}
			return 0
		case wmCommand:
			switch int(wp & 0xffff) {
			case idInstall:
				if yesNo {
					result = 6
				}
				uiUser.NewProc("DestroyWindow").Call(hwnd)
				return 0
			case idCancel:
				uiUser.NewProc("DestroyWindow").Call(hwnd)
				return 0
			}
		case wmClose:
			uiUser.NewProc("DestroyWindow").Call(hwnd)
			return 0
		case wmDestroy:
			done = true
			return 0
		}
		value, _, _ := uiUser.NewProc("DefWindowProcW").Call(hwnd, uintptr(message), wp, lp)
		return value
	})
	lines := 0
	for _, line := range strings.Split(body, "\n") {
		lines += 1 + len([]rune(line))/34
	}
	contentHeight := lines*24 + 12
	if contentHeight < 80 {
		contentHeight = 80
	}
	if contentHeight > 360 {
		contentHeight = 360
	}
	clientHeight := contentHeight + 174
	name := fmt.Sprintf("JTSNInstallerMessageWindow_%d", atomic.AddUint32(&uiModalSequence, 1))
	var err error
	surface, err = createInstallerWindow(name, "JTSN · 잡툴사니", 560, clientHeight, owner, procedure)
	if err != nil {
		value, _, _ := uiUser.NewProc("MessageBoxW").Call(owner, uintptr(unsafe.Pointer(p16(body))), uintptr(unsafe.Pointer(p16(title))), flags)
		return value
	}
	defer surface.release()
	surface.label(title, 28, 24, 504, 44, 20, 600, false)
	surface.add("EDIT", body, 0x00000800|0x00000004|0x00000040|0x00200000|0x00010000, 28, 80, 504, contentHeight, 14, 400, 0, uiInk, uiWhite)
	cancel := uintptr(0)
	primaryText := "확인"
	if yesNo {
		primaryText = "예"
		cancel = surface.button("아니요", 320, clientHeight-66, 96, 42, idCancel, false)
	}
	primary := surface.button(primaryText, 428, clientHeight-66, 104, 42, idInstall, true)
	if owner != 0 {
		uiUser.NewProc("EnableWindow").Call(owner, 0)
		defer uiUser.NewProc("EnableWindow").Call(owner, 1)
	}
	uiUser.NewProc("ShowWindow").Call(surface.Handle, 5)
	uiUser.NewProc("UpdateWindow").Call(surface.Handle)
	uiUser.NewProc("SetFocus").Call(primary)
	var message installerMessage
	for !done {
		value, _, _ := uiUser.NewProc("GetMessageW").Call(uintptr(unsafe.Pointer(&message)), 0, 0, 0)
		if int32(value) <= 0 {
			if value == 0 {
				uiUser.NewProc("PostQuitMessage").Call(message.WParam)
			}
			break
		}
		dispatchInstallerMessage(&message, surface.Handle, primary, cancel)
	}
	return result
}
func layoutInstallWizard(surface *installerSurface, want string) {
	surface.logo(32, 30, 48)
	surface.label("잡툴사니 설치", 104, 22, 540, 42, 26, 600, false)
	surface.label("JTSN을 설치하고 업무 도구를 준비합니다", 104, 70, 540, 26, 14, 400, true)
	surface.add("STATIC", "", 0x10, 32, 116, 616, 1, 13, 400, 0, uiBorder, uiWhite)
	surface.label("설치 위치", 32, 142, 616, 26, 14, 500, false)
	surface.card(filepath.Dir(want), 32, 176, 616, 48)

	surface.label("설치 후 바탕화면에 바로가기가 만들어집니다.", 32, 236, 616, 28, 13, 400, true)
	surface.label("설치 상태", 32, 282, 616, 26, 14, 500, false)
	progressHWND = surface.progress(32, 318, 616, 8)
	statusHWND = surface.label("준비가 완료되었습니다. 설치 시작을 눌러주세요.", 32, 342, 616, 52, 14, 400, true)
	surface.add("STATIC", "", 0x10, 32, 414, 616, 1, 13, 400, 0, uiBorder, uiWhite)
	surface.label("v"+launcherVersion, 32, 446, 200, 24, 13, 400, true)
	cancelBtnHWND = surface.button("취소", 416, 434, 96, 44, idCancel, false)
	installBtnHWND = surface.button("설치 시작", 524, 434, 124, 44, idInstall, true)
}

func layoutUpdateProgress(surface *installerSurface, release release) {
	surface.logo(32, 30, 44)
	surface.label("JTSN 업데이트", 96, 22, 492, 40, 24, 600, false)
	surface.label("새 버전을 안전하게 적용하고 있습니다", 96, 68, 492, 28, 14, 400, true)
	surface.add("STATIC", "", 0x10, 32, 116, 556, 1, 13, 400, 0, uiBorder, uiWhite)
	surface.label(fmt.Sprintf("v%s  →  %s", launcherVersion, release.Tag), 32, 142, 556, 30, 16, 500, false)
	updateTextHWND = surface.label("업데이트를 준비하고 있습니다...", 32, 190, 556, 38, 14, 400, true)
	updateBarHWND = surface.progress(32, 244, 492, 8)
	updatePctHWND = surface.add("STATIC", "0%", 0x00000002, 536, 230, 52, 30, 15, 500, 0, uiBlue, uiWhite)
	surface.label("완료되면 JTSN이 자동으로 다시 실행됩니다.", 32, 278, 556, 26, 13, 400, true)
}
