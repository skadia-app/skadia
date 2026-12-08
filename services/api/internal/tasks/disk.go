package tasks

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"syscall"
)

// VolumeNeed is the estimated space a unit of work needs on one volume.
// Persistent bytes remain after the run; Transient bytes are scratch that is
// gone at the end of a step. Measured marks figures measured on this
// installation (20 % margin) instead of default estimates (50 % margin).
type VolumeNeed struct {
	Volume     string
	Persistent int64
	Transient  int64
	Measured   bool
}

// DiskNeed is the estimate a task checks before a unit of work.
type DiskNeed struct {
	Volumes            []VolumeNeed
	DatabasePersistent int64
	DatabaseTransient  int64
	DatabaseMeasured   bool
}

// DiskShortfall names the volumes sharing one file system and the bytes
// missing there.
type DiskShortfall struct {
	Volumes []string `json:"volumes"`
	Bytes   int64    `json:"bytes"`
}

// DiskCheck is the result of CheckDisk.
type DiskCheck struct {
	OK      bool            `json:"ok"`
	Missing []DiskShortfall `json:"missing,omitempty"`
	// DatabaseUnchecked is the database growth (incl. margin) that could not
	// be checked because the database does not share a data volume; shown as
	// a warning only.
	DatabaseUnchecked int64 `json:"database_unchecked,omitempty"`
	// Errors lists volumes that could not be resolved or probed; any entry
	// makes the check fail.
	Errors []string `json:"errors,omitempty"`
}

// DatabaseVolumeLabel is the name used for the database in DiskShortfall.Volumes.
const DatabaseVolumeLabel = "database"

const (
	marginDefault  = 50 // percent on figures resting on default values
	marginMeasured = 20 // percent on figures measured on this installation
)

func withMargin(n int64, measured bool) int64 {
	if n <= 0 {
		return 0
	}
	m := int64(marginDefault)
	if measured {
		m = marginMeasured
	}
	return n + n*m/100
}

// FSStat is what an FSProbe reports about the file system of a directory.
type FSStat struct {
	// Dev is the device of the directory (stat st_dev).
	Dev uint64
	// Free is the number of bytes available to the process.
	Free int64
	// Total is the size of the file system in bytes.
	Total int64
	// Counters are the statfs block and inode counters (blocks, free
	// blocks, available blocks, files, free files, block size). Subvolumes
	// and bind mounts of one file system have distinct devices but report
	// the same counters; all zero means unknown.
	Counters [6]uint64
}

// SameFS reports whether a and b are the same file system: the same device,
// or identical non-zero statfs counters.
func SameFS(a, b FSStat) bool {
	return a.Dev == b.Dev || (a.Counters != [6]uint64{} && a.Counters == b.Counters)
}

// FSProbe identifies the file system of an existing directory and its free
// bytes available to the process.
type FSProbe func(dir string) (FSStat, error)

// StatFS is the default FSProbe: stat and statfs of the directory. Block
// counts are in units of the fragment size (f_frsize); file systems that do
// not report one fall back to the block size.
func StatFS(dir string) (FSStat, error) {
	fi, err := os.Stat(dir)
	if err != nil {
		return FSStat{}, err
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return FSStat{}, errors.New("no device information")
	}
	var fs syscall.Statfs_t
	if err := syscall.Statfs(dir, &fs); err != nil {
		return FSStat{}, err
	}
	//nolint:unconvert // field widths differ per platform
	unit := uint64(fs.Frsize)
	if unit == 0 {
		//nolint:unconvert // field widths differ per platform
		unit = uint64(fs.Bsize)
	}
	//nolint:unconvert // field widths differ per platform
	return FSStat{
		Dev:   uint64(st.Dev),
		Free:  int64(uint64(fs.Bavail) * unit),
		Total: int64(uint64(fs.Blocks) * unit),
		Counters: [6]uint64{uint64(fs.Blocks), uint64(fs.Bfree), uint64(fs.Bavail),
			uint64(fs.Files), uint64(fs.Ffree), unit},
	}, nil
}

// DiskChecker resolves volume names to directories and checks free space
// grouped by file system.
type DiskChecker struct {
	dirs     map[string]string
	probe    FSProbe
	settings SettingsSource
}

// NewDiskChecker returns a checker. dirs maps volume names (VolumeOSM, …) to
// their configured directories; probe nil uses statfs.
func NewDiskChecker(dirs map[string]string, src SettingsSource, probe FSProbe) *DiskChecker {
	if probe == nil {
		probe = StatFS
	}
	return &DiskChecker{dirs: dirs, probe: probe, settings: src}
}

