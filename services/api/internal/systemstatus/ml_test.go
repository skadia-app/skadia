package systemstatus

import "testing"

func TestNATSStatusDegradesOnConsumerLag(t *testing.T) {
	got := NATSStatusFromSnapshot(NATSSnapshot{Connected: true, JetStreamOK: true, IntrospectionAvailable: true, StreamPresent: true, ConsumersPresent: true, OldestPendingAgeSec: 7200})
	if got.State != StatusDegraded || got.ReasonCode != "consumer_lag" {
		t.Fatalf("status = %+v", got)
	}
}

func TestNATSStatusDegradesOnMissingStreamOrConsumers(t *testing.T) {
	cases := []struct {
		name       string
		snap       NATSSnapshot
		wantReason string
	}{
		{name: "stream", snap: NATSSnapshot{Connected: true, JetStreamOK: true, IntrospectionAvailable: true, StreamPresent: false, ConsumersPresent: true}, wantReason: "jetstream_stream_missing"},
		{name: "consumers", snap: NATSSnapshot{Connected: true, JetStreamOK: true, IntrospectionAvailable: true, StreamPresent: true, ConsumersPresent: false}, wantReason: "jetstream_consumers_missing"},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			got := NATSStatusFromSnapshot(tt.snap)
			if got.State != StatusDegraded || got.ReasonCode != tt.wantReason {
				t.Fatalf("status = %+v, want degraded %s", got, tt.wantReason)
			}
		})
	}
}

func TestNATSStatusUnknownWhenJetStreamIntrospectionUnavailable(t *testing.T) {
	got := NATSStatusFromSnapshot(NATSSnapshot{Connected: true, JetStreamOK: true, IntrospectionAvailable: false})
	if got.State != StatusUnknown || got.ReasonCode != "jetstream_introspection_unavailable" {
		t.Fatalf("status = %+v, want unknown jetstream_introspection_unavailable", got)
	}
}

func TestNATSStatusUnavailableWhenConfiguredButDisconnected(t *testing.T) {
	got := NATSStatusFromSnapshot(NATSSnapshot{Configured: true, Connected: false})
	if got.State != StatusUnavailable || got.ReasonCode != "nats_unavailable" {
		t.Fatalf("status = %+v, want unavailable nats_unavailable", got)
	}
}

func TestMLStatusSeparatesLiveFromRoleReadiness(t *testing.T) {
	got := MLStatusFromSnapshot(MLSnapshot{Configured: true, Live: true, Ready: true, StatusChecked: true, StatusAccessible: true, MissingRoles: []string{"document_extract"}})
	if got.State != StatusDegraded || got.ReasonCode != "ml_roles_unavailable" {
		t.Fatalf("status = %+v", got)
	}
}

func TestMLStatusDegradesWhenInternalStatusUnavailable(t *testing.T) {
	got := MLStatusFromSnapshot(MLSnapshot{Configured: true, Live: true, Ready: true, StatusChecked: true, StatusAccessible: false})
	if got.State != StatusDegraded || got.ReasonCode != "ml_status_unavailable" {
		t.Fatalf("status = %+v", got)
	}
}

func TestPhotoModelStatusDetails(t *testing.T) {
	for _, test := range []struct {
		image, text                     PhotoModelStatus
		wantImage, wantText, wantReason string
	}{
		{PhotoModelStatus{}, PhotoModelStatus{}, "unknown", "unknown", ""},
		{PhotoModelStatus{State: "idle"}, PhotoModelStatus{State: "unused"}, "idle", "unused", ""},
		{PhotoModelStatus{State: "cpu"}, PhotoModelStatus{State: "loading"}, "cpu", "loading", ""},
		{PhotoModelStatus{State: "failed", Reason: "space"}, PhotoModelStatus{State: "ready"}, "failed", "ready", "space"},
		{PhotoModelStatus{State: "unexpected", Reason: "raw error"}, PhotoModelStatus{State: "failed", Reason: "raw error"}, "unknown", "failed", "unknown"},
	} {
		st := SanitizeComponentStatus(MLStatusFromSnapshot(MLSnapshot{
			Configured: true, Live: true, Ready: true, StatusAccessible: true, ImageModel: test.image, TextModel: test.text,
		}))
		details := st.Details
		if details["image_model"] != test.wantImage || details["text_model"] != test.wantText ||
			details["image_model_reason"]+details["text_model_reason"] != test.wantReason {
			t.Errorf("model details = %v for %+v", details, test)
		}
		if test.wantReason == "" && st.State != StatusOK || test.wantReason != "" && (st.State != StatusDegraded || st.ReasonCode != "ml_photo_model_unavailable") {
			t.Errorf("unexpected model status %+v for %+v", st, test)
		}
	}
}
