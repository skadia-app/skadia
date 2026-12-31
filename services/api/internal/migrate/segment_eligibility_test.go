package migrate

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/sport"
)

func beforeEligibilityRemoval(t *testing.T) (*pgxpool.Pool, embeddedMigration) {
	t.Helper()
	return databaseBefore(t, "segment_eligibility_on_read")
}

// databaseBefore returns a new database with all migrations before the one of
// topic, and that migration.
func databaseBefore(t *testing.T, topic string) (*pgxpool.Pool, embeddedMigration) {
	t.Helper()
	ctx := t.Context()
	pool, err := pgxpool.New(ctx, testdb.EmptyDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if err := ensureSchemaMigrations(ctx, pool); err != nil {
		t.Fatal(err)
	}
	all, err := embeddedMigrations()
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range all {
		if strings.HasSuffix(m.name, "_"+topic+".up.sql") {
			return pool, m
		}
		if err := applyPendingMigration(ctx, pool, m); err != nil {
			t.Fatal(err)
		}
	}
	t.Fatalf("missing migration %s", topic)
	return nil, embeddedMigration{}
}

func checkEligibilityRegister(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	if err := registerIntermediateTables(t.Context(), pool); err != nil {
		t.Fatal(err)
	}
	var ok bool
	if err := pool.QueryRow(t.Context(), `SELECT digest=(SELECT md5(jsonb_object_agg(rel,predicates)::text)
 FROM skadia_rules.class WHERE kind='shared')
 AND NOT EXISTS (TABLE skadia_rules.registration_issues)
 AND NOT EXISTS (TABLE skadia_rules.released) FROM skadia_rules.predicate_revision`).Scan(&ok); err != nil || !ok {
		t.Fatalf("inconsistent access register: %v", err)
	}
}

func TestMigration_SegmentEligibilityOnRead_RoundTrip(t *testing.T) {
	for _, installed := range []bool{false, true} {
		name := "fresh"
		if installed {
			name = "installed"
		}
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			pool, m := beforeEligibilityRemoval(t)
			if installed {
				checkEligibilityRegister(t, pool)
			}
			scope := database.SegmentMatchScope{UserID: uuid.NewString(), ActivityID: uuid.NewString()}
			id, version := uuid.NewString(), uuid.NewString()
			at := time.Date(2026, 1, 3, 12, 0, 0, 0, time.UTC)
			key, _ := database.SegmentMatchBucketKey("cycling", "", database.SegmentMatchActivityContext{})
			execRuleSQL(t, pool, `INSERT INTO users(id,username,registration_source) VALUES ($1,'sample-rider','test')`, scope.UserID)
			execRuleSQL(t, pool, `INSERT INTO activities(id,user_id,sport_type,title,started_at,file_hash,visibility,enrichment_status)
   VALUES ($1,$2,'cycling','Test ride',$3,'test-ride','private','complete')`, scope.ActivityID, scope.UserID, at)
			execRuleSQL(t, pool, `INSERT INTO segments (id,created_by,name,sport_group,segment_type,elevation_kind)
   VALUES ($1,$2,'Test hill','bike','standard','hilly')`, id, scope.UserID)
			execRuleSQL(t, pool, `INSERT INTO segment_versions (id,segment_id,version_number,track,valid_from,valid_from_at,validity_basis,created_by)
   VALUES ($1,$2,1,ST_GeomFromText('LINESTRING(8 49,8.01 49.01)',4326),'2026-01-01','2026-01-01T00:00:00Z','editor_asserted',$3)`, version, id, scope.UserID)
			execRuleSQL(t, pool, `INSERT INTO activity_tracks(activity_id,track_full,track_simplified,bbox,point_count)
   SELECT $1,track,track,ST_Envelope(track),2 FROM segment_versions WHERE id=$2`, scope.ActivityID, version)
			execRuleSQL(t, pool, `INSERT INTO activity_trait_projection(activity_trait_bucket_key,trait_policy_key,trait_policy_version,source_hash,sport_type,is_indoor,is_virtual,is_electric)
   VALUES ($1,'activity_traits',1,'hash','cycling',false,false,false)`, key)
			execRuleSQL(t, pool, `INSERT INTO target_course_eligibility_projection(target_kind,target_id,target_version_id,matching_contract_key,
   matching_contract_version,activity_trait_bucket_key,policy_key,policy_version,source_hash,compatibility_preset,activity_group,
   match_allowed,completion_allowed,rank_allowed,leaderboard_partition_template)
   VALUES ('segment',$1,$2,'course_gps_v1',1,$3,'course_eligibility',1,'hash','standard','bike',true,true,true,'{}')`, id, version, key)
			checkRide := func() {
				t.Helper()
				got, err := database.GetSpatialCandidateSegments(ctx, pool, scope, key, at)
				if err != nil || len(got) != 1 || got[0].VersionID != version || !got[0].RankAllowed {
					t.Fatalf("expected one ranked version, got %v: %v", got, err)
				}
			}
			// A fresh installation has no account directory until the first registration.
			if installed {
				checkRide()
			}
			if err := applyPendingMigration(ctx, pool, m); err != nil {
				t.Fatal(err)
			}
			checkEligibilityRegister(t, pool)
			checkRide()
			var gone bool
			if err := pool.QueryRow(ctx, `SELECT to_regclass('public.activity_trait_projection') IS NULL
   AND to_regclass('public.target_course_eligibility_projection') IS NULL
   AND to_regprocedure('skadia_rules.guard_target_course_eligibility_projection()') IS NULL
   AND NOT EXISTS (SELECT FROM skadia_rules.purpose WHERE rel IN ('activity_trait_projection','target_course_eligibility_projection'))
   AND NOT EXISTS (SELECT FROM skadia_rules.class WHERE rel IN ('activity_trait_projection','target_course_eligibility_projection'))`).Scan(&gone); err != nil || !gone {
				t.Fatalf("projection objects remain: %v", err)
			}
			down, err := os.ReadFile(filepath.Join("migrations", strings.TrimSuffix(m.name, ".up.sql")+".down.sql"))
			if err != nil {
				t.Fatal(err)
			}
			execRuleSQL(t, pool, string(down))
			checkEligibilityRegister(t, pool)
			var empty bool
			if err := pool.QueryRow(ctx, `SELECT NOT EXISTS(TABLE activity_trait_projection)
   AND NOT EXISTS(TABLE target_course_eligibility_projection)
   AND (SELECT count(*)=2 FROM skadia_rules.purpose WHERE task='compare'
   AND rel IN ('activity_trait_projection','target_course_eligibility_projection'))`).Scan(&empty); err != nil || !empty {
				t.Fatalf("tables not ready to rebuild: %v", err)
			}
			checkFormerEligibilityWriter(t, pool, scope.UserID, id, version, key)
			checkRide()
		})
	}
}

