package database

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/gear/catalog"
	"github.com/skadia-app/skadia/services/api/internal/timezone"
	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

// Kind restricts the item list to gear or part rows. It is applied with the
// other item filters, before counts and paging, and leaves notices alone.
// TypeGroup restricts it to parts of one part group, the root of their part
// type (see workshopSelection.typeGroup). Status "available" selects free
// parts: new or stored, and not kept inside another part.
// Order "desc" lists operations newest first, before paging.
type WorkshopQuery struct {
	Maintenance, Category, Detail, Kind, Order, TypeGroup      string
	View, Gear, Part, From, Through, AsOf, Activity            string
	SecondFrom, SecondThrough, Position, Mount, Status, Search string
	Cursor, Section, Interval                                  string
	Limit                                                      int
}

// WorkshopView keeps selected totals and counts independent of the page.
// Section names the one collection requested by the caller.
type WorkshopView struct {
	Audit          []workshop.Operation    `json:"audit"`
	Notices        workshop.NoticePage     `json:"notices"`
	Rotations      []workshop.RotationView `json:"rotations"`
	Costs          *WorkshopCostView       `json:"costs,omitempty"`
	Events         []workshop.ServiceEvent `json:"events"`
	Points         []workshop.ServicePoint `json:"points"`
	RedirectedFrom string                  `json:"redirectedFrom,omitempty"`
	Proposals      []WorkshopProposal      `json:"proposals"`
	AnchorIssues   []WorkshopIssue         `json:"anchorIssues,omitempty"`
	Revision       string                  `json:"revision"`
	Zone           string                  `json:"zone"`
	Activated      bool                    `json:"activated"`
	TakenOverAt    *time.Time              `json:"takenOverAt,omitempty"`
	Takeover       *WorkshopTakeoverState  `json:"takeover,omitempty"`
	// RestoreNotices lists restores whose workshop records the account could
	// not take, until the user dismisses them.
	RestoreNotices []WorkshopRestoreNotice `json:"restoreNotices"`
	Now            time.Time               `json:"now"`
	AsOf           time.Time               `json:"asOf"`
	Range          workshop.Window         `json:"range"`
	SecondRange    *workshop.Window        `json:"secondRange,omitempty"`
	View           string                  `json:"view"`
	Section        string                  `json:"section"`
	Mount          string                  `json:"mount"`
	Gear           *WorkshopRow            `json:"gear,omitempty"`
	Part           *WorkshopRow            `json:"part,omitempty"`
	Items          []WorkshopRow           `json:"items"`
	Positions      []string                `json:"positions"`
	TypeGroups     []string                `json:"typeGroups"`
	StatusCounts   map[string]int          `json:"statusCounts"`
	Intervals      []WorkshopInterval      `json:"intervals"`
	Operations     []workshop.Operation    `json:"operations"`
	// Exchanges tells by operation ID which part left and which came where.
	Exchanges map[string][]WorkshopExchange `json:"exchanges,omitempty"`
	// Batches names, for a corrected operation, the request that recorded
	// its first version.
	Batches map[string]string `json:"batches,omitempty"`
	// PriorIdentities holds, by the ID of an edit among Operations and
	// Audit, the master data it replaced.
	PriorIdentities map[string]*workshop.Identity `json:"priorIdentities,omitempty"`
	// Cancelled holds, by the ID of a cancellation in Audit, the entry it
	// took back.
	Cancelled map[string]workshop.Operation `json:"cancelled,omitempty"`
	// Receipts lists the receipts the cost entries among Operations and
	// Audit refer to, with Deleted set like in the cost view.
	Receipts []WorkshopCostReceipt `json:"receipts,omitempty"`
	// MeasurementSeries describes the series that readings among Operations
	// and Audit belong to, by series ID.
	MeasurementSeries map[string]workshop.SeriesDefinition `json:"measurementSeries,omitempty"`
	// ActivityTitles labels the activities that Operations and Audit anchor
	// to or review, the first activities Evidence names and those around
	// Exchanges, by ID; untitled activities are left out.
	ActivityTitles  map[string]string             `json:"activityTitles,omitempty"`
	IntervalTotals  WorkshopTotals                `json:"intervalTotals,omitempty"`
	Evidence        []WorkshopEvidence            `json:"evidence"`
	Conflicts       []workshop.AssignmentConflict `json:"conflicts"`
	LegacyConflicts []workshop.LegacyConflict     `json:"legacyConflicts"`
	Counts          WorkshopCounts                `json:"counts"`
	NextCursor      string                        `json:"nextCursor,omitempty"`
}

