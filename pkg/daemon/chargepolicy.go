package daemon

import (
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"github.com/charlie0129/batt/pkg/powerui"
)

var (
	errChargePolicyDeferred = errors.New("charging policy update deferred to avoid interrupting another application's sleep prevention")
	errChargePolicyFallback = errors.New("using the regular native charge limit")
)

func isChargePolicyRestartPending(err error) bool {
	return errors.Is(err, powerui.ErrRestartDeferred) || errors.Is(err, powerui.ErrReloadPending)
}

func isChargePolicyDeferred(err error) bool {
	return errors.Is(err, errChargePolicyDeferred) || isChargePolicyRestartPending(err)
}

func chargePolicyFallbackError(cause error) error {
	if cause == nil {
		return nil
	}
	return errors.Join(errChargePolicyFallback, cause)
}

type chargePolicyPhase string

const (
	chargePolicyOff     chargePolicyPhase = "off"
	chargePolicyActive  chargePolicyPhase = "active"
	chargePolicyWaiting chargePolicyPhase = "waiting"
	chargePolicyError   chargePolicyPhase = "error"
)

type chargePolicyStatus struct {
	applied powerui.PolicyFlags
	Phase   chargePolicyPhase `json:"phase"`
	Message string            `json:"message,omitempty"`
}

func (d *Daemon) chargePolicySnapshot() chargePolicyStatus {
	if state := d.chargePolicy.Load(); state != nil {
		return *state
	}
	return chargePolicyStatus{Phase: chargePolicyOff}
}

func activePolicy(flags powerui.PolicyFlags) *chargePolicyStatus {
	return &chargePolicyStatus{Phase: chargePolicyActive, Message: "powerd holds the charge limit", applied: flags}
}

func (d *Daemon) setChargePolicyStatus(phase chargePolicyPhase, message string) {
	state := chargePolicyStatus{Phase: phase, Message: message}
	if phase == chargePolicyWaiting || phase == chargePolicyError {
		state.applied = d.chargePolicySnapshot().applied
	}
	d.chargePolicy.Store(&state)
}

// Restarting powerd drops sleep assertions that other apps may never recreate.
func (d *Daemon) checkChargePolicyRestart() error {
	assertions, err := d.assertions.ForeignSleepAssertions()
	if err != nil {
		return fmt.Errorf("%w: cannot verify other applications' assertions: %v", errChargePolicyDeferred, err)
	}
	if len(assertions) == 0 {
		return nil
	}
	parts := make([]string, 0, len(assertions))
	for _, assertion := range assertions {
		name := assertion.Name
		if name == "" {
			name = assertion.Type
		}
		parts = append(parts, fmt.Sprintf("pid %d (%s)", assertion.PID, name))
	}
	return fmt.Errorf("%w: %s", errChargePolicyDeferred, strings.Join(parts, ", "))
}

func (d *Daemon) chargePolicyDeferred(upper int, policyActive bool, err error) (bool, error) {
	d.setChargePolicyStatus(chargePolicyWaiting, err.Error())
	if policyActive {
		// Keep the existing ceiling rather than enabling a second policy while
		// waiting to change it. In particular, never charge above the old limit.
		return false, err
	}
	// Keep the native limit until powerd can restart.
	nativeErr := d.native.SetLimit(upper)
	if nativeErr != nil && !errors.Is(nativeErr, powerui.ErrRegistrationPending) {
		return false, nativeErr
	}
	// Preserve both reasons: the restart is deferred, and the ordinary native
	// target may itself still be waiting for powerd registration.
	return true, errors.Join(err, nativeErr)
}

func (d *Daemon) markChargePolicyReloadPending(err error, target *chargePolicyStatus) error {
	d.pendingChargePolicy.Store(target)
	d.setChargePolicyStatus(chargePolicyWaiting, err.Error())
	return err
}

func (d *Daemon) retryChargePolicyReload() error {
	target := d.pendingChargePolicy.Load()
	if target == nil {
		return nil
	}
	if err := d.native.ReloadNoDrain(); err != nil {
		if isChargePolicyRestartPending(err) {
			d.setChargePolicyStatus(chargePolicyWaiting, err.Error())
			return err
		}
		d.setChargePolicyStatus(chargePolicyError, err.Error())
		return err
	}
	d.chargePolicy.Store(target)
	d.pendingChargePolicy.Store(nil)
	return nil
}

