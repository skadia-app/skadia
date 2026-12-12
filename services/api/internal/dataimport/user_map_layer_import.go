package dataimport

import (
	"errors"
	"fmt"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

// checkUserMapLayerImportRow applies the checks the map layer API runs on a
// new layer to an imported user_map_layers row: the tile and style addresses
// must pass the checks of model.ValidateURLTemplate / model.ValidateStyleURL
// (https only, no private or internal hosts), here through the import's
// address checker, and the attribution is sanitized the same way. It returns
// a skip reason when the row must not be imported, and warnings to report
// once the row is inserted; the row is changed in place.
//
// An address whose host cannot be resolved during the import (a host that no
// longer exists, or no DNS on the importing server) is imported with a
// warning instead of skipped. The scheme, the IP-literal and the blocked
// hostname checks run before the lookup and still reject the row, and the
// browser resolves and loads the address itself when the map shows the
// layer; skipping would lose layers only because the import ran offline.
// The warning names only the field: the lookup error may name the resolver.
func checkUserMapLayerImportRow(row map[string]any, addresses *model.LayerAddressChecker) (skip string, warnings []string) {
	check := func(field string, validate func(string) error) string {
		v, ok := row[field].(string)
		if !ok || v == "" {
			return ""
		}
		err := validate(v)
		switch {
		case err == nil:
		case errors.Is(err, model.ErrHostResolutionFailed):
			warnings = append(warnings, fmt.Sprintf("imported, but the address could not be checked (%s)", field))
		default:
			return fmt.Sprintf("invalid %s: %v", field, err)
		}
		return ""
	}
	if reason := check("url_template", addresses.URLTemplate); reason != "" {
		return reason, nil
	}
	if reason := check("style_url", addresses.StyleURL); reason != "" {
		return reason, nil
	}
	if v, ok := row["attribution"].(string); ok {
		row["attribution"] = model.SanitizeAttribution(v)
	}
	return "", warnings
}
