package database

import (
	"context"
	"encoding/base64"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

// Kind restricts the item list to gear or part rows. It is applied with the
// other item filters, before counts and paging, and leaves notices alone.
// TypeGroup restricts it to parts of one part group, the root of their part
// type (see workshopSelection.typeGroup). Status "available" selects free
// parts: new or stored, and not kept inside another part.
// Order "desc" lists operations newest first, before paging.
type WorkshopQuery struct {
	Detail, Kind, Order, TypeGroup                             string
	View, Gear, Part, From, Through, AsOf, Activity            string
	SecondFrom, SecondThrough, Position, Mount, Status, Search string
	Cursor, Section, Interval                                  string
	Limit                                                      int
}

// WorkshopView keeps selected totals and counts independent of the page.
// Section names the one collection requested by the caller.
type WorkshopView struct {
	Audit          []workshop.Operation `json:"audit"`
	RedirectedFrom string               `json:"redirectedFrom,omitempty"`
	Revision       string               `json:"revision"`
	Zone           string               `json:"zone"`
	Activated      bool                 `json:"activated"`
	TakenOverAt    *time.Time           `json:"takenOverAt,omitempty"`
	Now            time.Time            `json:"now"`
	AsOf           time.Time            `json:"asOf"`
	Range          workshop.Window      `json:"range"`
	SecondRange    *workshop.Window     `json:"secondRange,omitempty"`
	View           string               `json:"view"`
	Section        string               `json:"section"`
	Mount          string               `json:"mount"`
	Gear           *WorkshopRow         `json:"gear,omitempty"`
	Part           *WorkshopRow         `json:"part,omitempty"`
	Items          []WorkshopRow        `json:"items"`
	Positions      []string             `json:"positions"`
	TypeGroups     []string             `json:"typeGroups"`
	StatusCounts   map[string]int       `json:"statusCounts"`
	Intervals      []WorkshopInterval   `json:"intervals"`
	Operations     []workshop.Operation `json:"operations"`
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
	// MeasurementSeries describes the series that readings among Operations
	// and Audit belong to, by series ID.
	MeasurementSeries map[string]workshop.SeriesDefinition `json:"measurementSeries,omitempty"`
	IntervalTotals    WorkshopTotals                       `json:"intervalTotals,omitempty"`
	Evidence          []WorkshopEvidence                   `json:"evidence"`
	Counts            WorkshopCounts                       `json:"counts"`
	NextCursor        string                               `json:"nextCursor,omitempty"`
}

type WorkshopCounts struct {
	Audit      int `json:"audit"`
	Items      int `json:"items"`
	Intervals  int `json:"intervals"`
	Operations int `json:"operations"`
	Evidence   int `json:"evidence"`
	// Reviews counts, among Items, the entries that wait for a decision: an
	// unconfirmed proposal, or equipment whose type is no equipment type.
	Reviews int `json:"reviews"`
}

type WorkshopLocation struct {
	workshop.Availability
	Position string `json:"position,omitempty"`
	Slot     string `json:"slot,omitempty"`
	// NeedsPosition marks a part mounted without a position although the
	// layout there, or else the catalog's for that gear, offers one.
	NeedsPosition bool      `json:"needsPosition,omitempty"`
	Since         time.Time `json:"since,omitzero"`
	DirectSince   time.Time `json:"directSince,omitzero"`
}

type WorkshopTotals map[workshop.Metric]workshop.Counter

// PhotoDocumentID names the earliest photo document of the gear or part, if
// any, for a thumbnail. Old clients ignore the field, which is omitted
// without a photo.
type WorkshopRow struct {
	PhotoDocumentID string `json:"photoDocumentId,omitempty"`
	Classification  string `json:"classification,omitempty"`
	// Condition tells whether a part was bought "new" or "used". It says
	// nothing about where the part is today.
	Condition  string                       `json:"condition,omitempty"`
	Fill       *workshop.FillSummary        `json:"fill,omitempty"`
	Definition *workshop.AssemblyDefinition `json:"definition,omitempty"`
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

// PositionFrom is set on a mounting whose position is documented only from
// that instant on: before it the part was on the same gear at an unknown
// position.
type WorkshopInterval struct {
	workshop.Span
	PositionFrom    time.Time       `json:"positionFrom,omitzero"`
	Visible         workshop.Window `json:"visible"`
	ContinuesBefore bool            `json:"continuesBefore"`
	ContinuesAfter  bool            `json:"continuesAfter"`
	AtAsOf          bool            `json:"atAsOf"`
	Totals          WorkshopTotals  `json:"totals"`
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
	s, err := loadWorkshopEvidence(ctx, tx, userID)
	if err != nil {
		return WorkshopView{}, err
	}
	if s.photos, err = loadWorkshopPhotos(ctx, tx, userID); err != nil {
		return WorkshopView{}, err
	}
	v, err := s.view(q, time.Now().UTC())
	if err != nil {
		return WorkshopView{}, err
	}
	if err = tx.Commit(ctx); err != nil {
		return WorkshopView{}, err
	}
	return v, nil
}

// entries lists the journal entries a view shows, including those only named
// by their cancellation.
func (v WorkshopView) entries() []workshop.Operation {
	return slices.Concat(v.Operations, v.Audit, slices.Collect(maps.Values(v.Cancelled)))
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
	if !slices.Contains([]string{"inventory", "equipment", "part", "compare", "history"}, q.View) ||
		!slices.Contains([]string{"items", "intervals", "operations", "audit", "evidence"}, q.Section) ||
		!slices.Contains([]string{"all", "current", "period", "former", "asOf", "presumed"}, q.Mount) ||
		q.Mount == "presumed" && q.View != "equipment" ||
		!slices.Contains([]string{"", workshop.GearTarget, workshop.PartTarget}, q.Kind) ||
		!slices.Contains([]string{"", "asc", "desc"}, q.Order) || q.Order != "" && q.Section != "operations" && q.Section != "evidence" ||
		q.Status != "" && (q.Status == "all" || !slices.Contains(workshopStatuses, q.Status)) ||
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
	start, end, err := workshop.CivilRange(from, through, zone)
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