// The previous startup copied both contracts under the comparison role.
func checkFormerEligibilityWriter(t *testing.T, pool *pgxpool.Pool, user, segment, version, key string) {
	t.Helper()
	ctx := t.Context()
	checkpoint, checkpointVersion := uuid.NewString(), uuid.NewString()
	execRuleSQL(t, pool, `
		INSERT INTO segments (id, created_by, name, sport_group, segment_type, course_kind)
		VALUES ($1, $2, 'Test controls', 'bike', 'standard', 'checkpoint_sequence')`, checkpoint, user)
	execRuleSQL(t, pool, `
		INSERT INTO segment_versions (id, segment_id, version_number, track, valid_from, created_by, matching_contract_key, matching_contract_version)
		SELECT $1, $2, 1, track, valid_from, created_by, 'checkpoint_sequence_v1', 1 FROM segment_versions WHERE id = $3`, checkpointVersion, checkpoint, version)
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	execRuleSQL(t, tx, `DO $$ BEGIN EXECUTE format('SET LOCAL ROLE %I', skadia_db_role('sk_task_compare')); END $$`)
	b, ok := sport.ActivityTraitBucketByKey(key)
	if !ok {
		t.Fatalf("missing bucket %s", key)
	}
	execRuleSQL(t, tx, `
		INSERT INTO activity_trait_projection (activity_trait_bucket_key, trait_policy_key, trait_policy_version,
		 source_hash, sport_type, sub_type, is_indoor, is_virtual, is_electric, movement_families, propulsion_modes,
		 equipment_families, activity_form, environment_state)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,COALESCE($10::text[], '{}'), COALESCE($11::text[], '{}'), COALESCE($12::text[], '{}'),$13,$14)`,
		b.Key, b.TraitPolicyKey, b.TraitPolicyVersion, b.SourceHash, b.SportType, b.SubType, b.IsIndoor, b.IsVirtual, b.IsElectric,
		b.MovementFamilies, b.PropulsionModes, b.EquipmentFamilies, b.ActivityForm, b.EnvironmentState)
	var rows [][]any
	for _, c := range []struct{ id, version, contract string }{
		{segment, version, "course_gps_v1"},
		{checkpoint, checkpointVersion, "checkpoint_sequence_v1"},
	} {
		decision := sport.CourseEligibilityForBucket(sport.CourseEligibilityInput{TargetKind: "segment", TargetID: c.id, TargetVersionID: c.version, SegmentType: "standard", SportGroup: "bike"}, key)
		rows = append(rows, []any{
			"segment", c.id, c.version, c.contract, 1, key,
			sport.CourseEligibilityPolicyKey, sport.CourseEligibilityPolicyVersion, decision.SourceHash,
			"standard", "bike", decision.MatchAllowed, decision.MatchAllowed, decision.RankAllowed, "{}",
		})
	}
	copied, err := tx.CopyFrom(ctx, pgx.Identifier{"target_course_eligibility_projection"}, []string{
		"target_kind", "target_id", "target_version_id", "matching_contract_key", "matching_contract_version",
		"activity_trait_bucket_key", "policy_key", "policy_version", "source_hash", "compatibility_preset",
		"activity_group", "match_allowed", "completion_allowed", "rank_allowed", "leaderboard_partition_template",
	}, pgx.CopyFromRows(rows))
	if err != nil || copied != 2 {
		t.Fatalf("copy former course rows: %d, %v", copied, err)
	}
	_, err = tx.Exec(ctx, `UPDATE target_course_eligibility_projection SET matching_contract_key='invalid' WHERE target_id=$1`, checkpoint)
	if pg, ok := errors.AsType[*pgconn.PgError](err); !ok || pg.Code != "23514" || pg.ConstraintName != "target_course_eligibility_projection_matching_contract_chk" {
		t.Fatalf("expected matching contract check violation, got %v", err)
	}
}

