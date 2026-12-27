package daemon

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestHardwarePercentageLoop(t *testing.T) {
	for _, tt := range []struct {
		name         string
		raw, smc     int
		err          error
		wantCharging bool
	}{
		{"below lower limit", 70, 90, nil, true},
		{"above upper limit", 81, 70, nil, false},
		{"missing capacities", 0, 90, nil, false},
		{"snapshot error", 81, 70, errors.New("unavailable"), true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newFixture(t, firmwareLegacy, withCharge(tt.smc), withCharging(!tt.wantCharging))
			f.conf.SetHardwarePercentage(true)
			if tt.raw != 0 {
				f.battery.snapshot = BatterySnapshot{CurrentCapacity: tt.raw, MaxCapacity: 100}
			}
			f.battery.err = tt.err
			f.d.maintainLoopForced()
			if got := f.smc.chargingEnabled(t); got != tt.wantCharging {
				t.Fatalf("charging = %t, want %t", got, tt.wantCharging)
			}
		})
	}
}

func TestHardwarePercentageAPI(t *testing.T) {
	f := newFixture(t, firmwareLegacy, withFileConfig(), withCharge(90), withCharging(false))
	f.battery.snapshot = BatterySnapshot{CurrentCapacity: 70, MaxCapacity: 100}
	f.mustServe("PUT", "/hardware-percentage", "true", http.StatusCreated)
	if !f.reloadFile().HardwarePercentage() || !f.smc.chargingEnabled(t) {
		t.Fatal("setting was not persisted and applied immediately")
	}
	r := f.mustServe("GET", "/config", "", http.StatusOK)
	var cfg struct{ HardwarePercentage bool }
	if err := json.Unmarshal(r.Body.Bytes(), &cfg); err != nil || !cfg.HardwarePercentage {
		t.Fatalf("config: %s", r.Body)
	}
	r = f.mustServe("GET", "/current-charge", "", http.StatusOK)
	if strings.TrimSpace(r.Body.String()) != "70" {
		t.Fatalf("charge = %s", r.Body)
	}
	r = f.mustServe("GET", "/current-charge?source=false", "", http.StatusOK)
	if strings.TrimSpace(r.Body.String()) != "70" {
		t.Fatalf("charge with source=false = %s", r.Body)
	}
	r = f.mustServe("GET", "/current-charge?source=1", "", http.StatusOK)
	var boolReading struct {
		Charge   int
		Hardware bool
	}
	if err := json.Unmarshal(r.Body.Bytes(), &boolReading); err != nil || !boolReading.Hardware || boolReading.Charge != 70 {
		t.Fatalf("reading with source=1: %s", r.Body)
	}
	for _, hardware := range []bool{true, false} {
		if !hardware {
			f.battery.snapshot = BatterySnapshot{}
		}
		r = f.mustServe("GET", "/current-charge?source=true", "", http.StatusOK)
		var reading struct {
			Charge   int
			Hardware bool
		}
		if err := json.Unmarshal(r.Body.Bytes(), &reading); err != nil || reading.Hardware != hardware || (!hardware && reading.Charge != 90) {
			t.Fatalf("reading: %s", r.Body)
		}
	}
	f.mustServe("PUT", "/hardware-percentage", "false", http.StatusCreated)
	if f.reloadFile().HardwarePercentage() {
		t.Fatal("disable did not persist")
	}
}

func TestHardwarePercentageRejected(t *testing.T) {
	for _, fw := range []firmware{firmwareManaged, firmwareGated, firmwareLegacy} {
		t.Run(fw.name, func(t *testing.T) {
			f := newFixture(t, fw, withNative(exactNative()))
			if fw.name != firmwareLegacy.name {
				f.battery.snapshot = BatterySnapshot{CurrentCapacity: 70, MaxCapacity: 100}
			}
			f.mustServe("PUT", "/hardware-percentage", "true", http.StatusConflict)
			if f.conf.HardwarePercentage() {
				t.Fatal("enabled despite conflict")
			}
			if fw.name != firmwareLegacy.name {
				f.conf.SetHardwarePercentage(true)
				f.d.disableUnsupportedConfiguredFeatures()
				if f.conf.HardwarePercentage() {
					t.Fatal("unsupported setting survived mode change")
				}
			}
		})
	}
}

