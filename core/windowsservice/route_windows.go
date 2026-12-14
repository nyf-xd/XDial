//go:build windows

package windowsservice

import (
	"context"
	"errors"
	"sync"
	"unsafe"

	"golang.org/x/sys/windows"
)

// errRouteBusy means another XDial route already carries traffic on this
// session. Only one route may be connected at a time, so the user never has
// to guess which backend owns the adapter or the filters.
var errRouteBusy = errors.New("another xdial route is connected")

var (
	activeRouteMu     sync.Mutex
	activeRouteHandle windows.Handle
	createMutexW      = windows.NewLazySystemDLL("kernel32.dll").NewProc("CreateMutexW")
)

func acquireActiveRoute() error {
	activeRouteMu.Lock()
	defer activeRouteMu.Unlock()
	if activeRouteHandle != 0 {
		return nil
	}
	name, err := windows.UTF16PtrFromString(`Local\XDial-Active-Route`)
	if err != nil {
		return err
	}
	handle, _, callErr := createMutexW.Call(0, 0, uintptr(unsafe.Pointer(name)))
	if handle == 0 {
		return callErr
	}
	if callErr == windows.ERROR_ALREADY_EXISTS {
		_ = windows.CloseHandle(windows.Handle(handle))
		return errRouteBusy
	}
	activeRouteHandle = windows.Handle(handle)
	return nil
}

func releaseActiveRoute() {
	activeRouteMu.Lock()
	defer activeRouteMu.Unlock()
	if activeRouteHandle != 0 {
		_ = windows.CloseHandle(activeRouteHandle)
		activeRouteHandle = 0
	}
}

// routeIngress picks the system ingress for one hand-test route. Only the
// Wintun route has a system ingress in this build; the other two report an
// explicit unavailable scope until their modules are integrated.
func routeIngress(root, route string) SystemIngress {
	switch route {
	case "", "wintun":
		return NewWintunIngress(root)
	case "wfp":
		return unavailableRouteIngress{scope: "wfp-absent", reason: "WFP 用户态后端尚未接入（等待支线模块）"}
	case "windivert":
		return unavailableRouteIngress{scope: "windivert-absent", reason: "WinDivert 后端尚未接入（等待支线模块）"}
	default:
		return unavailableRouteIngress{scope: "none", reason: "未知路线"}
	}
}

type unavailableRouteIngress struct {
	scope  string
	reason string
}

func (u unavailableRouteIngress) Scope() string { return u.scope }
func (u unavailableRouteIngress) Probe(context.Context) error {
	return errors.Join(ErrIngressUnavailable, errors.New(u.reason))
}
func (u unavailableRouteIngress) Install(context.Context, IngressRequest) (IngressLease, error) {
	return nil, u.Probe(context.Background())
}
func (u unavailableRouteIngress) PrepareSwitch(context.Context, IngressLease, IngressRequest) (IngressCandidate, error) {
	return nil, u.Probe(context.Background())
}
func (u unavailableRouteIngress) CommitSwitch(context.Context, IngressCandidate) (IngressLease, error) {
	return nil, u.Probe(context.Background())
}
func (u unavailableRouteIngress) AbortSwitch(IngressCandidate) error { return nil }
