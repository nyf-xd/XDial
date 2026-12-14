//go:build windows

package windowsservice

import (
	"net"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

// networkTestLockPath is shared by every track that performs real network
// operations on this machine. It is never deleted, only opened exclusively.
const networkTestLockPath = `C:\Users\tkpdwin\XDial-PoC-network.lock`

// acquireNetworkLock takes the machine-wide network test lock in
// FileShare.None mode and holds it until the test's cleanup has finished, so
// baseline checks happen while the lock is still held. A busy lock or an
// existing VPN session skips the live test instead of competing for the
// network. The lock file itself is left in place.
func acquireNetworkLock(t *testing.T) {
	t.Helper()
	path, err := windows.UTF16PtrFromString(networkTestLockPath)
	if err != nil {
		t.Fatal(err)
	}
	handle, err := windows.CreateFile(path, windows.GENERIC_READ|windows.GENERIC_WRITE, 0, nil,
		windows.OPEN_ALWAYS, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		t.Skipf("network test lock is busy (%v); another network test holds %s", err, networkTestLockPath)
	}
	t.Cleanup(func() { _ = windows.CloseHandle(handle) })
	// The lock file exists now; opening it again with no sharing must fail.
	if probe, probeErr := windows.CreateFile(path, windows.GENERIC_READ, 0, nil,
		windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL, 0); probeErr == nil {
		_ = windows.CloseHandle(probe)
		t.Fatal("network test lock is not exclusive")
	}
	if name := activeVPNSession(); name != "" {
		t.Skipf("an existing VPN session is up (%s); leaving the network alone", name)
	}
	// Keep the lock open a moment so Windows has published the handle table
	// entry before any child process is started.
	time.Sleep(20 * time.Millisecond)
}

// activeVPNSession reports a connected third-party VPN adapter. It is a
// conservative check: only adapters that are up and look like a VPN match.
func activeVPNSession() string {
	interfaces, err := net.Interfaces()
	if err != nil {
		return ""
	}
	for _, iface := range interfaces {
		if iface.Flags&net.FlagUp == 0 {
			continue
		}
		lower := strings.ToLower(iface.Name)
		if lower == "xdial" {
			continue
		}
		if strings.Contains(lower, "cisco") || strings.Contains(lower, "anyconnect") {
			return iface.Name
		}
	}
	return ""
}
