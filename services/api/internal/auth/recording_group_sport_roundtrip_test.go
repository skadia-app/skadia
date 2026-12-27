package auth

import (
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/dataimport"
)

func TestRecordingGroupSportsExportRestore(t *testing.T) {
	ctx := t.Context()
	pool := openGearExportDB(t)
	source, target := createUserForGearTest(t, pool), createUserForGearTest(t, pool)
	for _, choice := range []string{"chosen", "keep", "auto"} {
		a, b := insertActivityForGear(t, pool, source), insertActivityForGear(t, pool, source)
		if _, err := pool.Exec(ctx, `WITH g AS (
    INSERT INTO recording_groups(user_id,sport_type,sport_choice,sport_retry_at,sport_attempts)
    VALUES($1,CASE WHEN $2='chosen' THEN 'cycling' END,$2,now(),2) RETURNING id)
   INSERT INTO recording_group_members(group_id,activity_id,sport_sync,sport_from_rule,sport_baseline)
    SELECT g.id,id_list.id,CASE WHEN $2='auto' THEN 'open' ELSE 'matched' END,$2='auto',
       CASE WHEN id_list.id=$3 THEN '["cycling","mountain",true,false]'::jsonb
            WHEN $2='keep' THEN '[]'::jsonb
            WHEN $2='chosen' THEN '["tennis",null,false,true]'::jsonb END
    FROM g, unnest(ARRAY[$3,$4]::uuid[]) id_list(id)`, source, choice, a, b); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := pool.Exec(ctx, `UPDATE recording_group_members m SET sport_sync='open' FROM recording_groups g
    WHERE g.user_id=$1 AND g.sport_choice='auto' AND m.group_id=g.id`, source); err != nil {
		t.Fatal(err)
	}
	src, err := dataimport.NewZipSource(runExportForUser(t, pool, source))
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	engine := &dataimport.Engine{DB: pool, ShadowFS: newRoundtripShadowFS()}
	result, err := engine.RunImport(ctx, dataimport.ImportInput{Source: src, TargetUserID: target})
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Errors) != 0 {
		t.Fatalf("restore errors: %v", result.Errors)
	}
	var valid bool
	err = pool.QueryRow(ctx, `SELECT count(*)=6 AND count(DISTINCT g.sport_choice)=3 AND
   count(*) FILTER (WHERE m.sport_baseline='["cycling","mountain",true,false]'::jsonb)=3 AND
   count(*) FILTER (WHERE m.sport_baseline='[]'::jsonb AND g.sport_choice='keep')=1 AND
   count(*) FILTER (WHERE m.sport_baseline='["tennis",null,false,true]'::jsonb)=1 AND
   count(*) FILTER (WHERE m.sport_baseline IS NULL AND g.sport_choice='auto')=1 AND
   bool_and(g.sport_type IS NOT DISTINCT FROM CASE WHEN g.sport_choice='chosen' THEN 'cycling' END AND g.sport_attempts=2 AND g.sport_retry_at IS NOT NULL
     AND m.sport_sync=CASE WHEN g.sport_choice='auto' THEN 'open' ELSE 'matched' END
     AND m.sport_from_rule=(g.sport_choice='auto'))
   FROM recording_groups g JOIN recording_group_members m ON g.id=m.group_id WHERE g.user_id=$1`, target).Scan(&valid)
	if err != nil || !valid {
		t.Fatalf("restored group states: %v, %v", valid, err)
	}
}
