package fitimport

import (
	"bytes"
	"fmt"
	"io"
	"strings"

	"github.com/muktihari/fit/decoder"
	"github.com/muktihari/fit/proto"

	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/sport"
)

// buildSessionFIT builds a minimal proto.FIT containing only the messages for a single session.
func buildSessionFIT(original *proto.FIT, sessionMsg proto.Message, records []proto.Message) *proto.FIT {
	result := &proto.FIT{
		FileHeader: original.FileHeader,
	}

	result.Messages = collectSessionFITMessages(original.Messages, sessionMsg, records)

	return result
}

// ParseFIT decodes a FIT file and returns the parsed activity data.
func ParseFIT(r io.Reader, filename string) (*model.ActivityData, error) {
	// Read all bytes so we can retry with patched data if needed.
	raw, err := io.ReadAll(r)
	if err != nil {
		return nil, fmt.Errorf("read FIT: %w", err)
	}

	fit, err := decodeFIT(raw)
	if err != nil && strings.Contains(err.Error(), "invalid basetype") {
		// Old FIT files (protocol v1.0) use deprecated base types without
		// the endian-ability bit: 0x0B (uint16z) and 0x0C (uint32z).
		// Patch them in-memory to the modern equivalents 0x8B / 0x8C.
		patched := patchDeprecatedBaseTypes(raw)
		fit, err = decodeFIT(patched)
	}
	if err != nil {
		return nil, fmt.Errorf("decode FIT: %w", err)
	}

	return buildActivityData(fit, filename)
}

// decodeFIT decodes the first FIT sequence from raw bytes.
func decodeFIT(raw []byte) (*proto.FIT, error) {
	dec := decoder.New(bytes.NewReader(raw), decoder.WithIgnoreChecksum())
	if !dec.Next() {
		return nil, fmt.Errorf("no FIT data found")
	}
	return dec.Decode()
}

// patchDeprecatedBaseTypes fixes old FIT files that use base type numbers
// without the endian-ability bit set. It scans definition messages and
// replaces 0x0B → 0x8B (uint16z) and 0x0C → 0x8C (uint32z).
// Operates on a copy — the original slice is not modified.
func patchDeprecatedBaseTypes(raw []byte) []byte {
	data := make([]byte, len(raw))
	copy(data, raw)

	// Skip file header (first byte = header size)
	if len(data) < 14 {
		return data
	}
	headerSize := int(data[0])
	if headerSize < 12 || headerSize > len(data) {
		return data
	}
	// Data size is at bytes 4-7 (little-endian)
	dataSize := int(data[4]) | int(data[5])<<8 | int(data[6])<<16 | int(data[7])<<24
	pos := headerSize
	end := min(headerSize+dataSize, len(data))

	// Local message definitions track field count + sizes for data messages
	type localDef struct {
		fieldSizes []byte
		devFields  int
	}
	locals := make(map[byte]localDef)

	for pos < end {
		header := data[pos]

		if header&0x40 != 0 {
			// Definition message
			localNum := header & 0x0F
			hasDev := header&0x20 != 0
			pos++ // header

			if pos+5 > end {
				break
			}
			// reserved, architecture, global mesg num (2), num fields
			numFields := int(data[pos+4])
			pos += 5

			var sizes []byte
			for range numFields {
				if pos+3 > end {
					return data
				}
				// field: [num, size, baseType]
				bt := data[pos+2]
				// Patch deprecated base types
				switch bt {
				case 0x0B:
					data[pos+2] = 0x8B // uint16z
				case 0x0C:
					data[pos+2] = 0x8C // uint32z
				}
				sizes = append(sizes, data[pos+1])
				pos += 3
			}

			devCount := 0
			if hasDev {
				if pos >= end {
					break
				}
				devCount = int(data[pos])
				pos++
				pos += devCount * 3 // each dev field def = 3 bytes
			}
			locals[localNum] = localDef{fieldSizes: sizes, devFields: devCount}
		} else {
			// Data message (normal or compressed timestamp)
			var localNum byte
			if header&0x80 != 0 {
				// Compressed timestamp
				localNum = (header >> 5) & 0x03
			} else {
				localNum = header & 0x0F
			}
			pos++ // header

			def, ok := locals[localNum]
			if !ok {
				break // can't continue without definition
			}
			for _, sz := range def.fieldSizes {
				pos += int(sz)
			}
			// skip dev fields (we don't track their sizes individually,
			// but dev field data follows - for simplicity, we tracked count only)
			// Dev fields in data messages have sizes defined by field_description messages,
			// but for the patching purpose we only care about definition messages.
			// The localDef already accounts for layout.
		}
	}

	return data
}

func buildActivityData(fit *proto.FIT, filename string) (*model.ActivityData, error) {
	messages := collectFITActivityMessages(fit.Messages)
	if len(messages.sessions) == 0 {
		return nil, fmt.Errorf("no session message found in FIT file")
	}

	session := messages.sessions[0]
	data := newFITActivityData(session, filename, messages)

	applySessionTotals(data, session)

	applySessionSummary(data, session)

	applySessionWork(data, session)

	applySessionSwimming(data, session)

	applySessionGait(data, session)

	applySessionTerrain(data, session)

	applySessionPedalAnalytics(data, session)

	applySessionBikeDynamics(data, session)

	applySessionBallSports(data, session)

	applySessionHemoglobin(data, session)

	applySessionDiveSummary(data, session, messages.diveSummary)

	applySessionExtendedVitals(data, session)

	applySessionLapAndProfileSummary(data, session)

	applySessionBounds(data, session)

	applyUserProfileAndZones(data, messages.userProfile, messages.zonesTarget)

	applyActivityStreams(data, messages, fit.Messages)

	applySuuntoSessionMetrics(data, session, messages.fieldDescs)

	applyActivityCollections(data, messages)

	applyTimeInZones(data, session, messages.timeInZones)

	if messages.workout != nil {
		data.Workout = ExtractWorkout(messages.workout)
		data.WorkoutSteps = ExtractWorkoutSteps(messages.workoutSteps)
	}
	data.DeveloperFieldDefs = ExtractDeveloperFieldDefs(messages.devDataIds, messages.fieldDescs)
	data.DeveloperApps = ExtractDeveloperApps(messages.devDataIds)

	resolveActivityWindow(data, session, len(messages.sessions) == 1, timerStoppedAt(data.Events))

	refineElapsedTimeFromStreams(data)

	if err := normalizeParsedActivitySport(data); err != nil {
		return nil, err
	}

	applyStreamMovingTime(data)

	applyActivityPosition(data, session)

	// Indoor detection: taxonomy + subtype + FIT SubSport override
	data.IsIndoor = sport.IsIndoor(data.SportType, data.SubType)
	if !data.IsIndoor {
		data.IsIndoor = isIndoorFITSubSport(data.FitSubSportID)
	}

	applyFITVO2Max(data, messages.maxMetData)

	applyDiveEquipment(data, messages.diveSettingsMsg, messages.diveGasMsgs)

	if err := applyDiveGasDerivedSport(data); err != nil {
		return nil, err
	}

	// === FIT SDK — GPS Metadata: assign headings to stream points ===
	if len(messages.gpsHeadings) > 0 && len(data.Streams) > 0 {
		assignHeadingToStreams(data.Streams, messages.gpsHeadings)
	}

	applyRecorderDiagnostics(data, messages)

	applySessionPositionFallback(data, session)

	return data, nil
}
