//go:build windows

package windowsservice

import (
	"encoding/json"
	"errors"
	"strings"
	"sync"

	"github.com/kafeifei/xdial/core/config"
	"github.com/kafeifei/xdial/core/mobile"
)

// ScenarioSource distinguishes a real Wi-Fi observation from a test that
// injects the same fact. A manual CommitSwitch is neither.
type ScenarioSource string

const (
	ScenarioSourceObserved ScenarioSource = "observed"
	ScenarioSourceInjected ScenarioSource = "injected"
)

// ScenarioDecision is one automatic selection. Applied is false when the
// condition missed, automatic selection is off, or the active scenario already
// matches. Manual stays true until the next real condition change.
type ScenarioDecision struct {
	ScenarioID string         `json:"scenarioId,omitempty"`
	Reason     string         `json:"reason,omitempty"`
	Source     ScenarioSource `json:"source"`
	Applied    bool           `json:"applied"`
	Manual     bool           `json:"manual"`
}

// ScenarioSelector applies the shared SSID/region policy on Windows. It does
// not read Wi-Fi, query a region, or touch the data plane. A miss keeps the
// current scenario; a manual choice stays until the next condition change.
type ScenarioSelector struct {
	mu        sync.Mutex
	profile   json.RawMessage
	automatic bool
	manual    bool
	selected  string
	regions   map[string]string
}

func NewScenarioSelector(profile json.RawMessage, regions map[string]string, automatic bool) (*ScenarioSelector, error) {
	parsed, err := config.ParseRuntimeProfile(profile)
	if err != nil {
		return nil, err
	}
	if parsed.ActiveScenario() == nil {
		return nil, errors.New("missing selected scenario")
	}
	owned := map[string]string{}
	for code, id := range regions {
		owned[code] = id
	}
	return &ScenarioSelector{
		profile:   append(json.RawMessage(nil), profile...),
		automatic: automatic,
		selected:  parsed.ActiveScenarioID,
		regions:   owned,
	}, nil
}

// SelectManual records an explicit choice. It wins over SSID and region until
// the next condition observation, including one that selects the same scenario.
func (s *ScenarioSelector) SelectManual(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.known(id) {
		return errors.New("scenario is unavailable")
	}
	s.selected = id
	s.manual = true
	s.automatic = false
	return s.writeActive(id)
}

// Observe evaluates one network condition. source must say whether the SSID
// was read from the OS or injected by a test. A manual selection is not
// replaced until this observation changes the condition.
func (s *ScenarioSelector) Observe(ssid, country string, source ScenarioSource) (ScenarioDecision, error) {
	if source != ScenarioSourceObserved && source != ScenarioSourceInjected {
		return ScenarioDecision{}, errors.New("scenario observation source is required")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	decision := ScenarioDecision{Source: source, Manual: s.manual, ScenarioID: s.selected}
	if s.manual || !s.automatic {
		decision.Reason = "manual"
		return decision, nil
	}
	pick, err := s.pick(ssid, country)
	if err != nil {
		return ScenarioDecision{}, err
	}
	if pick == nil {
		decision.Reason = "unchanged"
		return decision, nil
	}
	decision.Reason = pick.Reason
	decision.ScenarioID = pick.ScenarioID
	if pick.ScenarioID == s.selected {
		return decision, nil
	}
	if err = s.writeActive(pick.ScenarioID); err != nil {
		return ScenarioDecision{}, err
	}
	s.selected = pick.ScenarioID
	decision.Applied = true
	return decision, nil
}

// ReleaseManual lets the next observation select again. It does not itself
// switch, so a manual commit cannot be reported as an automatic switch.
func (s *ScenarioSelector) ReleaseManual() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.manual = false
	s.automatic = true
}

func (s *ScenarioSelector) Profile() json.RawMessage {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append(json.RawMessage(nil), s.profile...)
}

// Selected reports the scenario a manual commit would install. It does not
// record an automatic switch.
func (s *ScenarioSelector) Selected() (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.selected, s.manual
}

func (s *ScenarioSelector) pick(ssid, country string) (*struct {
	ScenarioID string `json:"scenario_id"`
	Reason     string `json:"reason"`
}, error) {
	scenarios, err := json.Marshal(s.scenarios())
	if err != nil {
		return nil, err
	}
	regions, err := json.Marshal(s.regions)
	if err != nil {
		return nil, err
	}
	raw, err := mobile.PickScenario(string(scenarios), string(regions), strings.TrimSpace(ssid), country)
	if err != nil {
		return nil, err
	}
	if raw == "null" || raw == "" {
		return nil, nil
	}
	var pick struct {
		ScenarioID string `json:"scenario_id"`
		Reason     string `json:"reason"`
	}
	if err = json.Unmarshal([]byte(raw), &pick); err != nil || pick.ScenarioID == "" {
		return nil, errors.New("invalid scenario pick")
	}
	if !s.known(pick.ScenarioID) {
		return nil, nil
	}
	return &pick, nil
}

func (s *ScenarioSelector) scenarios() []config.Scenario {
	parsed, err := config.ParseRuntimeProfile(s.profile)
	if err != nil {
		return nil
	}
	return parsed.Scenarios
}

func (s *ScenarioSelector) known(id string) bool {
	for _, scenario := range s.scenarios() {
		if scenario.ID == id {
			return true
		}
	}
	return false
}

func (s *ScenarioSelector) writeActive(id string) error {
	var document map[string]json.RawMessage
	if err := json.Unmarshal(s.profile, &document); err != nil {
		return err
	}
	encoded, err := json.Marshal(id)
	if err != nil {
		return err
	}
	document["active_scenario_id"] = encoded
	next, err := json.Marshal(document)
	if err != nil {
		return err
	}
	if _, err = config.ParseRuntimeProfile(next); err != nil {
		return err
	}
	s.profile = next
	return nil
}
