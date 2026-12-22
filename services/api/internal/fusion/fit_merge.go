package fusion

import (
	"bytes"
	"fmt"
	"math"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/muktihari/fit/decoder"
	"github.com/muktihari/fit/encoder"
	"github.com/muktihari/fit/profile/basetype"
	"github.com/muktihari/fit/profile/mesgdef"
	"github.com/muktihari/fit/profile/typedef"
	"github.com/muktihari/fit/profile/untyped/fieldnum"
	"github.com/muktihari/fit/proto"

	"github.com/skadia-app/skadia/services/api/internal/activitytime"
	"github.com/skadia-app/skadia/services/api/internal/activityutil"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// FITMergeResult contains the merged FIT file bytes and metadata.
type FITMergeResult struct {
	Data         []byte
	RecordCount  int
	EarliestTime time.Time
	LatestTime   time.Time
}

// MergeFITFiles merges two FIT files at the binary/protocol level.
//
// Strategy:
//  1. Decode both FIT files into proto.FIT structures
//  2. Categorize messages: records (time-series data) vs. metadata (file_id, session, activity, etc.)
//  3. Merge records by timestamp — target records take priority on collision
//  4. Preserve target metadata and only a timer covering the full merged window
//  5. Rebuild file_id, session, and activity messages from the merged data
//  6. Encode into a new valid FIT file
//
// The fieldMap controls which data fields are taken from which source:
//   - "hr" → sourceID means heart_rate values from source override target
//   - "power" → sourceID means power values from source override target
//   - "gps" → sourceID means lat/lng from source override target
//   - etc.
//
// If fieldMap is nil, all non-null fields from source fill gaps in target (no overwrite).
func MergeFITFiles(targetData, sourceData []byte, fieldMap map[string]string, sourceID string) (*FITMergeResult, error) {
	targetFIT, err := decodeFITBytes(targetData)
	if err != nil {
		return nil, fmt.Errorf("decode target FIT: %w", err)
	}
	sourceFIT, err := decodeFITBytes(sourceData)
	if err != nil {
		return nil, fmt.Errorf("decode source FIT: %w", err)
	}

	// Partition messages by type.
	targetRecords, targetMeta := partitionMessages(targetFIT.Messages)
	sourceRecords, sourceMeta := partitionMessages(sourceFIT.Messages)

	// Merge developer data definitions from both files with collision-free index remapping.
	devMeta := mergeDeveloperMetadata(targetMeta, sourceMeta)

	// Build timestamp-indexed maps for records.
	targetByTime := indexRecordsByTimestamp(targetRecords)
	sourceByTime := indexRecordsByTimestamp(sourceRecords)

	// Collect all unique timestamps.
	allTimes := collectTimestamps(targetByTime, sourceByTime)

	// Merge records: target is primary, source fills gaps or overrides per fieldMap.
	mergedRecords := make([]proto.Message, 0, len(allTimes))
	for _, t := range allTimes {
		tRec, hasTarget := targetByTime[t]
		sRec, hasSource := sourceByTime[t]

		switch {
		case hasTarget && hasSource:
			// Both have a record at this timestamp — merge native and developer fields.
			merged := mergeRecordFields(tRec, sRec, fieldMap, sourceID)
			merged.DeveloperFields = mergeRecordDeveloperFields(tRec.DeveloperFields, sRec.DeveloperFields, devMeta)
			mergedRecords = append(mergedRecords, merged)
		case hasTarget:
			rec := tRec
			rec.DeveloperFields = filterValidDevFields(tRec.DeveloperFields, devMeta.targetValid)
			mergedRecords = append(mergedRecords, rec)
		case hasSource:
			rec := sRec
			rec.DeveloperFields = remapSourceDevFields(sRec.DeveloperFields, devMeta.sourceIndexMap, devMeta.sourceValid)
			mergedRecords = append(mergedRecords, rec)
		}
	}

	// Rebuild the FIT file: file_id + developer data definitions + metadata + merged records + session + activity.
	var result []proto.Message

	// Keep file_id from target (or build a new one).
	fileID := findMessageByNum(targetMeta, typedef.MesgNumFileId)
	if fileID != nil {
		fid := *fileID
		fid.DeveloperFields = filterValidDevFields(fid.DeveloperFields, devMeta.targetValid)
		result = append(result, fid)
	} else {
		fid := mesgdef.NewFileId(nil)
		fid.Type = typedef.FileActivity
		fid.Manufacturer = typedef.ManufacturerDevelopment
		if len(allTimes) > 0 {
			fid.TimeCreated = allTimes[0]
		}
		result = append(result, fid.ToMesg(nil))
	}

	// Emit DeveloperDataId before FieldDescription so Protocol 2.0 validation succeeds
	// for every subsequent message referencing developer fields.
	result = append(result, devMeta.devDataIDs...)
	result = append(result, devMeta.fieldDescriptions...)

	// A recorder that only spans part of the merge cannot supply its timer.
	session := buildMergedSession(mergedRecords, allTimes, targetMeta, sourceMeta)
	summary := mesgdef.NewSession(&session)
	// Keep non-record, non-structural metadata from target (device_info, user_profile, etc.).
	for _, m := range targetMeta {
		switch m.Num {
		case typedef.MesgNumFileId, typedef.MesgNumSession, typedef.MesgNumActivity, typedef.MesgNumLap,
			typedef.MesgNumDeveloperDataId, typedef.MesgNumFieldDescription:
			continue // Rebuilt or emitted in canonical order above.
		default:
			if m.Num == typedef.MesgNumEvent {
				ev := mesgdef.NewEvent(&m)
				if ev.Event == typedef.EventTimer && (summary.TotalTimerTime == basetype.Uint32Invalid || ev.Timestamp.Before(summary.StartTime) || ev.Timestamp.After(summary.Timestamp)) {
					continue
				}
			}
			msg := m
			msg.DeveloperFields = filterValidDevFields(m.DeveloperFields, devMeta.targetValid)
			result = append(result, msg)
		}
	}

	// Append merged records.
	result = append(result, mergedRecords...)

	// Keep original lap messages from target.
	for _, m := range targetMeta {
		if m.Num == typedef.MesgNumLap {
			lap := m
			lap.DeveloperFields = filterValidDevFields(m.DeveloperFields, devMeta.targetValid)
			result = append(result, lap)
		}
	}

	result = append(result, session)

	// Rebuild activity message.
	act := mesgdef.NewActivity(nil)
	act.Timestamp = summary.Timestamp
	act.TotalTimerTime = summary.TotalTimerTime
	act.NumSessions = 1
	act.Type = typedef.ActivityManual
	result = append(result, act.ToMesg(nil))

	// Encode using Protocol 2.0 whenever either input used V2 or any output message requires V2.
	buf := new(bytes.Buffer)
	var encOpts []encoder.Option
	if needsProtocolV2(targetFIT.FileHeader.ProtocolVersion, sourceFIT.FileHeader.ProtocolVersion, result) {
		encOpts = append(encOpts, encoder.WithProtocolVersion(proto.V2))
	}
	enc := encoder.New(buf, encOpts...)
	if err := enc.Encode(&proto.FIT{Messages: result}); err != nil {
		return nil, fmt.Errorf("encode merged FIT: %w", err)
	}

	var earliest, latest time.Time
	if len(allTimes) > 0 {
		earliest = allTimes[0]
		latest = allTimes[len(allTimes)-1]
	}

	return &FITMergeResult{
		Data:         buf.Bytes(),
		RecordCount:  len(mergedRecords),
		EarliestTime: earliest,
		LatestTime:   latest,
	}, nil
}

// decodeFITBytes decodes raw bytes into a proto.FIT structure.
func decodeFITBytes(data []byte) (*proto.FIT, error) {
	dec := decoder.New(bytes.NewReader(data), decoder.WithIgnoreChecksum())
	if !dec.Next() {
		return nil, fmt.Errorf("no FIT data found")
	}
	fit, err := dec.Decode()
	if err != nil {
		return nil, err
	}
	return fit, nil
}

// partitionMessages splits messages into records and non-records.
func partitionMessages(messages []proto.Message) (records, meta []proto.Message) {
	for _, m := range messages {
		if m.Num == typedef.MesgNumRecord {
			records = append(records, m)
		} else {
			meta = append(meta, m)
		}
	}
	return
}

// indexRecordsByTimestamp builds a map from timestamp to record message.
// On duplicate timestamps, the last record wins (shouldn't happen in valid FIT files).
func indexRecordsByTimestamp(records []proto.Message) map[time.Time]proto.Message {
	result := make(map[time.Time]proto.Message, len(records))
	for _, m := range records {
		rec := mesgdef.NewRecord(&m)
		if !rec.Timestamp.IsZero() {
			result[rec.Timestamp] = m
		}
	}
	return result
}

// collectTimestamps collects and sorts all unique timestamps from both maps.
func collectTimestamps(a, b map[time.Time]proto.Message) []time.Time {
	seen := make(map[time.Time]struct{}, len(a)+len(b))
	for t := range a {
		seen[t] = struct{}{}
	}
	for t := range b {
		seen[t] = struct{}{}
	}
	times := make([]time.Time, 0, len(seen))
	for t := range seen {
		times = append(times, t)
	}
	sort.Slice(times, func(i, j int) bool { return times[i].Before(times[j]) })
	return times
}

// fieldNumMap maps logical field names to FIT field numbers for Record messages.
var fieldNumMap = map[string][]byte{
	"hr":          {3},     // heart_rate
	"power":       {7},     // power
	"cadence":     {4},     // cadence
	"temperature": {13},    // temperature
	"gps":         {0, 1},  // position_lat, position_long
	"altitude":    {2, 78}, // altitude, enhanced_altitude
	"speed":       {6, 73}, // speed, enhanced_speed
}

// mergeRecordFields merges fields from source into target record based on fieldMap.
// If fieldMap specifies a field should come from sourceID, those fields in the source
// record override the target. Otherwise, source fields only fill gaps (nil values).
func mergeRecordFields(target, source proto.Message, fieldMap map[string]string, sourceID string) proto.Message {
	if fieldMap == nil {
		return gapFillRecord(target, source)
	}

	overrideNums := make(map[byte]bool)
	for logicalField, src := range fieldMap {
		if src == sourceID {
			if nums, ok := fieldNumMap[logicalField]; ok {
				for _, n := range nums {
					overrideNums[n] = true
				}
			}
		}
	}

	if len(overrideNums) == 0 {
		return gapFillRecord(target, source)
	}

	// Deep-copy Fields slice to avoid mutating the original target message.
	merged := target
	merged.Fields = make([]proto.Field, len(target.Fields))
	copy(merged.Fields, target.Fields)

	sourceFieldMap := make(map[byte]proto.Field, len(source.Fields))
	for _, f := range source.Fields {
		sourceFieldMap[f.Num] = f
	}

	for i, f := range merged.Fields {
		if overrideNums[f.Num] {
			if sf, ok := sourceFieldMap[f.Num]; ok {
				merged.Fields[i] = sf
			}
		}
	}

	targetFieldSet := make(map[byte]bool, len(merged.Fields))
	for _, f := range merged.Fields {
		targetFieldSet[f.Num] = true
	}
	for num := range overrideNums {
		if !targetFieldSet[num] {
			if sf, ok := sourceFieldMap[num]; ok {
				merged.Fields = append(merged.Fields, sf)
			}
		}
	}

	return merged
}

// gapFillRecord copies fields from source to target only where target lacks the field.
// Returns a new message with a deep-copied Fields slice to avoid mutating the original.
func gapFillRecord(target, source proto.Message) proto.Message {
	merged := target
	merged.Fields = make([]proto.Field, len(target.Fields), len(target.Fields)+len(source.Fields))
	copy(merged.Fields, target.Fields)

	targetNums := make(map[byte]bool, len(merged.Fields))
	for _, f := range merged.Fields {
		targetNums[f.Num] = true
	}
	for _, f := range source.Fields {
		if !targetNums[f.Num] {
			merged.Fields = append(merged.Fields, f)
		}
	}
	return merged
}

// findMessageByNum returns the first message with the given MesgNum, or nil.
func findMessageByNum(messages []proto.Message, num typedef.MesgNum) *proto.Message {
	for i := range messages {
		if messages[i].Num == num {
			return &messages[i]
		}
	}
	return nil
}

// recordPower is time and power of a Record message.
type recordPower struct {
	at    time.Time
	watts *uint16
}

// buildMergedSession creates a Session message summarizing the merged records.
// targetMeta is used to preserve Sport/SubSport from the original target session.
func buildMergedSession(records []proto.Message, allTimes []time.Time, targetMeta, sourceMeta []proto.Message) proto.Message {
	sess := mesgdef.NewSession(nil)

	// Preserve sport type from original target session.
	if origSession := findMessageByNum(targetMeta, typedef.MesgNumSession); origSession != nil {
		orig := mesgdef.NewSession(origSession)
		sess.Sport = orig.Sport
		sess.SubSport = orig.SubSport
	}

	var windows []activitytime.Window
	if len(allTimes) > 0 {
		windows = append(windows, activitytime.Window{Start: allTimes[0], End: allTimes[len(allTimes)-1]})
	}
	var targetSessions []*mesgdef.Session
	for i, meta := range [][]proto.Message{targetMeta, sourceMeta} {
		for _, message := range meta {
			if message.Num != typedef.MesgNumSession {
				continue
			}
			s := mesgdef.NewSession(&message)
			if i == 0 {
				targetSessions = append(targetSessions, s)
			}
			if !s.StartTime.IsZero() && !s.Timestamp.Before(s.StartTime) {
				windows = append(windows, activitytime.Window{Start: s.StartTime, End: s.Timestamp})
			}
		}
	}
	if len(windows) == 0 {
		return sess.ToMesg(nil)
	}
	span := activitytime.Union(windows)
	sess.StartTime, sess.Timestamp = span.Start, span.End
	ms := span.End.Sub(span.Start).Milliseconds()
	if ms < int64(basetype.Uint32Invalid) {
		sess.TotalElapsedTime = uint32(ms)
	}
	if len(targetSessions) == 1 {
		s := targetSessions[0]
		if s.StartTime.Equal(span.Start) && s.Timestamp.Equal(span.End) && int64(s.TotalTimerTime) <= ms {
			sess.TotalTimerTime = s.TotalTimerTime
		}
	}

	// Aggregate stats from records.
	var (
		totalDist   uint32
		maxHR       uint8
		sumHR       uint32
		hrCount     uint32
		totalAscent float64
		prevAlt     float64
		hasPrevAlt  bool
	)

	power := make([]recordPower, 0, len(records))
	for _, m := range records {
		rec := mesgdef.NewRecord(&m)

		if rec.Distance != 0xFFFFFFFF && rec.Distance > totalDist {
			totalDist = rec.Distance
		}
		if rec.HeartRate != 0xFF {
			sumHR += uint32(rec.HeartRate)
			hrCount++
			if rec.HeartRate > maxHR {
				maxHR = rec.HeartRate
			}
		}
		power = append(power, recordPower{at: rec.Timestamp, watts: new(rec.Power)})

		// Elevation gain from enhanced altitude (scale: 5, offset: 500).
		if rec.EnhancedAltitude != 0xFFFFFFFF {
			alt := float64(rec.EnhancedAltitude)/5.0 - 500.0
			if hasPrevAlt && alt > prevAlt {
				totalAscent += alt - prevAlt
			}
			prevAlt = alt
			hasPrevAlt = true
		}
	}

	if totalDist > 0 {
		sess.TotalDistance = totalDist
	}
	if hrCount > 0 {
		sess.AvgHeartRate = uint8(sumHR / hrCount)
		sess.MaxHeartRate = maxHR
	}
	// The session fields describe the device channel; a developer field stays
	// next to them in the records.
	activityutil.FillPower(power, model.RecordingKind{Merged: true},
		func(p *recordPower) (time.Time, **uint16) { return p.at, &p.watts }, nil)
	if avg, ok := activityutil.MeanPower(power, func(p *recordPower) (time.Time, *uint16) { return p.at, p.watts }); ok {
		sess.AvgPower = uint16(math.Round(avg))
		sess.MaxPower = 0
		for _, p := range power {
			if p.watts != nil {
				sess.MaxPower = max(sess.MaxPower, *p.watts)
			}
		}
	}
	if totalAscent > 0 {
		sess.TotalAscent = uint16(totalAscent)
	}

	return sess.ToMesg(nil)
}

type devFieldKey struct {
	devDataIndex byte
	fieldNum     byte
}

type mergedDeveloperMetadata struct {
	devDataIDs        []proto.Message
	fieldDescriptions []proto.Message
	targetValid       map[devFieldKey]bool
	targetNames       map[devFieldKey]string
	sourceIndexMap    map[byte]byte
	sourceValid       map[devFieldKey]bool
	sourceNames       map[devFieldKey]string
}

// mergeDeveloperMetadata combines DeveloperDataId and FieldDescription messages from
// target and source FIT files, remapping source's DeveloperDataIndex values into unused
// slots (0..254) to prevent index collisions. Synthesizes a minimal DeveloperDataId if
// an input file declared a FieldDescription without a preceding DeveloperDataId.
func mergeDeveloperMetadata(targetMeta, sourceMeta []proto.Message) mergedDeveloperMetadata {
	out := mergedDeveloperMetadata{
		targetValid:    make(map[devFieldKey]bool),
		targetNames:    make(map[devFieldKey]string),
		sourceIndexMap: make(map[byte]byte),
		sourceValid:    make(map[devFieldKey]bool),
		sourceNames:    make(map[devFieldKey]string),
	}

	var usedIdx [255]bool
	var targetHasDevID [255]bool
	targetFieldDescIdx := make(map[devFieldKey]int)

	// 1. Keep target DeveloperDataId messages with their original indices.
	for _, m := range targetMeta {
		if m.Num != typedef.MesgNumDeveloperDataId {
			continue
		}
		ddi := mesgdef.NewDeveloperDataId(&m)
		if ddi.DeveloperDataIndex == basetype.Uint8Invalid {
			continue
		}
		usedIdx[ddi.DeveloperDataIndex] = true
		targetHasDevID[ddi.DeveloperDataIndex] = true
		msg := m
		msg.DeveloperFields = nil
		out.devDataIDs = append(out.devDataIDs, msg)
	}

	// 2. Keep target FieldDescription messages (last definition wins on duplicate key,
	// matching decoder semantics) and ensure a DeveloperDataId exists for each index.
	for _, m := range targetMeta {
		if m.Num != typedef.MesgNumFieldDescription {
			continue
		}
		fd := mesgdef.NewFieldDescription(&m)
		if fd.DeveloperDataIndex == basetype.Uint8Invalid || fd.FieldDefinitionNumber == basetype.Uint8Invalid {
			continue
		}
		if !targetHasDevID[fd.DeveloperDataIndex] {
			ddi := mesgdef.NewDeveloperDataId(nil)
			ddi.DeveloperDataIndex = fd.DeveloperDataIndex
			out.devDataIDs = append(out.devDataIDs, ddi.ToMesg(nil))
			usedIdx[fd.DeveloperDataIndex] = true
			targetHasDevID[fd.DeveloperDataIndex] = true
		}
		msg := m
		msg.DeveloperFields = nil
		key := devFieldKey{fd.DeveloperDataIndex, fd.FieldDefinitionNumber}
		if pos, exists := targetFieldDescIdx[key]; exists {
			out.fieldDescriptions[pos] = msg
		} else {
			targetFieldDescIdx[key] = len(out.fieldDescriptions)
			out.fieldDescriptions = append(out.fieldDescriptions, msg)
		}
		out.targetValid[key] = true
		if len(fd.FieldName) > 0 {
			out.targetNames[key] = strings.Join(fd.FieldName, "")
		}
	}

	// 3. Discover all valid DeveloperDataIndex values used by source (deterministic 0..254 order).
	var sourceSeen [255]bool
	for _, m := range sourceMeta {
		switch m.Num {
		case typedef.MesgNumDeveloperDataId:
			ddi := mesgdef.NewDeveloperDataId(&m)
			if ddi.DeveloperDataIndex != basetype.Uint8Invalid {
				sourceSeen[ddi.DeveloperDataIndex] = true
			}
		case typedef.MesgNumFieldDescription:
			fd := mesgdef.NewFieldDescription(&m)
			if fd.DeveloperDataIndex != basetype.Uint8Invalid && fd.FieldDefinitionNumber != basetype.Uint8Invalid {
				sourceSeen[fd.DeveloperDataIndex] = true
			}
		}
	}

	// Allocate unused indices (0..254) for every source developer data index.
	nextFree := 0
	for srcIdx := range 255 {
		if !sourceSeen[srcIdx] {
			continue
		}
		for nextFree < 255 && usedIdx[nextFree] {
			nextFree++
		}
		if nextFree >= 255 {
			break // All 255 developer data slots exhausted.
		}
		out.sourceIndexMap[byte(srcIdx)] = byte(nextFree)
		usedIdx[nextFree] = true
		nextFree++
	}

	var sourceHasDevID [255]bool
	sourceFieldDescIdx := make(map[devFieldKey]int)

	// 4. Emit remapped source DeveloperDataId messages.
	for _, m := range sourceMeta {
		if m.Num != typedef.MesgNumDeveloperDataId {
			continue
		}
		ddi := mesgdef.NewDeveloperDataId(&m)
		newIdx, ok := out.sourceIndexMap[ddi.DeveloperDataIndex]
		if !ok {
			continue
		}
		sourceHasDevID[newIdx] = true
		out.devDataIDs = append(out.devDataIDs, rewriteDevDataIndex(m, fieldnum.DeveloperDataIdDeveloperDataIndex, newIdx))
	}

	// 5. Emit remapped source FieldDescription messages (last definition wins on duplicate key).
	for _, m := range sourceMeta {
		if m.Num != typedef.MesgNumFieldDescription {
			continue
		}
		fd := mesgdef.NewFieldDescription(&m)
		if fd.FieldDefinitionNumber == basetype.Uint8Invalid {
			continue
		}
		newIdx, ok := out.sourceIndexMap[fd.DeveloperDataIndex]
		if !ok {
			continue
		}
		if !sourceHasDevID[newIdx] {
			ddi := mesgdef.NewDeveloperDataId(nil)
			ddi.DeveloperDataIndex = newIdx
			out.devDataIDs = append(out.devDataIDs, ddi.ToMesg(nil))
			sourceHasDevID[newIdx] = true
		}
		rewritten := rewriteDevDataIndex(m, fieldnum.FieldDescriptionDeveloperDataIndex, newIdx)
		key := devFieldKey{newIdx, fd.FieldDefinitionNumber}
		if pos, exists := sourceFieldDescIdx[key]; exists {
			out.fieldDescriptions[pos] = rewritten
		} else {
			sourceFieldDescIdx[key] = len(out.fieldDescriptions)
			out.fieldDescriptions = append(out.fieldDescriptions, rewritten)
		}
		out.sourceValid[key] = true
		if len(fd.FieldName) > 0 {
			out.sourceNames[key] = strings.Join(fd.FieldName, "")
		}
	}

	return out
}

// rewriteDevDataIndex returns a shallow copy of m with a cloned Fields slice where
// the specified developer_data_index field is rewritten to newIdx.
func rewriteDevDataIndex(m proto.Message, idxFieldNum, newIdx byte) proto.Message {
	cloned := m
	cloned.Fields = slices.Clone(m.Fields)
	cloned.DeveloperFields = nil
	for i := range cloned.Fields {
		if cloned.Fields[i].Num == idxFieldNum {
			cloned.Fields[i].Value = proto.Uint8(newIdx)
			break
		}
	}
	return cloned
}

// filterValidDevFields returns a cloned slice containing only developer fields
// backed by a known FieldDescription.
func filterValidDevFields(fields []proto.DeveloperField, valid map[devFieldKey]bool) []proto.DeveloperField {
	if len(fields) == 0 {
		return nil
	}
	var out []proto.DeveloperField
	for _, df := range fields {
		if valid[devFieldKey{df.DeveloperDataIndex, df.Num}] {
			out = append(out, df)
		}
	}
	return out
}

// remapSourceDevFields returns a new slice with source DeveloperDataIndex values
// rewritten according to idxMap, dropping entries without a matching FieldDescription.
func remapSourceDevFields(fields []proto.DeveloperField, idxMap map[byte]byte, valid map[devFieldKey]bool) []proto.DeveloperField {
	if len(fields) == 0 {
		return nil
	}
	var out []proto.DeveloperField
	for _, df := range fields {
		newIdx, ok := idxMap[df.DeveloperDataIndex]
		if !ok {
			continue
		}
		if !valid[devFieldKey{newIdx, df.Num}] {
			continue
		}
		df.DeveloperDataIndex = newIdx
		out = append(out, df)
	}
	return out
}

// mergeRecordDeveloperFields merges developer fields from target and source records.
// Target fields take priority on matching clear-text field names; source fills gaps.
func mergeRecordDeveloperFields(targetFields, sourceFields []proto.DeveloperField, devMeta mergedDeveloperMetadata) []proto.DeveloperField {
	merged := filterValidDevFields(targetFields, devMeta.targetValid)
	if len(sourceFields) == 0 {
		return merged
	}

	presentNames := make(map[string]bool, len(merged))
	for _, df := range merged {
		if name := devMeta.targetNames[devFieldKey{df.DeveloperDataIndex, df.Num}]; name != "" {
			presentNames[name] = true
		}
	}

	for _, df := range sourceFields {
		if len(merged) >= 255 {
			break
		}
		newIdx, ok := devMeta.sourceIndexMap[df.DeveloperDataIndex]
		if !ok {
			continue
		}
		key := devFieldKey{newIdx, df.Num}
		if !devMeta.sourceValid[key] {
			continue
		}
		if name := devMeta.sourceNames[key]; name != "" {
			if presentNames[name] {
				continue
			}
			presentNames[name] = true
		}
		df.DeveloperDataIndex = newIdx
		merged = append(merged, df)
	}

	return merged
}

// needsProtocolV2 reports whether the merged FIT output requires Protocol Version 2.0.
func needsProtocolV2(targetVer, sourceVer proto.Version, messages []proto.Message) bool {
	if targetVer >= proto.V2 || sourceVer >= proto.V2 {
		return true
	}
	for i := range messages {
		m := &messages[i]
		if len(m.DeveloperFields) > 0 ||
			m.Num == typedef.MesgNumDeveloperDataId ||
			m.Num == typedef.MesgNumFieldDescription {
			return true
		}
		for j := range m.Fields {
			if m.Fields[j].BaseType&basetype.BaseTypeNumMask > basetype.Byte&basetype.BaseTypeNumMask {
				return true
			}
		}
	}
	return false
}
