package garminapi

import "encoding/json"

// Answers about health, body and settings.
//
// Names and units follow the published description of the API, corrected where
// real answers differ. A missing number or switch is nil, a missing text is
// empty. Times are text or milliseconds, as the field type shows.

type HeartRateZones struct {
	TrainingMethod                string   `json:"trainingMethod"`
	RestingHeartRateUsed          *float64 `json:"restingHeartRateUsed"`
	LactateThresholdHeartRateUsed *float64 `json:"lactateThresholdHeartRateUsed"`
	Zone1Floor                    *float64 `json:"zone1Floor"`
	Zone2Floor                    *float64 `json:"zone2Floor"`
	Zone3Floor                    *float64 `json:"zone3Floor"`
	Zone4Floor                    *float64 `json:"zone4Floor"`
	Zone5Floor                    *float64 `json:"zone5Floor"`
	MaxHeartRateUsed              *float64 `json:"maxHeartRateUsed"`
	RestingHrAutoUpdateUsed       *bool    `json:"restingHrAutoUpdateUsed"`
	Sport                         string   `json:"sport"`
}

type FitnessAge struct {
	ChronologicalAge     *float64                       `json:"chronologicalAge"`
	FitnessAge           *float64                       `json:"fitnessAge"`
	AchievableFitnessAge *float64                       `json:"achievableFitnessAge"`
	PreviousFitnessAge   *float64                       `json:"previousFitnessAge"`
	Components           map[string]FitnessAgeComponent `json:"components"`
	LastUpdated          string                         `json:"lastUpdated"`
	InvalidReason        string                         `json:"invalidReason"`
}

type FitnessAgeComponent struct {
	Value               *float64 `json:"value"`
	TargetValue         *float64 `json:"targetValue"`
	ImprovementValue    *float64 `json:"improvementValue"`
	PotentialAge        *float64 `json:"potentialAge"`
	Priority            *float64 `json:"priority"`
	Stale               *bool    `json:"stale"`
	StaleInputs         []string `json:"staleInputs"`
	LastMeasurementDate string   `json:"lastMeasurementDate"`
	NumOfWeeksForIm     *float64 `json:"numOfWeeksForIm"`
}

type WeightGoals struct {
	UserGoals      []WeightGoal       `json:"userGoals"`
	UserGoalRanges []WeightGoalLimits `json:"userGoalRanges"`
}

type WeightGoal struct {
	UserGoalCategory   string   `json:"userGoalCategory"`
	UserGoalType       string   `json:"userGoalType"`
	StartDate          Date     `json:"startDate"`
	EndDate            Date     `json:"endDate"`
	GoalName           string   `json:"goalName"`
	GoalValue          *float64 `json:"goalValue"`
	UpdateDate         Time     `json:"updateDate"`
	CreateDate         Time     `json:"createDate"`
	TrackingPeriodType string   `json:"trackingPeriodType"`
}

type WeightGoalLimits struct {
	UserGoalCategory      string   `json:"userGoalCategory"`
	UserGoalType          string   `json:"userGoalType"`
	StartDate             Date     `json:"startDate"`
	EndDate               Date     `json:"endDate"`
	LowWeightGoalInGrams  *float64 `json:"lowWeightGoalInGrams"`
	HighWeightGoalInGrams *float64 `json:"highWeightGoalInGrams"`
	WeekNum               *float64 `json:"weekNum"`
	TrackingPeriodType    string   `json:"trackingPeriodType"`
}

type HRVChart struct {
	UserProfilePk            *int64       `json:"userProfilePk"`
	HRVSummary               *HRVSummary  `json:"hrvSummary"`
	HRVReadings              []HRVReading `json:"hrvReadings"`
	StartTimestampGMT        string       `json:"startTimestampGMT"`
	EndTimestampGMT          string       `json:"endTimestampGMT"`
	StartTimestampLocal      string       `json:"startTimestampLocal"`
	EndTimestampLocal        string       `json:"endTimestampLocal"`
	SleepStartTimestampGMT   string       `json:"sleepStartTimestampGMT"`
	SleepEndTimestampGMT     string       `json:"sleepEndTimestampGMT"`
	SleepStartTimestampLocal string       `json:"sleepStartTimestampLocal"`
	SleepEndTimestampLocal   string       `json:"sleepEndTimestampLocal"`
}

type HRVSummary struct {
	CalendarDate      string         `json:"calendarDate"`
	WeeklyAvg         *float64       `json:"weeklyAvg"`
	LastNightAvg      *float64       `json:"lastNightAvg"`
	LastNight5MinHigh *float64       `json:"lastNight5MinHigh"`
	Baseline          *BaselineScore `json:"baseline"`
	Status            string         `json:"status"`
	FeedbackPhrase    string         `json:"feedbackPhrase"`
	CreateTimeStamp   string         `json:"createTimeStamp"`
}

type BaselineScore struct {
	LowUpper      *float64 `json:"lowUpper"`
	BalancedLow   *float64 `json:"balancedLow"`
	BalancedUpper *float64 `json:"balancedUpper"`
	MarkerValue   *float64 `json:"markerValue"`
}

