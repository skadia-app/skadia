package osm

import (
	"context"
	"io/fs"
	"os"
	"strconv"
	"strings"
)

const (
	mib = 1 << 20
	gib = 1 << 30
)

// ImportRead identifies the path actually selected for one pass. Only the
// budget decision has byte counts: the estimated need and the budget left
// after the reserve, which can be zero.
type ImportRead struct {
	Reason         string `json:"reason"`
	NeededBytes    uint64 `json:"needed_bytes,omitempty"`
	AvailableBytes *int64 `json:"available_bytes,omitempty"`
}

const (
	ReadMemory           = "memory"
	ReadBudget           = "budget"
	ReadLimitUnknown     = "limit_unknown"
	ReadMemoryUnknown    = "memory_unknown"
	ReadSizeUnknown      = "size_unknown"
	ReadLimitUnavailable = "limit_unavailable"
	ReadMemoryRetry      = "memory_retry"
	ReadProcessRetry     = "process_retry"
	ReadInterrupted      = "interrupted"
)

// A positive dataLimit selects an in-memory middle. cacheMB is for the
// database-backed middle only, including the single retry. Zero means flat nodes.
type importMemory struct {
	dataLimit int64
	cacheMB   int
	pg        pgTuningInput
	read      ImportRead
}

func planImport(size, host, shared, group int64) importMemory {
	plan := importMemory{cacheMB: 256}
	// Only a known low host reading justifies the large flat-node file.
	if host >= 0 && host < gib {
		plan.cacheMB = 0
	}
	switch {
	case group < 0:
		plan.read.Reason = ReadLimitUnknown
	case host < 0 || shared <= 0:
		plan.read.Reason = ReadMemoryUnknown
	case size <= 0:
		plan.read.Reason = ReadSizeUnknown
	default:
		budget := max(0, min(host-shared, group)-2*gib)
		if plan.cacheMB != 0 {
			cache := min(host/mib*40/100, size/(mib/2), budget/mib)
			plan.cacheMB = int(max(256, cache))
		}
		// 1.25 GiB plus 1.75 times the file size, rounded up. The full
		// estimate fits uint64 even when the file is near MaxInt64.
		need := uint64(size) + uint64(size-size/4) + 1280*mib
		if need <= uint64(budget) {
			plan.dataLimit = int64(need)
			plan.read.Reason = ReadMemory
		} else {
			plan.read = ImportRead{Reason: ReadBudget, NeededBytes: need, AvailableBytes: &budget}
		}
	}
	return plan
}

func (p *Pipeline) importSettings(ctx context.Context, file string) importMemory {
	var pg pgTuningInput
	if p.Pool != nil {
		pg = readPGSettings(ctx, p.Pool)
	}
	return planImportFile(os.DirFS("/"), file, pg)
}

func planImportFile(root fs.FS, file string, pg pgTuningInput) importMemory {
	var size int64
	if info, err := os.Stat(file); err == nil && info.Mode().IsRegular() {
		size = info.Size()
	}
	host := hostAvailable(root)
	pg.AvailRAMMB = host / mib
	if host < 0 {
		pg.AvailRAMMB = 2048 // Existing maintenance_work_mem fallback.
	}
	plan := planImport(size, host, pg.PGSharedBuffersBytes, cgroupAvailable(root))
	plan.pg = pg
	return plan
}

func hostAvailable(root fs.FS) int64 {
	data, err := fs.ReadFile(root, "proc/meminfo")
	if err != nil {
		return -1
	}
	for line := range strings.SplitSeq(string(data), "\n") {
		if fields := strings.Fields(line); len(fields) == 3 && fields[0] == "MemAvailable:" && fields[2] == "kB" {
			kb, err := strconv.ParseUint(fields[1], 10, 53)
			if err == nil {
				return int64(kb) * 1024
			}
		}
	}
	return -1
}
