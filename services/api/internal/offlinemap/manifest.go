// Package offlinemap serves the offline basemap from archives published per
// z6 cell plus one world overview.
package offlinemap

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// Querier is implemented by *pgxpool.Pool and pgx.Tx.
type Querier interface {
	Exec(ctx context.Context, sql string, arguments ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

const (
	// CellZoom is the zoom of the tiles that partition the map into cells.
	CellZoom = 6
	// CellsPerAxis is the number of cells along x and y (2^CellZoom).
	CellsPerAxis = 1 << CellZoom
	// OverviewID is the geo_offline_cells.cell value of the overview.
	OverviewID = "overview"
	cellsDir   = "cells"
	// MaxTileZoom is the highest zoom an archive holds.
	MaxTileZoom = 15
	// ManifestCheckInterval is how often a ManifestLoader asks for the
	// manifest revision at most.
	ManifestCheckInterval = 10 * time.Second

	manifestLoadTimeout = 10 * time.Second
)

var (
	// ErrInvalidCellID is returned for a cell id that is not "6/<x>/<y>"
	// in canonical decimal form with 0 <= x, y < CellsPerAxis.
	ErrInvalidCellID = errors.New("offlinemap: invalid cell id")
	// ErrInvalidKey is returned for a key that is not a canonical archive
	// key.
	ErrInvalidKey = errors.New("offlinemap: invalid key")
	// ErrNoState is returned when geo_offline_state has no row.
	ErrNoState = errors.New("offlinemap: geo_offline_state has no row")
)

// CellID is a z6 tile, the unit the map is partitioned into.
type CellID struct{ X, Y uint32 }

// String returns the cell id as stored in geo_offline_cells.cell: "6/<x>/<y>".
func (c CellID) String() string {
	return "6/" + strconv.FormatUint(uint64(c.X), 10) + "/" + strconv.FormatUint(uint64(c.Y), 10)
}

// Valid reports whether c lies on the z6 grid.
func (c CellID) Valid() bool { return c.X < CellsPerAxis && c.Y < CellsPerAxis }

// ParseCellID parses "6/<x>/<y>". Only the canonical form is accepted (no
// sign, no leading zeros, no spaces), so String(ParseCellID(s)) == s.
func ParseCellID(s string) (CellID, error) {
	rest, ok := strings.CutPrefix(s, "6/")
	if !ok {
		return CellID{}, fmt.Errorf("%w: %q", ErrInvalidCellID, s)
	}
	xs, ys, ok := strings.Cut(rest, "/")
	if !ok {
		return CellID{}, fmt.Errorf("%w: %q", ErrInvalidCellID, s)
	}
	x, okX := parseCanonicalUint(xs, CellsPerAxis-1)
	y, okY := parseCanonicalUint(ys, CellsPerAxis-1)
	if !okX || !okY {
		return CellID{}, fmt.Errorf("%w: %q", ErrInvalidCellID, s)
	}
	return CellID{X: uint32(x), Y: uint32(y)}, nil
}

// CellOfTile returns the cell a tile belongs to. Tiles of zoom 0-6 belong to
// the overview (ok = false); tiles of zoom 7 and above to the z6 tile above
// them. The caller checks z <= MaxTileZoom and x, y < 2^z.
func CellOfTile(z uint8, x, y uint32) (CellID, bool) {
	if z <= CellZoom {
		return CellID{}, false
	}
	shift := z - CellZoom
	return CellID{X: x >> shift, Y: y >> shift}, true
}

// Key is the immutable storage name of one published archive:
// "overview/<build>-<rev>.pmtiles" or "cells/6-<x>-<y>/<build>-<rev>.pmtiles".
// Stores build object names and paths from a parsed Key, never from stored
// text.
type Key struct {
	Overview bool   // the overview archive; Cell is unused
	Cell     CellID // the cell of a cell archive
	Build    string // upstream build id, YYYYMMDD
	Rev      int64  // manifest revision reserved for the publish
}

// String returns the key in canonical form. It is only meaningful for a key
// that Valid accepts.
func (k Key) String() string {
	var b strings.Builder
	b.Grow(40)
	if k.Overview {
		b.WriteString(OverviewID)
	} else {
		b.WriteString(cellsDir + "/6-")
		b.WriteString(strconv.FormatUint(uint64(k.Cell.X), 10))
		b.WriteByte('-')
		b.WriteString(strconv.FormatUint(uint64(k.Cell.Y), 10))
	}
	b.WriteByte('/')
	b.WriteString(k.Build)
	b.WriteByte('-')
	b.WriteString(strconv.FormatInt(k.Rev, 10))
	b.WriteString(".pmtiles")
	return b.String()
}

// CellName returns the geo_offline_cells.cell value the key belongs to.
func (k Key) CellName() string {
	if k.Overview {
		return OverviewID
	}
	return k.Cell.String()
}

// Valid reports whether the key's components form a canonical key.
func (k Key) Valid() bool {
	if !ValidBuild(k.Build) || k.Rev < 0 {
		return false
	}
	return k.Overview || k.Cell.Valid()
}

// ValidBuild reports whether s is an upstream build id: eight digits.
func ValidBuild(s string) bool {
	if len(s) != 8 {
		return false
	}
	for i := range len(s) {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// ParseKey parses a key in canonical form (the form String returns and the
// database's key check admits).
func ParseKey(s string) (Key, error) {
	invalid := func() (Key, error) { return Key{}, fmt.Errorf("%w: %q", ErrInvalidKey, s) }
	dir, file, ok := strings.Cut(s, "/")
	if !ok {
		return invalid()
	}
	var k Key
	if dir == OverviewID {
		k.Overview = true
	} else {
		// "cells/6-<x>-<y>/<file>": the cell is the second path segment.
		if dir != cellsDir {
			return invalid()
		}
		seg, rest, ok := strings.Cut(file, "/")
		if !ok {
			return invalid()
		}
		xy, ok := strings.CutPrefix(seg, "6-")
		if !ok {
			return invalid()
		}
		xs, ys, ok := strings.Cut(xy, "-")
		if !ok {
			return invalid()
		}
		x, okX := parseCanonicalUint(xs, CellsPerAxis-1)
		y, okY := parseCanonicalUint(ys, CellsPerAxis-1)
		if !okX || !okY {
			return invalid()
		}
		k.Cell = CellID{X: uint32(x), Y: uint32(y)}
		file = rest
	}
	name, ok := strings.CutSuffix(file, ".pmtiles")
	if !ok {
		return invalid()
	}
	build, revText, ok := strings.Cut(name, "-")
	if !ok || !ValidBuild(build) {
		return invalid()
	}
	rev, ok := parseCanonicalUint(revText, 1<<63-1)
	if !ok {
		return invalid()
	}
	k.Build = build
	k.Rev = int64(rev)
	return k, nil
}

// parseCanonicalUint parses a non-empty decimal without sign or leading zeros
// that is at most limit.
func parseCanonicalUint(s string, limit uint64) (uint64, bool) {
	if s == "" || len(s) > 1 && s[0] == '0' {
		return 0, false
	}
	for i := range len(s) {
		if s[i] < '0' || s[i] > '9' {
			return 0, false
		}
	}
	v, err := strconv.ParseUint(s, 10, 64)
	if err != nil || v > limit {
		return 0, false
	}
	return v, true
}

// Entry is one published archive of the manifest.
type Entry struct {
	Key       Key
	Build     string // build column of the row
	MaxZoom   uint8  // highest zoom the archive holds
	SizeBytes int64  // recorded archive size; 0 when not recorded
}

// Manifest is the set of published archives at one manifest revision. A
// Manifest is immutable once loaded; a ManifestLoader replaces it as a whole.
type Manifest struct {
	Rev      int64
	Overview *Entry // nil when no overview is published
	Cells    map[CellID]Entry
}

// Managed reports whether the manifest serves the map: an overview is
// published.
func (m *Manifest) Managed() bool { return m != nil && m.Overview != nil }

// Cell returns the published archive of cell c.
func (m *Manifest) Cell(c CellID) (Entry, bool) {
	if m == nil {
		return Entry{}, false
	}
	e, ok := m.Cells[c]
	return e, ok
}

// MaxZoom returns the highest zoom any published archive holds, at least
// CellZoom.
func (m *Manifest) MaxZoom() uint8 {
	maxZoom := uint8(CellZoom)
	if m == nil {
		return maxZoom
	}
	for _, e := range m.Cells {
		maxZoom = max(maxZoom, e.MaxZoom)
	}
	return maxZoom
}

// LoadManifestRev reads the current manifest revision.
func LoadManifestRev(ctx context.Context, q Querier) (int64, error) {
	var rev int64
	err := q.QueryRow(ctx, `SELECT manifest_rev FROM geo_offline_state`).Scan(&rev)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, ErrNoState
	}
	if err != nil {
		return 0, fmt.Errorf("offlinemap: read manifest revision: %w", err)
	}
	return rev, nil
}

// LoadManifest reads the manifest: the revision and every row with a key, in
// one statement and therefore one snapshot. Rows that fail validation (not
// possible past the schema's checks, but the path to the store is built
// from them) are skipped with a warning; their cells fall back to the
// overview.
func LoadManifest(ctx context.Context, q Querier) (*Manifest, error) {
	rows, err := q.Query(ctx, `
		SELECT s.manifest_rev, c.cell, c.key, c.build, c.max_zoom, c.size_bytes
		  FROM geo_offline_state s
		  LEFT JOIN geo_offline_cells c ON c.key IS NOT NULL`)
	if err != nil {
		return nil, fmt.Errorf("offlinemap: read manifest: %w", err)
	}
	defer rows.Close()

	var m *Manifest
	for rows.Next() {
		var (
			rev              int64
			cell, key, build *string
			maxZoom          *int16
			sizeBytes        *int64
		)
		if err := rows.Scan(&rev, &cell, &key, &build, &maxZoom, &sizeBytes); err != nil {
			return nil, fmt.Errorf("offlinemap: scan manifest: %w", err)
		}
		if m == nil {
			m = &Manifest{Rev: rev, Cells: make(map[CellID]Entry)}
		}
		if cell == nil {
			continue // state row without any published archive
		}
		if err := m.add(*cell, key, build, maxZoom, sizeBytes); err != nil {
			slog.Warn("offlinemap: skipping invalid manifest row", "cell", *cell, "error", err)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("offlinemap: read manifest: %w", err)
	}
	if m == nil {
		return nil, ErrNoState
	}
	return m, nil
}

func (m *Manifest) add(cell string, key, build *string, maxZoom *int16, sizeBytes *int64) error {
	if key == nil || build == nil || maxZoom == nil {
		return errors.New("key, build or max_zoom missing")
	}
	k, err := ParseKey(*key)
	if err != nil {
		return err
	}
	if k.CellName() != cell {
		return fmt.Errorf("key %q does not belong to the cell", *key)
	}
	if k.Build != *build {
		return fmt.Errorf("key %q does not carry the build %q of the row", *key, *build)
	}
	lo, hi := int16(CellZoom+1), int16(MaxTileZoom)
	if k.Overview {
		lo, hi = 0, CellZoom
	}
	if *maxZoom < lo || *maxZoom > hi {
		return fmt.Errorf("max_zoom %d outside %d-%d", *maxZoom, lo, hi)
	}
	e := Entry{Key: k, Build: *build, MaxZoom: uint8(*maxZoom)}
	if sizeBytes != nil {
		e.SizeBytes = *sizeBytes
	}
	if k.Overview {
		m.Overview = &e
	} else {
		m.Cells[k.Cell] = e
	}
	return nil
}

// ManifestLoader keeps the current manifest of one process. It asks the
// database for the manifest revision at most once per interval and reloads
// the rows only when the revision changed, so an unchanged manifest stays
// the same *Manifest. Concurrent callers share one check; while a check runs,
// callers that already have a manifest get it without waiting.
type ManifestLoader struct {
	interval time.Duration
	now      func() time.Time
	loadRev  func(context.Context) (int64, error)
	loadAll  func(context.Context) (*Manifest, error)
	onChange func(old, next *Manifest)

	mu        sync.Mutex
	cur       *Manifest
	lastErr   error     // result of the last check when it failed
	checkedAt time.Time // start of the last finished check
	inflight  *manifestCheck
}

type manifestCheck struct {
	startedAt time.Time
	done      chan struct{}
}

// ManifestLoaderOptions configures a ManifestLoader. Zero values take the
// defaults.
type ManifestLoaderOptions struct {
	Interval time.Duration    // default ManifestCheckInterval
	Now      func() time.Time // default time.Now
	// OnChange is called after a check replaced a loaded manifest with a
	// different one, before the callers waiting for that check go on.
	// Calls never overlap and follow the order of the changes.
	OnChange func(old, next *Manifest)
}

// NewManifestLoader returns a loader reading the manifest through q.
func NewManifestLoader(q Querier, opts ManifestLoaderOptions) *ManifestLoader {
	l := &ManifestLoader{
		interval: opts.Interval,
		now:      opts.Now,
		loadRev:  func(ctx context.Context) (int64, error) { return LoadManifestRev(ctx, q) },
		loadAll:  func(ctx context.Context) (*Manifest, error) { return LoadManifest(ctx, q) },
		onChange: opts.OnChange,
	}
	if l.interval <= 0 {
		l.interval = ManifestCheckInterval
	}
	if l.now == nil {
		l.now = time.Now
	}
	return l
}

// Get returns the current manifest. When the last check is older than the
// interval it checks the revision first. A failed check is not repeated
// before the interval has passed: Get then returns the previous manifest,
// or the error when there is none.
func (l *ManifestLoader) Get(ctx context.Context) (*Manifest, error) {
	return l.get(ctx, l.now().Add(-l.interval), true)
}

// Reload checks the revision now, for a caller that found a key of its
// manifest missing in the store. It returns the manifest of a check that
// started no earlier than the call, or that check's error.
func (l *ManifestLoader) Reload(ctx context.Context) (*Manifest, error) {
	return l.get(ctx, l.now(), false)
}

// get returns the result of a check that started at or after notBefore,
// starting one when needed. With allowStale a caller that has a manifest
// does not wait for a running check.
func (l *ManifestLoader) get(ctx context.Context, notBefore time.Time, allowStale bool) (*Manifest, error) {
	for {
		l.mu.Lock()
		if (l.cur != nil || l.lastErr != nil) && !l.checkedAt.Before(notBefore) {
			m, err := l.result(allowStale)
			l.mu.Unlock()
			return m, err
		}
		c := l.inflight
		switch {
		case c != nil && allowStale && l.cur != nil:
			m := l.cur
			l.mu.Unlock()
			return m, nil
		case c == nil || c.startedAt.Before(notBefore):
			if c == nil {
				c = &manifestCheck{startedAt: l.now(), done: make(chan struct{})}
				l.inflight = c
				go l.check(c, l.cur)
			}
			// else: a check that started too early runs; wait for it and
			// start a fresh one in the next round.
		}
		l.mu.Unlock()
		select {
		case <-c.done:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

// result returns the outcome of the last finished check. Called with mu held.
func (l *ManifestLoader) result(allowStale bool) (*Manifest, error) {
	if l.lastErr != nil && (l.cur == nil || !allowStale) {
		return nil, l.lastErr
	}
	return l.cur, nil
}

// check runs one revision check detached from any caller's context, so a
// cancelled request does not fail the waiters sharing it. Only one check
// runs at a time, so prev is the manifest the check replaces.
func (l *ManifestLoader) check(c *manifestCheck, prev *Manifest) {
	ctx, cancel := context.WithTimeout(context.Background(), manifestLoadTimeout)
	defer cancel()
	next, err := l.fetch(ctx, prev)

	l.mu.Lock()
	l.checkedAt = c.startedAt
	l.lastErr = err
	if err == nil {
		l.cur = next
	}
	changed := err == nil && prev != nil && next != prev && l.onChange != nil
	l.mu.Unlock()
	// The next check starts only once inflight is cleared, so the
	// notifications of successive changes cannot overlap.
	if changed {
		l.onChange(prev, next)
	}
	l.mu.Lock()
	l.inflight = nil
	l.mu.Unlock()
	close(c.done)
}

// current returns the manifest of the last successful check, nil before the
// first.
func (l *ManifestLoader) current() *Manifest {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.cur
}

// supersededKeys returns the keys of the archives old lists and next does
// not (a cell or overview that next drops or publishes under another key).
func supersededKeys(old, next *Manifest) []string {
	if old == nil {
		return nil
	}
	var out []string
	if old.Overview != nil && (next == nil || next.Overview == nil || next.Overview.Key != old.Overview.Key) {
		out = append(out, old.Overview.Key.String())
	}
	for c, e := range old.Cells {
		if n, ok := next.Cell(c); !ok || n.Key != e.Key {
			out = append(out, e.Key.String())
		}
	}
	return out
}

func (l *ManifestLoader) fetch(ctx context.Context, prev *Manifest) (*Manifest, error) {
	if prev != nil {
		rev, err := l.loadRev(ctx)
		if err != nil {
			return nil, err
		}
		if rev == prev.Rev {
			return prev, nil
		}
	}
	return l.loadAll(ctx)
}