type HRVReading struct {
	HRVValue         *float64 `json:"hrvValue"`
	ReadingTimeGMT   string   `json:"readingTimeGMT"`
	ReadingTimeLocal string   `json:"readingTimeLocal"`
}

type HRVDailySummary struct {
	HRVSummaries  []HRVSummary `json:"hrvSummaries"`
	UserProfilePk *int64       `json:"userProfilePk"`
}

type MaxMet struct {
	Generic *VO2Max `json:"generic"`
	Cycling *VO2Max `json:"cycling"`
	Rowing  *VO2Max `json:"rowing"`
}

type VO2Max struct {
	CalendarDate       string   `json:"calendarDate"`
	Vo2MaxPreciseValue *float64 `json:"vo2MaxPreciseValue"`
	Vo2MaxValue        *float64 `json:"vo2MaxValue"`
}

type DailySleep struct {
	ID                            *int64                    `json:"id"`
	UserProfilePK                 *int64                    `json:"userProfilePK"`
	CalendarDate                  string                    `json:"calendarDate"`
	SleepTimeSeconds              *float64                  `json:"sleepTimeSeconds"`
	NapTimeSeconds                *float64                  `json:"napTimeSeconds"`
	SleepWindowConfirmed          *bool                     `json:"sleepWindowConfirmed"`
	SleepWindowConfirmationType   string                    `json:"sleepWindowConfirmationType"`
	SleepStartTimestampGMT        *int64                    `json:"sleepStartTimestampGMT"`
	SleepEndTimestampGMT          *int64                    `json:"sleepEndTimestampGMT"`
	SleepStartTimestampLocal      *int64                    `json:"sleepStartTimestampLocal"`
	SleepEndTimestampLocal        *int64                    `json:"sleepEndTimestampLocal"`
	AutoSleepStartTimestampGMT    *int64                    `json:"autoSleepStartTimestampGMT"`
	AutoSleepEndTimestampGMT      *int64                    `json:"autoSleepEndTimestampGMT"`
	SleepQualityTypePK            string                    `json:"sleepQualityTypePK"`
	SleepResultTypePK             string                    `json:"sleepResultTypePK"`
	UnmeasurableSleepSeconds      *float64                  `json:"unmeasurableSleepSeconds"`
	DeepSleepSeconds              *float64                  `json:"deepSleepSeconds"`
	LightSleepSeconds             *float64                  `json:"lightSleepSeconds"`
	RemSleepSeconds               *float64                  `json:"remSleepSeconds"`
	AwakeSleepSeconds             *float64                  `json:"awakeSleepSeconds"`
	DeviceRemCapable              *bool                     `json:"deviceRemCapable"`
	SleepFromDevice               *bool                     `json:"sleepFromDevice"`
	AverageSpO2Value              *float64                  `json:"averageSpO2Value"`
	LowestSpO2Value               *float64                  `json:"lowestSpO2Value"`
	HighestSpO2Value              *float64                  `json:"highestSpO2Value"`
	NumberOfEventsBelowThreshold  *float64                  `json:"numberOfEventsBelowThreshold"`
	AverageSpO2HRSleep            *float64                  `json:"averageSpO2HRSleep"`
	Spo2Threshold                 *float64                  `json:"spo2Threshold"`
	AverageRespirationValue       *float64                  `json:"averageRespirationValue"`
	LowestRespirationValue        *float64                  `json:"lowestRespirationValue"`
	HighestRespirationValue       *float64                  `json:"highestRespirationValue"`
	AwakeCount                    *float64                  `json:"awakeCount"`
	AvgSleepStress                *float64                  `json:"avgSleepStress"`
	AgeGroup                      string                    `json:"ageGroup"`
	AvgHeartRate                  *float64                  `json:"avgHeartRate"`
	SleepScoreFeedback            string                    `json:"sleepScoreFeedback"`
	SleepScoreInsight             string                    `json:"sleepScoreInsight"`
	SleepScorePersonalizedInsight string                    `json:"sleepScorePersonalizedInsight"`
	SleepScores                   map[string]SleepScoreItem `json:"sleepScores"`
	UserNote                      string                    `json:"userNote"`
	KidSleepNote                  string                    `json:"kidSleepNote"`
	SleepVersion                  *float64                  `json:"sleepVersion"`
	SleepNeed                     *SleepNeed                `json:"sleepNeed"`
	NextSleepNeed                 *SleepNeed                `json:"nextSleepNeed"`
	DailyNapDTOS                  []DailyNap                `json:"dailyNapDTOS"`
	BreathingDisruptionSeverity   string                    `json:"breathingDisruptionSeverity"`
	SleepAlignment                *SleepAlignment           `json:"sleepAlignment"`
}

type SleepScoreItem struct {
	Value               *float64 `json:"value"`
	QualifierKey        string   `json:"qualifierKey"`
	OptimalStart        *float64 `json:"optimalStart"`
	OptimalEnd          *float64 `json:"optimalEnd"`
	IdealStartInSeconds *float64 `json:"idealStartInSeconds"`
	IdealEndInSeconds   *float64 `json:"idealEndInSeconds"`
}

