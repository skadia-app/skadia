package database

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

// derivedGearMerge is a merge the journal records for a request to the older
// route. Its digest carries what the workshop's own preview returns to its
// client, so the confirmation repeats exactly the previewed request.
type derivedGearMerge struct {
	requestID, revision string
	at                  time.Time
	digest              string
}

func (m derivedGearMerge) String() string {
	return strings.Join([]string{m.requestID, m.revision, strconv.FormatInt(m.at.UnixNano(), 10), m.digest}, ".")
}

func parseDerivedGearMerge(digest string) (m derivedGearMerge, ok bool) {
	parts := strings.Split(digest, ".")
	if len(parts) != 4 {
		return m, false
	}
	at, err := strconv.ParseInt(parts[2], 10, 64)
	return derivedGearMerge{requestID: parts[0], revision: parts[1], at: time.Unix(0, at).UTC(), digest: parts[3]}, err == nil && parts[3] != ""
}

func (m derivedGearMerge) request(primaryID, sourceID string) (WorkshopRequest, error) {
	data, err := json.Marshal(map[string]string{"primaryId": primaryID})
	return WorkshopRequest{RequestID: m.requestID, Revision: m.revision, Digest: m.digest, Changes: []WorkshopChange{
		{Kind: "merge", Target: WorkshopRef{Kind: workshop.GearTarget, ID: sourceID}, At: m.at, Data: data}}}, err
}

// previewGearMergeDerived plans the merge as the workshop does. Obstacles the
// older preview has a name for are its conflicts; any other needs a decision
// or a correction there.
func (db *DB) previewGearMergeDerived(ctx context.Context, userID, primaryID, sourceID string) (GearMergePreview, error) {
	out := GearMergePreview{Conflicts: []string{}, RevokedDeliveryRules: []GearMergeRuleRef{}}
	if primaryID == sourceID {
		return out, ErrGearMergeSelf
	}
	m := derivedGearMerge{requestID: uuid.NewString(), at: time.Now().UTC()}
	var plan WorkshopPreview
	err := db.withWorkshopPreview(ctx, userID, func(tx pgx.Tx, s *workshopSnapshot) error {
		m.revision = s.revision
		r, err := m.request(primaryID, sourceID)
		if err != nil {
			return err
		}
		hash, err := r.hash(userID)
		if err != nil {
			return err
		}
		plan, _, err = s.planRequest(ctx, tx, r, hash)
		return err
	})
	if err != nil {
		return out, db.derivedGearMergeError(ctx, userID, []string{primaryID, sourceID}, err)
	}
	out.MergeSummary = *plan.Merge
	blocking := plan.blocking()
	if len(blocking) == 0 {
		m.digest = plan.Digest
		out.Digest = m.String()
		return out, nil
	}
	for _, issue := range blocking {
		reason := mergeIssueConflicts[issue.Code]
		if reason == "" {
			return out, workshopCompatConflict(plan)
		}
		if !slices.Contains(out.Conflicts, reason) {
			out.Conflicts = append(out.Conflicts, reason)
		}
		if reason == GearMergeConflictRules {
			id, _ := issue.Parameters["ruleId"].(string)
			name, _ := issue.Parameters["name"].(string)
			out.ConflictingRules = append(out.ConflictingRules, GearMergeRuleRef{ID: id, Name: name})
		}
	}
	return out, nil
}

// mergeIssueConflicts names obstacles of a planned merge as the older preview
// does.
var mergeIssueConflicts = map[string]string{
	"mergeType":                    GearMergeConflictType,
	"mergeSharedActivities":        GearMergeConflictActivities,
	"mergeRotation":                GearMergeConflictChainRotation,
	"conversionRotation":           GearMergeConflictChainRotation,
	"conversionRule":               GearMergeConflictRules,
	"conversionProcessing":         GearMergeConflictBusy,
	"conversionRunningJob":         GearMergeConflictBusy,
	"conversionDocumentProcessing": GearMergeConflictBusy,
}

// mergeGearDerived commits the merge digest confirms.
func (db *DB) mergeGearDerived(ctx context.Context, userID, primaryID, sourceID, digest string) (GearMergePreview, error) {
	out := GearMergePreview{Conflicts: []string{}, RevokedDeliveryRules: []GearMergeRuleRef{}}
	if primaryID == sourceID {
		return out, ErrGearMergeSelf
	}
	m, ok := parseDerivedGearMerge(digest)
	if !ok {
		// Confirmed before the account switched to the workshop, if at all.
		return out, &GearMergeConflict{Reason: GearMergeConflictChanged}
	}
	r, err := m.request(primaryID, sourceID)
	if err != nil {
		return out, err
	}
	if _, err := db.CommitWorkshop(ctx, userID, r); err != nil {
		return out, db.derivedGearMergeError(ctx, userID, []string{primaryID, sourceID}, err)
	}
	return out, nil
}

// derivedGearMergeError answers a refused merge as the older route does.
// Equipment the workshop does not know yet can only be a suggestion; it has
// to be confirmed there first.
func (db *DB) derivedGearMergeError(ctx context.Context, userID string, ids []string, err error) error {
	switch {
	case errors.Is(err, ErrWorkshopStale):
		return &GearMergeConflict{Reason: GearMergeConflictChanged}
	case IsWorkshopBusy(err):
		return &GearMergeConflict{Reason: GearMergeConflictBusy}
	case !errors.Is(err, ErrWorkshopTarget):
		return err
	}
	var owned int
	if err := db.Pool.QueryRow(ctx, `SELECT count(*) FROM gear WHERE user_id=$1 AND id=ANY($2::uuid[]) AND `+workshop.NotConvertedSQL, userID, ids).Scan(&owned); err != nil {
		return fmt.Errorf("merge gear: %w", err)
	}
	if owned < len(ids) {
		return ErrGearNotFound
	}
	return workshopConflict(WorkshopConflictHistory)
}
