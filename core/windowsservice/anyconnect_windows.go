//go:build windows

package windowsservice

import (
	"errors"
	"fmt"
	"strings"

	"github.com/kafeifei/xdial/core/config"
)

// anyConnectStart is how the Wintun data plane must be started. When the
// active scenario references an enabled AnyConnect line the tunnel has to be
// established first; the call is refused before any dial if the line is
// incomplete.
type anyConnectStart struct {
	required      bool
	server        string
	username      string
	password      string
	allowInsecure bool
}

var errAnyConnectIncomplete = errors.New("anyconnect credentials are incomplete")

func anyConnectStartFor(profile *config.Profile) (anyConnectStart, error) {
	if profile == nil {
		return anyConnectStart{}, nil
	}
	line := profile.ActiveVPNLine()
	if line == nil {
		return anyConnectStart{}, nil
	}
	server := strings.TrimSpace(line.VPNServer)
	username := strings.TrimSpace(line.VPNUsername)
	if server == "" || username == "" || line.VPNPassword == "" {
		return anyConnectStart{}, fmt.Errorf("%w: server, username or password is missing", errAnyConnectIncomplete)
	}
	return anyConnectStart{
		required:      true,
		server:        server,
		username:      username,
		password:      line.VPNPassword,
		allowInsecure: line.AllowInsecure,
	}, nil
}

// dataPlaneStarter is the slice of libbox.Libbox the Wintun ingress uses.
type dataPlaneStarter interface {
	Start(server, username, password, configJSON string) error
	StartResolvedWithInsecure(server, dialAddress, username, password string, allowInsecure bool, configJSON string) error
	StartStandalone(configJSON string) error
}

// startDataPlane chooses between an AnyConnect-backed start and the plain
// standalone start. A non-VPN scenario keeps the standalone path unchanged.
func startDataPlane(instance dataPlaneStarter, vpn anyConnectStart, configJSON string) error {
	if !vpn.required {
		return instance.StartStandalone(configJSON)
	}
	if vpn.allowInsecure {
		return instance.StartResolvedWithInsecure(vpn.server, "", vpn.username, vpn.password, true, configJSON)
	}
	return instance.Start(vpn.server, vpn.username, vpn.password, configJSON)
}
