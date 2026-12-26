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

// A positive dataLimit selects an in-memory middle. cacheMB is for the
// database-backed middle only, including the single retry. Zero means flat nodes.
type importMemory struct {
	dataLimit int64
	cacheMB   int
	pg        pgTuningInput
}

func planImport(size, host, shared, group int64) importMemory {
	// Only a known low host reading justifies the large flat-node file.
	if host >= 0 && host < gib {
		return importMemory{}
	}
	if host < 0 || shared <= 0 || group < 0 || size <= 0 {
		return importMemory{cacheMB: 256}
	}
	budget := max(0, min(host-shared, group)-2*gib)
	cache := min(host/mib*40/100, size/(mib/2), budget/mib)
	plan := importMemory{cacheMB: int(max(256, cache))}
	// Reserve 1.25 GiB plus 1.75 times the file size. Subtracting the
	// truncated quarter rounds up. Check the budget before the final
	// addition so even a file near MaxInt64 cannot wrap the estimate.
	extra := size - size/4 + 1280*mib
	if size <= budget-extra {
		plan.dataLimit = size + extra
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

func availableRAMMB() int64 {
	host := hostAvailable(os.DirFS("/"))
	if host < 0 {
		return 2048
	}
	return host / mib
}
