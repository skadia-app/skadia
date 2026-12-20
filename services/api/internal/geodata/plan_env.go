package geodata

import (
	"context"
	"fmt"
	"net/http"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

// ---------------------------------------------------------------------------
// Environment
// ---------------------------------------------------------------------------

// SizeProber asks the download server for the size of a file (one HEAD
// request).
type SizeProber interface {
	ContentLength(ctx context.Context, url string) (int64, error)
}

// HeadClient is the part of the download client a HeadSizeProber uses.
type HeadClient interface {
	Head(ctx context.Context, url string) (*http.Response, error)
}

// HeadSizeProber is a SizeProber over a HEAD-capable client.
type HeadSizeProber struct{ Client HeadClient }

// ContentLength returns the announced length of url.
func (p HeadSizeProber) ContentLength(ctx context.Context, url string) (int64, error) {
	resp, err := p.Client.Head(ctx, url)
	if err != nil {
		return 0, err
	}
	_ = resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return 0, fmt.Errorf("size of %s: HTTP %d", url, resp.StatusCode)
	}
	if resp.ContentLength <= 0 {
		return 0, fmt.Errorf("size of %s: no length announced", url)
	}
	return resp.ContentLength, nil
}

// ReplicationProber returns the current sequence of a replication URL (one
// small request for its state file).
type ReplicationProber interface {
	CurrentSequence(ctx context.Context, replicationURL string) (int64, error)
}

// PlanEnv is what planning needs.
type PlanEnv struct {
	DB      Querier
	Volumes Volumes
	// CheckDisk evaluates a DiskNeed; nil: tasks.CheckDisk (default engine).
	CheckDisk func(ctx context.Context, need tasks.DiskNeed) tasks.DiskCheck
	// Sizes probes unknown source sizes; nil: the catalogue value is used.
	Sizes SizeProber
	// Replication checks whether a source is too old to patch; nil: judged
	// by the age of its data.
	Replication ReplicationProber
	// Now returns the current time; nil: time.Now.
	Now func() time.Time
	// MaxBBoxSqDeg is the setting geodata.max_bbox_sq_deg, the largest
	// rectangle of an add; 0: DefaultMaxBBoxSqDeg.
	MaxBBoxSqDeg float64
	// Versions is the environment of the input versions the preview compares
	// stored cells with (its Mode is replaced by the policy's segment mode).
	// A zero Dirs falls back to Volumes.Dirs.
	Versions VersionEnv
	// Policy returns the derived data policy; nil: manual, download.
	Policy func() Policy
	// Offline is what the offline map part of a preview needs.
	Offline OfflinePlanEnv

	// budget bounds the outbound probes of one preview (nil: unbounded).
	budget *probeBudget
}

// Bounds of the outbound probes (sizes, replication states) of one preview,
// so that a large preview does not block its request for minutes. Beyond
// them the catalogue's size estimate and the age of the data stand in.
// Variables for tests.
var (
	maxPlanProbes    = 10
	maxPlanProbeTime = 10 * time.Second
)

// probeBudget is what is left of the outbound probes of one preview.
type probeBudget struct {
	left     int
	deadline time.Time // wall clock
}

// withProbeBudget returns env with a fresh probe budget.
func (e PlanEnv) withProbeBudget() PlanEnv {
	e.budget = &probeBudget{left: maxPlanProbes, deadline: time.Now().Add(maxPlanProbeTime)}
	return e
}

// probeContext returns the context for one outbound probe, bounded by the
// budget's deadline; false when the budget is used up.
func (e PlanEnv) probeContext(ctx context.Context) (context.Context, context.CancelFunc, bool) {
	b := e.budget
	if b == nil {
		return ctx, func() {}, true
	}
	if b.left <= 0 || !time.Now().Before(b.deadline) {
		return nil, nil, false
	}
	b.left--
	c, cancel := context.WithDeadline(ctx, b.deadline)
	return c, cancel, true
}

// contentLength probes the size of url within the budget.
func (e PlanEnv) contentLength(ctx context.Context, url string) (int64, bool) {
	pctx, cancel, ok := e.probeContext(ctx)
	if !ok {
		return 0, false
	}
	defer cancel()
	n, err := e.Sizes.ContentLength(pctx, url)
	return n, err == nil && n > 0
}

// policy returns the derived data policy of the preview.
func (e PlanEnv) policy() Policy {
	if e.Policy == nil {
		return Policy{DerivedRebuild: DerivedRebuildManual, BRouterMode: BRouterModeDownload}
	}
	return e.Policy()
}

// versionEnv returns the version environment under policy p.
func (e PlanEnv) versionEnv(p Policy) VersionEnv {
	env := e.Versions
	if env.Dirs == (Dirs{}) {
		env.Dirs = e.Volumes.Dirs
	}
	return p.VersionEnv(env)
}

func (e PlanEnv) now() time.Time {
	if e.Now != nil {
		return e.Now()
	}
	return time.Now()
}

func (e PlanEnv) checkDisk(ctx context.Context, n tasks.DiskNeed) tasks.DiskCheck {
	if e.CheckDisk != nil {
		return e.CheckDisk(ctx, n)
	}
	return tasks.CheckDisk(ctx, n)
}
