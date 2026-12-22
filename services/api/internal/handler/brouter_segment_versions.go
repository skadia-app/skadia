package handler

import (
	"errors"
	"log/slog"
	"os"
	"sync"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/osm"
)

// brouterSegmentCheckTTL is how long a segment version check is reused.
// /healthz is public and polled; the check opens every segment file.
const brouterSegmentCheckTTL = time.Minute

// brouterSegmentCheckState says whether brouterSegmentVersions checked.
type brouterSegmentCheckState int

const (
	// brouterSegmentsChecked: the report (or the error) is the check's.
	brouterSegmentsChecked brouterSegmentCheckState = iota
	// brouterNotConfigured: no BRouter is configured.
	brouterNotConfigured
	// brouterNotMounted: this process does not mount the BRouter profiles
	// directory (BRouter on another host, a process without the volumes,
	// or a wrong BROUTER_PROFILES_DIR), so it cannot check.
	brouterNotMounted
)

// brouterSegmentCheck is one cached result of osm.CheckSegmentVersions.
type brouterSegmentCheck struct {
	at     time.Time
	rep    osm.SegmentVersionReport
	err    error
	errMsg string // logged once per change
}

// logChange logs what changed from prev (ok: there was a prev) to cur.
func (cur brouterSegmentCheck) logChange(prev brouterSegmentCheck, ok bool) {
	switch {
	case cur.errMsg != prev.errMsg && cur.err != nil:
		slog.Warn("brouter: check segment versions", "error", cur.err)
	case cur.errMsg != prev.errMsg && ok:
		slog.Info("brouter: segment version check works again")
	}
	n := len(cur.rep.Incompatible)
	switch {
	case cur.err != nil || n == len(prev.rep.Incompatible):
	case n > 0:
		slog.Warn("brouter: segments the router cannot read", "count", n,
			"lookup_version", cur.rep.LookupVersion, "tiles", cur.rep.Incompatible)
	case ok:
		slog.Info("brouter: every segment matches lookups.dat again")
	}
}

// brouterSegmentChecks caches the checks per pair of directories in this
// process (each process of a deployment checks its own mounts).
var brouterSegmentChecks = struct {
	sync.Mutex
	m map[[2]string]brouterSegmentCheck
}{m: map[[2]string]brouterSegmentCheck{}}

// brouterSegmentVersions checks the installed BRouter segments against the
// lookups.dat the router uses (osm.CheckSegmentVersions), at most once per
// brouterSegmentCheckTTL. The report and err are set only with state
// brouterSegmentsChecked; err is set when lookups.dat or the segment
// directory cannot be read.
func (h *Handler) brouterSegmentVersions() (rep osm.SegmentVersionReport, state brouterSegmentCheckState, err error) {
	if h == nil || h.Config == nil || h.Config.BRouterURL == "" {
		return rep, brouterNotConfigured, nil
	}
	if h.Config.BRouterProfilesDir == "" {
		return rep, brouterNotMounted, nil
	}
	if _, statErr := os.Stat(h.Config.BRouterProfilesDir); errors.Is(statErr, os.ErrNotExist) {
		return rep, brouterNotMounted, nil
	}
	key := [2]string{h.Config.BRouterSegmentsDir, h.Config.BRouterProfilesDir}
	now := time.Now()

	brouterSegmentChecks.Lock()
	defer brouterSegmentChecks.Unlock()
	prev, ok := brouterSegmentChecks.m[key]
	if ok && now.Sub(prev.at) < brouterSegmentCheckTTL {
		return prev.rep, brouterSegmentsChecked, prev.err
	}
	cur := brouterSegmentCheck{at: now}
	cur.rep, cur.err = osm.CheckSegmentVersions(key[0], key[1])
	if cur.err != nil {
		cur.errMsg = cur.err.Error()
	}
	cur.logChange(prev, ok)
	brouterSegmentChecks.m[key] = cur
	return cur.rep, brouterSegmentsChecked, cur.err
}
