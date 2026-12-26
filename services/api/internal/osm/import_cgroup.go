package osm

import (
	"errors"
	"io/fs"
	"math"
	"path"
	"strconv"
	"strings"
)

// cgroupAvailable returns the tightest remaining allowance, MaxInt64 when
// unlimited, or -1 on an unknown layout or unreadable budget. A parent can
// have more free space than its child or much less (busy siblings).
func cgroupAvailable(root fs.FS) int64 {
	data, err := fs.ReadFile(root, "proc/self/cgroup")
	if err != nil {
		return -1
	}
	if len(data) == 0 {
		return math.MaxInt64
	}
	group, ok := strings.CutPrefix(strings.TrimSuffix(string(data), "\n"), "0::")
	if !ok || strings.Contains(group, "\n") || !path.IsAbs(group) || path.Clean(group) != group {
		return -1 // Includes v1 and hybrid hierarchies.
	}
	return mountedAvailable(root, group)
}

func mountedAvailable(root fs.FS, group string) int64 {
	// A subtree can be mounted alongside the full hierarchy. A subtree
	// alone cannot account for tighter limits above its own root.
	data, err := fs.ReadFile(root, "proc/self/mountinfo")
	if err != nil {
		return -1
	}
	found := false
	available := int64(math.MaxInt64)
	for line := range strings.SplitSeq(string(data), "\n") {
		if !strings.Contains(line, " - cgroup2 ") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 10 {
			return -1
		}
		base, at := fields[3], fields[4]
		if !path.IsAbs(base) || path.Clean(base) != base || !path.IsAbs(at) || path.Clean(at) != at {
			return -1
		}
		if group == base || strings.HasPrefix(group, strings.TrimSuffix(base, "/")+"/") {
			found = true
			mount := strings.TrimPrefix(at, "/")
			dir := path.Join(mount, strings.TrimPrefix(group, base))
			available = min(available, hierarchyRemaining(root, mount, dir))
		}
	}
	if !found {
		return -1
	}
	return available
}

func hierarchyRemaining(root fs.FS, mount, dir string) int64 {
	available := int64(math.MaxInt64)
	for {
		available = min(available, groupRemaining(root, dir))
		if available <= 0 || dir == mount {
			return available
		}
		dir = path.Dir(dir)
	}
}

func groupRemaining(root fs.FS, dir string) int64 {
	limit, err := fs.ReadFile(root, path.Join(dir, "memory.max"))
	if errors.Is(err, fs.ErrNotExist) {
		// The hierarchy root and groups without a memory controller have
		// neither a limit nor a usage file. Verify the group is visible.
		_, groupErr := fs.Stat(root, path.Join(dir, "cgroup.controllers"))
		_, usageErr := fs.Stat(root, path.Join(dir, "memory.current"))
		if groupErr == nil && errors.Is(usageErr, fs.ErrNotExist) {
			return math.MaxInt64
		}
	}
	if err != nil {
		return -1
	}
	if strings.TrimSpace(string(limit)) == "max" {
		return math.MaxInt64
	}
	maximum := memoryValue(string(limit))
	usage, err := fs.ReadFile(root, path.Join(dir, "memory.current"))
	if err != nil {
		return -1
	}
	current := memoryValue(string(usage))
	cache := fileCache(root, dir)
	if maximum < 0 || current < 0 || cache < 0 || current < cache {
		return -1
	}
	return max(0, maximum-(current-cache))
}

func memoryValue(text string) int64 {
	value, err := strconv.ParseUint(strings.TrimSpace(text), 10, 63)
	if err != nil {
		return -1
	}
	return int64(value)
}

// memory.stat includes shared memory and tmpfs in file. Count both against
// the budget, even though the rest of the file cache can be reclaimed.
func fileCache(root fs.FS, dir string) int64 {
	stats, err := fs.ReadFile(root, path.Join(dir, "memory.stat"))
	if err != nil {
		return -1
	}
	file, shared := int64(-1), int64(-1)
	for line := range strings.SplitSeq(string(stats), "\n") {
		key, value, _ := strings.Cut(line, " ")
		switch key {
		case "file":
			file = memoryValue(value)
		case "shmem":
			shared = memoryValue(value)
		}
	}
	if file < shared || shared < 0 {
		return -1
	}
	return file - shared
}
