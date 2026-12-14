package libbox

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/kafeifei/xdial/core/config"
)

const sentinelConfig = `{"dns":{"servers":[{"tag":"public-dns","type":"https","server":"223.5.5.5"},{"tag":"enterprise-dns","type":"tcp","server":"` + config.WindowsTunnelDNSSentinel + `","detour":"vpn"}],"rules":[{"domain_suffix":["corp.example"],"server":"enterprise-dns"}],"final":"public-dns"}}`

func TestInjectTunnelEnterpriseDNSReplacesSentinel(t *testing.T) {
	if !strings.Contains(sentinelConfig, config.WindowsTunnelDNSSentinel) {
		t.Fatal("test fixture lost the sentinel")
	}
	out, err := injectTunnelEnterpriseDNS(sentinelConfig, `["10.20.30.40","10.20.30.41"]`)
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err = json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatal(err)
	}
	dns := doc["dns"].(map[string]any)
	servers := dns["servers"].([]any)
	replaced := false
	for _, raw := range servers {
		server := raw.(map[string]any)
		if server["tag"] == "enterprise-dns" {
			if server["server"] != "10.20.30.40" || server["detour"] != "vpn" || server["type"] != "tcp" {
				t.Fatalf("enterprise-dns = %+v", server)
			}
			replaced = true
		}
		if server["tag"] == "public-dns" && server["server"] != "223.5.5.5" {
			t.Fatalf("public resolver changed: %+v", server)
		}
	}
	if !replaced {
		t.Fatal("enterprise-dns server was not replaced")
	}
	if strings.Contains(out, config.WindowsTunnelDNSSentinel) {
		t.Fatal("sentinel left in configuration")
	}
	rules := dns["rules"].([]any)
	if len(rules) != 1 || rules[0].(map[string]any)["server"] != "enterprise-dns" {
		t.Fatalf("enterprise rule changed: %+v", rules)
	}
}

func TestInjectTunnelEnterpriseDNSRefusesWithoutTunnelDNS(t *testing.T) {
	for _, dnsJSON := range []string{`[]`, ``, `not-json`, `["::1"]`, `["127.0.0.1"]`, `["0.0.0.0"]`} {
		if _, err := injectTunnelEnterpriseDNS(sentinelConfig, dnsJSON); err == nil {
			t.Fatalf("missing tunnel DNS %q was accepted", dnsJSON)
		}
	}
}

func TestInjectTunnelEnterpriseDNSLeavesPlainConfigAlone(t *testing.T) {
	plain := `{"dns":{"servers":[{"tag":"public-dns","type":"https","server":"223.5.5.5"}],"final":"public-dns"}}`
	out, err := injectTunnelEnterpriseDNS(plain, `[]`)
	if err != nil {
		t.Fatal(err)
	}
	if out != plain {
		t.Fatalf("plain config was modified: %s", out)
	}
}

func TestInjectTunnelEnterpriseDNSRequiresResolverEntry(t *testing.T) {
	broken := `{"dns":{"servers":[{"tag":"enterprise-dns","type":"tcp","server":"10.20.30.40"}],"rules":[{"domain_suffix":["corp.example"],"server":"enterprise-dns"}]}}`
	// No sentinel, so nothing is replaced and the config is left untouched;
	// the sentinel-bearing path is what must always find its resolver.
	out, err := injectTunnelEnterpriseDNS(broken, `["10.20.30.40"]`)
	if err != nil || out != broken {
		t.Fatalf("config without sentinel changed: %v", err)
	}
}
