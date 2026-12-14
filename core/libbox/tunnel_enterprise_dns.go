package libbox

import (
	"encoding/json"
	"fmt"
	"net/netip"
	"strings"

	"github.com/kafeifei/xdial/core/config"
)

// injectTunnelEnterpriseDNS replaces the Windows enterprise-DNS sentinel with
// the first usable IPv4 DNS server returned by the AnyConnect handshake. When
// the generated configuration expects a tunnel resolver but the handshake did
// not provide one, starting is refused: enterprise names must never fall back
// to the public or system resolver.
func injectTunnelEnterpriseDNS(configJSON, dnsJSON string) (string, error) {
	if !strings.Contains(configJSON, config.WindowsTunnelDNSSentinel) {
		return configJSON, nil
	}
	var raw []string
	if err := json.Unmarshal([]byte(dnsJSON), &raw); err != nil {
		return "", fmt.Errorf("anyconnect tunnel DNS is unreadable: %w", err)
	}
	primary := ""
	for _, value := range raw {
		addr, err := netip.ParseAddr(value)
		if err == nil && addr.Is4() && !addr.IsLoopback() && !addr.IsUnspecified() {
			primary = addr.String()
			break
		}
	}
	if primary == "" {
		return "", fmt.Errorf("anyconnect tunnel DNS is unavailable; refusing to send enterprise domains to a public resolver")
	}
	var document map[string]any
	if err := json.Unmarshal([]byte(configJSON), &document); err != nil {
		return "", fmt.Errorf("parse sing-box config: %w", err)
	}
	dns, _ := document["dns"].(map[string]any)
	servers, _ := dns["servers"].([]any)
	replaced := 0
	for _, item := range servers {
		server, _ := item.(map[string]any)
		if server["server"] == config.WindowsTunnelDNSSentinel {
			server["server"] = primary
			replaced++
		}
	}
	if replaced == 0 {
		return "", fmt.Errorf("enterprise DNS resolver is missing from the generated configuration")
	}
	encoded, err := json.Marshal(document)
	if err != nil {
		return "", err
	}
	return string(encoded), nil
}
