package main

import (
	"fmt"
	"time"

	"github.com/fatih/color"
	"github.com/spf13/cobra"

	"github.com/charlie0129/batt/pkg/calibration"
	"github.com/charlie0129/batt/pkg/client"
	"github.com/charlie0129/batt/pkg/compatibility"
	"github.com/charlie0129/batt/pkg/config"
	"github.com/charlie0129/batt/pkg/powerinfo"
)

type statusData struct {
	charging       bool
	pluggedIn      bool
	adapter        bool
	currentCharge  int
	hardwareCharge bool
	batteryInfo    *powerinfo.Battery
	cycleCount     *int
	calibration    *calibration.Status
	config         *config.RawFileConfig
	capabilities   compatibility.Capabilities
	noDrain        *client.NoDrainStatus
}

// chargeTarget returns the percentage batt is charging the battery towards. A
// running one-time charge overrides the configured limit until it ends. The
// second result is false when batt steers nothing: no limit and no one-time
// charge.
func chargeTarget(cfg *config.File) (int, bool) {
	if target := cfg.ChargeOnceTarget(); target > 0 {
		return target, true
	}
	limit := cfg.UpperLimit()
	return limit, limit < 100
}

// computeTimeToLimit calculates the estimated minutes until the charge target
// is reached. Returns nil when not applicable (not charging, no target, charge
// already at/above the target, or result is zero).
func computeTimeToLimit(data *statusData, cfg *config.File) *int {
	if data.batteryInfo.FullChargeOverrideActive() {
		return nil
	}
	target, ok := chargeTarget(cfg)
	if !ok || data.batteryInfo.State != powerinfo.Charging || data.currentCharge >= target {
		return nil
	}

	// Work in mAh directly (no Wh conversions)
	maxCapacitymAh := float64(data.batteryInfo.MaxCapacity)
	targetCapacitymAh := float64(target) / 100.0 * maxCapacitymAh
	currentCapacitymAh := float64(data.currentCharge) / 100.0 * maxCapacitymAh
	capacityToChargemAh := targetCapacitymAh - currentCapacitymAh

	// Convert charge rate (mW) to mA using V: mA = mW / V
	var chargeRatemA float64
	if data.batteryInfo.DesignVoltage > 0 {
		chargeRatemA = float64(data.batteryInfo.ChargeRate) / data.batteryInfo.DesignVoltage
	}

	if chargeRatemA <= 0 || capacityToChargemAh <= 0 {
		return nil
	}

	timeToLimitHours := capacityToChargemAh / chargeRatemA
	minutes := int(timeToLimitHours * 60)
	if minutes <= 0 {
		return nil
	}

	return &minutes
}

// chargingNarration explains the legacy "Allow charging" line. It returns an
// empty string when there is nothing to add.
func chargingNarration(data *statusData, cfg *config.File) string {
	if data.charging {
		if !data.pluggedIn {
			return "Your Mac will charge, but you are not plugged in yet."
		}
		return "Your Mac will charge."
	}

	if cfg.UpperLimit() >= 100 {
		return ""
	}

	// A one-time charge ignores the lower limit until it reaches its target, so
	// the hysteresis explanation below would contradict what batt is doing.
	if target := cfg.ChargeOnceTarget(); target > 0 {
		if data.capabilities.AdapterControl && data.pluggedIn && !data.adapter {
			return fmt.Sprintf("Your Mac will not charge to its %d%% one-time target, because adapter is disabled.", target)
		}
		return fmt.Sprintf("Your Mac will charge to %d%% once, starting with the next refresh.", target)
	}

	sentence := "Your Mac will not charge"
	low := cfg.LowerLimit()
	switch {
	case data.currentCharge >= cfg.UpperLimit():
		sentence += ", because your current charge is above the limit."
	case data.currentCharge >= low:
		sentence += ", because your current charge is above the lower limit. Charging will be allowed after current charge drops below the lower limit."
	}
	if data.capabilities.AdapterControl && data.pluggedIn && data.currentCharge < low && !data.adapter {
		sentence += ", because adapter is disabled."
	}
	return sentence
}

