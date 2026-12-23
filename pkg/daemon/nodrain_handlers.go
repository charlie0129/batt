package daemon

import (
	"errors"
	"net/http"

	"github.com/charlie0129/batt/pkg/compatibility"
)

func (d *Daemon) getNoDrain(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, d.getNoDrainStatus())
}

func (d *Daemon) policySetting(name string, get func() bool, set func(bool)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var enabled bool
		if err := decodeJSON(r, &enabled); err != nil {
			d.fail(w, http.StatusBadRequest, err)
			return
		}
		caps := d.getCapabilities()
		if !caps.ChargingControl || caps.ChargeControlMode != compatibility.ChargeControlNative || !caps.NativeExactTargets {
			d.fail(w, http.StatusConflict, errors.New("native macOS charge control with exact targets is required"))
			return
		}

		d.transitionMu.Lock()
		defer d.transitionMu.Unlock()
		previous := get()
		set(enabled)
		if err := d.conf.Save(); err != nil {
			set(previous)
			d.fail(w, http.StatusInternalServerError, err)
			return
		}
		d.maintainLoopForced()

		state := d.getNoDrainStatus()
		message := name + " disabled"
		switch state.Phase {
		case noDrainWaiting:
			message = "Setting saved. Pending update: " + state.Message
		case noDrainError:
			message = state.Message
			if !state.Enabled && !state.SuppressFullCharge {
				message = "Both charging options were turned off. " + message
			}
		default:
			if enabled {
				message = name + " enabled"
			}
		}
		writeJSON(w, http.StatusCreated, message)
	}
}