type SleepNeed struct {
	UserProfilePk               *int64   `json:"userProfilePk"`
	CalendarDate                string   `json:"calendarDate"`
	DeviceID                    *int64   `json:"deviceId"`
	TimestampGMT                string   `json:"timestampGmt"`
	Baseline                    *float64 `json:"baseline"`
	Actual                      *float64 `json:"actual"`
	Feedback                    string   `json:"feedback"`
	TrainingFeedback            string   `json:"trainingFeedback"`
	SleepHistoryAdjustment      string   `json:"sleepHistoryAdjustment"`
	HRVAdjustment               string   `json:"hrvAdjustment"`
	NapAdjustment               string   `json:"napAdjustment"`
	DisplayedForTheDay          *bool    `json:"displayedForTheDay"`
	RecommendedBedtimeStartMins *float64 `json:"recommendedBedtimeStartMins"`
	RecommendedBedtimeEndMins   *float64 `json:"recommendedBedtimeEndMins"`
	PreferredActivityTracker    *bool    `json:"preferredActivityTracker"`
}

type DailyNap struct {
	UserProfilePK        *int64   `json:"userProfilePK"`
	DeviceID             *int64   `json:"deviceId"`
	CalendarDate         string   `json:"calendarDate"`
	NapTimeSec           *float64 `json:"napTimeSec"`
	NapStartTimestampGMT string   `json:"napStartTimestampGMT"`
	NapEndTimestampGMT   string   `json:"napEndTimestampGMT"`
	NapFeedback          string   `json:"napFeedback"`
	NapSource            *float64 `json:"napSource"`
	NapStartTimeOffset   *float64 `json:"napStartTimeOffset"`
	NapEndTimeOffset     *float64 `json:"napEndTimeOffset"`
	CreateTimestampGMT   string   `json:"createTimestampGMT"`
	UpdateTimestampGMT   string   `json:"updateTimestampGMT"`
}

type SleepAlignment struct {
	UserID                         *int64   `json:"userId"`
	CalendarDate                   string   `json:"calendarDate"`
	DeviceID                       *int64   `json:"deviceId"`
	IsPreferredActivityTracker     *bool    `json:"isPreferredActivityTracker"`
	SleepNeedBaselineMins          *float64 `json:"sleepNeedBaselineMins"`
	OptimalSleepWindowStartMins    *float64 `json:"optimalSleepWindowStartMins"`
	OptimalSleepWindowEndMins      *float64 `json:"optimalSleepWindowEndMins"`
	Status                         string   `json:"status"`
	OptimalSleepWindowMidpointMins *float64 `json:"optimalSleepWindowMidpointMins"`
	LastSleepMidpointMins          *float64 `json:"lastSleepMidpointMins"`
}

type UserSettings struct {
	DisplayName               string               `json:"displayName"`
	PreferredLocale           string               `json:"preferredLocale"`
	MeasurementSystem         string               `json:"measurementSystem"`
	FirstDayOfWeek            *DayOfWeek           `json:"firstDayOfWeek"`
	NumberFormat              string               `json:"numberFormat"`
	TimeFormat                *UnitFormat          `json:"timeFormat"`
	DateFormat                *UnitFormat          `json:"dateFormat"`
	PowerFormat               *UnitFormat          `json:"powerFormat"`
	HeartRateFormat           *UnitFormat          `json:"heartRateFormat"`
	TimeZone                  string               `json:"timeZone"`
	HydrationMeasurementUnit  string               `json:"hydrationMeasurementUnit"`
	HydrationContainers       []HydrationContainer `json:"hydrationContainers"`
	GlucoseMeasurementUnit    string               `json:"glucoseMeasurementUnit"`
	GolfDistanceUnit          string               `json:"golfDistanceUnit"`
	GolfElevationUnit         string               `json:"golfElevationUnit"`
	GolfSpeedUnit             string               `json:"golfSpeedUnit"`
	WheelchairModeEnabled     *bool                `json:"wheelchairModeEnabled"`
	AvailableTrainingDays     []string             `json:"availableTrainingDays"`
	PreferredLongTrainingDays []string             `json:"preferredLongTrainingDays"`
}

type DayOfWeek struct {
	DayID              *float64 `json:"dayId"`
	DayName            string   `json:"dayName"`
	SortOrder          *float64 `json:"sortOrder"`
	IsPossibleFirstDay *bool    `json:"isPossibleFirstDay"`
}

type UnitFormat struct {
	FormatID      *int64   `json:"formatId"`
	FormatKey     string   `json:"formatKey"`
	MinFraction   *float64 `json:"minFraction"`
	MaxFraction   *float64 `json:"maxFraction"`
	GroupingUsed  *bool    `json:"groupingUsed"`
	DisplayFormat string   `json:"displayFormat"`
}

type HydrationContainer struct {
	Name   string   `json:"name"`
	Volume *float64 `json:"volume"`
	Unit   string   `json:"unit"`
}