type WorkshopCounts struct {
	Audit           int `json:"audit"`
	Events          int `json:"events"`
	Points          int `json:"points"`
	Notices         int `json:"notices"`
	Proposals       int `json:"proposals"`
	Items           int `json:"items"`
	Intervals       int `json:"intervals"`
	Operations      int `json:"operations"`
	Evidence        int `json:"evidence"`
	Conflicts       int `json:"conflicts"`
	LegacyConflicts int `json:"legacyConflicts"`
	// Reviews counts, among Items, the entries that wait for a decision: an
	// unconfirmed proposal, or equipment whose type is no equipment type.
	Reviews int `json:"reviews"`
}

type WorkshopLocation struct {
	workshop.Availability
	Position       string `json:"position,omitempty"`
	Slot           string `json:"slot,omitempty"`
	BikePosition   string `json:"bikePosition,omitempty"`
	PositionReason string `json:"positionReason,omitempty"`
	// A named local slot may still lack the side of a shifter.
	NeedsPosition bool      `json:"needsPosition,omitempty"`
	Since         time.Time `json:"since,omitzero"`
	DirectSince   time.Time `json:"directSince,omitzero"`
}

type WorkshopTotals map[workshop.Metric]workshop.Counter

type WorkshopStoredAttachment struct {
	workshop.DirectSpan
	Carrier string `json:"carrier"`
}

// PhotoDocumentID names the earliest photo document of the gear or part, if
// any, for a thumbnail. Old clients ignore the field, which is omitted
// without a photo.
type WorkshopRow struct {
	MountStartUnknown      bool                       `json:"-"`
	AttachmentStartUnknown bool                       `json:"-"`
	StoredAttachments      []WorkshopStoredAttachment `json:"storedAttachments,omitempty"`
	Care                   *WorkshopCare              `json:"care,omitempty"`
	PhotoDocumentID        string                     `json:"photoDocumentId,omitempty"`
	Notices                *workshop.NoticePage       `json:"notices,omitempty"`
	Classification         string                     `json:"classification,omitempty"`
	// Condition tells whether a part was bought "new" or "used". It says
	// nothing about where the part is today.
	Condition  string                       `json:"condition,omitempty"`
	Fill       *workshop.FillSummary        `json:"fill,omitempty"`
	Definition *workshop.AssemblyDefinition `json:"definition,omitempty"`
	BikeSlots  []catalog.WorkshopSlot       `json:"bikeSlots,omitempty"`
	Identity   *workshop.Identity           `json:"identity,omitempty"`
	WorkshopItem
	Today        WorkshopLocation `json:"today"`
	At           WorkshopLocation `json:"at"`
	Group        *workshop.Span   `json:"group,omitempty"`
	Age          *WorkshopAge     `json:"age,omitempty"`
	Links        []workshop.Link  `json:"links,omitempty"`
	Totals       WorkshopTotals   `json:"totals"`
	Lifetime     WorkshopTotals   `json:"lifetime"`
	SinceMount   WorkshopTotals   `json:"sinceMount,omitempty"`
	SinceDirect  WorkshopTotals   `json:"sinceDirect,omitempty"`
	SecondTotals WorkshopTotals   `json:"secondTotals,omitempty"`
}

// WorkshopAge dates a part for its age: Since is its purchase date when
// known (Basis "purchase"), else the local date its first mount began
// (Basis "firstMount"), both as YYYY-MM-DD in the account zone.
type WorkshopAge struct {
	Since string `json:"since"`
	Basis string `json:"basis"`
}

const (
	WorkshopAgePurchase   = "purchase"
	WorkshopAgeFirstMount = "firstMount"
)

// PositionFrom dates a clarification within one mounting. Before it the
// part was at PreviousPosition on the same gear, or at an unknown position.
type WorkshopInterval struct {
	StartUnknown bool `json:"-"`
	workshop.Span
	PositionFrom     time.Time       `json:"positionFrom,omitzero"`
	PreviousPosition string          `json:"previousPosition,omitempty"`
	Visible          workshop.Window `json:"visible"`
	ContinuesBefore  bool            `json:"continuesBefore"`
	ContinuesAfter   bool            `json:"continuesAfter"`
	AtAsOf           bool            `json:"atAsOf"`
	Totals           WorkshopTotals  `json:"totals"`
	// Recorded is the recorded attachment behind the start of the mounting:
	// at the gear or in the assembly that brought the part there.
	Recorded *workshop.DirectSpan `json:"recorded,omitempty"`
}

