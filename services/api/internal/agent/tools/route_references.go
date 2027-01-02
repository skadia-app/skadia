package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// The formats of the stored payloads. An instance reads only its own format.
const (
	placeReferenceVersion   = 1
	previewReferenceVersion = 2
)

// routeReferences hands out and reads the references of one account. A reader
// cannot reach the table, so the account is bound before a tool runs.
type routeReferences interface {
	// issue stores the payloads of one answer together or not at all.
	issue(kind database.RouteReferenceKind, version int, payloads [][]byte) ([]database.RouteReference, error)
	// load returns errNoReference for everything that is no valid reference.
	load(kind database.RouteReferenceKind, version int, id string) (database.RouteReference, error)
}

var (
	errNoReference           = database.ErrRouteReferenceGone
	errReferencesUnavailable = errors.New("route references are not available")
)

type accountReferences struct {
	ctx    context.Context // of the account, with the deadline of the call
	db     *database.DB
	userID string
}

// The answer is complete without references, so storing them may take only a
// small part of the call and ends before the call does.
const (
	issueReferencesTime = 2 * time.Second
	issueReferencesRest = 250 * time.Millisecond
)

func (r accountReferences) issue(kind database.RouteReferenceKind, version int, payloads [][]byte) ([]database.RouteReference, error) {
	if r.db == nil || r.db.Pool == nil {
		return nil, errReferencesUnavailable
	}
	limit := issueReferencesTime
	if deadline, ok := r.ctx.Deadline(); ok {
		limit = min(limit, time.Until(deadline)-issueReferencesRest)
	}
	ctx, cancel := context.WithTimeout(r.ctx, limit)
	defer cancel()
	return r.db.IssueRouteReferences(ctx, r.userID, kind, version, payloads)
}

func (r accountReferences) load(kind database.RouteReferenceKind, version int, id string) (database.RouteReference, error) {
	if r.db == nil || r.db.Pool == nil {
		return database.RouteReference{}, errReferencesUnavailable
	}
	return r.db.RouteReference(r.ctx, r.userID, kind, version, id)
}

func (deps *Deps) references() routeReferences {
	if deps == nil || deps.services == nil || deps.services.references == nil {
		return accountReferences{}
	}
	return deps.services.references
}

// issueReferences stores one value per reference. A failure leaves the caller
// without references, not without an answer.
func issueReferences[V any](deps *Deps, kind database.RouteReferenceKind, version int, values []V) ([]database.RouteReference, bool) {
	payloads := make([][]byte, len(values))
	for i, value := range values {
		raw, err := json.Marshal(value)
		if err != nil {
			return nil, false
		}
		payloads[i] = raw
	}
	refs, err := deps.references().issue(kind, version, payloads)
	if err != nil || len(refs) != len(values) {
		slog.Warn("route references were not issued", "kind", kind, "count", len(values), "error", err)
		return nil, false
	}
	return refs, true
}

func loadReference[V any](deps *Deps, kind database.RouteReferenceKind, version int, id string) (V, database.RouteReference, error) {
	var value V
	if !model.IsCanonicalUUID(id) {
		return value, database.RouteReference{}, errNoReference
	}
	ref, err := deps.references().load(kind, version, id)
	if err != nil && !errors.Is(err, errNoReference) {
		err = fmt.Errorf("route references: %w", err)
	}
	if err != nil {
		return value, ref, err
	}
	if json.Unmarshal(ref.Payload, &value) != nil {
		return value, ref, errNoReference
	}
	return value, ref, nil
}

// placeCandidate is a match of a place search that has no reference yet.
type placeCandidate struct {
	row   map[string]any
	place routeResolverRef
}

// handOutPlaces gives the matches that are shown their references. Without
// them the matches are still an answer, marked as not usable for a route.
func handOutPlaces(deps *Deps, result map[string]any, candidates []placeCandidate) {
	rows := make([]map[string]any, len(candidates))
	places := make([]routeResolverRef, len(candidates))
	for i, c := range candidates {
		rows[i], places[i] = c.row, c.place
	}
	result["candidates"], result["count"] = rows, len(rows)
	if len(rows) == 0 {
		return
	}
	if !deps.handsOutReferences() {
		describePlaces(result, candidates)
		return
	}
	refs, ok := issueReferences(deps, database.RouteReferencePlace, placeReferenceVersion, places)
	if !ok {
		result["refs_unavailable"] = true
		result["next_action"] = "report_that_places_cannot_be_used_for_routes_now"
		return
	}
	for i, ref := range refs {
		rows[i]["ref"] = routeRefPrefix + ref.ID
	}
}

// withServices binds the services of a call to its account.
func (e *ExecutionEnvelope) withServices(ctx context.Context, userID string) *ExecutionEnvelope {
	if e.Deps == nil {
		return e
	}
	bound, deps := *e, *e.Deps
	deps.services = bindReadServices(ctx, e.Deps, userID)
	deps.services.changes = func(requestID string) ([]OperationStatus, error) {
		return e.OperationStatuses(ctx, userID, agent.AccessFrom(ctx), requestID)
	}
	bound.Deps = &deps
	return &bound
}
