package fitimport

import (
	"math"
	"strings"

	"github.com/muktihari/fit/profile/basetype"
	"github.com/muktihari/fit/profile/mesgdef"
	"github.com/muktihari/fit/profile/typedef"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

func ExtractDeveloperFieldDefs(devDataIds []*mesgdef.DeveloperDataId, fieldDescs []*mesgdef.FieldDescription) []model.DeveloperFieldDef {
	if len(fieldDescs) == 0 {
		return nil
	}

	// Build index: developer_data_index → ApplicationId
	appIDs := make(map[uint8][]byte, len(devDataIds))
	for _, d := range devDataIds {
		if d.DeveloperDataIndex != basetype.Uint8Invalid && d.ApplicationId != nil {
			appIDs[d.DeveloperDataIndex] = d.ApplicationId
		}
	}

	var result []model.DeveloperFieldDef

	for _, fd := range fieldDescs {
		if fd.DeveloperDataIndex == basetype.Uint8Invalid || fd.FieldDefinitionNumber == basetype.Uint8Invalid {
			continue
		}

		def := model.DeveloperFieldDef{
			ApplicationID:         appIDs[fd.DeveloperDataIndex],
			DeveloperDataIndex:    int16(fd.DeveloperDataIndex),
			FieldDefinitionNumber: int16(fd.FieldDefinitionNumber),
		}

		// FieldName ([]string → joined single string)
		if len(fd.FieldName) > 0 {
			def.FieldName = strings.Join(fd.FieldName, "")
		}

		// Units ([]string → single string)
		if len(fd.Units) > 0 {
			joined := strings.Join(fd.Units, "")
			if joined != "" {
				def.Units = &joined
			}
		}

		// NativeMesgNum
		if fd.NativeMesgNum != typedef.MesgNumInvalid {
			v := int16(fd.NativeMesgNum)
			def.NativeMesgNum = &v
		}

		// NativeFieldNum
		if fd.NativeFieldNum != basetype.Uint8Invalid {
			v := int16(fd.NativeFieldNum)
			def.NativeFieldNum = &v
		}

		// FitBaseType
		if fd.FitBaseTypeId != 255 {
			v := int16(fd.FitBaseTypeId)
			def.FitBaseType = &v
		}

		// Scale
		if fd.Scale != basetype.Uint8Invalid {
			v := int16(fd.Scale)
			def.Scale = &v
		}

		// Offset
		if fd.Offset != basetype.Sint8Invalid {
			v := int16(fd.Offset)
			def.Offset = &v
		}

		result = append(result, def)
	}

	return result
}

// extractSuuntoSessionDevFields reads estimated_vo2_max, peak_epoc, and recovery_time
// from a Session message's DeveloperFields, applying FieldDescription Scale/Offset and
// converting recovery_time to hours when declared in seconds or minutes.
func extractSuuntoSessionDevFields(session *mesgdef.Session, fieldDescs []*mesgdef.FieldDescription) (vo2max, peakEPOC, recoveryTimeH *float64) {
	if session == nil || len(session.DeveloperFields) == 0 || len(fieldDescs) == 0 {
		return nil, nil, nil
	}

	descs := make(map[devFieldKey]*mesgdef.FieldDescription, len(fieldDescs))
	for _, fd := range fieldDescs {
		if fd.DeveloperDataIndex == basetype.Uint8Invalid || fd.FieldDefinitionNumber == basetype.Uint8Invalid {
			continue
		}
		descs[devFieldKey{fd.DeveloperDataIndex, fd.FieldDefinitionNumber}] = fd
	}

	for _, df := range session.DeveloperFields {
		fd := descs[devFieldKey{df.DeveloperDataIndex, df.Num}]
		if fd == nil || len(fd.FieldName) == 0 {
			continue
		}
		name := strings.Join(fd.FieldName, "")
		if name != "estimated_vo2_max" && name != "peak_epoc" && name != "recovery_time" {
			continue
		}
		if fd.FitBaseTypeId.Valid() && df.Value.Align(fd.FitBaseTypeId) && !df.Value.Valid(fd.FitBaseTypeId) {
			continue
		}
		raw, ok := extractDevFieldValue(df.Value, fd)
		if !ok {
			continue
		}
		val, ok := devValueToFloat64(raw)
		if !ok {
			continue
		}

		switch name {
		case "estimated_vo2_max":
			if vo2max == nil {
				v := val
				vo2max = &v
			}
		case "peak_epoc":
			if peakEPOC == nil {
				v := val
				peakEPOC = &v
			}
		case "recovery_time":
			if recoveryTimeH == nil {
				v := normalizeRecoveryTimeHours(val, strings.Join(fd.Units, ""))
				recoveryTimeH = &v
			}
		}
	}

	return vo2max, peakEPOC, recoveryTimeH
}

func findDevFieldUnits(fieldDescs []*mesgdef.FieldDescription, fieldName string) string {
	for _, fd := range fieldDescs {
		if len(fd.FieldName) > 0 && strings.Join(fd.FieldName, "") == fieldName {
			return strings.Join(fd.Units, "")
		}
	}
	return ""
}

func normalizeRecoveryTimeHours(val float64, units string) float64 {
	switch strings.ToLower(strings.TrimSpace(units)) {
	case "s", "sec", "secs", "second", "seconds":
		return val / 3600.0
	case "min", "mins", "minute", "minutes":
		return val / 60.0
	default:
		return val
	}
}

func devValueToFloat64(v any) (float64, bool) {
	var f float64
	switch val := v.(type) {
	case float64:
		f = val
	case float32:
		f = float64(val)
	case int8:
		f = float64(val)
	case int16:
		f = float64(val)
	case int32:
		f = float64(val)
	case int64:
		f = float64(val)
	case uint8:
		f = float64(val)
	case uint16:
		f = float64(val)
	case uint32:
		f = float64(val)
	case uint64:
		f = float64(val)
	default:
		return 0, false
	}
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return 0, false
	}
	return f, true
}
