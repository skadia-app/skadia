package workshop

import (
	"bytes"
	"encoding/json"
	"fmt"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/gear"
)

// An activity supplies a fixed instant when a change is confirmed.
// The operation keeps its original At even when that activity is edited.
type ActivityAnchor struct {
	ActivityID string `json:"activityId"`
	Boundary   string `json:"boundary"`
}

type ReviewDecision struct {
	ActivityID string `json:"activityId"`
	Decision   string `json:"decision"`
}

// Effects holds the changes made together by a single operation. References
// live in typed fields so restoring an archive never rewrites names or notes.
type Effects struct {
	MergedEdit       bool                  `json:"mergedEdit,omitempty"`
	OpeningSelection *OpeningSelection     `json:"openingSelection,omitempty"`
	Merge            *Merge                `json:"merge,omitempty"`
	Rotation         *RotationChange       `json:"rotation,omitempty"`
	Service          *ServiceChange        `json:"service,omitempty"`
	Cost             *CostChange           `json:"cost,omitempty"`
	Conversion       *Conversion           `json:"conversion,omitempty"`
	Actions          []AssemblyAction      `json:"actions,omitempty"`
	Identity         *Identity             `json:"identity,omitempty"`
	Review           *ReviewDecision       `json:"review,omitempty"`
	Catalog          *gear.PersonalCatalog `json:"catalog,omitempty"`
	Anchor           *ActivityAnchor       `json:"anchor,omitempty"`
	Legacy           *Takeover             `json:"legacy,omitempty"`
	Moves            []Move                `json:"moves,omitempty"`
	CrankExchange    string                `json:"crankExchange,omitempty"`
	State            string                `json:"state,omitempty"`
	Zone             string                `json:"zone,omitempty"`
	Reason           string                `json:"reason,omitempty"`
	Since            time.Time             `json:"since,omitzero"`
	Balances         map[Metric]float64    `json:"balances,omitempty"`
	Estimated        bool                  `json:"estimated,omitempty"`
}

