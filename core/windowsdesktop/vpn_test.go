package windowsdesktop

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

// A synthetic company document: one AnyConnect line carried in
// xdial.adapter_lines plus a scenario. No real server or credential is used.
const syntheticCompanyDocument = `{
  "outbounds":[{"type":"direct","tag":"direct"}],
  "route":{"final":"direct"},
  "xdial":{
    "schema_version":1,
    "adapter_lines":[{"id":"company-vpn","name":"公司 VPN","type":"vpn","enabled":true,"vpn_server":"vpn.example.test","vpn_username":"alice","vpn_password":"synthetic-one"}],
    "scenarios":[{"id":"company","name":"公司","route":{"final":"direct"}}]
  }
}`

func syntheticStore(t *testing.T) (*Store, string, *MemoryKeys) {
	t.Helper()
	dir := t.TempDir()
	keys := &MemoryKeys{}
	store, err := LoadOrCreate(dir, keys)
	if err != nil {
		t.Fatal(err)
	}
	return store, dir, keys
}

func TestCompanyProfileImportAndVPNCredentials(t *testing.T) {
	store, dir, keys := syntheticStore(t)
	controller := New(store, nil)
	if _, err := controller.Import(context.Background(), syntheticCompanyDocument, "公司配置"); err != nil {
		t.Fatalf("import: %v", err)
	}
	view := controller.Snapshot(context.Background())
	if len(view.Profiles) < 2 {
		t.Fatalf("expected the local and company sources, got %+v", view.Profiles)
	}
	hasVPNSource := false
	for _, profile := range view.Profiles {
		if profile.HasVPN {
			hasVPNSource = true
			if !profile.Selected {
				t.Fatalf("imported company source was not selected: %+v", view.Profiles)
			}
		}
	}
	if !hasVPNSource {
		t.Fatalf("company source is missing its VPN marker: %+v", view.Profiles)
	}
	if !view.VPN.Available || view.VPN.Server != "vpn.example.test" || view.VPN.Username != "alice" || !view.VPN.HasPassword {
		t.Fatalf("vpn state = %+v", view.VPN)
	}

	// The window View must never carry the password.
	encoded, err := json.Marshal(view)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), "synthetic-one") {
		t.Fatal("view exposed the stored password")
	}

	// An empty password keeps the stored one.
	view, err = controller.SaveVPN(context.Background(), "vpn2.example.test", "bob", "")
	if err != nil {
		t.Fatalf("save without new password: %v", err)
	}
	if view.VPN.Server != "vpn2.example.test" || view.VPN.Username != "bob" || !view.VPN.HasPassword {
		t.Fatalf("vpn after save = %+v", view.VPN)
	}
	reopened, err := Load(dir, keys)
	if err != nil {
		t.Fatal(err)
	}
	runtime, err := reopened.Runtime()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(runtime, "vpn2.example.test") || !strings.Contains(runtime, "bob") || !strings.Contains(runtime, "synthetic-one") {
		t.Fatalf("saved settings were not persisted: %s", runtime)
	}

	// A new password replaces the stored one and never appears in the View.
	view, err = controller.SaveVPN(context.Background(), "vpn2.example.test", "bob", "synthetic-two")
	if err != nil {
		t.Fatalf("save with new password: %v", err)
	}
	encoded, _ = json.Marshal(view)
	if strings.Contains(string(encoded), "synthetic-two") {
		t.Fatal("view exposed the new password")
	}
	reopened, err = Load(dir, keys)
	if err != nil {
		t.Fatal(err)
	}
	runtime, _ = reopened.Runtime()
	if strings.Contains(runtime, "synthetic-one") || !strings.Contains(runtime, "synthetic-two") {
		t.Fatal("password was not replaced")
	}
}

func TestSaveVPNRejectsEmptyCredentials(t *testing.T) {
	store, _, _ := syntheticStore(t)
	controller := New(store, nil)
	if _, err := controller.SaveVPN(context.Background(), "vpn.example.test", "alice", "pw"); err == nil {
		t.Fatal("saving without a VPN line was accepted")
	} else if !strings.Contains(err.Error(), "no_vpn_line") {
		t.Fatalf("unexpected error: %v", err)
	}
	if _, err := controller.Import(context.Background(), syntheticCompanyDocument, "公司配置"); err != nil {
		t.Fatal(err)
	}
	if _, err := controller.SaveVPN(context.Background(), "vpn.example.test", "", "pw"); err == nil {
		t.Fatal("empty username accepted")
	} else if !strings.Contains(err.Error(), "invalid_credentials") {
		t.Fatalf("unexpected error: %v", err)
	}
	if _, err := controller.SaveVPN(context.Background(), "vpn example.test", "alice", "pw"); err == nil {
		t.Fatal("server with a space accepted")
	}
}

