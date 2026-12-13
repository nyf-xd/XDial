//go:build windows

package windowsservice

import (
	"errors"
	"fmt"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Adapter removal goes through SetupAPI rather than the Wintun DLL: sing-tun
// loads wintun.dll from memory, so there is no module handle to borrow, and a
// leftover adapter would keep stale routes pointing at a dead interface.

const (
	digcfPresent      = 0x00000002
	spdrpFriendlyName = 0x0000000C
	difRemove         = 0x00000005
	errorNoMoreItems  = 259
	setupDiBufferSize = 512
)

var (
	setupapi                              = windows.NewLazySystemDLL("setupapi.dll")
	procSetupDiGetClassDevsW              = setupapi.NewProc("SetupDiGetClassDevsW")
	procSetupDiEnumDeviceInfo             = setupapi.NewProc("SetupDiEnumDeviceInfo")
	procSetupDiGetDeviceRegistryPropertyW = setupapi.NewProc("SetupDiGetDeviceRegistryPropertyW")
	procSetupDiCallClassInstaller         = setupapi.NewProc("SetupDiCallClassInstaller")
	procSetupDiDestroyDeviceInfoList      = setupapi.NewProc("SetupDiDestroyDeviceInfoList")
)

// netClassGUID is GUID_DEVCLASS_NET {4d36e972-e325-11ce-bfc1-08002be10318}.
var netClassGUID = windows.GUID{
	Data1: 0x4d36e972,
	Data2: 0xe325,
	Data3: 0x11ce,
	Data4: [8]byte{0xbf, 0xc1, 0x08, 0x00, 0x2b, 0xe1, 0x03, 0x18},
}

type spDevinfoData struct {
	cbSize    uint32
	ClassGuid windows.GUID
	DevInst   uint32
	Reserved  uintptr
}

// deleteAdapter removes every present network device whose friendly name is
// name. A missing adapter is not an error: the caller may be retrying cleanup.
func deleteAdapter(name string) error {
	devices, _, callErr := procSetupDiGetClassDevsW.Call(
		uintptr(unsafe.Pointer(&netClassGUID)),
		0,
		0,
		digcfPresent,
	)
	if devices == 0 || devices == uintptr(windows.InvalidHandle) {
		return fmt.Errorf("enumerate network devices: %w", callErr)
	}
	defer procSetupDiDestroyDeviceInfoList.Call(devices)
	var removed int
	for index := uint32(0); ; index++ {
		info := spDevinfoData{cbSize: uint32(unsafe.Sizeof(spDevinfoData{}))}
		ok, _, err := procSetupDiEnumDeviceInfo.Call(devices, uintptr(index), uintptr(unsafe.Pointer(&info)))
		if ok == 0 {
			if errors.Is(err, windows.Errno(errorNoMoreItems)) {
				break
			}
			if index == 0 {
				return fmt.Errorf("enumerate network devices: %w", err)
			}
			break
		}
		friendly, err := deviceFriendlyName(devices, &info)
		if err != nil {
			continue
		}
		if !strings.EqualFold(friendly, name) {
			continue
		}
		if err := removeDevice(devices, &info); err != nil {
			return err
		}
		removed++
	}
	return nil
}

func deviceFriendlyName(devices uintptr, info *spDevinfoData) (string, error) {
	buffer := make([]uint16, setupDiBufferSize)
	var needed uint32
	ok, _, err := procSetupDiGetDeviceRegistryPropertyW.Call(
		devices,
		uintptr(unsafe.Pointer(info)),
		spdrpFriendlyName,
		0,
		uintptr(unsafe.Pointer(&buffer[0])),
		uintptr(len(buffer)),
		uintptr(unsafe.Pointer(&needed)),
	)
	if ok == 0 {
		return "", err
	}
	return windows.UTF16ToString(buffer), nil
}

func removeDevice(devices uintptr, info *spDevinfoData) error {
	// DIF_REMOVE can report a reboot-required success; either way the device
	// entry is asked to disappear and waitAdapterGone checks the result.
	ok, _, err := procSetupDiCallClassInstaller.Call(difRemove, devices, uintptr(unsafe.Pointer(info)))
	if ok == 0 {
		return fmt.Errorf("remove wintun adapter: %w", err)
	}
	return nil
}
