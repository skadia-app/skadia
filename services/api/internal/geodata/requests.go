package geodata

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/osm"
)

// ---------------------------------------------------------------------------
// Area requests (geo_area_requests)
//
// A user asks the admins for a catalogue region or a rectangle with the
// features they need. An admin approves a request by creating an area for
// it (CreateArea / CreateRectangleArea with NewArea.Approve) or by linking
// an existing one (ApproveAreaRequest), or declines it with a note. The
// requester is told about the decision and, once, when the approved area
// finished its first run (NotifyRequestedAreasReady).
//
// The rectangle and the note of a request are visible to admins and to the
// requester only: every function a user reaches filters by user_id.
// ---------------------------------------------------------------------------

// Statuses of an area request (geo_area_requests.status).
const (
	RequestPending   = "pending"
	RequestApproved  = "approved"
	RequestDeclined  = "declined"
	RequestWithdrawn = "withdrawn"
)

// Limits of area requests per user.
const (
	// MaxPendingAreaRequests is the most pending requests a user may have.
	MaxPendingAreaRequests = 5
	// MaxAreaRequestsPerDay is the most requests a user may create in
	// AreaRequestWindow, withdrawn and decided ones included, so that
	// create/withdraw loops cannot notify the admins without bound.
	MaxAreaRequestsPerDay = 10
	// AreaRequestWindow is the window of MaxAreaRequestsPerDay. Withdrawn
	// requests are kept for this long (pruneAreaRequests).
	AreaRequestWindow = 24 * time.Hour
	// DecidedAreaRequestRetention is how long a decided request (with its
	// notes) is kept after the decision (pruneAreaRequests).
	DecidedAreaRequestRetention = 180 * 24 * time.Hour
	// MaxAreaRequestNote bounds the note of a request and of a decision in
	// characters (the table's CHECK).
	MaxAreaRequestNote = 1000
)

// Notification message keys of area requests (category
// NotificationCategory). Params:
//   - created (to every active admin): request_id, kind, region_id, iso,
//     label (the region's label for a catalogue request, else ""),
//     features.
//   - declined (to the requester): the params of created plus note (the
//     decision note, "" without one).
//   - approved (to the requester): the params of created plus note and the
//     naming of the area ({label, kind, region_id, iso, label_default}
//     under "area"; no area id, users get none).
//   - ready (to the requester, once): the params of approved plus outcome
//     ("ok" or "failed").
const (
	NotifyAreaRequestCreated  = "notifications.geodata.requestCreated"
	NotifyAreaRequestApproved = "notifications.geodata.requestApproved"
	NotifyAreaRequestDeclined = "notifications.geodata.requestDeclined"
	NotifyAreaRequestReady    = "notifications.geodata.requestAreaReady"
)

// Outcomes of the first run of a requested area (param outcome of
// NotifyAreaRequestReady).
const (
	FirstRunOK     = "ok"
	FirstRunFailed = "failed"
)

// Error codes of area request validation (API 422 bodies) besides the
// rectangle (CodeBBoxInvalid), region (ErrUnknownRegion) and feature codes.
const (
	// CodeRequestNoteTooLong: the note has more than MaxAreaRequestNote
	// characters; params {max}.
	CodeRequestNoteTooLong = "note_too_long"
	// CodeRequestKindInvalid: kind is neither catalog nor bbox, or the
	// fields do not fit it.
	CodeRequestKindInvalid = "request_kind_invalid"
	// CodeFeaturesAvailable: the requested catalogue region is an area
	// that has every requested feature already; params {features} (the
	// area's features).
	CodeFeaturesAvailable = "features_already_available"
)

// States of the area an approved request is linked to
// (AreaRequest.AreaState), derived on read from the area.
const (
	RequestAreaPreparing = "preparing"
	RequestAreaReady     = "ready"
	RequestAreaFailed    = "failed"
)

var (
	// ErrRequestNotFound: no such request (for a user: none of theirs).
	ErrRequestNotFound = errors.New("geodata: area request not found")
	// ErrRequestNotPending: the request was decided or withdrawn already.
	ErrRequestNotPending = errors.New("geodata: area request is not pending")
	// ErrRequestLimit: the user has MaxPendingAreaRequests pending requests.
	ErrRequestLimit = errors.New("geodata: too many pending area requests")
	// ErrRequestRate: the user created MaxAreaRequestsPerDay requests within
	// AreaRequestWindow.
	ErrRequestRate = errors.New("geodata: too many area requests within 24 hours")
	// ErrRequestDuplicate: the user has a pending request for the same
	// catalogue region or the same rectangle.
	ErrRequestDuplicate = errors.New("geodata: a pending request for this region or rectangle exists")
	// ErrRequestAreaMissing: the area an approval links does not exist.
	ErrRequestAreaMissing = errors.New("geodata: the area to link does not exist")
)

