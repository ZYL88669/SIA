package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	winClose           = 0x0010
	winDestroy         = 0x0002
	winCommand         = 0x0111
	winContextMenu     = 0x007b
	winLeftButtonUp    = 0x0202
	winRightButtonUp   = 0x0205
	winEndSession      = 0x0016
	winQueryEnd        = 0x0011
	winTrayCallback    = 0x8001
	winOpenPanel       = 0x8002
	winTraySelect      = 0x0400
	winTrayKeySelect   = 0x0401
	trayOpenCommand    = 101
	trayStartCommand   = 102
	trayStopCommand    = 103
	traySystemCommand  = 104
	trayExitCommand    = 105
	trayStartupCommand = 106
)

var (
	trayUser32   = windows.NewLazySystemDLL("user32.dll")
	trayShell32  = windows.NewLazySystemDLL("shell32.dll")
	trayKernel32 = windows.NewLazySystemDLL("kernel32.dll")

	trayFindWindow  = trayUser32.NewProc("FindWindowW")
	trayPostMessage = trayUser32.NewProc("PostMessageW")
	trayNotifyIcon  = trayShell32.NewProc("Shell_NotifyIconW")
)

type trayPoint struct{ X, Y int32 }

type trayWindowClass struct {
	Size, Style             uint32
	Callback                uintptr
	ClassExtra, WindowExtra int32
	Instance                uintptr
	Icon, Cursor, Brush     uintptr
	MenuName, ClassName     *uint16
	SmallIcon               uintptr
}

type trayMessage struct {
	Window  uintptr
	ID      uint32
	WParam  uintptr
	LParam  uintptr
	Time    uint32
	Point   trayPoint
	Private uint32
}

type trayIconData struct {
	Size                uint32
	Window              uintptr
	ID, Flags, Callback uint32
	Icon                uintptr
	Tip                 [128]uint16
	State, StateMask    uint32
	Info                [256]uint16
	Version             uint32
	InfoTitle           [64]uint16
	InfoFlags           uint32
	GUID                windows.GUID
	BalloonIcon         uintptr
}

type windowsTray struct {
	panel        panelInstance
	startup      string
	context      context.Context
	window, icon uintptr
	version4     bool
	taskbarEvent uintptr
	lastOpen     time.Time
	busy         atomic.Bool
}

func trayClassName(state string) string {
	sum := sha256.Sum256([]byte(strings.ToLower(filepath.Clean(state))))
	return "SIA.Tray." + hex.EncodeToString(sum[:8])
}

func findTrayWindow(class string) uintptr {
	wide, _ := windows.UTF16PtrFromString(class)
	window, _, _ := trayFindWindow.Call(uintptr(unsafe.Pointer(wide)), 0)
	return window
}

func launchTray(opt options) (bool, error) {
	if opt.platform != "windows" {
		return false, nil
	}
	return true, runWindowsTray(opt)
}

func runWindowsTray(opt options) error {
	class := trayClassName(opt.state)
	name, _ := windows.UTF16PtrFromString("Local\\" + class)
	handle, _, failure := trayKernel32.NewProc("CreateMutexW").Call(0, 0, uintptr(unsafe.Pointer(name)))
	if handle == 0 {
		return fmt.Errorf("无法启动 SIA 托盘：%w", failure)
	}
	defer windows.CloseHandle(windows.Handle(handle))
	if errors.Is(failure, windows.ERROR_ALREADY_EXISTS) {
		if opt.background {
			return nil
		}
		for range 80 {
			if window := findTrayWindow(class); window != 0 {
				if sent, _, _ := trayPostMessage.Call(window, winOpenPanel, 0, 0); sent != 0 {
					return nil
				}
			}
			time.Sleep(100 * time.Millisecond)
		}
		return errors.New("SIA 正在启动，请稍后再打开")
	}
	listener, err := listenTrayPanel(opt)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ready := make(chan panelInstance, 1)
	exited := make(chan struct{})
	var serverError error
	go func() {
		serverError = servePanel(ctx, opt, listener, ready)
		close(exited)
	}()
	var panel panelInstance
	select {
	case <-exited:
		return serverError
	case panel = <-ready:
	}
	tray := &windowsTray{panel: panel, startup: trayStartupLine(opt.startupArgs), context: ctx}
	err = tray.run(class, opt.assets, exited)
	cancel()
	<-exited
	return errors.Join(err, serverError)
}

