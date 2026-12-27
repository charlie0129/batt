package main

import (
	"encoding/json"
	"math"
	"time"

	"github.com/spf13/cobra"

	"github.com/charlie0129/batt/pkg/calibration"
	"github.com/charlie0129/batt/pkg/client"
	"github.com/charlie0129/batt/pkg/compatibility"
	"github.com/charlie0129/batt/pkg/config"
	"github.com/charlie0129/batt/pkg/powerinfo"
)

type statusJSON struct {
	Charging      statusChargingJSON `json:"charging"`
	Battery       statusBatteryJSON  `json:"battery"`
	Configuration statusConfigJSON   `json:"configuration"`
	// Calibration is omitted when telemetry data is unavailable (e.g. API error).
	Calibration   *statusCalibrationJSON     `json:"calibration,omitempty"`
	Compatibility compatibility.Capabilities `json:"compatibility"`
}

type statusChargingJSON struct {
	AllowCharging          *bool `json:"allowCharging,omitempty"`
	UseAdapter             *bool `json:"useAdapter,omitempty"`
	PluggedIn              bool  `json:"pluggedIn"`
	ChargingToFullOverride *bool `json:"chargingToFullOverride,omitempty"`
	ChargeLimitPending     *bool `json:"chargeLimitPending,omitempty"`
}

type statusBatteryJSON struct {
	HardwareCharge       bool    `json:"hardwareCharge"`
	CurrentChargePercent int     `json:"currentChargePercent"`
	State                string  `json:"state"`
	TimeToLimitMinutes   *int    `json:"timeToLimitMinutes"`
	FullCapacityMah      int     `json:"fullCapacityMah"`
	CycleCount           *int    `json:"cycleCount,omitempty"`
	ChargeRateWatts      float64 `json:"chargeRateWatts"`
	VoltageVolts         float64 `json:"voltageVolts"`
}

type statusConfigJSON struct {
	Enabled                      bool                 `json:"enabled"`
	UpperLimitPercent            int                  `json:"upperLimitPercent"`
	LowerLimitPercent            int                  `json:"lowerLimitPercent"`
	HardwarePercentage           bool                 `json:"hardwarePercentage"`
	PreventIdleSleep             bool                 `json:"preventIdleSleep"`
	DisableChargingPreSleep      bool                 `json:"disableChargingPreSleep"`
	PreventSystemSleep           bool                 `json:"preventSystemSleep"`
	PreventSleepOnAdapterDisable *bool                `json:"preventSleepOnAdapterDisable,omitempty"`
	AllowNonRootAccess           bool                 `json:"allowNonRootAccess"`
	ControlMagSafeLed            statusMagSafeLedJSON `json:"controlMagSafeLed"`
	// ChargeOnceTargetPercent is null when no one-time charge is running.
	ChargeOnceTargetPercent *int                  `json:"chargeOnceTargetPercent"`
	NoDrain                 *client.NoDrainStatus `json:"noDrain,omitempty"`
}

type statusMagSafeLedJSON struct {
	Enabled bool   `json:"enabled"`
	Mode    string `json:"mode"`
}

type statusCalibrationJSON struct {
	Phase     string                     `json:"phase"`
	StartedAt *time.Time                 `json:"startedAt"`
	Paused    bool                       `json:"paused"`
	CanPause  bool                       `json:"canPause"`
	CanCancel bool                       `json:"canCancel"`
	Message   string                     `json:"message"`
	Schedule  statusCalibrationSchedJSON `json:"schedule"`
}

type statusCalibrationSchedJSON struct {
	Enabled     bool       `json:"enabled"`
	Cron        string     `json:"cron"`
	ScheduledAt *time.Time `json:"scheduledAt"`
}

// batteryStateString returns a camelCase string for the battery state.
func batteryStateString(state powerinfo.BatteryState, chargeRate int) string {
	switch state {
	case powerinfo.Charging:
		return "charging"
	case powerinfo.Discharging:
		if chargeRate != 0 {
			return "discharging"
		}
		return "notCharging"
	case powerinfo.Full:
		return "full"
	default:
		return "notCharging"
	}
}

