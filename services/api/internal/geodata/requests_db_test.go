package geodata

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/capabilities"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/osm"
)

// requestTestUser inserts a user through q and returns its id. Users
// inserted in a test transaction vanish with its rollback; others are
// removed (with their requests and notifications) when the test ends.
func requestTestUser(t *testing.T, q Querier, admin bool) string {
	t.Helper()
	id := uuid.NewString()
	if _, err := q.Exec(context.Background(), `
		INSERT INTO users (id, username, email, email_verified, registration_source, is_admin)
		VALUES ($1, $2, $3, true, 'test', $4)`,
		id, "areq_"+id[:8], "areq_"+id[:8]+"@example.com", admin); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	if pool, ok := q.(*pgxpool.Pool); ok {
		t.Cleanup(func() {
			ctx := context.Background()
			_, _ = pool.Exec(ctx, `DELETE FROM notifications WHERE user_id = $1`, id)
			_, _ = pool.Exec(ctx, `DELETE FROM users WHERE id = $1`, id)
		})
	}
	return id
}

// requestNotifications returns the params of userID's notifications with
// message key key that name request requestID.
func requestNotifications(t *testing.T, q Querier, userID, key, requestID string) []map[string]any {
	t.Helper()
	rows, err := q.Query(context.Background(), `
		SELECT data FROM notifications
		 WHERE user_id = $1 AND category = 'geodata' AND data->>'key' = $2 AND data->'params'->>'request_id' = $3
		 ORDER BY created_at, id`, userID, key, requestID)
	if err != nil {
		t.Fatalf("read notifications: %v", err)
	}
	defer rows.Close()
	var out []map[string]any
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			t.Fatal(err)
		}
		var data struct {
			Params map[string]any `json:"params"`
		}
		if err := json.Unmarshal(raw, &data); err != nil {
			t.Fatal(err)
		}
		out = append(out, data.Params)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func catalogRequest(userID, region string) NewAreaRequest {
	return NewAreaRequest{UserID: userID, Kind: AreaKindCatalog, RegionID: region, Features: []string{"osm_data"}}
}

// requestableRegions returns the ids of n catalogue regions a user can
// request.
func requestableRegions(t *testing.T, n int) []string {
	t.Helper()
	var out []string
	for _, r := range osm.Regions {
		if !r.SourceMissing && ValidID(r.ID) {
			out = append(out, r.ID)
		}
		if len(out) == n {
			return out
		}
	}
	t.Fatalf("the catalogue has fewer than %d requestable regions", n)
	return nil
}

func rectRequest(userID string) NewAreaRequest {
	return NewAreaRequest{UserID: userID, Kind: AreaKindBBox,
		BBox:     &BBox{MinLon: 6.0, MinLat: 49.6, MaxLon: 6.2, MaxLat: 49.8},
		Features: []string{"osm_data", "elevation"}, Note: "  Für Touren im Tal  "}
}

func mustCreateRequest(t *testing.T, db DB, n NewAreaRequest) AreaRequest {
	t.Helper()
	r, err := CreateAreaRequest(context.Background(), db, n, 0, nil)
	if err != nil {
		t.Fatalf("CreateAreaRequest: %v", err)
	}
	return r
}

func TestAreaRequests_CreateValidation(t *testing.T) {
	tx := storeTestTx(t)
	ctx := context.Background()
	user := requestTestUser(t, tx, false)

	r := mustCreateRequest(t, tx, rectRequest(user))
	if r.Status != RequestPending || r.Kind != AreaKindBBox || r.BBox == nil || r.BBox.MinLon != 6.0 ||
		r.Note != "Für Touren im Tal" || r.RegionID != "" || len(r.Features) != 2 || r.UserID != user {
		t.Fatalf("request = %+v", r)
	}

	notOffered := func(c string) bool { return c != capabilities.KeyOSMImport }
	for _, tc := range []struct {
		name       string
		n          NewAreaRequest
		maxSqDeg   float64
		configured func(string) bool
		check      func(error) bool
	}{
		{"unknown region", catalogRequest(user, "no-such-region"), 0, nil,
			func(err error) bool { return errors.Is(err, ErrUnknownRegion) }},
		{"bad region id", catalogRequest(user, "../x"), 0, nil,
			func(err error) bool { return errors.Is(err, ErrUnknownRegion) }},
		{"catalogue with bbox", NewAreaRequest{UserID: user, Kind: AreaKindCatalog, RegionID: "luxembourg",
			BBox: &BBox{MinLon: 6, MinLat: 49, MaxLon: 7, MaxLat: 50}, Features: []string{"osm_data"}}, 0, nil,
			areaErrorCode(CodeRequestKindInvalid)},
		{"rectangle with region", NewAreaRequest{UserID: user, Kind: AreaKindBBox, RegionID: "luxembourg",
			BBox: &BBox{MinLon: 6, MinLat: 49, MaxLon: 7, MaxLat: 50}, Features: []string{"osm_data"}}, 0, nil,
			areaErrorCode(CodeRequestKindInvalid)},
		{"unknown kind", NewAreaRequest{UserID: user, Kind: "world", Features: []string{"osm_data"}}, 0, nil,
			areaErrorCode(CodeRequestKindInvalid)},
		{"no rectangle", NewAreaRequest{UserID: user, Kind: AreaKindBBox, Features: []string{"osm_data"}}, 0, nil,
			areaErrorCode(CodeBBoxInvalid)},
		{"rectangle too large", rectRequest(user), 0.01, nil, areaErrorCode(CodeBBoxInvalid)},
		{"rectangle beyond 85°", NewAreaRequest{UserID: user, Kind: AreaKindBBox,
			BBox: &BBox{MinLon: 6, MinLat: 85, MaxLon: 7, MaxLat: 86}, Features: []string{"osm_data"}}, 0, nil,
			areaErrorCode(CodeBBoxInvalid)},
		{"unknown feature", NewAreaRequest{UserID: user, Kind: AreaKindCatalog, RegionID: "luxembourg",
			Features: []string{"teleport"}}, 0, nil, featureErrorCode(CodeUnknownFeature)},
		{"no feature", NewAreaRequest{UserID: user, Kind: AreaKindCatalog, RegionID: "luxembourg"}, 0, nil,
			featureErrorCode(CodeNoFeature)},
		{"requirement missing", NewAreaRequest{UserID: user, Kind: AreaKindCatalog, RegionID: "luxembourg",
			Features: []string{"coverage"}}, 0, nil, featureErrorCode(CodeRequirementMissing)},
		{"feature not offered", NewAreaRequest{UserID: user, Kind: AreaKindCatalog, RegionID: "luxembourg",
			Features: []string{"osm_data"}}, 0, notOffered, featureErrorCode(CodeFeatureNotOffered)},
		{"note too long", NewAreaRequest{UserID: user, Kind: AreaKindCatalog, RegionID: "luxembourg",
			Features: []string{"osm_data"}, Note: strings.Repeat("ä", MaxAreaRequestNote+1)}, 0, nil,
			areaErrorCode(CodeRequestNoteTooLong)},
	} {
		if _, err := CreateAreaRequest(ctx, tx, tc.n, tc.maxSqDeg, tc.configured); !tc.check(err) {
			t.Errorf("%s: err = %v", tc.name, err)
		}
	}
	// A note of exactly the maximum in multi-byte characters is accepted.
	n := catalogRequest(user, "luxembourg")
	n.Note = strings.Repeat("ä", MaxAreaRequestNote)
	mustCreateRequest(t, tx, n)
}

