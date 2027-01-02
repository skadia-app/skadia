package database

import (
	"errors"
	"math"
	"slices"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/paulmach/orb"
	"github.com/paulmach/orb/encoding/mvt"
	"github.com/paulmach/orb/encoding/wkt"
	"github.com/paulmach/orb/maptile"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/dbrole"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// sharedTile reads a tile of the view of others with the rights of the account.
func (f passageSourceFixture) sharedTile(tile maptile.Tile, filters map[string]string) *mvt.Layer {
	f.t.Helper()
	data, err := f.reader.SharedMapTile(dbaccount.As(f.t.Context(), f.user), f.user, uint32(tile.Z), tile.X, tile.Y, filters)
	if err != nil {
		f.t.Fatal(err)
	}
	if len(data) == 0 {
		return &mvt.Layer{}
	}
	layers, err := mvt.Unmarshal(data)
	if err != nil || len(layers) != 1 {
		f.t.Fatalf("%d layers: %v", len(layers), err)
	}
	layers.ProjectToWGS84(tile)
	return layers[0]
}

// shared checks which recordings others see and how many trips are counted.
func (f passageSourceFixture) shared(filters map[string]string, total, released int, want ...string) {
	f.t.Helper()
	var got []string
	for _, feature := range f.sharedTile(maptile.At(orb.Point{12.0015, 42}, 12), filters).Features {
		got = append(got, feature.Properties["activity_id"].(string))
	}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		f.t.Errorf("drawn for others: %v, want %v", got, want)
	}
	summary, err := f.reader.SharedMapSummary(dbaccount.As(f.t.Context(), f.user), f.user, filters)
	if want := (model.SharedMapSummary{Total: total, Shared: released}); err != nil || summary != want {
		f.t.Errorf("counted %+v, want %+v: %v", summary, want, err)
	}
}

func (f passageSourceFixture) zone(shape string) {
	f.t.Helper()
	f.exec(`INSERT INTO user_privacy_zones (user_id, name, zone_type, center, radius_m, is_active, polygon)
		SELECT $1, 'Zone', 'polygon', ST_Centroid(g), 200, true, g FROM (SELECT `+shape+` AS g) s`, f.user)
}

func zoneCircle(lng, radius string) string {
	return "ST_Buffer(ST_SetSRID(ST_Point(" + lng + ", 42), 4326)::geography, " + radius + ")::geometry"
}

func TestSharedMap_SingleTrips(t *testing.T) {
	f := newPassageSourceFixture(t)
	id := f.track("running", passageSourceLine, nil, checkpointSecond(0))
	set := func(sql string) { t.Helper(); f.exec("UPDATE activities SET "+sql+" WHERE id=$1", id) }
	set("visibility='private'")
	f.shared(nil, 1, 0)
	set("visibility='public'")
	f.shared(nil, 1, 1, id)
	f.shared(map[string]string{"sport_type": "cycling:"}, 0, 0)
	set("hide_map=true")
	f.shared(nil, 1, 0)
	set("hide_map=false, exclude_from_heatmap=true")
	f.shared(nil, 0, 0)
	set("exclude_from_heatmap=false, is_virtual=true")
	f.shared(nil, 0, 0)
}

// A trip that lies in a zone as a whole is released, but nothing of it is seen.
func TestSharedMap_TripInAZone(t *testing.T) {
	f := newPassageSourceFixture(t)
	id := f.track("running", passageSourceLine, nil, checkpointSecond(0))
	f.exec("UPDATE activities SET visibility='public' WHERE id=$1", id)
	f.zone(zoneCircle("12.0015", "900"))
	f.shared(nil, 1, 1)
	f.exec("UPDATE user_privacy_zones SET is_active=false WHERE user_id=$1", f.user)
	f.shared(nil, 1, 1, id)
}

func TestSharedMap_Multisport(t *testing.T) {
	f := newPassageSourceFixture(t)
	whole := uuid.NewString()
	f.exec(`INSERT INTO activities(id,user_id,started_at,sport_type,visibility) VALUES($1,$2,$3,'multisport','public')`, whole, f.user, checkpointSecond(0))
	ride := f.track("cycling", passageSourceLine, whole, checkpointSecond(0))
	run := f.track("running", passageSourceLine, whole, checkpointSecond(60))
	set := func(id, sql string) { t.Helper(); f.exec("UPDATE activities SET "+sql+" WHERE id=$1", id) }
	onlyRide := map[string]string{"sport_type": "cycling:"}

	// Legs are private from the start, and so are those of a rule.
	set(ride, "visibility='private', manual_fields='{}'")
	set(run, "visibility='private', manual_fields='{title}'")
	f.shared(nil, 1, 1, ride, run)
	// Nor does a value from before its origin was recorded.
	set(run, "manual_fields=ARRAY['"+model.UnknownVisibilityOrigin+"']")
	f.shared(nil, 1, 1, ride, run)
	// A leg that is held back by hand holds back all, also where a filter leaves it out.
	set(run, "manual_fields='{visibility}'")
	f.shared(nil, 1, 0)
	f.shared(onlyRide, 1, 0)
	set(run, "manual_fields='{}', hide_map=true")
	f.shared(onlyRide, 1, 0)
	set(run, "visibility='public', manual_fields='{visibility}', hide_map=false")
	f.shared(nil, 1, 1, ride, run)
	set(whole, "visibility='private'")
	f.shared(nil, 1, 0)
}

