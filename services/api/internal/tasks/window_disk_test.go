package tasks

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/settings"
)

// mapSettings is a SettingsSource backed by a map.
type mapSettings map[string]string

func (m mapSettings) Get(key string) settings.CachedSetting {
	return settings.CachedSetting{Value: m[key]}
}

func TestWindowOpenAt(t *testing.T) {
	utc := time.UTC
	at := func(h, m int) time.Time { return time.Date(2026, 12, 8, h, m, 0, 0, utc) }
	day := settings.MaintenanceWindow{Enabled: true, Start: "01:00", End: "05:00"}
	night := settings.MaintenanceWindow{Enabled: true, Start: "22:00", End: "04:00"}
	cases := []struct {
		w    settings.MaintenanceWindow
		t    time.Time
		want bool
	}{
		{settings.MaintenanceWindow{Enabled: false, Start: "01:00", End: "05:00"}, at(12, 0), true},
		{day, at(0, 59), false},
		{day, at(1, 0), true},
		{day, at(4, 59), true},
		{day, at(5, 0), false},
		{night, at(21, 59), false},
		{night, at(22, 0), true},
		{night, at(23, 30), true},
		{night, at(3, 59), true},
		{night, at(4, 0), false},
		{night, at(12, 0), false},
	}
	for _, c := range cases {
		if got := WindowOpenAt(c.w, utc, c.t); got != c.want {
			t.Errorf("WindowOpenAt(%+v, %s) = %v, want %v", c.w, c.t.Format("15:04"), got, c.want)
		}
	}
	// Evaluated on the wall clock of the zone.
	berlin := mustLoc(t, "Europe/Berlin")
	if !WindowOpenAt(day, berlin, time.Date(2026, 12, 8, 0, 30, 0, 0, utc)) { // 01:30 Berlin
		t.Error("window must use the zone's wall clock")
	}
}

func TestNextWindowOpening(t *testing.T) {
	w := settings.MaintenanceWindow{Enabled: true, Start: "22:00", End: "04:00"}
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	if got, want := NextWindowOpening(w, "UTC", now), time.Date(2026, 12, 8, 22, 0, 0, 0, time.UTC); !got.Equal(want) {
		t.Fatalf("got %s, want %s", got, want)
	}
	inside := time.Date(2026, 12, 8, 23, 0, 0, 0, time.UTC)
	if got := NextWindowOpening(w, "UTC", inside); !got.Equal(inside) {
		t.Fatalf("open window: got %s", got)
	}
}

func TestNextWindowOpeningDSTGap(t *testing.T) {
	zone := "Pacific/Auckland"
	loc := mustLoc(t, zone)
	w := settings.MaintenanceWindow{Enabled: true, Start: "02:30", End: "04:00"}
	// The clock jumps from 01:59:59 to 03:00; 02:30 does not occur.
	now := time.Date(2026, 9, 27, 1, 0, 0, 0, loc)
	want := time.Date(2026, 9, 26, 14, 0, 0, 0, time.UTC)
	got := NextWindowOpening(w, zone, now)
	if !got.Equal(want) {
		t.Fatalf("got %s, want %s", got, want)
	}
	if !WindowOpenAt(w, loc, got) || WindowOpenAt(w, loc, got.Add(-time.Second)) {
		t.Fatalf("%s is not the first open instant", got)
	}
}

