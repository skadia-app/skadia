package geodata

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"google.golang.org/protobuf/encoding/protowire"

	"github.com/skadia-app/skadia/services/api/internal/osm"
)

// rawPBF returns a PBF file whose header block (stored raw) carries the
// replication fields, followed by bytes standing for data blocks.
func rawPBF(url string, seq int64, ts time.Time) []byte {
	var hb []byte
	hb = protowire.AppendTag(hb, 4, protowire.BytesType)
	hb = protowire.AppendString(hb, "OsmSchema-V0.6")
	hb = protowire.AppendTag(hb, 32, protowire.VarintType)
	hb = protowire.AppendVarint(hb, uint64(ts.Unix()))
	hb = protowire.AppendTag(hb, 33, protowire.VarintType)
	hb = protowire.AppendVarint(hb, uint64(seq))
	hb = protowire.AppendTag(hb, 34, protowire.BytesType)
	hb = protowire.AppendString(hb, url)
	var blob []byte
	blob = protowire.AppendTag(blob, 1, protowire.BytesType)
	blob = protowire.AppendBytes(blob, hb)
	var bh []byte
	bh = protowire.AppendTag(bh, 1, protowire.BytesType)
	bh = protowire.AppendString(bh, "OSMHeader")
	bh = protowire.AppendTag(bh, 3, protowire.VarintType)
	bh = protowire.AppendVarint(bh, uint64(len(blob)))
	out := binary.BigEndian.AppendUint32(nil, uint32(len(bh)))
	out = append(out, bh...)
	out = append(out, blob...)
	return append(out, bytes.Repeat([]byte{0xAB}, 2048)...)
}

// A complete source file whose row a killed run did not record is recorded
// from its header instead of being downloaded again.
func TestSteps_SourceFileOnDiskIsRecordedNotDownloaded(t *testing.T) {
	e := newStepEnv(t)
	h := e.h
	a := h.addArea("st-adopt", FeatureOSMData)
	ts := time.Date(2026, 11, 29, 20, 0, 0, 0, time.UTC)
	data := rawPBF("https://example.invalid/updates", 4100, ts)
	path := filepath.Join(e.dirs.OSM, "st-adopt-latest.osm.pbf")
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
	h.exec(`UPDATE geo_sources SET download_validator = 'v-old' WHERE id = 'st-adopt'`)

	res, err := e.run(StepSourceFetch, StepInput{Area: a, Work: Work{Rev: 1}})
	// Recorded from disk: neither a download nor a patch to learn from.
	if err != nil || res.NoWork || res.Stats.SourceBytes != int64(len(data)) || res.Stats.Fetch != "" {
		t.Fatalf("fetch: %+v %v", res, err)
	}
	if len(e.fetch.downloads) != 0 {
		t.Fatalf("downloaded again: %+v", e.fetch.downloads)
	}
	s := e.source("st-adopt")
	if s.State != SourcePresent || *s.SizeBytes != int64(len(data)) || *s.Sequence != 4100 || !s.SourceTimestamp.Equal(ts) ||
		*s.ReplicationURL != "https://example.invalid/updates" || s.DownloadValidator != nil {
		t.Fatalf("source %+v", s)
	}

	// A file that is not a PBF is downloaded again; so is any file when the
	// admin asked for a new download.
	b := h.addArea("st-adopt-bad", FeatureOSMData)
	e.writeFile("st-adopt-bad-latest.osm.pbf", 100)
	if _, err := e.run(StepSourceFetch, StepInput{Area: b, Work: Work{Rev: 1}}); err != nil || len(e.fetch.downloads) != 1 {
		t.Fatalf("unreadable file: %v, downloads %d", err, len(e.fetch.downloads))
	}
	h.exec(`UPDATE geo_sources SET state = 'known' WHERE id = 'st-adopt'`)
	if _, err := e.run(StepSourceFetch, StepInput{Area: a, Work: Work{Rev: 2, Ops: []Op{OpRedownload}}}); err != nil || len(e.fetch.downloads) != 2 {
		t.Fatalf("redownload: %v, downloads %d", err, len(e.fetch.downloads))
	}
}