func areaErrorCode(code string) func(error) bool {
	return func(err error) bool {
		ae, ok := errors.AsType[*AreaError](err)
		return ok && ae.Code == code
	}
}

func featureErrorCode(code string) func(error) bool {
	return func(err error) bool {
		fe, ok := errors.AsType[*FeatureError](err)
		return ok && fe.Code == code
	}
}

func TestAreaRequests_LifecycleAndIsolation(t *testing.T) {
	tx := storeTestTx(t)
	ctx := context.Background()
	alice := requestTestUser(t, tx, false)
	bob := requestTestUser(t, tx, false)
	admin := requestTestUser(t, tx, true)

	ra := mustCreateRequest(t, tx, rectRequest(alice))
	rb := mustCreateRequest(t, tx, catalogRequest(bob, "luxembourg"))

	// Every active admin is told about each new request, without the
	// rectangle and the note; the requesters are not.
	created := requestNotifications(t, tx, admin, NotifyAreaRequestCreated, ra.ID)
	if len(created) != 1 || created[0]["kind"] != AreaKindBBox || created[0]["note"] != nil || created[0]["bbox"] != nil {
		t.Fatalf("admin notification of alice's request = %+v", created)
	}
	if got := requestNotifications(t, tx, admin, NotifyAreaRequestCreated, rb.ID); len(got) != 1 ||
		got[0]["region_id"] != "luxembourg" || got[0]["label"] == "" {
		t.Fatalf("admin notification of bob's request = %+v", got)
	}
	if got := requestNotifications(t, tx, alice, NotifyAreaRequestCreated, ra.ID); len(got) != 0 {
		t.Fatalf("requester got the admin notification: %+v", got)
	}

	// Each user lists only their own requests.
	own, err := ListOwnAreaRequests(ctx, tx, alice)
	if err != nil || len(own) != 1 || own[0].ID != ra.ID {
		t.Fatalf("alice's list = %+v, %v", own, err)
	}
	own, err = ListOwnAreaRequests(ctx, tx, bob)
	if err != nil || len(own) != 1 || own[0].ID != rb.ID {
		t.Fatalf("bob's list = %+v, %v", own, err)
	}

	// Negative control: bob cannot withdraw alice's request; it stays
	// pending.
	if err := WithdrawAreaRequest(ctx, tx, bob, ra.ID); !errors.Is(err, ErrRequestNotFound) {
		t.Fatalf("foreign withdraw: %v", err)
	}
	if err := WithdrawAreaRequest(ctx, tx, bob, "not-a-uuid"); !errors.Is(err, ErrRequestNotFound) {
		t.Fatalf("withdraw of a malformed id: %v", err)
	}
	if own, _ := ListOwnAreaRequests(ctx, tx, alice); len(own) != 1 || own[0].Status != RequestPending {
		t.Fatalf("alice's request after bob's withdraw = %+v", own)
	}

	// The admin list holds both with their requesters, pending first.
	all, _, err := ListAreaRequests(ctx, tx, AreaRequestListOptions{Limit: MaxAreaRequestPage})
	if err != nil {
		t.Fatal(err)
	}
	mine := map[string]AdminAreaRequest{}
	for _, r := range all {
		if r.UserID == alice || r.UserID == bob {
			mine[r.ID] = r
		}
	}
	if len(mine) != 2 || mine[ra.ID].Requester.ID != alice || mine[ra.ID].Requester.Username == "" ||
		mine[ra.ID].Note != "Für Touren im Tal" || mine[ra.ID].BBox == nil {
		t.Fatalf("admin list = %+v", mine)
	}

	// Decline: once, with the note, the requester is told.
	if _, err := DeclineAreaRequest(ctx, tx, rb.ID, admin, strings.Repeat("x", MaxAreaRequestNote+1)); !areaErrorCode(CodeRequestNoteTooLong)(err) {
		t.Fatalf("decline with a long note: %v", err)
	}
	d, err := DeclineAreaRequest(ctx, tx, rb.ID, admin, " Zu groß ")
	if err != nil || d.Status != RequestDeclined || d.DecisionNote == nil || *d.DecisionNote != "Zu groß" ||
		d.DecidedBy == nil || *d.DecidedBy != admin || d.DecidedAt == nil {
		t.Fatalf("declined = %+v, %v", d, err)
	}
	if got := requestNotifications(t, tx, bob, NotifyAreaRequestDeclined, rb.ID); len(got) != 1 || got[0]["note"] != "Zu groß" {
		t.Fatalf("decline notification = %+v", got)
	}
	if _, err := DeclineAreaRequest(ctx, tx, rb.ID, admin, ""); !errors.Is(err, ErrRequestNotPending) {
		t.Fatalf("second decline: %v", err)
	}
	if err := WithdrawAreaRequest(ctx, tx, bob, rb.ID); !errors.Is(err, ErrRequestNotPending) {
		t.Fatalf("withdraw of a declined request: %v", err)
	}
	if _, _, err := ApproveAreaRequest(ctx, tx, rb.ID, admin, "x", ""); !errors.Is(err, ErrRequestNotPending) {
		t.Fatalf("approve of a declined request: %v", err)
	}
	if _, err := DeclineAreaRequest(ctx, tx, uuid.NewString(), admin, ""); !errors.Is(err, ErrRequestNotFound) {
		t.Fatalf("decline of an unknown request: %v", err)
	}

	// Approve by linking an area: missing area refused, then linked once;
	// a retry with the same area changes nothing and notifies nobody again.
	if _, err := CreateArea(ctx, tx, newTestArea("rq-link", FeatureOSMData), ActionOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := ApproveAreaRequest(ctx, tx, ra.ID, admin, "rq-missing", ""); !errors.Is(err, ErrRequestAreaMissing) {
		t.Fatalf("approve with a missing area: %v", err)
	}
	ap, changed, err := ApproveAreaRequest(ctx, tx, ra.ID, admin, "rq-link", "Viel Spaß")
	if err != nil || !changed || ap.Status != RequestApproved || ap.AreaID == nil || *ap.AreaID != "rq-link" {
		t.Fatalf("approved = %+v, %v, %v", ap, changed, err)
	}
	again, changed, err := ApproveAreaRequest(ctx, tx, ra.ID, admin, "rq-link", "")
	if err != nil || changed || again.DecisionNote == nil || *again.DecisionNote != "Viel Spaß" {
		t.Fatalf("idempotent approve = %+v, %v, %v", again, changed, err)
	}
	approved := requestNotifications(t, tx, alice, NotifyAreaRequestApproved, ra.ID)
	if len(approved) != 1 || approved[0]["note"] != "Viel Spaß" {
		t.Fatalf("approve notifications = %+v", approved)
	}
	if area, ok := approved[0]["area"].(map[string]any); !ok || area["label"] != "Testland rq-link" {
		t.Fatalf("approve notification area = %+v", approved[0]["area"])
	} else if _, has := area["area_id"]; has {
		t.Fatalf("the requester was told the area id: %+v", area)
	}
	if _, _, err := ApproveAreaRequest(ctx, tx, ra.ID, admin, "rq-other", ""); !errors.Is(err, ErrRequestNotPending) {
		t.Fatalf("approve with another area: %v", err)
	}
	own, _ = ListOwnAreaRequests(ctx, tx, alice)
	if len(own) != 1 || own[0].AreaLabel == nil || *own[0].AreaLabel != "Testland rq-link" {
		t.Fatalf("alice's approved request = %+v", own)
	}

	// Status filter of the admin list.
	pending, _, err := ListAreaRequests(ctx, tx, AreaRequestListOptions{Status: RequestPending, Limit: MaxAreaRequestPage})
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range pending {
		if r.ID == ra.ID || r.ID == rb.ID {
			t.Fatalf("decided request listed as pending: %+v", r)
		}
	}
}

func TestAreaRequests_Limits(t *testing.T) {
	tx := storeTestTx(t)
	ctx := context.Background()
	user := requestTestUser(t, tx, false)
	other := requestTestUser(t, tx, false)
	// One region per request: a second pending request for a region is a
	// duplicate.
	regions := requestableRegions(t, MaxAreaRequestsPerDay+2)

	var ids []string
	for i := range MaxPendingAreaRequests {
		ids = append(ids, mustCreateRequest(t, tx, catalogRequest(user, regions[i])).ID)
	}
	if _, err := CreateAreaRequest(ctx, tx, catalogRequest(user, regions[MaxPendingAreaRequests]), 0, nil); !errors.Is(err, ErrRequestLimit) {
		t.Fatalf("sixth pending request: %v", err)
	}
	// The limits are per user.
	mustCreateRequest(t, tx, catalogRequest(other, regions[0]))

	// Withdrawn requests free a pending slot but still count for the day.
	for i := range MaxAreaRequestsPerDay - MaxPendingAreaRequests {
		if err := WithdrawAreaRequest(ctx, tx, user, ids[i]); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, mustCreateRequest(t, tx, catalogRequest(user, regions[MaxPendingAreaRequests+i])).ID)
	}
	if err := WithdrawAreaRequest(ctx, tx, user, ids[MaxAreaRequestsPerDay-MaxPendingAreaRequests]); err != nil {
		t.Fatal(err)
	}
	// The oldest counted request leaves the window in 22 hours.
	if _, err := tx.Exec(ctx, `UPDATE geo_area_requests SET created_at = now() - interval '2 hours' WHERE id = $1`, ids[0]); err != nil {
		t.Fatal(err)
	}
	_, err := CreateAreaRequest(ctx, tx, catalogRequest(user, regions[MaxAreaRequestsPerDay]), 0, nil)
	if !errors.Is(err, ErrRequestRate) {
		t.Fatalf("eleventh request within a day: %v", err)
	}
	rateErr, ok := errors.AsType[*RequestRateError](err)
	if !ok {
		t.Fatalf("eleventh request: error %T is no *RequestRateError", err)
	}
	if want := 22 * time.Hour; rateErr.RetryAfter != want {
		t.Fatalf("RetryAfter = %v, want %v", rateErr.RetryAfter, want)
	}
	own, _ := ListOwnAreaRequests(ctx, tx, user)
	if len(own) != MaxPendingAreaRequests-1 {
		t.Fatalf("listed %d requests, want the %d pending ones", len(own), MaxPendingAreaRequests-1)
	}

	// A day later the window is free again and the withdrawn requests are
	// removed by the next create, also by another user's.
	if _, err := tx.Exec(ctx, `UPDATE geo_area_requests SET created_at = now() - interval '25 hours' WHERE user_id = $1`, user); err != nil {
		t.Fatal(err)
	}
	mustCreateRequest(t, tx, catalogRequest(other, regions[MaxAreaRequestsPerDay+1]))
	var withdrawn int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM geo_area_requests WHERE user_id = $1 AND status = 'withdrawn'`, user).Scan(&withdrawn); err != nil {
		t.Fatal(err)
	}
	if withdrawn != 0 {
		t.Fatalf("%d withdrawn requests left after a day", withdrawn)
	}
}

func TestAreaRequests_ConcurrentCreatesRespectLimit(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	user := requestTestUser(t, pool, false)

	const callers = 3 * MaxPendingAreaRequests
	regions := requestableRegions(t, callers)
	var (
		wg               sync.WaitGroup
		mu               sync.Mutex
		ok, limited, bad int
	)
	start := make(chan struct{})
	for i := range callers {
		wg.Go(func() {
			<-start
			r, err := CreateAreaRequest(ctx, pool, catalogRequest(user, regions[i]), 0, nil)
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err == nil:
				ok++
				t.Cleanup(func() {
					_, _ = pool.Exec(context.Background(), `
						DELETE FROM notifications WHERE data->>'key' = $1 AND data->'params'->>'request_id' = $2`,
						NotifyAreaRequestCreated, r.ID)
				})
			case errors.Is(err, ErrRequestLimit):
				limited++
			default:
				bad++
				t.Errorf("create: %v", err)
			}
		})
	}
	close(start)
	wg.Wait()
	if ok != MaxPendingAreaRequests || limited != callers-MaxPendingAreaRequests || bad != 0 {
		t.Fatalf("created %d, limited %d, failed %d", ok, limited, bad)
	}
	var stored int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM geo_area_requests WHERE user_id = $1`, user).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if stored != MaxPendingAreaRequests {
		t.Fatalf("stored %d requests", stored)
	}
}

