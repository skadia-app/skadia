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

	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

type workshopMergeTest struct {
	t     *testing.T
	db    *DB
	owner string
}

func (x workshopMergeTest) run(query string, args ...any) {
	x.t.Helper()
	if _, err := x.db.Pool.Exec(x.t.Context(), query, args...); err != nil {
		x.t.Fatal(err)
	}
}

func (x workshopMergeTest) revision() string {
	x.t.Helper()
	var rev string
	err := x.db.Pool.QueryRow(x.t.Context(), `SELECT revision::text FROM workshop_accounts WHERE user_id=$1`, x.owner).Scan(&rev)
	if errors.Is(err, pgx.ErrNoRows) {
		return "0"
	}
	if err != nil {
		x.t.Fatal(err)
	}
	return rev
}

func (x workshopMergeTest) commit(changes ...WorkshopChange) WorkshopResult {
	x.t.Helper()
	r := WorkshopRequest{RequestID: uuid.NewString(), Revision: x.revision(), Changes: changes}
	p, err := x.db.PreviewWorkshop(x.t.Context(), x.owner, r)
	if err != nil {
		x.t.Fatal(err)
	}
	r.Digest = p.Digest
	result, err := x.db.CommitWorkshop(x.t.Context(), x.owner, r)
	if err != nil {
		x.t.Fatalf("commit: %v %+v", err, p.Issues)
	}
	return result
}

func (x workshopMergeTest) merge(source WorkshopRef, primary string, decisions map[string]string) WorkshopRequest {
	data, _ := json.Marshal(map[string]string{"primaryId": primary})
	return WorkshopRequest{RequestID: uuid.NewString(), Revision: x.revision(), Decisions: decisions, Changes: []WorkshopChange{
		{Kind: "merge", At: time.Now().UTC(), Order: 1, Target: source, Data: data},
	}}
}

func workshopIssueCodes(issues []WorkshopIssue) []string {
	var codes []string
	for _, issue := range issues {
		codes = append(codes, issue.Code)
	}
	slices.Sort(codes)
	return codes
}

