package importer

import (
	"errors"
	"slices"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/valuecheck"
)

// The stream write of the post-processing decides the elevation source of
// an activity whose decision is dem in its own transaction, so the stored
// altitude and the decision agree after every commit; on the synthetic hike
// and tile of dem_reimport_test.go.

// iwdReimport stores a different file over id as a re-import does before
// the post-processing (ReplaceActivity) and returns the parsed data with
// its recorded altitudes.
func (e *ivEnv) iwdReimport(id string, ref ivRef) (*model.ActivityData, []float64) {
	e.t.Helper()
	data := e.hikeData(ivStart, ref, ref.GPS, "iwd-"+uuid.NewString())
	recorded := make([]float64, len(data.Streams))
	for i := range data.Streams {
		recorded[i] = *data.Streams[i].AltitudeM
	}
	if err := ReplaceActivity(e.ctx, e.db, id, data); err != nil {
		e.t.Fatalf("ReplaceActivity: %v", err)
	}
	return data, recorded
}

// iwdState is what the consumers see of the elevation source.
type iwdState struct {
	FirstAltitude float64
	Reason        string
	StoredDEM     bool // StoredAltitudeIsDEMTx
	EffectiveDEM  bool // GetEffectiveStreams Sources.ElevationDEM
	Mirror        string
}

func (e *ivEnv) iwdState(id string) iwdState {
	e.t.Helper()
	isDEM, err := database.StoredAltitudeIsDEMTx(e.ctx, e.db.Pool, id)
	if err != nil {
		e.t.Fatalf("StoredAltitudeIsDEMTx: %v", err)
	}
	_, meta, err := e.db.GetEffectiveStreams(e.ctx, id)
	if err != nil {
		e.t.Fatalf("GetEffectiveStreams: %v", err)
	}
	return iwdState{
		FirstAltitude: e.irdAltitudes(id)[0],
		Reason:        e.irdReason(id),
		StoredDEM:     isDEM,
		EffectiveDEM:  meta.Sources.ElevationDEM,
		Mirror:        e.irdMirror(id),
	}
}

// iwdWantRecorded fails unless the recorded altitude is stored and every
// consumer treats it as recorded: the dem decision carries the
// dem_unavailable fallback and the file value applies.
func (e *ivEnv) iwdWantRecorded(id, what string, recorded []float64, ref ivRef) {
	e.t.Helper()
	alts := e.irdAltitudes(id)
	if len(alts) != len(recorded) {
		e.t.Fatalf("%s: %d rows, want %d", what, len(alts), len(recorded))
	}
	for i := range alts {
		if alts[i] != recorded[i] {
			e.t.Fatalf("%s: row %d altitude %.3f, want the recorded %.3f", what, i, alts[i], recorded[i])
		}
	}
	el, _ := e.row(id, valuecheck.MetricElevation)
	s := e.iwdState(id)
	if ivStr(el.Source) != "dem" || s.Reason != "dem_unavailable" || ivStr(el.Review) != "open" ||
		s.StoredDEM || s.EffectiveDEM || s.Mirror != "device" {
		e.t.Fatalf("%s: decision %s review %s state %+v, want dem with the open dem_unavailable fallback over recorded altitude",
			what, ivStr(el.Source), ivStr(el.Review), s)
	}
	if c := e.cols(id); !ivNear(c.GainM, ref.Gain, 1e-6) {
		e.t.Fatalf("%s: gain %v, want the file value %.3f", what, c.GainM, ref.Gain)
	}
}

// iwdWantModel fails unless model altitude is stored and every consumer
// treats it as model altitude.
func (e *ivEnv) iwdWantModel(id, what string, demElev float64) {
	e.t.Helper()
	el, _ := e.row(id, valuecheck.MetricElevation)
	s := e.iwdState(id)
	if s.FirstAltitude != demElev || ivStr(el.Source) != "dem" || s.Reason == "dem_unavailable" ||
		!s.StoredDEM || !s.EffectiveDEM || s.Mirror != "dem" {
		e.t.Fatalf("%s: decision %s state %+v, want dem over model altitude %.1f", what, ivStr(el.Source), s, demElev)
	}
	if c := e.cols(id); el.Applied == nil || !ivNear(c.GainM, *el.Applied, 1e-6) {
		e.t.Fatalf("%s: gain %v, want the dem candidate %v", what, c.GainM, el.Applied)
	}
}