func printStatusJSON(cmd *cobra.Command, data *statusData, cfg *config.File) error {
	mode := cfg.ControlMagSafeLED()
	upperLimit := cfg.UpperLimit()
	enabled := upperLimit < 100

	// When batt is disabled (limit=100%), lower limit equals upper limit
	// because the battery is always allowed to charge freely.
	lowerLimit := cfg.LowerLimit()
	if !enabled {
		lowerLimit = upperLimit
	}

	var chargeOnceTarget *int
	if target := cfg.ChargeOnceTarget(); target > 0 {
		chargeOnceTarget = &target
	}

	var allowCharging *bool
	if data.capabilities.ChargeControlMode == compatibility.ChargeControlLegacy {
		allowCharging = &data.charging
	}
	var useAdapter *bool
	if data.capabilities.AdapterControl {
		useAdapter = &data.adapter
	}

	var preventSleepOnAdapterDisable *bool
	if data.capabilities.Supports(compatibility.FeatureAdapterSleepPolicy) {
		val := cfg.PreventSleepOnAdapterDisable()
		preventSleepOnAdapterDisable = &val
	}

	out := statusJSON{
		Charging: statusChargingJSON{
			AllowCharging:          allowCharging,
			UseAdapter:             useAdapter,
			PluggedIn:              data.pluggedIn,
			ChargingToFullOverride: data.batteryInfo.ChargingToFullOverride,
			ChargeLimitPending:     data.batteryInfo.ChargeLimitPending,
		},
		Battery: statusBatteryJSON{
			CurrentChargePercent: data.currentCharge,
			HardwareCharge:       data.hardwareCharge,
			State:                batteryStateString(data.batteryInfo.State, data.batteryInfo.ChargeRate),
			TimeToLimitMinutes:   computeTimeToLimit(data, cfg),
			FullCapacityMah:      data.batteryInfo.DesignCapacity,
			CycleCount:           data.cycleCount,
			ChargeRateWatts:      math.Round(float64(data.batteryInfo.ChargeRate)/1e3*10) / 10,
			VoltageVolts:         math.Round(data.batteryInfo.DesignVoltage*100) / 100,
		},
		Configuration: statusConfigJSON{
			Enabled:                      enabled,
			UpperLimitPercent:            upperLimit,
			LowerLimitPercent:            lowerLimit,
			HardwarePercentage:           cfg.HardwarePercentage(),
			PreventIdleSleep:             cfg.PreventIdleSleep(),
			DisableChargingPreSleep:      cfg.DisableChargingPreSleep(),
			PreventSystemSleep:           cfg.PreventSystemSleep(),
			PreventSleepOnAdapterDisable: preventSleepOnAdapterDisable,
			AllowNonRootAccess:           cfg.AllowNonRootAccess(),
			ControlMagSafeLed: statusMagSafeLedJSON{
				Enabled: mode != config.ControlMagSafeModeDisabled,
				Mode:    string(mode),
			},
			ChargeOnceTargetPercent: chargeOnceTarget,
			NoDrain:                 data.noDrain,
		},
		Compatibility: data.capabilities,
	}

	if cal := data.calibration; cal != nil {
		var startedAt *time.Time
		if cal.Phase != calibration.PhaseIdle && !cal.StartedAt.IsZero() {
			startedAt = &cal.StartedAt
		}

		cron := cfg.Cron()
		sched := statusCalibrationSchedJSON{
			Enabled: cron != "",
			Cron:    cron,
		}
		if cron != "" && !cal.ScheduledAt.IsZero() {
			sched.ScheduledAt = &cal.ScheduledAt
		}

		out.Calibration = &statusCalibrationJSON{
			Phase:     string(cal.Phase),
			StartedAt: startedAt,
			Paused:    cal.Paused,
			CanPause:  cal.CanPause,
			CanCancel: cal.CanCancel,
			Message:   cal.Message,
			Schedule:  sched,
		}
	}

	enc := json.NewEncoder(cmd.OutOrStdout())
	enc.SetIndent("", "  ")
	return enc.Encode(out)
}
