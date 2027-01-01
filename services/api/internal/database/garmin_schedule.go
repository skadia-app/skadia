package database

import (
	"strconv"
	"time"

	"github.com/google/uuid"
)

// When to fetch the activities of a Garmin account. These methods only change
// the connection in memory. Its row is locked meanwhile, and c.now is the time of
// the database right after that.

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

// garminDueSQL holds for a connection c whose account u has to be fetched now.
var garminDueSQL = `c.selection_confirmed AND NOT c.paused AND c.key_rejections < ` + strconv.Itoa(garminKeyAttempts) + ` AND u.is_active AND u.deleted_at IS NULL
	AND (c.throttled_until IS NULL OR c.throttled_until <= clock_timestamp()) AND c.next_fetch_at <= clock_timestamp()`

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
	}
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

// FetchDue tells that there is something to fetch since the connection was read
// for a change.
func (c *GarminConnection) FetchDue() bool {
	return c.Confirmed && !c.Paused && !c.NeedsKey() && c.NextFetchAt != nil && !c.NextFetchAt.After(c.now)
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
	c.after(c.backoff())
	if c.Counts == nil || c.Counts.Missing == 0 {
		c.NewActivities = 0
	}
}

// settled counts an entry that is no longer missing.
func (c *GarminConnection) settled(present, created bool) {
	c.failures, c.throttles = 0, 0
	if present && created {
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

func (c *GarminConnection) after(wait time.Duration) {
	next := c.now.Add(wait)
	c.NextFetchAt = &next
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

// finish notes how the fetch ended that began at started, and when the next one
// is due. retry is when a failed entry can be tried again, nil for never.
func (c *GarminConnection) finish(end GarminFetchEnd, problem string, started time.Time, retry *time.Time) {
	c.Problem = problem
	if end != GarminFetchDone && end != GarminFetchDisrupted {
		c.failures = max(0, c.failures-1)
	}
	switch end {
	case GarminFetchDone:
		c.failures, c.throttles, c.FetchedAt = 0, 0, &c.now
		c.NextFetchAt = c.regularly(started)
		if retry != nil && (c.NextFetchAt == nil || retry.Before(*c.NextFetchAt)) {
			c.NextFetchAt = retry
		}
		if c.Counts != nil && c.Counts.Missing > 0 {
			c.NextFetchAt = &c.now
		}
	case GarminFetchDisrupted:
		c.failures = max(1, c.failures)
		c.after(c.backoff())
	case GarminFetchThrottled, GarminFetchShutdown:
		c.NextFetchAt = &c.now
	case GarminFetchKeyRejected:
		c.keyRejections++
		if c.after(garminKeyBackoff); c.NeedsKey() {
			c.NextFetchAt = nil
		}
	case GarminFetchKeyUnreadable:
		c.after(time.Hour)
	case GarminFetchWaits:
		c.after(garminFirstBackoff)
	case GarminFetchCancelled:
		c.NextFetchAt = c.regularly(started)
		if earliest := c.now.Add(garminFirstBackoff); c.NextFetchAt != nil && c.NextFetchAt.Before(earliest) {
			c.NextFetchAt = &earliest
		}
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
