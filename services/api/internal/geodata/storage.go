package geodata

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/osm"
	"github.com/skadia-app/skadia/services/api/internal/osm/osmtables"
	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

// FileSystem is one file system holding geodata volumes.
type FileSystem struct {
	Volumes    []string `json:"volumes"` // tasks volume names; tasks.DatabaseVolumeLabel when the database shares it
	FreeBytes  int64    `json:"free_bytes"`
	TotalBytes int64    `json:"total_bytes"`
	stat       tasks.FSStat
}

// Volumes describes where the geodata volumes live, for the storage summary
// and the file system totals of a plan.
type Volumes struct {
	Dirs Dirs
	// Probe identifies the file system of an existing directory; nil:
	// tasks.StatFS.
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
// order of AllFeatures' volumes, the offline map's volume last. The database
// joins the group of the osm volume when tasks.database_on_data_volume is
// true. Volumes whose directory cannot be probed are left out.
func (v Volumes) FileSystems() []FileSystem {
	probe := v.Probe
	if probe == nil {
		probe = tasks.StatFS
	}
	dirs := v.Dirs.Volumes()
	var out []FileSystem
	add := func(label string, st tasks.FSStat) {
		for i := range out {
			if tasks.SameFS(out[i].stat, st) {
				if !slices.Contains(out[i].Volumes, label) {
					out[i].Volumes = append(out[i].Volumes, label)
				}
				return
			}
		}
		out = append(out, FileSystem{
			Volumes: []string{label}, FreeBytes: st.Free,
			TotalBytes: st.Total, stat: st,
		})
	}
	for _, vol := range append(VolumesFor(AllFeatures), tasks.VolumeOfflineMap) {
		dir, ok := dirs[vol]
		if !ok {
			continue
		}
		st, err := probe(tasks.NearestExisting(dir))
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

// StorageExtracts is the space of the extracts of rectangle areas on disk
// (each extract with its filtered copy). They are not sources: no other area
// reads them.
type StorageExtracts struct {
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
	Extracts    StorageExtracts `json:"extracts"`
	Database    StorageDatabase `json:"database"`
	// UnassignedOSMRows counts map rows that cannot be removed by area.
	// An unknown source can still have owners through its route.
	UnassignedOSMRows int64 `json:"unassigned_osm_rows"`
	// Unassigned lists, per grid kind, the present cells no area desires in
	// connected groups (UnassignedGroups).
	Unassigned []UnassignedKind `json:"unassigned"`
	// Intermediate is the space of the intermediate files per kind
	// (ListIntermediate).
	Intermediate []StorageIntermediate `json:"intermediate"`
	// Landmarks is the state of the landmark data over all routing tiles;
	// nil when it was never computed (no routing_landmarks row).
	Landmarks *LandmarkState `json:"landmarks"`
	// Offline is the offline map (LoadOfflineStorage); Storage leaves it
	// nil for the caller to fill.
	Offline *OfflineStorage `json:"offline"`
}

// Storage summarises where the geodata space goes: free and total space per
// file system, the present cells per kind, the present source files, the
// extracts of rectangle areas, the size of the OSM tables, the OSM rows
// without an area, the cells no area desires, the intermediate files and
// the state of the landmark data. It reads geo_artifacts as it is; files
// not recorded yet appear after an InventoryPass.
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
	if out.Extracts, err = storageExtracts(ctx, q, v.Dirs); err != nil {
		return StorageSummary{}, err
	}
	if err := q.QueryRow(ctx, `
		SELECT COALESCE(sum(pg_total_relation_size(c.oid)), 0)::bigint
		  FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
		 WHERE n.nspname = 'public' AND c.relkind IN ('r', 'p') AND c.relname LIKE 'osm\_%'`).
		Scan(&out.Database.OSMBytes); err != nil {
		return StorageSummary{}, fmt.Errorf("storage: osm tables: %w", err)
	}
	// The catalog lists only the tables a role has rights on, so the count
	// works for the maps, which have rights on all registered ones.
	if err := dbaccount.OnSystem(ctx, q, dbaccount.Maps, func(ctx context.Context) (err error) {
		out.UnassignedOSMRows, err = countUnassignedOSMRows(ctx, q)
		return err
	}); err != nil {
		return StorageSummary{}, err
	}
	areas, err := ListAreas(ctx, q)
	if err != nil {
		return StorageSummary{}, fmt.Errorf("storage: %w", err)
	}
	arts, err := ListAllArtifacts(ctx, q)
	if err != nil {
		return StorageSummary{}, fmt.Errorf("storage: %w", err)
	}
	out.Unassigned = UnassignedGroups(arts, areas)
	out.Intermediate = SummarizeIntermediate(ListIntermediate(v.Dirs, areas))
	if out.Landmarks, err = landmarkState(ctx, q); err != nil {
		return StorageSummary{}, fmt.Errorf("storage: %w", err)
	}
	return out, nil
}

func countUnassignedOSMRows(ctx context.Context, q Querier) (int64, error) {
	var total int64
	tables, err := sourceRegionTables(ctx, q)
	if err != nil {
		return 0, err
	}
	routeKeys := make(map[string]string)
	for _, table := range osmtables.All() {
		routeKeys[table.Name] = table.RouteID
	}
	for _, t := range tables {
		var n int64
		unassigned := "source_region IS NULL"
		if key := routeKeys[t]; key != "" {
			unassigned = `source_region = '' AND NOT EXISTS (
				SELECT FROM osm_route_regions o WHERE o.osm_id = r.` + key + ")"
		}
		if err := q.QueryRow(ctx, `SELECT count(*) FROM `+pgx.Identifier{"public", t}.Sanitize()+
			" r WHERE "+unassigned).Scan(&n); err != nil {
			return 0, fmt.Errorf("storage: rows without area in %s: %w", t, err)
		}
		total += n
	}
	return total, nil
}

// storageExtracts counts the extracts of the rectangle areas found on disk
// and their bytes with the filtered copies.
func storageExtracts(ctx context.Context, q Querier, d Dirs) (StorageExtracts, error) {
	var out StorageExtracts
	if d.OSM == "" {
		return out, nil
	}
	rows, err := q.Query(ctx, `SELECT id FROM geo_areas WHERE kind = $1 ORDER BY id`, AreaKindBBox)
	if err != nil {
		return out, fmt.Errorf("storage: extracts: %w", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return out, fmt.Errorf("storage: extracts: %w", err)
	}
	for _, id := range ids {
		path, err := d.SourcePath(id)
		if err != nil {
			continue
		}
		n, _, ok, err := statFile(path)
		if err != nil || !ok {
			continue
		}
		out.Count++
		out.Bytes += n
		if f, _, ok, err := statFile(osm.FilteredPath(path)); err == nil && ok {
			out.Bytes += f
		}
	}
	return out, nil
}