// fetchStatusData gathers all data required for the status command from the daemon.
func fetchStatusData() (*statusData, error) {
	capabilities := compatibility.Permissive()
	if detected, err := apiClient.GetCompatibility(); err == nil {
		capabilities = *detected
	}

	pluggedIn, err := apiClient.GetPluggedIn()
	if err != nil {
		return nil, fmt.Errorf("failed to check if you are plugged in: %w", err)
	}

	bat, err := apiClient.GetBatteryInfo()
	if err != nil {
		return nil, fmt.Errorf("failed to get battery info: %w", err)
	}

	conf, err := apiClient.GetConfig()
	if err != nil {
		return nil, fmt.Errorf("failed to get config: %w", err)
	}
	var currentCharge int
	var hardware bool
	if conf.HardwarePercentage != nil && *conf.HardwarePercentage {
		currentCharge, hardware, err = apiClient.GetCurrentChargeWithSource()
	} else {
		currentCharge, err = apiClient.GetCurrentCharge()
	}
	if err != nil {
		return nil, fmt.Errorf("failed to get current charge: %w", err)
	}
	// Older daemons do not have this endpoint. Their status remains usable.
	noDrain, _ := apiClient.GetNoDrain()

	charging := false
	if capabilities.ChargeControlMode == compatibility.ChargeControlLegacy {
		charging, err = apiClient.GetCharging()
		if err != nil {
			return nil, fmt.Errorf("failed to get charging status: %w", err)
		}
	}

	adapter := false
	if capabilities.AdapterControl {
		adapter, err = apiClient.GetAdapter()
		if err != nil {
			return nil, fmt.Errorf("failed to get power adapter status: %w", err)
		}
	}

	data := &statusData{
		charging:       charging,
		pluggedIn:      pluggedIn,
		adapter:        adapter,
		currentCharge:  currentCharge,
		hardwareCharge: hardware,
		batteryInfo:    bat,
		config:         conf,
		capabilities:   capabilities,
		noDrain:        noDrain,
	}
	if tr, err := apiClient.GetTelemetry(true, capabilities.Calibration); err == nil {
		if tr.Power != nil {
			data.cycleCount = &tr.Power.Battery.CycleCount
		}
		data.calibration = tr.Calibration
	}
	return data, nil
}

