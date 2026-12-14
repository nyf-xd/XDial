//go:build windows

package windowsservice

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kafeifei/xdial/core/config"
	"github.com/miekg/dns"
)

// TestWintunAcceptanceLive checks the three gaps left by a connectivity test:
// a normal Windows client enters the system ingress, two names resolve through
// two different controlled resolvers, and Withdraw itself restores the network.
func TestWintunAcceptanceLive(t *testing.T) {
	if os.Getenv("XDIAL_WINTUN_ACCEPTANCE") != "1" {
		t.Skip("set XDIAL_WINTUN_ACCEPTANCE=1 in an elevated shell")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	baseline, err := captureNetworkBaseline()
	if err != nil {
		t.Fatal(err)
	}
	_ = startMarker(t, "DIRECT")
	proxy := startProxyMarker(t, "PROXY")
	resolverDirect, directQueries, directNote := startDNS(t, "127.0.0.1")
	underlayHost := underlayIPv4(t)
	resolverProxy, proxyQueries, proxyNote := startDNS(t, underlayHost)

	ingress := NewWintunIngress(t.TempDir())
	ingress.SetDNSOverrides([]config.WindowsDNSOverride{
		{Tag: "public-dns", Address: "127.0.0.1", Port: resolverDirect},
		{Tag: "proxy-dns-proxy-web", Address: underlayHost, Port: resolverProxy},
	})
	if err = ingress.Probe(ctx); err != nil {
		t.Fatalf("probe: %v", err)
	}
	preview, err := config.GenerateSingBoxWindowsWithDNS(mustProfile(t, acceptanceProfile(t, proxy.Host, proxy.Port, false)), filepath.Join(t.TempDir(), "preview"), []config.WindowsDNSOverride{
		{Tag: "public-dns", Address: "127.0.0.1", Port: resolverDirect},
		{Tag: "proxy-dns-proxy-web", Address: underlayHost, Port: resolverProxy},
	})
	if err != nil {
		t.Fatalf("preview: %v", err)
	}
	var previewDocument map[string]any
	if err = json.Unmarshal(preview, &previewDocument); err != nil {
		t.Fatal(err)
	}
	dnsDocument, _ := previewDocument["dns"].(map[string]any)
	rules, _ := dnsDocument["rules"].([]any)
	t.Logf("generated dns rules %d", len(rules))
	for _, raw := range rules {
		rule, _ := raw.(map[string]any)
		t.Logf("dns rule server=%v suffix=%v", rule["server"], rule["domain_suffix"])
	}
	lease, err := ingress.Install(ctx, IngressRequest{Profile: acceptanceProfile(t, proxy.Host, proxy.Port, false), Underlay: "acceptance"})
	if err != nil {
		t.Fatalf("install: %v", err)
	}
	restoreMetric := preferIngressInterface(t)
	defer restoreMetric()
	installed := true
	defer func() {
		if installed {
			_ = lease.Withdraw(context.WithoutCancel(ctx))
		}
	}()

	dnsNow, _ := execOutput("netsh", "interface", "ipv4", "show", "dnsservers")
	t.Logf("dns servers while connected:\n%s", dnsNow)
	body, err := getBody(ctx, "http://direct.xdial.test/")
	t.Logf("dns queries direct=%d proxy=%d notes %s | %s", directQueries.Load(), proxyQueries.Load(), directNote.Load(), proxyNote.Load())
	if err != nil || body != "DIRECT" {
		t.Fatalf("system client direct path: %v %q", err, body)
	}
	t.Log("system client reached the direct marker through the ingress")
	if body, err := getBody(ctx, "http://proxy.xdial.test/"); err != nil || body != "PROXY" {
		if live := ingress.live; live != nil && live.runtime != nil && live.runtime.box != nil {
			t.Logf("status %s", live.runtime.box.Status())
			t.Logf("diagnostics %s", live.runtime.box.Diagnostics())
		}
		t.Fatalf("system client proxy path: %v %q", err, body)
	}
	t.Log("system client reached the proxy marker through the ingress")

	if answers := resolveName(t, "alpha.xdial.test"); !containsIP(answers, "203.0.113.11") {
		t.Fatalf("direct name did not use the direct resolver: %v", answers)
	}
	if answers := resolveName(t, "beta.xdial.test"); !containsIP(answers, "203.0.113.22") {
		t.Fatalf("proxy name did not use the proxy resolver: %v", answers)
	}
	t.Logf("DNS split observed: direct resolver port %d, proxy resolver port %d", resolverDirect, resolverProxy)

	candidate, err := ingress.PrepareSwitch(ctx, lease, IngressRequest{Profile: acceptanceProfile(t, proxy.Host, proxy.Port, true), Underlay: "acceptance"})
	if err != nil {
		t.Fatal(err)
	}
	next, err := ingress.CommitSwitch(ctx, candidate)
	if err != nil {
		t.Fatal(err)
	}
	_ = lease.Withdraw(ctx)
	lease = next
	if body, err := getBody(ctx, "http://direct.xdial.test/"); err != nil || body != "PROXY" {
		t.Fatalf("after switch the direct name should reach the proxy marker: %v %q", err, body)
	}
	if body, err := getBody(ctx, "http://proxy.xdial.test/"); err != nil || body != "DIRECT" {
		t.Fatalf("after switch the proxy name should reach the direct marker: %v %q", err, body)
	}
	t.Log("switch reversed the observed exits")

	if err = lease.Withdraw(ctx); err != nil {
		t.Fatalf("withdraw: %v", err)
	}
	installed = false
	if err = baseline.Restored(); err != nil {
		t.Fatalf("withdraw did not restore the network: %v", err)
	}
	if err = fetchThroughDataPlane(ctx, "http://1.1.1.1/"); err != nil {
		t.Fatalf("original network was not usable after withdraw: %v", err)
	}
	t.Log("withdraw restored the adapter, routes, DNS and original connectivity")
}

type marker struct {
	Host string
	Port int
}

func startMarker(t *testing.T, body string) marker {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:80")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	go serveMarker(listener, body, false)
	address := listener.Addr().(*net.TCPAddr)
	return marker{Host: address.IP.String(), Port: address.Port}
}

func startProxyMarker(t *testing.T, body string) marker {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:8080")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	go serveMarker(listener, body, true)
	address := listener.Addr().(*net.TCPAddr)
	return marker{Host: address.IP.String(), Port: address.Port}
}

func serveMarker(listener net.Listener, body string, proxy bool) {
	for {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		go func(conn net.Conn) {
			defer conn.Close()
			reader := make([]byte, 2048)
			n, err := conn.Read(reader)
			if err != nil || n == 0 {
				return
			}
			if proxy {
				if _, err = readSocksaddrFrom(reader[:n]); err != nil {
					return
				}
				request := make([]byte, 2048)
				if _, err = conn.Read(request); err != nil {
					return
				}
			}
			fmt.Fprintf(conn, "HTTP/1.1 200 OK\r\nContent-Length: %d\r\nConnection: close\r\n\r\n%s", len(body), body)
		}(conn)
	}
}

func readSocksaddrFrom(packet []byte) (int, error) {
	if len(packet) < 4 {
		return 0, os.ErrInvalid
	}
	switch packet[0] {
	case 1:
		if len(packet) < 7 {
			return 0, os.ErrInvalid
		}
		return 7, nil
	case 3:
		size := int(packet[1])
		if len(packet) < 2+size+2 {
			return 0, os.ErrInvalid
		}
		return 2 + size + 2, nil
	default:
		return 0, os.ErrInvalid
	}
}

func preferIngressInterface(t *testing.T) func() {
	t.Helper()
	current, err := execOutput("netsh", "interface", "ipv4", "show", "interfaces")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {})
	wifiMetric := interfaceMetric(current, "WiFi")
	if wifiMetric == "" {
		t.Fatal("wifi metric was not found")
	}
	if out, err := execOutput("netsh", "interface", "ipv4", "set", "interface", "interface=XDial", "metric=1"); err != nil {
		t.Fatalf("set ingress metric: %v\n%s", err, out)
	}
	if _, err = execOutput("netsh", "interface", "ipv4", "set", "interface", "interface=WiFi", "metric=100"); err != nil {
		t.Fatal(err)
	}
	return func() {
		_, _ = execOutput("netsh", "interface", "ipv4", "set", "interface", "interface=WiFi", "metric="+wifiMetric)
		_, _ = execOutput("netsh", "interface", "ipv4", "set", "interface", "interface=XDial", "metric=25")
	}
}

