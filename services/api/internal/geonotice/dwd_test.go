package geonotice

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/paulmach/orb"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
	"github.com/skadia-app/skadia/services/api/internal/httpfetch"
	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

const sampleAlert = `<alert xmlns="urn:oasis:names:tc:emergency:cap:1.2">
<identifier>test-one</identifier><status>Actual</status><sent>2026-10-25T02:00:00+02:00</sent>
<msgType>Update</msgType><scope>Public</scope><info><language>de-DE</language>
<event>Wind</event><severity>Moderate</severity><urgency>Future</urgency>
<effective>2026-10-25T02:00:00+02:00</effective>
<onset>2026-10-25T02:15:00+02:00</onset><expires>2026-10-25T02:15:00+01:00</expires>
<eventCode><valueName>PROFILE_VERSION</valueName><value>2.1.14</value></eventCode>
<eventCode><valueName>LICENSE</valueName><value>credit</value></eventCode>
<eventCode><valueName>II</valueName><value>51</value></eventCode>
<headline>Synthetic</headline><description>&lt;b&gt; text &amp; more</description>
<area><polygon>41,10 41,12 43,12 43,10 41,10 </polygon>
<geocode><valueName>EXCLUDE_POLYGON</valueName><value>41.5,10.5 42,11 42,10.5 41.5,10.5</value></geocode>
<altitude>1312.33596</altitude><ceiling>9842.5197</ceiling></area></info></alert>`

