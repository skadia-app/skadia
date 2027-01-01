package importer

import (
	"slices"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

// ConflictStrategy steuert was bei Duplikat-Erkennung passiert.
type ConflictStrategy string

const (
	StrategyEnrichMissing ConflictStrategy = model.ImportEnrichMissing // Default
	StrategyReplaceAll    ConflictStrategy = model.ImportReplaceAll
	StrategySkip          ConflictStrategy = model.ImportSkip
)

// DuplicateMatch ist ein sicheres Duplikat (Tier-1, hohe Konfidenz).
type DuplicateMatch struct {
	ExistingActivityID string
	Confidence         string   // "hash" | "platform_id" | "gps_identity"
	MissingFields      []string // Felder die in der bestehenden Aktivität fehlen/0 sind
}

// FusionCandidate ist ein unsicheres Duplikat (Tier-2, zwei verschiedene Geräte).
type FusionCandidate struct {
	ActivityIDA string
	ActivityIDB string
	// OverlapPercent is the mutual route coverage min(A→B, B→A) in percent.
	// It can lie below the candidate threshold: a pair qualifies when either
	// track covers the other, but only mutually covering pairs are grouped
	// automatically.
	OverlapPercent float64
	FieldRichnessA int
	FieldRichnessB int
	TimeDiffSec    float64
}

// ImportOptions steuert den selektiven Import (Kategorien, Datumsbereich, Strategie).
type ImportOptions struct {
	Categories       []string // nil = alle Kategorien
	DateFrom         *time.Time
	DateUntil        *time.Time // exclusive
	ConflictStrategy ConflictStrategy
	// IncludeDeleted imports recordings again whose activities were deleted.
	// Only the Garmin export leaves them out otherwise.
	IncludeDeleted bool
}

// InDateRange reports whether an activity that started at t is selected.
func (o ImportOptions) InDateRange(t time.Time) bool {
	return (o.DateFrom == nil || !t.Before(*o.DateFrom)) && (o.DateUntil == nil || t.Before(*o.DateUntil))
}

// HasCategory prüft ob eine Kategorie in den Options enthalten ist.
// nil Options oder leere Categories = alle Kategorien erlaubt.
func (o *ImportOptions) HasCategory(name string) bool {
	if o == nil || len(o.Categories) == 0 {
		return true
	}
	return slices.Contains(o.Categories, name)
}
