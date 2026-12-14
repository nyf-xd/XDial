//go:build windows

package main

import (
	"context"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
	"unsafe"

	"github.com/kafeifei/xdial/core/windowsdesktop"
	"golang.org/x/sys/windows"
)

const (
	wmDestroy = 0x0002
	wmClose   = 0x0010
	wmCommand = 0x0111
	wmTimer   = 0x0113
	wmApp     = 0x8000
	wmResult  = wmApp + 2
	wmAppDone = wmApp + 3

	idConnect     = 1
	idDisconnect  = 2
	idRefresh     = 3
	idSaveCred    = 4
	idImport      = 5
	idProfileCtl  = 6
	idScenarioCtl = 7
	idServer      = 8
	idUser        = 9
	idPass        = 10
	idShow        = 20
	idExit        = 21

	// Control notifications.
	bnClicked    = 0
	cbnSelChange = 1
	enChange     = 0x0300

	// Window styles.
	wsOverlapped = 0x00CF0000
	wsVisible    = 0x10000000
	wsChild      = 0x40000000
	wsTabStop    = 0x00010000
	wsVScroll    = 0x00200000
	wsBorder     = 0x00800000

	// Edit styles.
	esAutoHScroll = 0x0080
	esPassword    = 0x0020

	// Combo box styles and messages.
	cbsDropDownList = 0x0003
	cbResetContent  = 0x014B
	cbGetCurSel     = 0x0147
	cbSetCurSel     = 0x014E
	cbAddString     = 0x0143
	cbGetCurSelFail = -1

	// List of tray callback messages.
	wmLButtonUp     = 0x0202
	wmLButtonDblClk = 0x0203
	wmRButtonUp     = 0x0205
	wmContextMenu   = 0x007B
	wmNull          = 0x0000

	mfString       = 0x0000
	mfSeparator    = 0x0800
	tpmRightButton = 0x0002
	tpmReturnCmd   = 0x0100
	tpmNoNotify    = 0x0080

	nimAdd     = 0
	nimModify  = 1
	nimDelete  = 2
	nifMessage = 1
	nifIcon    = 2
	nifTip     = 4

	swHide = 0
	swShow = 5

	ofnFileMustExist = 0x00001000
	ofnPathMustExist = 0x00000800
	ofnNoChangeDir   = 0x00000008
)

var (
	user32   = windows.NewLazySystemDLL("user32.dll")
	shell32  = windows.NewLazySystemDLL("shell32.dll")
	comdlg32 = windows.NewLazySystemDLL("comdlg32.dll")

	procRegisterClass = user32.NewProc("RegisterClassExW")
	procCreateWindow  = user32.NewProc("CreateWindowExW")
	procDefWindowProc = user32.NewProc("DefWindowProcW")
	procGetMessage    = user32.NewProc("GetMessageW")
	procTranslate     = user32.NewProc("TranslateMessage")
	procDispatch      = user32.NewProc("DispatchMessageW")
	procShowWindow    = user32.NewProc("ShowWindow")
	procSetText       = user32.NewProc("SetWindowTextW")
	procGetText       = user32.NewProc("GetWindowTextW")
	procGetFocus      = user32.NewProc("GetFocus")
	procSendMessage   = user32.NewProc("SendMessageW")
	procPostQuit      = user32.NewProc("PostQuitMessage")
	procPostMessage   = user32.NewProc("PostMessageW")
	procLoadIcon      = user32.NewProc("LoadIconW")
	procLoadCursor    = user32.NewProc("LoadCursorW")
	procSetTimer      = user32.NewProc("SetTimer")
	procDestroy       = user32.NewProc("DestroyWindow")
	procNotify        = shell32.NewProc("Shell_NotifyIconW")
	procCreateMenu    = user32.NewProc("CreatePopupMenu")
	procAppendMenu    = user32.NewProc("AppendMenuW")
	procTrackMenu     = user32.NewProc("TrackPopupMenu")
	procDestroyMenu   = user32.NewProc("DestroyMenu")
	procCursorPos     = user32.NewProc("GetCursorPos")
	procForeground    = user32.NewProc("SetForegroundWindow")
	procGetOpenFile   = comdlg32.NewProc("GetOpenFileNameW")

	wndProc = windows.NewCallback(windowProc)
	desktop desktopState
	// uiMu guards the fields below; the window thread renders them on wmResult.
	uiMu         sync.Mutex
	uiRefreshing bool
	uiActing     bool
	uiActionSeq  uint64
	uiView       windowsdesktop.View
	uiOutcome    windowsdesktop.Outcome
	uiClearPass  bool
	uiProgress   string

	// UI-thread only state.
	uiProfiles    []windowsdesktop.ProfileSource
	uiScenarios   []windowsdesktop.Scenario
	uiProfileSig  string
	uiScenarioSig string
	uiSyncing     bool
)