//nolint:gocyclo
func NewStatusCommand() *cobra.Command {
	var jsonOutput bool

	cmd := &cobra.Command{
		Use:     "status",
		Aliases: []string{"st"},
		GroupID: gBasic,
		Short:   "Get the current status of batt",
		Long:    `Get batt status, battery info, and configuration.`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			// Get various info first.
			data, err := fetchStatusData()
			if err != nil {
				return err
			}

			cfg := config.NewFileFromConfig(data.config, "")

			if jsonOutput {
				return printStatusJSON(cmd, data, cfg)
			}

			// Charging status.
			cmd.Println(bold("Charging status:"))

			switch data.capabilities.ChargeControlMode {
			case compatibility.ChargeControlFirmware:
				cmd.Println("  Control mode: " + bold("firmware-managed"))
				cmd.Println("  Charge limit active: " + bool2Text(cfg.UpperLimit() < 100))
				cmd.Println("    The firmware decides when to charge and can continue enforcing the limit during sleep.")
			case compatibility.ChargeControlNative:
				cmd.Println("  Control mode: " + bold("native macOS charge limit"))
				if data.capabilities.NativeExactTargets {
					cmd.Println("  Charge limit configured: " + bool2Text(cfg.UpperLimit() < 100))
					cmd.Println("    The battery can take a minute or more to respond to a new target.")
					cmd.Println("    macOS decides when to charge and retains the target during sleep.")
				} else {
					cmd.Println("  Charge limit active: " + bool2Text(cfg.UpperLimit() < 100 && !data.batteryInfo.FullChargeOverrideActive()))
					cmd.Println("    batt sets the limit built into macOS (System Settings -> Battery -> Charge Limit). macOS decides when to charge and retains the limit during sleep.")
				}
				if cfg.UpperLimit() < 100 && data.batteryInfo.FullChargeOverrideActive() {
					notice := powerinfo.FullChargeOverrideNotice
					if data.batteryInfo.FullChargeOverrideAtFull(data.currentCharge) {
						notice = powerinfo.FullChargeOverrideAtFullNotice
					}
					cmd.Println("  Notice: " + notice)
				} else if cfg.UpperLimit() < 100 && data.batteryInfo.ChargeLimitPendingActive() {
					cmd.Println("  Notice: " + powerinfo.ChargeLimitPendingNotice)
				}
			case compatibility.ChargeControlAdapter:
				cmd.Println("  Control mode: " + bold("adapter (wall power)"))
				cmd.Println("  Charge limit active: " + bool2Text(cfg.UpperLimit() < 100))
				cmd.Println("    batt holds the limit by cutting wall power at the upper limit and restoring it at the lower limit, so any limit works, including below 80%. See the battery state below for whether it is currently charging. The limit is only enforced while batt is awake; it is disabled just before sleep to avoid overcharging.")
			case compatibility.ChargeControlUnsupported:
				cmd.Println("  Control mode: " + bold("unsupported"))
			default:
				additionalMsg := " (refreshes can take up to 2 minutes)"
				cmd.Println("  Allow charging: " + bool2Text(data.charging) + additionalMsg)
				if narration := chargingNarration(data, cfg); narration != "" {
					cmd.Println("    " + narration)
				}
			}

			if data.capabilities.AdapterControl {
				cmd.Println("  Use power adapter: " + bool2Text(data.adapter))
				if until := cfg.AdapterDisableUntil(); !until.IsZero() {
					cmd.Printf("  Re-enabling power adapter: %s\n", bold("in %s (%s)", formatRestoreDelay(time.Until(until)), until.Local().Format(time.DateTime)))
				}
			}

			cmd.Println()

			// Battery Info.
			cmd.Println(bold("Battery status:"))

			label := "Current charge"
			if data.hardwareCharge {
				label += " (hardware percentage)"
			}
			cmd.Printf("  %s: %s\n", label, bold("%d%%", data.currentCharge))

			if ttl := computeTimeToLimit(data, cfg); ttl != nil {
				target, _ := chargeTarget(cfg)
				label := "Time to limit"
				if cfg.ChargeOnceTarget() > 0 {
					label = "Time to one-time target"
				}
				cmd.Printf("  %s (%d%%): %s\n", label, target, bold("~%d minutes", *ttl))
			}

			var displayState string
			switch data.batteryInfo.State {
			case powerinfo.Charging:
				displayState = color.GreenString("charging")
			case powerinfo.Discharging:
				if data.batteryInfo.ChargeRate != 0 {
					displayState = color.RedString("discharging")
				} else {
					displayState = "not charging"
				}
			case powerinfo.Full:
				displayState = "full"
			default:
				displayState = "not charging"
			}
			cmd.Printf("  State: %s\n", bold("%s", displayState))
			batteryHealth := 0.0
			if data.batteryInfo.DesignCapacity > 0 {
				batteryHealth = float64(data.batteryInfo.MaxCapacity) / float64(data.batteryInfo.DesignCapacity) * 100
			}
			cmd.Printf("  Full capacity: %s / %d mAh (%d%%)\n",
				bold("%d mAh", data.batteryInfo.MaxCapacity),
				data.batteryInfo.DesignCapacity,
				int(batteryHealth),
			)
			if data.cycleCount != nil {
				cmd.Printf("  Cycle count: %s\n", bold("%d", *data.cycleCount))
			}
			// Show charge rate in Watts with sign (+ charging, - discharging) and bright color (bold)
			watts := float64(data.batteryInfo.ChargeRate) / 1e3
			var rateStr string
			switch {
			case watts > 0:
				rateStr = color.New(color.Bold, color.FgGreen).Sprintf("%+.1f W", watts)
			case watts < 0:
				rateStr = color.New(color.Bold, color.FgRed).Sprintf("%+.1f W", watts)
			default:
				rateStr = bold("%+.1f W", watts)
			}
			cmd.Printf("  Charge rate: %s\n", rateStr)
			cmd.Printf("  Voltage: %s\n", bold("%.2f V", data.batteryInfo.DesignVoltage))

			cmd.Println()

			// Config.
			cmd.Println(bold("Battery configuration:"))
			if cfg.UpperLimit() < 100 {
				cmd.Printf("  Upper limit: %s\n", bold("%d%%", cfg.UpperLimit()))
				if data.capabilities.Supports(compatibility.FeatureLowerLimit) {
					cmd.Printf("  Lower limit: %s\n", bold("%d%%", cfg.LowerLimit()))
				}
			} else {
				cmd.Printf("  Charge limit: %s\n", bold("100%% (batt disabled)"))
				if until := cfg.DisableUntil(); !until.IsZero() {
					cmd.Printf("  Restoring %d%% limit: %s\n", cfg.PreDisableLimit(), bold("in %s (%s)", formatRestoreDelay(time.Until(until)), until.Local().Format(time.DateTime)))
				}
			}
			if target := cfg.ChargeOnceTarget(); target > 0 {
				cmd.Printf("  One-time charge: %s\n", bold("to %d%% (now %d%%)", target, data.currentCharge))
			}
			if data.capabilities.Supports(compatibility.FeatureHardwarePercentage) {
				cmd.Printf("  Hardware percentage: %s\n", bool2Text(cfg.HardwarePercentage()))
			}
			if data.capabilities.SleepHooks {
				cmd.Printf("  Prevent idle-sleep when charging: %s\n", bool2Text(cfg.PreventIdleSleep()))
				cmd.Printf("  Disable charging before sleep if charge limit is enabled: %s\n", bool2Text(cfg.DisableChargingPreSleep()))
				cmd.Printf("  Prevent system-sleep when charging: %s\n", bool2Text(cfg.PreventSystemSleep()))
			} else {
				cmd.Println("  Legacy sleep controls: " + bold("unsupported/not required"))
			}
			if data.capabilities.Supports(compatibility.FeatureAdapterSleepPolicy) {
				cmd.Printf("  Prevent sleep while adapter is disabled: %s\n", bool2Text(cfg.PreventSleepOnAdapterDisable()))
			}
			cmd.Printf("  Allow non-root users to access the daemon: %s\n", bool2Text(cfg.AllowNonRootAccess()))
			if data.noDrain != nil && data.capabilities.NativeExactTargets {
				label := "disabled"
				switch data.noDrain.Phase {
				case "active":
					label = "active (wall power above the limit)"
				case "waiting":
					label = "waiting for other apps' sleep prevention"
				case "error":
					label = "unavailable; regular native limit restored"
				case "off":
					if data.noDrain.Enabled {
						label = "enabled"
					}
				}
				cmd.Printf("  No-drain (powerd): %s\n", bold("%s", label))
				if data.noDrain.Message != "" && data.noDrain.Phase != "active" {
					cmd.Printf("    %s\n", data.noDrain.Message)
				}
			}

			if data.capabilities.MagSafeLED {
				mode := cfg.ControlMagSafeLED()
				enabled := mode != config.ControlMagSafeModeDisabled
				ledStatus := bool2Text(enabled)
				if mode == config.ControlMagSafeModeAlwaysOff {
					ledStatus += " (" + bold("always off") + ")"
				}
				cmd.Printf("  Control MagSafe LED: %s\n", ledStatus)
			} else {
				cmd.Println("  Control MagSafe LED: " + bold("unsupported"))
			}

			cmd.Println()
			cmd.Println(bold("Hardware compatibility:"))
			cmd.Printf("  Charge control mode: %s\n", bold("%s", data.capabilities.ChargeControlMode))
			if limits := data.capabilities.SupportedLimits; len(limits) > 0 && !data.capabilities.NativeExactTargets {
				cmd.Printf("  Supported charge limits: %s\n", bold("%s", compatibility.FormatLimits(limits)))
			}
			cmd.Printf("  Sleep hooks: %s\n", bool2Text(data.capabilities.SleepHooks))
			cmd.Printf("  MagSafe LED control: %s\n", bool2Text(data.capabilities.MagSafeLED))
			cmd.Printf("  Power adapter control: %s\n", bool2Text(data.capabilities.AdapterControl))
			cmd.Printf("  Auto calibration: %s\n", bool2Text(data.capabilities.Calibration))

			cmd.Println()

			if cal := data.calibration; cal != nil {
				cmd.Println(bold("Calibration status:"))
				cmd.Printf("  Phase: %s\n", bold("%s", string(cal.Phase)))
				if cal.Phase != calibration.PhaseIdle {
					cmd.Printf("  Start: %s\n", bold("%s", cal.StartedAt.Format(time.DateTime)))
				}

				cron := cfg.Cron()
				if cron == "" {
					cmd.Printf("  Schedule: %s\n", bold("disabled"))
				} else {
					cmd.Printf("  Schedule: %s (%s)\n", bold("%s", cal.ScheduledAt.Format(time.DateTime)), cfg.Cron())
				}
			}

			return nil
		},
	}

	cmd.Flags().BoolVar(&jsonOutput, "json", false, "Output status in JSON format")

	return cmd
}

func bool2Text(b bool) string {
	if b {
		return color.New(color.Bold, color.FgGreen).Sprint("✔")
	}
	return color.New(color.Bold, color.FgRed).Sprint("✘")
}

func bold(format string, a ...interface{}) string {
	return color.New(color.Bold).Sprintf(format, a...)
}