func TestAreaRequests_CreateAreaApproves(t *testing.T) {
	tx := storeTestTx(t)
	ctx := context.Background()
	user := requestTestUser(t, tx, false)
	admin := requestTestUser(t, tx, true)
	r := mustCreateRequest(t, tx, catalogRequest(user, "luxembourg"))

	n := newTestArea("rq-new", FeatureOSMData)
	n.Approve = &RequestApproval{RequestID: r.ID, AdminID: admin, Note: "Angelegt"}
	if _, err := CreateArea(ctx, tx, n, ActionOptions{}); err != nil {
		t.Fatalf("CreateArea with approval: %v", err)
	}
	own, _ := ListOwnAreaRequests(ctx, tx, user)
	if len(own) != 1 || own[0].Status != RequestApproved || own[0].AreaID == nil || *own[0].AreaID != "rq-new" ||
		own[0].DecidedBy == nil || *own[0].DecidedBy != admin {
		t.Fatalf("request after the add = %+v", own)
	}
	if got := requestNotifications(t, tx, user, NotifyAreaRequestApproved, r.ID); len(got) != 1 {
		t.Fatalf("approve notifications = %+v", got)
	}

	// A request that is no longer pending refuses the add: nothing created.
	n2 := newTestArea("rq-second", FeatureOSMData)
	n2.Approve = &RequestApproval{RequestID: r.ID, AdminID: admin}
	if _, err := CreateArea(ctx, tx, n2, ActionOptions{}); !errors.Is(err, ErrRequestNotPending) {
		t.Fatalf("add with an approved request: %v", err)
	}
	if _, err := GetArea(ctx, tx, "rq-second"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("area created despite the refused approval: %v", err)
	}
	n2.Approve = &RequestApproval{RequestID: uuid.NewString(), AdminID: admin}
	if _, err := CreateArea(ctx, tx, n2, ActionOptions{}); !errors.Is(err, ErrRequestNotFound) {
		t.Fatalf("add with an unknown request: %v", err)
	}
	// A failing add leaves the request pending.
	r2 := mustCreateRequest(t, tx, catalogRequest(user, "luxembourg"))
	n3 := newTestArea("rq-new", FeatureOSMData) // id taken
	n3.Approve = &RequestApproval{RequestID: r2.ID, AdminID: admin}
	if _, err := CreateArea(ctx, tx, n3, ActionOptions{}); !errors.Is(err, ErrAreaExists) {
		t.Fatalf("add of a taken id: %v", err)
	}
	// Both requests were created in this transaction (same created_at):
	// find the second one by its id, not by its place in the list.
	own, _ = ListOwnAreaRequests(ctx, tx, user)
	if i := slices.IndexFunc(own, func(r AreaRequest) bool { return r.ID == r2.ID }); i < 0 ||
		own[i].Status != RequestPending {
		t.Fatalf("request after a failed add = %+v", own)
	}
}

