package daemon

import (
	"errors"
	"net/http"
)

func (d *Daemon) getNoDrain(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, struct {
		chargePolicyStatus
		Enabled            bool `json:"enabled"`
		SuppressFullCharge bool `json:"suppressFullCharge,omitempty"`
	}{d.chargePolicySnapshot(), d.conf.NoDrain(), d.conf.SuppressFullCharge()})
}

func (d *Daemon) policySetting(name string, get func() bool, set func(bool)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var enabled bool
		if err := decodeJSON(r, &enabled); err != nil {
			d.fail(w, http.StatusBadRequest, err)
			return
		}
		d.transitionMu.Lock()
		defer d.transitionMu.Unlock()

		if !d.getCapabilities().NativeExactTargets {
			d.fail(w, http.StatusConflict, errors.New("native macOS charge control with exact targets is required"))
			return
		}

		previous := get()
		set(enabled)
		if err := d.conf.Save(); err != nil {
			set(previous)
			d.fail(w, http.StatusInternalServerError, err)
			return
		}
		d.maintainLoopForced()

		state := d.chargePolicySnapshot()
		message := name + " disabled"
		switch state.Phase {
		case chargePolicyWaiting:
			message = "Setting saved. Pending update: " + state.Message
		case chargePolicyError:
			message = state.Message
			if !d.conf.NoDrain() && !d.conf.SuppressFullCharge() {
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