func TestHardwarePercentageSaveFailure(t *testing.T) {
	f := newFixture(t, firmwareLegacy)
	f.battery.snapshot = BatterySnapshot{CurrentCapacity: 70, MaxCapacity: 100}
	f.mem.failSave(errors.New("disk full"))
	f.mustServe("PUT", "/hardware-percentage", "true", http.StatusInternalServerError)
	if f.conf.HardwarePercentage() {
		t.Fatal("failed save changed setting")
	}
}

func TestHardwarePercentageFullyChargedBelowLimit(t *testing.T) {
	// With hardwarePercentage enabled and a high limit such as 98%, a battery
	// that finishes charging at 4994/5156 mAh (97%) with FullyCharged=true
	// must stop charging, allow idle sleep, and complete a one-time charge.
	f := newFixture(t, firmwareLegacy, withCharge(100), withCharging(true))
	f.mem.SetUpperLimit(98)
	f.mem.SetLowerLimit(96)
	f.mem.SetHardwarePercentage(true)
	f.mem.SetPreventIdleSleep(true)
	f.d.lastWakeTime = time.Now().Add(-time.Hour)
	f.settleLoop()

	// Not yet fully charged at 97% raw: charging continues, idle sleep is
	// denied, and a one-time charge to the 98% limit does not complete yet.
	f.battery.snapshot = BatterySnapshot{
		Charging:        true,
		FullyCharged:    false,
		CurrentCapacity: 4994,
		MaxCapacity:     5156,
	}
	f.mem.SetChargeOnceTarget(98)
	if !f.d.maintainLoopForced() {
		t.Fatal("maintainLoopForced failed")
	}
	if !f.smc.chargingEnabled(t) {
		t.Fatal("charging stopped while FullyCharged was false at 97% raw")
	}
	if f.d.canSystemSleep() {
		t.Fatal("canSystemSleep() = true while charging toward 98% at 97% raw")
	}
	if f.d.completeChargeOnce() {
		t.Fatal("completeChargeOnce() = true while FullyCharged is false")
	}

	// Battery finishes charging at 97% raw with FullyCharged=true: the maintain
	// loop stops charging, canSystemSleep allows idle sleep, and
	// completeChargeOnce clears the target.
	f.battery.snapshot = BatterySnapshot{
		Charging:        false,
		FullyCharged:    true,
		CurrentCapacity: 4994,
		MaxCapacity:     5156,
	}
	if !f.d.completeChargeOnce() {
		t.Fatal("completeChargeOnce() = false, want true when FullyCharged is true")
	}
	if f.mem.ChargeOnceTarget() != 0 {
		t.Fatalf("chargeOnceTarget = %d, want 0 after completion", f.mem.ChargeOnceTarget())
	}
	if !f.d.maintainLoopForced() {
		t.Fatal("maintainLoopForced failed")
	}
	if f.smc.chargingEnabled(t) {
		t.Fatal("charging remained enabled when FullyCharged was true at 97% raw")
	}

	// Re-arm charging enabled and verify canSystemSleep runs its maintenance
	// pass, stops charging, and allows idle sleep.
	f.smc.setCharging(t, true)
	if !f.d.canSystemSleep() {
		t.Fatal("canSystemSleep() = false, want true when FullyCharged is true at 97% raw")
	}
	if f.smc.chargingEnabled(t) {
		t.Fatal("canSystemSleep() left charging enabled when FullyCharged was true")
	}

	// Even when lower > 97 (e.g. 98/99), FullyCharged=true must not re-enable
	// charging.
	f.mem.SetUpperLimit(99)
	f.mem.SetLowerLimit(98)
	if !f.d.maintainLoopForced() {
		t.Fatal("maintainLoopForced failed for 98/99 band")
	}
	if f.smc.chargingEnabled(t) {
		t.Fatal("charging was re-enabled below lower limit despite FullyCharged=true")
	}

	// A new one-time charge to the 98% limit is rejected when already full.
	f.mem.SetUpperLimit(98)
	f.mem.SetLowerLimit(96)
	response := f.post(chargeOnceLimitPath)
	if response.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want %d; body: %s", response.Code, http.StatusBadRequest, response.Body.String())
	}
	if !strings.Contains(response.Body.String(), "already fully charged (97%)") {
		t.Fatalf("response does not explain the rejection: %s", response.Body.String())
	}
}
