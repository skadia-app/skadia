package geodata

import (
	"bytes"
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"
	"time"

	"google.golang.org/protobuf/encoding/protowire"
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
