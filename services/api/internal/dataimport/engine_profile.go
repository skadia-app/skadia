package dataimport

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// runPhase1 reads data/profile.json and applies allow-listed fields to users.
func (e *Engine) runPhase1(ctx context.Context, input ImportInput, manifest *Manifest, result *ImportResult) (*restoredMapViewport, error) {
	rc, err := input.Source.OpenDataStream("data/profile.json")
	if err != nil {
		// Profile file is optional.
		return nil, nil
	}
	defer rc.Close()

	raw, err := io.ReadAll(rc)
	if err != nil {
		return nil, fmt.Errorf("read profile.json: %w", err)
	}

	profile, err := decodeProfile(raw)
	if err != nil {
		return nil, fmt.Errorf("decode profile.json: %w", err)
	}

	var pending *restoredMapViewport
	// Validate before applying any profile fields. Old exports without the field
	// preserve the target preference; explicit null clears it.
	if value, present := profile["map_viewport"]; present {
		raw, err := json.Marshal(value)
		if err != nil {
			return nil, fmt.Errorf("invalid map viewport in profile")
		}
		viewport, err := model.ParseMapViewport(raw)
		if err != nil {
			return nil, fmt.Errorf("invalid map viewport in profile")
		}
		if viewport == nil {
			profile["map_viewport"] = nil
		} else {
			// Numeric own-layer IDs belong to the source installation. Until Phase 2
			// proves a target-owned replacement, keep the position with a neutral base.
			pending = newRestoredMapViewport(viewport)
			if pending != nil {
				viewport = &pending.fallback
			}
			normalized, err := json.Marshal(viewport)
			if err != nil {
				return nil, fmt.Errorf("encode map viewport in profile")
			}
			profile["map_viewport"] = normalized
		}
	}

	// An archive contains the complete map. Older archives without this
	// field leave the target account's overrides unchanged.
	if value, present := profile["sport_colors"]; present {
		colors, _ := value.(map[string]any)
		if err := model.ValidateSportColors(colors, false); err != nil {
			return nil, fmt.Errorf("invalid sport colors in profile: %w", err)
		}
	}

	// An unknown zone would break every query that groups by local day.
	if zone, present := profile["timezone"]; present {
		name, _ := zone.(string)
		if err := database.CheckTimeZone(ctx, e.DB, name); errors.Is(err, database.ErrUnknownTimeZone) {
			slog.Warn("profile import: unknown time zone left out", "user_id", input.TargetUserID)
			result.Warnings = append(result.Warnings, "the account time zone in the export is unknown — the current time zone was kept")
			delete(profile, "timezone")
		} else if err != nil {
			return nil, fmt.Errorf("check profile time zone: %w", err)
		}
	}

	// Build SET clause from allow-listed fields that are present in the export.
	setClauses := make([]string, 0, len(profileAllowList))
	args := make([]any, 0, len(profileAllowList)+2)
	args = append(args, input.TargetUserID) // $1

	n := 2
	for _, col := range profileAllowList {
		val, ok := profile[col]
		if !ok {
			continue
		}
		val, err := restoreZoneProfileValue(col, val)
		if err != nil {
			return nil, fmt.Errorf("decode profile field %s: %w", col, err)
		}
		if col == "max_hr_detected_bpm" {
			// Keep the highest estimate, as when detecting HR from saved activities.
			// PostgreSQL GREATEST ignores NULL, preserving an existing value.
			setClauses = append(setClauses, fmt.Sprintf("max_hr_detected_bpm = GREATEST(max_hr_detected_bpm, $%d)", n))
		} else {
			setClauses = append(setClauses, fmt.Sprintf("%s = $%d", pgx.Identifier{col}.Sanitize(), n))
		}
		args = append(args, val)
		n++
	}

	if len(setClauses) == 0 {
		return nil, nil
	}

	// Also reset deleted_at so soft-deleted accounts are restored.
	setClauses = append(setClauses, "deleted_at = NULL")

	query := fmt.Sprintf(
		"UPDATE users SET %s WHERE id = $1",
		strings.Join(setClauses, ", "),
	)

	if _, err := e.DB.Exec(ctx, query, args...); err != nil {
		return nil, fmt.Errorf("update users profile: %w", err)
	}

	return pending, nil
}

func decodeProfile(raw []byte) (map[string]any, error) {
	var profile map[string]any
	objectErr := json.Unmarshal(raw, &profile)
	if objectErr == nil {
		return profile, nil
	}

	var rows []map[string]any
	if err := json.Unmarshal(raw, &rows); err != nil {
		return nil, objectErr
	}
	if len(rows) == 0 {
		return nil, nil
	}
	if len(rows) > 1 {
		return nil, fmt.Errorf("expected one user row, got %d", len(rows))
	}
	return rows[0], nil
}

// restoreZoneProfileValue supplies the database types of the three profile
// fields used by heart-rate zones. Other allow-listed fields keep their contract.
func restoreZoneProfileValue(column string, value any) (any, error) {
	if value == nil {
		return nil, nil
	}
	switch column {
	case "birth_date":
		text, ok := value.(string)
		if !ok {
			return nil, fmt.Errorf("expected a date string")
		}
		// DATE values from the normal exporter are RFC3339 UTC midnight.
		date, err := time.Parse(time.RFC3339, text)
		if err != nil {
			date, err = time.Parse(time.DateOnly, text)
		}
		if err != nil {
			return nil, fmt.Errorf("expected a calendar date")
		}
		year, month, day := date.Date()
		return pgtype.Date{Time: time.Date(year, month, day, 0, 0, 0, 0, time.UTC), Valid: true}, nil
	case "max_hr_bpm", "max_hr_detected_bpm", "resting_hr_bpm", "lthr_bpm", "ftp_w":
		number, ok := value.(float64) // decodeProfile uses encoding/json.
		if !ok || math.Trunc(number) != number || number < math.MinInt32 || number > math.MaxInt32 {
			return nil, fmt.Errorf("expected an integer")
		}
		return int32(number), nil
	default:
		return value, nil
	}
}