// Two records of one chain with openings of 300 and 320 km at the same
// time and the same 40 EUR service with a receipt on each record.
func TestWorkshopMergePartsOpeningChoiceAndService(t *testing.T) {
	db, owner := gearTestDB(t)
	ctx := t.Context()
	x := workshopMergeTest{t, db, owner}
	at := time.Now().UTC().Truncate(time.Second).Add(-3 * time.Hour)
	bike, a, b := WorkshopRef{Kind: "gear", LocalRef: "bike"}, WorkshopRef{Kind: "part", LocalRef: "a"}, WorkshopRef{Kind: "part", LocalRef: "b"}
	setup := x.commit(
		WorkshopChange{Kind: "takeover", At: at, Target: WorkshopRef{Kind: "account"}, Data: json.RawMessage(`{"zone":"UTC"}`)},
		WorkshopChange{Kind: "create", At: at, Order: 1, Target: bike, Data: json.RawMessage(`{"identity":{"typeKey":"bike.road","name":"Road"}}`)},
		WorkshopChange{Kind: "create", At: at, Order: 2, Target: a, Data: json.RawMessage(`{"identity":{"typeKey":"bike.chain","name":"Chain"}}`)},
		WorkshopChange{Kind: "create", At: at, Order: 3, Target: b, Data: json.RawMessage(`{"identity":{"typeKey":"bike.chain","name":"Chain"}}`)},
		WorkshopChange{Kind: "move", At: at, Order: 4, Target: b, Data: json.RawMessage(`{"moves":[{"partId":"b","gearId":"bike","slot":"chain"}]}`)},
		WorkshopChange{Kind: "opening", At: at, Order: 5, Target: a, Data: json.RawMessage(`{"balances":{"distance_m":300000}}`)},
		WorkshopChange{Kind: "opening", At: at, Order: 6, Target: b, Data: json.RawMessage(`{"balances":{"distance_m":320000}}`)},
	)
	bikeID, partA, partB := setup.References["bike"].ID, setup.References["a"].ID, setup.References["b"].ID
	docs := map[string]string{partA: uuid.NewString(), partB: uuid.NewString()}
	services := map[string]string{}
	serviceAt := at.Add(time.Hour)
	for _, part := range []string{partA, partB} {
		x.run(`INSERT INTO gear_documents(id,user_id,component_id,original_filename,content_type,file_size_bytes,processing_status)
 VALUES($1,$2,$3,'Receipt','application/pdf',10,'processed')`, docs[part], owner, part)
		target := WorkshopRef{Kind: "part", ID: part}
		result := x.commit(
			WorkshopChange{Kind: "service", Ref: "work", At: serviceAt, Target: target, Data: json.RawMessage(`{"service":{"event":{"description":"Clean"}}}`)},
			WorkshopChange{Kind: "cost", At: serviceAt, Order: 1, Target: target, Data: json.RawMessage(`{"cost":{"receipt":{"id":"` + docs[part] + `"}}}`)},
			WorkshopChange{Kind: "cost", At: serviceAt, Order: 2, Target: target, Data: json.RawMessage(`{"cost":{"posting":{"kind":"service","state":"booked","amount":"40","currency":"EUR","storage":true,"serviceId":"work","receiptIds":["` + docs[part] + `"]}}}`)},
		)
		services[part] = result.OperationIDs[0]
	}
	activity := uuid.NewString()
	x.run(`INSERT INTO activities(id,user_id,sport_type,started_at,distance_m,is_group_secondary) VALUES($1,$2,'cycling',$3,30000,false)`, activity, owner, at.Add(2*time.Hour))
	x.run(`INSERT INTO activity_gear_assignments(user_id,activity_id,gear_id,role_key,source) VALUES($1,$2,$3,'primary','user')`, owner, activity, bikeID)

	source := WorkshopRef{Kind: "part", ID: partA}
	openingKey := "merge:" + partA + ":opening:distance_m"
	eventKey := fmt.Sprintf("merge:%s:event:operation:%s:operation:%s", partA, services[partA], services[partB])
	r := x.merge(source, partB, nil)
	preview, err := db.PreviewWorkshop(ctx, owner, r)
	if err != nil {
		t.Fatal(err)
	}
	if got := workshopIssueCodes(preview.Issues); !slices.Equal(got, []string{"mergeDuplicateEvent", "mergeOpening"}) {
		t.Fatalf("issues %+v", preview.Issues)
	}
	for _, issue := range preview.Issues {
		want := map[string][]string{openingKey: {"source", "primary"}, eventKey: {"same", "separate"}}[issue.Key]
		if want == nil || !slices.Equal(issue.Choices, want) || issue.Severity != "blocking" {
			t.Fatalf("issue %+v", issue)
		}
	}
	if m := preview.Merge; m == nil || m.Result != nil {
		t.Fatalf("totals before the decisions: %+v", m)
	}
	r.Digest = preview.Digest
	if _, err := db.CommitWorkshop(ctx, owner, r); !errors.Is(err, ErrWorkshopInvalid) {
		t.Fatalf("committed without decisions: %v", err)
	}
	for _, bad := range []map[string]string{
		{openingKey: "primary", eventKey: "same", "merge:" + partA + ":opening:uses": "primary"},
		{openingKey: "both", eventKey: "same"},
	} {
		if _, err := db.PreviewWorkshop(ctx, owner, x.merge(source, partB, bad)); !errors.Is(err, ErrWorkshopInvalid) {
			t.Fatalf("accepted decisions %v: %v", bad, err)
		}
	}
	r = x.merge(source, partB, map[string]string{openingKey: "primary", eventKey: "same"})
	preview, err = db.PreviewWorkshop(ctx, owner, r)
	if err != nil || len(preview.Issues) != 0 {
		t.Fatalf("preview %+v: %v", preview.Issues, err)
	}
	m := preview.Merge
	if m == nil || m.Result == nil || !m.KeepsAlias || m.Moved["documents"] != 1 || m.Moved["maintenance"] != 1 || m.Moved["costs"] != 1 ||
		m.Source.Number == m.Primary.Number || m.Source.LastUsedAt != nil || m.Primary.LastUsedAt == nil ||
		m.Source.Totals[workshop.DistanceM].Value != 300000 || m.Result.Totals[workshop.DistanceM].Value != 350000 {
		t.Fatalf("consequences %+v", m)
	}
	r.Digest = preview.Digest
	if _, err := db.CommitWorkshop(ctx, owner, r); err != nil {
		t.Fatal(err)
	}

	var ok bool
	err = db.Pool.QueryRow(ctx, `SELECT
 EXISTS(SELECT FROM gear_components WHERE id=$1 AND review_status='converted' AND gear_id IS NULL) AND
 EXISTS(SELECT FROM gear_components WHERE id=$2 AND review_status<>'converted' AND total_distance_m=350000 AND gear_id=$3) AND
 (SELECT count(*) FROM gear_documents WHERE component_id=$2 AND id=ANY($4::uuid[]))=2`, partA, partB, bikeID, []string{docs[partA], docs[partB]}).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("merged records: %v", err)
	}
	v, err := db.WorkshopView(ctx, owner, WorkshopQuery{Part: partA, View: "costs"})
	if err != nil || v.RedirectedFrom != partA || v.Costs == nil || len(v.Costs.Totals) != 1 || v.Costs.Totals[0].Amount != "40" {
		t.Fatalf("redirected costs %+v: %v", v.Costs, err)
	}

	// Later work on the primary replays; the merged record takes no changes.
	x.commit(WorkshopChange{Kind: "service", At: time.Now().UTC(), Target: WorkshopRef{Kind: "part", ID: partB}, Data: json.RawMessage(`{"service":{"event":{"description":"Wax"}}}`)})
	late := WorkshopRequest{RequestID: uuid.NewString(), Revision: x.revision(), Changes: []WorkshopChange{
		{Kind: "service", At: time.Now().UTC(), Target: source, Data: json.RawMessage(`{"service":{"event":{"description":"Wax"}}}`)}}}
	if _, err := db.PreviewWorkshop(ctx, owner, late); !errors.Is(err, ErrWorkshopTarget) {
		t.Fatalf("change to merged part: %v", err)
	}
	if _, err := loadWorkshopSnapshot(ctx, db.Pool, owner); err != nil {
		t.Fatalf("replay after merge: %v", err)
	}
	x.checkSharedExpense(partB, services[partB], serviceAt)
}

