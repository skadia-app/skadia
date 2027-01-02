package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/auth"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
)

// API keys keep their gear:write endpoints after the account switched to
// the workshop. The workshop routes themselves stay session only.
func TestAPIKeyGearWritesAfterWorkshopTakeover(t *testing.T) {
	db := &database.DB{Pool: testdb.Open(t)}
	r := buildLiveTestRouter(t, db)
	ctx := t.Context()
	owner, call := gearKeyAccount(t, db, r)
	if res, err := db.RunWorkshopTakeover(ctx, owner, database.WorkshopTakeoverOptions{}); err != nil || res.Outcome != database.WorkshopTakeoverActivated {
		t.Fatalf("takeover: %+v %v", res, err)
	}
	rr := call(http.MethodPost, "/gear", `{"name":"Gravel","type":"bike"}`)
	if rr.Code != http.StatusCreated {
		t.Fatalf("create gear: %d %s", rr.Code, rr.Body.String())
	}
	var created struct{ ID string }
	if err := json.Unmarshal(rr.Body.Bytes(), &created); err != nil || created.ID == "" {
		t.Fatalf("created gear: %s", rr.Body.String())
	}
	if rr = call(http.MethodPost, "/gear/"+created.ID+"/components", `{"name":"Chain","type":"bike.chain"}`); rr.Code != http.StatusCreated {
		t.Fatalf("create component: %d %s", rr.Code, rr.Body.String())
	}
	if rr = call(http.MethodPatch, "/gear/"+created.ID+"/status", `{"status":"stored"}`); rr.Code/100 != 2 {
		t.Fatalf("status: %d %s", rr.Code, rr.Body.String())
	}
	if rr = call(http.MethodPost, "/gear/workshop/preview", `{}`); rr.Code != http.StatusForbidden {
		t.Fatalf("workshop preview with an API key: %d", rr.Code)
	}
	var entries int
	if err := db.Pool.QueryRow(ctx, `SELECT count(*) FROM workshop_operations WHERE user_id=$1 AND kind IN ('create','move','status')`, owner).Scan(&entries); err != nil || entries != 4 {
		t.Fatalf("journal entries=%d %v", entries, err)
	}
}

type apiCall func(method, path, body string) *httptest.ResponseRecorder

func gearKeyAccount(t *testing.T, db *database.DB, router http.Handler) (owner string, call apiCall) {
	t.Helper()
	owner = uuid.NewString()
	if _, err := db.Pool.Exec(t.Context(), `INSERT INTO users(id,username,email,email_verified,registration_source,is_active)
 VALUES($1,$2,$3,true,'test',true)`, owner, "keyuser_"+owner[:8], "keyuser_"+owner[:8]+"@example.test"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = db.Pool.Exec(context.Background(), `DELETE FROM users WHERE id=$1`, owner) })
	return owner, gearKey(t, db, router, owner)
}

// gearKey calls with a new API key for equipment. The number of requests in a
// short time is limited for each key.
func gearKey(t *testing.T, db *database.DB, router http.Handler, owner string) apiCall {
	t.Helper()
	tok, err := auth.GenerateToken()
	if err != nil {
		t.Fatal(err)
	}
	key := "ska_" + tok
	sum := sha256.Sum256([]byte(key))
	if _, err := db.Pool.Exec(t.Context(), `INSERT INTO user_api_keys(user_id,name,key_prefix,key_hash,scopes,expires_at) VALUES($1,'gear',$2,$3,$4,$5)`,
		owner, key[:12], hex.EncodeToString(sum[:]), []string{middleware.ScopeGearWrite, middleware.ScopeGearRead}, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	return func(method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, "/api/v1"+path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+key)
		req.Header.Set("Content-Type", "application/json")
		rr := httptest.NewRecorder()
		router.ServeHTTP(rr, req)
		return rr
	}
}

