package model

import (
	"strings"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/calendar"
)

// DateOnly is a time.Time that marshals/unmarshals as "YYYY-MM-DD" in JSON.
type DateOnly struct{ time.Time }

func (d DateOnly) MarshalJSON() ([]byte, error) {
	if d.IsZero() {
		return []byte("null"), nil
	}
	return []byte(`"` + d.Format("2006-01-02") + `"`), nil
}

func (d *DateOnly) UnmarshalJSON(b []byte) error {
	s := strings.Trim(string(b), `"`)
	if s == "null" || s == "" {
		return nil
	}
	// Accept both "2006-01-02" and full RFC3339
	t, err := time.Parse("2006-01-02", s)
	if err != nil {
		t, err = time.Parse(time.RFC3339, s)
		if err != nil {
			return err
		}
	}
	d.Time = t
	return nil
}

// User represents a Skadia user.
type User struct {
	ID          string  `json:"id"`
	Username    string  `json:"username"`
	DisplayName *string `json:"display_name,omitempty"`
	Email       *string `json:"email,omitempty"`
	IsAdmin     bool    `json:"is_admin"`
	IsActive    bool    `json:"is_active"`
	Locale      string  `json:"locale"`
	Units       string  `json:"units"`
	// Currency is offered for new amounts; without one the user chooses each time.
	Currency  *string   `json:"currency,omitempty"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`

	// Auth fields (Go-native)
	PasswordHash      *string    `json:"-"`
	EmailVerified     bool       `json:"email_verified"`
	RegistrationSrc   *string    `json:"registration_source,omitempty"`
	PasswordChangedAt *time.Time `json:"-"`
	LastLoginAt       *time.Time `json:"last_login_at,omitempty"`
	FailedLoginCount  int        `json:"-"`
	LoginDelayUntil   *time.Time `json:"-"`

	// Auth UI gaps (migration 000231)
	DeletedAt          *time.Time `json:"-"`
	MustChangePassword bool       `json:"-"`
	PendingEmail       *string    `json:"-"`
	Timezone           string     `json:"timezone"`
	PendingApproval    bool       `json:"-"`
	// SessionGeneration goes up when all sessions of the account end.
	SessionGeneration int `json:"-"`
}

// MeResponse is the JSON shape returned by GET /auth/me.
type MeResponse struct {
	AccountToday       string                    `json:"account_today"`
	DatePresets        map[string]calendar.Range `json:"date_presets"`
	UserID             string                    `json:"user_id"`
	Username           string                    `json:"username"`
	DisplayName        *string                   `json:"display_name,omitempty"`
	Email              *string                   `json:"email,omitempty"`
	IsAdmin            bool                      `json:"is_admin"`
	EmailVerified      bool                      `json:"email_verified"`
	HasPassword        bool                      `json:"has_password"`
	MustChangePassword bool                      `json:"must_change_password"`
	RegistrationSource *string                   `json:"registration_source,omitempty"`
	Locale             string                    `json:"locale"`
	Units              string                    `json:"units"`
	Currency           *string                   `json:"currency"`
	Timezone           string                    `json:"timezone"`
}

// UserProfile holds physiological data for training zone calculations.
type UserProfile struct {
	BirthDate        *DateOnly `json:"birth_date,omitempty"`
	Gender           string    `json:"gender"`
	HeightCm         *int      `json:"height_cm,omitempty"`
	WeightKg         *float32  `json:"weight_kg,omitempty"`
	FtpW             *int      `json:"ftp_w,omitempty"`
	LthrBpm          *int      `json:"lthr_bpm,omitempty"`
	MaxHrBpm         *int      `json:"max_hr_bpm,omitempty"`
	RestingHrBpm     *int      `json:"resting_hr_bpm,omitempty"`
	MaxHrFormulaBpm  *int      `json:"max_hr_formula,omitempty"`
	MaxHrDetectedBpm *int      `json:"max_hr_detected,omitempty"`
	EffectiveMaxHr   int       `json:"effective_max_hr"`
}

// EffectiveMaxHR returns the best available max heart rate estimate.
// Priority: manual override > detected from data > Tanaka formula > default 220.
func (p *UserProfile) EffectiveMaxHR() int {
	if p.MaxHrBpm != nil && *p.MaxHrBpm > 0 {
		return *p.MaxHrBpm
	}
	if p.MaxHrDetectedBpm != nil && *p.MaxHrDetectedBpm > 0 {
		return *p.MaxHrDetectedBpm
	}
	if p.MaxHrFormulaBpm != nil && *p.MaxHrFormulaBpm > 0 {
		return *p.MaxHrFormulaBpm
	}
	return 220
}

// EffectiveLTHR returns the best available LTHR from profile data.
// Priority: manual > 88% of EffectiveMaxHR.
func (p *UserProfile) EffectiveLTHR() int {
	if v := p.ThresholdHeartRate(); v > 0 {
		return v
	}
	return int(float64(p.EffectiveMaxHR()) * 0.88)
}

// EffectiveRestingHR returns resting HR or a default of 60.
func (p *UserProfile) EffectiveRestingHR() int {
	if p.RestingHrBpm != nil && *p.RestingHrBpm > 0 {
		return *p.RestingHrBpm
	}
	return 60
}

const DefaultFTP = 200

// ProfileFTP returns the fallback for sports without power zones.
func (p *UserProfile) ProfileFTP() (watts int, explicit bool) {
	if p != nil && p.FtpW != nil && *p.FtpW > 0 {
		return *p.FtpW, true
	}
	return DefaultFTP, false
}

// ThresholdHeartRate returns zero when the sport's maximum must be used
// to estimate the threshold.
func (p *UserProfile) ThresholdHeartRate() int {
	if p.LthrBpm != nil && *p.LthrBpm > 0 {
		return *p.LthrBpm
	}
	return 0
}

// UserProfileUpdate is the PATCH request body for physiological profile.
type UserProfileUpdate struct {
	BirthDate    Optional[DateOnly] `json:"birth_date"`
	Gender       *string            `json:"gender,omitempty"`
	HeightCm     *int               `json:"height_cm,omitempty"`
	WeightKg     *float32           `json:"weight_kg,omitempty"`
	FtpW         Optional[int]      `json:"ftp_w"`
	LthrBpm      Optional[int]      `json:"lthr_bpm"`
	MaxHrBpm     Optional[int]      `json:"max_hr_bpm"`
	RestingHrBpm Optional[int]      `json:"resting_hr_bpm"`
}
