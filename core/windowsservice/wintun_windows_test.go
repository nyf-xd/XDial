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
	lease, err := ingress.Install(ctx, IngressRequest{Profile: profile, Underlay: "live"})
	if err != nil {
		t.Fatalf("install: %v", err)
	}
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
	if err := fetchThroughDataPlane(ctx); err != nil {
		t.Fatal(err)
	}
	if err := lease.Withdraw(ctx); err != nil {
		t.Fatalf("withdraw: %v", err)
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

func fetchThroughDataPlane(ctx context.Context) error {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://www.msftconnecttest.com/connecttest.txt", nil)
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
	if !strings.Contains(string(body), "Microsoft Connect Test") {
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
