package geodata

import (
	"context"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

// requestedArea adds area id for an approved request of a new user, as the
// admin's add from the request does, and returns the request and the user.
func (h *recHarness) requestedArea(id string, fs ...Feature) (AreaRequest, string) {
	h.t.Helper()
	user := requestTestUser(h.t, h.tx, false)
	admin := requestTestUser(h.t, h.tx, true)
	r := mustCreateRequest(h.t, h.tx, catalogRequest(user, "luxembourg"))
	n := newTestArea(id, fs...)
	n.BBox = recBBox
	n.Approve = &RequestApproval{RequestID: r.ID, AdminID: admin}
	if _, err := CreateArea(context.Background(), h.tx, n, ActionOptions{}); err != nil {
		h.t.Fatalf("create area %s: %v", id, err)
	}
	return r, user
}

func TestReconcile_TellsRequesterOnceWhenTheAreaFinishedItsFirstRun(t *testing.T) {
	h := newRecHarness(t)
	ok, okUser := h.requestedArea("rc-req-ok", FeatureElevation)
	failed, failedUser := h.requestedArea("rc-req-fail", FeatureOSMData)
	h.override[StepOSMImport] = func(context.Context, StepInput) (StepResult, error) {
		return StepResult{}, &StepError{Code: "import_failed", Message: "boom"}
	}

	if err := h.run(context.Background(), tasks.TriggerManual); err == nil {
		t.Fatal("run with a failing area ended without error")
	}
	got := requestNotifications(t, h.tx, okUser, NotifyAreaRequestReady, ok.ID)
	if len(got) != 1 || got[0]["outcome"] != FirstRunOK {
		t.Fatalf("ready notification of the applied area = %+v", got)
	}
	got = requestNotifications(t, h.tx, failedUser, NotifyAreaRequestReady, failed.ID)
	if len(got) != 1 || got[0]["outcome"] != FirstRunFailed {
		t.Fatalf("ready notification of the failed area = %+v", got)
	}

	// The retry that succeeds, and every later run, notify nobody again.
	delete(h.override, StepOSMImport)
	if _, err := Retry(context.Background(), h.tx, "rc-req-fail", ActionOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := h.run(context.Background(), tasks.TriggerManual); err != nil {
		t.Fatalf("retry run: %v", err)
	}
	if h.area("rc-req-fail").Pending() {
		t.Fatal("retry did not apply the area")
	}
	if got := requestNotifications(t, h.tx, failedUser, NotifyAreaRequestReady, failed.ID); len(got) != 1 {
		t.Fatalf("ready notifications after the retry = %d", len(got))
	}
	if got := requestNotifications(t, h.tx, okUser, NotifyAreaRequestReady, ok.ID); len(got) != 1 {
		t.Fatalf("ready notifications after a further run = %d", len(got))
	}
}

func TestReconcile_FirstRunChecksHoldTheNotificationBack(t *testing.T) {
	h := newRecHarness(t)
	r, user := h.requestedArea("rc-req-check", FeatureElevation)
	settled := false
	run := func() {
		t.Helper()
		rec := h.reconciler()
		rec.cfg.FirstRunChecks = []FirstRunCheck{func(_ context.Context, _ Querier, a Area) (bool, bool, error) {
			return a.ID != "rc-req-check" || settled, false, nil
		}}
		h.calls, h.requests = nil, nil
		if err := rec.Run(context.Background(), tasks.RunContext{JobID: h.jobID, UserID: tasks.SystemUserID,
			Reporter: h.rep, TriggeredBy: tasks.TriggerManual}); err != nil {
			t.Fatalf("run: %v", err)
		}
	}
	run()
	if h.area("rc-req-check").Pending() {
		t.Fatal("area not applied")
	}
	if got := requestNotifications(t, h.tx, user, NotifyAreaRequestReady, r.ID); len(got) != 0 {
		t.Fatalf("notified while another feature is pending: %+v", got)
	}
	// A run with nothing to apply still checks the due requests.
	settled = true
	run()
	if len(h.calls) != 0 {
		t.Fatalf("steps of a run without work: %v", h.calls)
	}
	if got := requestNotifications(t, h.tx, user, NotifyAreaRequestReady, r.ID); len(got) != 1 || got[0]["outcome"] != FirstRunOK {
		t.Fatalf("ready notification = %+v", got)
	}
}
