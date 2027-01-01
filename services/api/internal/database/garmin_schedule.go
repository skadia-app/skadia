package database

import (
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
)

// When to fetch from a Garmin account. These methods only change the connection
// in memory. Its row is locked meanwhile, and c.now is the time of the database
// right after that.

const (
	garminShortestWait = time.Minute
	garminUnstatedWait = 15 * time.Minute
	garminUnstatedMost = 6 * time.Hour
	garminLongestWait  = 24 * time.Hour

	garminFirstBackoff = 5 * time.Minute
	garminLastBackoff  = time.Hour
	garminKeyBackoff   = 10 * time.Minute

	// garminKeyAttempts is how often in a row Garmin has to reject a key until
	// only another one helps.
	garminKeyAttempts = 2
)

// garminDueSQL holds for a connection c whose account u has to be fetched now. Kinds
// of health values that only a newer server fetches do not count, because nothing
// here would ever move their time.
var garminDueSQL = `NOT c.paused AND c.key_rejections < ` + strconv.Itoa(garminKeyAttempts) + ` AND u.is_active AND u.deleted_at IS NULL
	AND (c.throttled_until IS NULL OR c.throttled_until <= clock_timestamp())
	AND (c.selection_confirmed AND c.next_fetch_at <= clock_timestamp()
	  OR EXISTS (SELECT 1 FROM garmin_health h WHERE h.user_id = c.user_id AND h.due_at <= clock_timestamp() AND h.kind IN (` + garminKindsSQL() + `)))`

func garminKindsSQL() string {
	quoted := make([]string, len(GarminHealthKinds))
	for i, kind := range GarminHealthKinds {
		quoted[i] = "'" + string(kind) + "'"
	}
	return strings.Join(quoted, ",")
}

// garminRetries is how long after an attempt an entry is tried again. After one
// more that is over.
var garminRetries = []time.Duration{time.Hour, 6 * time.Hour, 24 * time.Hour}

// GarminWait returns how long to ask Garmin for nothing. stated is what Garmin
// said or 0, and before how often in a row it had not said anything.
func GarminWait(stated time.Duration, before int) time.Duration {
	if stated > 0 {
		return min(max(stated, garminShortestWait), garminLongestWait)
	}
	return doubled(garminUnstatedWait, garminUnstatedMost, before)
}

// doubled returns first, doubled the given times but at most last.
func doubled(first, last time.Duration, times int) time.Duration {
	for range times {
		if first *= 2; first >= last {
			return last
		}
	}
	return first
}

// acted notes an action of the account: a running fetch stops after the current
// recording, and the next one is due at once.
func (c *GarminConnection) acted() {
	c.Change = uuid.NewString()
	if !c.Paused {
		c.failures, c.throttles, c.Problem, c.NextFetchAt = 0, 0, "", &c.now
		for i := range c.Health {
			h := &c.Health[i]
			if h.ReadAt = nil; h.Problem != "" {
				h.Problem, h.RetryAt = "", nil
			}
		}
	}
	c.scheduleHealth(c.now)
}

// ReplaceKey stores another key of the same Garmin account.
func (c *GarminConnection) ReplaceKey(sealed string, expires *time.Time) {
	c.EncryptedKey, c.KeyExpiresOn = sealed, expires
	c.keyRejections, c.toldKey, c.toldExpiry = 0, false, false
	c.Problem = ""
}

// keyWorks notes that Garmin accepted the key. If it had not before, a list that
// the account asked for makes the next fetch due at once.
func (c *GarminConnection) keyWorks(asked bool) {
	if c.keyRejections > 0 && asked {
		c.Problem, c.NextFetchAt = "", &c.now
	}
	c.keyRejections, c.toldKey = 0, false
}

// NextFetch returns when the next fetch is due, nil if it waits for the account.
func (c *GarminConnection) NextFetch() *time.Time {
	if c.Paused || c.NeedsKey() {
		return nil
	}
	var next *time.Time
	if c.Confirmed {
		next = c.NextFetchAt
	}
	for _, h := range c.Health {
		next = earlier(next, h.dueAt)
	}
	return next
}

// FetchDue tells that there is something to fetch since the connection was read
// for a change.
func (c *GarminConnection) FetchDue() bool {
	next := c.NextFetch()
	return next != nil && !next.After(c.now)
}

// NeedsKey tells that only another key helps.
func (c *GarminConnection) NeedsKey() bool { return c.keyRejections >= garminKeyAttempts }

// throttle has nothing ask Garmin for a while. It never shortens an earlier wait.
func (c *GarminConnection) throttle(stated time.Duration) {
	until := c.now.Add(GarminWait(stated, c.throttles))
	if stated <= 0 {
		c.throttles++
	}
	if c.ThrottledUntil == nil || until.After(*c.ThrottledUntil) {
		c.ThrottledUntil = &until
	}
}

