//go:build windows

package windowsservice

import (
	"errors"
	"testing"
)

func TestReadConnectedSSIDDoesNotFailClosed(t *testing.T) {
	name, err := ReadConnectedSSID()
	if errors.Is(err, ErrSSIDPermission) {
		t.Log("location permission is off; this is not a missed SSID")
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	if name == "" {
		t.Log("no connected Wi-Fi SSID; absence is not a condition change")
		return
	}
	t.Logf("connected Wi-Fi SSID length %d", len(name))
}