// Equipment openings come from the takeover. A rule and a pending rule
// result on the duplicate block the merge independently.
func TestWorkshopMergeGearOpeningsAndDependencies(t *testing.T) {
	db, owner := gearTestDB(t)
	ctx := t.Context()
	x := workshopMergeTest{t, db, owner}
	source, primary, activity := uuid.NewString(), uuid.NewString(), uuid.NewString()
	x.run(`INSERT INTO gear(id,user_id,name,type,scope,total_distance_m) VALUES($1,$3,'Road 2','bike','bike',300000),($2,$3,'Road','bike','bike',320000)`, source, primary, owner)
	at := time.Now().UTC().Truncate(time.Second).Add(-2 * time.Hour)
	x.commit(WorkshopChange{Kind: "takeover", At: at, Target: WorkshopRef{Kind: "account"}, Data: json.RawMessage(`{"zone":"UTC"}`)})
	x.run(`INSERT INTO activities(id,user_id,sport_type,started_at,distance_m,is_group_secondary) VALUES($1,$2,'cycling',$3,30000,false)`, activity, owner, at.Add(time.Hour))
	x.run(`INSERT INTO activity_gear_assignments(user_id,activity_id,gear_id,role_key,source) VALUES($1,$2,$3,'primary','user')`, owner, activity, source)
	ref := WorkshopRef{Kind: "gear", ID: source}
	key := "merge:" + source + ":opening:distance_m"
	codes := func(decisions map[string]string) []string {
		t.Helper()
		p, err := db.PreviewWorkshop(ctx, owner, x.merge(ref, primary, decisions))
		if err != nil {
			t.Fatal(err)
		}
		return workshopIssueCodes(p.Issues)
	}
	if got := codes(nil); !slices.Contains(got, "mergeOpening") {
		t.Fatalf("missing opening choice: %v", got)
	}
	x.run(`INSERT INTO automation_rules(user_id,name,is_active,conditions,actions) VALUES($1,'Road',true,'[]',$2)`, owner, fmt.Sprintf(`[{"action":"set_gear","params":{"gear_id":%q}}]`, source))
	if got := codes(map[string]string{key: "primary"}); !slices.Equal(got, []string{"conversionRule"}) {
		t.Fatalf("rule: %v", got)
	}
	x.run(`DELETE FROM automation_rules WHERE user_id=$1`, owner)
	x.run(`UPDATE activities SET rule_pending_gear_ids=ARRAY[$1::uuid] WHERE id=$2`, source, activity)
	if got := codes(map[string]string{key: "primary"}); !slices.Equal(got, []string{"conversionProcessing"}) {
		t.Fatalf("pending assignment: %v", got)
	}
	x.run(`UPDATE activities SET rule_pending_gear_ids='{}' WHERE id=$1`, activity)

	// A rule created after the preview invalidates its confirmation.
	r := x.merge(ref, primary, map[string]string{key: "primary"})
	preview, err := db.PreviewWorkshop(ctx, owner, r)
	if err != nil || len(preview.Issues) != 0 {
		t.Fatalf("preview %+v: %v", preview.Issues, err)
	}
	r.Digest = preview.Digest
	x.run(`INSERT INTO automation_rules(user_id,name,is_active,conditions,actions) VALUES($1,'Road',false,'[]',$2)`, owner, fmt.Sprintf(`[{"action":"set_gear","params":{"gear_id":%q}}]`, source))
	if _, err := db.CommitWorkshop(ctx, owner, r); err == nil {
		t.Fatal("confirmed merge despite a new rule")
	}
	x.run(`DELETE FROM automation_rules WHERE user_id=$1`, owner)
	r = x.merge(ref, primary, map[string]string{key: "primary"})
	preview, err = db.PreviewWorkshop(ctx, owner, r)
	if err != nil || len(preview.Issues) != 0 {
		t.Fatalf("preview %+v: %v", preview.Issues, err)
	}
	r.Digest = preview.Digest
	if _, err := db.CommitWorkshop(ctx, owner, r); err != nil {
		t.Fatal(err)
	}
	var total float64
	if err := db.Pool.QueryRow(ctx, `SELECT total_distance_m FROM gear WHERE id=$1`, primary).Scan(&total); err != nil || total != 350000 {
		t.Fatalf("primary total %v: %v", total, err)
	}
}