// The post-processing stops right after its stream write (a crash, or a
// failing totals call): the committed decision already matches the stored
// altitude, in both directions, and a later re-evaluation keeps it.
func TestImportValueDecisions_StreamWriteDecidesElevationSource(t *testing.T) {
	e := newIVEnv(t)
	e.setSwitch(false)
	ref := ivReference(t, ivStart)
	id, _ := e.importNew(e.hikeData(ivStart, ref, ref.GPS, "iwd-a-"+uuid.NewString()), "")
	const demElev = 830.0

	remove := e.irdTile(demElev, 60)
	if _, _, err := e.db.ApplyDEMElevation(e.ctx, id, nil); err != nil {
		t.Fatalf("ApplyDEMElevation: %v", err)
	}
	e.iwdWantModel(id, "dem applied", demElev)

	// No coverage: the recorded altitude is stored together with the
	// fallback.
	remove()
	data, recorded := e.iwdReimport(id, ref)
	if err := e.svc.replaceParsedStreams(e.ctx, id, e.user, data, data.Streams); err != nil {
		t.Fatalf("replaceParsedStreams: %v", err)
	}
	e.iwdWantRecorded(id, "stream write without coverage, no totals call", recorded, ref)
	if _, err := e.db.ApplyActivityTotals(e.ctx, id, database.TotalsOptions{}); err != nil {
		t.Fatalf("re-evaluation: %v", err)
	}
	e.iwdWantRecorded(id, "after a re-evaluation", recorded, ref)
	// A dem request is not answered as already applied.
	res, err := e.db.RequestActivityValueDecision(e.ctx, id, e.user,
		database.UserDecision{Metric: valuecheck.MetricElevation, Source: valuecheck.SourceDEM}, database.ValueRequestOptions{})
	var unavailable *database.DEMUnavailableError
	if !res.Queued && !errors.As(err, &unavailable) {
		t.Fatalf("dem request: %+v, %v; want queued or the elevation model unavailable, not already applied", res, err)
	}

	// Coverage again: the model altitude is stored together with the
	// cleared fallback.
	e.irdTile(demElev, 60)
	data, _ = e.iwdReimport(id, ref)
	if err := e.svc.replaceParsedStreams(e.ctx, id, e.user, data, data.Streams); err != nil {
		t.Fatalf("replaceParsedStreams: %v", err)
	}
	e.iwdWantModel(id, "stream write with coverage, no totals call", demElev)
	if _, err := e.db.ApplyActivityTotals(e.ctx, id, database.TotalsOptions{}); err != nil {
		t.Fatalf("re-evaluation: %v", err)
	}
	e.iwdWantModel(id, "after a re-evaluation", demElev)
}

// Another stream write runs between the import's stream write and its
// totals call: the totals call reads the committed decision, not the state
// of its own earlier stream write.
func TestImportValueDecisions_TotalsCallAfterInterleavedStreamWrite(t *testing.T) {
	e := newIVEnv(t)
	e.setSwitch(false)
	ref := ivReference(t, ivStart)
	id, _ := e.importNew(e.hikeData(ivStart, ref, ref.GPS, "iwd-b-"+uuid.NewString()), "")
	const demElev = 830.0

	remove := e.irdTile(demElev, 60)
	if _, _, err := e.db.ApplyDEMElevation(e.ctx, id, nil); err != nil {
		t.Fatalf("ApplyDEMElevation: %v", err)
	}
	remove()

	// Model re-applied in between: the import's stream write finds no
	// coverage.
	{
		data, _ := e.iwdReimport(id, ref)
		if err := e.svc.replaceParsedStreams(e.ctx, id, e.user, data, data.Streams); err != nil {
			t.Fatalf("replaceParsedStreams: %v", err)
		}
		// A reprocess with coverage rewrites the stream before the
		// import's totals call.
		remove = e.irdTile(demElev, 60)
		other := e.hikeData(ivStart, ref, ref.GPS, "iwd-"+uuid.NewString())
		if err := e.svc.replaceParsedStreams(e.ctx, id, e.user, other, other.Streams); err != nil {
			t.Fatalf("interleaved stream write: %v", err)
		}
		if err := e.svc.applyImportedTotals(e.ctx, id, data, database.RecordingWrite{}); err != nil {
			t.Fatalf("applyImportedTotals: %v", err)
		}
		e.iwdWantModel(id, "after the import's totals call", demElev)
		// The switch-back recognises the model altitude: it restores the
		// recorded altitude from the original (none here) instead of
		// applying the file value over model altitude at once.
		res, err := e.db.RequestActivityValueDecision(e.ctx, id, e.user,
			database.UserDecision{Metric: valuecheck.MetricElevation, Source: valuecheck.SourceFile}, database.ValueRequestOptions{})
		if !res.Queued && !errors.Is(err, database.ErrRecordedAltitudeUnrestorable) {
			t.Fatalf("switch-back: %+v, %v; want queued or unrestorable, not applied at once", res, err)
		}
		e.iwdWantModel(id, "after the refused switch-back", demElev)
	}

	// Coverage lost in between: the import's stream write applies the
	// model.
	{
		data, _ := e.iwdReimport(id, ref)
		if err := e.svc.replaceParsedStreams(e.ctx, id, e.user, data, data.Streams); err != nil {
			t.Fatalf("replaceParsedStreams: %v", err)
		}
		e.iwdWantModel(id, "after the import's stream write", demElev)
		// A reprocess without coverage stores the recorded altitude before
		// the import's totals call.
		remove()
		other := e.hikeData(ivStart, ref, ref.GPS, "iwd-"+uuid.NewString())
		recorded := make([]float64, len(other.Streams))
		for i := range other.Streams {
			recorded[i] = *other.Streams[i].AltitudeM
		}
		if err := e.svc.replaceParsedStreams(e.ctx, id, e.user, other, other.Streams); err != nil {
			t.Fatalf("interleaved stream write: %v", err)
		}
		if err := e.svc.applyImportedTotals(e.ctx, id, data, database.RecordingWrite{}); err != nil {
			t.Fatalf("applyImportedTotals: %v", err)
		}
		e.iwdWantRecorded(id, "after the import's totals call", recorded, ref)
	}
}

