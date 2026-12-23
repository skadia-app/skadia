package workshop

import (
	"math"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/gearmetrics"
)

// Opening covers all uses strictly before At for one target and metric.
// Source identifies the original record or method, even after an import.
type Opening struct {
	Target    Target    `json:"target"`
	At        time.Time `json:"at"`
	Value     float64   `json:"value"`
	Source    string    `json:"source"`
	Estimated bool      `json:"estimated"`
}

type CounterSource string

// Evidence accounts for a metric's recorded contributions and omissions.
// Minimum excludes provisional assignments, which still count in Value.
type Evidence struct {
	Value       float64 `json:"value"`
	Minimum     float64 `json:"minimum"`
	Missing     int     `json:"missing"`
	Conflicts   int     `json:"conflicts"`
	Provisional bool    `json:"provisional"`
}

// Certainty tells how a total is to be read. An estimate also carries the
// smaller amount the evidence proves; a minimum is that proven amount.
type Certainty string

// MetricCertainty qualifies one metric on its own. HistoryGap marks time
// without known usage; MissingReadings counts known uses that lack only this
// metric.
type MetricCertainty struct {
	Certainty       Certainty `json:"certainty"`
	HistoryGap      bool      `json:"historyGap"`
	MissingReadings int       `json:"missingReadings"`
}

// Counter separates the displayed total from the minimum supported by the
// evidence. Before remains inspectable even when covered by an opening.
// Unattributed is the portion of a credited balance without matching uses.
type Counter struct {
	Value        float64       `json:"value"`
	Minimum      float64       `json:"minimum"`
	Unattributed float64       `json:"unattributed"`
	Source       CounterSource `json:"source"`
	Complete     bool          `json:"complete"`
	Conflict     bool          `json:"conflict"`
	Estimated    bool          `json:"estimated"`
	Provisional  bool          `json:"provisional"`
	MetricCertainty
	Opening   *Opening `json:"opening,omitempty"`
	Confirmed *float64 `json:"confirmed,omitempty"`
	Before    Evidence `json:"before"`
	After     Evidence `json:"after"`
}

var usageMetrics = gearmetrics.For(gearmetrics.Counter)

func validBalance(m Metric, v float64) bool {
	return m.Is(gearmetrics.Counter) && validAmount(v) && (!m.Whole() || (v == math.Trunc(v) && v <= 1<<53))
}
