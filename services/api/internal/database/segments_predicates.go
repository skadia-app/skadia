package database

import (
	"cmp"
	"encoding/json"
	"fmt"

	"github.com/skadia-app/skadia/services/api/internal/sport"
)

func normalizeSegmentPredicates(preds []sport.Predicate) ([]sport.Predicate, error) {
	normalized, err := sport.NormalizePredicates(preds)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrSegmentValidation, err)
	}
	if err := sport.ValidatePredicates(normalized, true); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrSegmentValidation, err)
	}
	return normalized, nil
}

func marshalSegmentPredicates(preds []sport.Predicate) (any, error) {
	if preds == nil {
		return nil, nil
	}
	raw, err := json.Marshal(preds)
	if err != nil {
		return nil, err
	}
	return raw, nil
}

func decodeSegmentPredicates(raw []byte) ([]sport.Predicate, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	var preds []sport.Predicate
	if err := json.Unmarshal(raw, &preds); err != nil {
		return nil, err
	}
	return preds, nil
}

func segmentSportGroupFromPredicates(preds []sport.Predicate) string {
	return sport.SegmentProjectionGroupForPredicates(preds)
}

func validateSegmentPredicatesForType(segmentType string, preds []sport.Predicate) error {
	if segmentType == "lift" {
		return nil
	}
	eligible := make(map[string]struct{})
	for _, entry := range sport.SegmentProjectionEntriesForType(segmentType) {
		key := entry.SportType
		if entry.SubType != "" {
			key += ":" + entry.SubType
		}
		eligible[key] = struct{}{}
	}
	for _, pred := range preds {
		key := pred.Sport
		if pred.SubType != nil && *pred.SubType != "" {
			key += ":" + *pred.SubType
		}
		if _, ok := eligible[key]; ok {
			continue
		}
		if _, ok := eligible[pred.Sport]; ok {
			continue
		}
		return fmt.Errorf("%w: sport predicate %s is not eligible for segment_type %s", ErrSegmentValidation, key, segmentType)
	}
	return nil
}

func segmentTypeUsesDerivedDefaultPredicates(segmentType string) bool {
	switch segmentType {
	case "wintersport", "wassersport":
		return true
	default:
		return false
	}
}

// everySegmentPredicateForType returns the sports that the editor offers for a segment type.
func everySegmentPredicateForType(segmentType string) []sport.Predicate {
	entries := sport.SegmentProjectionEntriesForType(segmentType)
	preds := make([]sport.Predicate, 0, len(entries))
	for _, entry := range entries {
		pred := sport.Predicate{Sport: entry.SportType}
		if entry.SubType != "" {
			subType := entry.SubType
			pred.SubType = &subType
		}
		preds = append(preds, pred)
	}
	return preds
}

func defaultSegmentPredicatesForType(segmentType string) ([]sport.Predicate, error) {
	if !segmentTypeUsesDerivedDefaultPredicates(segmentType) {
		return nil, nil
	}
	preds := everySegmentPredicateForType(segmentType)
	if len(preds) == 0 {
		return nil, fmt.Errorf("%w: segment_type %s has no default predicates", ErrSegmentValidation, segmentType)
	}
	normalized, err := normalizeSegmentPredicates(preds)
	if err != nil {
		return nil, err
	}
	if err := validateSegmentPredicatesForType(segmentType, normalized); err != nil {
		return nil, err
	}
	return normalized, nil
}

func segmentPredicatesForCreate(segmentType string, requested []sport.Predicate) ([]sport.Predicate, error) {
	if requested == nil && segmentTypeUsesDerivedDefaultPredicates(segmentType) {
		return defaultSegmentPredicatesForType(segmentType)
	}
	normalized, err := normalizeSegmentPredicates(requested)
	if err != nil {
		return nil, err
	}
	if requested != nil {
		if err := validateSegmentPredicatesForType(segmentType, normalized); err != nil {
			return nil, err
		}
	}
	return normalized, nil
}

// segmentSportsForCreate returns the sports a new segment is stored with.
func segmentSportsForCreate(segmentType, sportGroup string, requested []sport.Predicate) ([]sport.Predicate, string, error) {
	predicates, err := segmentPredicatesForCreate(segmentType, requested)
	if err != nil {
		return nil, "", err
	}
	if predicates != nil {
		return predicates, segmentSportGroupFromPredicates(predicates), nil
	}
	return nil, cmp.Or(sportGroup, "generic"), nil
}

func segmentPredicatesForUpdate(segmentType string, raw json.RawMessage) ([]sport.Predicate, bool, error) {
	if len(raw) == 0 {
		return nil, false, nil
	}
	if string(raw) == "null" {
		if segmentTypeUsesDerivedDefaultPredicates(segmentType) {
			preds, err := defaultSegmentPredicatesForType(segmentType)
			return preds, true, err
		}
		return nil, true, nil
	}
	var requested []sport.Predicate
	if err := json.Unmarshal(raw, &requested); err != nil {
		return nil, false, fmt.Errorf("decode segment predicates: %w", err)
	}
	normalized, err := normalizeSegmentPredicates(requested)
	if err != nil {
		return nil, false, fmt.Errorf("normalize segment predicates: %w", err)
	}
	if err := validateSegmentPredicatesForType(segmentType, normalized); err != nil {
		return nil, false, err
	}
	return normalized, true, nil
}

func validateSegmentTypeChangePredicates(segmentType string, preds []sport.Predicate) error {
	if len(preds) == 0 {
		return nil
	}
	return validateSegmentPredicatesForType(segmentType, preds)
}