func listenTrayPanel(opt options) (net.Listener, error) {
	address := listenAddress(opt.port)
	listener, err := net.Listen("tcp4", address)
	if err == nil {
		return listener, nil
	}
	// An earlier SIA with the same state directory must release it before this instance starts.
	raw, requestErr := requestPanel(opt, "/api/status", "GET", nil, time.Second)
	var existing status
	if requestErr == nil && json.Unmarshal(raw, &existing) == nil && existing.Platform == "windows" && existing.Version != "" {
		if existing.Running {
			return nil, errors.New("旧版 SIA 正在运行代理，请先关闭旧版代理再启动新版")
		}
		var reply struct {
			OK bool `json:"ok"`
		}
		raw, requestErr = requestPanel(opt, "/api/shutdown", "POST", nil, 3*time.Second)
		if requestErr != nil || json.Unmarshal(raw, &reply) != nil || !reply.OK {
			return nil, errors.New("无法关闭旧版 SIA，请关闭旧版后重试")
		}
		for range 50 {
			if listener, err = net.Listen("tcp4", address); err == nil {
				return listener, nil
			}
			time.Sleep(100 * time.Millisecond)
		}
		return nil, errors.New("旧版 SIA 尚未退出，请稍后重试")
	}
	if opt.port == panelPort {
		return net.Listen("tcp4", "127.0.0.1:0")
	}
	return nil, fmt.Errorf("管理端口 %d 已被占用", opt.port)
}

func shutdownTray(opt options) (bool, error) {
	if opt.platform != "windows" {
		return false, nil
	}
	window := findTrayWindow(trayClassName(opt.state))
	if window == 0 {
		return false, nil
	}
	var pid uint32
	trayUser32.NewProc("GetWindowThreadProcessId").Call(window, uintptr(unsafe.Pointer(&pid)))
	process, err := windows.OpenProcess(windows.SYNCHRONIZE, false, pid)
	if err != nil {
		return true, err
	}
	defer windows.CloseHandle(process)
	if sent, _, err := trayPostMessage.Call(window, winClose, 0, 0); sent == 0 {
		return true, err
	}
	result, err := windows.WaitForSingleObject(process, 20000)
	if err != nil {
		return true, err
	}
	if result != windows.WAIT_OBJECT_0 {
		return true, errors.New("SIA 正在关闭，请稍后重试")
	}
	return true, nil
}

