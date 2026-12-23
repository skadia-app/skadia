package workshop

import (
	"testing"
	"time"
)

// A correction after the confirmation can neither reopen the conversion
// with a pair it did not contain nor undo a decision made then.
func TestServiceConversionKeepsPairingThroughLaterCorrection(t *testing.T) {
	source, target := Target{GearTarget, "old"}, Target{PartTarget, "chain"}
	work := ServiceChange{Event: &ServiceWork{Notes: "check"}}
	project := func(v Conversion, ops ...Operation) (ServiceLedger, error) {
		l, err := replayServices(ops, LegacyServices{}, time.Time{}, v.transfer())
		if err != nil {
			t.Fatal(err)
		}
		result, _, err := l.applyTransfer(v.transfer(), CostLedger{})
		return result, err
	}
	v := Conversion{SourceGearID: "old", SourceTypeKey: "chain", Action: "convert", PartID: "chain"}
	conversion := conversionOp(t, 3, 30, v)
	// Different days at confirmation: no pair. The correction moves the
	// target's service onto the source's day.
	before, other := serviceOp(t, 1, "before", source, 2, work, ""), serviceOp(t, 2, "other", target, 26, work, "")
	moved := serviceOp(t, 4, "moved", target, 4, work, "other")
	moved.RequestID = "fix"
	if result, err := project(v, before, other, conversion, moved); err != nil || len(result.Events) != 2 {
		t.Fatalf("correction created an undecided pair: %+v %v", result, err)
	}
	// The same pair decided as one service stays merged after the target's
	// service moves to another day.
	same := serviceOp(t, 2, "other", target, 4, work, "")
	v.EventChoices = []ConversionChoice{{Source: LegacyReference{Kind: "operation", ID: "before"}, Target: LegacyReference{Kind: "operation", ID: "other"}, Decision: "same"}}
	away := serviceOp(t, 4, "away", target, 26, work, "other")
	away.RequestID = "fix"
	if result, err := project(v, before, same, conversion, away); err != nil || len(result.Events) != 1 || result.Events[0].ID != "other" {
		t.Fatalf("decision lost after correction: %+v %v", result, err)
	}
}

// A transfer that no entry records is an error like any other contradiction.
func TestReplayCareRefusesTransferWithoutEntry(t *testing.T) {
	unknown := LegacyReference{Kind: "operation", ID: "unknown"}
	p := Projection{transfers: []identityTransfer{{Source: Target{GearTarget, "source"}, Target: Target{PartTarget, "target"},
		EventChoices: []ConversionChoice{{Source: unknown, Target: unknown, Decision: "same"}}}}}
	if err := p.replayCare(); err == nil {
		t.Fatal("transfer without an entry accepted")
	}
}
