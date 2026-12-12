//go:build windows

package main

import (
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync"
	"syscall"
	"unsafe"
)

// A tray icon without cgo: Shell_NotifyIconW driven by a hidden message window.
// It keeps the single-binary, no-runtime promise, which is the whole point of
// this project.

var (
	user32   = syscall.NewLazyDLL("user32.dll")
	shell32  = syscall.NewLazyDLL("shell32.dll")
	kernel32 = syscall.NewLazyDLL("kernel32.dll")

	procRegisterClassExW = user32.NewProc("RegisterClassExW")
	procCreateWindowExW  = user32.NewProc("CreateWindowExW")
	procDefWindowProcW   = user32.NewProc("DefWindowProcW")
	procDestroyWindow    = user32.NewProc("DestroyWindow")
	procGetMessageW      = user32.NewProc("GetMessageW")
	procTranslateMessage = user32.NewProc("TranslateMessage")
	procDispatchMessageW = user32.NewProc("DispatchMessageW")
	procPostQuitMessage  = user32.NewProc("PostQuitMessage")
	procPostMessageW     = user32.NewProc("PostMessageW")
	procCreatePopupMenu  = user32.NewProc("CreatePopupMenu")
	procAppendMenuW      = user32.NewProc("AppendMenuW")
	procDestroyMenu      = user32.NewProc("DestroyMenu")
	procTrackPopupMenu   = user32.NewProc("TrackPopupMenu")
	procSetForegroundWin = user32.NewProc("SetForegroundWindow")
	procGetCursorPos     = user32.NewProc("GetCursorPos")
	procLoadIconW        = user32.NewProc("LoadIconW")
	procLoadImageW       = user32.NewProc("LoadImageW")
	procGetModuleHandleW = kernel32.NewProc("GetModuleHandleW")
	procShellNotifyIconW = shell32.NewProc("Shell_NotifyIconW")
	procSetWindowTextW   = user32.NewProc("SetWindowTextW")
)

const (
	wmDestroy       = 0x0002
	wmClose         = 0x0010
	wmCommand       = 0x0111
	wmLButtonUp     = 0x0202
	wmLButtonDblClk = 0x0203
	wmRButtonUp     = 0x0205
	wmApp           = 0x8000
	wmTrayMsg       = wmApp + 1

	nimAdd    = 0
	nimModify = 1
	nimDelete = 2

	nifMessage = 0x1
	nifIcon    = 0x2
	nifTip     = 0x4

	mfString    = 0x0
	mfSeparator = 0x800
	mfChecked   = 0x8

	tpmRightButton = 0x0002
	tpmLeftAlign   = 0x0000
	tpmBottomAlign = 0x0020

	menuOpenConsole  = 1
	menuToggleTunnel = 2
	menuStopJobs     = 3
	menuQuit         = 4
)

type wndClassEx struct {
	cbSize        uint32
	style         uint32
	lpfnWndProc   uintptr
	cbClsExtra    int32
	cbWndExtra    int32
	hInstance     uintptr
	hIcon         uintptr
	hCursor       uintptr
	hbrBackground uintptr
	lpszMenuName  *uint16
	lpszClassName *uint16
	hIconSm       uintptr
}

type notifyIconData struct {
	cbSize           uint32
	hWnd             uintptr
	uID              uint32
	uFlags           uint32
	uCallbackMessage uint32
	hIcon            uintptr
	szTip            [128]uint16
	dwState          uint32
	dwStateMask      uint32
	szInfo           [256]uint16
	uVersion         uint32
	szInfoTitle      [64]uint16
	dwInfoFlags      uint32
	guidItem         [16]byte
	hBalloonIcon     uintptr
}

type point struct{ x, y int32 }

type msgStruct struct {
	hwnd    uintptr
	message uint32
	wParam  uintptr
	lParam  uintptr
	time    uint32
	pt      point
}

var (
	trayOnce    sync.Once
	trayMutex   sync.Mutex
	trayAppRef  *trayApp
	trayHWND    uintptr
	trayWndProc = syscall.NewCallback(trayWindowProc)
)

type trayApp struct {
	srv      *server
	url      string
	hwnd     uintptr
	nid      notifyIconData
	tunnelOn bool
}

