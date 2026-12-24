package daemon

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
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
