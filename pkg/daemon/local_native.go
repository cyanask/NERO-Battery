// NERO Battery modifications, GPL v2.
package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/charlie0129/batt/pkg/compatibility"
	"github.com/charlie0129/batt/pkg/config"
	"github.com/charlie0129/batt/pkg/localipc"
	"github.com/charlie0129/batt/pkg/localxpc"
	"github.com/charlie0129/batt/pkg/powerinfo"
	"github.com/charlie0129/batt/pkg/powerui"
	"github.com/charlie0129/batt/pkg/smc"
)

// A mode is admitted only when its actual interfaces can be read.
func LocalChargeBackend(chip *smc.AppleSMC) (compatibility.ChargeControlMode, *powerui.SystemSlider, error) {
	mode := chip.ChargeControlMode()
	if mode == compatibility.ChargeControlLegacy && chip.IsAdapterControlCapable() {
		return mode, nil, nil
	}
	slider, err := powerui.ReadSystemSlider()
	if err == nil {
		_, err = slider.Read()
	}
	if err != nil {
		return compatibility.ChargeControlUnsupported, nil, err
	}
	return compatibility.ChargeControlNative, slider, nil
}

func (s *localService) canSchedule(rule localSchedule) bool {
	if s.nativeSlider == nil {
		return true
	}
	switch rule.Action {
	case "power-low", "power-automatic":
		return true
	case "limit":
		return slices.Contains(s.nativeSlider.Choices, rule.Limit)
	default:
		return false
	}
}

// System Settings owns this target across exit, sleep and reboot. This mode
// never enters the legacy SMC maintenance loop, including during shutdown.
func runSystemSlider(ctx context.Context, policy *localipc.Policy, chip *smc.AppleSMC, slider *powerui.SystemSlider) error {
	var gate sync.Mutex
	stopped := false
	cfg, err := config.NewFile(filepath.Join(LocalStateDir, "control.json"))
	if err != nil {
		return err
	}
	service, err := newLocalService(New(cfg, darwinSystem(chip)), LocalStateDir)
	if err != nil {
		return err
	}
	service.nativeSlider = slider
	service.refreshRules(time.Now())
	routes := service.routes(http.NotFoundHandler())
	history := service.history
	snapshot := func(record bool) (map[string]any, error) {
		obs, err := powerinfo.ReadObservation()
		if err != nil {
			return nil, err
		}
		limit, err := slider.Read()
		if err != nil {
			return nil, err
		}
		temp, sensor := readLocalBatteryTemperature(chip)
		if record {
			history.record(time.Now(), obs, temp, limit)
		}
		preferences := service.preferences
		preferences.Schedules = append([]localSchedule{}, preferences.Schedules...)
		for i, rule := range preferences.Schedules {
			preferences.Schedules[i].NextRun = service.nextRules[rule.ID]
			if rule.Enabled && !service.canSchedule(rule) {
				preferences.Schedules[i].Result = "本机不支持此操作，定时已暂停"
			}
		}
		return map[string]any{
			"preferences": preferences, "energy": service.energy, "power_mode": service.mode,
			"control_mode": "native", "limit": limit, "native_limits": slider.Choices,
			"observation": obs, "plugged_in": obs.Battery.ExternalConnected,
			"history_at": history.LastAt, "history_error": history.LastError,
			"safety": map[string]any{"temperature_c": temp, "sensor": sensor, "system_pressure": powerinfo.SystemThermalState(), "reason": "电池保护由 macOS 管理"},
		}, nil
	}
	reply := func(v any, err error) (int, []byte) {
		if err == nil {
			var b []byte
			b, err = json.Marshal(v)
			if err == nil {
				return http.StatusOK, b
			}
		}
		return http.StatusServiceUnavailable, []byte(err.Error())
	}
	stop, err := localxpc.Listen(policy, func(command string, payload []byte) (int, []byte) {
		gate.Lock()
		defer gate.Unlock()
		if stopped {
			return http.StatusServiceUnavailable, []byte("service stopping")
		}
		switch command {
		case "status":
			return reply(snapshot(false))
		case "limit":
			var target int
			if err := json.Unmarshal(payload, &target); err != nil {
				return http.StatusBadRequest, []byte("invalid charge limit")
			}
			return reply("macOS charge limit saved", slider.Apply(target))
		case "history-1h", "history-24h", "history-7d", "history-30d", "energy", "power-set", "power-get", "schedules":
			method, path, _ := localxpc.Endpoint(command)
			req, err := http.NewRequest(method, "http://in-process"+path, bytes.NewReader(payload))
			if err != nil {
				return http.StatusBadRequest, []byte("invalid request")
			}
			w := &localActionResult{}
			routes.ServeHTTP(w, req)
			return w.code, w.body.Bytes()
		default:
			return http.StatusConflict, []byte("unavailable in macOS charge limit mode")
		}
	})
	if err != nil {
		return err
	}
	defer func() { gate.Lock(); stopped = true; gate.Unlock(); stop() }()
	tick := time.NewTicker(30 * time.Second)
	defer tick.Stop()
	for {
		gate.Lock()
		now := time.Now()
		service.checkClock(now)
		service.runRules(now)
		_, sampleErr := snapshot(true)
		if sampleErr != nil {
			history.LastError = sampleErr.Error()
		}
		gate.Unlock()
		select {
		case <-ctx.Done():
			return nil
		case <-tick.C:
		}
	}
}
