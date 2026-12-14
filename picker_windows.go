//go:build windows

package main

import (
	"context"
	"fmt"
	"os"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	pickerModOle32   = windows.NewLazySystemDLL("ole32.dll")
	pickerModShell32 = windows.NewLazySystemDLL("shell32.dll")
	pickerModUser32  = windows.NewLazySystemDLL("user32.dll")

	procCoInitializeEx            = pickerModOle32.NewProc("CoInitializeEx")
	procCoUninitialize            = pickerModOle32.NewProc("CoUninitialize")
	procCoCreateInstance          = pickerModOle32.NewProc("CoCreateInstance")
	procCoTaskMemFree             = pickerModOle32.NewProc("CoTaskMemFree")
	procSHCreateItemFromParsingNm = pickerModShell32.NewProc("SHCreateItemFromParsingName")

	procSetProcessDpiAwarenessCtx = pickerModUser32.NewProc("SetProcessDpiAwarenessContext")
	pickerCreateWindowExW         = pickerModUser32.NewProc("CreateWindowExW")
	pickerDestroyWindow           = pickerModUser32.NewProc("DestroyWindow")
	pickerSetForegroundWindow     = pickerModUser32.NewProc("SetForegroundWindow")
	pickerGetSystemMetrics        = pickerModUser32.NewProc("GetSystemMetrics")
)

var (
	clsidFileOpenDialog = windows.GUID{
		Data1: 0xDC1C5A9C,
		Data2: 0xE88A,
		Data3: 0x4DDE,
		Data4: [8]byte{0xA5, 0xA1, 0x60, 0xF8, 0x2A, 0x20, 0xAE, 0xF7},
	}
	iidIFileOpenDialog = windows.GUID{
		Data1: 0xD57C7288,
		Data2: 0xD4AD,
		Data3: 0x4768,
		Data4: [8]byte{0xBE, 0x02, 0x9D, 0x96, 0x95, 0x32, 0xD9, 0x60},
	}
	iidIShellItem = windows.GUID{
		Data1: 0x43826D1E,
		Data2: 0xE718,
		Data3: 0x42EE,
		Data4: [8]byte{0xBC, 0x55, 0xA1, 0xE2, 0x61, 0xC3, 0x7B, 0xFE},
	}
)

var dpiOnce sync.Once

// enablePerMonitorDPI switches the process to Per-Monitor DPI Awareness V2
// (Windows 10 1703+) so native Explorer dialogs and tray menus render crisply
// on high-DPI displays instead of being bitmap-scaled.
func enablePerMonitorDPI() {
	dpiOnce.Do(func() {
		if err := procSetProcessDpiAwarenessCtx.Find(); err == nil {
			const dpiAwarenessContextPerMonitorAwareV2 = ^uintptr(3) // (DPI_AWARENESS_CONTEXT)-4
			_, _, _ = procSetProcessDpiAwarenessCtx.Call(dpiAwarenessContextPerMonitorAwareV2)
		}
	})
}

type comObject struct {
	vtbl *uintptr
}

func (o *comObject) vtblAt(idx uintptr) uintptr {
	return *(*uintptr)(unsafe.Pointer(uintptr(unsafe.Pointer(o.vtbl)) + idx*unsafe.Sizeof(uintptr(0))))
}

func (o *comObject) release() {
	if o == nil {
		return
	}
	_, _, _ = syscall.SyscallN(o.vtblAt(2), uintptr(unsafe.Pointer(o)))
}

var pickerActive atomic.Bool

