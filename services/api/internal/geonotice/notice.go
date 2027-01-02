// Package geonotice keeps notices about places that apply for a limited
// time, such as closed trails and avalanche reports: it loads them from their
// sources, stores them and answers what the map shows.
//
// A source delivers its whole stock with every load; the stock replaces the
// stored one in one transaction. What the sources have in common lives here:
// validity, licenses, storage and map tiles. A source adds an adapter (Feed)
// and an entry in sources.json with the terms that were checked.
package geonotice

import (
	"time"

	"github.com/paulmach/orb"
)

// Kinds of a notice.
const (
	KindClosure = "closure"
	KindHint    = "hint"
	// KindAvalanche is an avalanche report, with its details in Report.
	KindAvalanche = "avalanche"
	KindWeather   = "weather"
)

// ReasonOther stands for a reason without a name of its own.
const ReasonOther = "other"

// Activities a notice can concern. Access means entering the area at all.
const (
	ActivityAccess        = "access"
	ActivityCycling       = "cycling"
	ActivityClimbing      = "climbing"
	ActivityRiding        = "riding"
	ActivityDogs          = "dogs"
	ActivitySnow          = "snow"
	ActivityWater         = "water"
	ActivityAir           = "air"
	ActivityMotorVehicles = "motor_vehicles"
	ActivityOther         = "other"
)

// License is the name and address of a license as the source states them.
type License struct {
	Name string `json:"name"`
	URI  string `json:"uri"`
}

// Party is a publisher or an organization behind a notice.
type Party struct {
	ID   string `json:"-"`
	Name string `json:"name"`
	URL  string `json:"url,omitempty"`
}

// Way is a section of an OSM way, as shares of its length. A Start behind
// End runs against the order of the nodes.
type Way struct {
	ID         int64
	Start, End float64
}

// Notice is one notice in the form every source is translated to.
type Notice struct {
	Kind         string
	Reason       string
	Activities   []string
	Names        map[string]string // by language
	Descriptions map[string]string // by language
	URL          string
	// From and Until are the first instant and the first instant after the
	// end. EndProvisional says that the source knows no end and Until is a
	// technical date: the notice applies until the source drops it.
	From, Until    time.Time
	EndProvisional bool
	Zone           string
	DayFrom        string // "HH:MM:SS", "" without a daily window
	DayUntil       string
	OneWay         bool // the ways apply only from Start to End
	Ways           []Way
	Areas          []Area
	UpdatedAt      time.Time
	Weather        *Warning `json:",omitempty"`
	Report         *Report  // of an avalanche report, else nil
}

// Area is one geometry of a notice and the place of its symbol.
type Area struct {
	Geometry  orb.Geometry
	Symbol    orb.Point
	Elevation *Elevation `json:",omitempty"`
	// Region and Names (by language) are set when the area is a region that
	// the source knows by an identifier.
	Region string
	Names  map[string]string
}

// Entry is one record of a source: a notice, or why there is none.
type Entry struct {
	ID           string // identifier at the source
	License      License
	Publisher    Party
	Organization Party
	Notice       *Notice // nil when Problem is set
	Problem      string  // why the record cannot be read
	// Lifted: the record says that the notice no longer applies.
	Lifted bool
}