func TestSharedMap_SeveralDevices(t *testing.T) {
	f := newPassageSourceFixture(t)
	main := f.track("running", passageSourceLine, nil, checkpointSecond(0))
	other := f.track("running", passageSourceLine, nil, checkpointSecond(0))
	f.group(main, other)
	f.exec("UPDATE activities SET visibility='public' WHERE user_id=$1", f.user)
	f.shared(nil, 1, 1, main)
	// No other device takes the place of a main recording that is not released.
	f.exec("UPDATE activities SET visibility='private' WHERE id=$1", main)
	f.shared(nil, 1, 0)
	// Without lines of its own, the main recording still decides.
	f.exec("DELETE FROM heatmap_lines WHERE activity_id=$1", main)
	f.tile(nil, other)
	f.shared(nil, 1, 0)
	f.exec("UPDATE activities SET visibility='public' WHERE id=$1", main)
	f.shared(nil, 1, 1, other)
	f.exec("UPDATE activities SET visibility='private' WHERE id=$1", other)
	f.shared(nil, 1, 0)
}

// The legs of the main recording count too, also while another device is drawn.
func TestSharedMap_LegOfTheMainRecording(t *testing.T) {
	f := newPassageSourceFixture(t)
	main := uuid.NewString()
	f.exec(`INSERT INTO activities(id,user_id,started_at,sport_type,visibility) VALUES($1,$2,$3,'multisport','public')`, main, f.user, checkpointSecond(0))
	leg := f.track("running", passageSourceLine, main, checkpointSecond(0))
	other := f.track("running", passageSourceLine, nil, checkpointSecond(0))
	f.group(main, other)
	f.exec("UPDATE activities SET visibility='public' WHERE id=$1", other)
	f.exec("DELETE FROM heatmap_lines WHERE activity_id=$1", leg)
	f.exec("UPDATE activities SET visibility='private', manual_fields='{}' WHERE id=$1", leg)
	f.shared(nil, 1, 1, other)
	f.exec("UPDATE activities SET manual_fields='{visibility}' WHERE id=$1", leg)
	f.shared(nil, 1, 0)
}

func TestSharedMap_Fusion(t *testing.T) {
	f := newPassageSourceFixture(t)
	source := f.track("running", passageSourceLine, nil, checkpointSecond(0))
	merged := f.track("running", passageSourceLine, nil, checkpointSecond(0))
	f.exec(`INSERT INTO activity_fusion_memberships (merged_id, source_id, field_key, user_id) VALUES ($1, $2, 'gps', $3)`, merged, source, f.user)
	f.exec("UPDATE activities SET visibility='private' WHERE user_id=$1", f.user)
	f.exec("UPDATE activities SET visibility='public' WHERE id=$1", source)
	f.shared(nil, 1, 0)
	f.exec("UPDATE activities SET visibility=CASE WHEN id=$1 THEN 'public' ELSE 'private' END WHERE user_id=$2", merged, f.user)
	f.shared(nil, 1, 1, merged)
}

// Only the account itself may ask, and zones it cannot read never look like none.
func TestSharedMap_OnlyTheAccountItself(t *testing.T) {
	f := newPassageSourceFixture(t)
	f.track("running", passageSourceLine, nil, checkpointSecond(0))
	f.exec("UPDATE activities SET visibility='public' WHERE user_id=$1", f.user)
	_, stranger := activitiesParentTestDB(t)
	tile := maptile.At(orb.Point{12.0015, 42}, 12)
	err := pgx.BeginFunc(t.Context(), f.db.Pool, func(tx pgx.Tx) error {
		measurementExec(t, tx, "SELECT set_config('app.current_user_id', $1, true)", stranger)
		measurementExec(t, tx, "SET LOCAL ROLE "+pgx.Identifier{dbrole.ForDatabase(dbrole.Request, tx.Conn().Config().Database)}.Sanitize())
		var data []byte
		return tx.QueryRow(t.Context(), "SELECT skadia_map_tile($1,$2,$3,$4,'{}',true)", f.user, tile.Z, tile.X, tile.Y).Scan(&data)
	})
	if pgErr, ok := errors.AsType[*pgconn.PgError](err); !ok || pgErr.Code != "42501" {
		t.Errorf("another account got %v", err)
	}
	summary, err := f.reader.SharedMapSummary(dbaccount.As(t.Context(), stranger), stranger, map[string]string{"user_id": f.user})
	if err != nil || summary != (model.SharedMapSummary{}) {
		t.Errorf("another account counts %+v: %v", summary, err)
	}
}