// Status changes of the merged record do not move. The preview names them
// even when both records now have the same status, until they are cancelled.
func TestWorkshopMergeNamesOwnStatusChanges(t *testing.T) {
	db, owner := gearTestDB(t)
	x := workshopMergeTest{t, db, owner}
	source, primary := uuid.NewString(), uuid.NewString()
	x.run(`INSERT INTO gear(id,user_id,name,type,scope) VALUES($1,$3,'Road 2','bike','bike'),($2,$3,'Road','bike','bike')`, source, primary, owner)
	at := time.Now().UTC().Truncate(time.Second).Add(-3 * time.Hour)
	x.commit(WorkshopChange{Kind: "takeover", At: at, Target: WorkshopRef{Kind: "account"}, Data: json.RawMessage(`{"zone":"UTC"}`)})
	ref := WorkshopRef{Kind: "gear", ID: source}
	status := func(hours int, state string) string {
		t.Helper()
		result := x.commit(WorkshopChange{Kind: "status", At: at.Add(time.Duration(hours) * time.Hour), Target: ref, Data: json.RawMessage(`{"state":"` + state + `"}`)})
		return result.OperationIDs[0]
	}
	stored, active := status(1, "stored"), status(2, "active")
	issues := func() []WorkshopIssue {
		t.Helper()
		p, err := db.PreviewWorkshop(t.Context(), owner, x.merge(ref, primary, nil))
		if err != nil {
			t.Fatal(err)
		}
		return p.Issues
	}
	got := issues()
	if codes := workshopIssueCodes(got); !slices.Equal(codes, []string{"mergeStatusHistory", "mergeStatusHistory"}) {
		t.Fatalf("own status changes: %v", codes)
	}
	// Each names its entry by kind and time.
	for i, hours := range []int{1, 2} {
		if p := got[i].Parameters; p["kind"] != "status" || p["at"] != at.Add(time.Duration(hours)*time.Hour).Format(time.RFC3339Nano) {
			t.Errorf("entry %d: %v", i, p)
		}
	}
	cancel := func(id string) {
		t.Helper()
		x.commit(WorkshopChange{Kind: "cancel", At: time.Now().UTC(), Target: ref, Supersedes: id, Data: json.RawMessage(`{}`)})
	}
	cancel(active)
	// Now stored while the other is active: cancelling is still all there is
	// to do, not changing the status of the item that stays.
	if codes := workshopIssueCodes(issues()); !slices.Equal(codes, []string{"mergeStatusHistory"}) {
		t.Fatalf("with a different status: %v", codes)
	}
	cancel(stored)
	if got := workshopIssueCodes(issues()); len(got) != 0 {
		t.Fatalf("after cancelling them: %v", got)
	}
}