// NearestExisting walks up from dir to the nearest existing ancestor.
func NearestExisting(dir string) string {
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

func (c *DiskChecker) probeVolume(volume string) (FSStat, error) {
	dir, ok := c.dirs[volume]
	if !ok || dir == "" {
		return FSStat{}, fmt.Errorf("volume %q has no configured directory", volume)
	}
	st, err := c.probe(NearestExisting(dir))
	if err != nil {
		return FSStat{}, fmt.Errorf("volume %q: %w", volume, err)
	}
	return st, nil
}

type diskGroup struct {
	fs           FSStat
	free         int64
	labels       []string
	persistent   int64
	maxTransient int64
}

// Check evaluates need: per file system free >= Σ persistent + max(transient)
// + reserve, with margins, the database figures joining the group of the osm
// volume when tasks.database_on_data_volume is true. Volumes on one file
// system form one group even when they are different subvolumes or bind
// mounts of it (SameFS), so its free space is not counted twice.
func (c *DiskChecker) Check(_ context.Context, need DiskNeed) DiskCheck {
	res := DiskCheck{OK: true}
	reserve := effectiveReserveBytes(c.settings)
	var groups []*diskGroup
	add := func(label string, info FSStat, persistent, transient int64) {
		var g *diskGroup
		for _, cand := range groups {
			if SameFS(cand.fs, info) {
				g = cand
				break
			}
		}
		if g == nil {
			g = &diskGroup{fs: info, free: info.Free}
			groups = append(groups, g)
		}
		if !slices.Contains(g.labels, label) {
			g.labels = append(g.labels, label)
		}
		g.persistent += persistent
		g.maxTransient = max(g.maxTransient, transient)
	}
	for _, v := range need.Volumes {
		info, err := c.probeVolume(v.Volume)
		if err != nil {
			res.Errors = append(res.Errors, err.Error())
			continue
		}
		add(v.Volume, info, withMargin(v.Persistent, v.Measured), withMargin(v.Transient, v.Measured))
	}
	dbP := withMargin(need.DatabasePersistent, need.DatabaseMeasured)
	dbT := withMargin(need.DatabaseTransient, need.DatabaseMeasured)
	if dbP > 0 || dbT > 0 {
		if effectiveDatabaseOnDataVolume(c.settings) {
			info, err := c.probeVolume(VolumeOSM)
			if err != nil {
				res.Errors = append(res.Errors, err.Error())
			} else {
				add(DatabaseVolumeLabel, info, dbP, dbT)
			}
		} else {
			res.DatabaseUnchecked = dbP + dbT
		}
	}
	for _, g := range groups {
		required := g.persistent + g.maxTransient + reserve
		if g.free < required {
			res.Missing = append(res.Missing, DiskShortfall{Volumes: g.labels, Bytes: required - g.free})
		}
	}
	if len(res.Missing) > 0 || len(res.Errors) > 0 {
		res.OK = false
	}
	return res
}

// DiskLowError is the cancel cause of the disk guard: errors.Is matches
// ErrCauseDiskLow, and FreeBytes reports the space that was left on the file
// system that fell below the limit.
type DiskLowError struct {
	Volume string // a volume on the file system
	Free   int64  // bytes free when the guard stopped the run
	Limit  int64  // half the reserve
}

func (e *DiskLowError) Error() string {
	return fmt.Sprintf("%s: volume %s: %d bytes free, below %d", ErrCauseDiskLow, e.Volume, e.Free, e.Limit)
}

// Unwrap makes errors.Is(err, ErrCauseDiskLow) hold.
func (e *DiskLowError) Unwrap() error { return ErrCauseDiskLow }

// FreeBytes returns the bytes free when the guard stopped the run.
func (e *DiskLowError) FreeBytes() int64 { return e.Free }

// lowSpace returns a *DiskLowError when any file system of volumes (and of
// the database, when it shares the osm volume) has less than half the
// reserve free; nil otherwise.
func (c *DiskChecker) lowSpace(volumes []string) *DiskLowError {
	vols := slices.Clone(volumes)
	if effectiveDatabaseOnDataVolume(c.settings) && !slices.Contains(vols, VolumeOSM) {
		if _, ok := c.dirs[VolumeOSM]; ok {
			vols = append(vols, VolumeOSM)
		}
	}
	limit := effectiveReserveBytes(c.settings) / 2
	var seen []FSStat
	for _, v := range vols {
		info, err := c.probeVolume(v)
		if err != nil || slices.ContainsFunc(seen, func(s FSStat) bool { return SameFS(s, info) }) {
			continue
		}
		seen = append(seen, info)
		if info.Free < limit {
			return &DiskLowError{Volume: v, Free: info.Free, Limit: limit}
		}
	}
	return nil
}