func TestMigration_SegmentEligibilityOnRead_Locks(t *testing.T) {
	ctx := t.Context()
	pool, m := beforeEligibilityRemoval(t)
	before, err := ReadSchemaVersion(ctx, pool)
	if err != nil {
		t.Fatal(err)
	}
	reader, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Rollback(context.WithoutCancel(ctx))
	execRuleSQL(t, reader, "SELECT id FROM segments LIMIT 1")
	if err := applyPendingMigration(ctx, pool, m); err == nil || !strings.Contains(err.Error(), "start again when that session has finished") {
		t.Fatalf("expected lock advice: %v", err)
	}
	if got, err := ReadSchemaVersion(ctx, pool); err != nil || got != before {
		t.Fatalf("expected clean version %d, got %d: %v", before, got, err)
	}
	execRuleSQL(t, reader, "SELECT FROM target_course_eligibility_projection, activity_trait_projection LIMIT 0")
	if err := reader.Rollback(ctx); err != nil {
		t.Fatal(err)
	}

	// Simulate the table lock held by vacuum past the short wait on segments.
	vacuum, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	execRuleSQL(t, vacuum, "LOCK TABLE target_course_eligibility_projection IN SHARE UPDATE EXCLUSIVE MODE")
	freed := make(chan error, 1)
	time.AfterFunc(1100*time.Millisecond, func() { freed <- vacuum.Rollback(context.WithoutCancel(ctx)) })
	err = applyPendingMigration(ctx, pool, m)
	if freeErr := <-freed; freeErr != nil || err != nil {
		t.Fatalf("migration: %v, release: %v", err, freeErr)
	}
	// ReadSchemaVersion deliberately rejects provisional branch numbers.
	var clean bool
	if err := pool.QueryRow(ctx, "SELECT count(*)=1 AND bool_and(version=$1 AND NOT dirty) FROM schema_migrations", m.version).Scan(&clean); err != nil || !clean {
		t.Fatalf("expected clean version %d: %v", m.version, err)
	}
}
