package main

import (
	"bytes"
	_ "embed"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"
	"unsafe"
)

//go:embed ui/index.html
var appHTML string

//go:embed ui/app.css
var appCSS string

//go:embed ui/app.js
var appJS string

//go:embed ui/icons.woff2
var materialIcons []byte

//go:embed ui/app-icon.png
var appIcon []byte

//go:embed ui/WebView2Loader.dll
var webViewLoader []byte

const (
	wmBridge = 0x8001
	wmFocus  = 0x0007
	wmMove   = 0x0003
)

var (
	ole32        = syscall.NewLazyDLL("ole32.dll")
	oleInit      = ole32.NewProc("OleInitialize")
	oleUninit    = ole32.NewProc("OleUninitialize")
	coFree       = ole32.NewProc("CoTaskMemFree")
	coCreate     = ole32.NewProc("CoCreateInstance")
	postMessage  = user32.NewProc("PostMessageW")
	shellExecute = shell32.NewProc("ShellExecuteW")
	app          *desktop
	windowProc   = syscall.NewCallback(desktopWindowProc)
)

// The slots below are defined by the Win32 WebView2 SDK and IUnknown.
const (
	comQuery               = 0
	comAddRef              = 1
	comRelease             = 2
	createController       = 3
	controllerVisible      = 4
	controllerBounds       = 6
	controllerFocus        = 12
	controllerParentMoved  = 23
	controllerClose        = 24
	controllerView         = 25
	viewSettings           = 3
	viewLoadHTML           = 6
	viewNavigationStarting = 7
	viewSendJSON           = 32
	viewReceiveMessage     = 34
	viewNewWindow          = 44
	argsSource             = 3
	argsMessage            = 5
	argsAdditionalObjects  = 6
	navigationURI          = 3
	navigationCancel       = 8
	newWindowHandled       = 6
)

type guid [16]byte

func makeGUID(s string) guid {
	bytes, err := hex.DecodeString(strings.ReplaceAll(s, "-", ""))
	if err != nil || len(bytes) != 16 {
		panic("invalid GUID constant")
	}
	return guid{bytes[3], bytes[2], bytes[1], bytes[0], bytes[5], bytes[4], bytes[7], bytes[6],
		bytes[8], bytes[9], bytes[10], bytes[11], bytes[12], bytes[13], bytes[14], bytes[15]}
}

var (
	unknownID             = makeGUID("00000000-0000-0000-c000-000000000046")
	environmentCallbackID = makeGUID("4e8a3389-c9d8-4bd2-b6b5-124fee6cc14d")
	controllerCallbackID  = makeGUID("6c4819f3-c9b7-4260-8127-c9f5bde7f68c")
	navCallbackID         = makeGUID("9adbe429-f36d-432b-9ddc-f8881fbd76e3")
	messageCallbackID     = makeGUID("57213f19-00e6-49fa-8e07-898ea01ecbd2")
	newWindowCallbackID   = makeGUID("d4c185fe-c81c-4989-97af-2d3fa7ab5651")
	additionalObjectsID   = makeGUID("06fc7ab7-c90c-4297-9389-33ca01cf6d5e")
	fileID                = makeGUID("f2c19559-6bc1-4583-a757-90021be9afec")
	fileOpenClass         = makeGUID("dc1c5a9c-e88a-4dde-a5a1-60f82a20aef7")
	fileOpenID            = makeGUID("d57c7288-d4ad-4768-be02-9d969532d960")
)

type comHandler struct {
	vtbl     *[4]uintptr
	iid      guid
	onInvoke func(uintptr, uintptr)
}

