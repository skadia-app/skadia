package database

import (
	"reflect"
	"regexp"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/editor"
)

func (f passageSourceFixture) checkCourseSource(c mapPassageCourse, id string, want int) {
	f.t.Helper()
	var visited []string
	err := f.visitCourse(f.t.Context(), nil, c, func(s mapPassageSource) error {
		visited = append(visited, s.ActivityID)
		forward, _, err := c.measure(f.t.Context(), s.Recording, s.AllowEdge)
		if err == nil && len(forward) != want {
			f.t.Fatalf("got %d passages, want %d", len(forward), want)
		}
		return err
	})
	if err != nil || len(visited) != 1 || visited[0] != id {
		f.t.Fatalf("unexpected source selection %v, want only %s: %v", visited, id, err)
	}
}

func passageCandidateFixture(t *testing.T) (passageSourceFixture, mapPassageCourse, string) {
	t.Helper()
	f := newPassageSourceFixture(t)
	// The timed chord is nearly 2 km long. Only its endpoints are
	// timestamped. The denser map path bends well outside the circle.
	id := f.track("cycling", "LINESTRING(12 42,12 42.012,12.024 42.012,12.024 42,12.04 42,12.05 42)", nil, checkpointSecond(0))
	f.exec("UPDATE activity_tracks SET is_high_rate=true WHERE activity_id=$1", id)
	f.exec("DELETE FROM activity_streams WHERE activity_id=$1 AND time IN ($2,$3)", id, checkpointSecond(10), checkpointSecond(20))
	// These lines pass one control each. Neither should reach the stream reader.
	f.track("cycling", "LINESTRING(12 42,12.012 42)", nil, checkpointSecond(60))
	f.track("cycling", "LINESTRING(12.04 42,12.05 42)", nil, checkpointSecond(120))
	c := testMapPassageCourse(t, []mapPassageControl{{[2]float64{12.012, 42}, 5}, {[2]float64{12.05, 42}, 30}})
	return f, c, id
}

func TestMapPassageCandidateControls(t *testing.T) {
	f, c, id := passageCandidateFixture(t)
	f.checkCourseSource(c, id, 1)
	// Several saved lines still make one source.
	f.exec(`WITH h AS (DELETE FROM heatmap_lines WHERE activity_id=$1 RETURNING *)
 INSERT INTO heatmap_lines(user_id,activity_id,sport_type,activity_date,geom,geom_3857)
 SELECT user_id,activity_id,sport_type,activity_date,g,ST_Transform(g,3857)
 FROM h CROSS JOIN unnest(ARRAY[ST_GeomFromText('LINESTRING(12 42,12 42.012,12.024 42.012,12.024 42)',4326),
  ST_GeomFromText('LINESTRING(12.024 42,12.04 42,12.05 42)',4326)]) g`, id)
	f.checkCourseSource(c, id, 1)
}

type passagePlanNode struct {
	Relation    string            `json:"Relation Name"`
	Subplan     string            `json:"Subplan Name"`
	Filter      string            `json:"Filter"`
	IndexCond   string            `json:"Index Cond"`
	RecheckCond string            `json:"Recheck Cond"`
	Plans       []passagePlanNode `json:"Plans"`
}

func (n passagePlanNode) trackScans(candidates bool) []string {
	if n.Subplan != "" {
		candidates = n.Subplan == "CTE candidates"
	}
	var scans []string
	if candidates && n.Relation == "activity_tracks" {
		scans = append(scans, n.Filter+n.IndexCond+n.RecheckCond)
	}
	for _, child := range n.Plans {
		scans = append(scans, child.trackScans(candidates)...)
	}
	return scans
}

// Every scan of the tracks must be tied to one recording and leave the
// controls to a later step. Row counts would depend on the estimates of
// the planner. With just sequential scans and nested loops left, a spatial
// search over all tracks shows up as the filter of the scan. The test finds
// the step by the name of its CTE.
func TestMapPassageCandidateLookup(t *testing.T) {
	f := newPassageSourceFixture(t)
	c := testMapPassageCourse(t, []mapPassageControl{{[2]float64{12, 42}, 30}, {[2]float64{12.05, 42}, 30}})
	bound := regexp.MustCompile(`\(activity_id = \w+\.activity_id\)`)
	for name, db := range map[string]*DB{"owner": f.db, "account": f.reader} {
		t.Run(name, func(t *testing.T) {
			ctx := dbaccount.As(t.Context(), f.user)
			var plans []struct{ Plan passagePlanNode }
			err := withUserTx(ctx, db.Pool, f.user, requestReadSnapshot, func(tx pgx.Tx) error {
				for _, method := range []string{"hashjoin", "mergejoin", "indexscan", "indexonlyscan", "bitmapscan"} {
					if _, err := tx.Exec(ctx, "SET LOCAL enable_"+method+"=off"); err != nil {
						return err
					}
				}
				query, args := c.sourceQuery([]any{f.user, map[string]string{}, transitionSport, editor.AuditEditTrim, editor.AuditEditSplit, valueCheckEventTimer, nil})
				return tx.QueryRow(ctx, "EXPLAIN (FORMAT JSON) "+query, args...).Scan(&plans)
			})
			if err != nil || len(plans) != 1 {
				t.Fatalf("explain: %v %v", plans, err)
			}
			scans := plans[0].Plan.trackScans(false)
			if len(scans) == 0 {
				t.Fatal("found no scan of the tracks")
			}
			for _, scan := range scans {
				if !bound.MatchString(scan) || strings.Contains(scan, "st_intersects") {
					t.Fatalf("tracks are not looked up by recording: %q", scan)
				}
			}
		})
	}
}

