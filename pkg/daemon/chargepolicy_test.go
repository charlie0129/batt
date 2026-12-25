package daemon

import (
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/charlie0129/batt/pkg/compatibility"
	"github.com/charlie0129/batt/pkg/powerui"
)

func chargePolicyCaffeinate() []SleepAssertion {
	return []SleepAssertion{{PID: 4242, Type: "PreventUserIdleSystemSleep", Name: "caffeinate command-line tool"}}
}

func TestNoDrainIsOptInAndIdempotent(t *testing.T) {
	f := newExactNativeFixture(t)
	if f.mem != nil {
		t.Fatal("exact native fixture should use a file config")
	}
	if !f.d.maintainLoopForced() || f.native.chargePolicyEnabled || len(f.native.chargePolicySets) != 0 {
		t.Fatal("no-drain was enabled without an explicit opt-in")
	}
	r := f.put("/no-drain", "true")
	if r.Code != http.StatusCreated || !f.file.NoDrain() || !f.native.chargePolicyEnabled || f.native.enabled {
		t.Fatalf("enable failed: %d %s config=%t native=%+v", r.Code, r.Body.String(), f.file.NoDrain(), f.native)
	}
	if got := f.d.chargePolicySnapshot(); got.Phase != chargePolicyActive {
		t.Fatalf("status = %+v, want active", got)
	}
	calls := len(f.native.chargePolicySets)
	if !f.d.maintainLoopForced() || len(f.native.chargePolicySets) != calls {
		t.Fatal("steady-state maintenance rewrote the no-drain policy")
	}
}

func TestNoDrainDefersForBattCalibrationAssertion(t *testing.T) {
	f := newExactNativeFixture(t)
	f.asserts.foreign = []SleepAssertion{{PID: os.Getpid(), Type: "PreventUserIdleSystemSleep", Name: "batt auto calibration"}}
	r := f.put("/no-drain", "true")
	if r.Code != http.StatusCreated || len(f.native.chargePolicySets) != 0 || !f.native.enabled {
		t.Fatalf("calibration assertion was not protected: %d %s native=%+v", r.Code, r.Body.String(), f.native)
	}
}

func TestNoDrainDefersPowerdRestartForForeignAssertions(t *testing.T) {
	f := newExactNativeFixture(t)
	f.asserts.foreign = chargePolicyCaffeinate()
	r := f.put("/no-drain", "true")
	if r.Code != http.StatusCreated || !strings.Contains(r.Body.String(), "deferred") {
		t.Fatalf("deferred enable = %d %s", r.Code, r.Body.String())
	}
	if !f.file.NoDrain() || f.native.chargePolicyEnabled || len(f.native.chargePolicySets) != 0 {
		t.Fatalf("deferred enable changed powerd: config=%t native=%+v", f.file.NoDrain(), f.native)
	}
	if !f.native.enabled || f.native.limit != 80 {
		t.Fatalf("ordinary native fallback missing: %+v", f.native)
	}
	if got := f.d.chargePolicySnapshot(); got.Phase != chargePolicyWaiting {
		t.Fatalf("status = %+v, want waiting", got)
	}
	f.asserts.foreign = nil
	if !f.d.maintainLoopForced() || !f.native.chargePolicyEnabled || f.native.enabled {
		t.Fatalf("deferred policy did not apply after assertions ended: %+v", f.native)
	}
}

func TestNoDrainDefersTargetChangeWithoutDroppingOldCeiling(t *testing.T) {
	f := newExactNativeFixture(t)
	f.put("/no-drain", "true")
	f.asserts.foreign = chargePolicyCaffeinate()
	r := f.put("/limit", "70")
	if r.Code != http.StatusCreated || f.native.chargePolicyLimit != 80 || len(f.native.chargePolicySets) != 1 {
		t.Fatalf("target change restarted powerd or dropped old policy: %d %s native=%+v", r.Code, r.Body.String(), f.native)
	}
	if f.native.enabled {
		t.Fatal("competing PowerUIAgent policy was enabled while waiting")
	}
	f.asserts.foreign = nil
	if !f.d.maintainLoopForced() || f.native.chargePolicyLimit != 70 || len(f.native.chargePolicySets) != 2 {
		t.Fatalf("target did not apply after assertions ended: %+v", f.native)
	}
}

func TestNoDrainDisableAlsoWaitsForSafePowerdRestart(t *testing.T) {
	f := newExactNativeFixture(t)
	f.put("/no-drain", "true")
	f.asserts.foreign = chargePolicyCaffeinate()
	r := f.put("/no-drain", "false")
	if r.Code != http.StatusCreated || f.file.NoDrain() || !f.native.chargePolicyEnabled {
		t.Fatalf("disable did not preserve a safe pending transition: %d %s native=%+v", r.Code, r.Body.String(), f.native)
	}
	f.asserts.foreign = nil
	if !f.d.maintainLoopForced() || f.native.chargePolicyEnabled || !f.native.enabled || f.native.limit != 80 {
		t.Fatalf("regular native limit was not restored: %+v", f.native)
	}
}