type desktopState struct {
	ctrl    *windowsdesktop.Controller
	managed *managedService
	hwnd    windows.Handle
	status  windows.Handle
	detail  windows.Handle
	profile windows.Handle
	scene   windows.Handle
	server  windows.Handle
	user    windows.Handle
	pass    windows.Handle
}

type wndClassEx struct {
	Size       uint32
	Style      uint32
	WndProc    uintptr
	ClsExtra   int32
	WndExtra   int32
	Instance   windows.Handle
	Icon       windows.Handle
	Cursor     windows.Handle
	Background windows.Handle
	MenuName   *uint16
	ClassName  *uint16
	IconSm     windows.Handle
}

type point struct{ X, Y int32 }

type msg struct {
	HWND    windows.Handle
	Message uint32
	WParam  uintptr
	LParam  uintptr
	Time    uint32
	Point   point
}

type notifyIcon struct {
	Size     uint32
	Wnd      windows.Handle
	ID       uint32
	Flags    uint32
	Callback uint32
	Icon     windows.Handle
	Tip      [128]uint16
}

type openFileName struct {
	structSize    uint32
	owner         windows.Handle
	instance      windows.Handle
	filter        *uint16
	customFilter  *uint16
	maxCustFilter uint32
	filterIndex   uint32
	file          *uint16
	maxFile       uint32
	fileTitle     *uint16
	maxFileTitle  uint32
	initialDir    *uint16
	title         *uint16
	flags         uint32
	fileOffset    uint16
	fileExtension uint16
	defExt        *uint16
	custData      uintptr
	hook          uintptr
	templateName  *uint16
	pvReserved    uintptr
	dwReserved    uint32
	flagsEx       uint32
}

func runUI(dir string, endpoint windowsdesktop.Endpoint, managed *managedService) error {
	runtime.LockOSThread()
	controller, err := openController(dir, endpoint)
	if err != nil {
		return err
	}
	desktop.ctrl = controller
	desktop.managed = managed
	class, _ := windows.UTF16PtrFromString("XDialDesktop")
	icon, _, _ := procLoadIcon.Call(0, 32512)
	cursor, _, _ := procLoadCursor.Call(0, 32512)
	wc := wndClassEx{
		Size: uint32(unsafe.Sizeof(wndClassEx{})), WndProc: wndProc, Icon: windows.Handle(icon),
		Cursor: windows.Handle(cursor), Background: 6, ClassName: class,
	}
	if atom, _, err := procRegisterClass.Call(uintptr(unsafe.Pointer(&wc))); atom == 0 {
		return err
	}
	title, _ := windows.UTF16PtrFromString("XDial")
	hwnd, _, err := procCreateWindow.Call(0, uintptr(unsafe.Pointer(class)), uintptr(unsafe.Pointer(title)),
		wsOverlapped|wsVisible, 80, 80, 580, 340, 0, 0, 0, 0)
	if hwnd == 0 {
		return err
	}
	desktop.hwnd = windows.Handle(hwnd)

	createChild(hwnd, "STATIC", "", 16, 12, 540, 22, 0)
	desktop.status = lastChild
	createChild(hwnd, "STATIC", "", 16, 36, 540, 48, 0)
	desktop.detail = lastChild

	createChild(hwnd, "STATIC", "Profile", 16, 100, 80, 22, 0)
	desktop.profile = createCombo(hwnd, 100, 96, 320, 200, idProfileCtl)
	createChild(hwnd, "STATIC", "场景", 16, 132, 80, 22, 0)
	desktop.scene = createCombo(hwnd, 100, 128, 320, 200, idScenarioCtl)

	createChild(hwnd, "STATIC", "VPN 服务器", 16, 168, 90, 22, 0)
	desktop.server = createEdit(hwnd, 110, 164, 400, 24, idServer, false)
	createChild(hwnd, "STATIC", "账号", 16, 200, 90, 22, 0)
	desktop.user = createEdit(hwnd, 110, 196, 400, 24, idUser, false)
	createChild(hwnd, "STATIC", "密码", 16, 232, 90, 22, 0)
	desktop.pass = createEdit(hwnd, 110, 228, 400, 24, idPass, true)

	createChild(hwnd, "BUTTON", "保存凭据", 16, 268, 100, 30, idSaveCred)
	createChild(hwnd, "BUTTON", "导入 Profile", 124, 268, 110, 30, idImport)
	createChild(hwnd, "BUTTON", "连接", 242, 268, 90, 30, idConnect)
	createChild(hwnd, "BUTTON", "断开", 340, 268, 90, 30, idDisconnect)
	createChild(hwnd, "BUTTON", "刷新", 438, 268, 90, 30, idRefresh)
	addTray()
	procSetTimer.Call(hwnd, 1, 2000, 0)
	refreshWindow()
	var message msg
	for {
		ret, _, _ := procGetMessage.Call(uintptr(unsafe.Pointer(&message)), 0, 0, 0)
		if int32(ret) <= 0 {
			break
		}
		procTranslate.Call(uintptr(unsafe.Pointer(&message)))
		procDispatch.Call(uintptr(unsafe.Pointer(&message)))
	}
	return nil
}

