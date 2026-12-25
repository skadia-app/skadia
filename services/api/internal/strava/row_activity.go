package strava

import (
	"context"
	"log/slog"

	"github.com/skadia-app/skadia/services/api/internal/importer"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/sport"
)

// activityRows reads the rows of activities.csv.
type activityRows struct {
	rows        [][]string // below the header
	hdr         map[string]int
	distanceCol int // the one in metres, -1 if there is only one
	maxHRCols   []int
	commuteCols []int
	gearByName  func(name string) (namedGear, error)
	gearNumbers map[string][]string
	canAsk      bool // the account can be asked about open gear
}

func newActivityRows(ctx context.Context, params ImportParams, rows [][]string) (*activityRows, error) {
	gearByName, err := stravaGearLookup(ctx, params)
	if err != nil {
		return nil, err
	}
	canAsk, err := params.DB.WorkshopTakenOver(ctx, params.UserID)
	if err != nil {
		return nil, err
	}
	hdr := CSVHeader(rows[0])
	return &activityRows{
		rows: rows[1:], hdr: hdr,
		// Several columns are called like this. The second one is in metres.
		distanceCol: findNthColMulti(rows[0], 2, "Distanz", "Distance"),
		maxHRCols:   findCols(rows[0], "Max. Herzfrequenz", "Max Heart Rate"),
		commuteCols: findCols(rows[0], "Pendeln", "Commute"),
		gearByName:  gearByName, gearNumbers: stravaGearNumbers(rows[1:], hdr), canAsk: canAsk,
	}, nil
}

// rowActivity is the activity a row describes, before the values of its file
// are added.
type rowActivity struct {
	data       *model.ActivityData
	tags       []string
	otherMaxHR int // less reliable than the one in data
	gear       rowGear
	gearErr    error
	sportErr   error // data is nil
}

// rowGear is the gear a row names.
type rowGear struct {
	id         string   // empty if the names leave it open
	candidates []string // what they can stand for
	open       bool     // stays unassigned without the account being asked
}

// named returns the certain gear or else the candidates.
func (g rowGear) named() []string {
	if g.id != "" {
		return []string{g.id}
	}
	return g.candidates
}

// assignTo leaves open gear to the account.
func (g rowGear) assignTo(data *model.ActivityData) {
	if g.id != "" {
		data.ImportGearIDs = []string{g.id}
	}
	importer.ProposeRecordedGear(data, g.candidates...)
}

