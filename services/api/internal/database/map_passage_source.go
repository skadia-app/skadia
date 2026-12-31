package database

import (
	"context"
	_ "embed"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/skadia-app/skadia/services/api/internal/activitytime"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/editor"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

type mapPassageSource struct {
	OutingID, DeviceID, ActivityID         string
	DeviceStart                            time.Time
	Title, DisplayTitle, Timezone, SubType *string
	SportType                              string
	IsElectric                             bool
	Recording                              CheckpointRecording
	AllowEdge                              func(from, to CheckpointPosition) bool
}

//go:embed map_passage_source.sql
var mapPassageSourceTemplate string

//go:embed map_passage_source_edges.sql
var mapPassageEdgesTemplate string

// A passage reports the current recording sport. Require it to match
// the filters as well as the saved line, including on each contributing leg.
const mapPassageSportSQL = `AND public.skadia_sport_tuple_filter_matches(NULLIF(trim($2::json->>'sport_type'), ''), sport_type, sub_type)
          AND (NULLIF(trim($2::json->>'sub_type'), '') IS NULL
               OR sub_type = ANY(string_to_array(trim($2::json->>'sub_type'), ',')))`

var mapPassageSourceSQL = strings.NewReplacer(
	"{{allowed}}", mapAllowedSQL("$7", "$3", mapPassageSportSQL),
	"{{title}}", ActivityDisplayTitleSQL("o"),
).Replace(mapPassageSourceTemplate)

var mapPassageEdgesSQL = strings.ReplaceAll(mapPassageEdgesTemplate, "{{window}}", effectiveWindowSQL)

// Require the full track to intersect an envelope for each control.
// Only parameter numbers enter the statement, never control coordinates.
func (c mapPassageCourse) sourceQuery(args []any) (string, []any) {
	var near strings.Builder
	for _, boxes := range c.boxes {
		near.WriteString(" AND (")
		for i, box := range boxes {
			if box == nil {
				continue
			}
			if i != 0 {
				near.WriteString(" OR ")
			}
			args = append(args, box)
			fmt.Fprintf(&near, "ST_Intersects(t.track_full, ST_MakeEnvelope(($%[1]d::float8[])[1], $%[1]d[2], $%[1]d[3], $%[1]d[4], 4326))", len(args))
		}
		near.WriteByte(')')
	}
	return strings.Replace(mapPassageSourceSQL, "{{near}}", near.String(), 1), args
}

// visitMapPassageSources uses the caller's account snapshot. The callback
// runs while the batch is open and must not query the transaction. Only
// compact hits should outlive the callback.
func visitMapPassageSources(ctx context.Context, tx pgx.Tx, userID string, filters map[string]string, outingID string, course mapPassageCourse, visit func(mapPassageSource) error) error {
	if sports, set := filters["sport_type"]; set && sports == "" {
		return ctx.Err()
	}
	// Batch statements cannot request QueryExecModeCacheDescribe. Keep
	// the time bounds available to the planner for chunk pruning.
	if err := dbaccount.SetLocal(ctx, tx, "plan_cache_mode", "force_custom_plan"); err != nil {
		return err
	}
	// The shared map eligibility query restricts the outing before clipping
	// any device lines. A global search binds SQL NULL to the UUID parameter.
	var selected *string
	if outingID != "" {
		selected = &outingID
	}
	args := []any{userID, filters, transitionSport, editor.AuditEditTrim, editor.AuditEditSplit, valueCheckEventTimer, selected}
	query, args := course.sourceQuery(args)
	if _, err := tx.Exec(ctx, "DECLARE map_sources NO SCROLL CURSOR FOR "+query, args...); err != nil {
		return fmt.Errorf("open map sources: %w", err)
	}
	for {
		rows, err := tx.Query(ctx, "FETCH FORWARD 16 FROM map_sources")
		if err != nil {
			return err
		}
		// The cursor bounds the row count, but lines and timer histories
		// vary in size. Check the batch before decoding each source.
		available := mapPassageWorkBudget
		inputs, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (mapPassageInput, error) {
			return scanMapPassageInput(row, &available)
		})
		if err != nil {
			return fmt.Errorf("read map sources: %w", err)
		}
		if len(inputs) == 0 {
			_, err := tx.Exec(ctx, "CLOSE map_sources")
			return err
		}
		var batch pgx.Batch
		for _, in := range inputs {
			w := in.window
			batch.Queue(mapPassageEdgesSQL, w.ActivityID, w.StartedAt, w.EndedAt, userID, in.zoned, in.gap).Query(func(rows pgx.Rows) error {
				return in.read(ctx, rows, available, visit)
			})
		}
		if err := tx.SendBatch(ctx, &batch).Close(); err != nil {
			return fmt.Errorf("read map positions: %w", err)
		}
	}
}

