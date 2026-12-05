// NERO Battery modifications, GPL v2. Native macOS slider compatibility.
package powerui

import (
	"fmt"
	"slices"
)

// SystemSlider uses only the values offered by the system agent. In particular
// this path never edits powerd preferences or restarts an Apple service.
type SystemSlider struct {
	Choices []int
}

func ReadSystemSlider() (*SystemSlider, error) {
	api := nativeBridge{}
	if !api.Supported() {
		return nil, fmt.Errorf("macOS charge limit service unavailable")
	}
	values, err := api.AvailableLimits()
	if err != nil {
		return nil, err
	}
	var choices []int
	for _, value := range values {
		if value >= 50 && value <= 100 && !slices.Contains(choices, value) {
			choices = append(choices, value)
		}
	}
	if len(choices) == 0 {
		return nil, fmt.Errorf("macOS returned no supported charge limits")
	}
	slices.Sort(choices)
	return &SystemSlider{Choices: choices}, nil
}

func (s *SystemSlider) Read() (int, error) {
	target, enabled, err := (nativeBridge{}).Limit()
	if err != nil {
		return 0, err
	}
	if !enabled {
		return 100, nil
	}
	if target < 1 || target > 100 {
		return 0, fmt.Errorf("invalid system charge limit %d", target)
	}
	return target, nil
}

func (s *SystemSlider) Apply(target int) error {
	if !slices.Contains(s.Choices, target) {
		return fmt.Errorf("choose a macOS charge limit from %v", s.Choices)
	}
	if err := (nativeBridge{}).SetSliderLimit(target); err != nil {
		return err
	}
	confirmed, err := s.Read()
	if err != nil {
		return err
	}
	if confirmed != target {
		return fmt.Errorf("macOS returned %d%% after requesting %d%%", confirmed, target)
	}
	return nil
}
