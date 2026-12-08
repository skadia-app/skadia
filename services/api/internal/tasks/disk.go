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

// FSProbe identifies the file system of an existing directory and its free
// bytes available to the process.
type FSProbe func(dir string) (dev uint64, free int64, err error)

func statfsProbe(dir string) (uint64, int64, error) {
	fi, err := os.Stat(dir)
	if err != nil {
		return 0, 0, err
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, 0, errors.New("no device information")
	}
	var fs syscall.Statfs_t
	if err := syscall.Statfs(dir, &fs); err != nil {
		return 0, 0, err
	}
	return uint64(st.Dev), int64(fs.Bavail) * int64(fs.Bsize), nil //nolint:unconvert // field widths differ per platform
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
		probe = statfsProbe
	}
	return &DiskChecker{dirs: dirs, probe: probe, settings: src}
}

// nearestExisting walks up from dir to the nearest existing ancestor.
func nearestExisting(dir string) string {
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

type fsInfo struct {
	dev  uint64
	free int64
}

func (c *DiskChecker) probeVolume(volume string) (fsInfo, error) {
	dir, ok := c.dirs[volume]
	if !ok || dir == "" {
		return fsInfo{}, fmt.Errorf("volume %q has no configured directory", volume)
	}
	dev, free, err := c.probe(nearestExisting(dir))
	if err != nil {
		return fsInfo{}, fmt.Errorf("volume %q: %w", volume, err)
	}
	return fsInfo{dev: dev, free: free}, nil
}

type diskGroup struct {
	dev          uint64
	free         int64
	labels       []string
	persistent   int64
	maxTransient int64
}

// Check evaluates need: per file system free >= Σ persistent + max(transient)
// + reserve, with margins, the database figures joining the group of the osm
// volume when tasks.database_on_data_volume is true.
func (c *DiskChecker) Check(_ context.Context, need DiskNeed) DiskCheck {
	res := DiskCheck{OK: true}
	reserve := effectiveReserveBytes(c.settings)
	groups := map[uint64]*diskGroup{}
	var order []uint64
	add := func(label string, info fsInfo, persistent, transient int64) {
		g, ok := groups[info.dev]
		if !ok {
			g = &diskGroup{dev: info.dev, free: info.free}
			groups[info.dev] = g
			order = append(order, info.dev)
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
	for _, dev := range order {
		g := groups[dev]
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

// lowSpace reports whether any file system of volumes (and of the database,
// when it shares the osm volume) has less than half the reserve free.
func (c *DiskChecker) lowSpace(volumes []string) (bool, string) {
	vols := slices.Clone(volumes)
	if effectiveDatabaseOnDataVolume(c.settings) && !slices.Contains(vols, VolumeOSM) {
		if _, ok := c.dirs[VolumeOSM]; ok {
			vols = append(vols, VolumeOSM)
		}
	}
	limit := effectiveReserveBytes(c.settings) / 2
	seen := map[uint64]bool{}
	for _, v := range vols {
		info, err := c.probeVolume(v)
		if err != nil || seen[info.dev] {
			continue
		}
		seen[info.dev] = true
		if info.free < limit {
			return true, fmt.Sprintf("volume %s: %d bytes free, below %d", v, info.free, limit)
		}
	}
	return false, ""
}