type DailyHydration struct {
	CalendarDate string   `json:"calendarDate"`
	ValueInML    *float64 `json:"valueInML"`
	GoalInML     *float64 `json:"goalInML"`
}

type DailySteps struct {
	CalendarDate  string   `json:"calendarDate"`
	TotalSteps    *float64 `json:"totalSteps"`
	TotalDistance *float64 `json:"totalDistance"`
	StepGoal      *float64 `json:"stepGoal"`
}

type DailyStress struct {
	CalendarDate string              `json:"calendarDate"`
	Values       map[string]*float64 `json:"values"`
}

type DaySummary struct {
	UserProfileID                           *int64                           `json:"userProfileId"`
	DisplayName                             string                           `json:"displayName"`
	TotalKilocalories                       *float64                         `json:"totalKilocalories"`
	ActiveKilocalories                      *float64                         `json:"activeKilocalories"`
	BmrKilocalories                         *float64                         `json:"bmrKilocalories"`
	ConsumedKilocalories                    *float64                         `json:"consumedKilocalories"`
	RemainingKilocalories                   *float64                         `json:"remainingKilocalories"`
	TotalSteps                              *float64                         `json:"totalSteps"`
	NetCalorieGoal                          *float64                         `json:"netCalorieGoal"`
	TotalDistanceMeters                     *float64                         `json:"totalDistanceMeters"`
	WellnessDistanceMeters                  *float64                         `json:"wellnessDistanceMeters"`
	UserDailySummaryID                      *int64                           `json:"userDailySummaryId"`
	CalendarDate                            string                           `json:"calendarDate"`
	UUID                                    string                           `json:"uuid"`
	DailyStepGoal                           *float64                         `json:"dailyStepGoal"`
	DailyPushesGoal                         *float64                         `json:"dailyPushesGoal"`
	TotalPushDistance                       *float64                         `json:"totalPushDistance"`
	TotalPushes                             *float64                         `json:"totalPushes"`
	WellnessStartTimeGMT                    string                           `json:"wellnessStartTimeGmt"`
	WellnessStartTimeLocal                  string                           `json:"wellnessStartTimeLocal"`
	WellnessEndTimeGMT                      string                           `json:"wellnessEndTimeGmt"`
	WellnessEndTimeLocal                    string                           `json:"wellnessEndTimeLocal"`
	DurationInMilliseconds                  *int64                           `json:"durationInMilliseconds"`
	WellnessDescription                     string                           `json:"wellnessDescription"`
	HighlyActiveSeconds                     *float64                         `json:"highlyActiveSeconds"`
	ActiveSeconds                           *float64                         `json:"activeSeconds"`
	SedentarySeconds                        *float64                         `json:"sedentarySeconds"`
	SleepingSeconds                         *float64                         `json:"sleepingSeconds"`
	IncludesWellnessData                    *bool                            `json:"includesWellnessData"`
	IncludesActivityData                    *bool                            `json:"includesActivityData"`
	IncludesCalorieConsumedData             *bool                            `json:"includesCalorieConsumedData"`
	ModerateIntensityMinutes                *float64                         `json:"moderateIntensityMinutes"`
	VigorousIntensityMinutes                *float64                         `json:"vigorousIntensityMinutes"`
	FloorsAscendedInMeters                  *float64                         `json:"floorsAscendedInMeters"`
	FloorsDescendedInMeters                 *float64                         `json:"floorsDescendedInMeters"`
	FloorsAscended                          *float64                         `json:"floorsAscended"`
	FloorsDescended                         *float64                         `json:"floorsDescended"`
	IntensityMinutesGoal                    *float64                         `json:"intensityMinutesGoal"`
	UserFloorsAscendedGoal                  *float64                         `json:"userFloorsAscendedGoal"`
	MinHeartRate                            *float64                         `json:"minHeartRate"`
	MaxHeartRate                            *float64                         `json:"maxHeartRate"`
	RestingHeartRate                        *float64                         `json:"restingHeartRate"`
	LastSevenDaysAvgRestingHeartRate        *float64                         `json:"lastSevenDaysAvgRestingHeartRate"`
	Source                                  string                           `json:"source"`
	AverageStressLevel                      *float64                         `json:"averageStressLevel"`
	MaxStressLevel                          *float64                         `json:"maxStressLevel"`
	StressDuration                          *float64                         `json:"stressDuration"`
	RestStressDuration                      *float64                         `json:"restStressDuration"`
	ActivityStressDuration                  *float64                         `json:"activityStressDuration"`
	UncategorizedStressDuration             *float64                         `json:"uncategorizedStressDuration"`
	TotalStressDuration                     *float64                         `json:"totalStressDuration"`
	LowStressDuration                       *float64                         `json:"lowStressDuration"`
	MediumStressDuration                    *float64                         `json:"mediumStressDuration"`
	HighStressDuration                      *float64                         `json:"highStressDuration"`
	StressPercentage                        *float64                         `json:"stressPercentage"`
	RestStressPercentage                    *float64                         `json:"restStressPercentage"`
	ActivityStressPercentage                *float64                         `json:"activityStressPercentage"`
	UncategorizedStressPercentage           *float64                         `json:"uncategorizedStressPercentage"`
	LowStressPercentage                     *float64                         `json:"lowStressPercentage"`
	MediumStressPercentage                  *float64                         `json:"mediumStressPercentage"`
	HighStressPercentage                    *float64                         `json:"highStressPercentage"`
	StressQualifier                         string                           `json:"stressQualifier"`
	MeasurableAwakeDuration                 *float64                         `json:"measurableAwakeDuration"`
	MeasurableAsleepDuration                *float64                         `json:"measurableAsleepDuration"`
	LastSyncTimestampGMT                    string                           `json:"lastSyncTimestampGMT"`
	MinAvgHeartRate                         *float64                         `json:"minAvgHeartRate"`
	MaxAvgHeartRate                         *float64                         `json:"maxAvgHeartRate"`
	BodyBatteryChargedValue                 *float64                         `json:"bodyBatteryChargedValue"`
	BodyBatteryDrainedValue                 *float64                         `json:"bodyBatteryDrainedValue"`
	BodyBatteryHighestValue                 *float64                         `json:"bodyBatteryHighestValue"`
	BodyBatteryLowestValue                  *float64                         `json:"bodyBatteryLowestValue"`
	BodyBatteryMostRecentValue              *float64                         `json:"bodyBatteryMostRecentValue"`
	BodyBatteryDuringSleep                  *float64                         `json:"bodyBatteryDuringSleep"`
	BodyBatteryAtWakeTime                   *float64                         `json:"bodyBatteryAtWakeTime"`
	BodyBatteryVersion                      *float64                         `json:"bodyBatteryVersion"`
	AbnormalHeartRateAlertsCount            *float64                         `json:"abnormalHeartRateAlertsCount"`
	AverageSpo2                             *float64                         `json:"averageSpo2"`
	LowestSpo2                              *float64                         `json:"lowestSpo2"`
	LatestSpo2                              *float64                         `json:"latestSpo2"`
	LatestSpo2ReadingTimeGMT                string                           `json:"latestSpo2ReadingTimeGmt"`
	LatestSpo2ReadingTimeLocal              string                           `json:"latestSpo2ReadingTimeLocal"`
	AverageMonitoringEnvironmentAltitude    *float64                         `json:"averageMonitoringEnvironmentAltitude"`
	BodyBatteryDynamicFeedbackEvent         *BodyBatteryDynamicFeedbackEvent `json:"bodyBatteryDynamicFeedbackEvent"`
	EndOfDayBodyBatteryDynamicFeedbackEvent *BodyBatteryDynamicFeedbackEvent `json:"endOfDayBodyBatteryDynamicFeedbackEvent"`
	BodyBatteryActivityEventList            []BodyBatteryActivityEvent       `json:"bodyBatteryActivityEventList"`
	IsJetLagDay                             *bool                            `json:"isJetLagDay"`
	JetLagTripName                          string                           `json:"jetLagTripName"`
	HydrationValueInML                      *float64                         `json:"hydrationValueInML"`
	HydrationGoalInML                       *float64                         `json:"hydrationGoalInML"`
	AvgWakingRespirationValue               *float64                         `json:"avgWakingRespirationValue"`
	HighestRespirationValue                 *float64                         `json:"highestRespirationValue"`
	LowestRespirationValue                  *float64                         `json:"lowestRespirationValue"`
	LatestRespirationValue                  *float64                         `json:"latestRespirationValue"`
	LatestRespirationTimeGMT                string                           `json:"latestRespirationTimeGMT"`
	RespirationAlgorithmVersion             *float64                         `json:"respirationAlgorithmVersion"`
}