// An opening taken over from one record must not absorb earlier rides that
// were recorded only on the other record.
func TestWorkshopMergeGearOpeningCoverage(t *testing.T) {
	db, owner := gearTestDB(t)
	ctx := t.Context()
	x := workshopMergeTest{t, db, owner}
	source, primary, activity := uuid.NewString(), uuid.NewString(), uuid.NewString()
	x.run(`INSERT INTO gear(id,user_id,name,type,scope,total_distance_m) VALUES($1,$3,'Road 2','bike','bike',NULL),($2,$3,'Road','bike','bike',320000)`, source, primary, owner)
	at := time.Now().UTC().Truncate(time.Second).Add(-2 * time.Hour)
	x.run(`INSERT INTO activities(id,user_id,sport_type,started_at,distance_m,is_group_secondary) VALUES($1,$2,'cycling',$3,30000,false)`, activity, owner, at.Add(-time.Hour))
	x.run(`INSERT INTO activity_gear_assignments(user_id,activity_id,gear_id,role_key,source) VALUES($1,$2,$3,'primary','user')`, owner, activity, source)
	x.run(`UPDATE gear SET total_distance_m=30000,total_activities=1 WHERE id=$1`, source)
	x.commit(WorkshopChange{Kind: "takeover", At: at, Target: WorkshopRef{Kind: "account"}, Data: json.RawMessage(`{"zone":"UTC"}`)})
	// The source total is reproduced by its ride, so only the primary has an
	// opening. Taking it over would hide the earlier ride of the source.
	p, err := db.PreviewWorkshop(ctx, owner, x.merge(WorkshopRef{Kind: "gear", ID: source}, primary, nil))
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, issue := range p.Issues {
		if issue.Code == "mergeOpeningCoverage" && issue.Severity == "blocking" && len(issue.Choices) == 0 {
			found = true
		}
	}
	if !found {
		t.Fatalf("absorbed earlier ride: %+v", p.Issues)
	}
}

// The journal has no entry for a setup a merge could move, and none that moves
// a rotation, so both have to be settled first.
func TestWorkshopMergeGearKeepsSetupsAndRotations(t *testing.T) {
	db, owner := gearTestDB(t)
	x := workshopMergeTest{t, db, owner}
	source, primary := uuid.NewString(), uuid.NewString()
	x.run(`INSERT INTO gear(id,user_id,name,type,scope) VALUES($1,$3,'Road 2','bike','bike'),($2,$3,'Road','bike','bike')`, source, primary, owner)
	x.run(`INSERT INTO bike_setups(gear_id,name) VALUES($1,'Travel')`, source)
	x.run(`INSERT INTO chain_rotation_groups(user_id,gear_id,name) VALUES($1,$2,'Chains')`, owner, source)
	x.commit(WorkshopChange{Kind: "takeover", At: time.Now().UTC().Add(-time.Hour), Target: WorkshopRef{Kind: "account"}, Data: json.RawMessage(`{"zone":"UTC"}`)})
	p, err := db.PreviewWorkshop(t.Context(), owner, x.merge(WorkshopRef{Kind: "gear", ID: source}, primary, nil))
	if err != nil {
		t.Fatal(err)
	}
	if got := workshopIssueCodes(p.Issues); !slices.Contains(got, "conversionSetup") || !slices.Contains(got, "mergeRotation") || p.Merge.Result != nil {
		t.Fatalf("setup and rotation: %v", got)
	}
}
