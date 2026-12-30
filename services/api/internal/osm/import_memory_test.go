package osm

import (
	"math"
	"testing"
	"testing/fstest"
)

func TestPlanImport(t *testing.T) {
	const need = 3 * gib // 1.25 GiB plus 1.75 times a 1 GiB file.
	for _, tc := range []struct {
		name                             string
		size, host, shared, group, limit int64
		cache                            int
	}{
		{"host fits exactly", gib, need + 6*gib, 4 * gib, math.MaxInt64, need, 2048},
		{"host misses by one byte", gib, need + 6*gib - 1, 4 * gib, math.MaxInt64, 0, 2048},
		{"group fits exactly", gib, 32 * gib, gib, need + 2*gib, need, 2048},
		{"group misses by one byte", gib, 32 * gib, gib, need + 2*gib - 1, 0, 2048},
		{"round up three quarters", 1, 5 * gib, gib, math.MaxInt64, 1280*mib + 2, 256},
		{"round up half", 2, 5 * gib, gib, math.MaxInt64, 1280*mib + 4, 256},
		{"round up one quarter", 3, 5 * gib, gib, math.MaxInt64, 1280*mib + 6, 256},
		{"exact multiple of four", 4, 5 * gib, gib, math.MaxInt64, 1280*mib + 7, 256},
		{"budget caps cache", 8 * gib, 32 * gib, gib, 3 * gib, 0, 1024},
		{"host caps cache", 8 * gib, 10 * gib, gib, 30 * gib, 0, 4096},
		{"small container", gib, 32 * gib, gib, 128 * mib, 0, 256},
		{"small host", gib, gib - 1, gib, math.MaxInt64, 0, 256},
		{"small host, unknown group", gib, gib - 1, gib, -1, 0, 256},
		{"small host, unknown shared buffers", gib, gib - 1, 0, math.MaxInt64, 0, 256},
		{"small host, unknown size", 0, gib - 1, gib, math.MaxInt64, 0, 256},
		{"unknown host", gib, -1, gib, 12 * gib, 0, 256},
		{"unknown group", gib, 32 * gib, gib, -1, 0, 256},
		{"unknown shared buffers", gib, 32 * gib, 0, 12 * gib, 0, 256},
		{"unknown size", 0, 32 * gib, gib, 12 * gib, 0, 256},
		{"oversized input", math.MaxInt64, 10 * gib, gib, math.MaxInt64, 0, 4096},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := planImport(tc.size, tc.host, tc.shared, tc.group)
			if got.dataLimit != tc.limit || got.cacheMB != tc.cache {
				t.Fatalf("plan %+v, want limit %d cache %d", got, tc.limit, tc.cache)
			}
		})
	}
}

func TestPlanImportLargeInput(t *testing.T) {
	// Multiplying the file size by seven would overflow even when the limit fits.
	const size = 1 << 62
	if got := planImport(size, math.MaxInt64, gib, math.MaxInt64); got.dataLimit != 1280*mib+7*(size/4) {
		t.Fatalf("unexpected limit for large file: %d", got.dataLimit)
	}
	// The file alone fits the budget, but the scaled estimate exceeds MaxInt64.
	if got := planImport(math.MaxInt64-3*gib, math.MaxInt64, gib, math.MaxInt64); got.dataLimit != 0 {
		t.Fatalf("overflowing estimate selected in-memory import: %d", got.dataLimit)
	}
}

