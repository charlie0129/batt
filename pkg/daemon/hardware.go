package daemon

import (
	"errors"
	"net/http"

	"github.com/charlie0129/batt/pkg/compatibility"
)

type chargeReading struct {
	charge       int
	hardware     bool
	fullyCharged bool
}

// hardwareFull reports whether this reading came from the hardware fuel gauge
// and macOS reported the battery as fully charged.
func (r chargeReading) hardwareFull() bool {
	return r.hardware && r.fullyCharged
}

func (d *Daemon) hardwareCharge() (int, bool) {
	b, err := d.battery.Snapshot()
	if err != nil {
		return 0, false
	}
	return b.HardwareCharge()
}

func (d *Daemon) currentChargeReading() (chargeReading, error) {
	if d.conf.HardwarePercentage() && d.getCapabilities().Supports(compatibility.FeatureHardwarePercentage) {
		if b, err := d.battery.Snapshot(); err == nil {
			if charge, ok := b.HardwareCharge(); ok {
				return chargeReading{charge: charge, hardware: true, fullyCharged: b.FullyCharged}, nil
			}
		}
	}
	charge, err := d.smc.GetBatteryCharge()
	return chargeReading{charge: charge}, err
}

func (d *Daemon) currentCharge() (int, error) {
	r, err := d.currentChargeReading()
	return r.charge, err
}

func (d *Daemon) currentChargeWithSource() (int, bool, error) {
	r, err := d.currentChargeReading()
	return r.charge, r.hardware, err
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
