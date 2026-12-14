//go:build windows

package windowsservice

import (
	"errors"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	wlanapi            = windows.NewLazySystemDLL("wlanapi.dll")
	wlanOpenHandle     = wlanapi.NewProc("WlanOpenHandle")
	wlanCloseHandle    = wlanapi.NewProc("WlanCloseHandle")
	wlanEnumInterfaces = wlanapi.NewProc("WlanEnumInterfaces")
	wlanQueryInterface = wlanapi.NewProc("WlanQueryInterface")
	wlanFreeMemory     = wlanapi.NewProc("WlanFreeMemory")
)

const (
	wlanClientVersion         = 2
	wlanIntfOpcodeCurrentConn = 7
	wlanInterfaceConnected    = 1
	wlanMaxNameLength         = 256
	dot11SSIDMaxLength        = 32
)

type wlanInterfaceInfo struct {
	guid        windows.GUID
	description [wlanMaxNameLength]uint16
	state       uint32
}

// ErrSSIDPermission is returned when Windows refuses the connected SSID
// because location permission is off. That is not "no Wi-Fi": callers must
// not treat it as a condition change.
var ErrSSIDPermission = errors.New("wifi ssid requires windows location permission")

// ReadConnectedSSID reads the SSID Windows reports for a connected Wi-Fi
// interface. No connection, a hidden network, or a WLAN service that is not
// running returns an empty name and no error: absence is not a condition
// change. Access denied is ErrSSIDPermission. The value is a trigger only
// and must not be logged.
func ReadConnectedSSID() (string, error) {
	var negotiated uint32
	var handle windows.Handle
	ret, _, callErr := wlanOpenHandle.Call(
		uintptr(wlanClientVersion),
		0,
		uintptr(unsafe.Pointer(&negotiated)),
		uintptr(unsafe.Pointer(&handle)),
	)
	if ret != 0 {
		err := windows.Errno(ret)
		if errors.Is(err, windows.ERROR_SERVICE_NOT_ACTIVE) {
			return "", nil
		}
		if err == 0 && callErr != windows.ERROR_SUCCESS {
			return "", callErr
		}
		return "", err
	}
	defer wlanCloseHandle.Call(uintptr(handle), 0)

	var listPtr uintptr
	ret, _, callErr = wlanEnumInterfaces.Call(uintptr(handle), 0, uintptr(unsafe.Pointer(&listPtr)))
	if ret != 0 {
		if callErr != windows.ERROR_SUCCESS {
			return "", callErr
		}
		return "", windows.Errno(ret)
	}
	if listPtr == 0 {
		return "", nil
	}
	defer wlanFreeMemory.Call(listPtr)

	count := *(*uint32)(unsafe.Pointer(listPtr))
	if count == 0 || count > 64 {
		return "", nil
	}
	first := listPtr + unsafe.Sizeof(uint64(0))
	stride := unsafe.Sizeof(wlanInterfaceInfo{})
	for i := uint32(0); i < count; i++ {
		info := (*wlanInterfaceInfo)(unsafe.Pointer(first + uintptr(i)*stride))
		if info.state != wlanInterfaceConnected {
			continue
		}
		name, err := queryConnectedSSID(handle, &info.guid)
		if errors.Is(err, windows.ERROR_ACCESS_DENIED) {
			return "", ErrSSIDPermission
		}
		if err != nil {
			return "", err
		}
		if name != "" {
			return name, nil
		}
	}
	return "", nil
}

func queryConnectedSSID(handle windows.Handle, guid *windows.GUID) (string, error) {
	var data uintptr
	var size uint32
	ret, _, callErr := wlanQueryInterface.Call(
		uintptr(handle),
		uintptr(unsafe.Pointer(guid)),
		uintptr(wlanIntfOpcodeCurrentConn),
		0,
		uintptr(unsafe.Pointer(&size)),
		uintptr(unsafe.Pointer(&data)),
		0,
	)
	if ret != 0 {
		err := windows.Errno(ret)
		if err == 0 && callErr != windows.ERROR_SUCCESS {
			return "", callErr
		}
		return "", err
	}
	if data == 0 {
		return "", nil
	}
	defer wlanFreeMemory.Call(data)
	if uintptr(size) < ssidOffset()+4+1 {
		return "", nil
	}
	state := *(*uint32)(unsafe.Pointer(data))
	if state != wlanInterfaceConnected {
		return "", nil
	}
	length := *(*uint32)(unsafe.Pointer(data + ssidOffset()))
	if length == 0 || length > dot11SSIDMaxLength {
		return "", nil
	}
	raw := unsafe.Slice((*byte)(unsafe.Pointer(data+ssidOffset()+4)), length)
	name := strings.TrimRight(string(append([]byte(nil), raw...)), "\x00 ")
	if name == "" || strings.ContainsRune(name, 0) {
		return "", nil
	}
	return name, nil
}

// ssidOffset is the byte offset of DOT11_SSID inside WLAN_CONNECTION_ATTRIBUTES:
// interface state, connection mode, then the 256-character profile name.
func ssidOffset() uintptr {
	return 4 + 4 + wlanMaxNameLength*2
}