// requestNotificationTitle returns the stored title of userID's
// NotifyAreaRequestReady notification for the request.
func requestNotificationTitle(t *testing.T, q Querier, userID, requestID string) string {
	t.Helper()
	var title string
	if err := q.QueryRow(context.Background(), `
		SELECT title FROM notifications
		 WHERE user_id = $1 AND category = 'geodata' AND data->>'key' = $2 AND data->'params'->>'request_id' = $3`,
		userID, NotifyAreaRequestReady, requestID).Scan(&title); err != nil {
		t.Fatalf("read notification title: %v", err)
	}
	return title
}

// approvedRequest creates a request of a new user approved with a new
// catalogue area id and returns the request and the user.
func approvedRequest(t *testing.T, db DB, areaID string) (AreaRequest, string) {
	t.Helper()
	ctx := context.Background()
	user := requestTestUser(t, db, false)
	admin := requestTestUser(t, db, true)
	r := mustCreateRequest(t, db, catalogRequest(user, "luxembourg"))
	n := newTestArea(areaID, FeatureOSMData)
	n.Approve = &RequestApproval{RequestID: r.ID, AdminID: admin}
	if _, err := CreateArea(ctx, db, n, ActionOptions{}); err != nil {
		t.Fatalf("CreateArea: %v", err)
	}
	return r, user
}

