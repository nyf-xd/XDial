package config

import (
	"encoding/json"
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
