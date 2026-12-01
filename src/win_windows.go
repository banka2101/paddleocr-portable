package main

import (
	"errors"
	"fmt"
	"path/filepath"
	"syscall"
	"unicode/utf16"
	"unsafe"
)

const (
	wsOverlappedWindow = 0x00CF0000
	wmDestroy          = 0x0002
	wmSize             = 0x0005
	wmGetMinMaxInfo    = 0x0024
	wmTimer            = 0x0113
	wmDPIChanged       = 0x02E0
)

var (
	user32           = syscall.NewLazyDLL("user32.dll")
	shell32          = syscall.NewLazyDLL("shell32.dll")
	comdlg32         = syscall.NewLazyDLL("comdlg32.dll")
	createWindow     = user32.NewProc("CreateWindowExW")
	registerClass    = user32.NewProc("RegisterClassExW")
	defWindowProc    = user32.NewProc("DefWindowProcW")
	getMessage       = user32.NewProc("GetMessageW")
	translateMessage = user32.NewProc("TranslateMessage")
	dispatchMessage  = user32.NewProc("DispatchMessageW")
	getClientRect    = user32.NewProc("GetClientRect")
	setWindowPos     = user32.NewProc("SetWindowPos")
	showWindow       = user32.NewProc("ShowWindow")
	destroyWindow    = user32.NewProc("DestroyWindow")
	postQuit         = user32.NewProc("PostQuitMessage")
	setTimer         = user32.NewProc("SetTimer")
	messageBox       = user32.NewProc("MessageBoxW")
	setDPIAware      = user32.NewProc("SetProcessDpiAwarenessContext")
	getDPI           = user32.NewProc("GetDpiForWindow")
	loadCursor       = user32.NewProc("LoadCursorW")
	loadIcon         = user32.NewProc("LoadIconW")
	loadImage        = user32.NewProc("LoadImageW")
	dwmSetAttribute  = syscall.NewLazyDLL("dwmapi.dll").NewProc("DwmSetWindowAttribute")
	openFileName     = comdlg32.NewProc("GetOpenFileNameW")
	dialogError      = comdlg32.NewProc("CommDlgExtendedError")
	exeModule        = kernel32.NewProc("GetModuleHandleW")
	getConsole       = kernel32.NewProc("GetConsoleWindow")
	consolePIDs      = kernel32.NewProc("GetConsoleProcessList")
	openClipboard    = user32.NewProc("OpenClipboard")
	closeClipboard   = user32.NewProc("CloseClipboard")
	emptyClipboard   = user32.NewProc("EmptyClipboard")
	setClipboard     = user32.NewProc("SetClipboardData")
	globalAlloc      = kernel32.NewProc("GlobalAlloc")
	globalLock       = kernel32.NewProc("GlobalLock")
	globalUnlock     = kernel32.NewProc("GlobalUnlock")
	globalFree       = kernel32.NewProc("GlobalFree")
	module           uintptr
)

type point struct{ X, Y int32 }
type rect struct{ Left, Top, Right, Bottom int32 }
type minMaxInfo struct{ Reserved, MaxSize, MaxPosition, MinTrackSize, MaxTrackSize point }
type winMessage struct {
	Hwnd           uintptr
	Message        uint32
	WParam, LParam uintptr
	Time           uint32
	Point          point
	Private        uint32
}
type windowClass struct {
	Size, Style                        uint32
	Proc                               uintptr
	ClassExtra, WindowExtra            int32
	Instance, Icon, Cursor, Background uintptr
	MenuName, ClassName                *uint16
	SmallIcon                          uintptr
}
type openFile struct {
	Size                         uint32
	Owner, Instance              uintptr
	Filter, CustomFilter         *uint16
	MaxCustomFilter, FilterIndex uint32
	File                         *uint16
	MaxFile                      uint32
	FileTitle                    *uint16
	MaxFileTitle                 uint32
	InitialDir, Title            *uint16
	Flags                        uint32
	FileOffset, FileExtension    uint16
	DefaultExt                   *uint16
	CustomData, Hook             uintptr
	TemplateName                 *uint16
	Reserved                     uintptr
	ReservedCount, FlagsEx       uint32
}

func ptr(s string) *uint16 {
	p, _ := syscall.UTF16PtrFromString(s)
	return p
}

func winClass(name string, callback uintptr) bool {
	cursor, _, _ := loadCursor.Call(0, 32512)
	const appIconID = 1
	icon, _, _ := loadIcon.Call(module, appIconID)
	small, _, _ := loadImage.Call(module, appIconID, 1, 16, 16, 0x8000)
	if icon == 0 {
		icon, _, _ = loadIcon.Call(0, 32512)
	}
	if small == 0 {
		small = icon
	}
	class := windowClass{
		Size: uint32(unsafe.Sizeof(windowClass{})),
		Proc: callback, Instance: module,
		Icon: icon, SmallIcon: small, Cursor: cursor,
		Background: 16, ClassName: ptr(name),
	}
	value, _, _ := registerClass.Call(uintptr(unsafe.Pointer(&class)))
	return value != 0
}