var handlersVTable = [4]uintptr{
	syscall.NewCallback(func(h *comHandler, iid *guid, out *uintptr) uintptr {
		if out == nil {
			return 0x80004003
		}
		*out = 0
		if iid != nil && (*iid == h.iid || *iid == unknownID) {
			*out = uintptr(unsafe.Pointer(h))
			return 0
		}
		return 0x80004002
	}),
	syscall.NewCallback(func(uintptr) uintptr { return 1 }),
	syscall.NewCallback(func(uintptr) uintptr { return 1 }),
	syscall.NewCallback(func(h *comHandler, a, b uintptr) uintptr { h.onInvoke(a, b); return 0 }),
}

func (d *desktop) handler(iid guid, f func(uintptr, uintptr)) *comHandler {
	h := &comHandler{vtbl: &handlersVTable, iid: iid, onInvoke: f}
	d.handlers = append(d.handlers, h)
	return h
}

//go:uintptrescapes
func com(obj uintptr, method int, args ...uintptr) uintptr {
	methods := *(**[128]uintptr)(unsafe.Pointer(obj))
	input := append([]uintptr{obj}, args...)
	value, _, _ := syscall.SyscallN(methods[method], input...)
	return value
}

func failed(code uintptr) bool { return int32(code) < 0 }

func query(obj uintptr, id *guid) uintptr {
	var next uintptr
	if obj != 0 {
		com(obj, comQuery, uintptr(unsafe.Pointer(id)), uintptr(unsafe.Pointer(&next)))
	}
	return next
}

func coString(s *uint16) string {
	if s == nil {
		return ""
	}
	defer coFree.Call(uintptr(unsafe.Pointer(s)))
	n := 0
	for *(*uint16)(unsafe.Add(unsafe.Pointer(s), n*2)) != 0 {
		n++
	}
	return syscall.UTF16ToString(unsafe.Slice(s, n))
}

func getCoString(obj uintptr, index int) string {
	var s *uint16
	com(obj, index, uintptr(unsafe.Pointer(&s)))
	return coString(s)
}