func TestMapPassagePreselection(t *testing.T) {
	f, c, _ := passageCandidateFixture(t)
	measure := func(filter mapPassageCourse) map[string][2][]CheckpointPassage {
		t.Helper()
		hits := make(map[string][2][]CheckpointPassage)
		err := f.visitCourse(t.Context(), nil, filter, func(s mapPassageSource) error {
			forward, reverse, err := c.measure(t.Context(), s.Recording, s.AllowEdge)
			if len(forward)+len(reverse) > 0 {
				hits[s.ActivityID] = [2][]CheckpointPassage{forward, reverse}
			}
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		return hits
	}
	all := measure(mapPassageCourse{})
	if selected := measure(c); len(all) == 0 || !reflect.DeepEqual(selected, all) {
		t.Fatalf("passages with preselection %v, without %v", selected, all)
	}
}

func TestMapPassageCandidateDateLine(t *testing.T) {
	for _, sign := range []float64{-1, 1} {
		f := newPassageSourceFixture(t)
		line := "LINESTRING(179.99 42,179.9999 42)"
		if sign < 0 {
			line = "LINESTRING(-179.99 42,-179.9999 42)"
		}
		id := f.track("cycling", line, nil, checkpointSecond(0))
		// The finish circle extends across the date line. The recording
		// stays on one side, so there is no longitude jump in the edge.
		c := testMapPassageCourse(t, []mapPassageControl{{[2]float64{sign * 179.99, 42}, 30}, {[2]float64{-sign * 179.9999, 42}, 30}})
		f.checkCourseSource(c, id, 1)
	}
}

func TestMapPassageZoneEnvelope(t *testing.T) {
	f := newPassageSourceFixture(t)
	id := f.track("cycling", "LINESTRING(12 42,12.005 42,12.01 42)", nil, checkpointSecond(0))
	c := testMapPassageCourse(t, []mapPassageControl{{[2]float64{12, 42}, 30}, {[2]float64{12.01, 42}, 30}})
	// Only the lower left corner of the box touches the last point.
	f.exec(`INSERT INTO user_privacy_zones(user_id,name,zone_type,center,radius_m,is_active,polygon)
 VALUES($1,'Triangle','polygon',ST_SetSRID(ST_Point(12.011,42.001),4326),10,true,
 ST_GeomFromText('POLYGON((12.01 42.001,12.011 42,12.011 42.001,12.01 42.001))',4326))`, f.user)
	f.checkCourseSource(c, id, 1)
	f.exec("UPDATE user_privacy_zones SET polygon=ST_Translate(polygon,-0.003,-0.0005) WHERE user_id=$1", f.user)
	f.checkCourseSource(c, id, 0)
}

func TestMapPassageSphericalZone(t *testing.T) {
	f := newPassageSourceFixture(t)
	id := f.track("cycling", "LINESTRING(12 60,12.02 60)", nil, checkpointSecond(0))
	c := testMapPassageCourse(t, []mapPassageControl{{[2]float64{12, 60}, 30}, {[2]float64{12.02, 60}, 30}})
	f.checkCourseSource(c, id, 1)
	// The entire planar box of the strip lies south of the track. On
	// the sphere its long edges bow north by about 105 m at the midpoint,
	// putting the short track between them.
	f.exec(`INSERT INTO user_privacy_zones(user_id,name,zone_type,center,radius_m,is_active,polygon)
 VALUES($1,'Arc','polygon',ST_SetSRID(ST_Point(12.01,59.9992),4326),10,true,
 ST_MakeEnvelope(11.51,59.9989,12.51,59.9995,4326))`, f.user)
	f.checkCourseSource(c, id, 0)
}
