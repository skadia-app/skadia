// Package garminconnect connects accounts to their own Garmin account and finds
// out which of its activities they do not have. No lock is held and no
// transaction open while it asks Garmin.
package garminconnect

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/garminapi"
	"github.com/skadia-app/skadia/services/api/internal/secretstore"
)

var (
	ErrOtherAccount = errors.New("the key belongs to another Garmin account")
	// ErrUnknownAccount means that the Garmin account has no activity that would
	// tell whose it is.
	ErrUnknownAccount = errors.New("the Garmin account of the key cannot be told")
	ErrUnreadableKey  = errors.New("the stored Garmin key cannot be decrypted")
)

// WaitError means that Garmin is not to be asked before Until.
type WaitError struct{ Until time.Time }

func (e *WaitError) Error() string {
	return "garmin: no requests until " + e.Until.UTC().Format(time.RFC3339)
}

// Service is safe for concurrent use.
type Service struct {
	DB      *database.DB
	Garmin  *garminapi.Client
	Secrets *secretstore.Ring
}

// Connect checks the key with Garmin and stores it. expires is nil if unknown,
// since the first day to import or the zero time. health has all kinds of health
// values fetched.
func (s Service) Connect(ctx context.Context, userID, key string, expires *time.Time, since time.Time, health bool) error {
	if _, err := s.DB.GetGarminConnection(ctx, userID); err == nil {
		return database.ErrGarminConnected
	} else if !errors.Is(err, database.ErrGarminNotConnected) {
		return err
	}
	c := database.GarminConnection{KeyExpiresOn: expires, Since: since}
	var err error
	if c.OwnerID, err = s.owner(ctx, userID, nil, key); err != nil {
		return err
	}
	if c.EncryptedKey, err = s.Secrets.Seal(secretstore.GarminKey(userID), key); err != nil {
		return fmt.Errorf("encrypt Garmin key: %w", err)
	}
	return s.DB.CreateGarminConnection(ctx, userID, c, health)
}

// ReplaceKey stores another key of the same Garmin account.
func (s Service) ReplaceKey(ctx context.Context, userID, key string, expires *time.Time) (*database.GarminConnection, error) {
	c, err := s.DB.GetGarminConnection(ctx, userID)
	if err != nil {
		return nil, err
	}
	owner, err := s.owner(ctx, userID, c, key)
	if err != nil {
		return nil, err
	}
	sealed, err := s.Secrets.Seal(secretstore.GarminKey(userID), key)
	if err != nil {
		return nil, fmt.Errorf("encrypt Garmin key: %w", err)
	}
	return s.DB.UpdateGarminConnection(ctx, userID, func(now *database.GarminConnection) error {
		switch {
		case now.ID != c.ID:
			return database.ErrGarminOutdated
		case now.OwnerID == nil:
			now.OwnerID = owner
		case owner == nil:
			return ErrUnknownAccount
		case *owner != *now.OwnerID:
			return ErrOtherAccount
		}
		now.ReplaceKey(sealed, expires)
		return nil
	})
}

// Comparison is Garmin's list since a day, compared with the account.
type Comparison struct {
	Connection *database.GarminConnection
	Since      time.Time
	Present    int
	// Missing, Failed and Skipped are entries, the newest first.
	Missing, Failed, Skipped []garminapi.Activity
	// tried has the entries that failed before, also those that are due again.
	tried map[int64]time.Time
}

// Compare reads Garmin's list and stores what it finds out. If nothing is
// missing, that confirms the selection.
func (s Service) Compare(ctx context.Context, userID string) (*Comparison, error) {
	c, err := s.DB.GetGarminConnection(ctx, userID)
	if err != nil {
		return nil, err
	}
	key, err := s.key(userID, c)
	if err != nil {
		return nil, err
	}
	var list []garminapi.Activity
	since := c.ListedSince()
	if err := s.ask(ctx, userID, c, key, func(session *garminapi.Session) (err error) {
		list, err = readList(ctx, session, since)
		return err
	}); err != nil {
		return nil, err
	}
	return s.settle(ctx, userID, c, since, "", list)
}

func (s Service) key(userID string, c *database.GarminConnection) (string, error) {
	key, err := s.Secrets.Open(secretstore.GarminKey(userID), c.EncryptedKey)
	if err != nil && !errors.Is(err, secretstore.ErrNoKey) {
		err = fmt.Errorf("%w: %w", ErrUnreadableKey, err)
	}
	return key, err
}