func runGUI() {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if setDPIAware.Find() == nil {
		setDPIAware.Call(^uintptr(3))
	}
	var ids [2]uint32
	if n, _, _ := consolePIDs.Call(uintptr(unsafe.Pointer(&ids[0])), 2); n == 1 {
		if console, _, _ := getConsole.Call(); console != 0 {
			showWindow.Call(console, 0)
		}
	}
	exe, err := os.Executable()
	if err != nil {
		alert(0, err.Error(), 0x10)
		return
	}
	root := filepath.Dir(exe)
	runtimeDir, err := appSubdirectory(root, ".runtime")
	if err != nil {
		alert(0, err.Error(), 0x10)
		return
	}
	profile, err := appSubdirectory(runtimeDir, "webview")
	if err != nil {
		alert(0, err.Error(), 0x10)
		return
	}
	for key, value := range map[string]string{
		"WEBVIEW2_USER_DATA_FOLDER":             profile,
		"WEBVIEW2_ADDITIONAL_BROWSER_ARGUMENTS": "--disable-logging --disable-crash-reporter --disable-background-networking --disable-component-update --disable-gpu-shader-disk-cache --disk-cache-size=1048576 --media-cache-size=1048576",
		"TEMP":                                  runtimeDir,
		"TMP":                                   runtimeDir,
	} {
		if err := os.Setenv(key, value); err != nil {
			alert(0, err.Error(), 0x10)
			return
		}
	}
	loaderPath := filepath.Join(runtimeDir, "WebView2Loader.dll")
	if current, _ := os.ReadFile(loaderPath); !bytes.Equal(current, webViewLoader) {
		if err := writeAtomic(loaderPath, webViewLoader); err != nil {
			alert(0, err.Error(), 0x10)
			return
		}
	}
	loader, err := syscall.LoadDLL(loaderPath)
	if err != nil {
		alert(0, "无法加载 Microsoft WebView2。\n"+err.Error(), 0x10)
		return
	}
	defer loader.Release()
	createEnvironment, err := loader.FindProc("CreateCoreWebView2EnvironmentWithOptions")
	if err != nil {
		alert(0, err.Error(), 0x10)
		return
	}
	if hr, _, _ := oleInit.Call(0); failed(hr) {
		alert(0, fmt.Sprintf("Windows 窗口初始化失败（0x%08X）", uint32(hr)), 0x10)
		return
	}
	defer oleUninit.Call()
	module, _, _ = exeModule.Call(0)
	if !winClass("PortablePaddleOCRMaterialWindow", windowProc) {
		alert(0, "无法注册应用窗口", 0x10)
		return
	}
	css := strings.ReplaceAll(appCSS, "@@ICONS@@", base64.StdEncoding.EncodeToString(materialIcons))
	cfg, _ := readSettings()
	theme := normalizeTheme(cfg.Theme)
	page := strings.NewReplacer("@@STYLES@@", css, "@@SCRIPTS@@", appJS,
		"@@APP_ICON@@", base64.StdEncoding.EncodeToString(appIcon), "@@THEME@@", theme).Replace(appHTML)
	app = &desktop{
		folder:  root,
		html:    page,
		state:   desktopState{Rows: []*desktopRow{}},
		events:  make(chan desktopEvent, 128),
		closing: make(chan struct{}),
		theme:   theme,
	}
	const useDefault = 0x80000000
	app.hwnd = topWindow("PortablePaddleOCRMaterialWindow", "飞桨批量 OCR", wsOverlappedWindow, 0, useDefault, useDefault, 1160, 760)
	if app.hwnd == 0 {
		alert(0, "无法创建应用窗口", 0x10)
		return
	}
	setWindowTheme(app.hwnd, theme == "dark")

	env := app.handler(environmentCallbackID, app.environmentReady)
	hr, _, _ := createEnvironment.Call(0, uintptr(unsafe.Pointer(ptr(profile))), 0, uintptr(unsafe.Pointer(env)))
	if failed(hr) {
		alert(app.hwnd, fmt.Sprintf("无法启动 Windows WebView2 运行时（0x%08X）。请确认系统已安装该组件。", uint32(hr)), 0x10)
		destroyWindow.Call(app.hwnd)
		return
	}
	setTimer.Call(app.hwnd, 1, 80, 0)
	showWindow.Call(app.hwnd, 5)
	deadline := time.AfterFunc(20*time.Second, func() { postMessage.Call(app.hwnd, wmBridge, 1, 0) })
	defer deadline.Stop()
	var msg winMessage
	for {
		value, _, _ := getMessage.Call(uintptr(unsafe.Pointer(&msg)), 0, 0, 0)
		if int32(value) <= 0 {
			break
		}
		translateMessage.Call(uintptr(unsafe.Pointer(&msg)))
		dispatchMessage.Call(uintptr(unsafe.Pointer(&msg)))
	}
	runtime.KeepAlive(app)
}

func (d *desktop) environmentReady(hr, env uintptr) {
	if failed(hr) || env == 0 {
		d.failStartup("启动 WebView2 环境失败", hr)
		return
	}
	h := d.handler(controllerCallbackID, d.controllerReady)
	if hr := com(env, createController, d.hwnd, uintptr(unsafe.Pointer(h))); failed(hr) {
		d.failStartup("创建界面控件失败", hr)
	}
}

