//go:build windows

package windowsservice

import (
	"bufio"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/kafeifei/xdial/core/config"
)

const splitMarker = "XDial-Split-Proxy"

// TestWintunSplitLive proves the scenario split on the real data plane without
// company credentials: a local Shadowsocks (method none) endpoint answers with
// a marker, so a request that reached it is distinguishable from a direct one.
// The first scenario binds one domain to that line and one IP to Direct; the
// second scenario swaps both, which also exercises the switch commit path.
func TestWintunSplitLive(t *testing.T) {
	if os.Getenv("XDIAL_WINTUN_SPLIT") != "1" {
		t.Skip("set XDIAL_WINTUN_SPLIT=1 in an elevated shell to run the split test")
	}
	host, port := startFakeProxy(t)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()

	ingress := NewWintunIngress(t.TempDir())
	if err := ingress.Probe(ctx); err != nil {
		t.Fatalf("probe: %v", err)
	}
	lease, err := ingress.Install(ctx, IngressRequest{Profile: splitProfile(t, host, port, false), Underlay: "split"})
	if err != nil {
		t.Fatalf("install: %v", err)
	}
	installed := true
	defer func() {
		if installed {
			_ = lease.Withdraw(context.WithoutCancel(ctx))
		}
	}()

	if body, err := getBody(ctx, "http://www.msftconnecttest.com/connecttest.txt"); err != nil || !strings.Contains(body, splitMarker) {
		t.Fatalf("domain bound to the proxy line did not reach it: %v %q", err, body)
	} else {
		t.Logf("manual scenario: domain -> proxy line OK")
	}
	if body, err := getBody(ctx, "http://1.1.1.1/"); err != nil || strings.Contains(body, splitMarker) {
		t.Fatalf("IP bound to Direct did not go direct: %v %q", err, body)
	} else {
		t.Logf("manual scenario: IP -> direct line OK")
	}

	candidate, err := ingress.PrepareSwitch(ctx, lease, IngressRequest{Profile: splitProfile(t, host, port, true), Underlay: "split"})
	if err != nil {
		t.Fatalf("prepare switch: %v", err)
	}
	next, err := ingress.CommitSwitch(ctx, candidate)
	if err != nil {
		t.Fatalf("commit switch: %v", err)
	}
	if err := lease.Withdraw(ctx); err != nil {
		t.Fatalf("a retired lease must not withdraw the committed adapter: %v", err)
	}
	lease = next

	if body, err := getBody(ctx, "http://www.msftconnecttest.com/connecttest.txt"); err != nil || strings.Contains(body, splitMarker) {
		t.Fatalf("switched scenario: domain should be direct now: %v %q", err, body)
	} else {
		t.Logf("switched scenario: domain -> direct line OK")
	}
	if body, err := getBody(ctx, "http://1.1.1.1/"); err != nil || !strings.Contains(body, splitMarker) {
		t.Fatalf("switched scenario: IP should reach the proxy line: %v %q", err, body)
	} else {
		t.Logf("switched scenario: IP -> proxy line OK")
	}

	if err := lease.Withdraw(ctx); err != nil {
		t.Fatalf("withdraw: %v", err)
	}
	installed = false
	if err := checkAdapter(t, false); err != nil {
		t.Fatal(err)
	}
}

func splitProfile(t *testing.T, proxyHost string, proxyPort int, flipped bool) json.RawMessage {
	t.Helper()
	domainLine, ipLine := "split", "direct"
	if flipped {
		domainLine, ipLine = "direct", "split"
	}
	profile := config.Profile{
		ActiveScenarioID: "manual",
		Lines: []config.Line{
			{ID: "direct", Name: "直连", Type: config.LineTypeDirect, Enabled: true},
			{ID: "split", Name: "测试代理", Type: config.LineTypeShadowsocks, Enabled: true,
				SSServer: proxyHost, SSPort: proxyPort, SSMethod: "none", SSPass: "split"},
		},
		RuleSets: []config.RuleSet{
			{ID: "domain", Name: "测试域名", Type: config.RuleSetTypeManual, Enabled: true,
				Domains: []string{"msftconnecttest.com"}},
			{ID: "ip", Name: "测试 IP", Type: config.RuleSetTypeManual, Enabled: true,
				CIDRs: []string{"1.1.1.1/32"}},
		},
		Scenarios: []config.Scenario{
			{ID: "manual", Name: "手动", DefaultLineID: "direct", Bindings: []config.RuleBinding{
				{RuleSetID: "domain", LineID: domainLine},
				{RuleSetID: "ip", LineID: ipLine},
			}},
		},
	}
	raw, err := json.Marshal(profile)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = config.ParseRuntimeProfile(raw); err != nil {
		t.Fatalf("split profile is not valid: %v", err)
	}
	return raw
}

// startFakeProxy answers the Shadowsocks handshake by reading the target
// address and replying with the marker; it never dials the target, so reaching
// it proves which line carried the flow.
func startFakeProxy(t *testing.T) (string, int) {
	t.Helper()
	// The data plane binds outbound sockets to the underlay interface, so a
	// loopback listener would be unreachable from it. Listen on the underlay
	// address instead.
	name, _, err := underlayInterface()
	if err != nil {
		t.Fatal(err)
	}
	device, err := net.InterfaceByName(name)
	if err != nil {
		t.Fatal(err)
	}
	addrs, err := device.Addrs()
	if err != nil {
		t.Fatal(err)
	}
	var host string
	for _, addr := range addrs {
		ip, _, parseErr := net.ParseCIDR(addr.String())
		if parseErr == nil && ip.To4() != nil && !ip.IsLinkLocalUnicast() {
			host = ip.To4().String()
			break
		}
	}
	if host == "" {
		t.Fatalf("underlay %s has no IPv4 address", name)
	}
	listener, err := net.Listen("tcp", host+":0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				reader := bufio.NewReader(conn)
				if _, err := readSocksaddr(reader); err != nil {
					return
				}
				if _, err := reader.Peek(1); err != nil {
					return
				}
				fmt.Fprintf(conn, "HTTP/1.1 200 OK\r\nContent-Length: %d\r\nConnection: close\r\n\r\n%s", len(splitMarker), splitMarker)
			}(conn)
		}
	}()
	return host, listener.Addr().(*net.TCPAddr).Port
}

func readSocksaddr(reader *bufio.Reader) (string, error) {
	atyp, err := reader.ReadByte()
	if err != nil {
		return "", err
	}
	var host string
	switch atyp {
	case 1:
		raw := make([]byte, 4)
		if _, err = io.ReadFull(reader, raw); err != nil {
			return "", err
		}
		host = net.IP(raw).String()
	case 3:
		length, err := reader.ReadByte()
		if err != nil {
			return "", err
		}
		raw := make([]byte, length)
		if _, err = io.ReadFull(reader, raw); err != nil {
			return "", err
		}
		host = string(raw)
	case 4:
		raw := make([]byte, 16)
		if _, err = io.ReadFull(reader, raw); err != nil {
			return "", err
		}
		host = net.IP(raw).String()
	default:
		return "", fmt.Errorf("unexpected atyp %d", atyp)
	}
	var portBytes [2]byte
	if _, err = io.ReadFull(reader, portBytes[:]); err != nil {
		return "", err
	}
	return net.JoinHostPort(host, fmt.Sprint(binary.BigEndian.Uint16(portBytes[:]))), nil
}

func getBody(ctx context.Context, target string) (string, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return "", err
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return "", err
	}
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, 4096))
	return string(body), err
}