type WorkshopOverride struct {
	AssignmentID string   `json:"assignmentId"`
	RoleKey      string   `json:"roleKey"`
	DistanceM    *float64 `json:"distanceM,omitempty"`
	MovingTimeS  *int64   `json:"movingTimeS,omitempty"`
}

type WorkshopEvidence struct {
	Overrides        []WorkshopOverride                   `json:"overrides,omitempty"`
	Target           workshop.Target                      `json:"target"`
	GearID           string                               `json:"gearId"`
	Position         string                               `json:"position,omitempty"`
	ActivityID       string                               `json:"activityId"`
	ActivityTitle    string                               `json:"activityTitle,omitempty"`
	FirstActivityID  string                               `json:"firstActivityId,omitempty"`
	SessionID        string                               `json:"sessionId"`
	EndedAt          time.Time                            `json:"endedAt,omitzero"`
	StartedAt        time.Time                            `json:"startedAt"`
	Suppressed       bool                                 `json:"suppressed"`
	Provisional      bool                                 `json:"provisional"`
	Readings         map[workshop.Metric]workshop.Reading `json:"readings"`
	CoveredByOpening []workshop.Metric                    `json:"coveredByOpening,omitempty"`
}

func (db *DB) WorkshopView(ctx context.Context, userID string, q WorkshopQuery) (WorkshopView, error) {
	tx, err := db.workshopTx(ctx, userID, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return WorkshopView{}, err
	}
	defer tx.Rollback(ctx)
	s, err := loadWorkshopSnapshot(ctx, tx, userID)
	if err != nil {
		return WorkshopView{}, err
	}
	if s.photos, err = loadWorkshopPhotos(ctx, tx, userID); err != nil {
		return WorkshopView{}, err
	}
	// Receipts named by the cost view, and those the takeover put under
	// review: a deleted one ends its review point.
	var receipts []string
	if q.View == "costs" || q.View == "compare" {
		for _, r := range s.projection.Costs.Receipts() {
			receipts = append(receipts, r.ID)
		}
	} else if s.projection.Legacy != nil {
		for _, c := range s.projection.Legacy.Conflicts {
			if c.Code == "cost_review" {
				receipts = append(receipts, c.Record.ID)
			}
		}
	}
	if len(receipts) > 0 {
		if s.deletedReceipts, s.receiptTitles, err = loadReceiptDocuments(ctx, tx, userID, receipts); err != nil {
			return WorkshopView{}, err
		}
	}
	takeover, err := loadWorkshopTakeoverState(ctx, tx, userID, s)
	if err != nil {
		return WorkshopView{}, err
	}
	notices, err := loadWorkshopRestoreNotices(ctx, tx, userID)
	if err != nil {
		return WorkshopView{}, err
	}
	if notices == nil {
		notices = []WorkshopRestoreNotice{}
	}
	v, err := s.view(q, time.Now().UTC())
	if err != nil {
		return WorkshopView{}, err
	}
	ids := make([]string, len(v.Evidence))
	for i, e := range v.Evidence {
		ids[i] = e.ActivityID
	}
	referenced := workshopReferencedActivities(v)
	titles, err := loadWorkshopActivityTitles(ctx, tx, userID, slices.Concat(ids, referenced))
	if err != nil {
		return WorkshopView{}, err
	}
	for i, e := range v.Evidence {
		v.Evidence[i].ActivityTitle = titles[e.ActivityID]
	}
	for _, id := range referenced {
		if title := titles[id]; title != "" {
			if v.ActivityTitles == nil {
				v.ActivityTitles = map[string]string{}
			}
			v.ActivityTitles[id] = title
		}
	}
	if v.Receipts, err = loadOperationReceipts(ctx, tx, userID, v.entries()); err != nil {
		return WorkshopView{}, err
	}
	if err = tx.Commit(ctx); err != nil {
		return WorkshopView{}, err
	}
	v.Takeover, v.RestoreNotices = takeover, notices
	return v, nil
}

// entries lists the journal entries a view shows, including those only named
// by their cancellation.
func (v WorkshopView) entries() []workshop.Operation {
	return slices.Concat(v.Operations, v.Audit, slices.Collect(maps.Values(v.Cancelled)))
}

