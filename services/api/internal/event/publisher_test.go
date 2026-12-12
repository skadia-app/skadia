package event

import (
	"errors"
	"reflect"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
)

// Compile-time assertions: both *Publisher and *FakeInvalidator must satisfy
// the AnalyticsInvalidator interface so handlers can hold either one.
var _ AnalyticsInvalidator = (*Publisher)(nil)
var _ AnalyticsInvalidator = (*FakeInvalidator)(nil)

type fakeStreamManager struct {
	existing map[string]bool
	retired  *natsgo.StreamInfo
	updated  []natsgo.StreamConfig
	added    []natsgo.StreamConfig
}

func (f *fakeStreamManager) StreamInfo(stream string, opts ...natsgo.JSOpt) (*natsgo.StreamInfo, error) {
	if stream == "stage2" && f.retired != nil {
		return f.retired, nil
	}
	if f.existing[stream] {
		return &natsgo.StreamInfo{Config: natsgo.StreamConfig{Name: stream}}, nil
	}
	return nil, errors.New("stream not found")
}

func (f *fakeStreamManager) AddStream(cfg *natsgo.StreamConfig, opts ...natsgo.JSOpt) (*natsgo.StreamInfo, error) {
	f.added = append(f.added, *cfg)
	return &natsgo.StreamInfo{Config: *cfg}, nil
}

func TestEnsureRequiredStreamsCreatesSplitSkadiaStreams(t *testing.T) {
	fake := &fakeStreamManager{existing: map[string]bool{}}

	ensureRequiredStreams(fake)

	if !reflect.DeepEqual(fake.added, requiredStreams) {
		t.Fatalf("added streams = %+v, want %+v", fake.added, requiredStreams)
	}
}

func TestEnsureRequiredStreamsSkipsExistingStreams(t *testing.T) {
	fake := &fakeStreamManager{existing: map[string]bool{"activity": true, "photo": true}}

	ensureRequiredStreams(fake)

	var addedNames []string
	for _, stream := range fake.added {
		addedNames = append(addedNames, stream.Name)
	}
	want := []string{"document", "analytics"}
	if !reflect.DeepEqual(addedNames, want) {
		t.Fatalf("added streams = %v, want %v", addedNames, want)
	}
}

func (f *fakeStreamManager) UpdateStream(cfg *natsgo.StreamConfig, _ ...natsgo.JSOpt) (*natsgo.StreamInfo, error) {
	f.updated = append(f.updated, *cfg)
	return &natsgo.StreamInfo{Config: *cfg}, nil
}

func TestExpireRetiredStage2(t *testing.T) {
	for _, tc := range []struct {
		name      string
		subjects  []string
		consumers int
		age       time.Duration
		expire    bool
	}{
		{"retired", []string{"skadia.stage2.>"}, 0, 0, true},
		{"shared", []string{"skadia.>"}, 0, 0, false},
		{"active", []string{"skadia.stage2.>"}, 1, 0, false},
		{"bounded", []string{"skadia.stage2.>"}, 0, time.Hour, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := natsgo.StreamConfig{Name: "stage2", Subjects: tc.subjects, MaxAge: tc.age, MaxBytes: 12345}
			fake := &fakeStreamManager{retired: &natsgo.StreamInfo{Config: cfg, State: natsgo.StreamState{Consumers: tc.consumers, FirstTime: time.Now().Add(-40 * 24 * time.Hour)}}}
			expireRetiredStage2(fake)
			if !tc.expire {
				if len(fake.updated) != 0 {
					t.Fatal("unexpected stream update")
				}
				return
			}
			if len(fake.updated) != 1 || fake.updated[0].MaxAge < 70*24*time.Hour {
				t.Fatalf("missing grace period: %v", fake.updated)
			}
			cfg.MaxAge = fake.updated[0].MaxAge
			if !reflect.DeepEqual(fake.updated[0], cfg) {
				t.Fatalf("unexpected settings change: %v", fake.updated)
			}
		})
	}
}