func TestNextWindowOpeningDSTTransitions(t *testing.T) {
	cases := []struct {
		name, zone, start, end string
		now, want              time.Time
	}{
		{
			name: "skip entirely missing window", zone: "Pacific/Auckland", start: "02:10", end: "02:50",
			now:  time.Date(2026, 9, 26, 13, 0, 0, 0, time.UTC),
			want: time.Date(2026, 9, 27, 13, 10, 0, 0, time.UTC),
		},
		{
			name: "repeated start", zone: "Pacific/Auckland", start: "02:30", end: "02:45",
			now:  time.Date(2026, 4, 4, 13, 50, 0, 0, time.UTC),
			want: time.Date(2026, 4, 4, 14, 30, 0, 0, time.UTC),
		},
		{
			name: "backward jump reopens window", zone: "Pacific/Auckland", start: "01:30", end: "02:30",
			now:  time.Date(2026, 4, 4, 13, 45, 0, 0, time.UTC),
			want: time.Date(2026, 4, 4, 14, 0, 0, 0, time.UTC),
		},
		{
			name: "Berlin repeated start", zone: "Europe/Berlin", start: "02:30", end: "02:45",
			now:  time.Date(2026, 10, 25, 0, 50, 0, 0, time.UTC),
			want: time.Date(2026, 10, 25, 1, 30, 0, 0, time.UTC),
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			loc := mustLoc(t, tc.zone)
			w := settings.MaintenanceWindow{Enabled: true, Start: tc.start, End: tc.end}
			if WindowOpenAt(w, loc, tc.now) {
				t.Fatalf("test starts in an open window: %s", tc.now)
			}
			got := NextWindowOpening(w, tc.zone, tc.now)
			if !got.Equal(tc.want) {
				t.Fatalf("got %s, want %s", got, tc.want)
			}
			if !WindowOpenAt(w, loc, got) || WindowOpenAt(w, loc, got.Add(-time.Second)) {
				t.Fatalf("%s is not the first open instant", got)
			}
		})
	}
}

// fakeFS maps directories to devices; free per device.
type fakeFS struct {
	dev  map[string]uint64
	free map[uint64]int64
}

func (f *fakeFS) probe(dir string) (FSStat, error) {
	d, ok := f.dev[dir]
	if !ok {
		return FSStat{}, errors.New("no such fs")
	}
	return FSStat{Dev: d, Free: f.free[d]}, nil
}

func TestCheckDiskGroupsByFileSystemWithMargins(t *testing.T) {
	root := t.TempDir()
	osmDir, demDir, routingDir := filepath.Join(root, "osm"), filepath.Join(root, "dem"), filepath.Join(root, "routing")
	fs := &fakeFS{
		// osm and dem do not exist: the probe sees their nearest ancestor,
		// root, so they share a file system with root. routing is mapped to
		// another device through a fake path that exists (root itself is dev 1).
		dev:  map[string]uint64{root: 1, "/": 2},
		free: map[uint64]int64{1: 100 << 30, 2: 5 << 30},
	}
	dirs := map[string]string{VolumeOSM: osmDir, VolumeDEM: demDir, VolumeRouting: routingDir}
	src := mapSettings{SettingMinFreeDiskGB: "10", SettingDatabaseOnDataVolume: "true"}
	c := NewDiskChecker(dirs, src, fs.probe)

	// 40 GiB persistent default figure -> 60 GiB with 50 % margin; 10 GiB
	// transient measured -> 12 GiB; dem 20 GiB transient default -> 30 GiB
	// (only the max transient counts); database 10 GiB measured -> 12 GiB.
	need := DiskNeed{
		Volumes: []VolumeNeed{
			{Volume: VolumeOSM, Persistent: 40 << 30},
			{Volume: VolumeOSM, Transient: 10 << 30, Measured: true},
			{Volume: VolumeDEM, Transient: 20 << 30},
		},
		DatabasePersistent: 10 << 30,
		DatabaseMeasured:   true,
	}
	got := c.Check(context.Background(), need)
	// Required on fs 1: 60 + 12 (db) + max(12, 30) + 10 reserve = 112 GiB; free 100.
	if got.OK || len(got.Missing) != 1 {
		t.Fatalf("check = %+v", got)
	}
	m := got.Missing[0]
	if m.Bytes != 12<<30 {
		t.Fatalf("missing = %d GiB, want 12", m.Bytes>>30)
	}
	if len(m.Volumes) != 3 || m.Volumes[0] != VolumeOSM || m.Volumes[1] != VolumeDEM || m.Volumes[2] != DatabaseVolumeLabel {
		t.Fatalf("group volumes = %v", m.Volumes)
	}

	// Database on another volume: its figure is only reported.
	src[SettingDatabaseOnDataVolume] = "false"
	got = c.Check(context.Background(), need)
	if !got.OK || got.DatabaseUnchecked != 12<<30 {
		t.Fatalf("db unchecked = %+v", got)
	}

	// Unknown volume fails the check.
	got = c.Check(context.Background(), DiskNeed{Volumes: []VolumeNeed{{Volume: VolumeBRouter, Persistent: 1}}})
	if got.OK || len(got.Errors) != 1 {
		t.Fatalf("unknown volume = %+v", got)
	}
}

