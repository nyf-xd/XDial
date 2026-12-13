//go:build windows

package windowsservice

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kafeifei/xdial/core/config"
)

// TestWintunIngressLive installs the real adapter, sends traffic through the
// data plane, then proves the withdraw leaves nothing behind. It needs an
// elevated (administrator) process and network access, so it only runs when
// XDIAL_WINTUN_LIVE=1 is set explicitly.
func TestWintunIngressLive(t *testing.T) {
	if os.Getenv("XDIAL_WINTUN_LIVE") != "1" {
		t.Skip("set XDIAL_WINTUN_LIVE=1 in an elevated shell to run the live ingress test")
	}
	root := t.TempDir()
	ingress := NewWintunIngress(root)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	if err := ingress.Probe(ctx); err != nil {
		t.Fatalf("probe: %v", err)
	}
	profile := liveProfile(t)
	installedLease, err := ingress.Install(ctx, IngressRequest{Profile: profile, Underlay: "live"})
	if err != nil {
		t.Fatalf("install: %v", err)
	}
	lease := installedLease.(*wintunLease)
	installed := true
	defer func() {
		if installed {
			_ = lease.Withdraw(context.WithoutCancel(ctx))
		}
	}()

	if err := checkAdapter(t, true); err != nil {
		t.Fatal(err)
	}
	if out := run(t, "netsh", "interface", "ipv4", "show", "route"); !strings.Contains(out, config.WindowsTUNName) {
		t.Fatalf("no routes were installed on %s:\n%s", config.WindowsTUNName, out)
	}
	if out := run(t, "netsh", "interface", "ipv4", "show", "dnsservers", "name="+config.WindowsTUNName); !strings.Contains(out, "198.18") {
		t.Fatalf("adapter DNS was not taken over:\n%s", out)
	}
	if names, err := net.LookupHost("www.msftconnecttest.com"); err != nil {
		t.Logf("DNS through the adapter failed: %v", err)
	} else {
		t.Logf("DNS through the adapter resolved %v", names)
	}
	if err := fetchThroughDataPlane(ctx, "http://1.1.1.1/"); err != nil {
		t.Logf("TCP through the adapter failed: %v", err)
		if live, ok := ingress.live, true; ok && live != nil && live.runtime != nil && live.runtime.box != nil {
			t.Logf("box status: %s", live.runtime.box.Status())
			t.Logf("box diagnostics: %s", live.runtime.box.Diagnostics())
		}
		t.Fatal(err)
	}
	if err := udpQueryThroughDataPlane(ctx); err != nil {
		t.Fatalf("UDP through the adapter failed: %v", err)
	}
	// A dead data plane must not leave the adapter, its routes or its DNS in
	// place. Stop only the data plane, then prove Withdraw still restores the
	// system.
	if err := lease.runtime.stop(); err != nil {
		t.Fatalf("stop data plane: %v", err)
	}
	if err := lease.Withdraw(ctx); err != nil {
		t.Fatalf("withdraw after data plane failure: %v", err)
	}
	installed = false
	if err := checkAdapter(t, false); err != nil {
		t.Fatal(err)
	}
	if out := run(t, "netsh", "interface", "ipv4", "show", "route"); strings.Contains(out, config.WindowsTUNName) {
		t.Fatalf("routes left behind:\n%s", out)
	}
}

func liveProfile(t *testing.T) json.RawMessage {
	t.Helper()
	profile := config.Profile{
		ActiveScenarioID: "default",
		Lines: []config.Line{
			{ID: "direct", Name: "直连", Type: config.LineTypeDirect, Enabled: true},
		},
		Scenarios: []config.Scenario{
			{ID: "default", Name: "默认", DefaultLineID: "direct"},
		},
	}
	raw, err := json.Marshal(profile)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = config.ParseRuntimeProfile(raw); err != nil {
		t.Fatalf("test profile is not valid: %v", err)
	}
	return raw
}

func checkAdapter(t *testing.T, want bool) error {
	t.Helper()
	_, err := net.InterfaceByName(config.WindowsTUNName)
	if want && err != nil {
		return err
	}
	if !want && err == nil {
		return os.ErrExist
	}
	return nil
}

func fetchThroughDataPlane(ctx context.Context, target string) error {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return err
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, 4096))
	if err != nil {
		return err
	}
	if response.StatusCode == 0 || len(body) == 0 {
		return os.ErrInvalid
	}
	return nil
}

// udpQueryThroughDataPlane sends a plain DNS query to a public resolver IP.
// With the adapter routes installed the packet enters the TUN, so an answer
// proves UDP is carried and hijacked by the in-process sing-box.
func udpQueryThroughDataPlane(ctx context.Context) error {
	conn, err := net.DialTimeout("udp", "1.1.1.1:53", 5*time.Second)
	if err != nil {
		return err
	}
	defer conn.Close()
	deadline, ok := ctx.Deadline()
	if !ok {
		deadline = time.Now().Add(5 * time.Second)
	}
	_ = conn.SetDeadline(deadline)
	query := []byte{
		0x12, 0x34, 0x01, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00,
		0x07, 'e', 'x', 'a', 'm', 'p', 'l', 'e',
		0x03, 'c', 'o', 'm', 0x00,
		0x00, 0x01, 0x00, 0x01,
	}
	if _, err = conn.Write(query); err != nil {
		return err
	}
	response := make([]byte, 512)
	n, err := conn.Read(response)
	if err != nil {
		return err
	}
	if n < 12 || response[0] != query[0] || response[1] != query[1] {
		return os.ErrInvalid
	}
	return nil
}

func run(t *testing.T, name string, args ...string) string {
	t.Helper()
	command := exec.Command(name, args...)
	command.Dir = filepath.Dir(os.Getenv("ComSpec"))
	out, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("%s %v: %v\n%s", name, args, err, out)
	}
	return string(out)
}
