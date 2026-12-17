package dataimport

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/automation"
)

func deriveLegacySystemTagCode(name string) string {
	key := strings.ToLower(strings.TrimSpace(name))
	if key == "" {
		return ""
	}
	for _, spec := range automation.SystemTags {
		if strings.ToLower(spec.Name) == key {
			return spec.Code
		}
	}
	for _, spec := range automation.WeatherTagSpecs {
		if strings.ToLower(spec.Name) == key {
			return spec.Code
		}
	}
	return ""
}

// inferLegacySystemTagCode derives a system_code only for pre-system_code
// backups where the system_code column/key was omitted from the export.
// Modern backups carrying an explicit "system_code": null preserve uncoded
// rows independently. For pre-column backups, legacy automatic "Wettkampf"
// rows (is_auto=true, is_system=false) are consolidated into system_code="race"
// matching migration 000441.
func inferLegacySystemTagCode(name string, isSystem, isAuto, hasExplicitSystemCode bool) (code string, promotedLegacyAutoRace bool) {
	if hasExplicitSystemCode {
		return "", false
	}
	if isSystem {
		return deriveLegacySystemTagCode(name), false
	}
	if isAuto && strings.ToLower(strings.TrimSpace(name)) == "wettkampf" {
		return "race", true
	}
	return "", false
}

func tagNameExistsTx(ctx context.Context, tx pgx.Tx, userID, name string) (bool, error) {
	var exists bool
	if err := tx.QueryRow(ctx,
		`SELECT EXISTS(SELECT 1 FROM tags WHERE user_id = $1 AND name = $2)`,
		userID, name,
	).Scan(&exists); err != nil {
		return false, fmt.Errorf("check tag name collision: %w", err)
	}
	return exists, nil
}

func disambiguateImportedCustomTagName(ctx context.Context, tx pgx.Tx, userID, baseName string, reservedNames map[string]bool) (string, error) {
	exists, err := tagNameExistsTx(ctx, tx, userID, baseName)
	if err != nil || !exists {
		return baseName, err
	}
	for i := range 1000 {
		var candidate string
		if i == 0 {
			candidate = baseName + " (Import)"
		} else {
			candidate = fmt.Sprintf("%s (Import %d)", baseName, i+1)
		}
		if reservedNames[candidate] {
			continue
		}
		taken, err := tagNameExistsTx(ctx, tx, userID, candidate)
		if err != nil {
			return "", err
		}
		if !taken {
			return candidate, nil
		}
	}
	return "", fmt.Errorf("disambiguate imported tag %q: no free name available", baseName)
}

func disambiguateImportedSystemTagName(ctx context.Context, tx pgx.Tx, userID, baseName, systemCode string, reservedNames map[string]bool) (string, error) {
	exists, err := tagNameExistsTx(ctx, tx, userID, baseName)
	if err != nil || !exists {
		return baseName, err
	}
	candidates := []string{
		baseName + " (System)",
		fmt.Sprintf("%s (%s)", baseName, systemCode),
	}
	for _, candidate := range candidates {
		if reservedNames[candidate] {
			continue
		}
		taken, err := tagNameExistsTx(ctx, tx, userID, candidate)
		if err != nil {
			return "", err
		}
		if !taken {
			return candidate, nil
		}
	}
	for i := 2; i <= 1000; i++ {
		candidate := fmt.Sprintf("%s (%s-%d)", baseName, systemCode, i)
		if reservedNames[candidate] {
			continue
		}
		taken, err := tagNameExistsTx(ctx, tx, userID, candidate)
		if err != nil {
			return "", err
		}
		if !taken {
			return candidate, nil
		}
	}
	return "", fmt.Errorf("disambiguate imported system tag %q: no free name available", baseName)
}
