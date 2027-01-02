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

func TestModelStatusDetails(t *testing.T) {
	for _, test := range []struct {
		image, text                     ModelStatus
		wantImage, wantText, wantReason string
	}{
		{ModelStatus{}, ModelStatus{}, "unknown", "unknown", ""},
		{ModelStatus{State: "idle"}, ModelStatus{State: "unused"}, "idle", "unused", ""},
		{ModelStatus{State: "cpu"}, ModelStatus{State: "loading"}, "cpu", "loading", ""},
		{ModelStatus{State: "failed", Reason: "space"}, ModelStatus{State: "ready"}, "failed", "ready", "space"},
		{ModelStatus{State: "unexpected", Reason: "raw error"}, ModelStatus{State: "failed", Reason: "raw error"}, "unknown", "failed", "unknown"},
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

func TestGraphicsCardAndFallbackDoNotDegradeService(t *testing.T) {
	check := func(model ModelStatus, name, reason string) {
		t.Helper()
		got := SanitizeComponentStatus(MLStatusFromSnapshot(MLSnapshot{
			Configured: true, Live: true, Ready: true, StatusAccessible: true, ImageModel: model,
		}))
		if got.State != StatusOK || got.Details["image_model"] != model.State ||
			got.Details["image_model_name"] != name || got.Details["image_model_reason"] != reason {
			t.Errorf("unexpected graphics status %+v for %+v", got, model)
		}
	}
	const label = "AMD Test XL/XT [Example 1/2]"
	check(ModelStatus{State: "gpu", Name: label, Reason: "private"}, label, "")
	check(ModelStatus{State: "gpu", Name: "AMD Test 00000000-0000-0000-0000-000000000000"}, "", "")
	check(ModelStatus{State: "gpu", Name: "driver error"}, "", "")
	check(ModelStatus{State: "cpu", Name: label, Reason: "raw error"}, "", "unknown")
	check(ModelStatus{State: "idle"}, "", "")
	for _, reason := range []string{"access", "check", "slow", "crash", "memory", "redelivery"} {
		check(ModelStatus{State: "cpu", Reason: reason}, "", reason)
		check(ModelStatus{State: "idle", Reason: reason}, "", reason)
	}
}

func TestSpeechModelStatus(t *testing.T) {
	const label = "AMD Test XL/XT [Example 1/2]"
	for _, test := range []struct {
		model              ModelStatus
		want, name, reason string
	}{
		{ModelStatus{}, "unknown", "", ""}, // an older service
		{ModelStatus{State: "off"}, "off", "", ""},
		{ModelStatus{State: "missing"}, "missing", "", ""},
		{ModelStatus{State: "loading"}, "loading", "", ""},
		{ModelStatus{State: "gpu", Name: label}, "gpu", label, ""},
		{ModelStatus{State: "gpu", Name: "driver error"}, "gpu", "", ""},
		{ModelStatus{State: "cpu", Reason: "recording"}, "cpu", "", "recording"},
		{ModelStatus{State: "cpu", Reason: "raw error"}, "cpu", "", "unknown"},
		{ModelStatus{State: "failed", Reason: "checksum"}, "failed", "", "checksum"},
	} {
		got := SanitizeComponentStatus(MLStatusFromSnapshot(MLSnapshot{
			Configured: true, Live: true, Ready: true, StatusAccessible: true, SpeechModel: test.model,
		}))
		if d := got.Details; d["speech_model"] != test.want || d["speech_model_name"] != test.name || d["speech_model_reason"] != test.reason {
			t.Errorf("details %v for %+v", d, test.model)
		}
		failed := test.want == "failed"
		if failed != (got.State == StatusDegraded && got.ReasonCode == "ml_speech_model_unavailable") || !failed && got.State != StatusOK {
			t.Errorf("status %s %s for %+v", got.State, got.ReasonCode, test.model)
		}
	}
}