func TestNotifyRequestedAreasReady(t *testing.T) {
	tx := storeTestTx(t)
	ctx := context.Background()
	ok, okUser := approvedRequest(t, tx, "rq-ready-ok")
	failed, failedUser := approvedRequest(t, tx, "rq-ready-fail")
	ids := []string{"rq-ready-ok", "rq-ready-fail"}

	notify := func(checks ...FirstRunCheck) int {
		t.Helper()
		n, err := NotifyRequestedAreasReady(ctx, tx, ids, checks...)
		if err != nil {
			t.Fatalf("NotifyRequestedAreasReady: %v", err)
		}
		return n
	}
	// Nothing settled yet; a working area does not settle either.
	if n := notify(); n != 0 {
		t.Fatalf("notified %d before the first run", n)
	}
	if _, err := tx.Exec(ctx, `UPDATE geo_areas SET applied_rev = desired_rev, working_job_id = gen_random_uuid() WHERE id = $1`,
		"rq-ready-ok"); err != nil {
		t.Fatal(err)
	}
	if n := notify(); n != 0 {
		t.Fatalf("notified %d for a working area", n)
	}
	if _, err := tx.Exec(ctx, `UPDATE geo_areas SET working_job_id = NULL WHERE id = $1`, "rq-ready-ok"); err != nil {
		t.Fatal(err)
	}
	// A check of another feature that has not settled holds it back.
	pendingCheck := func(context.Context, Querier, Area) (bool, bool, error) { return false, false, nil }
	if n := notify(pendingCheck); n != 0 {
		t.Fatalf("notified %d while a check is pending", n)
	}
	if n := notify(); n != 1 {
		t.Fatalf("notified %d, want the applied area's requester", n)
	}
	got := requestNotifications(t, tx, okUser, NotifyAreaRequestReady, ok.ID)
	if len(got) != 1 || got[0]["outcome"] != FirstRunOK {
		t.Fatalf("ready notification = %+v", got)
	}
	// One-shot: later calls (and later runs of the area) notify nobody.
	if n := notify(); n != 0 {
		t.Fatalf("notified %d again", n)
	}

	// A failed first attempt settles with outcome failed; a failing check
	// turns an applied area's outcome into failed as well.
	if _, err := tx.Exec(ctx, `UPDATE geo_areas SET last_error = '{"code":"download_failed","step":"download"}' WHERE id = $1`,
		"rq-ready-fail"); err != nil {
		t.Fatal(err)
	}
	if n := notify(); n != 1 {
		t.Fatalf("notified %d for the failed area", n)
	}
	got = requestNotifications(t, tx, failedUser, NotifyAreaRequestReady, failed.ID)
	if len(got) != 1 || got[0]["outcome"] != FirstRunFailed {
		t.Fatalf("failed notification = %+v", got)
	}
	if title := requestNotificationTitle(t, tx, failedUser, failed.ID); !strings.HasPrefix(title, "Angefragtes Gebiet nicht eingerichtet: ") {
		t.Fatalf("failed notification title = %q", title)
	}

	checked, checkedUser := approvedRequest(t, tx, "rq-ready-check")
	if _, err := tx.Exec(ctx, `UPDATE geo_areas SET applied_rev = desired_rev WHERE id = $1`, "rq-ready-check"); err != nil {
		t.Fatal(err)
	}
	failingCheck := func(context.Context, Querier, Area) (bool, bool, error) { return true, true, nil }
	// areaIDs limits the requests: another area's request stays due.
	if n := notify(failingCheck); n != 0 {
		t.Fatalf("notified %d outside the given areas", n)
	}
	n, err := NotifyRequestedAreasReady(ctx, tx, []string{"rq-ready-check"}, failingCheck)
	if err != nil || n != 1 {
		t.Fatalf("notify of the checked area = %d, %v", n, err)
	}
	if got := requestNotifications(t, tx, checkedUser, NotifyAreaRequestReady, checked.ID); len(got) != 1 ||
		got[0]["outcome"] != FirstRunFailed {
		t.Fatalf("checked notification = %+v", got)
	}
}

