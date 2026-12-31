package garminapi

// Answers about the menstrual cycle and pregnancy.
//
// Names and units follow the published description of the API, corrected where
// real answers differ. A missing number or switch is nil, a missing text is
// empty. Times are text or milliseconds, as the field type shows.

type CycleSummary struct {
	Analysis               *CycleAnalysis `json:"analysis"`
	CurrentPhase           *float64       `json:"currentPhase"`
	CycleType              string         `json:"cycleType"`
	DayInCycle             *float64       `json:"dayInCycle"`
	DaysUntilNextPhase     *float64       `json:"daysUntilNextPhase"`
	DeliveryDate           Date           `json:"deliveryDate"`
	DueDate                Date           `json:"dueDate"`
	EducationContentMod    *float64       `json:"educationContentMod"`
	EndDate                Date           `json:"endDate"`
	FeedbackPhrase         string         `json:"feedbackPhrase"`
	FertileWindowStart     *float64       `json:"fertileWindowStart"`
	IsSkinTempMct          *bool          `json:"isSkinTempMct"`
	LengthOfCurrentPhase   *float64       `json:"lengthOfCurrentPhase"`
	LengthOfFertileWindow  *float64       `json:"lengthOfFertileWindow"`
	LutealPhaseStart       *float64       `json:"lutealPhaseStart"`
	NumberOfWeek           *float64       `json:"numberOfWeek"`
	OverlapCycleList       []OverlapCycle `json:"overlapCycleList"`
	PeriodLength           *float64       `json:"periodLength"`
	PredictedCycle         *bool          `json:"predictedCycle"`
	PredictedCycleLength   *float64       `json:"predictedCycleLength"`
	PredictedOvulationDate Date           `json:"predictedOvulationDate"`
	PregnancyCycle         *bool          `json:"pregnancyCycle"`
	StartDate              Date           `json:"startDate"`
}

type CycleAnalysis struct {
	CycleTypeAnalysis     *CycleTypeAnalysis `json:"cycleTypeAnalysis"`
	PerimenopauseDetected *bool              `json:"perimenopauseDetected"`
}

type CycleTypeAnalysis struct {
	CycleLengthDeviationDays      *float64 `json:"cycleLengthDeviationDays"`
	CycleStartDate                Date     `json:"cycleStartDate"`
	CycleType                     string   `json:"cycleType"`
	CycleVariability              *float64 `json:"cycleVariability"`
	CycleVariabilityClassifier    string   `json:"cycleVariabilityClassifier"`
	FollicularLengthDeviationDays *float64 `json:"follicularLengthDeviationDays"`
	HasAmenorrhea                 *bool    `json:"hasAmenorrhea"`
	IsAtypical                    *bool    `json:"isAtypical"`
	LutealLengthDeviationDays     *float64 `json:"lutealLengthDeviationDays"`
	MedianCycleLength             *float64 `json:"medianCycleLength"`
	MedianCycleLengthClassifier   string   `json:"medianCycleLengthClassifier"`
	PeriodLengthDeviationDays     *float64 `json:"periodLengthDeviationDays"`
	ProlongedPeriods              *float64 `json:"prolongedPeriods"`
	ProlongedPeriodsClassifier    string   `json:"prolongedPeriodsClassifier"`
}

type OverlapCycle struct {
	PeriodLength *float64 `json:"periodLength"`
	StartDate    Date     `json:"startDate"`
}

type CycleDay struct {
	DayLog      *CycleLog        `json:"dayLog"`
	DaySummary  *CycleSummary    `json:"daySummary"`
	WeightGoals *WeightGoalRange `json:"weightGoals"`
}

type CycleLog struct {
	BabyMovements   []BabyMovement `json:"babyMovements"`
	CalendarDate    Date           `json:"calendarDate"`
	Discharge       []string       `json:"discharge"`
	Flow            string         `json:"flow"`
	HasBabyMovement *bool          `json:"hasBabyMovement"`
	HasGlucoseLog   *bool          `json:"hasGlucoseLog"`
	Moods           []string       `json:"moods"`
	Notes           string         `json:"notes"`
	OvulationDay    *bool          `json:"ovulationDay"`
	ReportTimestamp Time           `json:"reportTimestamp"`
	SexDrive        string         `json:"sexDrive"`
	SexualActivity  string         `json:"sexualActivity"`
	Symptoms        []string       `json:"symptoms"`
	UserProfilePk   *int64         `json:"userProfilePk"`
}

type BabyMovement struct {
	Count          *float64 `json:"count"`
	Duration       *float64 `json:"duration"`
	MovementType   string   `json:"movementType"`
	StartTimestamp Time     `json:"startTimestamp"`
}

type WeightGoalRange struct {
	HighWeightGoalInGrams *float64 `json:"highWeightGoalInGrams"`
	LowWeightGoalInGrams  *float64 `json:"lowWeightGoalInGrams"`
	WeekNum               *float64 `json:"weekNum"`
}