// A source in the catalogue keeps the catalogue's updates URL when it is
// downloaded or recorded from disk; the header URL of the file (old path
// scheme) would otherwise replace it until the next run start.
func TestSteps_SourceRecordKeepsCatalogueUpdatesURL(t *testing.T) {
	const id = "liechtenstein"
	r, ok := osm.RegionByID(id)
	if !ok || r.UpdatesURL == "" || r.UpdatesURL == "https://example.invalid/updates" {
		t.Fatalf("catalogue entry %s: %+v", id, r)
	}
	e := newStepEnv(t)
	a := e.h.addArea(id, FeatureOSMData)

	// Download: the fake's header carries an allowed foreign URL.
	if _, err := e.run(StepSourceFetch, StepInput{Area: a, Work: Work{Rev: 1}}); err != nil {
		t.Fatalf("fetch: %v", err)
	}
	if s := e.source(id); s.ReplicationURL == nil || *s.ReplicationURL != r.UpdatesURL || *s.Sequence != 4200 {
		t.Fatalf("after download: %+v", s)
	}

	// Recorded from disk after a killed run.
	path := filepath.Join(e.dirs.OSM, id+"-latest.osm.pbf")
	if err := os.WriteFile(path, rawPBF("https://example.invalid/updates", 4300, time.Now().UTC()), 0o644); err != nil {
		t.Fatal(err)
	}
	e.h.exec(`UPDATE geo_sources SET state = 'known', replication_url = NULL WHERE id = $1`, id)
	if _, err := e.run(StepSourceFetch, StepInput{Area: a, Work: Work{Rev: 2}}); err != nil {
		t.Fatalf("record: %v", err)
	}
	if s := e.source(id); s.ReplicationURL == nil || *s.ReplicationURL != r.UpdatesURL || *s.Sequence != 4300 {
		t.Fatalf("after record: %+v", s)
	}
	if len(e.fetch.downloads) != 1 {
		t.Fatalf("downloads = %d", len(e.fetch.downloads))
	}

	// A source outside the catalogue keeps the header URL.
	b := e.h.addArea("st-header-url", FeatureOSMData)
	if _, err := e.run(StepSourceFetch, StepInput{Area: b, Work: Work{Rev: 1}}); err != nil {
		t.Fatalf("fetch outside catalogue: %v", err)
	}
	if s := e.source("st-header-url"); s.ReplicationURL == nil || *s.ReplicationURL != "https://example.invalid/updates" {
		t.Fatalf("outside catalogue: %+v", s)
	}
}

// An installed area whose source no longer exists upstream keeps its file
// and fails with source_gone when a patch or a download is due; without one
// there is nothing to do.
func TestSteps_SourceGoneKeepsTheFile(t *testing.T) {
	const id = "san-marino"
	if r, ok := osm.RegionByID(id); !ok || !r.SourceMissing {
		t.Fatalf("catalogue entry %s: %+v", id, r)
	}
	e := newStepEnv(t)
	a := e.h.addArea(id, FeatureOSMData)
	path := e.writeFile(id+"-latest.osm.pbf", 4096)
	e.h.exec(`UPDATE geo_sources SET state = 'present', size_bytes = 4096, sequence = 4200,
	          replication_url = 'https://example.invalid/updates' WHERE id = $1`, id)

	gone := func(err error) bool {
		se, ok := errors.AsType[*StepError](err)
		return ok && se.Code == CodeSourceGone && se.Params["area"] == id && se.Params["source"] == id && NeedsDecision(se.Code)
	}
	if res, err := e.run(StepSourceFetch, StepInput{Area: a, Work: Work{Rev: 1}}); err != nil || !res.NoWork {
		t.Fatalf("nothing due: %+v %v", res, err)
	}
	now := time.Now()
	if _, err := e.run(StepSourceFetch, StepInput{Area: a, Work: Work{Rev: 1, RefreshAt: &now}}); !gone(err) {
		t.Fatalf("refresh: %v", err)
	}
	if _, err := e.run(StepSourceFetch, StepInput{Area: a, Work: Work{Rev: 2, Ops: []Op{OpRedownload}}}); !gone(err) {
		t.Fatalf("redownload: %v", err)
	}
	if len(e.fetch.patches) != 0 || len(e.fetch.downloads) != 0 {
		t.Fatalf("fetched: patches %v downloads %d", e.fetch.patches, len(e.fetch.downloads))
	}
	if fileGone(t, path) {
		t.Fatal("source file removed")
	}
	if s := e.source(id); s.State != SourcePresent || *s.Sequence != 4200 {
		t.Fatalf("source changed: %+v", s)
	}
}