func TestDiskLowSpace(t *testing.T) {
	root := t.TempDir()
	fs := &fakeFS{dev: map[string]uint64{root: 1}, free: map[uint64]int64{1: 6 << 30}}
	c := NewDiskChecker(map[string]string{VolumeOSM: root}, mapSettings{SettingMinFreeDiskGB: "10"}, fs.probe)
	if low := c.lowSpace([]string{VolumeOSM}); low != nil {
		t.Fatal("6 GiB free is above half the 10 GiB reserve")
	}
	fs.free[1] = 4 << 30
	low := c.lowSpace([]string{VolumeOSM})
	if low == nil {
		t.Fatal("4 GiB free is below half the reserve")
	}
	// The cause carries the free bytes behind an interface, so that a task
	// can record them without importing this type.
	var cause error = low
	if !errors.Is(cause, ErrCauseDiskLow) {
		t.Fatalf("cause %v does not match ErrCauseDiskLow", cause)
	}
	var fb interface{ FreeBytes() int64 }
	if !errors.As(cause, &fb) || fb.FreeBytes() != 4<<30 {
		t.Fatalf("cause %v has no FreeBytes of %d", cause, int64(4<<30))
	}
}

// Subvolumes or bind mounts of one file system have distinct devices but the
// same statfs counters: they form one group, so free space counts once.
func TestCheckDiskMergesSubvolumesOfOneFileSystem(t *testing.T) {
	root := t.TempDir()
	osmDir, demDir := root+"/osm", root+"/dem"
	counters := [6]uint64{1000, 500, 450, 100, 50, 4096}
	probe := func(dir string) (FSStat, error) {
		dev := uint64(1)
		if dir == demDir {
			dev = 2
		}
		return FSStat{Dev: dev, Free: 30 << 30, Counters: counters}, nil
	}
	for _, d := range []string{osmDir, demDir} {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	c := NewDiskChecker(map[string]string{VolumeOSM: osmDir, VolumeDEM: demDir}, mapSettings{SettingMinFreeDiskGB: "0"}, probe)
	// 12 + 12 GiB with the 20 % margin = 28.8 GiB of 30: fits once, but the
	// same file system must not be checked twice with 12 GiB each.
	need := DiskNeed{Volumes: []VolumeNeed{
		{Volume: VolumeOSM, Persistent: 12 << 30, Measured: true},
		{Volume: VolumeDEM, Persistent: 12 << 30, Measured: true},
	}}
	if r := c.Check(context.Background(), need); !r.OK || len(r.Missing) != 0 {
		t.Fatalf("check = %+v", r)
	}
	need.Volumes[1].Persistent = 14 << 30
	r := c.Check(context.Background(), need)
	if r.OK || len(r.Missing) != 1 || len(r.Missing[0].Volumes) != 2 {
		t.Fatalf("one file system must form one group: %+v", r)
	}
	// Different counters: two file systems.
	counters2 := counters
	counters2[0] = 2000
	c2 := NewDiskChecker(map[string]string{VolumeOSM: osmDir, VolumeDEM: demDir}, mapSettings{SettingMinFreeDiskGB: "0"},
		func(dir string) (FSStat, error) {
			if dir == demDir {
				return FSStat{Dev: 2, Free: 30 << 30, Counters: counters2}, nil
			}
			return FSStat{Dev: 1, Free: 30 << 30, Counters: counters}, nil
		})
	if r := c2.Check(context.Background(), need); !r.OK {
		t.Fatalf("two file systems with room each = %+v", r)
	}
}
