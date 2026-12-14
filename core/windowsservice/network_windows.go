//go:build windows

package windowsservice

import (
	"errors"
	"net"
	"sync"
	"syscall"

	"github.com/kafeifei/xdial/core/config"
	"golang.org/x/sys/windows"
)

var (
	networkMu   sync.Mutex
	networkWake chan struct{}
)

func onInterfaceChange(uintptr, uintptr, uintptr) uintptr {
	networkMu.Lock()
	wake := networkWake
	networkMu.Unlock()
	if wake == nil {
		return 0
	}
	select {
	case wake <- struct{}{}:
	default:
	}
	return 0
}

var interfaceChangeCallback = syscall.NewCallback(onInterfaceChange)

func readInterfaceUnderlay() (string, error) {
	all, err := net.Interfaces()
	if err != nil {
		return "", err
	}
	facts := make([]InterfaceFact, 0, len(all))
	for _, iface := range all {
		// The ingress's own adapter is not the Underlay. Installing or removing
		// it must not look like a network change, or every connect would abort
		// as "underlay changed".
		if iface.Name == config.WindowsTUNName {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			return "", err
		}
		addresses := make([]string, 0, len(addrs))
		for _, addr := range addrs {
			addresses = append(addresses, addr.String())
		}
		facts = append(facts, InterfaceFact{Name: iface.Name, Index: iface.Index, MTU: iface.MTU, Flags: uint(iface.Flags), Addresses: addresses})
	}
	return IdentityFromInterfaces(facts)
}

func subscribeInterfaces() (windows.Handle, chan struct{}, error) {
	wake := make(chan struct{}, 1)
	networkMu.Lock()
	if networkWake != nil {
		networkMu.Unlock()
		return 0, nil, errObserverBusy
	}
	networkWake = wake
	networkMu.Unlock()
	var handle windows.Handle
	err := windows.NotifyIpInterfaceChange(windows.AF_UNSPEC, interfaceChangeCallback, nil, false, &handle)
	if err != nil {
		clearWake(wake)
		return 0, nil, err
	}
	return handle, wake, nil
}

func clearWake(wake chan struct{}) {
	networkMu.Lock()
	defer networkMu.Unlock()
	if networkWake == wake {
		networkWake = nil
	}
}

var errObserverBusy = errors.New("network observer already running")