// workshopReferencedActivities lists the activities a view names besides
// its evidence rows: the anchors and review decisions of its operations, the
// first activity of a counted evidence row and those around an exchange.
func workshopReferencedActivities(v WorkshopView) []string {
	var ids []string
	for _, op := range v.entries() {
		var data struct {
			Anchor *workshop.ActivityAnchor `json:"anchor"`
			Review *workshop.ReviewDecision `json:"review"`
		}
		if len(op.Data) == 0 || json.Unmarshal(op.Data, &data) != nil {
			continue
		}
		if data.Anchor != nil {
			ids = append(ids, data.Anchor.ActivityID)
		}
		if data.Review != nil {
			ids = append(ids, data.Review.ActivityID)
		}
	}
	for _, e := range v.Evidence {
		if e.FirstActivityID != "" {
			ids = append(ids, e.FirstActivityID)
		}
	}
	for _, list := range v.Exchanges {
		for _, e := range list {
			for _, ref := range []*WorkshopActivityRef{e.Before, e.After} {
				if ref != nil {
					ids = append(ids, ref.ActivityID)
				}
			}
		}
	}
	return ids
}

// loadWorkshopActivityTitles reads the display titles of the owner's
// activities on one page of evidence or impact. Titles only label rows;
// they are not part of any preview digest.
func loadWorkshopActivityTitles(ctx context.Context, q Querier, userID string, ids []string) (map[string]string, error) {
	titles := map[string]string{}
	var valid []string
	for _, id := range ids {
		if _, err := uuid.Parse(id); err == nil {
			valid = append(valid, id)
		}
	}
	slices.Sort(valid)
	valid = slices.Compact(valid)
	if len(valid) == 0 {
		return titles, nil
	}
	rows, err := q.Query(ctx, `SELECT a.id::text,coalesce(`+ActivityDisplayTitleSQL("a")+`,'')
 FROM activities a WHERE a.user_id=$1 AND a.id=ANY($2::uuid[])`, userID, valid)
	if err != nil {
		return nil, fmt.Errorf("read workshop activity titles: %w", err)
	}
	for rows.Next() {
		var id, title string
		if err := rows.Scan(&id, &title); err != nil {
			rows.Close()
			return nil, err
		}
		if title != "" {
			titles[id] = title
		}
	}
	return titles, rows.Err()
}

// One query per view picks the earliest photo of every gear and part. A
// document attached to a part belongs to that part, even if it also names
// gear. The id is served by the existing gear document download.
func loadWorkshopPhotos(ctx context.Context, q Querier, userID string) (map[workshop.Target]string, error) {
	rows, err := q.Query(ctx, `SELECT DISTINCT ON (kind,target) kind,target,id FROM (
 SELECT CASE WHEN component_id IS NULL THEN 'gear' ELSE 'part' END kind,coalesce(component_id,gear_id)::text target,id::text,created_at
 FROM gear_documents WHERE user_id=$1 AND doc_type='photo' AND content_type LIKE 'image/%' AND coalesce(component_id,gear_id) IS NOT NULL) d
 ORDER BY kind,target,created_at,id`, userID)
	if err != nil {
		return nil, fmt.Errorf("read workshop photos: %w", err)
	}
	defer rows.Close()
	photos := map[workshop.Target]string{}
	for rows.Next() {
		var t workshop.Target
		var id string
		if err := rows.Scan(&t.Kind, &t.ID, &id); err != nil {
			return nil, err
		}
		photos[t] = id
	}
	return photos, rows.Err()
}

func (q *WorkshopQuery) normalize() error {
	if q.View == "" {
		switch {
		case q.Part != "":
			q.View = "part"
		case q.Gear != "":
			q.View = "equipment"
		default:
			q.View = "inventory"
		}
	}
	if q.Section == "" {
		q.Section = "items"
	}
	if q.Limit == 0 {
		q.Limit = 50
	}
	if q.Mount == "" {
		switch {
		case q.Activity != "" || q.AsOf != "" && q.View == "equipment":
			q.Mount = "asOf"
		case q.View == "equipment" && q.From == "":
			q.Mount = "current"
		case q.View == "inventory" && q.Gear == "" && q.Position == "":
			q.Mount = "all"
		default:
			q.Mount = "period"
		}
	}
	if !slices.Contains([]string{"inventory", "equipment", "part", "compare", "history", "costs"}, q.View) ||
		!slices.Contains([]string{"items", "intervals", "operations", "audit", "evidence", "conflicts", "legacyConflicts", "proposals", "notices", "events", "points"}, q.Section) ||
		!slices.Contains([]string{"all", "current", "period", "former", "asOf", "presumed"}, q.Mount) ||
		q.Mount == "presumed" && q.View != "equipment" ||
		!slices.Contains([]string{"", workshop.GearTarget, workshop.PartTarget}, q.Kind) ||
		!slices.Contains([]string{"", "asc", "desc"}, q.Order) || q.Order != "" && q.Section != "operations" && q.Section != "evidence" ||
		q.Status != "" && (q.Status == "all" || !slices.Contains(workshopStatuses, q.Status)) ||
		!slices.Contains([]string{"", "open", "due", "dueSoon", "measurement", "unclear", "withoutInterval", "all"}, q.Maintenance) ||
		(q.Detail != "" && q.Detail != "true") ||
		q.Limit < 1 || q.Limit > 200 || q.Activity != "" && q.AsOf != "" ||
		q.View == "equipment" && q.Gear == "" || q.View == "part" && q.Part == "" ||
		q.Section == "evidence" && q.Gear == "" && q.Part == "" ||
		q.Interval != "" && (q.Part == "" || q.Section != "evidence") ||
		q.Mount == "all" && (q.Gear != "" || q.Position != "") {
		return invalidWorkshop(WorkshopInvalidQuery, nil)
	}
	return nil
}