func (t *windowsTray) run(class, assets string, exited <-chan struct{}) error {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	name, _ := windows.UTF16PtrFromString(class)
	title, _ := windows.UTF16PtrFromString("SIA")
	instance, _, _ := trayKernel32.NewProc("GetModuleHandleW").Call(0)
	windowClass := trayWindowClass{Callback: windows.NewCallback(t.windowMessage), Instance: instance, ClassName: name}
	windowClass.Size = uint32(unsafe.Sizeof(windowClass))
	if atom, _, err := trayUser32.NewProc("RegisterClassExW").Call(uintptr(unsafe.Pointer(&windowClass))); atom == 0 {
		return fmt.Errorf("无法注册 SIA 托盘窗口：%w", err)
	}
	defer trayUser32.NewProc("UnregisterClassW").Call(uintptr(unsafe.Pointer(name)), instance)
	window, _, err := trayUser32.NewProc("CreateWindowExW").Call(0, uintptr(unsafe.Pointer(name)), uintptr(unsafe.Pointer(title)), 0,
		0, 0, 0, 0, 0, 0, instance, 0)
	if window == 0 {
		return fmt.Errorf("无法创建 SIA 托盘窗口：%w", err)
	}
	t.window = window
	defer func() {
		if t.window != 0 {
			trayUser32.NewProc("DestroyWindow").Call(window)
		}
	}()
	taskbar, _ := windows.UTF16PtrFromString("TaskbarCreated")
	t.taskbarEvent, _, _ = trayUser32.NewProc("RegisterWindowMessageW").Call(uintptr(unsafe.Pointer(taskbar)))
	path, pathErr := windows.UTF16PtrFromString(filepath.Join(assets, "sia.ico"))
	if pathErr == nil {
		t.icon, _, _ = trayUser32.NewProc("LoadImageW").Call(0, uintptr(unsafe.Pointer(path)), 1, 0, 0, 0x50)
	}
	if t.icon == 0 {
		t.icon, _, _ = trayUser32.NewProc("LoadIconW").Call(0, 32512)
	} else {
		defer trayUser32.NewProc("DestroyIcon").Call(t.icon)
	}
	if !t.addIcon() {
		return errors.New("无法添加 SIA 托盘图标，请检查 Windows 任务栏")
	}
	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-exited:
			trayPostMessage.Call(window, winClose, 0, 0)
		case <-done:
		}
	}()
	get := trayUser32.NewProc("GetMessageW")
	translate := trayUser32.NewProc("TranslateMessage")
	dispatch := trayUser32.NewProc("DispatchMessageW")
	var message trayMessage
	for {
		result, _, err := get.Call(uintptr(unsafe.Pointer(&message)), 0, 0, 0)
		switch int32(result) {
		case -1:
			return fmt.Errorf("无法读取托盘事件：%w", err)
		case 0:
			return nil
		}
		translate.Call(uintptr(unsafe.Pointer(&message)))
		dispatch.Call(uintptr(unsafe.Pointer(&message)))
	}
}

func (t *windowsTray) iconData() trayIconData {
	return trayIconData{Size: uint32(unsafe.Sizeof(trayIconData{})), Window: t.window, ID: 1}
}

func (t *windowsTray) addIcon() bool {
	data := t.iconData()
	data.Flags, data.Callback, data.Icon = 0x87, winTrayCallback, t.icon
	copy(data.Tip[:], windows.StringToUTF16("SIA"))
	if result, _, _ := trayNotifyIcon.Call(0, uintptr(unsafe.Pointer(&data))); result == 0 {
		return false
	}
	data.Version = 4
	result, _, _ := trayNotifyIcon.Call(4, uintptr(unsafe.Pointer(&data)))
	t.version4 = result != 0
	return true
}

func (t *windowsTray) windowMessage(window, message, wParam, lParam uintptr) uintptr {
	switch message {
	case winTrayCallback:
		switch uint16(lParam) {
		case winTraySelect, winTrayKeySelect, winLeftButtonUp:
			t.openPanel()
		case winContextMenu:
			t.showMenu(wParam)
		case winRightButtonUp:
			if !t.version4 {
				t.showMenu(0)
			}
		}
		return 0
	case winOpenPanel:
		t.openPanel()
		return 0
	case winCommand:
		t.menuCommand(uint16(wParam))
		return 0
	case winQueryEnd:
		return 1
	case winEndSession:
		if wParam != 0 {
			trayUser32.NewProc("DestroyWindow").Call(window)
		}
		return 0
	case winClose:
		trayUser32.NewProc("DestroyWindow").Call(window)
		return 0
	case winDestroy:
		data := t.iconData()
		trayNotifyIcon.Call(2, uintptr(unsafe.Pointer(&data)))
		t.window = 0
		trayUser32.NewProc("PostQuitMessage").Call(0)
		return 0
	}
	if message != 0 && message == t.taskbarEvent {
		t.addIcon()
		return 0
	}
	result, _, _ := trayUser32.NewProc("DefWindowProcW").Call(window, message, wParam, lParam)
	return result
}

func (t *windowsTray) openPanel() {
	now := time.Now()
	if now.Sub(t.lastOpen) < 350*time.Millisecond {
		return
	}
	t.lastOpen = now
	window := t.window
	url, _ := windows.UTF16PtrFromString("http://" + t.panel.address + "/?key=" + t.panel.key)
	verb, _ := windows.UTF16PtrFromString("open")
	go func() {
		result, _, _ := trayShell32.NewProc("ShellExecuteW").Call(window, uintptr(unsafe.Pointer(verb)), uintptr(unsafe.Pointer(url)), 0, 0, 1)
		if result <= 32 {
			showTrayError(window, "无法打开默认浏览器，请检查 Windows 默认应用设置")
		}
	}()
}