func setWindowTheme(hwnd uintptr, dark bool) {
	if dwmSetAttribute.Find() != nil {
		return
	}
	var immersive uint32
	caption, text := uint32(0xffffffff), uint32(0xffffffff)
	if dark {
		immersive = 1
		caption, text = 0x001f1417, 0x00f8edf1 // COLORREF is BGR.
	}
	hr, _, _ := dwmSetAttribute.Call(hwnd, 20, uintptr(unsafe.Pointer(&immersive)), 4)
	if failed(hr) {
		dwmSetAttribute.Call(hwnd, 19, uintptr(unsafe.Pointer(&immersive)), 4)
	}
	dwmSetAttribute.Call(hwnd, 35, uintptr(unsafe.Pointer(&caption)), 4)
	dwmSetAttribute.Call(hwnd, 36, uintptr(unsafe.Pointer(&text)), 4)
}

func topWindow(class, title string, style, owner uintptr, x, y, w, h int) uintptr {
	window, _, _ := createWindow.Call(0x00010000, uintptr(unsafe.Pointer(ptr(class))), uintptr(unsafe.Pointer(ptr(title))), style,
		uintptr(x), uintptr(y), uintptr(w), uintptr(h), owner, 0, module, 0)
	return window
}

func alert(owner uintptr, text string, flags uintptr) {
	messageBox.Call(owner, uintptr(unsafe.Pointer(ptr(text))), uintptr(unsafe.Pointer(ptr("飞桨批量 OCR"))), flags|0x00010000)
}

func dpiFor(hwnd uintptr) int {
	if getDPI.Find() == nil {
		n, _, _ := getDPI.Call(hwnd)
		if n != 0 {
			return int(n)
		}
	}
	return 96
}

func pickFiles(owner uintptr) ([]string, error) {
	filter := "文档图片\000*.jpg;*.jpeg;*.png;*.webp;*.bmp;*.tif;*.tiff;*.pdf\000所有文件\000*.*\000\000"
	data := make([]uint16, 65536)
	dialog := openFile{Size: uint32(unsafe.Sizeof(openFile{})), Owner: owner,
		File: &data[0], MaxFile: uint32(len(data)), FilterIndex: 1,
		// Explorer-style, multi-select, existing paths only, preserve CWD and skip recent items.
		Flags: 0x00080000 | 0x00000200 | 0x00000800 | 0x00001000 | 0x00000008 | 0x02000000,
	}
	filters := utf16.Encode([]rune(filter))
	dialog.Filter = &filters[0]
	value, _, _ := openFileName.Call(uintptr(unsafe.Pointer(&dialog)))
	if value == 0 {
		code, _, _ := dialogError.Call()
		if code != 0 {
			return nil, fmt.Errorf("Windows 文件对话框出错（0x%X）", code)
		}
		return nil, nil
	}
	var parts []string
	start := 0
	for i, c := range data {
		if c == 0 {
			if i == start {
				break
			}
			parts = append(parts, syscall.UTF16ToString(data[start:i]))
			start = i + 1
		}
	}
	if len(parts) > 1 {
		result := make([]string, 0, len(parts)-1)
		for _, name := range parts[1:] {
			result = append(result, filepath.Join(parts[0], name))
		}
		return result, nil
	}
	return parts, nil
}

func copyClipboard(hwnd uintptr, text string) error {
	data := append(utf16.Encode([]rune(text)), 0)
	handle, _, _ := globalAlloc.Call(2, uintptr(len(data)*2))
	if handle == 0 {
		return errors.New("无法为剪贴板分配内存")
	}
	defer func() {
		if handle != 0 {
			globalFree.Call(handle)
		}
	}()
	buffer, _, _ := globalLock.Call(handle)
	if buffer == 0 {
		return errors.New("无法写入剪贴板内存")
	}
	copy(unsafe.Slice((*uint16)(unsafe.Pointer(buffer)), len(data)), data)
	globalUnlock.Call(handle)
	if ok, _, _ := openClipboard.Call(hwnd); ok == 0 {
		return errors.New("剪贴板正在使用，请重试")
	}
	defer closeClipboard.Call()
	emptyClipboard.Call()
	if ok, _, _ := setClipboard.Call(13, handle); ok == 0 {
		return errors.New("无法写入剪贴板")
	}
	handle = 0
	return nil
}