func workshopDates(from, through string, zone *time.Location) (workshop.Window, error) {
	if from == "" && through == "" {
		return workshop.Window{}, nil
	}
	start, end, err := timezone.CivilRange(from, through, zone)
	if err != nil || end.Before(start) || start.IsZero() || start.UTC().Year() < 1 || end.UTC().Year() > 9999 {
		return workshop.Window{}, invalidWorkshop(WorkshopInvalidQuery, err)
	}
	return workshop.Window{Start: start.UTC(), End: end.UTC()}, nil
}

func (v *WorkshopView) dates(q WorkshopQuery) error {
	zone, err := workshop.LoadZone(v.Zone)
	if err != nil {
		return err
	}
	if v.Range, err = workshopDates(q.From, q.Through, zone); err != nil {
		return err
	}
	if q.SecondFrom != "" || q.SecondThrough != "" {
		second, err := workshopDates(q.SecondFrom, q.SecondThrough, zone)
		if err != nil {
			return err
		}
		v.SecondRange = &second
	}
	v.AsOf = v.Now
	if q.AsOf == "" {
		return nil
	}
	if len(q.AsOf) == len(time.DateOnly) {
		day, err := workshopDates(q.AsOf, q.AsOf, zone)
		if err != nil || day.Start.After(v.Now) {
			return invalidWorkshop(WorkshopInvalidQuery, err)
		}
		if !day.End.After(v.Now) {
			v.AsOf = day.End.Add(-time.Nanosecond)
		}
		return nil
	}
	at, err := time.Parse(time.RFC3339Nano, q.AsOf)
	if err != nil || at.After(v.Now) || at.IsZero() || at.UTC().Year() < 1 {
		return invalidWorkshop(WorkshopInvalidQuery, err)
	}
	v.AsOf = at.UTC()
	return nil
}

// The digest binds the offset to the owner, complete selection and revision.
// Ownership is checked independently of the cursor.
func (s *workshopSnapshot) cursor(q WorkshopQuery, offset int) (string, error) {
	q.Cursor = ""
	// Until the first workshop account row exists, changes to equipment
	// and assignments do not have a revision to invalidate.
	fields := []any{s.owner, s.revision, q, offset}
	if s.takeover == nil && s.revision == "0" {
		fields = append(fields, s.items, s.assignments)
	}
	digest, err := workshopDigest(fields...)
	if err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString([]byte(strconv.Itoa(offset) + "." + digest)), nil
}

func (s *workshopSnapshot) offset(q WorkshopQuery) (int, error) {
	if q.Cursor == "" {
		return 0, nil
	}
	if len(q.Cursor) > 128 {
		return 0, invalidWorkshop(WorkshopInvalidQuery, nil)
	}
	data, err := base64.RawURLEncoding.DecodeString(q.Cursor)
	if err != nil {
		return 0, invalidWorkshop(WorkshopInvalidQuery, err)
	}
	raw, _, ok := strings.Cut(string(data), ".")
	offset, err := strconv.Atoi(raw)
	if !ok || err != nil || offset <= 0 {
		return 0, invalidWorkshop(WorkshopInvalidQuery, err)
	}
	expected, err := s.cursor(q, offset)
	if err != nil {
		return 0, err
	}
	if expected != q.Cursor {
		return 0, ErrWorkshopStale
	}
	return offset, nil
}
