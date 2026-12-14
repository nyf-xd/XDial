package config

import (
	"encoding/json"
	"strings"
	"testing"
)

// Windows renders the same Profile model as the desktop platforms, but the TUN
// inbound is the XDial-owned Wintun adapter driven by the gVisor stack, and the
// AnyConnect line is the in-process vpn outbound rather than a SOCKS hop.
func TestGenerateSingBoxWindowsRendersWintunIngress(t *testing.T) {
	t.Parallel()
	data, err := GenerateSingBoxWindows(testProfile(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	var cfg map[string]interface{}
	if err := json.Unmarshal(data, &cfg); err != nil {
		t.Fatal(err)
	}
	inbounds := cfg["inbounds"].([]interface{})
	tun := inbounds[0].(map[string]interface{})
	if tun["type"] != "tun" || tun["interface_name"] != WindowsTUNName {
		t.Fatalf("unexpected windows tun inbound: %v", tun)
	}
	if tun["stack"] != "gvisor" || tun["auto_route"] != true || tun["strict_route"] != false {
		t.Fatalf("windows tun must use gVisor with auto_route and without strict_route: %v", tun)
	}
	dnsAddress, _ := tun["dns_address"].([]any)
	if len(dnsAddress) != 1 || dnsAddress[0] != "198.18.0.2" {
		t.Fatalf("windows tun must publish its own DNS address: %v", tun["dns_address"])
	}
	route := cfg["route"].(map[string]interface{})
	if route["auto_detect_interface"] != true {
		t.Fatalf("windows route must auto-detect the underlay: %v", route)
	}
	if _, ok := route["default_interface"]; ok {
		t.Fatalf("windows must not pin a host underlay snapshot: %v", route)
	}
	var vpnType string
	for _, raw := range cfg["outbounds"].([]interface{}) {
		outbound := raw.(map[string]interface{})
		if outbound["tag"] == "vpn" {
			vpnType, _ = outbound["type"].(string)
		}
	}
	if vpnType != "vpn" {
		t.Fatalf("windows anyconnect line must use the in-process vpn outbound, got %q", vpnType)
	}
}

// The Windows ingress sees packets, not processes, so an application-scoped
// rule set must be refused instead of silently falling through to the default
// line.
func TestGenerateSingBoxWindowsRefusesApplicationRules(t *testing.T) {
	t.Parallel()
	profile := testProfile()
	profile.RuleSets = append(profile.RuleSets, RuleSet{
		ID: "app", Name: "app", Type: RuleSetTypeApplication, Enabled: true,
		Applications: []ApplicationMatch{{Name: "Example", Path: "C:\\Program Files\\Example\\app.exe"}},
	})
	scenario := profile.ActiveScenario()
	scenario.Bindings = append(scenario.Bindings, RuleBinding{RuleSetID: "app", LineID: "vpn"})
	if _, err := GenerateSingBoxWindows(profile, t.TempDir()); err == nil {
		t.Fatal("windows ingress must refuse application rules")
	}
}

// On Windows the tunnel's enterprise DNS is only known after the AnyConnect
// handshake, so the generated config carries a reserved sentinel that libbox
// replaces before start. Enterprise-bound domains must be routed to that
// resolver and never to the public default.
func TestGenerateSingBoxWindowsEnterpriseDNSIsTunnelOnly(t *testing.T) {
	t.Parallel()
	data, err := GenerateSingBoxWindows(testProfile(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	var cfg map[string]interface{}
	if err = json.Unmarshal(data, &cfg); err != nil {
		t.Fatal(err)
	}
	dns := cfg["dns"].(map[string]interface{})
	servers := dns["servers"].([]interface{})
	found := false
	for _, raw := range servers {
		server := raw.(map[string]interface{})
		if server["tag"] == desktopEnterpriseDNSTag {
			if server["server"] != WindowsTunnelDNSSentinel || server["detour"] != "vpn" || server["type"] != "tcp" {
				t.Fatalf("enterprise-dns server = %+v", server)
			}
			found = true
		}
	}
	if !found {
		t.Fatal("windows enterprise-dns resolver is missing")
	}
	rules, _ := dns["rules"].([]interface{})
	enterpriseRoutes := 0
	for _, raw := range rules {
		rule := raw.(map[string]interface{})
		if rule["server"] == desktopEnterpriseDNSTag {
			enterpriseRoutes++
		}
	}
	if enterpriseRoutes == 0 {
		t.Fatalf("enterprise domains are not routed to enterprise-dns: %v", rules)
	}

	// A scenario that does not reference the VPN line must not gain a tunnel
	// resolver at all.
	profile := testProfile()
	profile.ActiveScenarioID = "direct-only"
	profile.Scenarios = append(profile.Scenarios, Scenario{ID: "direct-only", Name: "直连", DefaultLineID: "direct"})
	data, err = GenerateSingBoxWindows(profile, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	var plain map[string]interface{}
	if err = json.Unmarshal(data, &plain); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), WindowsTunnelDNSSentinel) {
		t.Fatal("non-VPN scenario received the tunnel DNS sentinel")
	}
}
