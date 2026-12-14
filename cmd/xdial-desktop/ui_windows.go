//go:build windows

package main

import (
	"context"
	"fmt"
	"os"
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

	idTabConnect  = 40
	idTabLines    = 41
	idTabRules    = 42
	idTabScenes   = 43
	idTabSettings = 44
	idList        = 45
	idInfo        = 46
	idExperience  = 47
	idVPNHint     = 48

	bnClicked    = 0
	cbnSelChange = 1
	enChange     = 0x0300
	lbnSelChange = 1

	wsOverlapped = 0x00CF0000
	wsVisible    = 0x10000000
	wsChild      = 0x40000000
	wsTabStop    = 0x00010000
	wsVScroll    = 0x00200000
	wsBorder     = 0x00800000

	esAutoHScroll = 0x0080
	esPassword    = 0x0020

	lbsNotify      = 0x0001
	lbResetContent = 0x0184
	lbAddString    = 0x0180
	lbSetCurSel    = 0x0186
	lbGetCurSel    = 0x0188

	cbsDropDownList = 0x0003
	cbResetContent  = 0x014B
	cbGetCurSel     = 0x0147
	cbSetCurSel     = 0x014E
	cbAddString     = 0x0143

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

	uiMu         sync.Mutex
	uiRefreshing bool
	uiActing     bool
	uiActionSeq  uint64
	uiView       windowsdesktop.View
	uiOutcome    windowsdesktop.Outcome
	uiClearPass  bool
	uiGotoLines  bool

	uiProfiles    []windowsdesktop.ProfileSource
	uiScenarios   []windowsdesktop.Scenario
	uiProfileSig  string
	uiScenarioSig string
	uiSyncing     bool
)

