//go:build windows

package windowsservice

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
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
func TestWintunExitCleanupLive(t *testing.T) {
	if os.Getenv("XDIAL_WINTUN_EXIT") != "1" {
		t.Skip("set XDIAL_WINTUN_EXIT=1 to run the crash recovery acceptance")
	}
	acquireNetworkLock(t)
	if _, err := net.InterfaceByName(config.WindowsTUNName); err == nil {
		t.Fatal("an adapter is already installed before the acceptance started")
	}
	ready := filepath.Join(t.TempDir(), "ready")
	child := exec.Command(os.Args[0], "-test.run=^TestWintunCrashChild$", "-test.timeout=2m")
	child.Env = append(os.Environ(), "XDIAL_WINTUN_CRASH_CHILD=1", "XDIAL_WINTUN_CRASH_READY="+ready)
	log, err := os.Create(filepath.Join(t.TempDir(), "child.log"))
	if err != nil {
		t.Fatal(err)
	}
	defer log.Close()
	child.Stdout, child.Stderr = log, log
	if err = child.Start(); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(45 * time.Second)
	for time.Now().Before(deadline) {
		if _, statErr := os.Stat(ready); statErr == nil {
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	if _, statErr := os.Stat(ready); statErr != nil {
		_ = child.Process.Kill()
		t.Fatal("child did not install the ingress")
	}
	if _, err = net.InterfaceByName(config.WindowsTUNName); err != nil {
		_ = child.Process.Kill()
		t.Fatal("child reported ready without installing the adapter")
	}
	// Abrupt termination: no deferred cleanup, no Withdraw, no signal handler.
	if err = child.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_, _ = child.Process.Wait()
	t.Log("child exited abruptly after installing the adapter")

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	ingress := NewWintunIngress(t.TempDir())
	if err = ingress.Probe(ctx); err != nil {
		t.Fatalf("probe: %v", err)
	}
	profile := liveProfile(t)
	lease, err := ingress.Install(ctx, IngressRequest{Profile: profile, Underlay: "recovery"})
	if err != nil {
		t.Fatalf("restart after a crash did not recover: %v", err)
	}
	if err = checkAdapter(t, true); err != nil {
		_ = lease.Withdraw(context.WithoutCancel(ctx))
		t.Fatal(err)
	}
	if err = fetchThroughDataPlane(ctx, "http://1.1.1.1/"); err != nil {
		_ = lease.Withdraw(context.WithoutCancel(ctx))
		t.Fatalf("restarted ingress did not carry traffic: %v", err)
	}
	t.Log("restart after a crash removed the stale adapter and carried traffic again")
	if err = lease.Withdraw(ctx); err != nil {
		t.Fatalf("withdraw: %v", err)
	}
	if err = checkAdapter(t, false); err != nil {
		t.Fatal(err)
	}
	if out := run(t, "netsh", "interface", "ipv4", "show", "route"); strings.Contains(out, config.WindowsTUNName) {
		t.Fatalf("routes left behind: %s", out)
	}
	t.Log("recovered ingress withdrew cleanly")
}

// TestWintunCrashChild installs the real ingress and exits without cleanup so
// the parent can prove crash recovery. It never runs outside the acceptance.
func TestWintunCrashChild(t *testing.T) {
	if os.Getenv("XDIAL_WINTUN_CRASH_CHILD") != "1" {
		t.Skip("child helper for TestWintunExitCleanupLive")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	ingress := NewWintunIngress(t.TempDir())
	if err := ingress.Probe(ctx); err != nil {
		t.Fatalf("probe: %v", err)
	}
	if _, err := ingress.Install(ctx, IngressRequest{Profile: liveProfile(t), Underlay: "crash"}); err != nil {
		t.Fatalf("install: %v", err)
	}
	if err := checkAdapter(t, true); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(os.Getenv("XDIAL_WINTUN_CRASH_READY"), []byte("ready"), 0o600); err != nil {
		t.Fatal(err)
	}
	time.Sleep(2 * time.Minute)
}

func TestWintunAcceptanceLive(t *testing.T) {
	if os.Getenv("XDIAL_WINTUN_ACCEPTANCE") != "1" {
		t.Skip("set XDIAL_WINTUN_ACCEPTANCE=1 in an elevated shell")
	}
	acquireNetworkLock(t)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	baseline, err := captureNetworkBaseline()
	if err != nil {
		t.Fatal(err)
	}
	proxy := startProxyMarker(t, proxyMarker)
	resolverDirect, directQueries, directNote := startDNS(t, "127.0.0.1")
	resolverProxy, proxyQueries, proxyNote := startDNS(t, "127.0.0.1")

	ingress := NewWintunIngress(t.TempDir())
	if os.Getenv("XDIAL_WINTUN_EXIT_CLEANUP") == "1" {
		ingress.EnableExitCleanup()
	}
	overrides := []config.WindowsDNSOverride{
		{Tag: "public-dns", Address: "127.0.0.1", Port: resolverDirect, DropDetour: true},
		{Tag: "proxy-dns-proxy-web", Address: "127.0.0.1", Port: resolverProxy, DropDetour: true},
	}
	ingress.SetDNSOverrides(overrides)
	if err = ingress.Probe(ctx); err != nil {
		t.Fatalf("probe: %v", err)
	}
	preview, err := config.GenerateSingBoxWindowsWithDNS(mustProfile(t, acceptanceProfile(t, proxy.Host, proxy.Port, false)), filepath.Join(t.TempDir(), "preview"), overrides)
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
	installed := true
	defer func() {
		if installed {
			_ = lease.Withdraw(context.WithoutCancel(ctx))
		}
	}()

	dnsNow, _ := execOutput("netsh", "interface", "ipv4", "show", "dnsservers")
	t.Logf("dns servers while connected:\n%s", dnsNow)
	directStatus, directBody, err := fetchStatus(ctx, "http://direct.xdial.test/")
	if err != nil || strings.Contains(directBody, proxyMarker) {
		if live := ingress.live; live != nil && live.runtime != nil && live.runtime.box != nil {
			t.Logf("diagnostics %s", live.runtime.box.Diagnostics())
		}
		t.Fatalf("direct name did not exit directly: status=%d err=%v body=%q", directStatus, err, snippet(directBody))
	}
	t.Logf("direct name exited directly: status=%d body=%q", directStatus, snippet(directBody))
	proxyStatus, proxyBody, err := fetchStatus(ctx, "http://proxy.xdial.test/")
	if err != nil || !strings.Contains(proxyBody, proxyMarker) {
		t.Fatalf("proxy name did not exit through the proxy line: status=%d err=%v body=%q", proxyStatus, err, snippet(proxyBody))
	}
	t.Logf("proxy name exited through the proxy marker: status=%d", proxyStatus)
	t.Logf("dns queries direct=%d proxy=%d notes %s | %s", directQueries.Load(), proxyQueries.Load(), directNote.Load(), proxyNote.Load())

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
	if _, err = execOutput("ipconfig", "/flushdns"); err != nil {
		t.Fatal(err)
	}
	if nextRuntime, ok := lease.(*wintunLease); ok && nextRuntime.runtime != nil && nextRuntime.runtime.box != nil {
		nextRuntime.runtime.box.ClearRuntimeDNSCache()
	}
	if nextRuntime, ok := lease.(*wintunLease); ok && nextRuntime.runtime != nil {
		var document map[string]any
		_ = json.Unmarshal(nextRuntime.runtime.config, &document)
		dnsDocument, _ := document["dns"].(map[string]any)
		rules, _ := dnsDocument["rules"].([]any)
		for _, raw := range rules {
			rule, _ := raw.(map[string]any)
			t.Logf("running dns rule server=%v suffix=%v", rule["server"], rule["domain_suffix"])
		}
	}
	directBefore, proxyBefore := directQueries.Load(), proxyQueries.Load()
	switchStatus, switchBody, err := fetchStatus(ctx, "http://direct.xdial.test/")
	t.Logf("after switch queries direct=%d proxy=%d notes %s | %s status=%d err=%v body=%q", directQueries.Load()-directBefore, proxyQueries.Load()-proxyBefore, directNote.Load(), proxyNote.Load(), switchStatus, err, snippet(switchBody))
	if err != nil || !strings.Contains(switchBody, proxyMarker) {
		t.Fatalf("after switch the direct name should exit through the proxy line: %v %q", err, snippet(switchBody))
	}
	if _, secondBody, err := fetchStatus(ctx, "http://proxy.xdial.test/"); err != nil || strings.Contains(secondBody, proxyMarker) {
		t.Fatalf("after switch the proxy name should exit directly: %v %q", err, snippet(secondBody))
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

const proxyMarker = "XDial-Proxy-Exit"

type marker struct {
	Host string
	Port int
}

// fetchStatus returns the first response without following a redirect. A 3xx
// from a public address already proves the flow reached the internet directly.
func fetchStatus(ctx context.Context, target string) (int, string, error) {
	client := &http.Client{
		Timeout: 15 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return 0, "", err
	}
	response, err := client.Do(request)
	if err != nil {
		return 0, "", err
	}
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, 4096))
	if err != nil {
		return response.StatusCode, "", err
	}
	return response.StatusCode, string(body), nil
}

func snippet(body string) string {
	body = strings.ReplaceAll(body, "\r", "\\r")
	body = strings.ReplaceAll(body, "\n", "\\n")
	if len(body) > 120 {
		return body[:120] + "..."
	}
	return body
}

func startProxyMarker(t *testing.T, body string) marker {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	go serveMarker(listener, body, true, func(target string) {
		t.Logf("proxy line requested %s", target)
	})
	address := listener.Addr().(*net.TCPAddr)
	return marker{Host: address.IP.String(), Port: address.Port}
}

func serveMarker(listener net.Listener, body string, proxy bool, record func(string)) {
	for {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		go func(conn net.Conn) {
			defer conn.Close()
			reader := make([]byte, 4096)
			n, err := conn.Read(reader)
			if err != nil || n == 0 {
				return
			}
			payload := reader[:n]
			if proxy {
				used, target, err := readSocksaddrFrom(payload)
				if err != nil {
					return
				}
				if record != nil {
					record(target)
				}
				// The first Shadowsocks packet already carries the request
				// bytes after the target address; waiting for a second packet
				// would block a client that writes both at once.
				if len(payload) == used {
					next := make([]byte, 4096)
					if n, err = conn.Read(next); err != nil || n == 0 {
						return
					}
				}
			}
			fmt.Fprintf(conn, "HTTP/1.1 200 OK\r\nContent-Length: %d\r\nConnection: close\r\n\r\n%s", len(body), body)
		}(conn)
	}
}

func readSocksaddrFrom(packet []byte) (int, string, error) {
	if len(packet) < 4 {
		return 0, "", os.ErrInvalid
	}
	switch packet[0] {
	case 1:
		if len(packet) < 7 {
			return 0, "", os.ErrInvalid
		}
		port := int(packet[5])<<8 | int(packet[6])
		return 7, net.IP(packet[1:5]).String() + ":" + fmt.Sprint(port), nil
	case 3:
		size := int(packet[1])
		if len(packet) < 2+size+2 {
			return 0, "", os.ErrInvalid
		}
		port := int(packet[2+size])<<8 | int(packet[3+size])
		return 2 + size + 2, string(packet[2:2+size]) + ":" + fmt.Sprint(port), nil
	default:
		return 0, "", os.ErrInvalid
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
	name := strings.TrimSuffix(question.Name, ".")
	answer := ""
	switch name {
	case "direct.xdial.test":
		answer = "->127.0.0.1"
	case "proxy.xdial.test":
		answer = "->127.0.0.2"
	case "alpha.xdial.test":
		answer = "->203.0.113.11"
	case "beta.xdial.test":
		answer = "->203.0.113.22"
	}
	return name + " type=" + dns.TypeToString[question.Qtype] + answer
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
		// A real public address: loopback targets bypass the tunnel on Windows,
		// so they could not prove which line carried the flow.
		answer = net.ParseIP("1.1.1.1").To4()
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
			{ID: "web", Name: "web", Type: config.LineTypeShadowsocks, Enabled: true, SSServer: proxyHost, SSPort: proxyPort, SSMethod: "none", SSPass: "acceptance"},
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