// DecodeStrict reads one JSON value and rejects unknown fields and trailing
// data.
func DecodeStrict(data []byte, dst any) error {
	if !json.Valid(data) {
		return fmt.Errorf("invalid JSON")
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	return dec.Decode(dst)
}

func DecodeEffects(op Operation) (Effects, error) {
	var e Effects
	if DecodeStrict(op.Data, &e) != nil || op.Version != 1 {
		return e, fmt.Errorf("invalid payload for operation %q", op.ID)
	}
	if e.CrankExchange != "" && (op.Kind != "status" || op.Target.Kind != PartTarget || e.State != StatusRetired) {
		return e, fmt.Errorf("unexpected crank exchange")
	}
	if e.MergedEdit && !op.supportsMergedEdit() {
		return e, fmt.Errorf("unexpected merged edit")
	}
	if a := e.Anchor; a != nil && (a.ActivityID == "" || (a.Boundary != "start" && a.Boundary != "end") || op.Kind == "takeover" || op.Kind == "cancel" || op.Kind == "zone") {
		return e, fmt.Errorf("invalid activity boundary")
	}
	if (op.Kind == "rotation") != (e.Rotation != nil) {
		return e, fmt.Errorf("unexpected rotation payload")
	}
	if (op.Kind == "service") != (e.Service != nil) || (op.Kind == "cost") != (e.Cost != nil) {
		return e, fmt.Errorf("unexpected maintenance or cost payload")
	}
	if (op.Kind == "catalog") != (e.Catalog != nil) {
		return e, fmt.Errorf("unexpected catalog")
	}
	if (op.Kind == "assignmentReview") != (e.Review != nil) {
		return e, fmt.Errorf("unexpected assignment decision")
	}
	if (op.Kind == "merge") != (e.Merge != nil) {
		return e, fmt.Errorf("unexpected merge")
	}
	if err := e.validateOpening(op); err != nil {
		return e, err
	}
	if (op.Kind == "conversion") != (e.Conversion != nil) {
		return e, fmt.Errorf("unexpected conversion")
	}
	if (op.Kind == "conversion" && e.Conversion.Action == "keep" || op.Kind == "create" || op.Kind == "approve" || op.Kind == "edit") != (e.Identity != nil) {
		return e, fmt.Errorf("unexpected identity")
	}
	if len(e.Actions) > 0 && op.Kind != "work" && op.Kind != "move" {
		return e, fmt.Errorf("unexpected assembly work")
	}
	for _, a := range e.Actions {
		if err := a.validate(); err != nil {
			return e, err
		}
	}
	switch op.Kind {
	case "merge":
		if err := e.Merge.validate(op); err != nil || e.Anchor != nil {
			return e, fmt.Errorf("invalid merge")
		}
	case "rotation":
		if err := e.Rotation.Validate(op); err != nil {
			return e, err
		}
	case "service":
		if err := e.Service.Validate(op); err != nil {
			return e, err
		}
	case "cost":
		if err := e.Cost.Validate(op); err != nil {
			return e, err
		}
	case "conversion":
		if err := e.Conversion.Validate(op.Target); err != nil {
			return e, err
		}
		if op.Supersedes != "" || e.Anchor != nil || e.Identity != nil && (e.Identity.Definition.Target != op.Target || e.Identity.TypeKey != e.Conversion.TypeKey || e.Identity.Scope != e.Conversion.Scope) {
			return e, fmt.Errorf("inconsistent conversion")
		}
	case "work":
		if op.Target.Kind != PartTarget || len(e.Actions) == 0 || e.Actions[0].PartID != op.Target.ID {
			return e, fmt.Errorf("missing work target")
		}
	case "create", "approve", "edit":
		if err := e.validateDeclaration(op); err != nil {
			return e, err
		}
	case "assignmentReview":
		if op.Target.Kind != GearTarget || e.Review.ActivityID == "" || (e.Review.Decision != "approve" && e.Review.Decision != "reject") || op.Supersedes != "" || e.Anchor != nil {
			return e, fmt.Errorf("invalid assignment decision")
		}
	case "catalog":
		if op.Target.Kind != "account" || e.Anchor != nil {
			return e, fmt.Errorf("invalid catalog target")
		}
	case "move":
		if err := e.validateMoves(op); err != nil {
			return e, err
		}
	case "status":
		if e.State == "" || !op.Target.valid() {
			return e, fmt.Errorf("invalid status target")
		}
	case "takeover", "zone":
		if op.Kind == "takeover" && (op.Sequence != 1 || op.Source != "legacy" || e.Legacy == nil || !e.Legacy.At.Equal(op.At)) {
			return e, fmt.Errorf("invalid takeover operation")
		}
		if !ValidZone(e.Zone) || op.Target.Kind != "account" {
			return e, fmt.Errorf("invalid workshop zone")
		}
	case "opening", "share":
		// Checked by validateOpening.
	case "cancel":
		if op.Supersedes == "" {
			return e, fmt.Errorf("missing cancellation target")
		}
	default:
		return e, fmt.Errorf("unknown operation kind %q", op.Kind)
	}
	if (op.Kind != "move" && len(e.Moves) > 0) || (op.Kind != "zone" && op.Kind != "takeover" && e.Zone != "") || (op.Kind != "takeover" && e.Legacy != nil) ||
		(op.Kind != "status" && e.State != "") || (op.Kind != "share" && !e.Since.IsZero()) || (op.Kind != "opening" && e.Estimated) || (op.Kind != "opening" && op.Kind != "share" && len(e.Balances) > 0) {
		return e, fmt.Errorf("unexpected fields for %s", op.Kind)
	}
	return e, nil
}

func RemapOperation(op Operation, resolve ReferenceMapper) (Operation, error) {
	e, err := DecodeEffects(op)
	if err != nil {
		return op, err
	}
	r := remapper{resolve: resolve}
	r.required(op.Target.Kind, &op.Target.ID)
	if i := e.Identity; i != nil {
		i.Definition.Target = op.Target
		r.ref(GearTarget, &i.PresumedGearID)
	}
	if e.Rotation != nil {
		r.nested(e.Rotation.Remap)
	}
	if e.Service != nil {
		r.nested(e.Service.Remap)
	}
	if e.Cost != nil {
		r.nested(e.Cost.Remap)
	}
	if m := e.Merge; m != nil {
		r.ref(op.Target.Kind, &m.PrimaryID)
		r.refs(activityRecord, m.ActivityIDs)
		r.refs(legacyDocument, m.DocumentIDs)
		r.choices(m.EventChoices)
	}
	e.OpeningSelection.remap(&r)
	if e.Conversion != nil {
		r.nested(e.Conversion.Remap)
	}
	if e.Anchor != nil {
		r.ref(activityRecord, &e.Anchor.ActivityID)
	}
	if e.Review != nil {
		r.ref(activityRecord, &e.Review.ActivityID)
	}
	for i := range e.Actions {
		a := &e.Actions[i]
		r.ref(PartTarget, &a.PartID, &a.ParentID, &a.ReplacementPartID)
		r.ref(GearTarget, &a.PurchaseGearID)
		r.tasks(a.TaskIDs)
		r.postings(&a.FundingPostingID)
		for j := range a.PostingIDs {
			r.postings(&a.PostingIDs[j])
		}
	}
	for i := range e.Moves {
		m := &e.Moves[i]
		r.required(PartTarget, &m.PartID)
		r.ref(PartTarget, &m.ParentID)
		r.ref(GearTarget, &m.GearID)
	}
	if e.Legacy != nil {
		r.nested(e.Legacy.remap)
	}
	if r.err != nil {
		return op, r.err
	}
	op.Data, err = json.Marshal(e)
	return op, err
}

func (e Effects) validateDeclaration(op Operation) error {
	i := e.Identity
	if v, ok := i.Attributes[remoteFunctions]; ok && gear.ValidateBuiltinValue(remoteFunctions, v) != nil {
		return fmt.Errorf("invalid remote functions")
	}
	if i.Name == "" || i.TypeKey == "" || i.Definition.Target != op.Target || i.Definition.TypeKey != i.TypeKey ||
		!op.Target.valid() || (i.Condition != "new" && i.Condition != "used") ||
		i.PresumedGearID != "" && (op.Kind != "approve" || op.Target.Kind != PartTarget) ||
		i.ApproveProposal != (op.Kind == "approve") || (op.Kind != "edit" && op.Supersedes != "") {
		return fmt.Errorf("invalid inventory declaration")
	}
	return nil
}

func (e Effects) validateMoves(op Operation) error {
	if len(e.Moves) == 0 || op.Target.Kind != PartTarget {
		return fmt.Errorf("missing mount target")
	}
	found := false
	for _, m := range e.Moves {
		if m.RemoteFunctions != nil && (m.ParentID == "" && m.GearID == "" || gear.ValidateBuiltinValue(remoteFunctions, m.RemoteFunctions) != nil) {
			return fmt.Errorf("invalid remote functions on move")
		}
		found = found || m.PartID == op.Target.ID
	}
	if !found {
		return fmt.Errorf("unrelated mount target")
	}
	return nil
}
