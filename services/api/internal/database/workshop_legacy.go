package database

import (
	"context"
	"fmt"
	"maps"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

// loadWorkshopLegacy uses the caller's repeatable snapshot, including the
// unfiltered activity assignments from the same transaction. No writes here.
// fills names the parts whose catalog type is a fill.
func loadWorkshopLegacy(ctx context.Context, q Querier, userID, zone string, at time.Time, assignments []workshop.Assignment, fills []string) (workshop.LegacyReport, error) {
	e := workshop.LegacyEvidence{Fills: fills}
	for _, read := range []func() error{
		func() error { return loadLegacyServices(ctx, q, userID, zone, &e.Services) },
		func() error { return legacyRows(ctx, q, userID, legacyItemsSQL, &e.Items, zone) },
		func() error { return legacyRows(ctx, q, userID, legacyLocationsSQL, &e.Locations) },
		func() error { return legacyRows(ctx, q, userID, legacySwapsSQL, &e.Swaps) },
		func() error { return legacyRows(ctx, q, userID, legacyRotationsSQL, &e.Rotations) },
		func() error { return legacyRows(ctx, q, userID, legacyMembersSQL, &e.Members) },
		func() error { return legacyRows(ctx, q, userID, legacyCostsSQL, &e.Costs, zone) },
		func() error { return legacyStrings(ctx, q, userID, legacyCurrenciesSQL, &e.Currencies) },
		func() error { return legacyStrings(ctx, q, userID, legacyOpenLegsSQL, &e.OpenLegs) },
	} {
		if err := read(); err != nil {
			return workshop.LegacyReport{}, fmt.Errorf("read takeover evidence: %w", err)
		}
	}
	report, err := workshop.ReconcileLegacy(at, e, assignments)
	if err != nil {
		return workshop.LegacyReport{}, err
	}
	if err = verifyLegacySnapshot(ctx, q, userID, report.Before); err != nil {
		return workshop.LegacyReport{}, err
	}
	return report, nil
}

// Stream individual rows. Each result column maps to a typed field in the
// evidence, with null measurements retained inside the metric map.
func legacyRows[T any](ctx context.Context, q Querier, userID, sql string, dst *[]T, args ...any) error {
	rows, err := q.Query(ctx, sql, append([]any{userID}, args...)...)
	if err != nil {
		return err
	}
	*dst, err = pgx.CollectRows(rows, pgx.RowToStructByPos[T])
	return err
}

func legacyStrings(ctx context.Context, q Querier, userID, sql string, dst *[]string) error {
	rows, err := q.Query(ctx, sql, userID)
	if err != nil {
		return err
	}
	*dst, err = pgx.CollectRows(rows, pgx.RowTo[string])
	return err
}

// Missing totals stay null: they are no measured zero.
var legacyTotalsSQL = metricObjectSQL(gearTotalColumns, "", false)

// knownTimeSQL reads a stored time, or the zero instant if it is absent or
// one no calendar and no JSON time can name: PostgreSQL also accepts
// 'infinity' and years beyond 9999, and earlier versions stored what a
// request stated.
func knownTimeSQL(column string) string {
	return "CASE WHEN " + column + " >= " + legacyTimeLowerSQL + " AND " + column + " < " + legacyTimeUpperSQL + " THEN " + column + " ELSE " + legacyZeroTime + " END"
}

const (
	legacyTimeLowerSQL = "'0001-01-02 00:00:00+00'"
	legacyTimeUpperSQL = "'9999-12-31 00:00:00+00'"
)

// knownDateSQL reads a stored calendar date within the same years, or NULL.
// It has to come before a cast: a date can lie beyond every timestamp.
func knownDateSQL(column string) string {
	return "CASE WHEN " + column + " BETWEEN '0001-01-02' AND '9999-12-30' THEN " + column + " END"
}

// The zero instant is the domain representation of an absent date. The
// retirement date on gear is civil, in the account's workshop time zone.
const legacyZeroTime = `'0001-01-01 00:00:00+00'::timestamptz`

var legacyItemsSQL = `
 SELECT jsonb_build_object('kind','gear','id',g.id),0::bigint,'','','',status,is_retired,review_status,
        ` + legacyZeroTime + `,` + legacyZeroTime + `,` + knownTimeSQL("(("+knownDateSQL("retired_at")+")::timestamp AT TIME ZONE $2::text)") + `,` + legacyTotalsSQL + `
 FROM gear g
 WHERE g.user_id=$1
 UNION ALL
 SELECT jsonb_build_object('kind','part','id',id),part_number,coalesce(gear_id::text,''),coalesce(parent_component_id::text,''),
        coalesce(slot_key,''),status,is_retired,review_status,` + knownTimeSQL("installed_at") + `,
        ` + knownTimeSQL("removed_at") + `,` + legacyZeroTime + `,` + legacyTotalsSQL + `
 FROM gear_components WHERE user_id=$1`

var legacyLocationsSQL = `
 SELECT a.id,c.id,coalesce(g.id::text,''),` + knownTimeSQL("a.installed_at") + `,` + knownTimeSQL("a.removed_at") + `,
        ` + metricObjectSQL(mountTotalColumns, "a.", false) + `
 FROM component_assignments a
 JOIN gear_components c ON c.id=a.component_id AND c.user_id=$1
 LEFT JOIN gear g ON g.id=a.gear_id AND g.user_id=$1`

var legacySwapsSQL = `
 SELECT s.id,coalesce(g.id::text,''),coalesce(p.id::text,''),coalesce(n.id::text,''),s.slot_key,` + knownTimeSQL("s.swap_date") + `
 FROM gear_component_swap_events s
 LEFT JOIN gear g ON g.id=s.gear_id AND g.user_id=$1
 LEFT JOIN gear_components p ON p.id=s.retired_component_id AND p.user_id=$1
 LEFT JOIN gear_components n ON n.id=s.new_component_id AND n.user_id=$1
 WHERE s.user_id=$1`

const legacyRotationsSQL = `
 SELECT r.id,coalesce(g.id::text,''),r.name,r.swap_interval_km,r.swap_interval_hm,
        coalesce(r.swap_interval_metric_key,''),r.swap_interval_value
 FROM chain_rotation_groups r LEFT JOIN gear g ON g.id=r.gear_id AND g.user_id=$1
 WHERE r.user_id=$1`

var legacyMembersSQL = `
 SELECT m.id,m.group_id,coalesce((SELECT c.id::text FROM gear_components c WHERE c.user_id=$1 AND c.id=m.component_id),''),
        m.position,m.is_active,` + knownTimeSQL("m.last_swapped_at") + `,` + legacyTotalsSQL + `
 FROM chain_rotation_members m JOIN chain_rotation_groups r ON r.id=m.group_id AND r.user_id=$1`

// A part's present location cannot supply a historical payer or currency.
// Record receipts separately, even when they refer to the same service.
var legacyCostsSQL = `
 SELECT jsonb_build_object('kind','gear','id',id),id::text,'','',coalesce(currency,''),(purchase_price*100)::bigint,
        coalesce(to_char(coalesce(` + knownDateSQL("purchase_date") + `,` + knownDateSQL("purchased_at") + `),'YYYY-MM-DD'),'')
 FROM gear WHERE user_id=$1 AND purchase_price IS NOT NULL
 UNION ALL
 SELECT jsonb_build_object('kind','gear_components','id',id),'',id::text,'','',(purchase_price*100)::bigint,
        coalesce(to_char(` + knownDateSQL("purchase_date") + `,'YYYY-MM-DD'),'')
 FROM gear_components WHERE user_id=$1 AND purchase_price IS NOT NULL
 UNION ALL
 SELECT jsonb_build_object('kind','gear_service_events','id',s.id),'',c.id::text,s.id::text,'',(s.cost*100)::bigint,
        to_char(` + legacyServiceTimeSQL("s") + ` AT TIME ZONE $2::text,'YYYY-MM-DD')
 FROM gear_service_events s JOIN gear_components c ON c.id=s.component_id AND c.user_id=$1
 WHERE s.cost IS NOT NULL
 UNION ALL
 SELECT jsonb_build_object('kind','gear_documents','id',d.id),coalesce(g.id::text,''),coalesce(c.id::text,sc.id::text,''),coalesce(s.id::text,''),
        coalesce(d.document_currency,''),(d.document_amount*100)::bigint,coalesce(to_char(` + knownDateSQL("d.document_date") + `,'YYYY-MM-DD'),'')
 FROM gear_documents d
 LEFT JOIN gear g ON g.id=d.gear_id AND g.user_id=$1
 LEFT JOIN gear_components c ON c.id=d.component_id AND c.user_id=$1
 LEFT JOIN (gear_service_events s JOIN gear_components sc ON sc.id=s.component_id AND sc.user_id=$1)
   ON s.id=d.service_event_id
 WHERE d.user_id=$1 AND d.document_amount IS NOT NULL`

// The legacy cost summary showed every part, service and document amount
// of a gear in the gear's currency. Together with the stated document
// currencies, these are all currencies the account ever used.
const legacyCurrenciesSQL = `
 SELECT DISTINCT c FROM (
  SELECT upper(btrim(currency)) AS c FROM gear WHERE user_id=$1
  UNION ALL
  SELECT upper(btrim(document_currency)) FROM gear_documents WHERE user_id=$1 AND document_amount IS NOT NULL
 ) x WHERE c<>'' ORDER BY c`

// legacyOpenLegsSQL finds the evidence for workshop.LegacyEvidence.OpenLegs.
const legacyOpenLegsSQL = `
 SELECT DISTINCT open.parent_id::text
 FROM activity_gear_assignments aga
 JOIN activities leg ON leg.id=aga.activity_id AND leg.user_id=$1
 JOIN activities open ON open.parent_id=leg.parent_id AND open.user_id=$1 AND open.sport_type=leg.sport_type
 WHERE aga.user_id=$1
   AND NOT EXISTS (SELECT FROM activity_gear_assignments o WHERE o.activity_id=open.id AND o.user_id=$1)
 ORDER BY 1`

// Count independently of projection joins so a dropped source row, omitted
// assignment or changed monetary total aborts activation. The columns are
// spelled out on purpose: a wrong shared column mapping must not confirm itself.
func verifyLegacySnapshot(ctx context.Context, q Querier, userID string, got workshop.LegacyTotals) error {
	// Match the domain's UUID order so floating point addition is
	// reproducible even when the planner uses a different scan order.
	const totals = `jsonb_strip_nulls(jsonb_build_object(
 'distance_m',sum(total_distance_m ORDER BY id) FILTER (WHERE abs(total_distance_m) < 'Infinity'),
 'moving_time_s',sum(total_moving_time_s::float8 ORDER BY id),
 'elapsed_time_s',sum(total_time_s::float8 ORDER BY id),
 'elevation_gain_m',sum(total_elevation_gain_m ORDER BY id) FILTER (WHERE abs(total_elevation_gain_m) < 'Infinity'),
 'elevation_loss_m',sum(total_elevation_loss_m ORDER BY id) FILTER (WHERE abs(total_elevation_loss_m) < 'Infinity'),
 'activity_count',sum(total_activities::float8 ORDER BY id)))`
	const check = `
 WITH parts AS (SELECT id,purchase_price FROM gear_components WHERE user_id=$1),
      groups AS (SELECT id FROM chain_rotation_groups WHERE user_id=$1),
      amounts AS (
       SELECT currency,sum(amount*100)::bigint AS value FROM (
        SELECT currency,purchase_price AS amount FROM gear WHERE user_id=$1
        UNION ALL
        SELECT document_currency,document_amount FROM gear_documents WHERE user_id=$1
       ) a WHERE currency<>'' AND amount IS NOT NULL GROUP BY currency
      )
 SELECT (SELECT count(*) FROM gear WHERE user_id=$1),
        (SELECT count(*) FROM parts),
        (SELECT count(*) FROM component_assignments WHERE component_id IN (SELECT id FROM parts)),
        (SELECT count(*) FROM activity_gear_assignments WHERE user_id=$1),
        (SELECT count(*) FROM gear_component_swap_events WHERE user_id=$1),
        (SELECT count(*) FROM groups),
        (SELECT count(*) FROM chain_rotation_members WHERE group_id IN (SELECT id FROM groups)),
        (SELECT count(purchase_price) FROM gear WHERE user_id=$1)
        + (SELECT count(purchase_price) FROM parts)
        + (SELECT count(cost) FROM gear_service_events WHERE component_id IN (SELECT id FROM parts))
        + (SELECT count(document_amount) FROM gear_documents WHERE user_id=$1),
        (SELECT jsonb_object_agg(currency,value) FROM amounts),
        (SELECT ` + totals + ` FROM gear WHERE user_id=$1),
        (SELECT ` + totals + ` FROM gear_components WHERE user_id=$1)`
	var want workshop.LegacyTotals
	if err := q.QueryRow(ctx, check, userID).Scan(&want.Gear, &want.Parts, &want.Assignments, &want.ActivityAssignments,
		&want.Swaps, &want.Rotations, &want.Members, &want.Costs, &want.Amounts, &want.GearUsage, &want.PartUsage); err != nil {
		return fmt.Errorf("verify takeover: %w", err)
	}
	if want.Gear != got.Gear || want.Parts != got.Parts || want.Assignments != got.Assignments || want.ActivityAssignments != got.ActivityAssignments ||
		want.Swaps != got.Swaps || want.Rotations != got.Rotations || want.Members != got.Members || want.Costs != got.Costs ||
		!maps.Equal(want.Amounts, got.Amounts) || !maps.Equal(want.GearUsage, got.GearUsage) || !maps.Equal(want.PartUsage, got.PartUsage) {
		return &workshop.LegacyReconcileError{Code: workshop.LegacySourceTotals}
	}
	return nil
}