// RequestRateError is the ErrRequestRate CreateAreaRequest returns: it tells
// when the oldest request counted in AreaRequestWindow leaves the window and
// a new request fits again. It wraps ErrRequestRate.
type RequestRateError struct {
	// RetryAfter is the time until the oldest counted request leaves the
	// window, at least one second.
	RetryAfter time.Duration
}

func (e *RequestRateError) Error() string { return ErrRequestRate.Error() }

// Unwrap makes errors.Is(err, ErrRequestRate) hold.
func (e *RequestRateError) Unwrap() error { return ErrRequestRate }

// AreaRequest is a stored area request.
type AreaRequest struct {
	ID       string
	UserID   string
	Kind     string // AreaKindCatalog or AreaKindBBox
	RegionID string // catalogue requests
	BBox     *BBox  // rectangle requests
	Features []Feature
	Note     string
	Status   string
	// DecidedBy is the deciding admin; never shown to the requester.
	DecidedBy          *string
	DecidedAt          *time.Time
	DecisionNote       *string
	AreaID             *string
	FirstRunNotifiedAt *time.Time
	CreatedAt          time.Time
	// AreaLabel is the label of the linked area (nil without one); filled
	// by the list functions.
	AreaLabel *string
	// AreaState is how the linked area of an approved request stands
	// (RequestAreaPreparing, RequestAreaReady, RequestAreaFailed); "" without
	// a linked area. Filled by the list functions.
	AreaState string
}

// AreaRequester names the user of a request in the admin list.
type AreaRequester struct {
	ID          string
	Username    string
	DisplayName *string
	// Deleted marks an account in its deletion period (users.deleted_at):
	// it can still be restored, and its requests go with it otherwise.
	Deleted bool
}

// AdminAreaRequest is a request as the admins see it.
type AdminAreaRequest struct {
	AreaRequest
	Requester AreaRequester
}

const requestCols = `r.id::text, r.user_id::text, r.kind, r.region_id, r.min_lon, r.min_lat, r.max_lon, r.max_lat,
	r.features, r.note, r.status, r.decided_by::text, r.decided_at, r.decision_note, r.area_id,
	r.first_run_notified_at, r.created_at`

func requestDest(r *AreaRequest, regionID **string, bbox *[4]*float64, features *[]string) []any {
	return []any{&r.ID, &r.UserID, &r.Kind, regionID, &bbox[0], &bbox[1], &bbox[2], &bbox[3],
		features, &r.Note, &r.Status, &r.DecidedBy, &r.DecidedAt, &r.DecisionNote, &r.AreaID,
		&r.FirstRunNotifiedAt, &r.CreatedAt}
}

func finishRequest(r *AreaRequest, regionID *string, bbox [4]*float64, features []string) {
	if regionID != nil {
		r.RegionID = *regionID
	}
	if bbox[0] != nil && bbox[1] != nil && bbox[2] != nil && bbox[3] != nil {
		r.BBox = &BBox{MinLon: *bbox[0], MinLat: *bbox[1], MaxLon: *bbox[2], MaxLat: *bbox[3]}
	}
	r.Features = make([]Feature, 0, len(features))
	for _, f := range features {
		r.Features = append(r.Features, Feature(f))
	}
}

func scanRequest(row pgx.Row, extra ...any) (AreaRequest, error) {
	var (
		r        AreaRequest
		regionID *string
		bbox     [4]*float64
		features []string
	)
	if err := row.Scan(append(requestDest(&r, &regionID, &bbox, &features), extra...)...); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return AreaRequest{}, ErrRequestNotFound
		}
		return AreaRequest{}, err
	}
	finishRequest(&r, regionID, bbox, features)
	return r, nil
}

// NewAreaRequest is a request a user creates.
type NewAreaRequest struct {
	UserID   string
	Kind     string // AreaKindCatalog (RegionID) or AreaKindBBox (BBox)
	RegionID string
	BBox     *BBox
	Features []string
	Note     string
}

// validateAreaRequest checks n as the rules of areas check an admin's add:
// an offered catalogue region (ErrUnknownRegion) or a rectangle within
// ValidateRectangle(maxSqDeg) (*AreaError CodeBBoxInvalid), features
// through ValidateFeatures with configured (*FeatureError), and a note of
// at most MaxAreaRequestNote characters. It returns the features and the
// trimmed note.
func validateAreaRequest(n NewAreaRequest, maxSqDeg float64, configured func(capability string) bool) ([]Feature, string, error) {
	switch n.Kind {
	case AreaKindCatalog:
		if n.BBox != nil {
			return nil, "", &AreaError{Code: CodeRequestKindInvalid, Message: "a catalogue request has no bbox"}
		}
		r, ok := osm.RegionByID(n.RegionID)
		if !ok || !ValidID(n.RegionID) || r.SourceMissing {
			return nil, "", fmt.Errorf("%w: %q", ErrUnknownRegion, n.RegionID)
		}
	case AreaKindBBox:
		if n.RegionID != "" {
			return nil, "", &AreaError{Code: CodeRequestKindInvalid, Message: "a rectangle request has no region_id"}
		}
		if n.BBox == nil {
			return nil, "", &AreaError{Code: CodeBBoxInvalid,
				Params:  map[string]any{"rule": RectangleRuleRange, "max_sq_deg": maxSqDeg},
				Message: "rectangle: bbox is required"}
		}
		if err := n.BBox.ValidateRectangle(maxSqDeg); err != nil {
			return nil, "", err
		}
	default:
		return nil, "", &AreaError{Code: CodeRequestKindInvalid,
			Message: fmt.Sprintf("kind must be %q or %q", AreaKindCatalog, AreaKindBBox)}
	}
	fs, err := ValidateFeatures(n.Features, configured)
	if err != nil {
		return nil, "", err
	}
	note, err := requestNote(n.Note)
	if err != nil {
		return nil, "", err
	}
	return SortFeatures(fs), note, nil
}