var lastChild windows.Handle

func createChild(parent uintptr, className, label string, x, y, w, h int32, id uintptr) {
	class, _ := windows.UTF16PtrFromString(className)
	text, _ := windows.UTF16PtrFromString(label)
	style := uintptr(wsChild | wsVisible)
	if className == "BUTTON" {
		style |= wsTabStop
	}
	child, _, _ := procCreateWindow.Call(0, uintptr(unsafe.Pointer(class)), uintptr(unsafe.Pointer(text)),
		style, uintptr(x), uintptr(y), uintptr(w), uintptr(h), parent, id, 0, 0)
	lastChild = windows.Handle(child)
}

func createEdit(parent uintptr, x, y, w, h int32, id uintptr, password bool) windows.Handle {
	class, _ := windows.UTF16PtrFromString("EDIT")
	style := uintptr(wsChild | wsVisible | wsTabStop | wsBorder | esAutoHScroll)
	if password {
		style |= esPassword
	}
	child, _, _ := procCreateWindow.Call(0, uintptr(unsafe.Pointer(class)), 0,
		style, uintptr(x), uintptr(y), uintptr(w), uintptr(h), parent, id, 0, 0)
	lastChild = windows.Handle(child)
	return lastChild
}

func createCombo(parent uintptr, x, y, w, h int32, id uintptr) windows.Handle {
	class, _ := windows.UTF16PtrFromString("COMBOBOX")
	style := uintptr(wsChild | wsVisible | wsTabStop | wsVScroll | cbsDropDownList)
	child, _, _ := procCreateWindow.Call(0, uintptr(unsafe.Pointer(class)), 0,
		style, uintptr(x), uintptr(y), uintptr(w), uintptr(h), parent, id, 0, 0)
	lastChild = windows.Handle(child)
	return lastChild
}

func windowProc(hwnd, message, wparam, lparam uintptr) uintptr {
	switch uint32(message) {
	case wmCommand:
		handleCommand(wparam&0xffff, (wparam>>16)&0xffff)
		return 0
	case wmTimer:
		startRefresh()
		return 0
	case wmApp:
		switch uint32(lparam) & 0xffff {
		case wmLButtonUp, wmLButtonDblClk:
			showWindow()
		case wmRButtonUp, wmContextMenu:
			showTrayMenu()
		}
		return 0
	case wmResult:
		applyView()
		return 0
	case wmAppDone:
		removeTray()
		procDestroy.Call(hwnd)
		return 0
	case wmClose:
		// Let the background cleanup disconnect and stop the elevated service
		// before the process exits, so nothing is left behind.
		procShowWindow.Call(hwnd, swHide)
		beginShutdown()
		return 0
	case wmDestroy:
		removeTray()
		procPostQuit.Call(0)
		return 0
	}
	ret, _, _ := procDefWindowProc.Call(hwnd, message, wparam, lparam)
	return ret
}

