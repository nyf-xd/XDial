//go:build windows

package windowsservice

import (
	"errors"
	"strings"
	"testing"

	"github.com/kafeifei/xdial/core/config"
)

type recordingStarter struct {
	method        string
	server        string
	username      string
	password      string
	allowInsecure bool
	configJSON    string
	err           error
}

func (r *recordingStarter) Start(server, username, password, configJSON string) error {
	r.method, r.server, r.username, r.password, r.configJSON = "Start", server, username, password, configJSON
	return r.err
}

func (r *recordingStarter) StartResolvedWithInsecure(server, dialAddress, username, password string, allowInsecure bool, configJSON string) error {
	r.method, r.server, r.username, r.password, r.allowInsecure, r.configJSON = "StartResolvedWithInsecure", server, username, password, allowInsecure, configJSON
	return r.err
}

func (r *recordingStarter) StartStandalone(configJSON string) error {
	r.method, r.configJSON = "StartStandalone", configJSON
	return r.err
}

func vpnTestProfile(t *testing.T, server, username, password string, allowInsecure bool) *config.Profile {
	t.Helper()
	return &config.Profile{
		ActiveScenarioID: "company",
		Lines: []config.Line{
			{ID: "direct", Name: "直连", Type: config.LineTypeDirect, Enabled: true},
			{ID: "vpn", Name: "公司 VPN", Type: config.LineTypeVPN, Enabled: true,
				VPNServer: server, VPNUsername: username, VPNPassword: password, AllowInsecure: allowInsecure},
		},
		Scenarios: []config.Scenario{{ID: "company", Name: "公司", DefaultLineID: "vpn"}},
	}
}

func TestStartDataPlaneSelectsAnyConnectForVPNAndStandaloneOtherwise(t *testing.T) {
	direct := &config.Profile{
		ActiveScenarioID: "home",
		Lines:            []config.Line{{ID: "direct", Type: config.LineTypeDirect, Enabled: true}},
		Scenarios:        []config.Scenario{{ID: "home", Name: "家里", DefaultLineID: "direct"}},
	}
	vpn, err := anyConnectStartFor(direct)
	if err != nil || vpn.required {
		t.Fatalf("direct scenario must stay standalone: %+v %v", vpn, err)
	}
	starter := &recordingStarter{}
	if err = startDataPlane(starter, vpn, `{"cfg":1}`); err != nil {
		t.Fatal(err)
	}
	if starter.method != "StartStandalone" {
		t.Fatalf("direct scenario used %s", starter.method)
	}

	profile := vpnTestProfile(t, "vpn.example.test", "alice", "synthetic-pw", false)
	vpn, err = anyConnectStartFor(profile)
	if err != nil || !vpn.required {
		t.Fatalf("vpn scenario must require AnyConnect: %+v %v", vpn, err)
	}
	starter = &recordingStarter{}
	if err = startDataPlane(starter, vpn, `{"cfg":2}`); err != nil {
		t.Fatal(err)
	}
	if starter.method != "Start" || starter.server != "vpn.example.test" || starter.username != "alice" ||
		starter.password != "synthetic-pw" || starter.allowInsecure || starter.configJSON != `{"cfg":2}` {
		t.Fatalf("vpn start = %+v", starter)
	}
}

func TestStartDataPlaneHonoursExplicitInsecureFlagOnly(t *testing.T) {
	profile := vpnTestProfile(t, "vpn.example.test", "alice", "synthetic-pw", true)
	vpn, err := anyConnectStartFor(profile)
	if err != nil {
		t.Fatal(err)
	}
	starter := &recordingStarter{}
	if err = startDataPlane(starter, vpn, `{}`); err != nil {
		t.Fatal(err)
	}
	if starter.method != "StartResolvedWithInsecure" || !starter.allowInsecure {
		t.Fatalf("explicit AllowInsecure was not honoured: %+v", starter)
	}
}

func TestAnyConnectStartRefusesIncompleteCredentialsBeforeDial(t *testing.T) {
	for _, tc := range []struct{ server, user, pass string }{
		{"", "alice", "pw"},
		{"vpn.example.test", "", "pw"},
		{"vpn.example.test", "alice", ""},
	} {
		profile := vpnTestProfile(t, tc.server, tc.user, tc.pass, false)
		if _, err := anyConnectStartFor(profile); !errors.Is(err, errAnyConnectIncomplete) {
			t.Fatalf("%+v accepted or wrong error: %v", tc, err)
		}
	}
}

func TestStartDataPlanePropagatesFailure(t *testing.T) {
	profile := vpnTestProfile(t, "vpn.example.test", "alice", "synthetic-pw", false)
	vpn, err := anyConnectStartFor(profile)
	if err != nil {
		t.Fatal(err)
	}
	sentinel := errors.New("dial failed")
	starter := &recordingStarter{err: sentinel}
	if err = startDataPlane(starter, vpn, `{}`); !errors.Is(err, sentinel) {
		t.Fatalf("start error = %v", err)
	}
}

var _ = strings.TrimSpace