// requestNote trims a note and checks its length.
func requestNote(s string) (string, error) {
	s = strings.TrimSpace(s)
	if utf8.RuneCountInString(s) > MaxAreaRequestNote {
		return "", &AreaError{Code: CodeRequestNoteTooLong, Params: map[string]any{"max": MaxAreaRequestNote},
			Message: fmt.Sprintf("the note must have at most %d characters", MaxAreaRequestNote)}
	}
	return s, nil
}

// lockUserRequests serializes the request writes of one user (the limits
// are counted under it) in every process.
func lockUserRequests(ctx context.Context, tx pgx.Tx, userID string) error {
	_, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('geo_area_requests:' || $1, 0))`, userID)
	return err
}

// CreateAreaRequest stores a pending request of n.UserID after validating
// it (validateAreaRequest with maxSqDeg, the setting
// geodata.max_bbox_sq_deg, and configured, the server's capabilities) and
// notifies every active admin (NotifyAreaRequestCreated) in the same
// transaction. A catalogue region that is an area with every requested
// feature already is refused (*AreaError CodeFeaturesAvailable). Under a
// per-user advisory lock it prunes old requests (pruneAreaRequests), refuses
// a duplicate of a pending request of the user for the same region or
// rectangle (ErrRequestDuplicate) and enforces the limits: ErrRequestLimit at
// MaxPendingAreaRequests pending requests, ErrRequestRate (as
// *RequestRateError) at MaxAreaRequestsPerDay requests created within
// AreaRequestWindow.
func CreateAreaRequest(ctx context.Context, db DB, n NewAreaRequest, maxSqDeg float64,
	configured func(capability string) bool) (AreaRequest, error) {
	fs, note, err := validateAreaRequest(n, maxSqDeg, configured)
	if err != nil {
		return AreaRequest{}, err
	}
	var regionID *string
	var minLon, minLat, maxLon, maxLat *float64
	if n.Kind == AreaKindCatalog {
		regionID = &n.RegionID
	} else {
		minLon, minLat, maxLon, maxLat = &n.BBox.MinLon, &n.BBox.MinLat, &n.BBox.MaxLon, &n.BBox.MaxLat
	}
	var out AreaRequest
	err = pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error {
		if n.Kind == AreaKindCatalog {
			if err := checkFeaturesMissing(ctx, tx, n.RegionID, fs); err != nil {
				return err
			}
		}
		if err := lockUserRequests(ctx, tx, n.UserID); err != nil {
			return err
		}
		if err := pruneAreaRequests(ctx, tx); err != nil {
			return err
		}
		var duplicate bool
		if err := tx.QueryRow(ctx, `
			SELECT EXISTS (SELECT 1 FROM geo_area_requests
			 WHERE user_id = $1 AND status = 'pending' AND kind = $2
			   AND region_id IS NOT DISTINCT FROM $3
			   AND min_lon IS NOT DISTINCT FROM $4 AND min_lat IS NOT DISTINCT FROM $5
			   AND max_lon IS NOT DISTINCT FROM $6 AND max_lat IS NOT DISTINCT FROM $7)`,
			n.UserID, n.Kind, regionID, minLon, minLat, maxLon, maxLat).Scan(&duplicate); err != nil {
			return fmt.Errorf("look for a duplicate area request: %w", err)
		}
		if duplicate {
			return ErrRequestDuplicate
		}
		var pending, recent int
		var retrySecs *float64
		if err := tx.QueryRow(ctx, `
			SELECT count(*) FILTER (WHERE status = 'pending'),
			       count(*) FILTER (WHERE created_at > now() - make_interval(secs => $2)),
			       extract(epoch FROM min(created_at) FILTER (WHERE created_at > now() - make_interval(secs => $2))
			                          + make_interval(secs => $2) - now())::float8
			  FROM geo_area_requests WHERE user_id = $1`,
			n.UserID, AreaRequestWindow.Seconds()).Scan(&pending, &recent, &retrySecs); err != nil {
			return fmt.Errorf("count area requests: %w", err)
		}
		if pending >= MaxPendingAreaRequests {
			return ErrRequestLimit
		}
		if recent >= MaxAreaRequestsPerDay {
			retry := time.Second
			if retrySecs != nil {
				retry = max(retry, time.Duration(math.Ceil(*retrySecs))*time.Second)
			}
			return &RequestRateError{RetryAfter: retry}
		}
		out, err = scanRequest(tx.QueryRow(ctx, `
			INSERT INTO geo_area_requests AS r (user_id, kind, region_id, min_lon, min_lat, max_lon, max_lat, features, note)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
			RETURNING `+requestCols,
			n.UserID, n.Kind, regionID, minLon, minLat, maxLon, maxLat, FeatureStrings(fs), note))
		if err != nil {
			return fmt.Errorf("insert area request: %w", err)
		}
		_, err = database.NotifyAdminsKeyed(ctx, tx, NotificationCategory, "New area request", "",
			NotifyAreaRequestCreated, requestParams(out))
		return err
	})
	if err != nil {
		return AreaRequest{}, err
	}
	return out, nil
}

// checkFeaturesMissing refuses a request for catalogue region regionID when
// that region is an area (not being removed) that has every feature of fs
// already: *AreaError CodeFeaturesAvailable with the area's features.
func checkFeaturesMissing(ctx context.Context, q Querier, regionID string, fs []Feature) error {
	a, err := GetArea(ctx, q, regionID)
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if a.HasOp(OpDelete) || slices.ContainsFunc(fs, func(f Feature) bool { return !slices.Contains(a.Features, f) }) {
		return nil
	}
	return &AreaError{Code: CodeFeaturesAvailable,
		Params:  map[string]any{"features": FeatureStrings(SortFeatures(a.Features))},
		Message: "the region is an area with every requested feature already"}
}

// pruneAreaRequests removes, for every user, withdrawn requests created
// more than AreaRequestWindow ago (MaxAreaRequestsPerDay no longer counts
// them) and decided requests whose decision is older than
// DecidedAreaRequestRetention. CreateAreaRequest and every reconcile run
// call it.
func pruneAreaRequests(ctx context.Context, q Querier) error {
	return dbaccount.OnSystem(ctx, q, dbaccount.Maps, func(ctx context.Context) error {
		if _, err := q.Exec(ctx, `
			DELETE FROM geo_area_requests
			 WHERE (status = 'withdrawn' AND created_at <= now() - make_interval(secs => $1))
			    OR (status IN ('approved', 'declined') AND decided_at <= now() - make_interval(secs => $2))`,
			AreaRequestWindow.Seconds(), DecidedAreaRequestRetention.Seconds()); err != nil {
			return fmt.Errorf("prune area requests: %w", err)
		}
		return nil
	})
}

// requestParams returns the notification params that name request r:
// request_id, kind, region_id, iso, label (the region's label of a
// catalogue request, else "") and features. The rectangle and the note are
// left out.
func requestParams(r AreaRequest) map[string]any {
	params := map[string]any{"request_id": r.ID, "kind": r.Kind, "region_id": nil, "iso": []string{},
		"label": "", "features": FeatureStrings(r.Features)}
	if r.Kind == AreaKindCatalog {
		params["region_id"] = r.RegionID
		if reg, ok := osm.RegionByID(r.RegionID); ok {
			params["label"] = reg.Label
			if reg.ISO != nil {
				params["iso"] = slices.Clone(reg.ISO)
			}
		}
	}
	return params
}

// requestListSelect selects requests with the label of their linked area.
const requestListSelect = `SELECT ` + requestCols + `, a.label FROM geo_area_requests r
	LEFT JOIN geo_areas a ON a.id = r.area_id`

// ListOwnAreaRequests returns userID's requests, newest first; withdrawn
// requests are left out. The state of a linked area is derived with checks
// (fillAreaStates).
func ListOwnAreaRequests(ctx context.Context, q Querier, userID string, checks ...FirstRunCheck) ([]AreaRequest, error) {
	rows, err := q.Query(ctx, requestListSelect+`
		WHERE r.user_id = $1 AND r.status <> 'withdrawn'
		ORDER BY r.created_at DESC, r.id`, userID)
	if err != nil {
		return nil, fmt.Errorf("list area requests: %w", err)
	}
	out := []AreaRequest{}
	for rows.Next() {
		var label *string
		r, err := scanRequest(rows, &label)
		if err != nil {
			rows.Close()
			return nil, err
		}
		r.AreaLabel = label
		out = append(out, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	reqs := make([]*AreaRequest, len(out))
	for i := range out {
		reqs[i] = &out[i]
	}
	if err := fillAreaStates(ctx, q, checks, reqs); err != nil {
		return nil, err
	}
	return out, nil
}

// fillAreaStates sets AreaState of every approved request of reqs that is
// linked to an area (requestAreaState with checks); the areas are read in
// one query.
func fillAreaStates(ctx context.Context, q Querier, checks []FirstRunCheck, reqs []*AreaRequest) error {
	var ids []string
	for _, r := range reqs {
		if r.Status == RequestApproved && r.AreaID != nil && !slices.Contains(ids, *r.AreaID) {
			ids = append(ids, *r.AreaID)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	rows, err := q.Query(ctx, `SELECT `+areaCols+` FROM geo_areas a WHERE a.id = ANY($1::text[])`, ids)
	if err != nil {
		return fmt.Errorf("read the areas of area requests: %w", err)
	}
	areas := make(map[string]Area, len(ids))
	for rows.Next() {
		a, err := scanArea(rows)
		if err != nil {
			rows.Close()
			return err
		}
		areas[a.ID] = a
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	states := make(map[string]string, len(areas))
	for id, a := range areas {
		if states[id], err = requestAreaState(ctx, q, a, checks); err != nil {
			return err
		}
	}
	for _, r := range reqs {
		if r.Status == RequestApproved && r.AreaID != nil {
			r.AreaState = states[*r.AreaID]
		}
	}
	return nil
}

// adminRequestSelect selects requests with their requester and the label
// of their linked area.
const adminRequestSelect = `SELECT ` + requestCols + `, a.label, u.username, u.display_name, u.deleted_at IS NOT NULL
	  FROM geo_area_requests r
	  JOIN users u ON u.id = r.user_id
	  LEFT JOIN geo_areas a ON a.id = r.area_id`

func scanAdminRequest(row pgx.Row) (AdminAreaRequest, error) {
	var (
		label    *string
		username string
		display  *string
		deleted  bool
	)
	r, err := scanRequest(row, &label, &username, &display, &deleted)
	if err != nil {
		return AdminAreaRequest{}, err
	}
	r.AreaLabel = label
	return AdminAreaRequest{AreaRequest: r,
		Requester: AreaRequester{ID: r.UserID, Username: username, DisplayName: display, Deleted: deleted}}, nil
}

// Page sizes of the admin list of area requests.
const (
	DefaultAreaRequestPage = 50
	MaxAreaRequestPage     = 200
)

// ErrRequestCursor: the cursor of the admin list is malformed.
var ErrRequestCursor = errors.New("geodata: invalid area request cursor")

// AreaRequestListOptions selects a page of the admin list.
type AreaRequestListOptions struct {
	// Status filters by one status; "" lists all but the withdrawn ones.
	// An unknown status lists nothing.
	Status string
	// Limit is the page size, 1..MaxAreaRequestPage; anything else is
	// DefaultAreaRequestPage.
	Limit int
	// Cursor continues after the page that returned it; "" starts at the
	// top.
	Cursor string
}

// requestCursor is the position after the last request of a page: its
// group (0 pending, 1 decided), its sort time (created_at of a pending
// request, decided_at of a decided one) and its id.
type requestCursor struct {
	Group int       `json:"g"`
	At    time.Time `json:"t"`
	ID    string    `json:"id"`
}

func (c requestCursor) encode() string {
	b, _ := json.Marshal(c)
	return base64.RawURLEncoding.EncodeToString(b)
}

func parseRequestCursor(s string) (*requestCursor, error) {
	if s == "" {
		return nil, nil
	}
	b, err := base64.RawURLEncoding.DecodeString(s)
	var c requestCursor
	if err != nil || json.Unmarshal(b, &c) != nil || (c.Group != 0 && c.Group != 1) || c.At.IsZero() ||
		!validRequestID(c.ID) {
		return nil, ErrRequestCursor
	}
	return &c, nil
}

// ListAreaRequests returns a page of the requests of every user for the
// admins with their requester: pending requests first (oldest first), then
// the decided ones (newest decision first). The state of a linked area is
// derived with checks (fillAreaStates). The second result continues the
// list (opts.Cursor of the next page); "" on the last page.
// ErrRequestCursor for a malformed cursor.
func ListAreaRequests(ctx context.Context, q Querier, opts AreaRequestListOptions,
	checks ...FirstRunCheck) ([]AdminAreaRequest, string, error) {
	limit := opts.Limit
	if limit < 1 || limit > MaxAreaRequestPage {
		limit = DefaultAreaRequestPage
	}
	cur, err := parseRequestCursor(opts.Cursor)
	if err != nil {
		return nil, "", err
	}
	var (
		group *int
		at    *time.Time
		after *string
	)
	if cur != nil {
		group, at, after = &cur.Group, &cur.At, &cur.ID
	}
	rows, err := q.Query(ctx, adminRequestSelect+`
		 WHERE CASE WHEN $1 = '' THEN r.status <> 'withdrawn' ELSE r.status = $1 END
		   AND CASE
		         WHEN $2::int IS NULL THEN true
		         WHEN $2 = 0 THEN r.status <> 'pending' OR (r.created_at, r.id) > ($3::timestamptz, $4::uuid)
		         ELSE r.status <> 'pending' AND (r.decided_at, r.id) < ($3::timestamptz, $4::uuid)
		       END
		 ORDER BY r.status <> 'pending',
		          CASE WHEN r.status = 'pending' THEN r.created_at END,
		          CASE WHEN r.status = 'pending' THEN r.id END,
		          r.decided_at DESC, r.id DESC
		 LIMIT $5`, opts.Status, group, at, after, limit+1)
	if err != nil {
		return nil, "", fmt.Errorf("list area requests: %w", err)
	}
	out := []AdminAreaRequest{}
	for rows.Next() {
		r, err := scanAdminRequest(rows)
		if err != nil {
			rows.Close()
			return nil, "", err
		}
		out = append(out, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, "", err
	}
	next := ""
	if len(out) > limit {
		out = out[:limit]
		last := out[limit-1]
		c := requestCursor{At: last.CreatedAt, ID: last.ID}
		if last.Status != RequestPending && last.DecidedAt != nil {
			c = requestCursor{Group: 1, At: *last.DecidedAt, ID: last.ID}
		}
		next = c.encode()
	}
	reqs := make([]*AreaRequest, len(out))
	for i := range out {
		reqs[i] = &out[i].AreaRequest
	}
	if err := fillAreaStates(ctx, q, checks, reqs); err != nil {
		return nil, "", err
	}
	return out, next, nil
}

// GetAdminAreaRequest returns request id as the admins see it;
// ErrRequestNotFound when it does not exist.
func GetAdminAreaRequest(ctx context.Context, q Querier, id string) (AdminAreaRequest, error) {
	if !validRequestID(id) {
		return AdminAreaRequest{}, ErrRequestNotFound
	}
	return scanAdminRequest(q.QueryRow(ctx, adminRequestSelect+` WHERE r.id = $1::uuid`, id))
}

// WithdrawAreaRequest withdraws userID's pending request id. The row stays
// (status withdrawn) for AreaRequestWindow (pruneAreaRequests), so that
// MaxAreaRequestsPerDay counts it. ErrRequestNotFound when the request is
// not the user's (or does not exist), ErrRequestNotPending when it is not
// pending.
func WithdrawAreaRequest(ctx context.Context, db DB, userID, id string) error {
	if !validRequestID(id) {
		return ErrRequestNotFound
	}
	return pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error {
		var status string
		err := tx.QueryRow(ctx, `
			SELECT status FROM geo_area_requests WHERE id = $1::uuid AND user_id = $2 FOR UPDATE`,
			id, userID).Scan(&status)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrRequestNotFound
		}
		if err != nil {
			return fmt.Errorf("read area request: %w", err)
		}
		if status != RequestPending {
			return ErrRequestNotPending
		}
		_, err = tx.Exec(ctx, `UPDATE geo_area_requests SET status = 'withdrawn' WHERE id = $1::uuid`, id)
		return err
	})
}

// validRequestID reports whether id can name a request (a uuid); other ids
// are answered with ErrRequestNotFound.
func validRequestID(id string) bool {
	_, err := uuid.Parse(id)
	return err == nil
}

// lockRequest reads request id for update.
func lockRequest(ctx context.Context, tx pgx.Tx, id string) (AreaRequest, error) {
	if !validRequestID(id) {
		return AreaRequest{}, ErrRequestNotFound
	}
	return scanRequest(tx.QueryRow(ctx, `SELECT `+requestCols+` FROM geo_area_requests r
		WHERE r.id = $1::uuid FOR UPDATE`, id))
}

// DeclineAreaRequest declines the pending request id for adminID with an
// optional note and notifies the requester (NotifyAreaRequestDeclined) in
// the same transaction. ErrRequestNotFound, ErrRequestNotPending, or an
// *AreaError CodeRequestNoteTooLong.
func DeclineAreaRequest(ctx context.Context, db DB, id, adminID, note string) (AreaRequest, error) {
	note, err := requestNote(note)
	if err != nil {
		return AreaRequest{}, err
	}
	var out AreaRequest
	err = pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error {
		r, err := lockRequest(ctx, tx, id)
		if err != nil {
			return err
		}
		if r.Status != RequestPending {
			return ErrRequestNotPending
		}
		out, err = scanRequest(tx.QueryRow(ctx, `
			UPDATE geo_area_requests r
			   SET status = 'declined', decided_by = $2::uuid, decided_at = now(), decision_note = NULLIF($3, '')
			 WHERE r.id = $1::uuid
			RETURNING `+requestCols, id, adminID, note))
		if err != nil {
			return fmt.Errorf("decline area request: %w", err)
		}
		params := requestParams(out)
		params["note"] = note
		return database.NotifyUserKeyed(ctx, tx, out.UserID, NotificationCategory, "Area request declined", "",
			NotifyAreaRequestDeclined, params)
	})
	if err != nil {
		return AreaRequest{}, err
	}
	return out, nil
}

// RequestApproval approves a pending request with the area an admin
// creates (NewArea.Approve): CreateArea sets the request approved in the
// transaction that inserts the area.
type RequestApproval struct {
	RequestID string
	AdminID   string
	Note      string
}

// lockPendingRequest reads request id for update and refuses one that is
// not pending; the CreateArea path calls it before inserting the area.
func lockPendingRequest(ctx context.Context, tx pgx.Tx, id string) error {
	r, err := lockRequest(ctx, tx, id)
	if err != nil {
		return err
	}
	if r.Status != RequestPending {
		return ErrRequestNotPending
	}
	return nil
}

// requesterAreaParams names area a in a notification to a requester: the
// naming of changeSubject.params without the area id, which users never
// get.
func requesterAreaParams(a Area) map[string]any {
	params := changeSubject{}.of(a).params()
	delete(params, "area_id")
	return params
}

// approveLocked sets the locked, pending request id approved with area a
// and notifies the requester (NotifyAreaRequestApproved).
func approveLocked(ctx context.Context, tx pgx.Tx, id, adminID, note string, a Area) (AreaRequest, error) {
	out, err := scanRequest(tx.QueryRow(ctx, `
		UPDATE geo_area_requests r
		   SET status = 'approved', decided_by = $2::uuid, decided_at = now(), decision_note = NULLIF($3, ''), area_id = $4
		 WHERE r.id = $1::uuid
		RETURNING `+requestCols, id, adminID, note, a.ID))
	if err != nil {
		return AreaRequest{}, fmt.Errorf("approve area request: %w", err)
	}
	params := requestParams(out)
	params["note"] = note
	params["area"] = requesterAreaParams(a)
	if err := database.NotifyUserKeyed(ctx, tx, out.UserID, NotificationCategory, "Area request approved: "+a.Label, "",
		NotifyAreaRequestApproved, params); err != nil {
		return AreaRequest{}, err
	}
	return out, nil
}

// ApproveAreaRequest approves request id for adminID by linking the
// existing area areaID, with an optional note, and notifies the requester.
// It is idempotent: a request already approved with areaID is returned as
// it is, without a further notification. ErrRequestNotFound,
// ErrRequestAreaMissing (no such area, or one being deleted),
// ErrRequestNotPending (declined, withdrawn or approved with another area),
// *AreaError CodeRequestNoteTooLong. The second result reports whether this
// call approved the request.
func ApproveAreaRequest(ctx context.Context, db DB, id, adminID, areaID, note string) (AreaRequest, bool, error) {
	note, err := requestNote(note)
	if err != nil {
		return AreaRequest{}, false, err
	}
	var (
		out     AreaRequest
		changed bool
	)
	err = pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error {
		r, err := lockRequest(ctx, tx, id)
		if err != nil {
			return err
		}
		if r.Status == RequestApproved && r.AreaID != nil && *r.AreaID == areaID {
			out = r
			return nil
		}
		if r.Status != RequestPending {
			return ErrRequestNotPending
		}
		if !ValidID(areaID) {
			return ErrRequestAreaMissing
		}
		// FOR SHARE keeps the area from being removed before the link
		// commits.
		a, err := scanArea(tx.QueryRow(ctx, `SELECT `+areaCols+` FROM geo_areas a WHERE a.id = $1 FOR SHARE`, areaID))
		if errors.Is(err, ErrNotFound) || (err == nil && a.HasOp(OpDelete)) {
			return ErrRequestAreaMissing
		}
		if err != nil {
			return err
		}
		out, err = approveLocked(ctx, tx, id, adminID, note, a)
		changed = err == nil
		return err
	})
	if err != nil {
		return AreaRequest{}, false, err
	}
	return out, changed, nil
}

// ---------------------------------------------------------------------------
// First run of a requested area
// ---------------------------------------------------------------------------

// FirstRunCheck reports whether the work of features another task serves
// (not geodata.reconcile) settled for area a, and whether it failed. A
// check that has nothing to do for a reports settled.
type FirstRunCheck func(ctx context.Context, q Querier, a Area) (settled, failed bool, err error)

// reconcileSettled reports whether the reconcile work of a settled: no run
// holds it and either its current revision is applied (ok) or its last
// attempt failed (failed). An area being deleted never settles.
func reconcileSettled(a Area) (settled, failed bool) {
	if a.WorkingJobID != nil || a.HasOp(OpDelete) {
		return false, false
	}
	return reconcileOutcome(a)
}

// reconcileOutcome is reconcileSettled without its guards: the current
// revision applied (settled, ok), else a failed last attempt (settled,
// failed), else not settled.
func reconcileOutcome(a Area) (settled, failed bool) {
	if a.AppliedRev >= 1 && a.AppliedRev == a.DesiredRev {
		return true, false
	}
	if a.LastError != nil && a.LastError.Code != CodeNoData {
		return true, true
	}
	return false, false
}

// applyFirstRunChecks adds checks to the verdict of a's reconcile work: an
// unsettled check keeps a from settling, a failed one fails it. Nothing is
// checked while the reconcile work has not settled.
func applyFirstRunChecks(ctx context.Context, q Querier, a Area, settled, failed bool,
	checks []FirstRunCheck) (bool, bool, error) {
	for _, check := range checks {
		if !settled {
			break
		}
		s, f, err := check(ctx, q, a)
		if err != nil {
			return false, false, err
		}
		settled = settled && s
		failed = failed || f
	}
	return settled, failed, nil
}

// requestAreaState derives how area a, linked to an approved request,
// stands for its requester (reconcileOutcome and checks as
// NotifyRequestedAreasReady applies them): ready once its current revision
// is applied and every check settled without failure, failed when its last
// attempt or a check failed, preparing otherwise. A run refreshing an
// applied area keeps it ready, since its data stays served; a run working
// on a revision not applied yet shows preparing, also after an earlier
// failure.
func requestAreaState(ctx context.Context, q Querier, a Area, checks []FirstRunCheck) (string, error) {
	settled, failed := reconcileOutcome(a)
	if a.WorkingJobID != nil && (!settled || failed) {
		return RequestAreaPreparing, nil
	}
	settled, failed, err := applyFirstRunChecks(ctx, q, a, settled, failed, checks)
	switch {
	case err != nil:
		return "", err
	case !settled:
		return RequestAreaPreparing, nil
	case failed:
		return RequestAreaFailed, nil
	}
	return RequestAreaReady, nil
}

// NotifyRequestedAreasReady tells the requesters of approved requests whose
// linked area finished its first run: every feature of the area settled
// (reconcile work applied or failed, and every check of checks settled).
// Each request is notified once (NotifyAreaRequestReady with outcome "ok",
// or "failed" when any part failed): first_run_notified_at is set in the
// transaction that stores the notification, under a row lock, so callers in
// several processes never notify twice. areaIDs limits the requests to
// those areas; nil checks every area with a request still due. It returns
// how many requesters it notified.
//
// geodata.reconcile calls it at the end of every run with
// ReconcileConfig.FirstRunChecks; a task that serves a feature reconcile
// does not serve calls it at the end of its runs with the same checks
// (geodata.offline_map through OfflineConfig.AfterRun, with OfflineFirstRunCheck),
// so whichever task finishes last notifies.
func NotifyRequestedAreasReady(ctx context.Context, db DB, areaIDs []string, checks ...FirstRunCheck) (int, error) {
	notified := 0
	err := pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error {
		notified = 0
		rows, err := tx.Query(ctx, `
			SELECT r.id::text, r.user_id::text, r.area_id, r.kind, r.region_id, r.features, r.decision_note
			  FROM geo_area_requests r
			 WHERE r.status = 'approved' AND r.first_run_notified_at IS NULL AND r.area_id IS NOT NULL
			   AND ($1 OR r.area_id = ANY($2::text[]))
			 ORDER BY r.id
			   FOR UPDATE`, areaIDs == nil, areaIDs)
		if err != nil {
			return fmt.Errorf("read due area requests: %w", err)
		}
		type due struct {
			req    AreaRequest
			areaID string
		}
		var dues []due
		for rows.Next() {
			var (
				r        AreaRequest
				areaID   string
				regionID *string
				features []string
			)
			if err := rows.Scan(&r.ID, &r.UserID, &areaID, &r.Kind, &regionID, &features, &r.DecisionNote); err != nil {
				rows.Close()
				return err
			}
			finishRequest(&r, regionID, [4]*float64{}, features)
			dues = append(dues, due{req: r, areaID: areaID})
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		type verdict struct {
			area             Area
			settled, failed  bool
			missingOrPending bool
		}
		verdicts := map[string]verdict{}
		for _, d := range dues {
			v, ok := verdicts[d.areaID]
			if !ok {
				a, err := GetArea(ctx, tx, d.areaID)
				switch {
				case errors.Is(err, ErrNotFound):
					v.missingOrPending = true
				case err != nil:
					return err
				default:
					v.area = a
					settled, failed := reconcileSettled(a)
					if v.settled, v.failed, err = applyFirstRunChecks(ctx, tx, a, settled, failed, checks); err != nil {
						return err
					}
					v.missingOrPending = !v.settled
				}
				verdicts[d.areaID] = v
			}
			if v.missingOrPending {
				continue
			}
			if _, err := tx.Exec(ctx, `
				UPDATE geo_area_requests SET first_run_notified_at = now() WHERE id = $1::uuid`, d.req.ID); err != nil {
				return fmt.Errorf("mark area request notified: %w", err)
			}
			params := requestParams(d.req)
			note := ""
			if d.req.DecisionNote != nil {
				note = *d.req.DecisionNote
			}
			params["note"] = note
			params["area"] = requesterAreaParams(v.area)
			outcome := FirstRunOK
			title := "Requested area ready: " + v.area.Label
			if v.failed {
				outcome = FirstRunFailed
				title = "Requested area could not be set up: " + v.area.Label
			}
			params["outcome"] = outcome
			if err := database.NotifyUserKeyed(ctx, tx, d.req.UserID, NotificationCategory,
				title, "", NotifyAreaRequestReady, params); err != nil {
				return err
			}
			notified++
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return notified, nil
}
