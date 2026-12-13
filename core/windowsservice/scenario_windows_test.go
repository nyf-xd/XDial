//go:build windows

package windowsservice

import (
	"encoding/json"
	"testing"

	"github.com/kafeifei/xdial/core/config"
)

func scenarioProfile(t *testing.T) json.RawMessage {
	t.Helper()
	profile := config.Profile{
		ActiveScenarioID: "home",
		Lines:            []config.Line{{ID: "direct", Name: "直连", Type: config.LineTypeDirect, Enabled: true}},
		Scenarios: []config.Scenario{
			{ID: "office", Name: "办公室", DefaultLineID: "direct", MatchSSIDs: []string{"XD-Office"}},
			{ID: "home", Name: "家里", DefaultLineID: "direct", MatchSSIDs: []string{"XD-Home"}},
		},
	}
	raw, err := json.Marshal(profile)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestScenarioSelectorSSIDHitMissAndManual(t *testing.T) {
	selector, err := NewScenarioSelector(scenarioProfile(t), map[string]string{"JP": "office"}, true)
	if err != nil {
		t.Fatal(err)
	}
	hit, err := selector.Observe("XD-Office", "", ScenarioSourceInjected)
	if err != nil || !hit.Applied || hit.ScenarioID != "office" || hit.Reason != "wifi" || hit.Source != ScenarioSourceInjected {
		t.Fatalf("ssid hit = %+v %v", hit, err)
	}
	miss, err := selector.Observe("Guest", "ZZ", ScenarioSourceInjected)
	if err != nil || miss.Applied || miss.ScenarioID != "office" || miss.Reason != "unchanged" {
		t.Fatalf("ssid miss must keep the current scenario: %+v %v", miss, err)
	}
	if err = selector.SelectManual("home"); err != nil {
		t.Fatal(err)
	}
	held, err := selector.Observe("XD-Office", "JP", ScenarioSourceObserved)
	if err != nil || held.Applied || !held.Manual || held.Reason != "manual" || held.ScenarioID != "home" {
		t.Fatalf("manual choice must outrank a real condition: %+v %v", held, err)
	}
	selector.ReleaseManual()
	again, err := selector.Observe("XD-Office", "", ScenarioSourceObserved)
	if err != nil || !again.Applied || again.Source != ScenarioSourceObserved || again.Manual {
		t.Fatalf("releasing manual must not itself switch, and the next observation must: %+v %v", again, err)
	}
	parsed, err := config.ParseRuntimeProfile(selector.Profile())
	if err != nil || parsed.ActiveScenarioID != "office" {
		t.Fatalf("profile was not updated: %v %v", parsed, err)
	}
}

func TestManualCommitIsNotAnAutomaticSwitch(t *testing.T) {
	selector, err := NewScenarioSelector(scenarioProfile(t), nil, true)
	if err != nil {
		t.Fatal(err)
	}
	if err = selector.SelectManual("office"); err != nil {
		t.Fatal(err)
	}
	selected, manual := selector.Selected()
	if selected != "office" || !manual {
		t.Fatalf("manual commit was reported as automatic: %s manual=%v", selected, manual)
	}
	selector.ReleaseManual()
	selected, manual = selector.Selected()
	if selected != "office" || manual {
		t.Fatalf("releasing manual changed the selection: %s manual=%v", selected, manual)
	}
	decision, err := selector.Observe("XD-Home", "", ScenarioSourceObserved)
	if err != nil || !decision.Applied || decision.Source != ScenarioSourceObserved || decision.Reason != "wifi" {
		t.Fatalf("only a labeled condition change may switch: %+v %v", decision, err)
	}
}

func TestScenarioSelectorRejectsAnUnlabeledObservation(t *testing.T) {
	selector, err := NewScenarioSelector(scenarioProfile(t), nil, true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = selector.Observe("XD-Office", "", ""); err == nil {
		t.Fatal("an observation without a source was accepted")
	}
}