func (t *windowsTray) showMenu(anchor uintptr) {
	menu, _, _ := trayUser32.NewProc("CreatePopupMenu").Call()
	if menu == 0 {
		return
	}
	defer trayUser32.NewProc("DestroyMenu").Call(menu)
	appendItem := trayUser32.NewProc("AppendMenuW")
	add := func(command uintptr, label string, flags uintptr) {
		wide, _ := windows.UTF16PtrFromString(label)
		appendItem.Call(menu, flags, command, uintptr(unsafe.Pointer(wide)))
	}
	var running, system bool
	s := t.panel.supervisor
	ready := !t.busy.Load() && s.mu.TryLock()
	if ready {
		running, system = s.runningLocked(), s.profile.System
		s.mu.Unlock()
	}
	disabled := func(enabled bool) uintptr {
		if enabled {
			return 0
		}
		return 1 // MF_GRAYED
	}
	add(trayOpenCommand, "打开 SIA", 0)
	appendItem.Call(menu, 0x800, 0, 0)
	add(trayStartCommand, "开启代理", disabled(ready && !running))
	add(trayStopCommand, "关闭代理", disabled(ready && running))
	systemFlags := disabled(ready)
	if system {
		systemFlags |= 8 // MF_CHECKED
	}
	add(traySystemCommand, "Windows 系统代理", systemFlags)
	startup, startupErr := readTrayStartup(t.startup)
	startupFlags := disabled(startupErr == nil)
	if startup {
		startupFlags |= 8 // MF_CHECKED
	}
	add(trayStartupCommand, "开机自启", startupFlags)
	appendItem.Call(menu, 0x800, 0, 0)
	add(trayExitCommand, "退出 SIA", 0)
	position := trayPoint{X: int32(int16(anchor)), Y: int32(int16(anchor >> 16))}
	if anchor == 0 {
		trayUser32.NewProc("GetCursorPos").Call(uintptr(unsafe.Pointer(&position)))
	}
	trayUser32.NewProc("SetForegroundWindow").Call(t.window)
	trayUser32.NewProc("TrackPopupMenuEx").Call(menu, 2, uintptr(position.X), uintptr(position.Y), t.window, 0)
	if t.window != 0 {
		trayPostMessage.Call(t.window, 0, 0, 0)
	}
}

func (t *windowsTray) menuCommand(command uint16) {
	var action string
	switch command {
	case trayOpenCommand:
		t.openPanel()
		return
	case trayExitCommand:
		trayUser32.NewProc("DestroyWindow").Call(t.window)
		return
	case trayStartupCommand:
		if err := changeTrayStartup(t.startup); err != nil {
			showTrayError(t.window, "无法保存开机自启设置，请检查 Windows 启动项权限")
		}
		return
	case trayStartCommand:
		action = "start"
	case trayStopCommand:
		action = "stop"
	case traySystemCommand:
		action = "system"
	default:
		return
	}
	if !t.busy.CompareAndSwap(false, true) {
		return
	}
	window := t.window
	go func() {
		defer t.busy.Store(false)
		s := t.panel.supervisor
		s.mu.Lock()
		if t.context.Err() != nil {
			s.mu.Unlock()
			return
		}
		err := s.mutate(t.context, changes{Action: action, Enabled: !s.profile.System})
		if err != nil {
			s.noteOperationFailure(action, err)
		}
		s.mu.Unlock()
		if err != nil && t.context.Err() == nil {
			showTrayError(window, err.Error())
		}
	}()
}

func showTrayError(window uintptr, message string) {
	wire, err := windows.UTF16PtrFromString(message)
	if err != nil {
		return
	}
	title, _ := windows.UTF16PtrFromString("SIA")
	trayUser32.NewProc("MessageBoxW").Call(window, uintptr(unsafe.Pointer(wire)), uintptr(unsafe.Pointer(title)), 0x10)
}