// activity reads the row with this index. The import adds the recording to the
// data, so it is not kept for the other rows.
func (r *activityRows) activity(index int) (a rowActivity) {
	row, hdr := r.rows[index], r.hdr
	if a.gear, a.gearErr = r.gear(index); a.gearErr != nil {
		return a
	}
	fields, err := normalizeStravaSportFields(hdrVal(row, hdr, "Aktivitätsart"), index+1)
	if err != nil {
		a.sportErr = err
		return a
	}
	a.tags = stravaTags(row, hdr)
	fields.applyElectricTag(a.tags)
	start, _ := parseStravaDateTime(hdrVal(row, hdr, "Aktivitätsdatum"))
	data := &model.ActivityData{
		Source: "Strava", StartedAt: start,
		SportType: fields.SportType, SubType: fields.SubType,
		IsElectric: fields.IsElectric, IsVirtual: fields.IsVirtual,
		IsIndoor:  fields.IsIndoor || sport.IsIndoor(fields.SportType, fields.SubType),
		IsCommute: isStravaCommute(row, r.commuteCols, a.tags),
		Title:     hdrVal(row, hdr, "Name der Aktivität"),
		// The stored summary keeps the text only in its source fields.
		Description: hdrVal(row, hdr, "Aktivitätsbeschreibung"),
	}
	a.data = data

	// Power is not read from the row. Strava estimates it without a power meter,
	// so only the activity file provides it.
	positive := func(col string) float64 {
		if v, _ := parseGermanFloat(hdrVal(row, hdr, col)); v > 0 {
			return v
		}
		return 0
	}
	applyCSVTimes(data, row, hdr)
	distance, _ := parseGermanFloat(hdrVal(row, hdr, "Distanz"))
	if r.distanceCol >= 0 {
		if v, ok := parseNumber(colVal(row, r.distanceCol)); ok {
			distance = v
		}
	}
	if distance > 0 {
		data.DistanceM, data.TotalsOrigins.Distance = distance, model.OriginPlatform
	}
	if gain := positive("Höhenzunahme"); gain > 0 {
		data.ElevationGainM, data.TotalsOrigins.Elevation = gain, model.OriginPlatform
	}
	data.ElevationLossM = positive("Höhenunterschied")
	data.MaxElevationM, _ = parseGermanFloat(hdrVal(row, hdr, "Max. Höhe"))
	data.MinElevationM, _ = parseGermanFloat(hdrVal(row, hdr, "Min. Höhe"))
	data.MaxSpeedMS = positive("Höchstgeschw.")
	data.AvgSpeedMS = positive("Durchschnittliche Geschwindigkeit")
	data.AvgHeartRate = positive("Durchschnittliche Herzfrequenz")
	data.MaxHeartRate, a.otherMaxHR = stravaMaxHeartRates(row, r.maxHRCols)
	data.AvgCadence = positive("Durchschnittliche Trittfrequenz")
	calories, _ := parseGermanInt(hdrVal(row, hdr, "Kalorien"))
	data.TotalCalories = max(0, calories)
	data.AvgTemperatureC, _ = parseGermanFloat(hdrVal(row, hdr, "Durchschnittliche Temperatur"))
	data.TSS = positive("Trainingsbelastung")
	data.Reported = reportedValues(data, a.otherMaxHR)
	return a
}

func (r *activityRows) gear(index int) (gear rowGear, err error) {
	names := stravaActivityGearNames(r.rows[index], r.hdr)
	if len(names) == 1 {
		names = append(names, r.gearNumbers[names[0]]...)
	}
	if gear.id, gear.candidates, err = resolveStravaActivityGear(names, r.gearByName); err != nil {
		return rowGear{}, err
	}
	// Open gear is proposed if the account can be asked about it.
	gear.open = len(names) > 0 && gear.id == "" && (!r.canAsk || len(gear.candidates) == 0)
	if gear.open && len(gear.candidates) == 0 {
		slog.Debug("strava activities: gear not found for activity assignment", "module", "activities", "row", index+1)
	}
	return gear, nil
}

// settleSport reconciles the recorded sport in data with the reported one. The
// coarsest details of the row only fill what is still open.
func (a rowActivity) settleSport(reported *importer.PlatformSport, data *model.ActivityData) {
	reported.Apply(data)
	if reported != nil && reported.ContradictsRecording() {
		// Only now the coarse tag matters for the question.
		applyOffroadTag(reported.Reported.Sport, &reported.Reported.SubType, a.tags)
	}
	applyOffroadTag(data.SportType, &data.SubType, a.tags)
}

// withRecording returns the data of the activity together with those of its
// recording, which is nil if it has none.
func (a rowActivity) withRecording(recording *model.ActivityData, format string, plan recordingPlan, reported *importer.PlatformSport) *model.ActivityData {
	data, otherMaxHR := a.data, a.otherMaxHR
	if recording != nil {
		if plan.partial {
			data, otherMaxHR = ofRecording(data, recording, plan.period), 0
		}
		mergeActivityData(data, recording)
		data.FileFormat = format
		a.settleSport(reported, data)
	}
	// The coarsest and least reliable details fill what is still open.
	if data.MaxHeartRate == 0 {
		data.MaxHeartRate = otherMaxHR
	}
	applyOffroadTag(data.SportType, &data.SubType, a.tags)
	a.gear.assignTo(data)
	return data
}
