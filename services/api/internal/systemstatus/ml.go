package systemstatus

import (
	"regexp"
	"strconv"
	"time"
)

type NATSSnapshot struct {
	Configured             bool
	Connected              bool
	JetStreamOK            bool
	IntrospectionAvailable bool
	StreamPresent          bool
	ConsumersPresent       bool
	OldestPendingAgeSec    int64
	PendingMessages        int
	Redelivered            int
	DisabledConsumerCount  int
	CheckedAt              time.Time
}

// ModelStatus is the state of a model in the ML service and, for one that can
// use the graphics card, where it calculates.
type ModelStatus struct {
	State  string `json:"state"`
	Name   string `json:"name,omitempty"`
	Reason string `json:"reason"`
}

type MLSnapshot struct {
	ImageModel       ModelStatus
	TextModel        ModelStatus
	SpeechModel      ModelStatus
	Configured       bool
	Live             bool
	Ready            bool
	StatusChecked    bool
	StatusAccessible bool
	Version          string
	Build            BuildInfo
	MetricsAvailable bool
	LLMBrokerStatus  string
	RoleStatuses     map[string]string
	MissingRoles     []string
	StorageReady     bool
	Superuser        bool // the service works as a superuser of the database
	CheckedAt        time.Time
}

func NATSStatusFromSnapshot(s NATSSnapshot) ComponentStatus {
	st := ComponentStatus{
		Key:       "nats",
		Label:     "NATS / JetStream",
		State:     StatusOK,
		CheckedAt: checkedAtOrNow(s.CheckedAt),
		Details: map[string]string{
			"pending_message_count":      strconv.Itoa(s.PendingMessages),
			"redelivered_count":          strconv.Itoa(s.Redelivered),
			"disabled_consumer_count":    strconv.Itoa(s.DisabledConsumerCount),
			"oldest_pending_age_seconds": strconv.FormatInt(s.OldestPendingAgeSec, 10),
		},
	}
	if !s.Configured && !s.Connected {
		st.State = StatusNotConfigured
		st.ReasonCode = "nats_not_configured"
		return st
	}
	if !s.Connected || !s.JetStreamOK {
		st.State = StatusUnavailable
		st.ReasonCode = "nats_unavailable"
		return st
	}
	if !s.IntrospectionAvailable {
		st.State = StatusUnknown
		st.ReasonCode = "jetstream_introspection_unavailable"
		return st
	}
	if !s.StreamPresent {
		st.State = StatusDegraded
		st.ReasonCode = "jetstream_stream_missing"
		return st
	}
	if !s.ConsumersPresent {
		st.State = StatusDegraded
		st.ReasonCode = "jetstream_consumers_missing"
		return st
	}
	if s.OldestPendingAgeSec > 3600 || s.Redelivered > 0 {
		st.State = StatusDegraded
		st.ReasonCode = "consumer_lag"
	}
	return st
}

// Allow only bounded device labels from the worker's PCI name table.
var cardName = regexp.MustCompile(`^(AMD|Intel) [A-Za-z0-9][A-Za-z0-9 ._()+/,'&\[\]-]{0,115}$`)

// Older workers omit the model fields. Only known reason codes belong in
// the admin view and diagnostic export, never a driver's error message.
func (m ModelStatus) addDetails(details map[string]string, key string) {
	details[key] = "unknown"
	switch m.State {
	case "loading", "ready", "unused", "missing", "off":
		details[key] = m.State
	case "gpu":
		if key != "text_model" {
			details[key] = m.State
			if cardName.MatchString(m.Name) && RedactDiagnosticString(m.Name) == m.Name {
				details[key+"_name"] = m.Name
			}
		}
	case "cpu", "idle":
		details[key] = m.State
		if key != "text_model" && m.Reason != "" {
			switch m.Reason {
			case "access", "check", "slow", "crash", "memory", "redelivery", "recording":
				details[key+"_reason"] = m.Reason
			default:
				details[key+"_reason"] = "unknown"
			}
		}
	case "failed":
		details[key] = m.State
		switch m.Reason {
		case "space", "storage", "connection", "source", "checksum", "runtime":
			details[key+"_reason"] = m.Reason
		default:
			details[key+"_reason"] = "unknown"
		}
	}
}

func MLStatusFromSnapshot(s MLSnapshot) ComponentStatus {
	st := ComponentStatus{
		Key:       "ml",
		Label:     "ML service",
		State:     StatusOK,
		CheckedAt: checkedAtOrNow(s.CheckedAt),
		Details: map[string]string{
			"version":            s.Version,
			"missing_role_count": strconv.Itoa(len(s.MissingRoles)),
			"status_accessible":  strconv.FormatBool(s.StatusAccessible),
			"metrics_available":  strconv.FormatBool(s.MetricsAvailable),
			"llm_broker_status":  s.LLMBrokerStatus,
		},
	}
	if !s.Configured && !s.Live && !s.Ready {
		st.State = StatusDisabled
		st.ReasonCode = "ml_disabled"
		return st
	}
	s.ImageModel.addDetails(st.Details, "image_model")
	s.TextModel.addDetails(st.Details, "text_model")
	s.SpeechModel.addDetails(st.Details, "speech_model")
	if !s.Live {
		st.State = StatusUnavailable
		st.ReasonCode = "ml_unreachable"
		return st
	}
	if s.StatusChecked && !s.StatusAccessible {
		st.State = StatusDegraded
		st.ReasonCode = "ml_status_unavailable"
		return st
	}
	if !s.Ready {
		st.State = StatusDegraded
		st.ReasonCode = "ml_not_ready"
		return st
	}
	if s.ImageModel.State == "failed" || s.TextModel.State == "failed" {
		st.State = StatusDegraded
		st.ReasonCode = "ml_photo_model_unavailable"
		return st
	}
	if s.SpeechModel.State == "failed" {
		st.State = StatusDegraded
		st.ReasonCode = "ml_speech_model_unavailable"
		return st
	}
	if len(s.MissingRoles) > 0 || s.LLMBrokerStatus == "degraded" {
		st.State = StatusDegraded
		st.ReasonCode = "ml_roles_unavailable"
	}
	return st
}