func TestNotifyRequestedAreasReady_ConcurrentCallersNotifyOnce(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	areaID := "rq-conc-" + uuid.NewString()[:8]
	r, user := approvedRequest(t, pool, areaID)
	t.Cleanup(func() {
		c := context.Background()
		_, _ = pool.Exec(c, `DELETE FROM geo_area_requests WHERE id = $1::uuid`, r.ID)
		_, _ = pool.Exec(c, `DELETE FROM geo_areas WHERE id = $1`, areaID)
		_, _ = pool.Exec(c, `DELETE FROM geo_sources WHERE id = $1`, areaID)
		_, _ = pool.Exec(c, `DELETE FROM notifications WHERE data->'params'->>'request_id' = $1`, r.ID)
	})
	if _, err := pool.Exec(ctx, `UPDATE geo_areas SET applied_rev = desired_rev WHERE id = $1`, areaID); err != nil {
		t.Fatal(err)
	}
	var (
		wg    sync.WaitGroup
		mu    sync.Mutex
		total int
	)
	start := make(chan struct{})
	for range 8 {
		wg.Go(func() {
			<-start
			n, err := NotifyRequestedAreasReady(ctx, pool, []string{areaID})
			if err != nil {
				t.Errorf("notify: %v", err)
			}
			mu.Lock()
			total += n
			mu.Unlock()
		})
	}
	close(start)
	wg.Wait()
	if total != 1 {
		t.Fatalf("notified %d times, want once", total)
	}
	if got := requestNotifications(t, pool, user, NotifyAreaRequestReady, r.ID); len(got) != 1 {
		t.Fatalf("stored %d ready notifications", len(got))
	}
}

func TestAreaRequests_DuplicatesAndAvailableFeatures(t *testing.T) {
	tx := storeTestTx(t)
	ctx := context.Background()
	user := requestTestUser(t, tx, false)
	other := requestTestUser(t, tx, false)

	// A second pending request of the same user for the same region or
	// rectangle is a duplicate, whatever its features; another user's is
	// not.
	first := mustCreateRequest(t, tx, catalogRequest(user, "luxembourg"))
	dup := catalogRequest(user, "luxembourg")
	dup.Features = []string{"osm_data", "elevation"}
	if _, err := CreateAreaRequest(ctx, tx, dup, 0, nil); !errors.Is(err, ErrRequestDuplicate) {
		t.Fatalf("duplicate catalogue request: %v", err)
	}
	mustCreateRequest(t, tx, catalogRequest(other, "luxembourg"))
	mustCreateRequest(t, tx, rectRequest(user))
	if _, err := CreateAreaRequest(ctx, tx, rectRequest(user), 0, nil); !errors.Is(err, ErrRequestDuplicate) {
		t.Fatalf("duplicate rectangle request: %v", err)
	}
	moved := rectRequest(user)
	moved.BBox = &BBox{MinLon: 6.0, MinLat: 49.6, MaxLon: 6.3, MaxLat: 49.8}
	mustCreateRequest(t, tx, moved)
	// Once the first request is no longer pending, the region can be
	// requested again.
	if err := WithdrawAreaRequest(ctx, tx, user, first.ID); err != nil {
		t.Fatal(err)
	}
	again := mustCreateRequest(t, tx, catalogRequest(user, "luxembourg"))

	// A region that is an area with every requested feature is refused and
	// names the area's features; a missing feature can be requested.
	if err := WithdrawAreaRequest(ctx, tx, user, again.ID); err != nil {
		t.Fatal(err)
	}
	area := newTestArea("luxembourg", FeatureOSMData, FeatureElevation)
	if _, err := CreateArea(ctx, tx, area, ActionOptions{}); err != nil {
		t.Fatal(err)
	}
	_, err := CreateAreaRequest(ctx, tx, catalogRequest(user, "luxembourg"), 0, nil)
	ae, ok := errors.AsType[*AreaError](err)
	if !ok || ae.Code != CodeFeaturesAvailable {
		t.Fatalf("request for features the area has: %v", err)
	}
	if fs, _ := ae.Params["features"].([]string); !slices.Equal(fs, []string{"osm_data", "elevation"}) {
		t.Fatalf("features of the refusal = %#v", ae.Params["features"])
	}
	routing := catalogRequest(user, "luxembourg")
	routing.Features = []string{"osm_data", "routing_brouter"}
	mustCreateRequest(t, tx, routing)
	// An area being removed does not count.
	if _, err := tx.Exec(ctx, `UPDATE geo_areas SET requested_ops = '{delete}' WHERE id = 'luxembourg'`); err != nil {
		t.Fatal(err)
	}
	third := requestTestUser(t, tx, false)
	mustCreateRequest(t, tx, catalogRequest(third, "luxembourg"))
}

