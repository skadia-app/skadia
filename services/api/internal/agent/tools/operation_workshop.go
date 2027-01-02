package tools

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

// ErrWorkshopOvertaken calls for a new request even if the status now matches.
const ErrWorkshopOvertaken = agent.ToolInputError("The location or status changed after submission. Submit a new request if the change is still needed.")

func (c *operationCall) validateWorkshopReferences() error {
	var in struct {
		Gear      *string  `json:"gear_id"`
		Component *string  `json:"component_id"`
		Parent    *string  `json:"parent_component_id"`
		Interval  *string  `json:"interval_id"`
		Members   []string `json:"component_ids"`
		mountWorkshopPartsArgs
	}
	if json.Unmarshal(c.Args, &in) != nil {
		return agent.ErrToolArguments
	}
	ids := append(in.Members, in.identifiers()...)
	for _, id := range []*string{in.Gear, in.Component, in.Parent, in.Interval} {
		if id != nil {
			ids = append(ids, *id)
		}
	}
	for _, id := range ids {
		if _, canonical, ok := parseStrictUUID(id); !ok || canonical != id {
			return agent.ToolInputError("workshop identifiers must be canonical UUIDs")
		}
	}
	if in.Gear != nil {
		c.subject = workshop.Target{Kind: workshop.GearTarget, ID: *in.Gear}
	}
	if in.Component != nil {
		c.subject = workshop.Target{Kind: workshop.PartTarget, ID: *in.Component}
	}
	return nil
}

// Both passes use the same audit identity, submitted time and tool code.
// Only a matching locked plan may reach the journal. In particular an
// approval for a different effect never becomes a direct change.
func (c *operationCall) runWorkshop(ctx context.Context, deps *WriteExecutionDeps, execute func() (any, error)) (any, error) {
	deps.externalWorkshop = true
	var first string
	for _, preflight := range []bool{true, false} {
		checked := false
		review := database.WorkshopReview{Submitted: c.prepared.RequestedAt, Subject: c.subject, Preflight: preflight}
		review.Allow = func(d database.WorkshopDecision) (bool, error) {
			if checked {
				return false, database.ErrWorkshopInvalid
			}
			checked = true
			return c.reviewWorkshop(d, preflight, &first)
		}
		var result any
		w, err := deps.DB.ReviewWorkshopTx(ctx, deps.Tx, c.UserID, review)
		if err == nil {
			deps.workshop = w
			result, err = execute()
		}
		if err != nil && !errors.Is(err, database.ErrWorkshopPreviewOnly) {
			err = externalWorkshopError(err)
			// An unlocked snapshot can combine reads from different revisions.
			// Confirm a refusal under lock. A newly valid plan has no matching
			// first hash, so it can only be offered for approval.
			if _, input := errors.AsType[agent.ToolInputError](err); preflight && (input || errors.Is(err, agent.ErrToolForbidden)) {
				first = ""
				continue
			}
			return nil, err
		}
		if !checked || (err != nil) != (preflight || c.prepared.PreviewHash != "") {
			return nil, database.ErrWorkshopInvalid
		}
		if !preflight {
			return result, nil
		}
	}
	return nil, database.ErrWorkshopInvalid
}

func (c *operationCall) reviewWorkshop(d database.WorkshopDecision, preflight bool, first *string) (bool, error) {
	preview, err := json.Marshal(d)
	if err != nil {
		return false, err
	}
	evidence, err := json.Marshal([]any{c.Args, preview})
	if err != nil {
		return false, err
	}
	hash := requestFingerprint(c.ToolName, evidence)
	if preflight {
		*first = hash
		return false, nil
	}
	if err := c.refreshWorkshopSummary(d); err != nil {
		return false, err
	}
	direct := c.id == 0 && d.Direct && !c.prepared.NeedsApproval
	approved := c.id != 0 && hash == c.seen
	if hash == *first && (direct || approved) {
		return true, nil
	}
	c.prepared.NeedsApproval = true
	c.prepared.Request, c.prepared.Preview, c.prepared.PreviewHash = c.Args, preview, hash
	return false, nil
}

// The name read while preparing the tool can already be stale, including
// when another editor made the requested change in the meantime.
func (c *operationCall) refreshWorkshopSummary(d database.WorkshopDecision) error {
	if d.SubjectName == "" {
		return nil
	}
	field := "gear"
	if c.subject.Kind == workshop.PartTarget {
		field = "component"
	}
	var params map[string]any
	if err := json.Unmarshal(c.prepared.Params, &params); err != nil {
		return err
	}
	if params[field] == d.SubjectName {
		return nil
	}
	params[field] = d.SubjectName
	raw, err := json.Marshal(params)
	if err != nil {
		return err
	}
	c.prepared.Params = raw
	c.prepared.Summary = workshopSummary(c.ToolName, params).Text
	return nil
}

func externalWorkshopError(err error) error {
	const history = agent.ToolInputError("The workshop cannot apply this change to the recorded history.")
	const inactive = agent.ToolInputError("This change needs an active workshop and confirmed equipment.")
	const invalid = agent.ToolInputError("The workshop cannot use these values. Check the input fields.")
	if e, ok := errors.AsType[*database.WorkshopMountError](err); ok {
		return workshopMountError(e)
	}
	if e, ok := errors.AsType[*database.WorkshopInvalidError](err); ok {
		switch e.Condition {
		case database.WorkshopInvalidTime:
			return agent.ToolInputError("Use a valid workshop date or time that is not in the future.")
		case database.WorkshopInvalidInactive, database.WorkshopInvalidDecided:
			return inactive
		case database.WorkshopInvalidHistory, database.WorkshopInvalidUnsettled:
			return history
		}
		return invalid
	}
	if patch, ok := errors.AsType[*database.GearMetadataPatchError](err); ok {
		return mapGearMetadataPatchError(patch)
	}
	switch {
	case errors.Is(err, database.ErrGearNotEditable), errors.Is(err, database.ErrGearWritePathChanged):
		return inactive
	case errors.Is(err, database.ErrWorkshopTarget), errors.Is(err, database.ErrGearNotFound), errors.Is(err, database.ErrComponentNotFound):
		return agent.ToolInputError("A workshop identifier is unknown or unavailable to this access.")
	case errors.Is(err, database.ErrWorkshopInvalid):
		return invalid
	case database.IsWorkshopPreviewRequired(err):
		reason, _ := database.WorkshopConflictReason(err)
		switch reason {
		case database.WorkshopConflictOvertaken:
			return ErrWorkshopOvertaken
		case database.WorkshopConflictCost:
			return agent.ToolInputError("Use record_receipt for prices if available, or record the cost in Skadia.")
		case database.WorkshopConflictMount:
			return agent.ToolInputError("Use mount_workshop_parts if available, or choose the position in Skadia.")
		case database.WorkshopConflictLimit:
			return agent.ToolInputError("Choose which maintenance or rotation limit to change in Skadia.")
		}
		return history
	}
	return err
}