func handleCommand(id, notification uintptr) {
	switch id {
	case idConnect:
		runAction("connect", "")
	case idDisconnect:
		runAction("disconnect", "")
	case idRefresh:
		startRefresh()
	case idSaveCred:
		runAction("save", "")
	case idImport:
		if path := chooseProfileFile(); path != "" {
			runAction("import", path)
		}
	case idProfileCtl:
		if notification == cbnSelChange {
			index := int(sendMessage(desktop.profile, cbGetCurSel, 0, 0))
			if index >= 0 && index < len(uiProfiles) {
				runAction("profile", uiProfiles[index].ID)
			}
		}
	case idScenarioCtl:
		if notification == cbnSelChange {
			index := int(sendMessage(desktop.scene, cbGetCurSel, 0, 0))
			if index >= 0 && index < len(uiScenarios) {
				runAction("switch", uiScenarios[index].ID)
			}
		}
	case idServer, idUser, idPass:
		if notification == enChange && !uiSyncing {
			var control windows.Handle
			switch id {
			case idServer:
				control = desktop.server
			case idUser:
				control = desktop.user
			case idPass:
				control = desktop.pass
			}
			if control != 0 {
				dirtyControls[control] = true
			}
		}
	case idShow:
		showWindow()
	case idExit:
		procShowWindow.Call(uintptr(desktop.hwnd), swHide)
		beginShutdown()
	}
}

// beginShutdown disconnects any session and stops the managed service, then
// closes the window. It never leaves an elevated service or adapter behind.
func beginShutdown() {
	uiMu.Lock()
	if uiActing {
		uiMu.Unlock()
		return
	}
	uiActing = true
	uiOutcome = windowsdesktop.Outcome{Action: "disconnect", Pending: true}
	uiMu.Unlock()
	applyView()
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		if desktop.ctrl != nil {
			_, _ = desktop.ctrl.Disconnect(ctx)
		}
		if desktop.managed != nil {
			_ = desktop.managed.Shutdown(ctx)
		}
		procPostMessage.Call(uintptr(desktop.hwnd), wmAppDone, 0, 0)
	}()
}

func showWindow() {
	procShowWindow.Call(uintptr(desktop.hwnd), swShow)
	procForeground.Call(uintptr(desktop.hwnd))
	startRefresh()
}

// showTrayMenu offers the same actions as the window. The menu is modal on the
// window thread; service calls still run in the background.
func showTrayMenu() {
	menu, _, _ := procCreateMenu.Call()
	if menu == 0 {
		return
	}
	defer procDestroyMenu.Call(menu)
	for _, item := range []struct {
		id    uintptr
		label string
	}{{idShow, "打开 XDial"}, {0, ""}, {idConnect, "连接"}, {idDisconnect, "断开"}, {idRefresh, "刷新状态"}, {0, ""}, {idExit, "退出"}} {
		if item.id == 0 {
			procAppendMenu.Call(menu, mfSeparator, 0, 0)
			continue
		}
		label, _ := windows.UTF16PtrFromString(item.label)
		procAppendMenu.Call(menu, mfString, item.id, uintptr(unsafe.Pointer(label)))
	}
	var at point
	procCursorPos.Call(uintptr(unsafe.Pointer(&at)))
	// Required so the menu closes when the user clicks elsewhere.
	procForeground.Call(uintptr(desktop.hwnd))
	chosen, _, _ := procTrackMenu.Call(menu, tpmRightButton|tpmReturnCmd|tpmNoNotify,
		uintptr(at.X), uintptr(at.Y), 0, uintptr(desktop.hwnd), 0)
	procPostMessage.Call(uintptr(desktop.hwnd), wmNull, 0, 0)
	if chosen != 0 {
		handleCommand(chosen, 0)
	}
}