func TestAreaRequests_DecisionWithoutNoteStoresNull(t *testing.T) {
	tx := storeTestTx(t)
	ctx := context.Background()
	user := requestTestUser(t, tx, false)
	admin := requestTestUser(t, tx, true)
	regions := requestableRegions(t, 3)

	d, err := DeclineAreaRequest(ctx, tx, mustCreateRequest(t, tx, catalogRequest(user, regions[0])).ID, admin, "  ")
	if err != nil || d.DecisionNote != nil {
		t.Fatalf("decline without a note = %+v, %v", d, err)
	}
	if _, err := CreateArea(ctx, tx, newTestArea("rq-null-link", FeatureOSMData), ActionOptions{}); err != nil {
		t.Fatal(err)
	}
	a, _, err := ApproveAreaRequest(ctx, tx, mustCreateRequest(t, tx, catalogRequest(user, regions[1])).ID, admin, "rq-null-link", "")
	if err != nil || a.DecisionNote != nil {
		t.Fatalf("link without a note = %+v, %v", a, err)
	}
	r := mustCreateRequest(t, tx, catalogRequest(user, regions[2]))
	n := newTestArea("rq-null-new", FeatureOSMData)
	n.Approve = &RequestApproval{RequestID: r.ID, AdminID: admin}
	if _, err := CreateArea(ctx, tx, n, ActionOptions{}); err != nil {
		t.Fatal(err)
	}
	var nulls int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM geo_area_requests WHERE user_id = $1 AND decision_note IS NULL`, user).Scan(&nulls); err != nil {
		t.Fatal(err)
	}
	if nulls != 3 {
		t.Fatalf("%d of 3 decisions without a note stored NULL", nulls)
	}
	// The notifications carry "" as the note.
	if got := requestNotifications(t, tx, user, NotifyAreaRequestDeclined, d.ID); len(got) != 1 || got[0]["note"] != "" {
		t.Fatalf("decline notification = %+v", got)
	}
}

func TestAreaRequests_PruneOldRequests(t *testing.T) {
	tx := storeTestTx(t)
	ctx := context.Background()
	alice := requestTestUser(t, tx, false)
	bob := requestTestUser(t, tx, false)
	admin := requestTestUser(t, tx, true)
	regions := requestableRegions(t, 7)

	oldWithdrawn := mustCreateRequest(t, tx, catalogRequest(alice, regions[0]))
	newWithdrawn := mustCreateRequest(t, tx, catalogRequest(alice, regions[1]))
	oldDeclined := mustCreateRequest(t, tx, catalogRequest(alice, regions[2]))
	newDeclined := mustCreateRequest(t, tx, catalogRequest(alice, regions[3]))
	oldPending := mustCreateRequest(t, tx, catalogRequest(alice, regions[4]))
	for _, id := range []string{oldWithdrawn.ID, newWithdrawn.ID} {
		if err := WithdrawAreaRequest(ctx, tx, alice, id); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []string{oldDeclined.ID, newDeclined.ID} {
		if _, err := DeclineAreaRequest(ctx, tx, id, admin, "Nein"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := tx.Exec(ctx, `
		UPDATE geo_area_requests SET created_at = now() - interval '200 days'
		 WHERE id = ANY($1::uuid[])`, []string{oldWithdrawn.ID, oldDeclined.ID, oldPending.ID}); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `
		UPDATE geo_area_requests SET decided_at = now() - interval '181 days' WHERE id = $1::uuid`, oldDeclined.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `
		UPDATE geo_area_requests SET decided_at = now() - interval '179 days' WHERE id = $1::uuid`, newDeclined.ID); err != nil {
		t.Fatal(err)
	}
	// Another user's create prunes alice's old requests too.
	mustCreateRequest(t, tx, catalogRequest(bob, regions[5]))
	left := map[string]bool{}
	rows, err := tx.Query(ctx, `SELECT id::text FROM geo_area_requests WHERE user_id = $1`, alice)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		left[id] = true
	}
	rows.Close()
	if left[oldWithdrawn.ID] || left[oldDeclined.ID] || !left[newWithdrawn.ID] || !left[newDeclined.ID] || !left[oldPending.ID] {
		t.Fatalf("after pruning: old withdrawn %v, old declined %v, new withdrawn %v, new declined %v, old pending %v",
			left[oldWithdrawn.ID], left[oldDeclined.ID], left[newWithdrawn.ID], left[newDeclined.ID], left[oldPending.ID])
	}
	// The reconcile run prunes as well.
	if _, err := tx.Exec(ctx, `UPDATE geo_area_requests SET decided_at = now() - interval '181 days' WHERE id = $1::uuid`,
		newDeclined.ID); err != nil {
		t.Fatal(err)
	}
	(&Reconciler{cfg: ReconcileConfig{DB: tx}}).notifyRequestedAreas(ctx)
	var n int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM geo_area_requests WHERE id = $1::uuid`, newDeclined.ID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatal("the reconcile run kept a decided request past its retention")
	}
}