type BodyBatteryDynamicFeedbackEvent struct {
	EventTimestampGMT string `json:"eventTimestampGmt"`
	BodyBatteryLevel  string `json:"bodyBatteryLevel"`
	FeedbackShortType string `json:"feedbackShortType"`
	FeedbackLongType  string `json:"feedbackLongType"`
}

type BodyBatteryActivityEvent struct {
	EventType              string   `json:"eventType"`
	EventStartTimeGMT      string   `json:"eventStartTimeGmt"`
	TimezoneOffset         *float64 `json:"timezoneOffset"`
	DurationInMilliseconds *int64   `json:"durationInMilliseconds"`
	BodyBatteryImpact      *float64 `json:"bodyBatteryImpact"`
	FeedbackType           string   `json:"feedbackType"`
	ShortFeedback          string   `json:"shortFeedback"`
}

type DailySummaries struct {
	Data []DailySummary `json:"data"`
}

type DailySummary struct {
	UUID                 string                `json:"uuid"`
	UserProfilePk        *int64                `json:"userProfilePk"`
	CalendarDate         string                `json:"calendarDate"`
	Source               string                `json:"source"`
	IncludesWellnessData *bool                 `json:"includesWellnessData"`
	IncludesActivityData *bool                 `json:"includesActivityData"`
	WellnessChronology   *WellnessChronologyV2 `json:"wellnessChronology"`
	Movement             *MovementV2           `json:"movement"`
	Calories             *CaloriesV2           `json:"calories"`
	HeartRate            *HeartRateV2          `json:"heartRate"`
	IntensityMinutes     *IntensityMinutesV2   `json:"intensityMinutes"`
	Stress               *StressV2             `json:"stress"`
	BodyBattery          *BodyBatteryV2        `json:"bodyBattery"`
	Hydration            *HydrationV2          `json:"hydration"`
	Respiration          *RespirationV2        `json:"respiration"`
	PulseOx              *PulseOxV2            `json:"pulseOx"`
	JetLag               *JetLagV2             `json:"jetLag"`
}

