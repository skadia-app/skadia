package database

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/gear"
	"github.com/skadia-app/skadia/services/api/internal/rules"
	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

func TestWorkshopConversionBlocksRulesAndUnexplainedActivities(t *testing.T) {
	ctx := t.Context()
	tx, err := testdb.Open(t).Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	run := func(query string, args ...any) {
		t.Helper()
		if _, err := tx.Exec(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	owner, source, bike, part, other, activity, doc := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	run(`INSERT INTO users (id,username,email,email_verified,registration_source) VALUES ($1,$2,$3,true,'test')`, owner, "test-"+owner[:8], owner+"@example.net")
	run(`SELECT set_config('app.current_user_id',$1,true),set_config('skadia.workshop_projection_owner',$1,true)`, owner)
	run(`INSERT INTO gear(id,user_id,name,type,scope,purchase_price,currency) VALUES($1,$2,'Chain','bike.chain','bike',10,'USD'),($3,$2,'Bike','bike','bike',null,null)`, source, owner, bike)
	run(`INSERT INTO gear_components(id,user_id,name,type,type_key,status) VALUES($1,$2,'Chain','chain','bike.chain','stored'),($3,$2,'Chain','chain','bike.chain','stored')`, part, owner, other)
	run(`INSERT INTO gear_documents(id,user_id,gear_id,doc_type,original_filename,content_type,file_size_bytes,file_hash,processing_status) VALUES($1,$2,$3,'invoice','Invoice','application/pdf',10,'test','processed')`, doc, owner, source)
	run(`INSERT INTO activities(id,user_id,sport_type,started_at,distance_m,is_group_secondary) VALUES($1,$2,'cycling','2026-03-03 12:00Z',30000,false)`, activity, owner)
	run(`INSERT INTO activity_gear_assignments(user_id,activity_id,gear_id,role_key,source) VALUES($1,$2,$3,'primary','user')`, owner, activity, source)
	c := gear.AccountCatalog{GearSchema: gear.Schema}
	src := workshop.Target{Kind: workshop.GearTarget, ID: source}
	input := workshop.ConversionInput{Action: "link", PartID: part, ConfirmIdentity: true}
	preview := func(want ...string) workshop.Conversion {
		t.Helper()
		s, err := loadWorkshopSnapshot(ctx, tx, owner)
		if err != nil {
			t.Fatal(err)
		}
		p := s.projection
		p.Timeline.Effective = []workshop.Span{{PartID: part, GearID: bike, Start: time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)}}
		v, issues, err := planWorkshopConversion(ctx, tx, s, c, src, input, p, nil, usageOf(t, s, s.projection), usageOf(t, s, p))
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, issue := range issues {
			if issue.Severity == "blocking" {
				got = append(got, issue.Code)
			}
		}
		slices.Sort(got)
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Fatalf("expected %v, got %v", want, got)
		}
		return v
	}
	preview("conversionMissingActivity")
	run(`INSERT INTO activity_gear_assignments(user_id,activity_id,gear_id,role_key,source) VALUES($1,$2,$3,'secondary','user')`, owner, activity, bike)
	proposal := preview()
	if len(proposal.Assignments) != 1 || proposal.Assignments[0].ActivityID != activity || !slices.Equal(proposal.DocumentIDs, []string{doc}) {
		t.Fatalf("missing evidence %+v", proposal)
	}
	run(`INSERT INTO automation_rules(user_id,name,is_active,conditions,actions) VALUES($1,'Inactive',false,'[]',$2)`, owner, fmt.Sprintf(`[{"action":"set_gear","params":{"gear_id":%q}}]`, source))
	preview("conversionRule")
	if err := applyWorkshopConversions(ctx, tx, owner, []workshop.Conversion{proposal}); !errors.Is(err, ErrWorkshopStale) {
		t.Fatalf("new rule bypassed preview: %v", err)
	}
	run(`UPDATE automation_rules SET actions='[]', conditions=$2 WHERE user_id=$1`, owner, fmt.Sprintf(`[{"field":"gear_id","op":"in","value":[%q]}]`, source))
	preview("conversionRule")
	run(`DELETE FROM automation_rules WHERE user_id=$1`, owner)
	run(`UPDATE activities SET rule_pending_gear_ids=ARRAY[$1::uuid] WHERE id=$2`, source, activity)
	preview("conversionProcessing")
	run(`UPDATE activities SET rule_pending_gear_ids='{}' WHERE id=$1`, activity)
	run(`INSERT INTO background_jobs(user_id,job_type,status) VALUES($1,'apply_rules','running')`, owner)
	preview("conversionRunningJob")
	run(`DELETE FROM background_jobs WHERE user_id=$1`, owner)
	run(`UPDATE gear_documents SET processing_status='pending' WHERE id=$1`, doc)
	preview("conversionDocumentProcessing")
	run(`UPDATE gear_documents SET processing_status='processed' WHERE id=$1`, doc)
	suggested := uuid.NewString()
	run(`INSERT INTO gear_components(id,user_id,gear_id,name,type,status,review_status) VALUES($1,$2,$3,'Quick link','other','stored','pending_review')`, suggested, owner, source)
	preview("conversionProposal")
	run(`DELETE FROM gear_components WHERE id=$1`, suggested)
	encoded, err := json.Marshal(preview())
	if err != nil {
		t.Fatal(err)
	}
	proposal = workshop.Conversion{}
	if err := json.Unmarshal(encoded, &proposal); err != nil {
		t.Fatal(err)
	}

	if err := lockWorkshopConversionActivities(ctx, tx, owner, []workshop.Conversion{proposal}); err != nil {
		t.Fatal(err)
	}
	if err := applyWorkshopConversions(ctx, tx, owner, []workshop.Conversion{proposal}); err != nil {
		t.Fatal(err)
	}
	var ok bool
	err = tx.QueryRow(ctx, `SELECT EXISTS (SELECT FROM gear WHERE id=$1 AND review_status='converted' AND purchase_price=10)
 AND EXISTS(SELECT FROM gear_documents WHERE id=$2 AND gear_id IS NULL AND component_id=$3)
 AND EXISTS(SELECT FROM gear_components WHERE id=$4 AND status='stored')
 AND (SELECT count(*) FROM activity_gear_assignments WHERE activity_id=$5)=1
 AND EXISTS(SELECT FROM activity_gear_assignments WHERE activity_id=$5 AND gear_id=$6)`, source, doc, part, other, activity, bike).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("lost original, receipt or assignments: %v", err)
	}
	rule := rules.SportTaxonomyRuleJSON{Branches: []byte(fmt.Sprintf(`[{"condition_groups":[{"conditions":[{"field":"gear_id","op":"eq","value":%q}]}]}]`, source))}
	if err := validateWorkshopRuleGearTx(ctx, tx, owner, rule); !errors.Is(err, ErrInvalidRuleReference) {
		t.Fatalf("new rule references converted gear: %v", err)
	}
}