// A changed replication feed clears the stored sequence: the next refresh
// treats the file as too old (source_too_old, or a new download with
// redownload_if_too_old), and the clearing alone is no source change.
func TestSteps_FeedChangeNeedsANewDownload(t *testing.T) {
	const id = "liechtenstein"
	e := newStepEnv(t)
	a := e.h.addArea(id, FeatureOSMData)
	if _, err := e.run(StepSourceFetch, StepInput{Area: a, Work: Work{Rev: 1}}); err != nil {
		t.Fatal(err)
	}
	src := e.source(id)
	a.OSMGeneration = 1
	a.OSMImportedSources = map[string]ImportedSource{id: {Sequence: src.Sequence, SourceTimestamp: src.SourceTimestamp}}
	e.h.exec(`UPDATE geo_sources SET replication_url = 'https://example.invalid/old-updates' WHERE id = $1`, id)
	if n, err := RefreshSourceURLs(context.Background(), e.h.tx); err != nil || n != 1 {
		t.Fatalf("refresh URLs: %d %v", n, err)
	}
	src = e.source(id)
	if src.Sequence != nil || src.State != SourcePresent {
		t.Fatalf("after the feed change: %+v", src)
	}
	if sourcesChanged(a, []Source{src}) {
		t.Fatal("clearing the sequence counts as a source change")
	}

	now := time.Now()
	refresh := Work{Rev: 1, RefreshAt: &now}
	_, err := e.run(StepSourceFetch, StepInput{Area: a, Work: refresh})
	if se, ok := errors.AsType[*StepError](err); !ok || se.Code != CodeSourceTooOld {
		t.Fatalf("refresh after the feed change: %v", err)
	}
	if len(e.fetch.patches) != 0 || len(e.fetch.downloads) != 1 {
		t.Fatalf("patches %v downloads %d", e.fetch.patches, len(e.fetch.downloads))
	}
	refresh.Ops = []Op{OpRedownloadIfTooOld}
	if _, err := e.run(StepSourceFetch, StepInput{Area: a, Work: refresh}); err != nil || len(e.fetch.downloads) != 2 {
		t.Fatalf("redownload_if_too_old: %v, downloads %d", err, len(e.fetch.downloads))
	}
	if s := e.source(id); s.Sequence == nil || *s.Sequence != 4200 {
		t.Fatalf("after the download: %+v", s)
	}

	// The same feed, a server behind the stored sequence: the patch keeps
	// the file, nothing is downloaded.
	e.fetch.patchFn = func(_ context.Context, _, _ string, seq int) (osm.PatchResult, error) {
		return osm.PatchResult{Sequence: seq}, nil
	}
	refresh.Ops = nil
	if _, err := e.run(StepSourceFetch, StepInput{Area: a, Work: refresh}); err != nil || len(e.fetch.downloads) != 2 {
		t.Fatalf("server behind: %v, downloads %d", err, len(e.fetch.downloads))
	}
	if s := e.source(id); s.Sequence == nil || *s.Sequence != 4200 || s.SourceTimestamp == nil {
		t.Fatalf("after a patch with the server behind: %+v", s)
	}
}