func TestNoDrainDisableWithoutPolicyClearsDeferredStatus(t *testing.T) {
	f := newExactNativeFixture(t)
	f.asserts.foreign = chargePolicyCaffeinate()
	if r := f.put("/no-drain", "true"); r.Code != http.StatusCreated {
		t.Fatal(r.Body.String())
	}
	f.asserts.foreign = nil
	if r := f.put("/no-drain", "false"); r.Code != http.StatusCreated {
		t.Fatal(r.Body.String())
	}
	if got := f.d.chargePolicySnapshot(); got.Phase != chargePolicyOff {
		t.Fatalf("status = %+v, want off", got)
	}
}

func TestNoDrainReloadPendingRetriesBeforeNativeRestore(t *testing.T) {
	f := newExactNativeFixture(t)
	f.put("/no-drain", "true")
	f.native.chargePolicyReloadErr = powerui.ErrReloadPending
	r := f.put("/no-drain", "false")
	if r.Code != http.StatusCreated || f.file.NoDrain() || f.d.pendingChargePolicy.Load() == nil {
		t.Fatalf("release was not left pending: %d %s", r.Code, r.Body.String())
	}
	if f.native.enabled || f.native.chargePolicyReloads != 0 {
		t.Fatalf("competing native policy restored before reload: %+v", f.native)
	}
	if !f.d.maintainLoopForced() || f.native.chargePolicyReloads != 1 || f.d.pendingChargePolicy.Load() == nil {
		t.Fatalf("pending release was not retried safely: %+v", f.native)
	}
	f.native.chargePolicyReloadErr = nil
	if !f.d.maintainLoopForced() || f.d.pendingChargePolicy.Load() != nil || !f.native.enabled || f.native.limit != 80 {
		t.Fatalf("release did not complete after reload: %+v", f.native)
	}
}

func TestNoDrainApplyReloadPendingDoesNotRestoreCompetingLimit(t *testing.T) {
	f := newExactNativeFixture(t)
	f.native.chargePolicyReloadErr = powerui.ErrRestartDeferred
	r := f.put("/no-drain", "true")
	if r.Code != http.StatusCreated || !f.file.NoDrain() || f.d.pendingChargePolicy.Load() == nil || f.native.enabled {
		t.Fatalf("deferred apply restored competing native limit: %d %s native=%+v", r.Code, r.Body.String(), f.native)
	}
	f.native.chargePolicyReloadErr = nil
	if !f.d.maintainLoopForced() || f.d.pendingChargePolicy.Load() != nil || !f.native.chargePolicyEnabled {
		t.Fatalf("saved policy was not reloaded: %+v", f.native)
	}
}

func TestNoDrainDeferredFallbackRetainsRegistrationPending(t *testing.T) {
	f := newExactNativeFixture(t)
	f.asserts.foreign = chargePolicyCaffeinate()
	f.native.deferRegistration = true
	r := f.put("/no-drain", "true")
	if r.Code != http.StatusCreated || f.d.pendingNativeLimit.Load() != 80 || !f.chargeLimitPending(t) {
		t.Fatalf("pending native registration was lost: %d %s pending=%d", r.Code, r.Body.String(), f.d.pendingNativeLimit.Load())
	}
}

func TestNoDrainPolicyFailureRestoresRegularNativeLimit(t *testing.T) {
	f := newExactNativeFixture(t)
	f.put("/full-charge-suppression", "true")
	f.native.chargePolicySetErr = errors.New("unrecognized policy archive")
	r := f.put("/no-drain", "true")
	if r.Code != http.StatusCreated || !strings.Contains(r.Body.String(), "turned off") {
		t.Fatalf("fallback response = %d %s", r.Code, r.Body.String())
	}
	if f.file.NoDrain() || f.file.SuppressFullCharge() || !f.native.enabled || f.native.limit != 80 || f.native.chargePolicyEnabled {
		t.Fatalf("fallback did not restore regular native control: config=%t native=%+v", f.file.NoDrain(), f.native)
	}
	if got := f.d.chargePolicySnapshot(); got.Phase != chargePolicyError {
		t.Fatalf("status = %+v, want error", got)
	}
}

func TestNoDrainDisableKeepsRequestedStateWhenNativeRestoreFails(t *testing.T) {
	f := newExactNativeFixture(t)
	f.put("/no-drain", "true")
	f.native.err = errors.New("PowerUIAgent is reloading")
	r := f.put("/no-drain", "false")
	if r.Code != http.StatusCreated || f.file.NoDrain() || f.native.chargePolicyEnabled {
		t.Fatalf("disable rolled back or left policy active: %d %s config=%t native=%+v", r.Code, r.Body.String(), f.file.NoDrain(), f.native)
	}
}

func TestNoDrainChargeFullReleasesCeiling(t *testing.T) {
	f := newExactNativeFixture(t, withCharge(50))
	f.put("/no-drain", "true")
	r := f.post("/charge-once/full")
	if r.Code != http.StatusCreated || f.native.chargePolicyEnabled || f.file.ChargeOnceTarget() != 100 {
		t.Fatalf("charge full did not release no-drain: %d %s native=%+v", r.Code, r.Body.String(), f.native)
	}
}