// begin reserves the connection for a fetch. If it breaks off without a word,
// this stays and counts as a failure.
func (c *GarminConnection) begin() {
	c.failures++
	c.countsAnew = c.Counts == nil || c.Counts.Missing == 0
	retry := c.now.Add(c.backoff())
	if c.Activities = c.Confirmed && c.NextFetchAt != nil && !c.NextFetchAt.After(c.now); c.Activities {
		c.NextFetchAt = &retry
	}
	c.scheduleHealth(retry)
}

// settled counts an entry that is no longer missing.
func (c *GarminConnection) settled(present, created bool) {
	c.failures, c.throttles = 0, 0
	if present && created {
		if c.countsAnew {
			c.NewActivities, c.countsAnew = 0, false
		}
		c.NewActivities++
	}
	if c.Counts == nil {
		return
	}
	c.Counts.Missing = max(0, c.Counts.Missing-1)
	if present {
		c.Counts.Present++
	} else {
		c.Counts.Skipped++
	}
}

func (c *GarminConnection) backoff() time.Duration {
	return doubled(garminFirstBackoff, garminLastBackoff, c.failures-1)
}

// GarminFetchEnd is how a fetch ended.
type GarminFetchEnd int

const (
	// GarminFetchDone means that the fetch did what it could. Something can
	// still be missing because it ran long enough.
	GarminFetchDone GarminFetchEnd = iota
	// GarminFetchDisrupted means that Garmin or Skadia did not work.
	GarminFetchDisrupted
	GarminFetchThrottled
	GarminFetchKeyRejected
	GarminFetchKeyUnreadable
	// GarminFetchWaits means that another import of the account runs.
	GarminFetchWaits
	GarminFetchShutdown
	// GarminFetchCancelled means that the account cancelled this fetch only.
	GarminFetchCancelled
)

// The problems that a connection names.
const (
	GarminProblemUnavailable   = "unavailable"    // Garmin does not answer as expected
	GarminProblemThrottled     = "throttled"      // Garmin asked for fewer requests
	GarminProblemKeyRejected   = "key_rejected"   // Garmin does not accept the key
	GarminProblemKeyUnreadable = "key_unreadable" // the stored key cannot be decrypted
	GarminProblemNoMasterKey   = "no_encryption_key"
	GarminProblemStorage       = "storage"      // Skadia could not store something
	GarminProblemOtherImport   = "other_import" // another import of the account runs
)

// finish notes how the fetch ended that began with the connection fetch, and when
// the next one is due. retry is when a failed entry can be tried again, nil for
// never.
func (c *GarminConnection) finish(end GarminFetchEnd, problem string, fetch *GarminConnection, retry *time.Time) {
	c.Problem = problem
	if end != GarminFetchDone && end != GarminFetchDisrupted {
		c.failures = max(0, c.failures-1)
	}
	var wait time.Duration
	switch end {
	case GarminFetchDone:
		c.failures, c.throttles = 0, 0
	case GarminFetchDisrupted:
		c.failures = max(1, c.failures)
		wait = c.backoff()
	case GarminFetchKeyRejected:
		c.keyRejections++
		wait = garminKeyBackoff
	case GarminFetchKeyUnreadable:
		wait = time.Hour
	case GarminFetchWaits, GarminFetchCancelled:
		wait = garminFirstBackoff
	case GarminFetchThrottled, GarminFetchShutdown:
	}
	earliest := c.now.Add(wait)
	c.scheduleHealth(earliest)
	if !fetch.Activities {
		return
	}
	switch {
	case fetch.ActivitiesDone:
		c.FetchedAt = &c.now
		c.NextFetchAt = earlier(c.regularly(fetch.now), retry)
		if c.Counts != nil && c.Counts.Missing > 0 {
			c.NextFetchAt = &c.now
		}
	case end == GarminFetchCancelled:
		c.NextFetchAt = c.regularly(fetch.now)
	case c.NeedsKey():
		c.NextFetchAt = nil
	default:
		c.NextFetchAt = &earliest
	}
	if c.NextFetchAt != nil && c.NextFetchAt.Before(earliest) {
		c.NextFetchAt = &earliest
	}
}

// regularly returns when the next fetch is due after one that began at started,
// nil if only on request.
func (c *GarminConnection) regularly(started time.Time) *time.Time {
	if c.IntervalMinutes == 0 {
		return nil
	}
	return new(started.Add(time.Duration(c.IntervalMinutes) * time.Minute))
}