type mapPassageInput struct {
	source         mapPassageSource
	window         model.EffectiveStreamSources
	reader         checkpointReader
	track, visible []byte
	gap            float64
	zoned          bool
}

func scanMapPassageInput(row pgx.CollectableRow, available *int) (mapPassageInput, error) {
	for i, raw := range row.RawValues() {
		*available -= len(raw)
		if row.FieldDescriptions()[i].DataTypeOID == pgtype.JSONBOID {
			// Include expanded timer records and edit data.
			*available -= 7 * len(raw)
		}
	}
	if *available < 0 {
		return mapPassageInput{}, ErrMapPassageLimit
	}
	var in mapPassageInput
	s := &in.source
	var start time.Time
	var end *time.Time
	var elapsed, timer *int
	var edits []editor.AuditEdit
	var events []model.EventRecord
	if err := row.Scan(&s.OutingID, &s.DeviceID, &s.ActivityID, &s.DeviceStart,
		&s.Title, &s.DisplayTitle, &s.Timezone, &s.SubType, &s.SportType, &s.IsElectric,
		&start, &end, &elapsed, &timer, &edits, &events, &in.track, &in.visible, &in.gap, &in.zoned); err != nil {
		return in, err
	}
	cut, _, err := editor.ResolveWindow(edits)
	if err != nil {
		return in, err
	}
	window, known := activitytime.Stored(start, end, elapsed, timer)
	in.window = checkpointStreamWindow(s.ActivityID, window, known, cut)
	in.reader.timer, in.reader.stopped = window.TimerHistory(events)
	return in, nil
}

func (in mapPassageInput) read(ctx context.Context, rows pgx.Rows, available int, visit func(mapPassageSource) error) error {
	// Only one recording is decoded at a time. Reserve the full line
	// and, for clipped tracks, the visible runs and directed edge index.
	available -= len(in.track)
	if in.visible != nil {
		available -= 8 * (len(in.track) + len(in.visible))
	}
	if available < 0 {
		return ErrMapPassageLimit
	}
	var allowed []bool
	for rows.Next() {
		if err := ctx.Err(); err != nil {
			return err
		}
		// Include the pending fix and the one about to be read. Invalid
		// and duplicate rows retain only their visibility flag.
		if 3*(len(allowed)+1)+mapPassageFixBytes*(len(in.reader.recording.points)+2) > available {
			return ErrMapPassageLimit
		}
		var visible bool
		if err := in.reader.scan(rows, &visible); err != nil {
			return err
		}
		allowed = append(allowed, visible)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	s := in.source
	if !in.window.WindowDegenerate() {
		s.Recording = in.reader.finish()
	}
	if err := in.restrictEdges(ctx, s.Recording, allowed); err != nil {
		return err
	}
	s.AllowEdge = func(_, to CheckpointPosition) bool {
		return to.Index > 0 && to.Index < len(allowed) && allowed[to.Index]
	}
	if err := visit(s); err != nil {
		return err
	}
	return ctx.Err()
}