func TestWorkshopConversionRuleWriterConcurrent(t *testing.T) {
	pool := testdb.Open(t)
	ctx := t.Context()
	begin := func() pgx.Tx {
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = tx.Rollback(ctx) })
		return tx
	}
	writer, rule := begin(), begin()
	owner, id := uuid.NewString(), uuid.NewString()
	if _, err := writer.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('workshop:' || $1::text,0))`, owner); err != nil {
		t.Fatal(err)
	}
	r := rules.SportTaxonomyRuleJSON{Actions: []byte(fmt.Sprintf(`[{"action":"set_gear","params":{"gear_id":%q}}]`, id))}
	if err := validateWorkshopRuleGearTx(ctx, rule, owner, r); !errors.Is(err, ErrWorkshopStale) {
		t.Fatalf("concurrent rule write: %v", err)
	}
}

func TestWorkshopConversionKeepOrCreateStoredPart(t *testing.T) {
	ctx := t.Context()
	tx, err := testdb.Open(t).Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	owner, keep, convert, part := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	if _, err := tx.Exec(ctx, `INSERT INTO users (id,username,email,email_verified,registration_source)
 VALUES ($1,$2,$3,true,'test')`, owner, "test-"+owner[:8], owner+"@example.net"); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `SELECT set_config('app.current_user_id',$1,true),set_config('skadia.workshop_projection_owner',$1,true)`, owner); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO gear(id,user_id,name,type,scope) VALUES
 ($1,$2,'A','bike.chain','bike'),($3,$2,'A','bike.chain','bike')`, keep, owner, convert); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `UPDATE gear SET brand='Forge',model='R11',notes='new in box',weight_g=244,
 purchase_date='2025-08-03',purchase_price=43.25,currency='USD',
 attributes='{"serial_number":"serial-123","bike.speeds":11,"dimensions":"test"}'
 WHERE id=$1`, convert); err != nil {
		t.Fatal(err)
	}
	// The user took the item off one ride and chose other gear for another.
	if _, err := tx.Exec(ctx, `WITH rides AS (INSERT INTO activities(user_id,sport_type,started_at) VALUES($1,'cycling','2025-09-01'),($1,'cycling','2025-09-02') RETURNING id,started_at),
 used AS (INSERT INTO activity_gear_assignments(user_id,activity_id,gear_id,role_key,source) SELECT $1,id,$2,'primary','user' FROM rides),
 proposed AS (INSERT INTO workshop_assignment_reviews(user_id,activity_id,gear_id,started_at,source) SELECT $1,id,$3,started_at,'import' FROM rides)
 INSERT INTO activity_gear_removals(activity_id,gear_id) SELECT id,$3 FROM rides LIMIT 1`, owner, keep, convert); err != nil {
		t.Fatal(err)
	}
	s, err := loadWorkshopSnapshot(ctx, tx, owner)
	if err != nil {
		t.Fatal(err)
	}
	c := gear.AccountCatalog{GearSchema: gear.Schema}
	plan := func(source string, input workshop.ConversionInput) (workshop.Conversion, error) {
		v, issues, err := planWorkshopConversion(ctx, tx, s, c, workshop.Target{Kind: workshop.GearTarget, ID: source}, input, s.projection, nil, usageOf(t, s, s.projection), usageOf(t, s, s.projection))
		if len(issues) > 0 {
			t.Fatal(issues)
		}
		return v, err
	}
	first, err := plan(keep, workshop.ConversionInput{Action: "keep", TypeKey: "bike.road"})
	if err != nil {
		t.Fatal(err)
	}
	dest := workshop.Target{Kind: workshop.PartTarget, ID: part}
	if _, err := workshopConversionIdentityInput(ctx, tx, uuid.NewString(), convert); !errors.Is(err, ErrWorkshopTarget) {
		t.Fatalf("foreign metadata: %v", err)
	}
	input, err := workshopConversionIdentityInput(ctx, tx, owner, convert)
	if err != nil || input.Condition != "used" {
		t.Fatalf("source metadata: %+v %v", input, err)
	}
	item, err := workshop.ResolveIdentity(c, dest, input)
	if err != nil {
		t.Fatal(err)
	}
	s.byTarget[dest] = WorkshopItem{Target: dest, Review: "none", TypeKey: item.TypeKey}
	if _, err := plan(convert, workshop.ConversionInput{Action: "link", PartID: part, ConfirmIdentity: true}); !errors.Is(err, ErrWorkshopInvalid) {
		t.Fatalf("new part mistaken for existing physical item: %v", err)
	}
	second, err := plan(convert, workshop.ConversionInput{Action: "convert", PartID: part})
	if err != nil {
		t.Fatal(err)
	}
	if err := insertWorkshopIdentities(ctx, tx, owner, []workshop.Identity{item}); err != nil {
		t.Fatal(err)
	}
	if err := applyWorkshopConversions(ctx, tx, owner, []workshop.Conversion{first, second}); err != nil {
		t.Fatal(err)
	}
	// Project the selected legacy opening onto a new stored part. The
	// source purchase remains the only cost record.
	s, err = loadWorkshopSnapshot(ctx, tx, owner)
	if err != nil {
		t.Fatal(err)
	}
	p := s.projection
	src := workshop.Target{Kind: workshop.GearTarget, ID: convert}
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	p.Openings[src] = map[workshop.Metric]workshop.Opening{workshop.DistanceM: {Target: src, Source: "legacy", At: at, Value: 320000}}
	if err := second.ApplyOpenings(&p); err != nil {
		t.Fatal(err)
	}
	p.Statuses = []workshop.StatusChange{{Target: dest, At: at, State: workshop.StatusStored},
		{Target: workshop.Target{Kind: workshop.GearTarget, ID: keep}, At: at, State: workshop.StatusActive}}
	p.Lifecycle, err = workshop.BuildLifecycle(p.Timeline, p.Statuses)
	if err != nil {
		t.Fatal(err)
	}
	p.Zone = "UTC"
	if err := s.projectCurrent(ctx, tx, p, nil); err != nil {
		t.Fatal(err)
	}
	var ok bool
	err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM gear WHERE id=$1 AND type='bike.road' AND scope='bike' AND review_status='none')
 AND EXISTS(SELECT FROM gear WHERE id=$2 AND review_status='converted' AND purchase_price=43.25 AND currency='USD' AND attributes->>'serial_number'='serial-123')
 AND EXISTS(SELECT FROM gear_components WHERE id=$3 AND gear_id IS NULL AND status='stored' AND part_number>0
 AND purchase_price IS NULL AND purchase_date='2025-08-03' AND total_distance_m=320000
 AND serial_number='serial-123' AND attributes->>'bike.speeds'='11' AND attributes->>'dimensions'='test'
 AND brand='Forge' AND model='R11' AND notes='new in box' AND weight_g=244)`, keep, convert, part).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("incorrect equipment or storage status: %v", err)
	}
	var removals, proposals int
	if err := tx.QueryRow(ctx, `SELECT (SELECT count(*) FROM activity_gear_removals WHERE gear_id=$1),(SELECT count(*) FROM workshop_assignment_reviews WHERE gear_id=$1)`, convert).Scan(&removals, &proposals); err != nil || removals+proposals != 0 {
		t.Fatalf("converted gear keeps %d removals and %d proposals: %v", removals, proposals, err)
	}
	if err := applyWorkshopConversions(ctx, tx, owner, []workshop.Conversion{second}); !errors.Is(err, ErrWorkshopStale) {
		t.Fatalf("origin was reused: %v", err)
	}
}

func usageOf(t *testing.T, s *workshopSnapshot, p workshop.Projection) workshopUsage {
	t.Helper()
	u, err := s.usage(p)
	if err != nil {
		t.Fatal(err)
	}
	return u
}
