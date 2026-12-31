package database

import (
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/skadia-app/skadia/services/api/internal/database/dbrole"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

// Each insert must also succeed as the intended owner. Negative checks
// must not pass because a fixture is missing a required field or parent.
var requestInserts = map[string]string{
	"activities":                       "(id,user_id,sport_type,started_at,recording_device_id,workout_id,file_id,sidecar_file_id) VALUES (@activity,@account,'running',now(),@device,@workout,@file,@sidecar)",
	"activity_climb_pro_events":        "(activity_id) VALUES (@activity)",
	"activity_climbs":                  "(activity_id,climb_number) VALUES (@activity,1)",
	"activity_derived_recompute_queue": "(activity_id,user_id) VALUES (@activity,@account)",
	"activity_detected_laps":           "(activity_id,lap_number,start_time,end_time,elapsed_time_s) VALUES (@activity,1,now(),now(),1)",
	"activity_developer_apps":          "(activity_id,application_id,device_id) VALUES (@activity,'a',@device)",
	"activity_dive_gases":              "(activity_id,gas_index) VALUES (@activity,1)",
	"activity_dive_settings":           "(activity_id) VALUES (@activity)",
	"activity_edits":                   "(activity_id,user_id,edit_type) VALUES (@activity,@account,'trim')",
	"activity_enrichment_meta":         "(activity_id,path,resample_spacing_m) VALUES (@activity,'graph',5)",
	"activity_enrichments":             "(activity_id,category,percentage) VALUES (@activity,'forest_pct',10)",
	"activity_events":                  "(activity_id,timestamp,event,event_type) VALUES (@activity,now(),1,1)",
	"activity_fusion_memberships":      "(merged_id,source_id,field_key,user_id) VALUES (@activity,@source,'gps',@account)",
	"activity_gear_assignments":        "(activity_id,user_id,gear_id) VALUES (@activity,@account,@gear)",
	"activity_gear_removals":           "(activity_id,gear_id) VALUES (@activity,@gear)",
	"activity_geo_tags":                "(activity_id,category,name) VALUES (@activity,'place','test')",
	"activity_hr_data":                 "(activity_id,timestamp) VALUES (@activity,now())",
	"activity_intervals":               "(activity_id,segment_num,start_time,end_time,duration_s,intensity) VALUES (@activity,1,now(),now(),1,'rest')",
	"activity_jumps":                   "(activity_id,timestamp) VALUES (@activity,now())",
	"activity_laps":                    "(activity_id,message_index) VALUES (@activity,1)",
	"activity_lengths":                 "(activity_id,message_index) VALUES (@activity,1)",
	"activity_lift_candidates":         "(activity_id,started_at,ended_at,duration_s,ascent_m) VALUES (@activity,now(),now(),1,1)",
	"activity_photos":                  "(activity_id,user_id,original_filename,content_type,file_size_bytes,file_id) VALUES (@activity,@account,'example.jpg','image/jpeg',1,@file)",
	"activity_privacy_sections":        "(activity_id,privacy_zone_id) VALUES (@activity,@zone)",
	"activity_rr_intervals":            "(activity_id,seq,rr_ms) VALUES (@activity,1,800)",
	"activity_segment_laps":            "(activity_id,message_index) VALUES (@activity,1)",
	"activity_sensors":                 "(activity_id,device_index,source_type,device_id) VALUES (@activity,1,'local',@device)",
	"activity_sets":                    "(activity_id,message_index) VALUES (@activity,1)",
	"activity_split_summaries":         "(activity_id,message_index) VALUES (@activity,1)",
	"activity_splits":                  "(activity_id,message_index) VALUES (@activity,1)",
	"activity_sport_changes":           "(activity_id,moving_time) VALUES (@activity,true)",
	"activity_stops":                   "(activity_id,started_at,ended_at) VALUES (@activity,now(),now())",
	"activity_tag_removals":            "(activity_id,tag_id) VALUES (@activity,@tag)",
	"activity_tags":                    "(activity_id,tag_id) VALUES (@activity,@tag)",
	"activity_time_in_zone":            "(activity_id,zone_type,zone_index,seconds,lap_id,segment_lap_id) VALUES (@activity,'hr',1,10,@lap,@segment)",
	"activity_tracks":                  "(activity_id) VALUES (@activity)",
	"activity_value_check_cache":       "(activity_id,user_id,input_hash,result) VALUES (@activity,@account,'example','{}')",
	"activity_value_decisions":         "(activity_id,user_id,metric,rule_device_id) VALUES (@activity,@account,'distance',@device)",
	"activity_value_transitions":       "(activity_id,user_id,metric) VALUES (@activity,@account,'distance')",
	"activity_weather":                 "(activity_id,reading_type) VALUES (@activity,'start')",
}

// Only the indicated reference is exchanged, keeping the account and
// primary activity fixed. Each column is checked on insert and update.
var requestReferences = map[string]map[string]string{
	"activities":                  {"recording_device_id": "device", "workout_id": "workout", "file_id": "file", "sidecar_file_id": "sidecar"},
	"activity_developer_apps":     {"device_id": "device"},
	"activity_sensors":            {"device_id": "device"},
	"activity_value_decisions":    {"rule_device_id": "device"},
	"activity_photos":             {"file_id": "file"},
	"activity_fusion_memberships": {"source_id": "source"},
	"activity_time_in_zone":       {"lap_id": "lap", "segment_lap_id": "segment"},
	"activity_tag_removals":       {"tag_id": "tag"},
	"activity_tags":               {"tag_id": "tag"},
	"activity_privacy_sections":   {"privacy_zone_id": "zone"},
	"activity_gear_assignments":   {"gear_id": "gear"},
	"activity_gear_removals":      {"gear_id": "gear"},
}

func TestActivityRequestRules(t *testing.T) {
	pool := testdb.Open(t)
	ctx := t.Context()
	role := dbrole.ForDatabase(dbrole.Request, pool.Config().ConnConfig.Database)
	var safe bool
	if err := pool.QueryRow(ctx, `
        SELECT NOT (rolcanlogin OR rolsuper OR rolbypassrls OR rolcreaterole OR rolcreatedb OR rolreplication)
           AND NOT EXISTS (SELECT FROM pg_shdepend WHERE refclassid='pg_authid'::regclass
                            AND refobjid=r.oid AND deptype='o')
           AND NOT EXISTS (SELECT FROM pg_auth_members WHERE member=r.oid AND roleid<>public.skadia_db_role('skadia_functions')::regrole)
           AND NOT has_any_column_privilege(r.oid,'public.users','SELECT,UPDATE')
           AND NOT has_any_column_privilege(r.oid,'public.activity_streams','SELECT,INSERT,UPDATE')
           AND NOT has_table_privilege(r.oid,'public.activity_streams','DELETE')
        FROM pg_roles r WHERE rolname=$1`, role).Scan(&safe); err != nil || !safe {
		t.Fatalf("request role restrictions: %v, %v", safe, err)
	}

	// TestEveryActivityStoreIsClassified keeps this inventory aligned with
	// the FK catalog. Non-activity domains have their own ownership rules.
	for _, table := range slices.Sorted(maps.Keys(activityStores)) {
		if table == "activity_streams" || (table != "activities" && !strings.HasPrefix(table, "activity_")) {
			continue
		}
		t.Run(table, func(t *testing.T) {
			var covered bool
			if err := pool.QueryRow(ctx, `
                SELECT c.relrowsecurity AND count(*)=2 AND bool_and(p.polcmd='*' AND p.polqual IS NOT NULL AND p.polwithcheck IS NOT NULL)
                   AND count(*) FILTER (WHERE p.polpermissive)=1
                   AND count(DISTINCT (pg_get_expr(p.polqual,p.polrelid),pg_get_expr(p.polwithcheck,p.polrelid)))=1
                FROM pg_class c JOIN pg_policy p ON p.polrelid=c.oid
                WHERE c.relnamespace='public'::regnamespace AND c.relname=$1 AND $2::regrole=ANY(p.polroles)
                GROUP BY c.oid`, table, role).Scan(&covered); err != nil || !covered {
				t.Fatalf("expected a permissive and a restrictive read/write request policy with the same conditions and RLS: %v, %v", covered, err)
			}
			tx, err := pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			checkRequestTable(t, tx, table)
		})
		// The account rules also hold next to other rules.
		t.Run(table+"/next to another rule", func(t *testing.T) {
			tx, err := pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			for _, target := range slices.Compact([]string{"activities", table}) {
				if _, err := tx.Exec(ctx, "CREATE POLICY synthetic_other_rule ON "+
					pgx.Identifier{"public", target}.Sanitize()+" FOR ALL USING (true) WITH CHECK (true)"); err != nil {
					t.Fatal(err)
				}
			}
			checkRequestTable(t, tx, table)
		})
	}
}

func requestFixture(t *testing.T, tx pgx.Tx, table string) pgx.NamedArgs {
	t.Helper()
	args := pgx.NamedArgs{"account": uuid.NewString(), "activity": uuid.NewString()}
	for _, field := range requestReferences[table] {
		args[field] = uuid.NewString()
	}
	insert := func(sql string) {
		t.Helper()
		if _, err := tx.Exec(t.Context(), sql, args); err != nil {
			t.Fatal(err)
		}
	}
	insert("INSERT INTO users (id,username) VALUES (@account,gen_random_uuid()::text)")
	if table != "activities" {
		insert("INSERT INTO activities (id,user_id,sport_type,started_at) VALUES (@activity,@account,'running',now())")
	}
	if args["device"] != nil {
		insert("INSERT INTO devices(id,user_id,type) VALUES (@device,@account,'recorder')")
	}
	for _, name := range []string{"file", "sidecar"} {
		if args[name] != nil {
			args["media"] = args[name]
			insert("INSERT INTO user_files(id,user_id,file_type,storage_backend,storage_path,content_type,file_name,size_bytes) VALUES (@media,@account,'media','local',gen_random_uuid()::text,'image/jpeg','synthetic.jpg',4)")
		}
	}
	switch table {
	case "activities":
		insert("INSERT INTO workouts(id,user_id) VALUES (@workout,@account)")
	case "activity_time_in_zone":
		insert("INSERT INTO activity_laps(id,activity_id,message_index) VALUES (@lap,@activity,1)")
		insert("INSERT INTO activity_segment_laps(id,activity_id,message_index) VALUES (@segment,@activity,1)")
	case "activity_fusion_memberships":
		insert("INSERT INTO activities (id,user_id,sport_type,started_at) VALUES (@source,@account,'running',now())")
		args["group"] = uuid.NewString()
		insert("INSERT INTO recording_groups(id,user_id,primary_activity_id) VALUES (@group,@account,@activity)")
		insert("INSERT INTO recording_group_members(group_id,activity_id) VALUES (@group,@activity),(@group,@source)")
		flushRequestGroupSync(t, tx)
	case "activity_gear_assignments":
		insert("UPDATE activities SET rule_unavailable_sources=ARRAY['processing'] WHERE id=@activity")
		insert("INSERT INTO gear (id,user_id,name,type,scope) VALUES (@gear,@account,'Test Bike','bike','bike')")
	case "activity_gear_removals":
		insert("INSERT INTO gear (id,user_id,name,type,scope) VALUES (@gear,@account,'Test Bike','bike','bike')")
	case "activity_tags", "activity_tag_removals":
		insert("INSERT INTO tags (id,user_id,name) VALUES (@tag,@account,'example')")
	case "activity_privacy_sections":
		insert("INSERT INTO user_privacy_zones (id,user_id,name,center) VALUES (@zone,@account,'test',ST_SetSRID(ST_Point(0,0),4326))")
	}
	return args
}

func checkRequestTable(t *testing.T, tx pgx.Tx, table string) {
	ctx := t.Context()
	a, b := requestFixture(t, tx, table), requestFixture(t, tx, table)
	key := "activity_id"
	switch table {
	case "activities":
		key = "id"
	case "activity_fusion_memberships":
		key = "merged_id"
	}
	relation := pgx.Identifier{"public", table}.Sanitize()
	insert := "INSERT INTO " + relation + " " + requestInserts[table]
	for _, pair := range [][2]pgx.NamedArgs{{a, b}, {b, a}} {
		own, other := pair[0], pair[1]
		testdb.SetRequestAccount(t, tx, own["account"].(string))
		for _, field := range requestReferences[table] {
			mixed := maps.Clone(own)
			mixed[field] = other[field]
			rejectRequestWrite(t, tx, insert, mixed)
		}
		if _, err := tx.Exec(ctx, insert, own); err != nil {
			t.Fatalf("own insert: %v", err)
		}
		checkRequestTriggers(t, tx, table, own)
	}
	testdb.SetRequestAccount(t, tx, "")
	var count int
	if err := tx.QueryRow(ctx, "SELECT count(*) FROM "+relation).Scan(&count); err != nil || count != 0 {
		t.Fatalf("no account: %d rows, %v", count, err)
	}

	for _, own := range []pgx.NamedArgs{a, b} {
		other := b
		if own["account"] == b["account"] {
			other = a
		}
		testdb.SetRequestAccount(t, tx, own["account"].(string))
		assertOwn := func(sql string) {
			t.Helper()
			rows, err := tx.Query(ctx, sql)
			if err != nil {
				t.Fatal(err)
			}
			id, err := pgx.CollectExactlyOneRow(rows, pgx.RowTo[string])
			if err != nil || id != own["activity"] {
				t.Fatalf("%s: got %q, %v, want only %v", sql, id, err, own["activity"])
			}
		}
		assertOwn("SELECT " + key + " FROM " + relation)
		assertOwn("UPDATE " + relation + " SET " + key + "=" + key + " RETURNING " + key)
		for col, field := range requestReferences[table] {
			rejectRequestWrite(t, tx, "UPDATE "+relation+" SET "+col+"=@"+field, other)
		}
		rejectRequestWrite(t, tx, insert, other)
		if strings.Contains(insert, "@account") {
			rejectRequestWrite(t, tx, "UPDATE "+relation+" SET user_id=@account", other)
		}
		switch table {
		case "activities":
			rejectRequestWrite(t, tx, "UPDATE activities SET parent_id=@activity", other)
		case "activity_photos", "activity_value_decisions":
			rejectRequestWrite(t, tx, "UPDATE "+relation+" SET source_activity_id=@activity", other)
		case "activity_value_transitions":
			// A pending split reserves a new ID before its second activity exists.
			assertOwn("UPDATE activity_value_transitions SET metric='elevation',target_source='dem',split_at=now(),split_activity_id=gen_random_uuid() RETURNING activity_id")
		}
		if table != "activities" {
			rejectRequestWrite(t, tx, "UPDATE "+relation+" SET "+key+"=@activity", other)
			if strings.Contains(insert, "@account") {
				mixed := maps.Clone(own)
				mixed["activity"] = other["activity"]
				rejectRequestWrite(t, tx, insert, mixed)
			}
		}
		// Roll back the delete so both probes see both physical rows.
		sp, err := tx.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		assertOwn("DELETE FROM " + relation + " RETURNING " + key)
		if err := sp.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
	}
}

// Flush under the current account, then restore deferred execution before
// the next fusion so its cleanup runs outside the nested delete trigger.
func flushRequestGroupSync(t *testing.T, tx pgx.Tx) {
	t.Helper()
	if _, err := tx.Exec(t.Context(), "SET CONSTRAINTS trg_group_members_sync IMMEDIATE; SET CONSTRAINTS trg_group_members_sync DEFERRED"); err != nil {
		t.Fatal(err)
	}
}

func checkRequestTriggers(t *testing.T, tx pgx.Tx, table string, own pgx.NamedArgs) {
	t.Helper()
	var sql string
	switch table {
	case "activity_fusion_memberships":
		flushRequestGroupSync(t, tx)
		sql = "SELECT NOT EXISTS(SELECT id FROM recording_groups WHERE id=@group)"
	case "activity_gear_assignments":
		sql = "SELECT @gear = ANY(rule_pending_gear_ids) FROM activities WHERE id=@activity"
	default:
		return
	}
	var ok bool
	if err := tx.QueryRow(t.Context(), sql, own).Scan(&ok); err != nil || !ok {
		t.Fatalf("trigger effect: %v, %v", ok, err)
	}
}

func rejectRequestWrite(t *testing.T, tx pgx.Tx, sql string, args pgx.NamedArgs) {
	t.Helper()
	sp, err := tx.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer sp.Rollback(t.Context())
	_, err = sp.Exec(t.Context(), sql, args)
	e, ok := errors.AsType[*pgconn.PgError](err)
	if ok && e.Code == "42501" && e.Routine == "ExecWithCheckOptions" {
		return
	}
	// BEFORE ownership triggers can reject a hidden parent before WITH CHECK.
	if ok && e.Code == "P0001" && (strings.HasSuffix(e.Message, "_user_match missing referenced row") || strings.HasSuffix(e.Message, "_user_match user_id mismatch")) {
		return
	}
	t.Fatalf("expected ownership rejection for %s, got %v", sql, err)
}