type WellnessChronologyV2 struct {
	StartTimestampGMT     string   `json:"startTimestampGmt"`
	StartTimestampLocal   string   `json:"startTimestampLocal"`
	EndTimestampGMT       string   `json:"endTimestampGmt"`
	EndTimestampLocal     string   `json:"endTimestampLocal"`
	TotalDurationInMillis *float64 `json:"totalDurationInMillis"`
}

type MovementV2 struct {
	Steps           *MovementValueV2 `json:"steps"`
	Pushes          *MovementValueV2 `json:"pushes"`
	FloorsAscended  *MovementValueV2 `json:"floorsAscended"`
	FloorsDescended *MovementValueV2 `json:"floorsDescended"`
}

type MovementValueV2 struct {
	Goal             *float64 `json:"goal"`
	Value            *float64 `json:"value"`
	DistanceInMeters *float64 `json:"distanceInMeters"`
}

type CaloriesV2 struct {
	BurnedResting     *float64 `json:"burnedResting"`
	BurnedActive      *float64 `json:"burnedActive"`
	BurnedTotal       *float64 `json:"burnedTotal"`
	ConsumedGoal      *float64 `json:"consumedGoal"`
	ConsumedValue     *float64 `json:"consumedValue"`
	ConsumedRemaining *float64 `json:"consumedRemaining"`
}

type HeartRateV2 struct {
	MinValue     *float64 `json:"minValue"`
	MaxValue     *float64 `json:"maxValue"`
	RestingValue *float64 `json:"restingValue"`
	AlertCount   *float64 `json:"alertCount"`
}

type IntensityMinutesV2 struct {
	Goal     *float64 `json:"goal"`
	Moderate *float64 `json:"moderate"`
	Vigorous *float64 `json:"vigorous"`
}

type StressV2 struct {
	AvgLevel                      *float64 `json:"avgLevel"`
	MaxLevel                      *float64 `json:"maxLevel"`
	RestProportion                *float64 `json:"restProportion"`
	ActivityProportion            *float64 `json:"activityProportion"`
	UncategorizedProportion       *float64 `json:"uncategorizedProportion"`
	LowStressProportion           *float64 `json:"lowStressProportion"`
	MediumStressProportion        *float64 `json:"mediumStressProportion"`
	HighStressProportion          *float64 `json:"highStressProportion"`
	Qualifier                     string   `json:"qualifier"`
	TotalDurationInMillis         *float64 `json:"totalDurationInMillis"`
	RestDurationInMillis          *float64 `json:"restDurationInMillis"`
	ActivityDurationInMillis      *float64 `json:"activityDurationInMillis"`
	UncategorizedDurationInMillis *float64 `json:"uncategorizedDurationInMillis"`
	LowStressDurationInMillis     *float64 `json:"lowStressDurationInMillis"`
	MediumStressDurationInMillis  *float64 `json:"mediumStressDurationInMillis"`
	HighStressDurationInMillis    *float64 `json:"highStressDurationInMillis"`
}

type BodyBatteryV2 struct {
	MinValue                     *float64                         `json:"minValue"`
	MaxValue                     *float64                         `json:"maxValue"`
	ChargedValue                 *float64                         `json:"chargedValue"`
	DrainedValue                 *float64                         `json:"drainedValue"`
	LatestValue                  *float64                         `json:"latestValue"`
	EndOfDayValue                *float64                         `json:"endOfDayValue"`
	FeatureVersion               string                           `json:"featureVersion"`
	DynamicFeedbackEvent         *BodyBatteryDynamicFeedbackEvent `json:"dynamicFeedbackEvent"`
	EndOfDayDynamicFeedbackEvent *BodyBatteryDynamicFeedbackEvent `json:"endOfDayDynamicFeedbackEvent"`
	ActivityEvents               []BodyBatteryActivityEventV2     `json:"activityEvents"`
}

type BodyBatteryActivityEventV2 struct {
	EventType           string   `json:"eventType"`
	EventStartTimeGMT   string   `json:"eventStartTimeGmt"`
	EventStartTimeLocal string   `json:"eventStartTimeLocal"`
	BodyBatteryImpact   *float64 `json:"bodyBatteryImpact"`
	FeedbackType        string   `json:"feedbackType"`
	ShortFeedback       string   `json:"shortFeedback"`
	DeviceID            *int64   `json:"deviceId"`
	ActivityName        string   `json:"activityName"`
	ActivityType        string   `json:"activityType"`
	ActivityID          *int64   `json:"activityId"`
	DurationInMillis    *float64 `json:"durationInMillis"`
}