func TestAreaRequests_AreaStateDerivedOnRead(t *testing.T) {
	tx := storeTestTx(t)
	ctx := context.Background()
	r, user := approvedRequest(t, tx, "rq-state")
	state := func(checks ...FirstRunCheck) string {
		t.Helper()
		own, err := ListOwnAreaRequests(ctx, tx, user, checks...)
		if err != nil {
			t.Fatal(err)
		}
		i := slices.IndexFunc(own, func(x AreaRequest) bool { return x.ID == r.ID })
		if i < 0 {
			t.Fatalf("request missing from %+v", own)
		}
		return own[i].AreaState
	}
	set := func(sql string) {
		t.Helper()
		if _, err := tx.Exec(ctx, `UPDATE geo_areas SET `+sql+` WHERE id = 'rq-state'`); err != nil {
			t.Fatal(err)
		}
	}
	if got := state(); got != RequestAreaPreparing {
		t.Fatalf("before the first run: %q", got)
	}
	// A failed first attempt shows failed; a later success shows ready,
	// though the one-shot notification told "failed".
	set(`last_error = '{"code":"download_failed","step":"download"}'`)
	if got := state(); got != RequestAreaFailed {
		t.Fatalf("after a failed attempt: %q", got)
	}
	if n, err := NotifyRequestedAreasReady(ctx, tx, []string{"rq-state"}); err != nil || n != 1 {
		t.Fatalf("notify = %d, %v", n, err)
	}
	set(`working_job_id = gen_random_uuid()`)
	if got := state(); got != RequestAreaPreparing {
		t.Fatalf("while a run retries: %q", got)
	}
	set(`working_job_id = NULL, applied_rev = desired_rev, last_error = NULL`)
	if got := state(); got != RequestAreaReady {
		t.Fatalf("after a later success: %q", got)
	}
	// A run refreshing the applied area keeps it ready; a check of another
	// feature decides as for the notification.
	set(`working_job_id = gen_random_uuid()`)
	if got := state(); got != RequestAreaReady {
		t.Fatalf("while a refresh runs: %q", got)
	}
	pending := func(context.Context, Querier, Area) (bool, bool, error) { return false, false, nil }
	failing := func(context.Context, Querier, Area) (bool, bool, error) { return true, true, nil }
	if got := state(pending); got != RequestAreaPreparing {
		t.Fatalf("with a pending check: %q", got)
	}
	if got := state(failing); got != RequestAreaFailed {
		t.Fatalf("with a failing check: %q", got)
	}
	// A new revision (an admin added a feature) prepares again.
	set(`working_job_id = NULL, desired_rev = desired_rev + 1`)
	if got := state(); got != RequestAreaPreparing {
		t.Fatalf("with a new revision: %q", got)
	}
	// Without its area (removed) the request has no state; pending
	// requests never have one.
	if _, err := tx.Exec(ctx, `DELETE FROM geo_areas WHERE id = 'rq-state'`); err != nil {
		t.Fatal(err)
	}
	if got := state(); got != "" {
		t.Fatalf("without the area: %q", got)
	}
}

// An area removed between the approval and its first run: the request stays
// approved without an area and nobody is told that it is ready.
func TestAreaRequests_AreaRemovedBeforeFirstRun(t *testing.T) {
	tx := storeTestTx(t)
	ctx := context.Background()
	r, user := approvedRequest(t, tx, "rq-gone")
	if _, err := tx.Exec(ctx, `DELETE FROM geo_areas WHERE id = 'rq-gone'`); err != nil {
		t.Fatal(err)
	}
	if n, err := NotifyRequestedAreasReady(ctx, tx, nil); err != nil || n != 0 {
		t.Fatalf("notify after the removal = %d, %v", n, err)
	}
	own, err := ListOwnAreaRequests(ctx, tx, user)
	if err != nil || len(own) != 1 || own[0].Status != RequestApproved || own[0].AreaID != nil ||
		own[0].AreaLabel != nil || own[0].FirstRunNotifiedAt != nil {
		t.Fatalf("request after the removal = %+v, %v", own, err)
	}
	if got := requestNotifications(t, tx, user, NotifyAreaRequestReady, r.ID); len(got) != 0 {
		t.Fatalf("ready notification for a removed area: %+v", got)
	}
}

// Approving a request by adding an area races a decline or a withdrawal:
// exactly one wins, and a lost approval creates no area.
func TestAreaRequests_ApprovalRacesDeclineAndWithdrawal(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	user := requestTestUser(t, pool, false)
	admin := requestTestUser(t, pool, true)
	regions := requestableRegions(t, 1)
	const rounds = 8
	for round := range rounds {
		r := mustCreateRequest(t, pool, catalogRequest(user, regions[0]))
		areaID := "rq-race-" + uuid.NewString()[:8]
		t.Cleanup(func() {
			c := context.Background()
			_, _ = pool.Exec(c, `DELETE FROM geo_areas WHERE id = $1`, areaID)
			_, _ = pool.Exec(c, `DELETE FROM geo_sources WHERE id = $1`, areaID)
			_, _ = pool.Exec(c, `DELETE FROM notifications WHERE data->'params'->>'request_id' = $1`, r.ID)
		})
		withdraw := round%2 == 1
		var (
			wg                 sync.WaitGroup
			approveErr, ending error
		)
		start := make(chan struct{})
		wg.Go(func() {
			<-start
			n := newTestArea(areaID, FeatureOSMData)
			n.Approve = &RequestApproval{RequestID: r.ID, AdminID: admin}
			_, approveErr = CreateArea(ctx, pool, n, ActionOptions{})
		})
		wg.Go(func() {
			<-start
			if withdraw {
				ending = WithdrawAreaRequest(ctx, pool, user, r.ID)
			} else {
				_, ending = DeclineAreaRequest(ctx, pool, r.ID, admin, "")
			}
		})
		close(start)
		wg.Wait()
		var status string
		var linked *string
		if err := pool.QueryRow(ctx, `SELECT status, area_id FROM geo_area_requests WHERE id = $1::uuid`, r.ID).Scan(&status, &linked); err != nil {
			t.Fatal(err)
		}
		_, areaErr := GetArea(ctx, pool, areaID)
		switch {
		case approveErr == nil && errors.Is(ending, ErrRequestNotPending):
			if status != RequestApproved || linked == nil || *linked != areaID || areaErr != nil {
				t.Fatalf("round %d: approval won, but status %s, area %v, %v", round, status, linked, areaErr)
			}
		case ending == nil && errors.Is(approveErr, ErrRequestNotPending):
			want := RequestDeclined
			if withdraw {
				want = RequestWithdrawn
			}
			if status != want || linked != nil || !errors.Is(areaErr, ErrNotFound) {
				t.Fatalf("round %d: %s won, but status %s, area %v, %v", round, want, status, linked, areaErr)
			}
		default:
			t.Fatalf("round %d (withdraw %v): approve %v, other %v", round, withdraw, approveErr, ending)
		}
	}
}
