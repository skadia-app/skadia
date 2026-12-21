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