// A failing totals call after the elevation model was applied to the parsed
// stream does not fail the stream write: the stream is stored again with
// its recorded altitude and the dem_unavailable fallback. When that totals
// call fails too, the write fails and the committed state stays.
func TestImportValueDecisions_DEMTotalsFailureStoresRecordedAltitude(t *testing.T) {
	e := newIVEnv(t)
	e.setSwitch(false)
	ref := ivReference(t, ivStart)
	id, _ := e.importNew(e.hikeData(ivStart, ref, ref.GPS, "iwd-c-"+uuid.NewString()), "")
	const demElev = 830.0

	e.irdTile(demElev, 60)
	if _, _, err := e.db.ApplyDEMElevation(e.ctx, id, nil); err != nil {
		t.Fatalf("ApplyDEMElevation: %v", err)
	}
	e.iwdWantModel(id, "dem applied", demElev)

	t.Cleanup(func() { replaceStreamsTotalsFault = nil })
	replaceStreamsTotalsFault = func(st database.DEMStreamState) error {
		if st != database.DEMStreamApplied {
			t.Fatalf("deadlock triggered elevation fallback: %v", st)
		}
		return &pgconn.PgError{Code: "40P01"}
	}
	blocked, _ := e.iwdReimport(id, ref)
	if err := e.svc.replaceParsedStreams(e.ctx, id, e.user, blocked, blocked.Streams); !database.IsDeadlock(err) {
		t.Fatalf("expected deadlock after retries: %v", err)
	}
	e.iwdWantModel(id, "after exhausted retries", demElev)
	var calls []database.DEMStreamState
	fail := map[database.DEMStreamState]bool{database.DEMStreamApplied: true}
	replaceStreamsTotalsFault = func(st database.DEMStreamState) error {
		calls = append(calls, st)
		if fail[st] {
			return errors.New("injected totals failure")
		}
		return nil
	}
	data, recorded := e.iwdReimport(id, ref)
	if err := e.svc.replaceParsedStreams(e.ctx, id, e.user, data, data.Streams); err != nil {
		t.Fatalf("replaceParsedStreams: %v", err)
	}
	if want := []database.DEMStreamState{database.DEMStreamApplied, database.DEMStreamUncorrected}; !slices.Equal(calls, want) {
		t.Fatalf("totals calls %v, want %v", calls, want)
	}
	e.iwdWantRecorded(id, "after the failing totals call", recorded, ref)

	// Both totals calls fail: the write fails and nothing of it commits.
	calls = nil
	fail[database.DEMStreamUncorrected] = true
	data, _ = e.iwdReimport(id, ref)
	revBefore := e.iwdStreamsRev(id)
	if err := e.svc.replaceParsedStreams(e.ctx, id, e.user, data, data.Streams); err == nil {
		t.Fatal("replaceParsedStreams succeeded although every totals call failed")
	}
	if want := []database.DEMStreamState{database.DEMStreamApplied, database.DEMStreamUncorrected}; !slices.Equal(calls, want) {
		t.Fatalf("totals calls %v, want %v", calls, want)
	}
	if rev := e.iwdStreamsRev(id); rev != revBefore {
		t.Fatalf("streams_rev %d after the failed write, want %d", rev, revBefore)
	}
	if s := e.iwdState(id); s.Reason != "dem_unavailable" || s.StoredDEM || s.EffectiveDEM {
		t.Fatalf("state after the failed write %+v, want the recorded altitude with the fallback", s)
	}
}

func (e *ivEnv) iwdStreamsRev(id string) int64 {
	e.t.Helper()
	var rev int64
	if err := e.db.Pool.QueryRow(e.ctx, `SELECT streams_rev FROM activities WHERE id = $1`, id).Scan(&rev); err != nil {
		e.t.Fatalf("read streams_rev: %v", err)
	}
	return rev
}
