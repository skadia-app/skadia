package strava

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"slices"
	"strconv"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/activityedit"
	"github.com/skadia-app/skadia/services/api/internal/activityutil"
	"github.com/skadia-app/skadia/services/api/internal/importutil"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// edgeTolerance is how far the start and the end a row names can be from the
// first and last recorded point and still mean them. Services round, and a
// device can write its first point some seconds after the start.
const edgeTolerance = activityedit.ReportedEdgeTolerance

// exportRow is what a row of activities.csv says about its recording.
type exportRow struct {
	index   int // among the rows below the header
	id      int64
	title   string
	file    string
	start   time.Time     // zero if unreadable
	elapsed time.Duration // 0 if missing
}

func (r exportRow) end() time.Time { return r.start.Add(r.elapsed) }

// label returns a function that names the activity for the account. activityID
// is empty if it is not stored.
func (r exportRow) label(ctx context.Context, params ImportParams, activityID string) func() string {
	if r.title != "" || r.start.IsZero() {
		return func() string { return r.title }
	}
	return importutil.ActivityDay(ctx, params.DB, params.UserID, activityID, r.start)
}

// exportRecordings finds the rows that belong to the same recording. Several
// activities can come from one, and each can name a file of its own with the
// same content.
type exportRecordings struct {
	source ExportSource
	rows   []exportRow // by start, those without a readable one last
	dated  []exportRow // the rows with one
	byFile map[string][]int
	hashes map[string]string // decompressed content of the files read so far, "" if unreadable
}

func newExportRecordings(source ExportSource, rows [][]string, hdr map[string]int) *exportRecordings {
	r := &exportRecordings{source: source, byFile: map[string][]int{}, hashes: map[string]string{}}
	for i, cells := range rows {
		row := exportRow{index: i, title: hdrVal(cells, hdr, "Name der Aktivität"), file: hdrVal(cells, hdr, "Dateiname")}
		row.id, _ = strconv.ParseInt(hdrVal(cells, hdr, "Aktivitäts-ID"), 10, 64)
		if start, err := parseStravaDateTime(hdrVal(cells, hdr, "Aktivitätsdatum")); err == nil {
			row.start = start
		}
		if elapsed, ok := parseGermanInt(hdrVal(cells, hdr, "Verstrichene Zeit")); ok {
			row.elapsed = time.Duration(max(0, elapsed)) * time.Second
		}
		r.rows = append(r.rows, row)
	}
	slices.SortStableFunc(r.rows, func(a, b exportRow) int {
		switch {
		case a.start.IsZero() == b.start.IsZero():
			return a.start.Compare(b.start)
		case a.start.IsZero():
			return 1
		default:
			return -1
		}
	})
	r.dated = r.rows
	for i, row := range r.rows {
		r.byFile[row.file] = append(r.byFile[row.file], i)
		if row.start.IsZero() && len(r.dated) == len(r.rows) {
			r.dated = r.rows[:i]
		}
	}
	return r
}

// sharing returns all rows of the recording that row names, by start: those
// with the same file name, and those whose own file has the same content. For
// the second kind it reads only the files of the rows that begin while the
// recording ran. A row far off its recording is therefore not found by the
// others. hash and sessions are only known for a readable file.
func (r *exportRecordings) sharing(row exportRow, hash string, sessions ...*model.ActivityData) []exportRow {
	if row.file == "" {
		return []exportRow{row}
	}
	r.hashes[row.file] = hash
	shared := slices.Clone(r.byFile[row.file])
	if from, to := recordedRange(sessions); hash != "" && !from.IsZero() {
		compared := map[string]bool{row.file: true, "": true}
		first, _ := slices.BinarySearchFunc(r.dated, from.Add(-edgeTolerance), func(other exportRow, t time.Time) int { return other.start.Compare(t) })
		for _, other := range r.dated[first:] {
			if other.start.After(to.Add(edgeTolerance)) {
				break
			}
			if !compared[other.file] {
				compared[other.file] = true
				if r.hashOf(other.file) == hash {
					shared = append(shared, r.byFile[other.file]...)
				}
			}
		}
	}
	slices.Sort(shared)
	rows := make([]exportRow, len(shared))
	for i, at := range shared {
		rows[i] = r.rows[at]
	}
	return rows
}

func (r *exportRecordings) hashOf(file string) string {
	hash, known := r.hashes[file]
	if !known {
		if content, _, err := readStravaActivityFile(r.source, file); err == nil {
			hash = contentHash(content)
		}
		r.hashes[file] = hash
	}
	return hash
}

func contentHash(content []byte) string {
	hash := sha256.Sum256(content)
	return hex.EncodeToString(hash[:])
}

// recordedRange returns the time from the first to the last point of a file,
// or that of its sessions if they have no points.
func recordedRange(sessions []*model.ActivityData) (from, to time.Time) {
	for _, s := range sessions {
		start, end := activityutil.RecordingBounds(s.Streams)
		if start.IsZero() {
			start, end = s.StartedAt, s.EndedAt
		}
		if from.IsZero() || start.Before(from) {
			from = start
		}
		if end.After(to) {
			to = end
		}
	}
	return from, to
}