type HydrationV2 struct {
	GoalInMl               *float64 `json:"goalInMl"`
	GoalInFractionalMl     *float64 `json:"goalInFractionalMl"`
	ConsumedInFractionalMl *float64 `json:"consumedInFractionalMl"`
}

type RespirationV2 struct {
	AvgValue           *float64 `json:"avgValue"`
	MaxValue           *float64 `json:"maxValue"`
	MinValue           *float64 `json:"minValue"`
	LatestValue        *float64 `json:"latestValue"`
	LatestTimestampGMT string   `json:"latestTimestampGmt"`
	AlgorithmVersion   *float64 `json:"algorithmVersion"`
}

type PulseOxV2 struct {
	AvgValue             *float64 `json:"avgValue"`
	MinValue             *float64 `json:"minValue"`
	LatestValue          *float64 `json:"latestValue"`
	LatestTimestampGMT   string   `json:"latestTimestampGmt"`
	LatestTimestampLocal string   `json:"latestTimestampLocal"`
	AvgAltitudeInMeters  *float64 `json:"avgAltitudeInMeters"`
}

type JetLagV2 struct {
	TripName string `json:"tripName"`
}

type DateWeight struct {
	Date           *float64 `json:"date"`
	CalendarDate   string   `json:"calendarDate"`
	Weight         *float64 `json:"weight"`
	Bmi            *float64 `json:"bmi"`
	BodyFat        *float64 `json:"bodyFat"`
	BodyWater      *float64 `json:"bodyWater"`
	BoneMass       *float64 `json:"boneMass"`
	MuscleMass     *float64 `json:"muscleMass"`
	PhysiqueRating *float64 `json:"physiqueRating"`
	VisceralFat    *float64 `json:"visceralFat"`
	MetabolicAge   *float64 `json:"metabolicAge"`
	TimestampGMT   *float64 `json:"timestampGMT"`
	WeightDelta    *float64 `json:"weightDelta"`
}

type WeightRange struct {
	DailyWeightSummaries []DailyWeightSummary `json:"dailyWeightSummaries"`
	TotalAverage         *WeightAverage       `json:"totalAverage"`
	PreviousDateWeight   *DateWeight          `json:"previousDateWeight"`
	NextDateWeight       *DateWeight          `json:"nextDateWeight"`
}

type DailyWeightSummary struct {
	SummaryDate        string       `json:"summaryDate"`
	NumOfWeightEntries *float64     `json:"numOfWeightEntries"`
	MinWeight          *float64     `json:"minWeight"`
	MaxWeight          *float64     `json:"maxWeight"`
	LatestWeight       *DateWeight  `json:"latestWeight"`
	AllWeightMetrics   []DateWeight `json:"allWeightMetrics"`
}

type WeightAverage struct {
	From           *float64 `json:"from"`
	Until          *float64 `json:"until"`
	Weight         *float64 `json:"weight"`
	Bmi            *float64 `json:"bmi"`
	BodyFat        *float64 `json:"bodyFat"`
	BodyWater      *float64 `json:"bodyWater"`
	BoneMass       *float64 `json:"boneMass"`
	MuscleMass     *float64 `json:"muscleMass"`
	PhysiqueRating *float64 `json:"physiqueRating"`
	VisceralFat    *float64 `json:"visceralFat"`
	MetabolicAge   *float64 `json:"metabolicAge"`
}

type BodyBatteryDailyReport struct {
	Date                                    string                           `json:"date"`
	Charged                                 *float64                         `json:"charged"`
	Drained                                 *float64                         `json:"drained"`
	StartTimestampGMT                       string                           `json:"startTimestampGMT"`
	EndTimestampGMT                         string                           `json:"endTimestampGMT"`
	StartTimestampLocal                     string                           `json:"startTimestampLocal"`
	EndTimestampLocal                       string                           `json:"endTimestampLocal"`
	BodyBatteryValuesArray                  [][]json.RawMessage              `json:"bodyBatteryValuesArray"`
	BodyBatteryValueDescriptorDTOList       []BodyBatteryValueDescriptor     `json:"bodyBatteryValueDescriptorDTOList"`
	BodyBatteryDynamicFeedbackEvent         *BodyBatteryDynamicFeedbackEvent `json:"bodyBatteryDynamicFeedbackEvent"`
	BodyBatteryActivityEvent                []BodyBatteryActivityEvent       `json:"bodyBatteryActivityEvent"`
	EndOfDayBodyBatteryDynamicFeedbackEvent *BodyBatteryDynamicFeedbackEvent `json:"endOfDayBodyBatteryDynamicFeedbackEvent"`
}

type BodyBatteryValueDescriptor struct {
	BodyBatteryValueDescriptorIndex *float64 `json:"bodyBatteryValueDescriptorIndex"`
	BodyBatteryValueDescriptorKey   string   `json:"bodyBatteryValueDescriptorKey"`
}