type desktopState struct {
	ctrl           *windowsdesktop.Controller
	managed        *managedService
	route          string
	hwnd           windows.Handle
	routeLabel     windows.Handle
	status         windows.Handle
	detail         windows.Handle
	profile        windows.Handle
	scene          windows.Handle
	server         windows.Handle
	user           windows.Handle
	pass           windows.Handle
	list           windows.Handle
	info           windows.Handle
	hint           windows.Handle
	labelProfile   windows.Handle
	labelScene     windows.Handle
	labelServer    windows.Handle
	labelUser      windows.Handle
	labelPass      windows.Handle
	btnConnect     windows.Handle
	btnDisconnect  windows.Handle
	btnRefresh     windows.Handle
	btnSave        windows.Handle
	btnImport      windows.Handle
	btnExperience  windows.Handle
	experienceNote windows.Handle
	vpnHint        windows.Handle
	tabs           []windows.Handle
	page           int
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

func routeTitle(route string) string {
	switch route {
	case "wintun":
		return "Wintun"
	case "wfp":
		return "WFP"
	case "windivert":
		return "WinDivert"
	default:
		return route
	}
}

// routeLimit is the honest capability note for the selected route.
func routeLimit(route string) string {
	switch route {
	case "wintun":
		return "全流量接管：Wintun 适配器 + sing-box（gVisor），支持域名/IP 分流与 DNS 分流。"
	case "wfp":
		return "WFP 用户态策略：后端尚未接入，本入口只能查看或编辑配置，不能接管流量。"
	case "windivert":
		return "WinDivert 进程重定向：后端尚未接入，本入口只能查看或编辑配置，不能接管流量。"
	default:
		return ""
	}
}

func runUI(dir string, endpoint windowsdesktop.Endpoint, managed *managedService, route string) error {
	runtime.LockOSThread()
	controller, err := openController(dir, endpoint)
	if err != nil {
		return err
	}
	desktop.ctrl = controller
	desktop.managed = managed
	desktop.route = route
	desktop.page = 0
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
		wsOverlapped|wsVisible, 80, 80, 660, 420, 0, 0, 0, 0)
	if hwnd == 0 {
		return err
	}
	desktop.hwnd = windows.Handle(hwnd)

	createChild(hwnd, "STATIC", "", 16, 10, 620, 20, 0)
	desktop.routeLabel = lastChild
	createChild(hwnd, "STATIC", "", 16, 32, 620, 22, 0)
	desktop.status = lastChild
	createChild(hwnd, "STATIC", "", 16, 56, 620, 40, 0)
	desktop.detail = lastChild

	tabs := []struct {
		id    uintptr
		label string
	}{
		{idTabConnect, "连接"}, {idTabLines, "线路"}, {idTabRules, "规则"},
		{idTabScenes, "场景"}, {idTabSettings, "设置"},
	}
	for index, tab := range tabs {
		createChild(hwnd, "BUTTON", tab.label, int32(16+index*124), 104, 116, 30, tab.id)
		desktop.tabs = append(desktop.tabs, lastChild)
	}

	// Connect page.
	createChild(hwnd, "STATIC", "场景", 16, 146, 80, 22, 0)
	desktop.labelScene = lastChild
	desktop.scene = createCombo(hwnd, 100, 142, 340, 200, idScenarioCtl)
	createChild(hwnd, "BUTTON", "连接", 16, 186, 110, 32, idConnect)
	desktop.btnConnect = lastChild
	createChild(hwnd, "BUTTON", "断开", 134, 186, 110, 32, idDisconnect)
	desktop.btnDisconnect = lastChild
	createChild(hwnd, "BUTTON", "刷新", 252, 186, 110, 32, idRefresh)
	desktop.btnRefresh = lastChild

	// Lines page.
	desktop.list = createList(hwnd, 16, 142, 330, 160, idList)
	createChild(hwnd, "STATIC", "VPN 服务器", 360, 142, 140, 20, 0)
	desktop.labelServer = lastChild
	desktop.server = createEdit(hwnd, 360, 162, 280, 24, idServer, false)
	createChild(hwnd, "STATIC", "账号", 360, 192, 140, 20, 0)
	desktop.labelUser = lastChild
	desktop.user = createEdit(hwnd, 360, 212, 280, 24, idUser, false)
	createChild(hwnd, "STATIC", "密码", 360, 242, 140, 20, 0)
	desktop.labelPass = lastChild
	desktop.pass = createEdit(hwnd, 360, 262, 280, 24, idPass, true)
	createChild(hwnd, "BUTTON", "保存凭据", 360, 294, 120, 30, idSaveCred)
	desktop.btnSave = lastChild
	createChild(hwnd, "STATIC", "选中 AnyConnect 线路后填写凭据；密码不会回显或写入日志。", 16, 310, 330, 40, 0)
	desktop.hint = lastChild

	// Rules page (shares the list; hint updates).
	// Scenes page (shares the list; hint updates).
	// Settings page.
	createChild(hwnd, "STATIC", "Profile", 16, 148, 80, 22, 0)
	desktop.labelProfile = lastChild
	desktop.profile = createCombo(hwnd, 100, 144, 340, 200, idProfileCtl)
	createChild(hwnd, "STATIC", "", 16, 184, 620, 90, 0)
	desktop.info = lastChild
	createChild(hwnd, "BUTTON", "导入 Profile", 16, 286, 140, 30, idImport)
	desktop.btnImport = lastChild

	// Connect page experience split for routes without a VPN backend.
	createChild(hwnd, "BUTTON", experienceLabel(route), 16, 230, 320, 34, idExperience)
	desktop.btnExperience = lastChild
	createChild(hwnd, "STATIC", experienceNoteText(route), 16, 272, 620, 70, 0)
	desktop.experienceNote = lastChild
	createChild(hwnd, "STATIC", "", 16, 230, 620, 40, idVPNHint)
	desktop.vpnHint = lastChild

	addTray()
	procSetTimer.Call(hwnd, 1, 2000, 0)
	showPage(0)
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

func createList(parent uintptr, x, y, w, h int32, id uintptr) windows.Handle {
	class, _ := windows.UTF16PtrFromString("LISTBOX")
	style := uintptr(wsChild | wsVisible | wsTabStop | wsBorder | wsVScroll | lbsNotify)
	child, _, _ := procCreateWindow.Call(0, uintptr(unsafe.Pointer(class)), 0,
		style, uintptr(x), uintptr(y), uintptr(w), uintptr(h), parent, id, 0, 0)
	lastChild = windows.Handle(child)
	return lastChild
}

func showControl(h windows.Handle, visible bool) {
	if h == 0 {
		return
	}
	flag := uintptr(swHide)
	if visible {
		flag = swShow
	}
	procShowWindow.Call(uintptr(h), flag)
}

// showPage reveals only the controls that belong to the selected page. The
// route badge, status and tab row stay visible so the effective ingress is
// always in front of the user.
func showPage(page int) {
	desktop.page = page
	connect := page == 0
	lines := page == 1
	rules := page == 2
	scenes := page == 3
	settings := page == 4

	showControl(desktop.labelScene, connect)
	showControl(desktop.scene, connect)
	showControl(desktop.btnConnect, connect)
	showControl(desktop.btnDisconnect, connect)
	showControl(desktop.btnRefresh, connect)
	showControl(desktop.btnExperience, connect && desktop.route != "wintun")
	showControl(desktop.experienceNote, connect && desktop.route != "wintun")
	showControl(desktop.vpnHint, connect && desktop.route == "wintun")

	showControl(desktop.list, lines || rules || scenes)
	showControl(desktop.labelServer, lines)
	showControl(desktop.server, lines)
	showControl(desktop.labelUser, lines)
	showControl(desktop.user, lines)
	showControl(desktop.labelPass, lines)
	showControl(desktop.pass, lines)
	showControl(desktop.btnSave, lines)
	showControl(desktop.hint, lines || rules || scenes)

	showControl(desktop.labelProfile, settings)
	showControl(desktop.profile, settings)
	showControl(desktop.info, settings)
	showControl(desktop.btnImport, settings)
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
	case idTabConnect:
		showPage(0)
		applyView()
	case idTabLines:
		showPage(1)
		applyView()
	case idTabRules:
		showPage(2)
		applyView()
	case idTabScenes:
		showPage(3)
		applyView()
	case idTabSettings:
		showPage(4)
		applyView()
	case idExperience:
		launchExperience()
	case idList:
		if notification == lbnSelChange {
			handleListSelection()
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

func handleListSelection() {
	index := int(sendMessage(desktop.list, lbGetCurSel, 0, 0))
	if index < 0 {
		return
	}
	switch desktop.page {
	case 1:
		uiMu.Lock()
		lines := append([]windowsdesktop.LineInfo(nil), uiView.Lines...)
		uiMu.Unlock()
		if index >= len(lines) {
			return
		}
		line := lines[index]
		uiSyncing = true
		if line.Type == "vpn" {
			setText(desktop.server, line.Server)
			setText(desktop.user, line.Username)
			setText(desktop.pass, "")
			markClean(desktop.server)
			markClean(desktop.user)
			setText(desktop.hint, "正在编辑 "+line.Name+"。密码不会回显；留空表示保留已保存的密码。")
		} else {
			setText(desktop.server, "")
			setText(desktop.user, "")
			setText(desktop.pass, "")
			setText(desktop.hint, "该线路不是 AnyConnect，无需账号密码。")
		}
		uiSyncing = false
	case 3:
		uiMu.Lock()
		scenes := append([]windowsdesktop.Scenario(nil), uiView.Scenarios...)
		uiMu.Unlock()
		if index < len(scenes) && !scenes[index].Active {
			runAction("switch", scenes[index].ID)
		}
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
	procForeground.Call(uintptr(desktop.hwnd))
	chosen, _, _ := procTrackMenu.Call(menu, tpmRightButton|tpmReturnCmd|tpmNoNotify,
		uintptr(at.X), uintptr(at.Y), 0, uintptr(desktop.hwnd), 0)
	procPostMessage.Call(uintptr(desktop.hwnd), wmNull, 0, 0)
	if chosen != 0 {
		handleCommand(chosen, 0)
	}
}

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
		forcedCode := ""
		switch command {
		case "disconnect":
			view, err = desktop.ctrl.Disconnect(ctx)
		case "connect":
			if desktop.route != "wintun" {
				view = desktop.ctrl.Snapshot(ctx)
				break
			}
			if snap := desktop.ctrl.Snapshot(ctx); snap.VPN.Required {
				view = snap
				forcedCode = "vpn_credentials_missing"
				break
			}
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
		var code string
		switch {
		case forcedCode != "":
			code = forcedCode
		case desktop.route != "wintun" && command == "connect":
			code = "vpn_backend_unavailable"
		default:
			code = windowsdesktop.OutcomeCode(view, err)
		}
		uiMu.Lock()
		uiActing = false
		uiView = view
		uiOutcome = windowsdesktop.Outcome{Action: command, Code: code}
		if command == "save" && code == "" {
			uiClearPass = true
		}
		if command == "import" && code == "" && view.VPN.Available {
			uiGotoLines = true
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
	gotoLines := uiGotoLines
	uiGotoLines = false
	uiMu.Unlock()
	if gotoLines {
		showPage(1)
	}

	setText(desktop.routeLabel, "路线："+routeTitle(desktop.route)+" · "+routeIngressState(view))
	status, detail := windowsdesktop.Present(view, outcome)
	if outcome.Pending && outcome.Action == "connect" && desktop.managed != nil && !desktop.managed.Running() {
		detail = "将请求管理员权限启动系统服务（正常 UAC）\n" + detail
	}
	setText(desktop.status, status)
	setText(desktop.detail, detail)
	syncProfiles(view)
	syncScenarios(view)
	syncEdits(view, clearPass)
	updateVPNHint(view)
	populatePage(view, clearPass)
	updateTray("XDial · " + routeTitle(desktop.route) + " · " + status)
}

// routeIngressState reports what actually carries traffic for this route.
func routeIngressState(view windowsdesktop.View) string {
	if view.Ingress == "ready" && (view.IngressScope == "wintun" || view.IngressScope == "wfp") {
		return "入口已就绪（" + view.IngressScope + "）"
	}
	switch desktop.route {
	case "wintun":
		return "入口未就绪"
	case "wfp", "windivert":
		return "后端未接入，不能接管流量"
	default:
		return "未知入口"
	}
}

func populatePage(view windowsdesktop.View, clearPass bool) {
	switch desktop.page {
	case 1:
		lines := view.Lines
		sendMessage(desktop.list, lbResetContent, 0, 0)
		for _, line := range lines {
			state := "启用"
			if !line.Enabled {
				state = "停用"
			}
			label := fmt.Sprintf("%s · %s · %s", line.Name, line.Type, state)
			if line.Type == "vpn" && line.HasPassword {
				label += " · 凭据已保存"
			}
			addListItem(label)
		}
		if len(lines) == 0 {
			addListItem("线路为空：请在设置页导入 Profile")
		}
		setText(desktop.hint, "选中 AnyConnect 线路后填写凭据；密码不会回显或写入日志。")
	case 2:
		sendMessage(desktop.list, lbResetContent, 0, 0)
		for _, rule := range view.Rules {
			state := "启用"
			if !rule.Enabled {
				state = "停用"
			}
			addListItem(fmt.Sprintf("%s · %s · %s · 域名 %d / IP %d / 应用 %d", rule.Name, rule.Type, state, rule.Domains, rule.CIDRs, rule.Apps))
		}
		if len(view.Rules) == 0 {
			addListItem("规则为空：请在设置页导入 Profile")
		}
		setText(desktop.hint, "Windows 本期按域名/IP 分流；应用规则在生成配置时会被拒绝。")
	case 3:
		sendMessage(desktop.list, lbResetContent, 0, 0)
		for _, scene := range view.Scenarios {
			label := scene.Name
			if scene.Active {
				label += "（当前）"
			}
			addListItem(label)
		}
		if len(view.Scenarios) == 0 {
			addListItem("没有场景：请先在设置页导入 Profile")
		}
		setText(desktop.hint, "选择其他场景即提交切换；已连接时会走切换事务。")
	case 4:
		setText(desktop.info, settingsText(view))
	}
	_ = clearPass
}

func settingsText(view windowsdesktop.View) string {
	lines := []string{
		"版本：XDial " + routeTitle(desktop.route) + "（体验版）",
		"路线：" + routeTitle(desktop.route) + "　" + routeLimit(desktop.route),
		"入口状态：" + routeIngressState(view) + "（scope=" + emptyDash(view.IngressScope) + "）",
		"Windows 差异：无按应用分流；AnyConnect 仅账号/密码（无 2FA）；托盘与窗口为原生 Win32。",
		"测试配置与真实配置隔离：本机测试使用独立配置目录与合成数据，不接触公司真实凭据。",
	}
	return strings.Join(lines, "\n")
}

func emptyDash(value string) string {
	if value == "" {
		return "-"
	}
	return value
}

func addListItem(text string) {
	ptr, _ := windows.UTF16PtrFromString(text)
	sendMessage(desktop.list, lbAddString, 0, uintptr(unsafe.Pointer(ptr)))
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
	uiProfiles = append([]windowsdesktop.ProfileSource(nil), view.Profiles...)
	if signature.String() != uiProfileSig {
		uiProfileSig = signature.String()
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
	uiScenarios = append([]windowsdesktop.Scenario(nil), view.Scenarios...)
	if signature.String() != uiScenarioSig {
		uiScenarioSig = signature.String()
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

var dirtyControls = map[windows.Handle]bool{}

func uiDirty(control windows.Handle) bool { return dirtyControls[control] }
func markClean(control windows.Handle)    { delete(dirtyControls, control) }

// experienceLabel and experienceEntry keep the independent experience
// modules separate from VPN connection: the path is compiled in, never read
// from a writable manifest, and launching uses the normal user token (any
// elevation is a separate UAC the module itself requests on an explicit click).
func experienceLabel(route string) string {
	switch route {
	case "wfp":
		return "体验本机应用策略（WFP 独立模块）"
	case "windivert":
		return "打开离线分流模拟（离线，仅演示）"
	default:
		return ""
	}
}

func experienceNoteText(route string) string {
	switch route {
	case "wfp":
		return "本版没有 VPN 后端，不接管流量。上方按钮打开独立 WFP 验证程序（仅按应用阻断测试，不改路由/DNS）。连接 VPN 请使用 XDial Wintun。"
	case "windivert":
		return "本版没有 VPN 后端，不接管流量。上方按钮打开独立离线演示（模拟，不抓包、不改路由/DNS）。连接 VPN 请使用 XDial Wintun。"
	default:
		return ""
	}
}

func experienceEntry(route string) string {
	switch route {
	case "wfp":
		return `C:\Users\tkpdwin\XDial-Experience\wfp\XDial-WFP-体验版.exe`
	case "windivert":
		return `C:\Users\tkpdwin\XDial-Experience\windivert\启动-WinDivert体验.cmd`
	default:
		return ""
	}
}

func launchExperience() {
	entry := experienceEntry(desktop.route)
	if entry == "" {
		return
	}
	if _, err := os.Stat(entry); err != nil {
		uiMu.Lock()
		uiOutcome = windowsdesktop.Outcome{Action: "experience", Code: "experience_missing"}
		uiMu.Unlock()
		procPostMessage.Call(uintptr(desktop.hwnd), wmResult, 0, 0)
		return
	}
	verb, _ := windows.UTF16PtrFromString("open")
	file, _ := windows.UTF16PtrFromString(entry)
	dir, _ := windows.UTF16PtrFromString(filepath.Dir(entry))
	if err := windows.ShellExecute(desktop.hwnd, verb, file, nil, dir, 1); err != nil {
		uiMu.Lock()
		uiOutcome = windowsdesktop.Outcome{Action: "experience", Code: "experience_launch_failed"}
		uiMu.Unlock()
		procPostMessage.Call(uintptr(desktop.hwnd), wmResult, 0, 0)
	}
}

// updateVPNHint points at the one missing step when the active scenario needs
// AnyConnect credentials that are not saved yet. It never shows a value.
func updateVPNHint(view windowsdesktop.View) {
	if desktop.route != "wintun" {
		return
	}
	missing := view.VPN.Available && view.VPN.Required
	if !missing {
		setText(desktop.vpnHint, "")
		return
	}
	setText(desktop.vpnHint, "尚未填写 AnyConnect 凭据：请到「线路」页填写 VPN 服务器、账号、密码并保存后再连接。")
}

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