func interfaceMetric(text, name string) string {
	for _, line := range strings.Split(text, "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 5 && fields[len(fields)-1] == name {
			return fields[1]
		}
	}
	return ""
}

func underlayIPv4(t *testing.T) string {
	t.Helper()
	name, _, err := underlayInterface()
	if err != nil {
		t.Fatal(err)
	}
	device, err := net.InterfaceByName(name)
	if err != nil {
		t.Fatal(err)
	}
	addresses, err := device.Addrs()
	if err != nil {
		t.Fatal(err)
	}
	for _, address := range addresses {
		ip, _, err := net.ParseCIDR(address.String())
		if err == nil && ip.To4() != nil && !ip.IsLinkLocalUnicast() && !ip.IsLoopback() {
			return ip.To4().String()
		}
	}
	t.Fatal("underlay has no IPv4 address")
	return ""
}

func startDNS(t *testing.T, host string) (int, *atomic.Int32, *atomic.Value) {
	t.Helper()
	conn, err := net.ListenPacket("udp", net.JoinHostPort(host, "0"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	queries := &atomic.Int32{}
	note := &atomic.Value{}
	note.Store("")
	go func() {
		buf := make([]byte, 1500)
		for {
			n, from, err := conn.ReadFrom(buf)
			if err != nil {
				return
			}
			queries.Add(1)
			note.Store(dnsNote(buf[:n]))
			response := dnsAnswer(buf[:n])
			if response != nil {
				_, _ = conn.WriteTo(response, from)
			}
		}
	}()
	return conn.LocalAddr().(*net.UDPAddr).Port, queries, note
}

func dnsNote(query []byte) string {
	request := new(dns.Msg)
	if err := request.Unpack(query); err != nil || len(request.Question) == 0 {
		return "unpack"
	}
	question := request.Question[0]
	return strings.TrimSuffix(question.Name, ".") + " type=" + dns.TypeToString[question.Qtype]
}

func dnsAnswer(query []byte) []byte {
	request := new(dns.Msg)
	if err := request.Unpack(query); err != nil || len(request.Question) != 1 {
		return nil
	}
	name := strings.TrimSuffix(request.Question[0].Name, ".")
	var answer net.IP
	switch name {
	case "alpha.xdial.test":
		answer = net.ParseIP("203.0.113.11").To4()
	case "beta.xdial.test":
		answer = net.ParseIP("203.0.113.22").To4()
	case "direct.xdial.test", "proxy.xdial.test":
		answer = net.ParseIP("127.0.0.1").To4()
	default:
		return nil
	}
	response := new(dns.Msg)
	response.SetReply(request)
	response.Authoritative = true
	if request.Question[0].Qtype == dns.TypeAAAA {
		response.Rcode = dns.RcodeSuccess
	} else if request.Question[0].Qtype == dns.TypeA {
		response.Answer = []dns.RR{&dns.A{Hdr: dns.RR_Header{Name: request.Question[0].Name, Rrtype: dns.TypeA, Class: dns.ClassINET, Ttl: 30}, A: answer}}
	} else {
		response.Rcode = dns.RcodeSuccess
	}
	packed, err := response.Pack()
	if err != nil {
		return nil
	}
	return packed
}

func resolveName(t *testing.T, name string) []string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	resolver := &net.Resolver{PreferGo: true}
	answers, err := resolver.LookupHost(ctx, name)
	if err != nil {
		t.Fatal(err)
	}
	return answers
}

func containsIP(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

func mustProfile(t *testing.T, raw json.RawMessage) *config.Profile {
	t.Helper()
	profile, err := config.ParseRuntimeProfile(raw)
	if err != nil {
		t.Fatal(err)
	}
	return profile
}

func acceptanceProfile(t *testing.T, proxyHost string, proxyPort int, flipped bool) json.RawMessage {
	t.Helper()
	directLine, proxyLine := "direct", "web"
	if flipped {
		directLine, proxyLine = "web", "direct"
	}
	profile := config.Profile{
		ActiveScenarioID: "one",
		Lines: []config.Line{
			{ID: "direct", Name: "direct", Type: config.LineTypeDirect, Enabled: true},
			{ID: "split", Name: "proxy", Type: config.LineTypeShadowsocks, Enabled: true, SSServer: proxyHost, SSPort: proxyPort, SSMethod: "none", SSPass: "acceptance"},
			{ID: "web", Name: "web", Type: config.LineTypeShadowsocks, Enabled: true, SSServer: "127.0.0.1", SSPort: 80, SSMethod: "none", SSPass: "acceptance"},
		},
		RuleSets: []config.RuleSet{
			{ID: "direct-name", Name: "direct", Type: config.RuleSetTypeManual, Enabled: true, Domains: []string{"direct.xdial.test", "alpha.xdial.test"}},
			{ID: "proxy-name", Name: "proxy", Type: config.RuleSetTypeManual, Enabled: true, Domains: []string{"proxy.xdial.test", "beta.xdial.test"}},
		},
		Scenarios: []config.Scenario{{ID: "one", Name: "one", DefaultLineID: "direct", Bindings: []config.RuleBinding{
			{RuleSetID: "direct-name", LineID: directLine},
			{RuleSetID: "proxy-name", LineID: proxyLine},
		}}},
	}
	raw, err := json.Marshal(profile)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

type networkBaseline struct {
	routes string
	dns    string
}

func captureNetworkBaseline() (networkBaseline, error) {
	routes, err := execOutput("netsh", "interface", "ipv4", "show", "route")
	if err != nil {
		return networkBaseline{}, err
	}
	dns, err := execOutput("netsh", "interface", "ipv4", "show", "dnsservers")
	if err != nil {
		return networkBaseline{}, err
	}
	return networkBaseline{routes: routes, dns: dns}, nil
}

func (b networkBaseline) Restored() error {
	if _, err := net.InterfaceByName(config.WindowsTUNName); err == nil {
		return os.ErrExist
	}
	routes, err := execOutput("netsh", "interface", "ipv4", "show", "route")
	if err != nil {
		return err
	}
	if strings.Contains(routes, config.WindowsTUNName) {
		return os.ErrExist
	}
	dns, err := execOutput("netsh", "interface", "ipv4", "show", "dnsservers")
	if err != nil {
		return err
	}
	if strings.Contains(dns, config.WindowsTUNName) || strings.Contains(dns, "198.18") {
		return os.ErrExist
	}
	if routes != b.routes || dns != b.dns {
		return os.ErrInvalid
	}
	return nil
}

func execOutput(name string, args ...string) (string, error) {
	out, err := exec.Command(name, args...).CombinedOutput()
	return string(out), err
}