// runTray creates the icon and pumps messages until stopTray is called. It is
// safe to call when no taskbar exists: the icon simply fails to appear and the
// server keeps running.
func runTray(s *server, consoleURL string) {
	app := &trayApp{srv: s, url: consoleURL}
	if s.ui != nil && s.ui.tunnels != nil {
		if st := s.ui.tunnels.Status(); st.Enabled {
			app.tunnelOn = true
		}
	}

	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	hInstance, _, _ := procGetModuleHandleW.Call(0)
	className, _ := syscall.UTF16PtrFromString("web2localMCPTray")
	windowName, _ := syscall.UTF16PtrFromString(serverName)

	wc := wndClassEx{
		cbSize:        uint32(unsafe.Sizeof(wndClassEx{})),
		lpfnWndProc:   trayWndProc,
		hInstance:     hInstance,
		lpszClassName: className,
	}
	if atom, _, err := procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc))); atom == 0 {
		log.Printf("tray: RegisterClassEx failed: %v", err)
		return
	}

	hwnd, _, err := procCreateWindowExW.Call(
		0,
		uintptr(unsafe.Pointer(className)),
		uintptr(unsafe.Pointer(windowName)),
		0, // not visible
		0, 0, 0, 0,
		0, 0, hInstance, 0,
	)
	if hwnd == 0 {
		log.Printf("tray: CreateWindowEx failed: %v", err)
		return
	}

	app.hwnd = hwnd
	trayMutex.Lock()
	trayAppRef = app
	trayHWND = hwnd
	trayMutex.Unlock()

	icon := loadTrayIcon(hInstance)

	app.nid = notifyIconData{
		hWnd:             hwnd,
		uID:              1,
		uFlags:           nifMessage | nifIcon | nifTip,
		uCallbackMessage: wmTrayMsg,
		hIcon:            icon,
	}
	app.nid.cbSize = uint32(unsafe.Sizeof(app.nid))
	app.setTip()

	if added, _, nerr := procShellNotifyIconW.Call(nimAdd, uintptr(unsafe.Pointer(&app.nid))); added == 0 {
		log.Printf("tray: Shell_NotifyIcon failed (%v); continuing without a tray icon", nerr)
		procDestroyWindow.Call(hwnd)
		return
	}
	log.Printf("tray: icon ready (double-click opens the console, right-click for the menu)")

	var m msgStruct
	for {
		ret, _, _ := procGetMessageW.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0)
		if int32(ret) <= 0 {
			break
		}
		procTranslateMessage.Call(uintptr(unsafe.Pointer(&m)))
		procDispatchMessageW.Call(uintptr(unsafe.Pointer(&m)))
	}
}

// setTip refreshes the hover text with the current tool count and shell.
func (a *trayApp) setTip() {
	text := fmt.Sprintf("%s — %d tools, %s", serverName, len(a.srv.tools), a.srv.shell)
	if a.tunnelOn {
		text += ", public"
	} else {
		text += ", local only"
	}
	copy(a.nid.szTip[:], syscall.StringToUTF16(text))
	copy(a.nid.szTip[:], append(syscall.StringToUTF16(text)[:len(syscall.StringToUTF16(text))-1], 0))
}

// loadTrayIcon prefers the shipped .ico so the notification area shows the
// project mark; the stock application icon is only a fallback.
func loadTrayIcon(hInstance uintptr) uintptr {
	path, err := os.Executable()
	if err == nil {
		ico := filepath.Join(filepath.Dir(path), "assets", "icon.ico")
		if ptr, utfErr := syscall.UTF16PtrFromString(ico); utfErr == nil {
			const (
				imageIcon      = 1
				lrLoadFromFile = 0x00000010
				lrDefaultSize  = 0x00000000
			)
			if h, _, _ := procLoadImageW.Call(hInstance, uintptr(unsafe.Pointer(ptr)),
				imageIcon, 0, 0, lrLoadFromFile|lrDefaultSize); h != 0 {
				return h
			}
			// An explicit small size gives the notification area a crisp 16 px.
			if h, _, _ := procLoadImageW.Call(hInstance, uintptr(unsafe.Pointer(ptr)),
				imageIcon, 16, 16, lrLoadFromFile); h != 0 {
				return h
			}
		}
	}
	// Fallback: the generic application icon.
	if h, _, lastErr := procLoadIconW.Call(0, 32512); h != 0 {
		return h
	} else {
		log.Printf("tray: no icon available (%v)", lastErr)
	}
	return 0
}

func (a *trayApp) refreshTip() {
	a.setTip()
	procShellNotifyIconW.Call(nimModify, uintptr(unsafe.Pointer(&a.nid)))
}

