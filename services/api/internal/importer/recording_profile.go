package importer

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/importdiag"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

type profileValue[T comparable] struct {
	at    time.Time
	value T
}

func (v *profileValue[T]) offer(at time.Time, value T) {
	var zero T
	if value != zero && (v.value == zero || at.After(v.at)) {
		v.at, v.value = at, value
	}
}

// A batch belongs to one run of the activities module, never to the shared
// import service. Keep just the latest available value of each field.
type recordingProfiles struct {
	user string
	now  time.Time
	mu   sync.Mutex

	gender    profileValue[string]
	height    profileValue[int]
	birthDate profileValue[time.Time]
	weight    profileValue[float32]
	resting   profileValue[int]
	maximum   profileValue[int]
	threshold profileValue[int]
	cycling   profileValue[int]
	running   profileValue[int]
}

// A file has one date, even if a later leg crosses the year boundary.
func profileDate(now time.Time, sessions []*model.ActivityData) time.Time {
	var at time.Time
	for _, session := range sessions {
		if v := session.RecordingProfile; v != nil && (at.IsZero() || v.RecordedAt.Before(at)) {
			at = v.RecordedAt
		}
	}
	if at.Year() < 2000 || at.After(now) {
		return time.Time{} // undated values rank below every dated value
	}
	return at
}

func (p *recordingProfiles) add(sessions ...*model.ActivityData) {
	at := profileDate(p.now, sessions)
	cutoff := p.now.AddDate(-1, 0, 0)
	if cutoff.Month() != p.now.Month() { // February 29 normalized to March 1
		cutoff = cutoff.AddDate(0, 0, -1)
	}
	recent := !at.IsZero() && !at.Before(cutoff)
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, session := range sessions {
		v := session.RecordingProfile
		if v == nil {
			continue
		}
		p.gender.offer(at, v.Gender)
		p.height.offer(at, v.HeightCm)
		if !at.IsZero() && v.AgeYears >= 5 && v.AgeYears <= 110 {
			p.birthDate.offer(at, time.Date(at.Year()-v.AgeYears, 1, 1, 0, 0, 0, 0, time.UTC))
		}
		if !recent {
			continue
		}
		p.weight.offer(at, v.WeightKg)
		p.resting.offer(at, v.RestingHR)
		p.maximum.offer(at, v.MaxHR)
		p.threshold.offer(at, v.LTHR)
		// The parser separated the power targets by recorded sport before
		// an account could override the displayed sport.
		p.cycling.offer(at, v.FTP)
		p.running.offer(at, v.RunningFTP)
	}
}

func (p *recordingProfiles) fields() model.UserProfileImport {
	p.mu.Lock()
	defer p.mu.Unlock()
	return model.UserProfileImport{
		Gender: p.gender.value, HeightCm: p.height.value, BirthDate: p.birthDate.value,
		WeightKg: p.weight.value, RestingHR: p.resting.value, MaxHR: p.maximum.value,
		LTHR: p.threshold.value, FTP: p.cycling.value, RunningFTP: p.running.value,
	}
}

func (p *recordingProfiles) save(ctx context.Context, db *database.DB) {
	fields := p.fields()
	if fields == (model.UserProfileImport{}) {
		return
	}
	// A cancelled run still owns the recordings it already accepted.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	if err := db.SetUserProfileFieldsIfNull(ctx, p.user, &fields); err != nil {
		slog.Warn("set user profile fields failed", "reason", importdiag.LogReason(err))
	}
}

type profileBatchKey struct{}

// CollectRecordingProfiles delays filling the profile until the caller has
// finished importing activities. Defer the returned function on every exit.
func CollectRecordingProfiles(ctx context.Context, db *database.DB, userID string, skip bool) (context.Context, func()) {
	var batch *recordingProfiles
	if !skip {
		batch = &recordingProfiles{user: userID, now: time.Now().UTC()}
	}
	return context.WithValue(ctx, profileBatchKey{}, batch), func() {
		if batch != nil {
			batch.save(ctx, db)
		}
	}
}

func (s *Service) recordProfile(ctx context.Context, userID string, sessions ...*model.ActivityData) {
	if batch, ok := ctx.Value(profileBatchKey{}).(*recordingProfiles); ok {
		if batch != nil && batch.user == userID {
			batch.add(sessions...)
		}
		return
	}
	p := recordingProfiles{user: userID, now: time.Now().UTC()}
	p.add(sessions...)
	p.save(ctx, s.DB)
}