// pickFolderDialog opens the modern native Windows Explorer folder picker
// (IFileOpenDialog with FOS_PICKFOLDERS, supporting direct path input in the
// address bar and crisp high-DPI rendering) and returns the selected directory
// path, or ("", nil) if the user cancelled.
func pickFolderDialog(ctx context.Context, initialDir string) (string, error) {
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if !pickerActive.CompareAndSwap(false, true) {
		return "", fmt.Errorf("folder picker is already open")
	}
	enablePerMonitorDPI()

	type pickResult struct {
		path string
		err  error
	}
	ch := make(chan pickResult, 1)

	go func() {
		// Release the single-flight guard only when the modal dialog actually
		// closes, even if the HTTP request context was cancelled earlier.
		defer pickerActive.Store(false)
		// COM apartment-threaded UI requires a locked OS thread.
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()

		const (
			coinitApartmentThreaded = 0x2
			coinitDisableOLE1DDE    = 0x4
			clsctxInprocServer      = 0x1
			fosPickFolders          = 0x00000020
			fosForceFilesystem      = 0x00000040
			fosPathMustExist        = 0x00000800
			sigdnFilesysPath        = 0x80058000
			hrCancelled             = 0x800704C7
		)

		hr, _, _ := procCoInitializeEx.Call(0, coinitApartmentThreaded|coinitDisableOLE1DDE)
		if hr != 0 && hr != 1 { // S_OK or S_FALSE
			ch <- pickResult{err: fmt.Errorf("CoInitializeEx failed: 0x%x", uint32(hr))}
			return
		}
		defer procCoUninitialize.Call()

		var dlg *comObject
		hr, _, _ = procCoCreateInstance.Call(
			uintptr(unsafe.Pointer(&clsidFileOpenDialog)),
			0,
			clsctxInprocServer,
			uintptr(unsafe.Pointer(&iidIFileOpenDialog)),
			uintptr(unsafe.Pointer(&dlg)),
		)
		if hr != 0 || dlg == nil {
			ch <- pickResult{err: fmt.Errorf("CoCreateInstance(IFileOpenDialog) failed: 0x%x", uint32(hr))}
			return
		}
		defer dlg.release()

		// Configure FOS_PICKFOLDERS | FOS_FORCEFILESYSTEM | FOS_PATHMUSTEXIST.
		var opts uint32
		_, _, _ = syscall.SyscallN(dlg.vtblAt(10), uintptr(unsafe.Pointer(dlg)), uintptr(unsafe.Pointer(&opts))) // GetOptions
		opts |= fosPickFolders | fosForceFilesystem | fosPathMustExist
		_, _, _ = syscall.SyscallN(dlg.vtblAt(9), uintptr(unsafe.Pointer(dlg)), uintptr(opts)) // SetOptions

		if titlePtr, err := windows.UTF16PtrFromString("选择 localuse 工作区文件夹"); err == nil {
			_, _, _ = syscall.SyscallN(dlg.vtblAt(17), uintptr(unsafe.Pointer(dlg)), uintptr(unsafe.Pointer(titlePtr))) // SetTitle
		}

		// Pre-select initial directory when it exists.
		if dir := strings.TrimSpace(initialDir); dir != "" {
			if info, err := os.Stat(dir); err == nil && info.IsDir() {
				if dirPtr, err := windows.UTF16PtrFromString(dir); err == nil {
					var folderItem *comObject
					hr, _, _ = procSHCreateItemFromParsingNm.Call(
						uintptr(unsafe.Pointer(dirPtr)),
						0,
						uintptr(unsafe.Pointer(&iidIShellItem)),
						uintptr(unsafe.Pointer(&folderItem)),
					)
					if hr == 0 && folderItem != nil {
						_, _, _ = syscall.SyscallN(dlg.vtblAt(12), uintptr(unsafe.Pointer(dlg)), uintptr(unsafe.Pointer(folderItem))) // SetFolder
						folderItem.release()
					}
				}
			}
		}

		// Create an invisible topmost owner window centered on the primary screen so
		// the native Explorer dialog always pops directly over the browser.
		owner := createTopmostOwnerWindow()
		if owner != 0 {
			_, _, _ = pickerSetForegroundWindow.Call(owner)
			defer pickerDestroyWindow.Call(owner)
		}

		hr, _, _ = syscall.SyscallN(dlg.vtblAt(3), uintptr(unsafe.Pointer(dlg)), owner) // IModalWindow::Show
		if uint32(hr) == hrCancelled {
			ch <- pickResult{}
			return
		}
		if hr != 0 {
			ch <- pickResult{err: fmt.Errorf("IFileOpenDialog.Show failed: 0x%x", uint32(hr))}
			return
		}

		var item *comObject
		hr, _, _ = syscall.SyscallN(dlg.vtblAt(20), uintptr(unsafe.Pointer(dlg)), uintptr(unsafe.Pointer(&item))) // GetResult
		if hr != 0 || item == nil {
			ch <- pickResult{err: fmt.Errorf("IFileOpenDialog.GetResult failed: 0x%x", uint32(hr))}
			return
		}
		defer item.release()

		var pathPtr *uint16
		hr, _, _ = syscall.SyscallN(item.vtblAt(5), uintptr(unsafe.Pointer(item)), sigdnFilesysPath, uintptr(unsafe.Pointer(&pathPtr))) // IShellItem::GetDisplayName
		if hr != 0 || pathPtr == nil {
			ch <- pickResult{err: fmt.Errorf("IShellItem.GetDisplayName failed: 0x%x", uint32(hr))}
			return
		}
		defer procCoTaskMemFree.Call(uintptr(unsafe.Pointer(pathPtr)))

		ch <- pickResult{path: strings.TrimSpace(windows.UTF16PtrToString(pathPtr))}
	}()

	select {
	case res := <-ch:
		return res.path, res.err
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

func createTopmostOwnerWindow() uintptr {
	cls, err := windows.UTF16PtrFromString("STATIC")
	if err != nil {
		return 0
	}
	const (
		wsExTopmost    = 0x00000008
		wsExToolWindow = 0x00000080
		wsPopup        = 0x80000000
		smCxScreen     = 0
		smCyScreen     = 1
	)
	sw, _, _ := pickerGetSystemMetrics.Call(smCxScreen)
	sh, _, _ := pickerGetSystemMetrics.Call(smCyScreen)
	x := int(sw) / 2
	y := int(sh) / 2
	hwnd, _, _ := pickerCreateWindowExW.Call(
		wsExTopmost|wsExToolWindow,
		uintptr(unsafe.Pointer(cls)),
		0,
		wsPopup,
		uintptr(x),
		uintptr(y),
		0,
		0,
		0,
		0,
		0,
		0,
	)
	return hwnd
}