// Nothing in a zone is drawn and nothing outside is missing, whatever the
// tiles, the zones and the track look like.
func TestSharedMap_CutsOutZones(t *testing.T) {
	const crossing = "LINESTRING(12 42,12.01 42,12.02 42,12.03 42)"
	cases := []struct {
		name, track string
		zones       []string
		filters     map[string]string
		want        string // what remains without zones, if not the track
	}{
		{name: "no zone", track: crossing},
		// The edge of a tile lies at 12.0190.
		{name: "zone on the edge of a tile", track: crossing, zones: []string{zoneCircle("12.019", "300")}},
		{name: "overlapping zones", track: crossing, zones: []string{zoneCircle("12.012", "300"), zoneCircle("12.015", "300")}},
		{name: "jump across a zone", track: "LINESTRING(12 42,12.005 42,12.02 42,12.025 42)", zones: []string{zoneCircle("12.0125", "300")}},
		{
			name: "jump across a zone that is not drawn", track: "LINESTRING(12 42,12.005 42,12.02 42,12.025 42)", zones: []string{zoneCircle("12.005", "100")},
			filters: map[string]string{"teleport_threshold_m": "500"}, want: "MULTILINESTRING((12 42,12.005 42),(12.02 42,12.025 42))",
		},
		{name: "track on the edge of a zone", track: crossing, zones: []string{"ST_MakeEnvelope(12.01, 42, 12.02, 42.01, 4326)"}},
		{
			name:  "laps through a zone",
			track: "LINESTRING(12 42,12.02 42,12.02 42.01,12 42.01,12 42,12.02 42,12.02 42.01,12 42.01,12 42,12.02 42.01)",
			zones: []string{zoneCircle("12.01", "400")},
		},
		{
			name: "zone with long edges", track: "LINESTRING(12 41.99,12 42.02,12.01 42.02,12.01 41.99)",
			zones: []string{"ST_GeomFromText('POLYGON((10 41,14 43,14 41,10 41))', 4326)"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newPassageSourceFixture(t)
			f.track("running", tc.track, nil, checkpointSecond(0))
			f.exec("UPDATE activities SET visibility='public' WHERE user_id=$1", f.user)
			for _, zone := range tc.zones {
				f.zone(zone)
			}
			want := tc.want
			if want == "" {
				want = tc.track
			}
			for _, zoom := range []maptile.Zoom{11, 14, 16} {
				lines := orb.MultiLineString{}
				low, high := maptile.At(orb.Point{11.99, 42.03}, zoom), maptile.At(orb.Point{12.04, 41.98}, zoom)
				for x := low.X; x <= high.X; x++ {
					for y := low.Y; y <= high.Y; y++ {
						for _, feature := range f.sharedTile(maptile.New(x, y, zoom), tc.filters).Features {
							switch g := feature.Geometry.(type) {
							case orb.LineString:
								lines = append(lines, g)
							case orb.MultiLineString:
								lines = append(lines, g...)
							default:
								t.Fatalf("drew a %T", g)
							}
						}
					}
				}
				// The grid of the tile, and a line simplified for its zoom.
				grid := 360 / math.Exp2(float64(zoom)) / 8192
				var inside, missing, added float64
				if err := f.db.Pool.QueryRow(t.Context(), `
WITH zones AS (SELECT COALESCE(skadia_privacy_zones_geom($1), 'SRID=4326;POLYGON EMPTY') z), s AS (
 SELECT ST_GeomFromText($2,4326) line, ST_GeomFromText($3,4326) want, z FROM zones
)
SELECT ST_Length(ST_Intersection(line, ST_Buffer(z, -$4::float8))),
       ST_Length(ST_Difference(ST_Difference(want, ST_Buffer(z, $4::float8)), ST_Buffer(line, $5::float8))),
       ST_Length(ST_Difference(line, ST_Buffer(want, $5::float8)))
FROM s`, f.user, wkt.MarshalString(lines), want, 1.5*grid, 6*grid).Scan(&inside, &missing, &added); err != nil {
					t.Fatal(err)
				}
				if inside > 0 || missing > 0 || added > 0 {
					t.Errorf("zoom %d: %v degrees inside a zone, %v missing outside, %v not of the track", zoom, inside, missing, added)
				}
			}
		})
	}
}
