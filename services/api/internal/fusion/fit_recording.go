package fusion

import (
	"bytes"
	"fmt"
	"slices"
	"time"

	"github.com/muktihari/fit/encoder"
	"github.com/muktihari/fit/kit/datetime"
	"github.com/muktihari/fit/profile/basetype"
	"github.com/muktihari/fit/profile/mesgdef"
	"github.com/muktihari/fit/profile/typedef"
	"github.com/muktihari/fit/profile/untyped/fieldnum"
	"github.com/muktihari/fit/proto"

	"github.com/skadia-app/skadia/services/api/internal/activitytime"
	"github.com/skadia-app/skadia/services/api/internal/fitimport"
)

// FITRecording keeps the persisted timeline authoritative. Each original
// contributes additional fields only at retained timestamps. Decode the
// inputs one at a time to avoid retaining up to six full decoded files.
type FITRecording struct {
	fileID, session, activity              proto.Message
	records, events, definitions, metadata []proto.Message
	byTime                                 map[time.Time]int
	hasOriginal                            bool
	version                                proto.Version
}

func NewFITRecording(fileID, session, activity proto.Message, records, events []proto.Message) *FITRecording {
	r := &FITRecording{fileID: fileID, session: session, activity: activity, records: records, events: events, byTime: make(map[time.Time]int, len(records))}
	for i := range records {
		r.byTime[recordSampleTime(&records[i])] = i
	}
	return r
}

func recordTime(msg *proto.Message) time.Time {
	return datetime.ToTime(msg.FieldValueByNum(fieldnum.RecordTimestamp).Uint32())
}

func recordSampleTime(msg *proto.Message) time.Time {
	return fitimport.FractionalRecordTime(mesgdef.NewRecord(msg))
}

// Every field controlled by the merge must remain absent at timestamps
// where the selected source has no value, even if another device has one.
func persistedField(num byte) bool {
	switch num {
	case fieldnum.RecordTimestamp, fieldnum.RecordTime128,
		fieldnum.RecordPositionLat, fieldnum.RecordPositionLong, fieldnum.RecordGpsAccuracy,
		fieldnum.RecordAltitude, fieldnum.RecordEnhancedAltitude, fieldnum.RecordSpeed,
		fieldnum.RecordEnhancedSpeed, fieldnum.RecordDistance, fieldnum.RecordCompressedSpeedDistance,
		fieldnum.RecordHeartRate, fieldnum.RecordPower, fieldnum.RecordCadence, fieldnum.RecordTemperature,
		fieldnum.RecordVerticalOscillation, fieldnum.RecordStanceTime, fieldnum.RecordStanceTimePercent,
		fieldnum.RecordStepLength, fieldnum.RecordLeftRightBalance,
		fieldnum.RecordLeftTorqueEffectiveness, fieldnum.RecordRightTorqueEffectiveness,
		fieldnum.RecordLeftPedalSmoothness, fieldnum.RecordRightPedalSmoothness:
		return true
	}
	return false
}