// Every older equipment route answers an API key the same before and after
// the account switched to the workshop, and never opens another account.
func TestAPIKeyOldGearRoutesBeforeAndAfterTakeover(t *testing.T) {
	db := &database.DB{Pool: testdb.Open(t)}
	router := buildLiveTestRouter(t, db)
	// The steps run in order; {name} is an ID an earlier step saved. Routes
	// without an ID in the path have nothing of another account to name.
	steps := []struct {
		method, route, path, body string
		save                      string
		want                      int
	}{
		{"POST", "/gear", "/gear", `{"name":"Tandem","type":"bike.road"}`, "new", 201},
		{"GET", "/gear", "/gear", "", "", 200},
		{"GET", "/gear/schema", "/gear/schema", "", "", 200},
		{"GET", "/gear/summary", "/gear/summary", "", "", 200},
		{"GET", "/gear/component-presets", "/gear/component-presets", "", "", 200},
		{"GET", "/gear/maintenance-alerts", "/gear/maintenance-alerts", "", "", 200},
		{"GET", "/gear/pending-review", "/gear/pending-review", "", "", 200},
		{"GET", "/gear/duplicate-candidates", "/gear/duplicate-candidates", "", "", 200},
		{"GET", "/gear/distinct-pairs", "/gear/distinct-pairs", "", "", 200},
		{"PUT", "/gear/{id}/distinct-from/{otherId}", "/gear/{gear}/distinct-from/{other}", "", "", 204},
		{"DELETE", "/gear/{id}/distinct-from/{otherId}", "/gear/{gear}/distinct-from/{other}", "", "", 204},
		{"PATCH", "/gear/{id}/review", "/gear/{gear}/review", `{"review_status":"confirmed"}`, "", 200},
		{"GET", "/gear/{id}", "/gear/{gear}", "", "", 200},
		{"GET", "/gear/{id}/costs", "/gear/{gear}/costs", "", "", 200},
		{"PUT", "/gear/{id}", "/gear/{gear}", `{"name":"Gravel 2"}`, "", 200},
		{"PUT", "/gear/{id}", "/gear/{gear}", `{"purchased_at":"2024-01-01"}`, "", 200},
		{"PATCH", "/gear/{id}/status", "/gear/{new}/status", `{"status":"stored"}`, "", 200},

		{"POST", "/gear/{id}/components", "/gear/{gear}/components", `{"name":"Stem","type":"bike.stem"}`, "stem", 201},
		{"PUT", "/gear/components/{id}", "/gear/components/{chain}", `{"name":"Chain 2"}`, "", 200},
		{"PUT", "/gear/components/{id}", "/gear/components/{chain}", `{"purchase_date":"2024-01-01"}`, "", 200},
		{"GET", "/gear/components/{id}/history", "/gear/components/{chain}/history", "", "", 200},
		{"POST", "/gear/{id}/components/swap", "/gear/{gear}/components/swap",
			`{"slot_key":"saddle","old_component_id":"{saddle}","new_component_payload":{"name":"New saddle","type":"bike.saddle"}}`, "", 201},
		{"POST", "/gear/components/{id}/transfer", "/gear/components/{stem}/transfer", `{"to_gear_id":"{other}"}`, "", 204},
		{"POST", "/gear/components/{id}/remove", "/gear/components/{stem}/remove", `{}`, "", 204},
		{"PATCH", "/gear/components/{id}/status", "/gear/components/{stem}/status", `{"status":"retired"}`, "", 204},

		{"GET", "/gear/components/{id}/services", "/gear/components/{chain}/services", "", "", 200},
		{"POST", "/gear/components/{id}/services", "/gear/components/{chain}/services", `{"performed_at":"2024-02-03","description":"Oiled","distance_at_m":1200}`, "", 201},
		{"DELETE", "/gear/services/{id}", "/gear/services/{service}", "", "", 204},
		{"GET", "/gear/components/{id}/service-intervals", "/gear/components/{chain}/service-intervals", "", "", 200},
		{"POST", "/gear/components/{id}/service-intervals", "/gear/components/{chain}/service-intervals", `{"name":"Oil","metric_key":"distance_m","interval_value":100000}`, "", 201},
		{"PUT", "/gear/service-intervals/{id}", "/gear/service-intervals/{interval}", `{"interval_value":200000}`, "", 200},
		{"DELETE", "/gear/service-intervals/{id}", "/gear/service-intervals/{interval}", "", "", 204},

		{"GET", "/gear/{id}/chain-rotation", "/gear/{gear}/chain-rotation", "", "", 200},
		{"PUT", "/gear/chain-rotation/{id}", "/gear/chain-rotation/{rotation}", `{"name":"Winter"}`, "", 204},
		{"POST", "/gear/{id}/chain-rotation/swap", "/gear/{gear}/chain-rotation/swap", `{}`, "", 200},
		{"DELETE", "/gear/chain-rotation/{id}", "/gear/chain-rotation/{rotation}", "", "", 204},
		{"POST", "/gear/{id}/chain-rotation", "/gear/{gear}/chain-rotation", `{"name":"Summer","component_ids":["{chain}","{spare}"]}`, "", 201},

		{"GET", "/gear/{id}/setups", "/gear/{gear}/setups", "", "", 200},
		{"POST", "/gear/{id}/setups", "/gear/{gear}/setups", `{"name":"Tour"}`, "", 201},
		{"PUT", "/gear/setups/{id}", "/gear/setups/{setup}", `{"name":"Race 2"}`, "", 200},
		{"POST", "/gear/setups/{id}/activate", "/gear/setups/{setup}/activate", `{}`, "", 200},
		{"DELETE", "/gear/setups/{id}", "/gear/setups/{setup}", "", "", 204},

		// Without a file an upload is refused after the access checks.
		{"GET", "/gear/{id}/documents", "/gear/{gear}/documents", "", "", 200},
		{"POST", "/gear/{id}/documents", "/gear/{gear}/documents", "", "", 400},
		{"GET", "/gear/components/{id}/documents", "/gear/components/{chain}/documents", "", "", 200},
		{"POST", "/gear/components/{id}/documents", "/gear/components/{chain}/documents", "", "", 400},
		{"GET", "/gear/documents/{docId}/download", "/gear/documents/{document}/download", "", "", 404},
		{"GET", "/gear/documents/{docId}/thumb", "/gear/documents/{document}/thumb", "", "", 404},
		{"GET", "/gear/documents/{docId}/card", "/gear/documents/{document}/card", "", "", 404},
		{"DELETE", "/gear/documents/{docId}", "/gear/documents/{document}", "", "", 204},

		{"POST", "/gear/{id}/merge/preview", "/gear/{other}/merge/preview", `{"merge_from_id":"{twin}"}`, "digest", 200},
		{"POST", "/gear/{id}/merge", "/gear/{other}/merge", `{"merge_from_id":"{twin}","digest":"{digest}"}`, "", 200},

		{"DELETE", "/gear/components/{id}", "/gear/components/{spare}", "", "", 204},
		{"DELETE", "/gear/{id}", "/gear/{gear}", "", "", 204},
	}
	tested := map[string]bool{}
	for _, s := range steps {
		tested[s.method+" "+s.route] = true
	}
	if err := chi.Walk(router.(chi.Routes), func(method, route string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
		route, old := strings.CutPrefix(route, "/api/v1")
		if old && strings.HasPrefix(route, "/gear") && !strings.HasPrefix(route, "/gear/workshop") && !tested[method+" "+route] {
			t.Errorf("no step for %s %s", method, route)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	for name, switched := range map[string]bool{"before": false, "after": true} {
		t.Run(name, func(t *testing.T) {
			owner, call := gearKeyAccount(t, db, router)
			_, stranger := gearKeyAccount(t, db, router)
			var saved []string
			fill := func(s string) string { return strings.NewReplacer(saved...).Replace(s) }
			save := func(name string, rr *httptest.ResponseRecorder) {
				t.Helper()
				var v struct{ ID, Digest string }
				if err := json.Unmarshal(rr.Body.Bytes(), &v); err != nil || rr.Code/100 != 2 || v.ID+v.Digest == "" {
					t.Fatalf("%s: %d %s", name, rr.Code, rr.Body.String())
				}
				saved = append(saved, "{"+name+"}", v.ID+v.Digest)
			}
			create := func(name, path, body string) { t.Helper(); save(name, call("POST", fill(path), fill(body))) }
			create("gear", "/gear", `{"name":"Gravel","type":"bike.road"}`)
			create("other", "/gear", `{"name":"Road","type":"bike.road"}`)
			create("twin", "/gear", `{"name":"Road copy","type":"bike.road"}`)
			create("chain", "/gear/{gear}/components", `{"name":"Chain","type":"bike.chain"}`)
			create("saddle", "/gear/{gear}/components", `{"name":"Saddle","type":"bike.saddle","slot_key":"saddle"}`)
			create("spare", "/gear/{gear}/components", `{"name":"Spare chain","type":"bike.chain"}`)
			create("interval", "/gear/components/{chain}/service-intervals", `{"name":"Wax","metric_key":"distance_m","interval_value":300000}`)
			create("service", "/gear/components/{chain}/services", `{"performed_at":"2024-01-02","description":"Waxed"}`)
			create("rotation", "/gear/{gear}/chain-rotation", `{"name":"Chains","component_ids":["{chain}","{spare}"]}`)
			create("setup", "/gear/{gear}/setups", `{"name":"Race"}`)
			document := uuid.NewString()
			if _, err := db.Pool.Exec(t.Context(), `INSERT INTO gear_documents(id,user_id,gear_id,original_filename,content_type,file_size_bytes,processing_status)
 VALUES($1,$2,$3,'Receipt','application/pdf',10,'processed')`, document, owner, fill("{gear}")); err != nil {
				t.Fatal(err)
			}
			saved = append(saved, "{document}", document)
			if switched {
				// Which chain is mounted and that both fit has to be known.
				if _, err := db.Pool.Exec(t.Context(), `UPDATE gear_components SET attributes='{"bike.speeds":12}' WHERE id=ANY($1::uuid[])`,
					[]string{fill("{chain}"), fill("{spare}")}); err != nil {
					t.Fatal(err)
				}
				if rr := call("POST", fill("/gear/{gear}/chain-rotation/swap"), `{}`); rr.Code != http.StatusOK {
					t.Fatalf("mount one chain: %d %s", rr.Code, rr.Body.String())
				}
				if res, err := db.RunWorkshopTakeover(t.Context(), owner, database.WorkshopTakeoverOptions{}); err != nil || res.Outcome != database.WorkshopTakeoverActivated {
					t.Fatalf("takeover: %+v %v", res, err)
				}
			}
			call = gearKey(t, db, router, owner)
			for _, s := range steps {
				path, body := fill(s.path), fill(s.body)
				if strings.Contains(s.path, "{") {
					if rr := stranger(s.method, path, body); rr.Code != http.StatusNotFound {
						t.Errorf("%s %s of another account: %d %s", s.method, s.route, rr.Code, rr.Body.String())
					}
				}
				rr := call(s.method, path, body)
				if rr.Code != s.want {
					t.Errorf("%s %s %s: %d, want %d: %.300s", s.method, s.path, s.body, rr.Code, s.want, rr.Body.String())
				} else if s.save != "" {
					save(s.save, rr)
				}
			}
			call = gearKey(t, db, router, owner)
			for _, path := range []string{"/gear/workshop/preview", "/gear/workshop/commit"} {
				if rr := call("POST", path, `{}`); rr.Code != http.StatusForbidden {
					t.Errorf("%s with an API key: %d", path, rr.Code)
				}
			}
		})
	}
}
