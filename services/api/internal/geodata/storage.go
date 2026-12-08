package geodata

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"syscall"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

// FileSystem is one file system holding geodata volumes.
type FileSystem struct {
	Volumes    []string `json:"volumes"` // tasks volume names; tasks.DatabaseVolumeLabel when the database shares it
	FreeBytes  int64    `json:"free_bytes"`
	TotalBytes int64    `json:"total_bytes"`
	stat       tasks.FSStat
}

// StatFS is the default file system probe (statfs of the directory). Total
// bytes are derived from its counters (blocks × block size).
func StatFS(dir string) (tasks.FSStat, error) {
	fi, err := os.Stat(dir)
	if err != nil {
		return tasks.FSStat{}, err
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return tasks.FSStat{}, errors.New("no device information")
	}
	var fs syscall.Statfs_t
	if err := syscall.Statfs(dir, &fs); err != nil {
		return tasks.FSStat{}, err
	}
	//nolint:unconvert // field widths differ per platform
	return tasks.FSStat{
		Dev:  uint64(st.Dev),
		Free: int64(fs.Bavail) * int64(fs.Bsize),
		Counters: [6]uint64{uint64(fs.Blocks), uint64(fs.Bfree), uint64(fs.Bavail),
			uint64(fs.Files), uint64(fs.Ffree), uint64(fs.Bsize)},
	}, nil
}

// sameFileSystem mirrors the grouping of the tasks disk check: the same
// device, or identical non-zero statfs counters (subvolumes, bind mounts).
func sameFileSystem(a, b tasks.FSStat) bool {
	return a.Dev == b.Dev || (a.Counters != [6]uint64{} && a.Counters == b.Counters)
}

// nearestExistingDir walks up from dir to the nearest existing ancestor.
func nearestExistingDir(dir string) string {
	d := filepath.Clean(dir)
	for {
		if _, err := os.Stat(d); err == nil {
			return d
		}
		parent := filepath.Dir(d)
		if parent == d {
			return d
		}
		d = parent
	}
}

// Volumes describes where the geodata volumes live, for the storage summary
// and the file system totals of a plan.
type Volumes struct {
	Dirs Dirs
	// Probe identifies the file system of an existing directory; nil: StatFS.
	Probe tasks.FSProbe
	// Settings is read for tasks.database_on_data_volume; nil: the default.
	Settings tasks.SettingsSource
}

func (v Volumes) databaseOnDataVolume() bool {
	val := ""
	if v.Settings != nil {
		val = v.Settings.Get(tasks.SettingDatabaseOnDataVolume).Value
	}
	return val != "false"
}

// FileSystems groups the configured geodata volumes by file system, in the
// order of AllFeatures' volumes. The database joins the group of the osm
// volume when tasks.database_on_data_volume is true. Volumes whose directory
// cannot be probed are left out.
func (v Volumes) FileSystems() []FileSystem {
	probe := v.Probe
	if probe == nil {
		probe = StatFS
	}
	dirs := v.Dirs.Volumes()
	var out []FileSystem
	add := func(label string, st tasks.FSStat) {
		for i := range out {
			if sameFileSystem(out[i].stat, st) {
				if !slices.Contains(out[i].Volumes, label) {
					out[i].Volumes = append(out[i].Volumes, label)
				}
				return
			}
		}
		out = append(out, FileSystem{
			Volumes: []string{label}, FreeBytes: st.Free,
			TotalBytes: int64(st.Counters[0] * st.Counters[5]), stat: st,
		})
	}
	for _, vol := range VolumesFor(AllFeatures) {
		dir, ok := dirs[vol]
		if !ok {
			continue
		}
		st, err := probe(nearestExistingDir(dir))
		if err != nil {
			continue
		}
		add(vol, st)
		if vol == tasks.VolumeOSM && v.databaseOnDataVolume() {
			add(tasks.DatabaseVolumeLabel, st)
		}
	}
	return out
}

// StorageKind is the space the present cells of one kind take.
type StorageKind struct {
	Kind  CellKind `json:"kind"`
	Count int64    `json:"count"`
	Bytes int64    `json:"bytes"`
}

// StorageSources is the space of the source files on disk.
type StorageSources struct {
	Count int64 `json:"count"`
	Bytes int64 `json:"bytes"`
}

// StorageDatabase is the space of the OSM tables.
type StorageDatabase struct {
	OSMBytes int64 `json:"osm_bytes"`
}

// StorageSummary is the body of GET /admin/geodata/storage.
type StorageSummary struct {
	FileSystems []FileSystem    `json:"filesystems"`
	Kinds       []StorageKind   `json:"kinds"`
	Sources     StorageSources  `json:"sources"`
	Database    StorageDatabase `json:"database"`
	// UnassignedOSMRows counts OSM rows without source_region (imports made
	// outside the areas); they cannot be assigned or removed per area.
	UnassignedOSMRows int64 `json:"unassigned_osm_rows"`
}

// Storage summarises where the geodata space goes: free and total space per
// file system, the present cells per kind, the present source files, the
// size of the OSM tables and the OSM rows without an area.
func Storage(ctx context.Context, q Querier, v Volumes) (StorageSummary, error) {
	out := StorageSummary{FileSystems: v.FileSystems(), Kinds: []StorageKind{}}
	if out.FileSystems == nil {
		out.FileSystems = []FileSystem{}
	}
	rows, err := q.Query(ctx, `
		SELECT kind, count(*), COALESCE(sum(size_bytes), 0)::bigint
		  FROM geo_artifacts WHERE state = 'present' GROUP BY kind`)
	if err != nil {
		return StorageSummary{}, fmt.Errorf("storage: cells: %w", err)
	}
	byKind := map[CellKind]StorageKind{}
	for rows.Next() {
		var (
			k string
			s StorageKind
		)
		if err := rows.Scan(&k, &s.Count, &s.Bytes); err != nil {
			rows.Close()
			return StorageSummary{}, err
		}
		s.Kind = CellKind(k)
		byKind[s.Kind] = s
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return StorageSummary{}, err
	}
	for _, k := range AllCellKinds {
		if s, ok := byKind[k]; ok {
			out.Kinds = append(out.Kinds, s)
		} else {
			out.Kinds = append(out.Kinds, StorageKind{Kind: k})
		}
	}
	if err := q.QueryRow(ctx, `SELECT count(*), COALESCE(sum(size_bytes), 0)::bigint
		FROM geo_sources WHERE state = 'present'`).Scan(&out.Sources.Count, &out.Sources.Bytes); err != nil {
		return StorageSummary{}, fmt.Errorf("storage: sources: %w", err)
	}
	if err := q.QueryRow(ctx, `
		SELECT COALESCE(sum(pg_total_relation_size(c.oid)), 0)::bigint
		  FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
		 WHERE n.nspname = 'public' AND c.relkind IN ('r', 'p') AND c.relname LIKE 'osm\_%'`).
		Scan(&out.Database.OSMBytes); err != nil {
		return StorageSummary{}, fmt.Errorf("storage: osm tables: %w", err)
	}
	tables, err := sourceRegionTables(ctx, q)
	if err != nil {
		return StorageSummary{}, err
	}
	for _, t := range tables {
		var n int64
		if err := q.QueryRow(ctx, `SELECT count(*) FROM `+pgx.Identifier{"public", t}.Sanitize()+
			` WHERE source_region IS NULL`).Scan(&n); err != nil {
			return StorageSummary{}, fmt.Errorf("storage: rows without area in %s: %w", t, err)
		}
		out.UnassignedOSMRows += n
	}
	return out, nil
}