// stopTray posts WM_CLOSE so the message loop exits and the icon is removed.
func stopTray() {
	trayMutex.Lock()
	hwnd := trayHWND
	trayMutex.Unlock()
	if hwnd != 0 {
		procPostMessageW.Call(hwnd, wmClose, 0, 0)
	}
}

func trayWindowProc(hwnd, msg, wParam, lParam uintptr) uintptr {
	switch msg {
	case wmTrayMsg:
		switch lParam {
		case wmRButtonUp:
			showTrayMenu(hwnd)
		case wmLButtonDblClk:
			openConsole()
		}
		return 0

	case wmCommand:
		switch wParam & 0xFFFF {
		case menuOpenConsole:
			openConsole()
		case menuToggleTunnel:
			toggleTunnel()
		case menuStopJobs:
			trayMutex.Lock()
			app := trayAppRef
			trayMutex.Unlock()
			if app != nil && app.srv != nil {
				n := app.srv.cancelAllRunning()
				log.Printf("tray: stopped %d running job(s)", n)
			}
		case menuQuit:
			procDestroyWindow.Call(hwnd)
		}
		return 0

	case wmClose:
		trayMutex.Lock()
		app := trayAppRef
		trayAppRef = nil
		trayHWND = 0
		trayMutex.Unlock()
		if app != nil {
			procShellNotifyIconW.Call(nimDelete, uintptr(unsafe.Pointer(&app.nid)))
		}
		procDestroyWindow.Call(hwnd)
		return 0

	case wmDestroy:
		procPostQuitMessage.Call(0)
		return 0
	}
	ret, _, _ := procDefWindowProcW.Call(hwnd, msg, wParam, lParam)
	return ret
}

func showTrayMenu(hwnd uintptr) {
	trayMutex.Lock()
	app := trayAppRef
	trayMutex.Unlock()

	menu, _, _ := procCreatePopupMenu.Call()
	if menu == 0 {
		return
	}
	defer procDestroyMenu.Call(menu)

	appendMenu(menu, mfString, menuOpenConsole, "Open console…")
	label := "Public access: off  (enable)"
	if app != nil && app.tunnelOn {
		label = "Public access: ON  (disable)"
	}
	appendMenu(menu, mfString, menuToggleTunnel, label)
	appendMenu(menu, mfString, menuStopJobs, "Stop all running jobs")
	appendMenu(menu, mfSeparator, 0, "")
	appendMenu(menu, mfString, menuQuit, "Quit")

	var pt point
	procGetCursorPos.Call(uintptr(unsafe.Pointer(&pt)))
	procSetForegroundWin.Call(hwnd)
	procTrackPopupMenu.Call(
		menu,
		tpmRightButton|tpmLeftAlign|tpmBottomAlign,
		uintptr(pt.x), uintptr(pt.y), 0, hwnd, 0,
	)
	// Required so the menu closes when clicking elsewhere.
	procPostMessageW.Call(hwnd, 0, 0, 0)
}

func appendMenu(menu, flags, id uintptr, text string) {
	var ptr uintptr
	if text != "" {
		p, _ := syscall.UTF16PtrFromString(text)
		ptr = uintptr(unsafe.Pointer(p))
	}
	procAppendMenuW.Call(menu, flags, id, ptr)
}

func openConsole() {
	trayMutex.Lock()
	app := trayAppRef
	trayMutex.Unlock()
	url := "http://127.0.0.1:8787/ui"
	if app != nil && app.url != "" {
		url = app.url
	}
	// rundll32 avoids flashing a console window, which `cmd /c start` would.
	_ = exec.Command("rundll32", "url.dll,FileProtocolHandler", url).Start()
}

func toggleTunnel() {
	trayMutex.Lock()
	app := trayAppRef
	trayMutex.Unlock()
	if app == nil || app.srv == nil || app.srv.ui == nil || app.srv.ui.tunnels == nil {
		return
	}
	if app.tunnelOn {
		if err := app.srv.ui.tunnels.Disable(); err != nil {
			log.Printf("tray: disable tunnel failed: %v", err)
			return
		}
		app.tunnelOn = false
	} else {
		if err := app.srv.ui.tunnels.Enable(); err != nil {
			log.Printf("tray: enable tunnel failed: %v", err)
			return
		}
		app.tunnelOn = true
	}
	app.refreshTip()
}