func (d *desktop) controllerReady(hr, controller uintptr) {
	if failed(hr) || controller == 0 {
		d.failStartup("无法初始化界面控件", hr)
		return
	}
	com(controller, comAddRef)
	d.controller = controller
	if hr := com(controller, controllerView, uintptr(unsafe.Pointer(&d.view))); failed(hr) || d.view == 0 {
		d.failStartup("无法取得界面控件", hr)
		return
	}
	var settings uintptr
	com(d.view, viewSettings, uintptr(unsafe.Pointer(&settings)))
	if settings != 0 {
		// Standard editing context menus remain available for copy, cut, paste and selection.
		for _, putter := range []int{8, 10, 12, 16, 18} {
			com(settings, putter, 0)
		}
		com(settings, 14, 1)
		com(settings, comRelease)
	}
	if !d.listen(viewNavigationStarting, navCallbackID, func(_ uintptr, args uintptr) {
		uri := getCoString(args, navigationURI)
		if uri != "about:blank" && (d.pageReady || !strings.HasPrefix(uri, "data:text/html")) {
			com(args, navigationCancel, 1)
		}
	}) || !d.listen(viewNewWindow, newWindowCallbackID, func(_ uintptr, args uintptr) {
		com(args, newWindowHandled, 1)
	}) || !d.listen(viewReceiveMessage, messageCallbackID, d.receive) {
		return
	}
	d.resize()
	com(controller, controllerVisible, 1)
	if hr := com(d.view, viewLoadHTML, uintptr(unsafe.Pointer(ptr(d.html)))); failed(hr) {
		d.failStartup("无法加载界面", hr)
	}
	d.html = ""
}

func (d *desktop) listen(method int, id guid, f func(uintptr, uintptr)) bool {
	handler := d.handler(id, f)
	var token int64
	if hr := com(d.view, method, uintptr(unsafe.Pointer(handler)), uintptr(unsafe.Pointer(&token))); failed(hr) {
		d.failStartup("无法启用界面消息", hr)
		return false
	}
	return true
}

func (d *desktop) failStartup(message string, hr uintptr) {
	d.startError = fmt.Sprintf("%s（0x%08X）", message, uint32(hr))
	postMessage.Call(d.hwnd, wmBridge, 0, 0)
}

func (d *desktop) receive(_ uintptr, args uintptr) {
	if getCoString(args, argsSource) != "about:blank" {
		return
	}
	message := getCoString(args, argsMessage)
	if len(message) > 2<<20 {
		return
	}
	var req uiRequest
	if json.Unmarshal([]byte(message), &req) != nil || req.ID <= 0 {
		return
	}
	if req.Op == "drop" {
		req.files = webViewDropPaths(args)
	}
	d.requests = append(d.requests, req)
	postMessage.Call(d.hwnd, wmBridge, 0, 0)
}

func webViewDropPaths(args uintptr) []string {
	extended := query(args, &additionalObjectsID)
	if extended == 0 {
		return nil
	}
	defer com(extended, comRelease)
	var collection uintptr
	com(extended, argsAdditionalObjects, uintptr(unsafe.Pointer(&collection)))
	if collection == 0 {
		return nil
	}
	defer com(collection, comRelease)
	var count uint32
	com(collection, 3, uintptr(unsafe.Pointer(&count)))
	paths := make([]string, 0, count)
	for i := uint32(0); i < count; i++ {
		var item uintptr
		com(collection, 4, uintptr(i), uintptr(unsafe.Pointer(&item)))
		if item == 0 {
			continue
		}
		file := query(item, &fileID)
		com(item, comRelease)
		if file == 0 {
			continue
		}
		path := getCoString(file, 3)
		com(file, comRelease)
		if filepath.IsAbs(path) {
			paths = append(paths, path)
		}
	}
	return paths
}

func (d *desktop) send(v any) {
	if d.view == 0 {
		return
	}
	encoded, err := json.Marshal(v)
	if err == nil {
		com(d.view, viewSendJSON, uintptr(unsafe.Pointer(ptr(string(encoded)))))
	}
}

func (d *desktop) resize() {
	if d.controller == 0 {
		return
	}
	var r rect
	getClientRect.Call(d.hwnd, uintptr(unsafe.Pointer(&r)))
	// The Windows x64 ABI passes the 16-byte RECT by reference.
	com(d.controller, controllerBounds, uintptr(unsafe.Pointer(&r)))
}