// releaseChargePolicy removes only batt's own powerd policy. It is also used
// on ordinary native passes so a previous opt-in cannot fight PowerUIAgent.
func (d *Daemon) releaseChargePolicy() error {
	if err := d.retryChargePolicyReload(); err != nil {
		return err
	}
	_, enabled, err := d.native.NoDrainLimit(d.policyFlags())
	if err != nil {
		d.setChargePolicyStatus(chargePolicyError, err.Error())
		return err
	}
	if !enabled {
		d.setChargePolicyStatus(chargePolicyOff, "")
		return nil
	}
	if err := d.checkChargePolicyRestart(); err != nil {
		d.setChargePolicyStatus(chargePolicyWaiting, err.Error())
		return err
	}
	if err := d.native.DisableNoDrain(); err != nil {
		if isChargePolicyRestartPending(err) {
			return d.markChargePolicyReloadPending(err, &chargePolicyStatus{Phase: chargePolicyOff})
		}
		d.setChargePolicyStatus(chargePolicyError, err.Error())
		return err
	}
	d.setChargePolicyStatus(chargePolicyOff, "")
	return nil
}

// Stop retrying a failed private policy write on every maintenance pass.
func (d *Daemon) chargePolicyFailure(cause error, upper int) (bool, error) {
	slog.Error("charging policy failed; falling back to regular native charging", "error", cause)
	d.conf.SetNoDrain(false)
	d.conf.SetSuppressFullCharge(false)
	saveErr := d.conf.Save()
	if err := d.releaseChargePolicy(); err != nil {
		return false, errors.Join(cause, saveErr, err)
	}
	d.setChargePolicyStatus(chargePolicyError, cause.Error())
	changed := false
	var restoreErr error
	if upper >= 100 {
		restoreErr = d.native.Disable()
	} else {
		restoreErr = d.native.SetLimit(upper)
		changed = restoreErr == nil || errors.Is(restoreErr, powerui.ErrRegistrationPending)
	}
	if restoreErr != nil && !errors.Is(restoreErr, powerui.ErrRegistrationPending) {
		return changed, errors.Join(cause, saveErr, restoreErr)
	}
	return changed, errors.Join(errChargePolicyFallback, cause, saveErr, restoreErr)
}

func (d *Daemon) policyFlags() powerui.PolicyFlags {
	return powerui.PolicyFlags{Drain: !d.conf.NoDrain(), SuppressFullCharge: d.conf.SuppressFullCharge()}
}

func (d *Daemon) ensureChargePolicy(upper int) (bool, error) {
	if upper >= 100 {
		if err := d.releaseChargePolicy(); err != nil {
			return false, err
		}
		return false, d.native.Disable()
	}
	if err := d.retryChargePolicyReload(); err != nil {
		return false, err
	}
	flags := d.policyFlags()
	policyLimit, policyActive, err := d.native.NoDrainLimit(flags)
	if err != nil {
		return d.chargePolicyFailure(err, upper)
	}
	target := activePolicy(flags)
	changed := !policyActive || policyLimit != upper
	if changed {
		if err := d.checkChargePolicyRestart(); err != nil {
			return d.chargePolicyDeferred(upper, policyActive, err)
		}
		if err := d.native.SetNoDrainLimit(upper, flags); err != nil {
			if isChargePolicyRestartPending(err) {
				return false, d.markChargePolicyReloadPending(err, target)
			}
			return d.chargePolicyFailure(err, upper)
		}
	} else {
		// System Settings or a power-source change can reactivate PowerUIAgent.
		_, agentEnabled, err := d.native.Limit()
		if err != nil {
			return false, err
		}
		if agentEnabled {
			if err := d.native.Disable(); err != nil {
				return false, err
			}
		}
	}
	d.chargePolicy.Store(target)
	return changed, nil
}

// Deferred reloads and successful fallbacks keep maintenance running.
func (d *Daemon) chargePolicyMaintenanceResult(err error, upper int, previous chargePolicyStatus) (bool, bool) {
	if err == nil || (!isChargePolicyDeferred(err) && !errors.Is(err, errChargePolicyFallback)) {
		return false, false
	}
	if errors.Is(err, powerui.ErrRegistrationPending) {
		d.pendingNativeLimit.Store(int32(upper))
	}
	current := d.chargePolicySnapshot()
	if current.Phase != previous.Phase || current.Message != previous.Message {
		if isChargePolicyDeferred(err) {
			slog.Info("charging policy update is waiting for powerd", "limit", upper, "reason", current.Message)
		} else {
			slog.Warn("restoring native charging", "reason", current.Message)
		}
	}
	return true, true
}