func TestNoDrainRequiresExactNativeMode(t *testing.T) {
	f := newFixture(t, firmwareGated, withFileConfig(), withNative(sliderNative(80, 100)))
	r := f.put("/no-drain", "true")
	if r.Code != http.StatusConflict || f.file.NoDrain() {
		t.Fatalf("slider-only native accepted no-drain: %d %s", r.Code, r.Body.String())
	}
	f = newFixture(t, firmwareLegacy, withFileConfig())
	r = f.put("/no-drain", "true")
	if r.Code != http.StatusConflict || f.file.NoDrain() {
		t.Fatalf("legacy accepted no-drain: %d %s", r.Code, r.Body.String())
	}
	f = newFixture(t, firmwareGated, withFileConfig(), withNative(exactNative()))
	f.file.SetAdapterMode(true)
	f.setCaps(adapterCaps())
	r = f.put("/no-drain", "true")
	if r.Code != http.StatusConflict || f.file.NoDrain() {
		t.Fatalf("adapter mode accepted no-drain: %d %s", r.Code, r.Body.String())
	}
}

func TestNoDrainAssertionReadFailureDefersRatherThanRestarting(t *testing.T) {
	f := newExactNativeFixture(t)
	f.asserts.foreignErr = errors.New("assertion service unavailable")
	r := f.put("/no-drain", "true")
	if r.Code != http.StatusCreated || len(f.native.chargePolicySets) != 0 || !f.native.enabled {
		t.Fatalf("assertion read failure was not safely deferred: %d %s native=%+v", r.Code, r.Body.String(), f.native)
	}
}

func TestNoDrainCapabilitiesRemainNativeOnly(t *testing.T) {
	f := newExactNativeFixture(t)
	if got := f.caps(); got.ChargeControlMode != compatibility.ChargeControlNative || !got.NativeExactTargets {
		t.Fatalf("unexpected capabilities: %+v", got)
	}
}

func TestIndependentChargingOptions(t *testing.T) {
	f := newExactNativeFixture(t)
	const suppression = "/full-charge-suppression"
	const hold = "/no-drain"
	for _, step := range []struct {
		path, value       string
		noDrain, suppress bool
	}{
		{suppression, "true", false, true},
		{hold, "true", true, true},
		{suppression, "false", true, false},
		{suppression, "true", true, true},
		{hold, "false", false, true},
		{suppression, "false", false, false},
	} {
		r := f.put(step.path, step.value)
		if r.Code != http.StatusCreated || f.file.NoDrain() != step.noDrain || f.file.SuppressFullCharge() != step.suppress {
			t.Fatalf("%+v: %s", step, r.Body.String())
		}
		if !step.noDrain && !step.suppress {
			if f.native.chargePolicyEnabled || !f.native.enabled {
				t.Fatal("regular native limit not restored")
			}
			continue
		}
		want := powerui.PolicyFlags{Drain: !step.noDrain, SuppressFullCharge: step.suppress}
		if !f.native.chargePolicyEnabled || f.native.enabled || f.native.policyFlags != want {
			t.Fatalf("%+v: native %+v", step, f.native)
		}
	}
}

func TestBatteryInfoReportsLastAppliedSuppression(t *testing.T) {
	f := newExactNativeFixture(t)
	f.battery.override = true
	check := func(want bool) {
		t.Helper()
		var info struct{ FullChargeSuppression bool }
		if err := json.Unmarshal(f.mustServe(http.MethodGet, "/battery-info", "", http.StatusOK).Body.Bytes(), &info); err != nil {
			t.Fatal(err)
		}
		if info.FullChargeSuppression != want {
			t.Fatalf("reported suppression = %t, want %t", info.FullChargeSuppression, want)
		}
	}
	f.asserts.foreign = chargePolicyCaffeinate()
	f.mustServe(http.MethodPut, "/full-charge-suppression", "true", http.StatusCreated)
	check(false)
	f.asserts.foreign = nil
	f.d.maintainLoopForced()
	check(true)
	f.mustServe(http.MethodPut, "/full-charge-suppression", "false", http.StatusCreated)
	f.mustServe(http.MethodPut, "/no-drain", "true", http.StatusCreated)
	// Simulate a read between changing the preference and saving it.
	f.file.SetSuppressFullCharge(true)
	check(false)
	f.file.SetSuppressFullCharge(false)

	f.native.chargePolicyReloadErr = powerui.ErrRestartDeferred
	f.mustServe(http.MethodPut, "/full-charge-suppression", "true", http.StatusCreated)
	check(false)
	// The saved policy reloads, but the next change must wait.
	f.native.chargePolicyReloadErr = nil
	f.asserts.foreign = chargePolicyCaffeinate()
	f.mustServe(http.MethodPut, "/no-drain", "false", http.StatusCreated)
	check(true)
	f.mustServe(http.MethodPut, "/full-charge-suppression", "false", http.StatusCreated)
	check(true)
	f.asserts.foreign = nil
	f.d.maintainLoopForced()
	check(false)
}
