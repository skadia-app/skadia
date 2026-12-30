package database

import (
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

// Change kinds that state how something really was. The journal never holds
// them: the server works out which entries have to change and plans those.
const (
	// workshopMounting states where a part was from the change's time on. The
	// part's recorded mounting is corrected or a missing one is added.
	workshopMounting = "mounting"
	// workshopRetype states which type an item was from the change's time on.
	workshopRetype = "retype"
)

type workshopMountingInput struct {
	// Start is the start of the recorded mounting this one corrects.
	Start          time.Time `json:"start,omitzero"`
	GearID         string    `json:"gearId,omitempty"`
	ParentID       string    `json:"parentId,omitempty"`
	Slot           string    `json:"slot,omitempty"`
	BikePosition   string    `json:"bikePosition,omitempty"`
	PositionReason string    `json:"positionReason,omitempty"`
	Until          time.Time `json:"until,omitzero"`
	// Separate leaves the other part of a swap where it is recorded.
	Separate bool `json:"separate,omitempty"`
}

// planCorrections replaces the stated facts of a request by the journal
// changes that bring them about. A mounting that has to yield to a stated one
// needs the user's confirmation; other findings end the plan with blocking
// issues and no changes.
func (s *workshopSnapshot) planCorrections(r WorkshopRequest) (WorkshopRequest, []WorkshopIssue, bool, error) {
	r, issue, err := s.expandCrankCorrections(r)
	if err != nil {
		return r, nil, false, err
	}
	if issue != nil {
		return r, []WorkshopIssue{*issue}, true, nil
	}
	var stated []workshop.Mounting
	var issues []WorkshopIssue
	first, retyped := -1, false
	changes := make([]WorkshopChange, 0, len(r.Changes))
	planned := func(target WorkshopRef, list []workshop.PlannedChange) []WorkshopChange {
		out := make([]WorkshopChange, 0, len(list))
		for _, c := range list {
			target.ID = c.PartID
			out = append(out, WorkshopChange{Kind: c.Kind, At: c.At, Target: target, Data: c.Data, Supersedes: c.Supersedes, BeforeID: c.BeforeID, planned: true})
		}
		return out
	}
	for _, change := range r.Changes {
		switch change.Kind {
		case workshopMounting:
			m, err := s.statedMounting(change)
			if err != nil {
				return r, nil, false, err
			}
			if first < 0 {
				first = len(changes)
			}
			stated = append(stated, m)
		case workshopRetype:
			var body struct {
				TypeKey string `json:"typeKey"`
			}
			if err := s.statedFact(change, change.Target.Kind, &body); err != nil {
				return r, nil, false, err
			}
			list, err := s.projection.PlanType(s.catalog, workshop.Target{Kind: change.Target.Kind, ID: change.Target.ID}, body.TypeKey, change.At)
			if err != nil {
				return r, nil, false, invalidWorkshop(WorkshopInvalidIdentity, err)
			}
			changes, retyped = append(changes, planned(change.Target, list)...), true
		default:
			changes = append(changes, change)
		}
	}
	if len(stated) == 0 && !retyped {
		return r, nil, false, nil
	}
	if len(stated) > 0 {
		p := s.projection
		if slices.ContainsFunc(changes, func(c WorkshopChange) bool {
			return c.Kind == "status" && c.Target.Kind == workshop.PartTarget || c.Supersedes != ""
		}) {
			// The request settles when parts were out of use itself; the
			// replay of all its changes checks the result.
			p.Lifecycle = workshop.Lifecycle{}
		}
		list, findings, err := p.PlanMountings(s.history, stated, time.Now())
		if err != nil {
			return r, nil, false, s.contradictsHistory(err)
		}
		blocked := false
		decisions := maps.Clone(r.Decisions)
		r.asked = map[string]bool{}
		for _, f := range findings {
			r.asked[f.PartID], r.asked[f.Other] = true, true
			issue := mountingIssue(f)
			if !f.Confirmable() {
				blocked = true
			} else if decision, answered := decisions[issue.Key]; answered {
				if decision != "confirm" {
					return r, nil, false, invalidWorkshop(WorkshopInvalidDecision, nil)
				}
				delete(decisions, issue.Key)
				continue
			}
			issues = append(issues, issue)
		}
		r.Decisions = decisions
		if blocked {
			return r, issues, true, nil
		}
		changes = append(changes[:first:first], append(planned(WorkshopRef{Kind: workshop.PartTarget}, list), changes[first:]...)...)
	}
	// Stating what is recorded already changes nothing.
	if len(changes) == 0 {
		return r, nil, false, invalidWorkshopf(WorkshopInvalidData, "already recorded")
	}
	r.mountings = stated
	r, err = r.withPlannedChanges(changes)
	return r, issues, false, err
}

// Expansion can produce more journal entries than the client submitted.
// Apply the same limit and ordering to both kinds of correction.
func (r WorkshopRequest) withPlannedChanges(changes []WorkshopChange) (WorkshopRequest, error) {
	if len(changes) > MaxWorkshopChanges {
		return r, invalidWorkshop(WorkshopInvalidTooMany, nil)
	}
	for i := range changes {
		changes[i].Order = int64(i)
	}
	r.Changes = changes
	return r, nil
}

func (s *workshopSnapshot) statedFact(change WorkshopChange, kind string, body any) error {
	if s.takeover == nil {
		return invalidWorkshop(WorkshopInvalidInactive, nil)
	}
	if change.At.After(time.Now()) {
		return invalidWorkshop(WorkshopInvalidTime, nil)
	}
	if change.Ref != "" || change.Supersedes != "" || change.BeforeID != "" || change.Target.LocalRef != "" ||
		change.Target.Kind != kind || kind != workshop.PartTarget && kind != workshop.GearTarget {
		return invalidWorkshop(WorkshopInvalidRequest, nil)
	}
	if _, err := s.resolve(kind, change.Target.ID); err != nil {
		return err
	}
	if workshop.DecodeStrict(change.Data, body) != nil {
		return invalidWorkshop(WorkshopInvalidData, nil)
	}
	return nil
}

func (s *workshopSnapshot) statedMounting(change WorkshopChange) (workshop.Mounting, error) {
	var body struct {
		Mounting *workshopMountingInput `json:"mounting"`
	}
	if err := s.statedFact(change, workshop.PartTarget, &body); err != nil {
		return workshop.Mounting{}, err
	}
	m := body.Mounting
	if m == nil || (m.GearID == "") == (m.ParentID == "") {
		return workshop.Mounting{}, invalidWorkshop(WorkshopInvalidData, nil)
	}
	var err error
	if m.GearID != "" {
		_, err = s.resolve(workshop.GearTarget, m.GearID)
	} else {
		_, err = s.resolve(workshop.PartTarget, m.ParentID)
	}
	return workshop.Mounting{PartID: change.Target.ID, Start: m.Start, GearID: m.GearID, ParentID: m.ParentID, Slot: m.Slot,
		BikePosition: m.BikePosition, PositionReason: m.PositionReason,
		From: change.At, Until: m.Until, Separate: m.Separate}, err
}

func mountingIssue(f workshop.MountingFinding) WorkshopIssue {
	side := "earlier"
	if f.Later {
		side = "later"
	}
	parameters := map[string]any{"start": f.Start.UTC().Format(time.RFC3339Nano), "later": f.Later}
	if !f.End.IsZero() {
		parameters["end"] = f.End.UTC().Format(time.RFC3339Nano)
	}
	if f.Other != "" {
		parameters["partId"] = f.Other
	}
	if f.OperationID != "" {
		parameters["operationId"] = f.OperationID
	}
	issue := WorkshopIssue{Key: fmt.Sprintf("%s:%s:%s:%s:%s", f.Code, f.PartID, f.Other, f.Start.UTC().Format(time.RFC3339Nano), side),
		Code: f.Code, Target: workshopPart(f.PartID), Severity: WorkshopBlocking, Scope: WorkshopIssueChange, Parameters: parameters}
	if f.Confirmable() {
		issue.Choices = []string{"confirm"}
	}
	return issue
}

// mountingEffectIssue refuses a mounting without effect and names the
// recorded mounting that a new one meets or that ends at another time.
func mountingEffectIssue(m workshop.MountingEffect) WorkshopIssue {
	parameters := map[string]any{"partId": m.Other, "operationId": m.OperationID}
	for key, at := range map[string]time.Time{"start": m.Start, "end": m.End, "until": m.Until, "resumes": m.Resumes} {
		if !at.IsZero() {
			parameters[key] = at.UTC().Format(time.RFC3339Nano)
		}
	}
	if m.GearID != "" {
		parameters["gearId"] = m.GearID
	}
	if m.ParentID != "" {
		parameters["parentId"] = m.ParentID
	}
	severity := WorkshopWarning
	if m.Code == workshop.MountingIneffective {
		severity = WorkshopBlocking
	}
	key := fmt.Sprintf("%s:%s:%s:%s", m.Code, m.OperationID, m.PartID, m.Other)
	if m.Code == workshop.MountingChanges {
		key += ":" + m.Start.UTC().Format(time.RFC3339Nano) // One part can have several.
	}
	return WorkshopIssue{Key: key, Code: m.Code,
		Target: workshopPart(m.PartID), Severity: severity, Scope: WorkshopIssueChange, Parameters: parameters}
}

// Validate against the same effective versions as the unfiltered editor.
func (s *workshopSnapshot) prepareCorrections(added []workshop.Operation) error {
	if err := s.projection.Corrections().Prepare(added); err != nil {
		return s.contradictsHistory(err)
	}
	return nil
}