// runAction starts an explicit action even while a periodic refresh is in
// flight; that refresh result is discarded so it cannot hide the outcome.
func runAction(command, arg string) {
	uiMu.Lock()
	if uiActing || desktop.hwnd == 0 || desktop.ctrl == nil {
		uiMu.Unlock()
		return
	}
	uiActing = true
	uiActionSeq++
	uiOutcome = windowsdesktop.Outcome{Action: command, Pending: true}
	uiMu.Unlock()
	procPostMessage.Call(uintptr(desktop.hwnd), wmResult, 0, 0)
	server := getText(desktop.server)
	username := getText(desktop.user)
	password := getText(desktop.pass)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
		defer cancel()
		var view windowsdesktop.View
		var err error
		switch command {
		case "disconnect":
			view, err = desktop.ctrl.Disconnect(ctx)
		case "connect":
			if desktop.managed != nil {
				if ensureErr := desktop.managed.Ensure(ctx, nil); ensureErr != nil {
					err = ensureErr
					break
				}
			}
			view, err = desktop.ctrl.Connect(ctx)
		case "switch":
			view, err = desktop.ctrl.SelectScenario(ctx, arg)
		case "profile":
			view, err = desktop.ctrl.SelectProfile(ctx, arg)
		case "save":
			view, err = desktop.ctrl.SaveVPN(ctx, server, username, password)
		case "import":
			raw, readErr := windowsdesktop.ReadUserFile(arg)
			if readErr != nil {
				err = readErr
				break
			}
			view, err = desktop.ctrl.Import(ctx, string(raw), filepath.Base(arg))
		default:
			view, err = desktop.ctrl.Connect(ctx)
		}
		code := windowsdesktop.OutcomeCode(view, err)
		uiMu.Lock()
		uiActing = false
		uiView = view
		uiOutcome = windowsdesktop.Outcome{Action: command, Code: code}
		if command == "save" && code == "" {
			uiClearPass = true
		}
		uiMu.Unlock()
		procPostMessage.Call(uintptr(desktop.hwnd), wmResult, 0, 0)
	}()
}

func startRefresh() {
	uiMu.Lock()
	if uiRefreshing || uiActing || desktop.hwnd == 0 || desktop.ctrl == nil {
		uiMu.Unlock()
		return
	}
	uiRefreshing = true
	seq := uiActionSeq
	uiMu.Unlock()
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		view := desktop.ctrl.Snapshot(ctx)
		uiMu.Lock()
		uiRefreshing = false
		stale := uiActing || seq != uiActionSeq
		if !stale {
			uiView = view
		}
		uiMu.Unlock()
		if !stale {
			procPostMessage.Call(uintptr(desktop.hwnd), wmResult, 0, 0)
		}
	}()
}

func refreshWindow() { startRefresh() }

func applyView() {
	uiMu.Lock()
	view, outcome := uiView, uiOutcome
	clearPass := uiClearPass
	uiClearPass = false
	uiMu.Unlock()
	status, detail := windowsdesktop.Present(view, outcome)
	// When the service is not running yet, tell the user what Connect will do.
	if outcome.Pending && outcome.Action == "connect" && desktop.managed != nil && !desktop.managed.Running() {
		detail = "将请求管理员权限启动系统服务（正常 UAC）\n" + detail
	}
	setText(desktop.status, status)
	setText(desktop.detail, detail)
	syncProfiles(view)
	syncScenarios(view)
	syncEdits(view, clearPass)
	updateTray("XDial · " + status)
}

func syncProfiles(view windowsdesktop.View) {
	var signature strings.Builder
	for _, profile := range view.Profiles {
		signature.WriteString(profile.ID)
		signature.WriteString("\x00")
		signature.WriteString(profile.Name)
		signature.WriteString("\x00")
	}
	uiSyncing = true
	defer func() { uiSyncing = false }()
	if signature.String() != uiProfileSig {
		uiProfileSig = signature.String()
		uiProfiles = append([]windowsdesktop.ProfileSource(nil), view.Profiles...)
		sendMessage(desktop.profile, cbResetContent, 0, 0)
		for _, profile := range uiProfiles {
			text, _ := windows.UTF16PtrFromString(profile.Name)
			sendMessage(desktop.profile, cbAddString, 0, uintptr(unsafe.Pointer(text)))
		}
	}
	for index, profile := range uiProfiles {
		if profile.Selected {
			sendMessage(desktop.profile, cbSetCurSel, uintptr(index), 0)
			return
		}
	}
	sendMessage(desktop.profile, cbSetCurSel, ^uintptr(0), 0)
}

func syncScenarios(view windowsdesktop.View) {
	var signature strings.Builder
	for _, scene := range view.Scenarios {
		signature.WriteString(scene.ID)
		signature.WriteString("\x00")
		signature.WriteString(scene.Name)
		signature.WriteString("\x00")
	}
	if signature.String() != uiScenarioSig {
		uiScenarioSig = signature.String()
		uiScenarios = append([]windowsdesktop.Scenario(nil), view.Scenarios...)
		sendMessage(desktop.scene, cbResetContent, 0, 0)
		for _, scene := range uiScenarios {
			text, _ := windows.UTF16PtrFromString(scene.Name)
			sendMessage(desktop.scene, cbAddString, 0, uintptr(unsafe.Pointer(text)))
		}
	}
	active := -1
	for index, scene := range uiScenarios {
		if scene.Active {
			active = index
			break
		}
	}
	sendMessage(desktop.scene, cbSetCurSel, uintptr(active), 0)
}