func capArchive(t *testing.T, alerts ...string) []byte {
	t.Helper()
	var b bytes.Buffer
	w := zip.NewWriter(&b)
	for i, a := range alerts {
		f, err := w.Create(fmt.Sprintf("%d.xml", i))
		if err != nil {
			t.Fatal(err)
		}
		if _, err = f.Write([]byte(a)); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}
func exampleFeed() dwdFeed {
	terms := termsOf("weather_dwd")
	terms.Credit = "credit"
	return dwdFeed{terms: terms}
}
func TestDWDStock(t *testing.T) {
	f := exampleFeed()
	var snap Snapshot
	water := strings.ReplaceAll(sampleAlert, "test-one", "water")
	water = water[:strings.Index(water, "<area>")] + `<area><geocode><valueName>WARNCELLID</valueName><value>200000001</value></geocode></area></info></alert>`
	water = strings.ReplaceAll(strings.ReplaceAll(water, ">51<", ">11<"), "<expires>2026-10-25T02:15:00+01:00</expires>", "")
	if err := f.decode(t.Context(), capArchive(t, sampleAlert, water), &snap); err != nil {
		t.Fatal(err)
	}
	if len(snap.Entries) != 1 || snap.Unmapped != 1 {
		t.Fatal(snap)
	}
	n := snap.Entries[0].Notice
	p := n.Areas[0].Geometry.(orb.Polygon)
	if len(p) != 2 || p[0][0] != (orb.Point{10, 41}) || n.Areas[0].Elevation.Above != 400 || n.Areas[0].Elevation.Below != 0 || n.Until.Sub(n.From) != time.Hour || !n.Weather.Advance || n.level() != 2 || n.Weather.Description != "<b> text & more" {
		t.Fatalf("CAP conversion: %+v", n)
	}
	for _, a := range []string{strings.ReplaceAll(water, ">11<", ">51<"), strings.ReplaceAll(water, "200000001", "100000001"), strings.ReplaceAll(sampleAlert, "Update", "Cancel"), strings.ReplaceAll(sampleAlert, "Moderate", "Unknown"), strings.ReplaceAll(sampleAlert, "credit", "other"), strings.ReplaceAll(sampleAlert, "41,10 ", "bad "), sampleAlert + "<x/>"} {
		if f.decode(t.Context(), capArchive(t, a), &Snapshot{}) == nil {
			t.Errorf("accepted %s", a)
		}
	}
	if f.decode(t.Context(), capArchive(t, sampleAlert, sampleAlert), &Snapshot{}) == nil || f.decode(t.Context(), nil, &Snapshot{}) == nil || f.decode(t.Context(), capArchive(t), &Snapshot{}) != nil {
		t.Fatal("wrong stock validation")
	}
}

func TestDWDAmbiguities(t *testing.T) {
	f := exampleFeed()
	const second = "<polygon>41,12 41,13 43,13 43,12 41,12</polygon>"
	for from, to := range map[string]string{
		"test-one":                  "   ",
		"<identifier>":              "<identifier>other</identifier><identifier>",
		"<onset>":                   "<onset>2026-10-25T02:10:00+02:00</onset><onset>",
		"<severity>":                "<severity>Severe</severity><severity>",
		"<expires>":                 `<expires xmlns="other">`,
		"</expires>":                "</expires><expires>2026-10-25T03:00:00+01:00</expires>",
		"</altitude>":               "</altitude><altitude>0</altitude>",
		"<value>credit":             "<value>other</value><value>credit",
		"<geocode>":                 second + "<geocode>",
		"2.1.14":                    "2.2.0",
		"Synthetic":                 " ",
		"&lt;b&gt; text &amp; more": "",
	} {
		alert := strings.Replace(sampleAlert, from, to, 1)
		if err := f.decode(t.Context(), capArchive(t, alert), &Snapshot{}); err == nil {
			t.Errorf("accepted change to %q", from)
		}
	}
	multi := sampleAlert[:strings.Index(sampleAlert, "<geocode>")] + second + sampleAlert[strings.Index(sampleAlert, "<altitude>"):]
	var snap Snapshot
	if err := f.decode(t.Context(), capArchive(t, multi), &snap); err != nil {
		t.Fatal(err)
	}
	areas := snap.Entries[0].Notice.Areas
	if len(areas) != 2 || areas[1].Elevation.Above != 400 || len(areas[0].Geometry.(orb.Polygon)) != 1 {
		t.Fatal(areas)
	}
}

type testSnapshot func(string) (Snapshot, error)

func (f testSnapshot) Fetch(_ context.Context, tag string) (Snapshot, error) { return f(tag) }

func TestWeatherSnapshot(t *testing.T) {
	pool, _, owner := strict.OpenPrepared(t, installation, dbaccount.Strict)
	ctx := t.Context()
	s := WeatherWarnings()[0]
	user := dbaccount.As(ctx, "11111111-1111-4111-8111-111111111111")
	admin := dbaccount.System(ctx, dbaccount.Admin)
	maps := dbaccount.System(ctx, dbaccount.Maps)
	r := Reader{DB: pool, Sources: []Source{s}}
	sql := func(q string) {
		t.Helper()
		if _, err := owner.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	allow := func() { sql("UPDATE geo_notice_sources SET next_request_at=NULL") }
	set := func(on bool) {
		t.Helper()
		if err := r.SetWeatherEnabled(admin, s.Key, on); err != nil {
			t.Fatal(err)
		}
	}
	status := func(want string) string {
		t.Helper()
		st, err := r.WeatherStatus(user)
		if err != nil {
			t.Fatal(err)
		}
		if st.Sources[0].State != want {
			t.Fatalf("want %s, got %+v", want, st)
		}
		return st.TileState
	}
	now := time.Now().UTC().Truncate(time.Second)
	snap := Snapshot{Produced: now, Tag: "tag"}
	if err := exampleFeed().decode(ctx, capArchive(t, sampleAlert), &snap); err != nil {
		t.Fatal(err)
	}
	n := snap.Entries[0].Notice
	n.From = now.Add(time.Hour)
	n.Until = now.Add(2 * time.Hour)
	calls := 0
	var fetchErr error
	var before func()
	var asked string
	s.Snapshot = testSnapshot(func(tag string) (Snapshot, error) {
		calls++
		asked = tag
		if before != nil {
			before()
		}
		return snap, fetchErr
	})
	run := func() {
		t.Helper()
		if err := s.Run(maps, pool, now, false, nil); err != nil {
			t.Fatal(err)
		}
	}
	status("loading")
	before = func() { before = nil; run() }
	run()
	run()
	if calls != 1 {
		t.Fatal("concurrent or repeated fetch")
	}
	state := status("ready")
	data, err := r.WeatherTile(user, state, 0, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if layers := layersOf(t, data); len(layers["shapes"]) != 1 || len(layers["symbols"]) != 1 {
		t.Fatal(layers)
	}
	for p, want := range map[orb.Point]int{{10, 41}: 1, {11, 42.5}: 1, {10.6, 41.9}: 0} {
		got, err := r.WeatherAt(user, state, p)
		if err != nil || len(got) != want {
			t.Fatalf("point %v: %v %v", p, got, err)
		}
	}
	// Use a single database time even when the end falls between the
	// transaction start and the status read.
	if err := pgx.BeginFunc(user, pool, func(tx pgx.Tx) error {
		got, err := r.weatherDetails(user, tx, orb.Point{10, 41}, n.Until)
		if len(got) != 0 {
			t.Errorf("returned expired warning: %v", got)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	allow()
	snap.Unchanged = true
	run()
	if asked != "tag" || status("ready") != state {
		t.Fatal("304 changed content")
	}
	allow()
	s.Blocked = true
	r.Sources[0].Blocked = true
	status("license")
	prior := calls
	run()
	if calls != prior {
		t.Fatal("requested a blocked source")
	}
	s.Blocked = false
	r.Sources[0].Blocked = false
	sql("UPDATE geo_notice_sources SET signal='superseded'")
	status("license")
	snap.Unchanged = false
	run()
	if asked != "" {
		t.Fatal("conditional after terms change")
	}
	yesterday := now.Add(-24 * time.Hour)
	if _, err := owner.Exec(ctx, `UPDATE geo_notice_sources SET signal=$1,loaded_from=$2,next_request_at=NULL`, snapshotSignal(yesterday), yesterday); err != nil {
		t.Fatal(err)
	}
	sql("UPDATE geo_notice_switches SET changed_at=clock_timestamp()-interval '2 days'")
	status("ready")
	run()
	if asked != "" {
		t.Fatal("missed daily full request")
	}
	allow()
	fetchErr = errLicense
	if s.Run(maps, pool, now, false, nil) == nil {
		t.Fatal("ignored license")
	}
	status("license")
	if _, err := r.WeatherAt(user, state, orb.Point{10, 41}); !errors.Is(err, ErrWeatherChanged) {
		t.Fatal(err)
	}
	allow()
	snap.Unchanged = false
	fetchErr = nil
	run()
	if asked != "" {
		t.Fatal("conditional recovery")
	}
	// Replacement, partial lifting and overlapping notices have no history
	// in the upstream stock. A failed geometry check must not commit a subset.
	original := snap.Entries[0]
	replacement := original
	replacement.ID = "new"
	snap.Entries = []Entry{original, replacement}
	allow()
	run()
	paired := status("ready")
	if hits, err := r.WeatherAt(user, paired, orb.Point{10, 41}); err != nil || len(hits) != 2 {
		t.Fatalf("overlap: %v %v", hits, err)
	}
	snap.Entries = []Entry{replacement}
	shape := n.Areas[0].Geometry
	n.Areas[0].Geometry = orb.Polygon{{{10, 41}, {12, 43}, {12, 41}, {10, 43}, {10, 41}}}
	allow()
	if s.Run(maps, pool, now, false, nil) == nil {
		t.Fatal("accepted a self-intersection")
	}
	status("failed")
	var count int
	if err := owner.QueryRow(ctx, "SELECT count(*) FROM geo_notices WHERE kind='weather'").Scan(&count); err != nil || count != 2 {
		t.Fatalf("partial replacement: %d %v", count, err)
	}
	n.Areas[0].Geometry = orb.Polygon{{{10, 41}, {11, 41}, {11, 42}, {10, 41}}}
	allow()
	run()
	if hits, err := r.WeatherAt(user, status("ready"), orb.Point{11, 42.5}); err != nil || len(hits) != 0 {
		t.Fatalf("partial cancellation: %v %v", hits, err)
	}
	n.Areas[0].Geometry = shape
	n.Areas = append(n.Areas, Area{Geometry: orb.Polygon{{{12, 41}, {13, 41}, {13, 43}, {12, 43}, {12, 41}}}, Elevation: &Elevation{Above: 700}})
	allow()
	run()
	if hits, err := r.WeatherAt(user, status("ready"), orb.Point{12, 42}); err != nil || len(hits) != 1 || len(hits[0].Elevations) != 2 {
		t.Fatalf("shared boundary: %v %v", hits, err)
	}
	set(false)
	allow()
	prior = calls
	run()
	if err := s.Run(maps, pool, now, true, nil); err != nil || calls != prior {
		t.Fatalf("disabled source fetched after admission: calls=%d, want %d, err=%v", calls, prior, err)
	}
	status("disabled")
	set(true)
	status("loading")
	before = func() { set(false); set(true) }
	snap.RetryAfter = 15 * time.Minute
	fetchErr = errors.New("rate limited")
	run()
	status("loading")
	var delayed bool
	if err := owner.QueryRow(ctx, `SELECT next_request_at>clock_timestamp()+interval '14 minutes' FROM geo_notice_sources WHERE key='weather_dwd'`).Scan(&delayed); err != nil || !delayed {
		t.Fatalf("lost hold-off: %v", err)
	}
	snap.RetryAfter = 0
	fetchErr = nil
	before = nil
	allow()
	run()
	if asked != "" {
		t.Fatal("conditional after switch")
	}
	status("ready")
	sql("UPDATE geo_notice_sources SET reserved_at=clock_timestamp()-interval '61 seconds', loaded_from=clock_timestamp()-interval '70 seconds'; UPDATE geo_notice_switches SET changed_at=clock_timestamp()-interval '2 minutes'")
	status("interrupted")
	allow()
	snap.Entries = nil
	run()
	if status("ready") == state || asked != "" {
		t.Fatal("empty stock failed to replace")
	}
	sql("UPDATE geo_notice_sources SET last_success_at=clock_timestamp()-interval '8 minutes'")
	status("stale")
}

func TestWeatherReservationTakeover(t *testing.T) {
	pool, _, owner := strict.OpenPrepared(t, installation, dbaccount.Strict)
	ctx := t.Context()
	maps := dbaccount.System(ctx, dbaccount.Maps)
	user := dbaccount.As(ctx, "11111111-1111-4111-8111-111111111111")
	s := WeatherWarnings()[0]
	r := Reader{DB: pool, Sources: []Source{s}}
	type attempt struct {
		r   reservation
		err error
	}
	ready, start, done := make(chan struct{}, 2), make(chan struct{}), make(chan attempt, 2)
	for range 2 {
		go func() {
			var a attempt
			tx, err := pool.Begin(maps)
			ready <- struct{}{}
			<-start
			if err == nil {
				if err = s.reserveSnapshot(maps, tx, false, &a.r); err != nil {
					_ = tx.Rollback(maps)
				} else {
					err = tx.Commit(maps)
				}
			}
			a.err = err
			done <- a
		}()
	}
	<-ready
	<-ready
	close(start)
	a, b := <-done, <-done
	if a.err != nil || b.err != nil || a.r.start.IsZero() == b.r.start.IsZero() {
		t.Fatalf("concurrent reservations: %+v %+v", a, b)
	}
	if a.r.start.IsZero() {
		a = b
	}
	if _, err := owner.Exec(ctx, `UPDATE geo_notice_switches SET changed_at=clock_timestamp()-interval '6 minutes';
		UPDATE geo_notice_sources SET reserved_at=clock_timestamp()-interval '4 minutes',next_request_at=NULL`); err != nil {
		t.Fatal(err)
	}
	var takeover reservation
	if err := pgx.BeginFunc(maps, pool, func(tx pgx.Tx) error { return s.reserveSnapshot(maps, tx, false, &takeover) }); err != nil || takeover.start.IsZero() || takeover.tag != "" {
		t.Fatalf("takeover: %+v %v", takeover, err)
	}
	if err := s.finishSnapshot(maps, pool, a.r, Snapshot{Produced: a.r.start}, stock{}, nil); err != nil {
		t.Fatal(err)
	}
	if st, err := r.WeatherStatus(user); err != nil || st.Sources[0].State != "interrupted" || st.Sources[0].LastSuccess != nil {
		t.Fatalf("late completion: %+v %v", st, err)
	}
	if err := s.finishSnapshot(maps, pool, takeover, Snapshot{RetryAfter: 15 * time.Minute}, stock{}, errors.New("rate limited")); err == nil {
		t.Fatal("missing failure")
	}
	s.Snapshot = testSnapshot(func(string) (Snapshot, error) { t.Fatal("requested during hold-off"); return Snapshot{}, nil })
	err := s.Run(maps, pool, time.Now(), true, nil)
	if skip, ok := errors.AsType[*tasks.SkippedError](err); !ok || !skip.PreserveFailures || skip.RetryAfter < 14*time.Minute {
		t.Fatalf("hold-off: %v", err)
	}
}

func TestDWDConditionalFetch(t *testing.T) {
	raw := capArchive(t, sampleAlert)
	now := time.Now().UTC().Truncate(time.Second)
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.Header.Get("User-Agent") != "Skadia" {
			t.Error("wrong request")
		}
		w.Header().Set("ETag", `"a"`)
		w.Header().Set("Last-Modified", now.Format(http.TimeFormat))
		switch r.Header.Get("If-None-Match") {
		case "":
			_, _ = w.Write(raw)
		case `"a"`:
			w.WriteHeader(http.StatusNotModified)
		default:
			w.Header().Set("Retry-After", "900")
			w.WriteHeader(http.StatusTooManyRequests)
		}
	}))
	defer server.Close()
	f := exampleFeed()
	f.terms.API = server.URL
	f.client = httpfetch.New(httpfetch.Options{AllowedHosts: []string{httpfetch.HostOf(server.URL)}, TLSConfig: &tls.Config{RootCAs: server.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs}})
	first, err := f.Fetch(t.Context(), "")
	if err != nil || len(first.Entries) != 1 || !first.Produced.Equal(now) {
		t.Fatalf("full load: %v %v", first, err)
	}
	second, err := f.Fetch(t.Context(), first.Tag)
	r := reservation{tag: first.Tag, produced: &first.Produced}
	if err != nil || !second.Unchanged || r.validate(second, now) != nil || r.validate(second, now.Add(maxProductionAge)) == nil {
		t.Fatalf("conditional: %v %v", second, err)
	}
	for _, bad := range []Snapshot{{Unchanged: true, Tag: "wrong"}, {Unchanged: true, Produced: now.Add(-time.Second)}} {
		if r.validate(bad, now) == nil {
			t.Fatalf("accepted conflicting 304: %+v", bad)
		}
	}
	limited, err := f.Fetch(t.Context(), `"other"`)
	if err == nil || limited.RetryAfter != 15*time.Minute {
		t.Fatal("missing hold-off")
	}
}

// The schedule can be paused independently of access to the data source.
// Exercise admission through the real scheduler without starting a worker.
func TestWeatherRunNow(t *testing.T) {
	pool, _, _ := strict.OpenPrepared(t, installation, dbaccount.Strict)
	admin := dbaccount.System(t.Context(), dbaccount.Admin)
	s := WeatherWarnings()[0]
	r := Reader{DB: pool, Sources: []Source{s}}
	def := s.Task(pool)
	cat := tasks.NewCatalog()
	cat.Register(def)
	e, err := tasks.New(pool, tasks.Config{Catalog: cat}, tasks.Hooks{})
	if err != nil {
		t.Fatal(err)
	}
	schedule, err := e.CreateSchedule(admin, tasks.CreateScheduleInput{TaskKey: def.Key, Timing: def.Builtin.Timing})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.PatchSchedule(admin, schedule.ID, tasks.PatchScheduleInput{Enabled: new(false)}); err != nil {
		t.Fatal(err)
	}
	checkPaused := func(pending bool) {
		t.Helper()
		got, err := e.GetSchedule(admin, schedule.ID)
		if err != nil || got.Enabled || got.NextRunAt != nil || got.RunNowPending != pending {
			t.Fatalf("want paused with pending=%v, got %+v, %v", pending, got, err)
		}
	}
	if err := r.SetWeatherEnabled(admin, s.Key, false); err != nil {
		t.Fatal(err)
	}
	_, err = e.AdminRunNow(admin, schedule.ID, "")
	if problem, ok := tasks.AsError(err); !ok || problem.Code != tasks.ErrCodeRunNowRefused {
		t.Fatalf("disabled weather source: %v", err)
	}
	checkPaused(false)

	if err := r.SetWeatherEnabled(admin, s.Key, true); err != nil {
		t.Fatal(err)
	}
	if result, err := e.AdminRunNow(admin, schedule.ID, ""); err != nil || result.Status != tasks.StatusRequested {
		t.Fatalf("manual request: %+v, %v", result, err)
	}
	checkPaused(true)
}