// AddOriginal retains the first recorder's descriptive metadata and merges
// developer definitions across all recorders, remapping colliding indices.
func (r *FITRecording) AddOriginal(data []byte, windows []activitytime.Window) error {
	f, err := decodeFITBytes(data)
	if err != nil {
		return err
	}
	r.version = max(r.version, f.FileHeader.ProtocolVersion)
	contains := func(start, end time.Time) bool {
		for _, w := range windows {
			if !start.Before(w.Start) && !end.After(w.End) && !end.Before(start) {
				return true
			}
		}
		return false
	}
	var meta []proto.Message
	for _, msg := range f.Messages {
		if msg.Num != typedef.MesgNumRecord {
			meta = append(meta, msg)
		}
	}
	defs := mergeDeveloperMetadata(r.definitions, meta)
	r.definitions = append(defs.devDataIDs, defs.fieldDescriptions...)
	for _, msg := range f.Messages {
		if msg.Num == typedef.MesgNumRecord {
			ts := recordSampleTime(&msg)
			i, ok := r.byTime[ts]
			if !ok || !contains(ts, ts) {
				continue
			}
			dst := &r.records[i]
			for _, field := range msg.Fields {
				if !persistedField(field.Num) && dst.FieldByNum(field.Num) == nil {
					dst.Fields = append(dst.Fields, field)
				}
			}
			if len(msg.DeveloperFields) > 0 {
				dst.DeveloperFields = mergeRecordDeveloperFields(dst.DeveloperFields, msg.DeveloperFields, defs)
			}
			continue
		}
		if r.hasOriginal {
			continue
		}
		ts := recordTime(&msg)
		switch msg.Num {
		case typedef.MesgNumFileId:
			original := mesgdef.NewFileId(&msg)
			original.TimeCreated = mesgdef.NewFileId(&r.fileID).TimeCreated
			r.fileID = original.ToMesg(nil)
			continue
		case typedef.MesgNumSession, typedef.MesgNumActivity, typedef.MesgNumDeveloperDataId, typedef.MesgNumFieldDescription,
			typedef.MesgNumGpsMetadata, typedef.MesgNumHr:
			continue
		case typedef.MesgNumEvent:
			event := mesgdef.NewEvent(&msg)
			if event.Event == typedef.EventTimer || (!event.StartTimestamp.IsZero() && !contains(event.StartTimestamp, ts)) {
				continue
			}
		case typedef.MesgNumSplit:
			split := mesgdef.NewSplit(&msg)
			if !contains(split.StartTime, split.EndTime) {
				continue
			}
		case typedef.MesgNumSet:
			set := mesgdef.NewSet(&msg)
			if !contains(set.StartTime, set.Timestamp) {
				continue
			}
		case typedef.MesgNumLap:
			if !contains(mesgdef.NewLap(&msg).StartTime, ts) {
				continue
			}
		case typedef.MesgNumSegmentLap:
			if !contains(mesgdef.NewSegmentLap(&msg).StartTime, ts) {
				continue
			}
		case typedef.MesgNumLength:
			if !contains(mesgdef.NewLength(&msg).StartTime, ts) {
				continue
			}
		}
		if !ts.IsZero() && !contains(ts, ts) && msg.Num != typedef.MesgNumDeviceInfo {
			continue
		}
		msg.DeveloperFields = remapSourceDevFields(msg.DeveloperFields, defs.sourceIndexMap, defs.sourceValid)
		r.metadata = append(r.metadata, msg)
	}
	r.hasOriginal = true
	return nil
}

// generatorDefinition marks the file as written by Skadia, since its file ID
// names the recorder. It returns nil when an input already carries the mark
// or no developer index is free.
func (r *FITRecording) generatorDefinition() *proto.Message {
	var used [int(basetype.Uint8Invalid)]bool
	for i := range r.definitions {
		if r.definitions[i].Num != typedef.MesgNumDeveloperDataId {
			continue
		}
		d := mesgdef.NewDeveloperDataId(&r.definitions[i])
		if fitimport.IsGeneratedApplication(d.ApplicationId) {
			return nil
		}
		if d.DeveloperDataIndex != basetype.Uint8Invalid {
			used[d.DeveloperDataIndex] = true
		}
	}
	index := slices.Index(used[:], false)
	if index < 0 {
		return nil
	}
	d := mesgdef.NewDeveloperDataId(nil)
	d.ApplicationId = fitimport.GeneratedApplicationID()
	d.DeveloperDataIndex = uint8(index)
	msg := d.ToMesg(nil)
	return &msg
}

// Encode writes global definitions before any message referencing them.
func (r *FITRecording) Encode() ([]byte, error) {
	messages := make([]proto.Message, 0, 4+len(r.definitions)+len(r.metadata)+len(r.records)+len(r.events))
	messages = append(messages, r.fileID)
	if r.hasOriginal {
		if mark := r.generatorDefinition(); mark != nil {
			messages = append(messages, *mark)
		}
	}
	messages = append(messages, r.definitions...)
	messages = append(messages, r.metadata...)
	messages = append(messages, r.events...)
	messages = append(messages, r.records...)
	messages = append(messages, r.session, r.activity)
	var buf bytes.Buffer
	var opts []encoder.Option
	if needsProtocolV2(r.version, 0, messages) {
		opts = append(opts, encoder.WithProtocolVersion(proto.V2))
	}
	if err := encoder.New(&buf, opts...).Encode(&proto.FIT{Messages: messages}); err != nil {
		return nil, fmt.Errorf("encode fused recording: %w", err)
	}
	return buf.Bytes(), nil
}