func syncEdits(view windowsdesktop.View, clearPass bool) {
	uiSyncing = true
	defer func() { uiSyncing = false }()
	focused := getFocus()
	if desktop.server != focused && !uiDirty(desktop.server) && getText(desktop.server) != view.VPN.Server {
		setText(desktop.server, view.VPN.Server)
	}
	if desktop.user != focused && !uiDirty(desktop.user) && getText(desktop.user) != view.VPN.Username {
		setText(desktop.user, view.VPN.Username)
	}
	if clearPass {
		setText(desktop.pass, "")
		markClean(desktop.server)
		markClean(desktop.user)
	}
}

// uiDirty tracks fields edited since the last successful save so a background
// refresh does not overwrite typing.
var dirtyControls = map[windows.Handle]bool{}

func uiDirty(control windows.Handle) bool { return dirtyControls[control] }
func markClean(control windows.Handle)    { delete(dirtyControls, control) }

func chooseProfileFile() string {
	buffer := make([]uint16, 1024)
	filter, _ := windows.UTF16PtrFromString("Profile (*.json)\x00*.json\x00All files (*.*)\x00*.*\x00\x00")
	title, _ := windows.UTF16PtrFromString("选择公司 Profile 文件")
	ofn := openFileName{
		structSize: uint32(unsafe.Sizeof(openFileName{})),
		owner:      desktop.hwnd,
		filter:     filter,
		file:       &buffer[0],
		maxFile:    uint32(len(buffer)),
		title:      title,
		flags:      ofnFileMustExist | ofnPathMustExist | ofnNoChangeDir,
	}
	ret, _, _ := procGetOpenFile.Call(uintptr(unsafe.Pointer(&ofn)))
	if ret == 0 {
		return ""
	}
	return windows.UTF16ToString(buffer)
}

func sendMessage(hwnd windows.Handle, message, wparam, lparam uintptr) uintptr {
	if hwnd == 0 {
		return 0
	}
	ret, _, _ := procSendMessage.Call(uintptr(hwnd), message, wparam, lparam)
	return ret
}

func getText(hwnd windows.Handle) string {
	if hwnd == 0 {
		return ""
	}
	buffer := make([]uint16, 1024)
	n, _, _ := procGetText.Call(uintptr(hwnd), uintptr(unsafe.Pointer(&buffer[0])), uintptr(len(buffer)))
	if n == 0 {
		return ""
	}
	return windows.UTF16ToString(buffer[:n])
}

func getFocus() windows.Handle {
	ret, _, _ := procGetFocus.Call()
	return windows.Handle(ret)
}

func setText(hwnd windows.Handle, text string) {
	if hwnd == 0 {
		return
	}
	ptr, _ := windows.UTF16PtrFromString(text)
	procSetText.Call(uintptr(hwnd), uintptr(unsafe.Pointer(ptr)))
}

func addTray() {
	icon, _, _ := procLoadIcon.Call(0, 32512)
	n := notifyIcon{Size: uint32(unsafe.Sizeof(notifyIcon{})), Wnd: desktop.hwnd, ID: 1, Flags: nifMessage | nifIcon | nifTip, Callback: wmApp, Icon: windows.Handle(icon)}
	copyTip(&n, "XDial")
	procNotify.Call(nimAdd, uintptr(unsafe.Pointer(&n)))
}

func updateTray(text string) {
	n := notifyIcon{Size: uint32(unsafe.Sizeof(notifyIcon{})), Wnd: desktop.hwnd, ID: 1, Flags: nifTip}
	copyTip(&n, text)
	procNotify.Call(nimModify, uintptr(unsafe.Pointer(&n)))
}

func removeTray() {
	n := notifyIcon{Size: uint32(unsafe.Sizeof(notifyIcon{})), Wnd: desktop.hwnd, ID: 1}
	procNotify.Call(nimDelete, uintptr(unsafe.Pointer(&n)))
}

func copyTip(n *notifyIcon, text string) {
	encoded, _ := windows.UTF16FromString(text)
	if len(encoded) > len(n.Tip) {
		encoded = encoded[:len(n.Tip)-1]
		encoded = append(encoded, 0)
	}
	copy(n.Tip[:], encoded)
}