type DailySpO2 struct {
	UserProfilePK                             *int64                                 `json:"userProfilePK"`
	CalendarDate                              string                                 `json:"calendarDate"`
	StartTimestampGMT                         string                                 `json:"startTimestampGMT"`
	EndTimestampGMT                           string                                 `json:"endTimestampGMT"`
	StartTimestampLocal                       string                                 `json:"startTimestampLocal"`
	EndTimestampLocal                         string                                 `json:"endTimestampLocal"`
	SleepStartTimestampGMT                    string                                 `json:"sleepStartTimestampGMT"`
	SleepEndTimestampGMT                      string                                 `json:"sleepEndTimestampGMT"`
	SleepStartTimestampLocal                  string                                 `json:"sleepStartTimestampLocal"`
	SleepEndTimestampLocal                    string                                 `json:"sleepEndTimestampLocal"`
	TomorrowSleepStartTimestampGMT            string                                 `json:"tomorrowSleepStartTimestampGMT"`
	TomorrowSleepEndTimestampGMT              string                                 `json:"tomorrowSleepEndTimestampGMT"`
	TomorrowSleepStartTimestampLocal          string                                 `json:"tomorrowSleepStartTimestampLocal"`
	TomorrowSleepEndTimestampLocal            string                                 `json:"tomorrowSleepEndTimestampLocal"`
	AverageSpO2                               *float64                               `json:"averageSpO2"`
	LowestSpO2                                *float64                               `json:"lowestSpO2"`
	LastSevenDaysAvgSpO2                      *float64                               `json:"lastSevenDaysAvgSpO2"`
	LatestSpO2                                *float64                               `json:"latestSpO2"`
	LatestSpO2TimestampGMT                    string                                 `json:"latestSpO2TimestampGMT"`
	LatestSpO2TimestampLocal                  string                                 `json:"latestSpO2TimestampLocal"`
	AvgSleepSpO2                              *float64                               `json:"avgSleepSpO2"`
	AvgTomorrowSleepSpO2                      *float64                               `json:"avgTomorrowSleepSpO2"`
	SpO2SingleValuesDescriptorList            []SPO2ValueDescriptor                  `json:"spO2SingleValuesDescriptorList"`
	SpO2SingleValues                          [][]json.RawMessage                    `json:"spO2SingleValues"`
	SpO2HourlyAveragesDescriptorList          []SPO2AcclimationValueDescriptor       `json:"spO2HourlyAveragesDescriptorList"`
	SpO2HourlyAverages                        [][]json.RawMessage                    `json:"spO2HourlyAverages"`
	MonitoringEnvironmentValuesDescriptorList []MonitoringEnvironmentValueDescriptor `json:"monitoringEnvironmentValuesDescriptorList"`
	MonitoringEnvironmentValues               [][]json.RawMessage                    `json:"monitoringEnvironmentValues"`
}

type SPO2ValueDescriptor struct {
	Spo2ValueDescriptorIndex *float64 `json:"spo2ValueDescriptorIndex"`
	Spo2ValueDescriptorKey   string   `json:"spo2ValueDescriptorKey"`
}

type SPO2AcclimationValueDescriptor struct {
	Spo2ValueDescIndex *float64 `json:"spo2ValueDescIndex"`
	Spo2ValueDescKey   string   `json:"spo2ValueDescKey"`
}

type MonitoringEnvironmentValueDescriptor struct {
	MonEnvValueDescIndex *float64 `json:"monEnvValueDescIndex"`
	MonEnvValueDescKey   string   `json:"monEnvValueDescKey"`
}

type DailyHeartRate struct {
	UserProfilePK                    *int64                     `json:"userProfilePK"`
	CalendarDate                     Date                       `json:"calendarDate"`
	StartTimestampGMT                Time                       `json:"startTimestampGMT"`
	EndTimestampGMT                  Time                       `json:"endTimestampGMT"`
	StartTimestampLocal              Time                       `json:"startTimestampLocal"`
	EndTimestampLocal                Time                       `json:"endTimestampLocal"`
	MaxHeartRate                     *float64                   `json:"maxHeartRate"`
	MinHeartRate                     *float64                   `json:"minHeartRate"`
	RestingHeartRate                 *float64                   `json:"restingHeartRate"`
	LastSevenDaysAvgRestingHeartRate *float64                   `json:"lastSevenDaysAvgRestingHeartRate"`
	AbnormalHrThresholdValue         *float64                   `json:"abnormalHrThresholdValue"`
	LowAbnormalHrThresholdValue      *float64                   `json:"lowAbnormalHrThresholdValue"`
	AbnormalHRValuesArray            [][]json.RawMessage        `json:"abnormalHRValuesArray"`
	HeartRateValueDescriptors        []HeartRateValueDescriptor `json:"heartRateValueDescriptors"`
	HeartRateValues                  [][]json.RawMessage        `json:"heartRateValues"`
}

type HeartRateValueDescriptor struct {
	Index *float64 `json:"index"`
	Key   string   `json:"key"`
}