func TestSelectProfilePersistsSelection(t *testing.T) {
	store, dir, keys := syntheticStore(t)
	controller := New(store, nil)
	if _, err := controller.Import(context.Background(), syntheticCompanyDocument, "公司配置"); err != nil {
		t.Fatal(err)
	}
	view := controller.Snapshot(context.Background())
	var localID string
	for _, profile := range view.Profiles {
		if !profile.Selected {
			localID = profile.ID
		}
	}
	if localID == "" {
		t.Fatalf("expected an unselected local source: %+v", view.Profiles)
	}
	view, err := controller.SelectProfile(context.Background(), localID)
	if err != nil {
		t.Fatalf("select profile: %v", err)
	}
	for _, profile := range view.Profiles {
		if profile.Selected != (profile.ID == localID) {
			t.Fatalf("selection not applied: %+v", view.Profiles)
		}
	}
	reopened, err := Load(dir, keys)
	if err != nil {
		t.Fatal(err)
	}
	profiles, err := reopened.Profiles()
	if err != nil {
		t.Fatal(err)
	}
	for _, profile := range profiles {
		if profile.Selected && profile.ID != localID {
			t.Fatalf("selection was not persisted: %+v", profiles)
		}
	}
}

// A company document whose active scenario sends everything through the
// AnyConnect line, without saved credentials yet.
const syntheticVPNScenarioDocument = `{
  "outbounds":[{"type":"direct","tag":"direct"}],
  "route":{"final":"direct"},
  "xdial":{
    "schema_version":1,
    "adapter_lines":[{"id":"company-vpn","name":"公司 VPN","type":"vpn","enabled":true,"vpn_server":"vpn.example.test"}],
    "scenarios":[{"id":"company","name":"公司","route":{"final":"company-vpn"}}]
  }
}`

func TestConnectRequiresVPNCredentialsAndExplains(t *testing.T) {
	store, _, _ := syntheticStore(t)
	fake := &fakeService{status: Status{Instance: "inst", Revision: 1, Connection: json.RawMessage(`{"desired":false,"phase":"disconnected"}`), Ingress: "ready", IngressScope: "wintun"}}
	fake.onCall = func(op, profile string) (string, Status) { return "ok", fake.status }
	controller := New(store, fake)
	if _, err := controller.Import(context.Background(), syntheticVPNScenarioDocument, "公司配置"); err != nil {
		t.Fatal(err)
	}
	// The existing library keeps its default scenario active; the user picks
	// the imported company scenario before connecting.
	scenes, err := store.Scenarios()
	if err != nil {
		t.Fatal(err)
	}
	companyID := ""
	for _, scene := range scenes {
		if scene.ID != "default" && scene.ID != "scenario-default" && scene.Name != "默认场景" {
			companyID = scene.ID
		}
	}
	if companyID == "" {
		t.Fatalf("imported company scenario missing: %+v", scenes)
	}
	if _, err = controller.SelectScenario(context.Background(), companyID); err != nil {
		t.Fatal(err)
	}
	_, err = controller.Connect(context.Background())
	if err == nil || !strings.Contains(err.Error(), "vpn_credentials_missing") {
		t.Fatalf("connect without vpn credentials = %v, want vpn_credentials_missing", err)
	}
	for _, op := range fake.ops {
		if op == "connect" {
			t.Fatal("service connect was called although credentials are missing")
		}
	}
	if _, err = controller.SaveVPN(context.Background(), "vpn.example.test", "alice", "synthetic-pw"); err != nil {
		t.Fatal(err)
	}
	fake.ops = nil
	if _, err = controller.Connect(context.Background()); err != nil {
		t.Fatalf("connect after saving credentials: %v", err)
	}
	found := false
	for _, op := range fake.ops {
		if op == "connect" {
			found = true
		}
	}
	if !found {
		t.Fatal("connect did not reach the service after credentials were saved")
	}
}