func TestImportCgroup(t *testing.T) {
	const mount = "7 1 0:42 / /sys/fs/cgroup ro - cgroup2 cgroup rw\n"
	const subtree = "8 1 0:42 /pod/api /sys/fs/cgroup/pod/api ro - cgroup2 cgroup rw\n"
	const root = "sys/fs/cgroup/"
	const parent = root + "pod/"
	const child = parent + "api/"
	const usage = "anon 30\nfile 50\nshmem 10\n"
	for _, tc := range []struct {
		name, key, value string
		want             int64
	}{
		{"siblings reduce parent headroom", child + "memory.max", "100", 60},
		{"child binds", child + "memory.max", "70", 50},
		{"over limit", child + "memory.max", "10", 0},
		{"unlimited parent", parent + "memory.max", "max", 80},
		{"unlimited child", child + "memory.max", "max", 60},
		{"no controller", "proc/self/cgroup", "", math.MaxInt64},
		{"mounted subtree", "proc/self/mountinfo", "7 1 0:42 /pod /sys/fs/cgroup/pod ro - cgroup2 cgroup rw", 60},
		{"subtree first", "proc/self/mountinfo", subtree + mount, 60},
		{"subtree last", "proc/self/mountinfo", mount + subtree, 60},
		{"hybrid", "proc/self/cgroup", "2:memory:/x\n0::/pod/api", -1},
		{"v1", "proc/self/cgroup", "1:memory:/pod/api", -1},
		{"outside namespace", "proc/self/cgroup", "0::/../api", -1},
		{"unknown mount", "proc/self/mountinfo", "", -1},
		{"unreadable parent", parent + "memory.max", "missing", -1},
		{"malformed limit", child + "memory.max", "unknown", -1},
		{"no usage", parent + "memory.current", "missing", -1},
		{"invalid stats", parent + "memory.stat", "file 20\n", -1},
		{"negative usage", child + "memory.current", "-1", -1},
		{"overflow", child + "memory.max", "9223372036854775808", -1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			files := fstest.MapFS{}
			for key, value := range map[string]string{
				"proc/self/cgroup": "0::/pod/api\n", "proc/self/mountinfo": mount,
				root + "cgroup.controllers": "memory",
				parent + "memory.max":       "200", parent + "memory.current": "180", parent + "memory.stat": usage,
				child + "memory.max": "100", child + "memory.current": "60", child + "memory.stat": usage,
			} {
				files[key] = &fstest.MapFile{Data: []byte(value)}
			}
			if tc.value == "missing" {
				delete(files, tc.key)
			} else {
				files[tc.key] = &fstest.MapFile{Data: []byte(tc.value)}
			}
			if got := cgroupAvailable(files); got != tc.want {
				t.Fatalf("available = %d, want %d", got, tc.want)
			}
		})
	}
}

func TestHostAvailable(t *testing.T) {
	for data, want := range map[string]int64{
		"MemFree: 1 kB\nMemAvailable:  1048576 kB\n": gib, "MemAvailable: 123 MB": -1,
		"MemAvailable: -1 kB": -1, "MemAvailable: 9007199254740992 kB": -1, "": -1,
	} {
		if got := hostAvailable(fstest.MapFS{"proc/meminfo": {Data: []byte(data)}}); got != want {
			t.Errorf("%q: got %d, want %d", data, got, want)
		}
	}
}

func TestImportReadDecision(t *testing.T) {
	const host = 12 * gib
	for _, tc := range []struct {
		size, available, shared, group int64
		reason                         string
	}{
		{gib, host, gib, host, ReadMemory},
		{gib, -1, gib, host, ReadMemoryUnknown},
		{gib, host, 0, host, ReadMemoryUnknown},
		{gib, host, gib, -1, ReadLimitUnknown},
		{0, host, gib, host, ReadSizeUnknown},
	} {
		if read := planImport(tc.size, tc.available, tc.shared, tc.group).read; read.Reason != tc.reason || read.AvailableBytes != nil {
			t.Errorf("read %+v, want %s without budget", read, tc.reason)
		}
	}
	for _, budget := range []int64{0, gib, 3*gib - 1} {
		read := planImport(gib, host, gib, budget+2*gib).read
		if read.Reason != ReadBudget || read.NeededBytes != 3*gib || read.AvailableBytes == nil || *read.AvailableBytes != budget {
			t.Errorf("budget %d: read %+v", budget, read)
		}
	}
}
