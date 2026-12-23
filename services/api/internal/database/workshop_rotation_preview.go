package database

import (
	"encoding/json"

	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

func (s *workshopSnapshot) previewRotations(history []workshop.Operation, preview *WorkshopPreview, decisions map[string]string) (workshop.Projection, error) {
	accepted, err := s.reviewReplacementFollowers(preview, decisions)
	if err != nil {
		return workshop.Projection{}, err
	}
	proposed := map[string]bool{}
	for _, op := range preview.Operations {
		if op.Kind == "rotation" {
			proposed[op.ID] = true
		}
	}
	if len(proposed) == 0 {
		if accepted != len(decisions) {
			return workshop.Projection{}, invalidWorkshop(WorkshopInvalidDecision, nil)
		}
		return workshop.Replay(history)
	}
	p, plans, err := workshop.PreviewRotationChanges(history, proposed, s.catalog.WorkshopCatalog())
	if err != nil {
		return p, err
	}
	for i := range preview.Operations {
		op := &preview.Operations[i]
		if !proposed[op.ID] {
			continue
		}
		e, err := workshop.DecodeEffects(*op)
		plan, found := plans[op.ID]
		if err != nil || len(e.Rotation.Approvals) > 0 || !found {
			return p, invalidWorkshop(WorkshopInvalidData, err)
		}
		for _, a := range plan.Approvals {
			key := "rotation:" + op.ID + ":" + a.PartID + ":" + a.FromGroupID
			if decision, ok := decisions[key]; ok {
				if decision != "transfer" {
					return p, invalidWorkshop(WorkshopInvalidDecision, nil)
				}
				accepted++
			} else {
				preview.Issues = append(preview.Issues, WorkshopIssue{Key: key, Code: "rotation_transfer", Target: workshopPart(a.PartID), Severity: WorkshopBlocking, Choices: []string{"transfer"}, Parameters: map[string]any{"fromGroupId": a.FromGroupID, "gearId": op.Target.ID}})
			}
		}
		for _, i := range plan.Issues {
			issue := WorkshopIssue{Key: "rotation_member:" + op.ID + ":" + i.PartID + ":" + i.Code, Code: i.Code, Target: workshopPart(i.PartID),
				Severity: WorkshopWarning, Parameters: map[string]any{"changeId": op.ID, "gearId": op.Target.ID}}
			if i.Blocking {
				issue.Severity = WorkshopBlocking
			}
			if i.Speeds > 0 {
				issue.Parameters["speeds"] = i.Speeds
			}
			if i.DriveSpeeds > 0 {
				issue.Parameters["driveSpeeds"] = i.DriveSpeeds
			}
			preview.Issues = append(preview.Issues, issue)
		}
		// The normalized proposal contains all effects, including those still
		// blocked. Commit rejects the whole batch until every choice is supplied.
		e.Rotation.Approvals = plan.Approvals
		op.Data, err = json.Marshal(e)
		if err != nil {
			return p, err
		}
	}
	if accepted != len(decisions) {
		return p, invalidWorkshop(WorkshopInvalidDecision, nil)
	}
	return p, nil
}
