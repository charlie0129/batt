package daemon

import (
	"errors"
	"net/http"

	"github.com/charlie0129/batt/pkg/compatibility"
)

func (d *Daemon) hardwareCharge() (int, bool) {
	b, err := d.battery.Snapshot()
	if err != nil {
		return 0, false
	}
	return b.HardwareCharge()
}

func (d *Daemon) batteryFullyCharged() bool {
	b, err := d.battery.Snapshot()
	return err == nil && b.FullyCharged
}

func (d *Daemon) currentCharge() (int, error) {
	charge, _, err := d.currentChargeWithSource()
	return charge, err
}

func (d *Daemon) currentChargeWithSource() (int, bool, error) {
	if d.conf.HardwarePercentage() && d.getCapabilities().Supports(compatibility.FeatureHardwarePercentage) {
		if charge, ok := d.hardwareCharge(); ok {
			return charge, true, nil
		}
	}
	charge, err := d.smc.GetBatteryCharge()
	return charge, false, err
}

func (d *Daemon) setHardwarePercentage(w http.ResponseWriter, r *http.Request) {
	var enabled bool
	if err := decodeJSON(r, &enabled); err != nil {
		d.fail(w, http.StatusBadRequest, err)
		return
	}
	d.transitionMu.Lock()
	defer d.transitionMu.Unlock()
	if enabled {
		if !d.requireCapability(w, compatibility.FeatureHardwarePercentage) {
			return
		}
		if _, ok := d.hardwareCharge(); !ok {
			d.fail(w, http.StatusConflict, errors.New("raw battery capacities are unavailable"))
			return
		}
	}
	previous := d.conf.HardwarePercentage()
	d.conf.SetHardwarePercentage(enabled)
	if err := d.conf.Save(); err != nil {
		d.conf.SetHardwarePercentage(previous)
		d.fail(w, http.StatusInternalServerError, err)
		return
	}
	d.maintainLoopForced()
	writeJSON(w, http.StatusCreated, "ok")
}