// settle compares the list since a day with the account and stores what that
// shows. change is that of a fetch, empty for a comparison the account asked for.
func (s Service) settle(ctx context.Context, userID string, c *database.GarminConnection, since time.Time, change string, list []garminapi.Activity) (*Comparison, error) {
	known, err := s.DB.GetGarminKnown(ctx, userID)
	if err != nil {
		return nil, err
	}
	found := compare(list, known, time.Now())
	findings := database.GarminFindings{ConnectionID: c.ID, Since: since, Change: change, Linked: found.linked, Deleted: found.deleted, Wanted: known.Wanted, Settled: found.settled}
	result := &Comparison{Since: since, tried: known.Failed}
	for i, a := range list {
		if findings.OwnerID == nil {
			findings.OwnerID = a.OwnerID
		}
		switch found.states[i] {
		case present:
			result.Present++
		case skipped:
			result.Skipped = append(result.Skipped, a)
		case failed:
			result.Failed = append(result.Failed, a)
		case missing:
			result.Missing = append(result.Missing, a)
		}
	}
	findings.Counts = database.GarminCounts{Present: result.Present, Missing: len(result.Missing), Failed: len(result.Failed), Skipped: len(result.Skipped)}
	if result.Connection, err = s.DB.SaveGarminFindings(ctx, userID, findings); err != nil {
		return nil, err
	}
	s.storeIDs(ctx, userID, list, known, found.linked)
	return result, nil
}

// storeIDs gives the activities of the listed entries their IDs.
func (s Service) storeIDs(ctx context.Context, userID string, list []garminapi.Activity, known *database.GarminKnown, linked map[int64]string) {
	activities, listed := map[int64]string{}, make([]int64, len(list))
	for i, a := range list {
		listed[i] = *a.ActivityID
		if activity := cmp.Or(linked[listed[i]], known.Linked[listed[i]]); activity != "" {
			activities[listed[i]] = activity
		}
	}
	s.DB.StoreGarminIDs(ctx, userID, activities, listed)
}

// readList returns the activities since a day, the newest first. Pages can
// shift while they are read: what is listed twice counts once, and what is
// missed is found the next time.
func readList(ctx context.Context, session *garminapi.Session, since time.Time) ([]garminapi.Activity, error) {
	var list []garminapi.Activity
	first, seen := since.Format(time.DateOnly), map[int64]bool{}
	for start := 0; ; start += garminapi.MaxPage {
		page, err := session.SearchActivities(ctx, garminapi.ActivitySearch{Start: start, Limit: garminapi.MaxPage, From: since})
		if err != nil {
			return nil, err
		}
		news := false
		for _, a := range page.Activities {
			if seen[*a.ActivityID] {
				continue
			}
			seen[*a.ActivityID], news = true, true
			if a.StartTimeLocal >= first {
				list = append(list, a)
			}
		}
		if len(page.Activities)+page.Unusable < garminapi.MaxPage {
			return list, nil
		}
		if !news {
			return nil, fmt.Errorf("%w: the same page again", garminapi.ErrUnexpected)
		}
	}
}

// owner checks a key and returns whose it is, nil if the account has no
// activity.
func (s Service) owner(ctx context.Context, userID string, c *database.GarminConnection, key string) (owner *int64, err error) {
	err = s.ask(ctx, userID, c, key, func(session *garminapi.Session) error {
		page, err := session.SearchActivities(ctx, garminapi.ActivitySearch{Limit: 20})
		for _, a := range page.Activities {
			if owner == nil {
				owner = a.OwnerID
			}
		}
		return err
	})
	return owner, err
}

// ask keeps to the time that Garmin asked to wait, and notes a new one. c is
// nil without a connection.
func (s Service) ask(ctx context.Context, userID string, c *database.GarminConnection, key string, read func(*garminapi.Session) error) error {
	if c != nil && c.ThrottledUntil != nil && c.ThrottledUntil.After(time.Now()) {
		return &WaitError{*c.ThrottledUntil}
	}
	session, err := s.Garmin.Open(ctx, key)
	if err == nil {
		err = read(session)
	}
	throttled, ok := errors.AsType[*garminapi.ThrottledError](err)
	if !ok {
		return err
	}
	if c == nil {
		return &WaitError{time.Now().Add(database.GarminWait(throttled.Wait, 0))}
	}
	until, err := s.DB.ThrottleGarmin(ctx, userID, c.ID, throttled.Wait)
	if err != nil {
		return err
	}
	return &WaitError{until}
}
