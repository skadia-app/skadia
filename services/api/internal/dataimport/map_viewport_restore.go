package dataimport

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

// Only the selected numeric layer is tracked, independently of the UUID IDMap.
// A duplicate source ID that names different target rows is not a proven match.
type restoredMapViewport struct {
	sourceID  string
	fallback  model.MapViewport
	targetID  int64
	ambiguous bool
}

func mapLayerNumericID(value any) string {
	var text string
	switch v := value.(type) {
	case float64:
		if v <= 0 || v > 1<<53 || math.Trunc(v) != v {
			return ""
		}
		text = strconv.FormatFloat(v, 'f', 0, 64)
	case json.Number:
		text = string(v)
	case string:
		text = v
	default:
		return ""
	}
	id, err := strconv.ParseInt(text, 10, 64)
	if err != nil || id <= 0 || strconv.FormatInt(id, 10) != text {
		return ""
	}
	return text
}

func newRestoredMapViewport(v *model.MapViewport) *restoredMapViewport {
	if v == nil || !strings.HasPrefix(v.BaseStyle, "user-base-") {
		return nil
	}
	sourceID := mapLayerNumericID(strings.TrimPrefix(v.BaseStyle, "user-base-"))
	if sourceID == "" {
		return nil
	} // An instance layer may legitimately use this prefix.
	fallback := *v
	fallback.BaseStyle = "osm"
	return &restoredMapViewport{sourceID: sourceID, fallback: fallback}
}

// Called only after the row savepoint succeeded. Finalization waits for the
// Phase 2 commit and verifies that the mapped row is still a target-owned base.
func (s *restoredMapViewport) record(sourceID, role any, targetID int64) {
	if s == nil || mapLayerNumericID(sourceID) != s.sourceID || targetID <= 0 {
		return
	}
	if role != "base" {
		s.ambiguous = true
		return
	}
	if s.targetID != 0 && s.targetID != targetID {
		s.ambiguous = true
	}
	s.targetID = targetID
}

func (e *Engine) restoreMapViewportLayer(ctx context.Context, userID string, s *restoredMapViewport) error {
	if s == nil || s.ambiguous || s.targetID == 0 {
		return nil
	}
	restored := s.fallback
	restored.BaseStyle = "user-base-" + strconv.FormatInt(s.targetID, 10)
	fallback, err := json.Marshal(s.fallback)
	if err != nil {
		return fmt.Errorf("encode map viewport fallback")
	}
	value, err := json.Marshal(restored)
	if err != nil {
		return fmt.Errorf("encode restored map viewport")
	}
	// Do not overwrite a newer choice or position made while the import ran.
	// A missing/skipped/non-base layer leaves the position and neutral base intact.
	_, err = e.DB.Exec(ctx, `UPDATE users SET map_viewport=$3
  WHERE id=$1 AND deleted_at IS NULL AND map_viewport=$2::jsonb
  AND EXISTS(SELECT 1 FROM user_map_layers WHERE id=$4 AND user_id=$1 AND role='base')`, userID, fallback, value, s.targetID)
	if err != nil {
		return fmt.Errorf("restore map view")
	}
	return nil
}
