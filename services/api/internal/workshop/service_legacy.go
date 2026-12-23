package workshop

import (
	"encoding/json"
	"time"
)

// LegacyServices is immutable takeover evidence. The captured zone belongs to
// the imported deadlines even after a later reporting zone change.
type LegacyServices struct {
	Zone      string                  `json:"zone"`
	Intervals []LegacyServiceInterval `json:"intervals"`
	Events    []LegacyServiceEvent    `json:"events"`
}

type LegacyServiceInterval struct {
	ID            string    `json:"id"`
	PartID        string    `json:"partId"`
	Name          string    `json:"name"`
	IntervalType  string    `json:"intervalType"`
	Metric        Metric    `json:"metric"`
	Limit         float64   `json:"limit"`
	Recurring     *bool     `json:"recurring"`
	LastServiceAt time.Time `json:"lastServiceAt,omitzero"`
	LastDistanceM *float64  `json:"lastDistanceM"`
	LastValue     *float64  `json:"lastValue"`
	NextDueAt     time.Time `json:"nextDueAt,omitzero"`
}

// MetricSnapshot and distance are observations taken at entry time. They
// cannot establish the counter at a backdated service. Monetary evidence
// remains in LegacyCost, keyed by the same service ID.
type LegacyServiceEvent struct {
	ID             string          `json:"id"`
	PartID         string          `json:"partId"`
	IntervalID     string          `json:"intervalId,omitempty"`
	At             time.Time       `json:"at"`
	DistanceM      *float64        `json:"distanceM"`
	Description    *string         `json:"description"`
	Notes          *string         `json:"notes"`
	MetricSnapshot json.RawMessage `json:"metricSnapshot"`
	CreatedAt      time.Time       `json:"createdAt,omitzero"`
	ReceiptIDs     []string        `json:"receiptIds,omitempty"`
}

func (s *LegacyServices) Remap(resolve ReferenceMapper) error {
	r := remapper{resolve: resolve}
	for i := range s.Intervals {
		v := &s.Intervals[i]
		r.ref(legacyInterval, &v.ID)
		r.ref(PartTarget, &v.PartID)
	}
	for i := range s.Events {
		v := &s.Events[i]
		r.ref(legacyEvent, &v.ID)
		r.ref(PartTarget, &v.PartID)
		r.ref(legacyInterval, &v.IntervalID)
		r.refs(legacyDocument, v.ReceiptIDs)
	}
	return r.err
}
