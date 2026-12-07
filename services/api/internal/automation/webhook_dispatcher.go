package automation

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/shutdown"
)

const (
	defaultWebhookWorkers    = 8
	defaultWebhookQueueCap   = 256
	defaultWebhookMaxPerUser = 2

	// webhookJobTimeout bounds one delivery attempt in a worker. The HTTP
	// client has its own shorter timeout; this also bounds custom sendFns.
	webhookJobTimeout = 10 * time.Second

	webhookDispatcherID = "automation-webhook-dispatcher"
)

// webhookJob is one queued webhook delivery.
type webhookJob struct {
	userID  string
	ruleID  string
	url     string
	payload []byte
}

// WebhookDispatcher delivers webhooks asynchronously on a bounded worker pool
// so that rule evaluation never blocks on remote endpoints. Enqueue never
// blocks: jobs are dropped when the dispatcher is shut down, the user already
// has maxPerUser deliveries queued or running, or the queue is full.
type WebhookDispatcher struct {
	goFn     func(id string, fn func(ctx context.Context))
	isClosed func() bool
	sendFn   func(context.Context, string, []byte) error

	workers    int
	maxPerUser int
	queue      chan webhookJob

	startOnce sync.Once

	mu       sync.Mutex
	inFlight map[string]int
}

// NewWebhookDispatcher returns a dispatcher whose supervisor goroutine is
// tracked by mgr, so mgr.Shutdown cancels and waits for all workers.
// Non-positive sizes are raised to 1.
func NewWebhookDispatcher(mgr *shutdown.Manager, workers, queueCap, maxPerUser int, sendFn func(context.Context, string, []byte) error) *WebhookDispatcher {
	return newWebhookDispatcher(mgr.Go, mgr.IsClosed, workers, queueCap, maxPerUser, sendFn)
}

func newWebhookDispatcher(
	goFn func(id string, fn func(ctx context.Context)),
	isClosed func() bool,
	workers, queueCap, maxPerUser int,
	sendFn func(context.Context, string, []byte) error,
) *WebhookDispatcher {
	return &WebhookDispatcher{
		goFn:       goFn,
		isClosed:   isClosed,
		sendFn:     sendFn,
		workers:    max(workers, 1),
		maxPerUser: max(maxPerUser, 1),
		queue:      make(chan webhookJob, max(queueCap, 1)),
		inFlight:   make(map[string]int),
	}
}

// defaultWebhookDispatcher is the process-wide dispatcher. It registers with
// the package-level shutdown manager on first use and sends through the
// default webhook policy.
var defaultWebhookDispatcher = newWebhookDispatcher(
	shutdown.Go, shutdown.IsClosed,
	defaultWebhookWorkers, defaultWebhookQueueCap, defaultWebhookMaxPerUser,
	SendWebhookContext,
)

// Enqueue schedules a webhook delivery without blocking. It returns false
// when the job was dropped.
func (d *WebhookDispatcher) Enqueue(userID, ruleID, webhookURL string, payload []byte) bool {
	if d.isClosed() {
		return false
	}
	d.startOnce.Do(d.start)

	d.mu.Lock()
	if d.inFlight[userID] >= d.maxPerUser {
		d.mu.Unlock()
		slog.Warn("webhook dropped: per-user concurrency limit", "user_id", userID, "rule_id", ruleID, "limit", d.maxPerUser)
		return false
	}
	d.inFlight[userID]++
	d.mu.Unlock()

	job := webhookJob{userID: userID, ruleID: ruleID, url: webhookURL, payload: payload}
	select {
	case d.queue <- job:
		return true
	default:
		d.decrementInFlight(userID)
		slog.Warn("webhook dropped: queue full", "user_id", userID, "rule_id", ruleID)
		return false
	}
}

// start launches a single supervisor through the shutdown manager. The
// supervisor owns all workers and returns only after every worker exited,
// so one cancellation stops and drains the whole pool.
func (d *WebhookDispatcher) start() {
	d.goFn(webhookDispatcherID, func(ctx context.Context) {
		var wg sync.WaitGroup
		for range d.workers {
			wg.Go(func() { d.worker(ctx) })
		}
		wg.Wait()
		d.dropQueued()
	})
}

func (d *WebhookDispatcher) worker(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case job := <-d.queue:
			d.run(ctx, job)
		}
	}
}

// run delivers one job. The in-flight slot is released on every exit path,
// including a panic in sendFn, which is recovered to keep the worker alive.
func (d *WebhookDispatcher) run(ctx context.Context, job webhookJob) {
	defer d.decrementInFlight(job.userID)
	defer func() {
		if r := recover(); r != nil {
			slog.Error("webhook worker panic", "user_id", job.userID, "rule_id", job.ruleID, "panic", r)
		}
	}()

	jobCtx, cancel := context.WithTimeout(ctx, webhookJobTimeout)
	defer cancel()
	if err := d.sendFn(jobCtx, job.url, job.payload); err != nil {
		slog.Warn("webhook failed", "user_id", job.userID, "rule_id", job.ruleID, "error", err)
	}
}

// dropQueued releases the in-flight slots of jobs still queued after all
// workers stopped, so the accounting does not leak on shutdown.
func (d *WebhookDispatcher) dropQueued() {
	for {
		select {
		case job := <-d.queue:
			d.decrementInFlight(job.userID)
		default:
			return
		}
	}
}

func (d *WebhookDispatcher) decrementInFlight(userID string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if n := d.inFlight[userID]; n <= 1 {
		delete(d.inFlight, userID)
	} else {
		d.inFlight[userID] = n - 1
	}
}

// inFlightCount returns the number of queued or running jobs for userID.
func (d *WebhookDispatcher) inFlightCount(userID string) int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.inFlight[userID]
}