func desktopWindowProc(hwnd uintptr, msg uint32, w, l uintptr) uintptr {
	d := app
	switch msg {
	case wmGetMinMaxInfo:
		info := (*minMaxInfo)(unsafe.Pointer(l))
		dpi := dpiFor(hwnd)
		info.MinTrackSize = point{int32(790 * dpi / 96), int32(585 * dpi / 96)}
		return 0
	case wmSize:
		if d != nil {
			d.resize()
		}
		return 0
	case wmDPIChanged:
		r := (*rect)(unsafe.Pointer(l))
		setWindowPos.Call(hwnd, 0, uintptr(r.Left), uintptr(r.Top), uintptr(r.Right-r.Left), uintptr(r.Bottom-r.Top), 0x0014)
		return 0
	case wmMove:
		if d != nil && d.controller != 0 {
			com(d.controller, controllerParentMoved)
		}
	case wmFocus:
		if d != nil && d.controller != 0 {
			com(d.controller, controllerFocus, 0)
		}
	case wmTimer:
		if d != nil {
			d.drain()
		}
		return 0
	case wmBridge:
		if d == nil {
			return 0
		}
		if d.startError != "" || (w == 1 && !d.pageReady) {
			message := d.startError
			if message == "" {
				message = "启动 Windows WebView2 超时"
			}
			alert(hwnd, message, 0x10)
			destroyWindow.Call(hwnd)
			return 0
		}
		requests := d.requests
		d.requests = nil
		for _, req := range requests {
			value, err := d.dispatch(req)
			reply := map[string]any{"id": req.ID, "value": value}
			if err != nil {
				reply["error"] = err.Error()
			}
			d.send(reply)
		}
		return 0
	case wmDestroy:
		if d != nil {
			close(d.closing)
			if d.cancel != nil {
				d.cancel()
			}
			if d.controller != 0 {
				com(d.controller, controllerClose)
			}
			if d.view != 0 {
				com(d.view, comRelease)
				d.view = 0
			}
			if d.controller != 0 {
				com(d.controller, comRelease)
				d.controller = 0
			}
		}
		postQuit.Call(0)
		return 0
	}
	value, _, _ := defWindowProc.Call(hwnd, uintptr(msg), w, l)
	return value
}

func pickFolder(owner uintptr) (string, error) {
	var dialog uintptr
	hr, _, _ := coCreate.Call(uintptr(unsafe.Pointer(&fileOpenClass)), 0, 1, uintptr(unsafe.Pointer(&fileOpenID)), uintptr(unsafe.Pointer(&dialog)))
	if failed(hr) || dialog == 0 {
		return "", fmt.Errorf("无法打开文件夹选择窗口（0x%08X）", uint32(hr))
	}
	defer com(dialog, comRelease)
	var flags uint32
	com(dialog, 10, uintptr(unsafe.Pointer(&flags)))
	com(dialog, 9, uintptr(flags|0x20|0x40|0x02000000))
	com(dialog, 17, uintptr(unsafe.Pointer(ptr("选择要识别的文件夹"))))
	hr = com(dialog, 3, owner)
	if uint32(hr) == 0x800704C7 {
		return "", nil
	}
	if failed(hr) {
		return "", fmt.Errorf("读取文件夹失败（0x%08X）", uint32(hr))
	}
	var item uintptr
	com(dialog, 20, uintptr(unsafe.Pointer(&item)))
	if item == 0 {
		return "", nil
	}
	defer com(item, comRelease)
	var path *uint16
	com(item, 5, 0x80058000, uintptr(unsafe.Pointer(&path)))
	return coString(path), nil
}

func openLocation(owner uintptr, target string) error {
	code, _, _ := shellExecute.Call(owner, uintptr(unsafe.Pointer(ptr("open"))), uintptr(unsafe.Pointer(ptr(target))), 0, 0, 1)
	if code <= 32 {
		return fmt.Errorf("Windows 无法打开此位置（%d）", code)
	}
	return nil
}
