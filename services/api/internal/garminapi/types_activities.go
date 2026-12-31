package garminapi

// Answers about activities.
//
// Names and units follow the published description of the API, corrected where
// real answers differ. A missing number or switch is nil, a missing text is
// empty. Times are text or milliseconds, as the field type shows.

type SimpleActivityType struct {
	Key    string `json:"key"`
	Parent string `json:"parent"`
}

type ActivityDetail struct {
	ActivityID         *int64                `json:"activityId"`
	ActivityUUID       *UUID                 `json:"activityUUID"`
	ActivityName       string                `json:"activityName"`
	Description        string                `json:"description"`
	UserProfileID      *int64                `json:"userProfileId"`
	ParentID           *int64                `json:"parentId"`
	ParentName         string                `json:"parentName"`
	IsMultiSportParent *bool                 `json:"isMultiSportParent"`
	ActivityType       *ActivityType         `json:"activityTypeDTO"`
	EventType          *EventType            `json:"eventTypeDTO"`
	AccessControlRule  *AccessControlRule    `json:"accessControlRuleDTO"`
	TimeZoneUnit       *TimeZoneUnit         `json:"timeZoneUnitDTO"`
	Metadata           *ActivityMetadata     `json:"metadataDTO"`
	Summary            *ActivityMeasurements `json:"summaryDTO"`
	LocationName       string                `json:"locationName"`
	DiveInfo           *DiveInfo             `json:"diveInfo"`
	SplitSummaries     []SplitSummary        `json:"splitSummaries"`
	VideoGameInfo      *VideoGameInfo        `json:"videoGameInfo"`
	DeviceDisplayUnits *DeviceDisplayUnits   `json:"deviceDisplayUnitsDTO"`
}

type UUID struct {
	UUID string `json:"uuid"`
}

type ActivityType struct {
	TypeID       *int64 `json:"typeId"`
	TypeKey      string `json:"typeKey"`
	ParentTypeID *int64 `json:"parentTypeId"`
}

type EventType struct {
	TypeID  *int64 `json:"typeId"`
	TypeKey string `json:"typeKey"`
}

type AccessControlRule struct {
	TypeID  *int64 `json:"typeId"`
	TypeKey string `json:"typeKey"`
}

type TimeZoneUnit struct {
	UnitID   *int64 `json:"unitId"`
	UnitKey  string `json:"unitKey"`
	TimeZone string `json:"timeZone"`
}

type ActivityMetadata struct {
	IsOriginal                   *bool                 `json:"isOriginal"`
	FileFormat                   *ApplicationFormat    `json:"fileFormat"`
	LastUpdateDate               string                `json:"lastUpdateDate"`
	UploadedDate                 string                `json:"uploadedDate"`
	VideoURL                     string                `json:"videoUrl"`
	UserInfo                     *UserInfo             `json:"userInfoDto"`
	ChildIDs                     []*int64              `json:"childIds"`
	ChildActivityTypes           []string              `json:"childActivityTypes"`
	Sensors                      []SensorInfo          `json:"sensors"`
	ActivityImages               []ActivityImage       `json:"activityImages"`
	Manufacturer                 string                `json:"manufacturer"`
	LapCount                     *float64              `json:"lapCount"`
	EBikeMaxAssistModes          *float64              `json:"eBikeMaxAssistModes"`
	EBikeBatteryUsage            *float64              `json:"eBikeBatteryUsage"`
	EBikeBatteryRemaining        *float64              `json:"eBikeBatteryRemaining"`
	EBikeAssistModeInfoDTOList   []EBikeAssistModeInfo `json:"eBikeAssistModeInfoDTOList"`
	HasRunPowerWindData          *bool                 `json:"hasRunPowerWindData"`
	CalendarEventInfo            *CalendarEventInfo    `json:"calendarEventInfo"`
	IsWheelchair                 *bool                 `json:"isWheelchair"`
	SpecializedWorkoutCategories []string              `json:"specializedWorkoutCategories"`
	HasMultiDayActivities        *bool                 `json:"hasMultiDayActivities"`
	PersonalRecord               *bool                 `json:"personalRecord"`
	Gcj02                        *bool                 `json:"gcj02"`
	RunPowerWindDataEnabled      *bool                 `json:"runPowerWindDataEnabled"`
	Trimmed                      *bool                 `json:"trimmed"`
	ManualActivity               *bool                 `json:"manualActivity"`
	ElevationCorrected           *bool                 `json:"elevationCorrected"`
	AutoCalcCalories             *bool                 `json:"autoCalcCalories"`
	Favorite                     *bool                 `json:"favorite"`
}

type ApplicationFormat struct {
	FormatID  *int64 `json:"formatId"`
	FormatKey string `json:"formatKey"`
}

type UserInfo struct {
	UserProfilePk         *int64 `json:"userProfilePk"`
	Displayname           string `json:"displayname"`
	Fullname              string `json:"fullname"`
	ProfileImageURLLarge  string `json:"profileImageUrlLarge"`
	ProfileImageURLMedium string `json:"profileImageUrlMedium"`
	ProfileImageURLSmall  string `json:"profileImageUrlSmall"`
}

type SensorInfo struct {
	Manufacturer      string   `json:"manufacturer"`
	SerialNumber      *int64   `json:"serialNumber"`
	Sku               string   `json:"sku"`
	FitProductNumber  *float64 `json:"fitProductNumber"`
	SourceType        string   `json:"sourceType"`
	AntplusDeviceType string   `json:"antplusDeviceType"`
	LocalDeviceType   string   `json:"localDeviceType"`
	BodyLocation      string   `json:"bodyLocation"`
	SoftwareVersion   *float64 `json:"softwareVersion"`
	BatteryStatus     string   `json:"batteryStatus"`
	BleDeviceType     string   `json:"bleDeviceType"`
	ProductName       string   `json:"productName"`
	BatteryLevel      *float64 `json:"batteryLevel"`
}

type ActivityImage struct {
	URL                 string `json:"url"`
	SmallURL            string `json:"smallUrl"`
	MediumURL           string `json:"mediumUrl"`
	ExpirationTimestamp *int64 `json:"expirationTimestamp"`
}

type EBikeAssistModeInfo struct {
	EbikeAssistMode     *float64 `json:"ebikeAssistMode"`
	EbikeAssistModeName string   `json:"ebikeAssistModeName"`
}

type CalendarEventInfo struct {
	CompletionTargetValue    *float64 `json:"completionTargetValue"`
	CompletionTargetUnitType string   `json:"completionTargetUnitType"`
	CustomGoalValue          *float64 `json:"customGoalValue"`
	CustomGoalUnitType       string   `json:"customGoalUnitType"`
}

type ActivityMeasurements struct {
	StartTimeLocal                  string   `json:"startTimeLocal"`
	StartTimeGMT                    string   `json:"startTimeGMT"`
	StartLatitude                   *float64 `json:"startLatitude"`
	StartLongitude                  *float64 `json:"startLongitude"`
	Distance                        *float64 `json:"distance"`
	Duration                        *float64 `json:"duration"`
	MovingDuration                  *float64 `json:"movingDuration"`
	ElapsedDuration                 *float64 `json:"elapsedDuration"`
	ElevationGain                   *float64 `json:"elevationGain"`
	ElevationLoss                   *float64 `json:"elevationLoss"`
	MaxElevation                    *float64 `json:"maxElevation"`
	MinElevation                    *float64 `json:"minElevation"`
	AvgElevation                    *float64 `json:"avgElevation"`
	AverageSpeed                    *float64 `json:"averageSpeed"`
	AverageMovingSpeed              *float64 `json:"averageMovingSpeed"`
	MaxSpeed                        *float64 `json:"maxSpeed"`
	Calories                        *float64 `json:"calories"`
	BmrCalories                     *float64 `json:"bmrCalories"`
	AverageHR                       *float64 `json:"averageHR"`
	MaxHR                           *float64 `json:"maxHR"`
	MinHR                           *float64 `json:"minHR"`
	AverageRunCadence               *float64 `json:"averageRunCadence"`
	MaxRunCadence                   *float64 `json:"maxRunCadence"`
	MaxLapAvgRunCadence             *float64 `json:"maxLapAvgRunCadence"`
	AverageBikeCadence              *float64 `json:"averageBikeCadence"`
	MaxBikeCadence                  *float64 `json:"maxBikeCadence"`
	AverageSwimCadence              *float64 `json:"averageSwimCadence"`
	MaxSwimCadence                  *float64 `json:"maxSwimCadence"`
	AverageTemperature              *float64 `json:"averageTemperature"`
	MaxTemperature                  *float64 `json:"maxTemperature"`
	MinTemperature                  *float64 `json:"minTemperature"`
	AveragePower                    *float64 `json:"averagePower"`
	MaxPower                        *float64 `json:"maxPower"`
	MaxPowerTwentyMinutes           *float64 `json:"maxPowerTwentyMinutes"`
	MinPower                        *float64 `json:"minPower"`
	NormalizedPower                 *float64 `json:"normalizedPower"`
	FunctionalThresholdPower        *float64 `json:"functionalThresholdPower"`
	TotalWork                       *float64 `json:"totalWork"`
	LeftBalance                     *float64 `json:"leftBalance"`
	RightBalance                    *float64 `json:"rightBalance"`
	LeftTorqueEffectiveness         *float64 `json:"leftTorqueEffectiveness"`
	RightTorqueEffectiveness        *float64 `json:"rightTorqueEffectiveness"`
	LeftPedalSmoothness             *float64 `json:"leftPedalSmoothness"`
	RightPedalSmoothness            *float64 `json:"rightPedalSmoothness"`
	GroundContactTime               *float64 `json:"groundContactTime"`
	GroundContactBalanceLeft        *float64 `json:"groundContactBalanceLeft"`
	StrideLength                    *float64 `json:"strideLength"`
	VerticalOscillation             *float64 `json:"verticalOscillation"`
	TrainingEffect                  *float64 `json:"trainingEffect"`
	AnaerobicTrainingEffect         *float64 `json:"anaerobicTrainingEffect"`
	AerobicTrainingEffectMessage    string   `json:"aerobicTrainingEffectMessage"`
	AnaerobicTrainingEffectMessage  string   `json:"anaerobicTrainingEffectMessage"`
	TrainingStressScore             *float64 `json:"trainingStressScore"`
	IntensityFactor                 *float64 `json:"intensityFactor"`
	PoolLength                      *float64 `json:"poolLength"`
	NumberOfActiveLengths           *float64 `json:"numberOfActiveLengths"`
	UnitOfPoolLength                *Unit    `json:"unitOfPoolLength"`
	TotalNumberOfStrokes            *float64 `json:"totalNumberOfStrokes"`
	AverageStrokes                  *float64 `json:"averageStrokes"`
	MinimumStrokes                  *float64 `json:"minimumStrokes"`
	AverageSWOLF                    *float64 `json:"averageSWOLF"`
	MinSWOLF                        *float64 `json:"minSWOLF"`
	StrokeDistance                  *float64 `json:"strokeDistance"`
	StandingCount                   *float64 `json:"standingCount"`
	SeatedTime                      *float64 `json:"seatedTime"`
	StandingTime                    *float64 `json:"standingTime"`
	MaxSeatedPower                  *float64 `json:"maxSeatedPower"`
	MaxStandingPower                *float64 `json:"maxStandingPower"`
	AverageSeatedPower              *float64 `json:"averageSeatedPower"`
	AverageStandingPower            *float64 `json:"averageStandingPower"`
	MaxSeatedCadence                *float64 `json:"maxSeatedCadence"`
	MaxStandingCadence              *float64 `json:"maxStandingCadence"`
	AverageSeatedCadence            *float64 `json:"averageSeatedCadence"`
	AverageStandingCadence          *float64 `json:"averageStandingCadence"`
	LeftPowerPhaseStart             *float64 `json:"leftPowerPhaseStart"`
	LeftPowerPhaseEnd               *float64 `json:"leftPowerPhaseEnd"`
	LeftPowerPhaseArcLength         *float64 `json:"leftPowerPhaseArcLength"`
	LeftPowerPhaseArcCenter         *float64 `json:"leftPowerPhaseArcCenter"`
	LeftPowerPhasePeakStart         *float64 `json:"leftPowerPhasePeakStart"`
	LeftPowerPhasePeakEnd           *float64 `json:"leftPowerPhasePeakEnd"`
	LeftPowerPhasePeakArcLength     *float64 `json:"leftPowerPhasePeakArcLength"`
	LeftPowerPhasePeakArcCenter     *float64 `json:"leftPowerPhasePeakArcCenter"`
	LeftPlatformCenterOffset        *float64 `json:"leftPlatformCenterOffset"`
	RightPowerPhaseStart            *float64 `json:"rightPowerPhaseStart"`
	RightPowerPhaseEnd              *float64 `json:"rightPowerPhaseEnd"`
	RightPowerPhaseArcLength        *float64 `json:"rightPowerPhaseArcLength"`
	RightPowerPhaseArcCenter        *float64 `json:"rightPowerPhaseArcCenter"`
	RightPowerPhasePeakStart        *float64 `json:"rightPowerPhasePeakStart"`
	RightPowerPhasePeakEnd          *float64 `json:"rightPowerPhasePeakEnd"`
	RightPowerPhasePeakArcLength    *float64 `json:"rightPowerPhasePeakArcLength"`
	RightPowerPhasePeakArcCenter    *float64 `json:"rightPowerPhasePeakArcCenter"`
	RightPlatformCenterOffset       *float64 `json:"rightPlatformCenterOffset"`
	LactateThresholdHeartRate       *float64 `json:"lactateThresholdHeartRate"`
	AverageGforce                   *float64 `json:"averageGforce"`
	MaxGforce                       *float64 `json:"maxGforce"`
	VerticalRatio                   *float64 `json:"verticalRatio"`
	LactateThresholdSpeed           *float64 `json:"lactateThresholdSpeed"`
	DirectFunctionalThresholdPower  *float64 `json:"directFunctionalThresholdPower"`
	DistancePerStroke               *float64 `json:"distancePerStroke"`
	StrokeCadence                   *float64 `json:"strokeCadence"`
	AverageStrokeDistance           *float64 `json:"averageStrokeDistance"`
	AverageStrokeCadence            *float64 `json:"averageStrokeCadence"`
	MaxStrokeCadence                *float64 `json:"maxStrokeCadence"`
	RiderPosition                   *float64 `json:"riderPosition"`
	StartTimeGMTDoubleValue         *float64 `json:"startTimeGMTDoubleValue"`
	TotalExerciseReps               *float64 `json:"totalExerciseReps"`
	TotalReps                       *float64 `json:"totalReps"`
	TotalSets                       *float64 `json:"totalSets"`
	ActiveSets                      *float64 `json:"activeSets"`
	MaxLapRepCount                  *float64 `json:"maxLapRepCount"`
	MaxDepth                        *float64 `json:"maxDepth"`
	AverageDepth                    *float64 `json:"averageDepth"`
	SurfaceInterval                 *float64 `json:"surfaceInterval"`
	StartCns                        *float64 `json:"startCns"`
	EndCns                          *float64 `json:"endCns"`
	StartN2                         *float64 `json:"startN2"`
	EndN2                           *float64 `json:"endN2"`
	BottomTime                      *float64 `json:"bottomTime"`
	MaxBottomTime                   *float64 `json:"maxBottomTime"`
	DiveAlert                       string   `json:"diveAlert"`
	EndLatitude                     *float64 `json:"endLatitude"`
	EndLongitude                    *float64 `json:"endLongitude"`
	IsDecoDive                      *bool    `json:"isDecoDive"`
	FloorsClimbed                   *float64 `json:"floorsClimbed"`
	FloorsDescended                 *float64 `json:"floorsDescended"`
	AvgVerticalSpeed                *float64 `json:"avgVerticalSpeed"`
	MaxVerticalSpeed                *float64 `json:"maxVerticalSpeed"`
	PerceivedWorkoutEffort          *float64 `json:"perceivedWorkoutEffort"`
	Flow                            *float64 `json:"flow"`
	Grit                            *float64 `json:"grit"`
	JumpCount                       *float64 `json:"jumpCount"`
	CaloriesEstimated               *float64 `json:"caloriesEstimated"`
	CaloriesConsumed                *float64 `json:"caloriesConsumed"`
	WaterEstimated                  *float64 `json:"waterEstimated"`
	WaterConsumed                   *float64 `json:"waterConsumed"`
	MinRespirationRate              *float64 `json:"minRespirationRate"`
	MaxRespirationRate              *float64 `json:"maxRespirationRate"`
	AvgRespirationRate              *float64 `json:"avgRespirationRate"`
	TrainingEffectLabel             string   `json:"trainingEffectLabel"`
	ActivityTrainingLoad            *float64 `json:"activityTrainingLoad"`
	AvgFlow                         *float64 `json:"avgFlow"`
	AvgGrit                         *float64 `json:"avgGrit"`
	MinActivityLapDuration          *float64 `json:"minActivityLapDuration"`
	StartStress                     *float64 `json:"startStress"`
	EndStress                       *float64 `json:"endStress"`
	DifferenceStress                *float64 `json:"differenceStress"`
	DirectWorkoutFeel               *float64 `json:"directWorkoutFeel"`
	DirectWorkoutRpe                *float64 `json:"directWorkoutRpe"`
	DirectWorkoutComplianceScore    *float64 `json:"directWorkoutComplianceScore"`
	TargetDuration                  *float64 `json:"targetDuration"`
	TargetDistance                  *float64 `json:"targetDistance"`
	TargetAverageSpeed              *float64 `json:"targetAverageSpeed"`
	ModerateIntensityMinutes        *float64 `json:"moderateIntensityMinutes"`
	VigorousIntensityMinutes        *float64 `json:"vigorousIntensityMinutes"`
	Steps                           *float64 `json:"steps"`
	AvgStress                       *float64 `json:"avgStress"`
	MaxStress                       *float64 `json:"maxStress"`
	RecoveryHeartRate               *float64 `json:"recoveryHeartRate"`
	BeginPotentialStamina           *float64 `json:"beginPotentialStamina"`
	EndPotentialStamina             *float64 `json:"endPotentialStamina"`
	MinAvailableStamina             *float64 `json:"minAvailableStamina"`
	GainSolarActivityTime           *float64 `json:"gainSolarActivityTime"`
	AvgSolarChargePercent           *float64 `json:"avgSolarChargePercent"`
	AvgEbikeAssistLevelPercent      *float64 `json:"avgEbikeAssistLevelPercent"`
	AvgGradeAdjustedSpeed           *float64 `json:"avgGradeAdjustedSpeed"`
	AvgWheelchairCadence            *float64 `json:"avgWheelchairCadence"`
	MaxWheelchairCadence            *float64 `json:"maxWheelchairCadence"`
	AvgJumpRopeCadence              *float64 `json:"avgJumpRopeCadence"`
	MaxJumpRopeCadence              *float64 `json:"maxJumpRopeCadence"`
	AvgElapsedDurationVerticalSpeed *float64 `json:"avgElapsedDurationVerticalSpeed"`
	SurfaceTypeUnpavedPercentage    *float64 `json:"surfaceTypeUnpavedPercentage"`
	DifferenceBodyBattery           *float64 `json:"differenceBodyBattery"`
	BeginPackWeight                 *float64 `json:"beginPackWeight"`
	ImpactLoad                      *float64 `json:"impactLoad"`
	StepSpeedLoss                   *float64 `json:"stepSpeedLoss"`
	StepSpeedLossPercent            *float64 `json:"stepSpeedLossPercent"`
	DiveCount                       *float64 `json:"diveCount"`
	LongestPoolApneaInterval        *float64 `json:"longestPoolApneaInterval"`
	AvgForce                        *float64 `json:"avgForce"`
	MaxForce                        *float64 `json:"maxForce"`
	NormalizedForce                 *float64 `json:"normalizedForce"`
	PoolApneaBreathHoldDuration     *float64 `json:"poolApneaBreathHoldDuration"`
	AvgSpo2                         *float64 `json:"avgSpo2"`
	MinSpo2                         *float64 `json:"minSpo2"`
	MaxSpo2                         *float64 `json:"maxSpo2"`
	CarbonOffset                    *float64 `json:"carbonOffset"`
	PackWeightCalories              *float64 `json:"packWeightCalories"`
	DecoDive                        *bool    `json:"decoDive"`
}

type Unit struct {
	UnitKey string `json:"unitKey"`
}

type DiveInfo struct {
	Weight           *float64      `json:"weight"`
	WeightUnit       *Unit         `json:"weightUnit"`
	ExposureSuit     string        `json:"exposureSuit"`
	SuitThickness    *float64      `json:"suitThickness"`
	Visibility       *float64      `json:"visibility"`
	VisibilityUnit   *Unit         `json:"visibilityUnit"`
	SurfaceCondition string        `json:"surfaceCondition"`
	Current          string        `json:"current"`
	EntryType        string        `json:"entryType"`
	Equipments       string        `json:"equipments"`
	Buddy            string        `json:"buddy"`
	DiveSettings     *DiveSettings `json:"diveSettings"`
	DiveGases        []DiveGas     `json:"diveGases"`
	TotalSurfaceTime *int64        `json:"totalSurfaceTime"`
}

type DiveSettings struct {
	Name                      string   `json:"name"`
	Model                     *float64 `json:"model"`
	GfLow                     *float64 `json:"gfLow"`
	GfHigh                    *float64 `json:"gfHigh"`
	WaterType                 *float64 `json:"waterType"`
	WaterDensity              *float64 `json:"waterDensity"`
	CcrLowSetpointSwitchMode  *float64 `json:"ccrLowSetpointSwitchMode"`
	CcrLowSetpoint            *float64 `json:"ccrLowSetpoint"`
	CcrLowSetpointDepth       *float64 `json:"ccrLowSetpointDepth"`
	CcrHighSetpointSwitchMode *float64 `json:"ccrHighSetpointSwitchMode"`
	CcrHighSetpoint           *float64 `json:"ccrHighSetpoint"`
	CcrHighSetpointDepth      *float64 `json:"ccrHighSetpointDepth"`
}

type DiveGas struct {
	HeliumContent            *float64 `json:"heliumContent"`
	OxygenContent            *float64 `json:"oxygenContent"`
	Status                   *float64 `json:"status"`
	GasIndex                 *float64 `json:"gasIndex"`
	Volume                   *float64 `json:"volume"`
	VolumeUnit               *Unit    `json:"volumeUnit"`
	TankType                 string   `json:"tankType"`
	TankStartingPressure     *float64 `json:"tankStartingPressure"`
	TankStartingPressureUnit *Unit    `json:"tankStartingPressureUnit"`
	TankEndingPressure       *float64 `json:"tankEndingPressure"`
	TankEndingPressureUnit   *Unit    `json:"tankEndingPressureUnit"`
	TankSize                 *float64 `json:"tankSize"`
	TankSizeUnit             *Unit    `json:"tankSizeUnit"`
	SacRate                  *float64 `json:"sacRate"`
	GasMode                  *float64 `json:"gasMode"`
}

type SplitSummary struct {
	StartTimeLocal                             string      `json:"startTimeLocal"`
	StartTimeGMT                               string      `json:"startTimeGMT"`
	StartLatitude                              *float64    `json:"startLatitude"`
	StartLongitude                             *float64    `json:"startLongitude"`
	Distance                                   *float64    `json:"distance"`
	Duration                                   *float64    `json:"duration"`
	MovingDuration                             *float64    `json:"movingDuration"`
	ElapsedDuration                            *float64    `json:"elapsedDuration"`
	ElevationGain                              *float64    `json:"elevationGain"`
	ElevationLoss                              *float64    `json:"elevationLoss"`
	MaxElevation                               *float64    `json:"maxElevation"`
	MinElevation                               *float64    `json:"minElevation"`
	AvgElevation                               *float64    `json:"avgElevation"`
	AverageSpeed                               *float64    `json:"averageSpeed"`
	AverageMovingSpeed                         *float64    `json:"averageMovingSpeed"`
	MaxSpeed                                   *float64    `json:"maxSpeed"`
	Calories                                   *float64    `json:"calories"`
	BmrCalories                                *float64    `json:"bmrCalories"`
	AverageHR                                  *float64    `json:"averageHR"`
	MaxHR                                      *float64    `json:"maxHR"`
	MinHR                                      *float64    `json:"minHR"`
	AverageRunCadence                          *float64    `json:"averageRunCadence"`
	MaxRunCadence                              *float64    `json:"maxRunCadence"`
	MaxLapAvgRunCadence                        *float64    `json:"maxLapAvgRunCadence"`
	AverageBikeCadence                         *float64    `json:"averageBikeCadence"`
	MaxBikeCadence                             *float64    `json:"maxBikeCadence"`
	AverageSwimCadence                         *float64    `json:"averageSwimCadence"`
	MaxSwimCadence                             *float64    `json:"maxSwimCadence"`
	AverageTemperature                         *float64    `json:"averageTemperature"`
	MaxTemperature                             *float64    `json:"maxTemperature"`
	MinTemperature                             *float64    `json:"minTemperature"`
	AveragePower                               *float64    `json:"averagePower"`
	MaxPower                                   *float64    `json:"maxPower"`
	MaxPowerTwentyMinutes                      *float64    `json:"maxPowerTwentyMinutes"`
	MinPower                                   *float64    `json:"minPower"`
	NormalizedPower                            *float64    `json:"normalizedPower"`
	FunctionalThresholdPower                   *float64    `json:"functionalThresholdPower"`
	TotalWork                                  *float64    `json:"totalWork"`
	LeftBalance                                *float64    `json:"leftBalance"`
	RightBalance                               *float64    `json:"rightBalance"`
	LeftTorqueEffectiveness                    *float64    `json:"leftTorqueEffectiveness"`
	RightTorqueEffectiveness                   *float64    `json:"rightTorqueEffectiveness"`
	LeftPedalSmoothness                        *float64    `json:"leftPedalSmoothness"`
	RightPedalSmoothness                       *float64    `json:"rightPedalSmoothness"`
	GroundContactTime                          *float64    `json:"groundContactTime"`
	GroundContactBalanceLeft                   *float64    `json:"groundContactBalanceLeft"`
	StrideLength                               *float64    `json:"strideLength"`
	VerticalOscillation                        *float64    `json:"verticalOscillation"`
	TrainingEffect                             *float64    `json:"trainingEffect"`
	AnaerobicTrainingEffect                    *float64    `json:"anaerobicTrainingEffect"`
	AerobicTrainingEffectMessage               string      `json:"aerobicTrainingEffectMessage"`
	AnaerobicTrainingEffectMessage             string      `json:"anaerobicTrainingEffectMessage"`
	TrainingStressScore                        *float64    `json:"trainingStressScore"`
	IntensityFactor                            *float64    `json:"intensityFactor"`
	PoolLength                                 *float64    `json:"poolLength"`
	NumberOfActiveLengths                      *float64    `json:"numberOfActiveLengths"`
	UnitOfPoolLength                           *Unit       `json:"unitOfPoolLength"`
	TotalNumberOfStrokes                       *float64    `json:"totalNumberOfStrokes"`
	AverageStrokes                             *float64    `json:"averageStrokes"`
	MinimumStrokes                             *float64    `json:"minimumStrokes"`
	AverageSWOLF                               *float64    `json:"averageSWOLF"`
	MinSWOLF                                   *float64    `json:"minSWOLF"`
	StrokeDistance                             *float64    `json:"strokeDistance"`
	StandingCount                              *float64    `json:"standingCount"`
	SeatedTime                                 *float64    `json:"seatedTime"`
	StandingTime                               *float64    `json:"standingTime"`
	MaxSeatedPower                             *float64    `json:"maxSeatedPower"`
	MaxStandingPower                           *float64    `json:"maxStandingPower"`
	AverageSeatedPower                         *float64    `json:"averageSeatedPower"`
	AverageStandingPower                       *float64    `json:"averageStandingPower"`
	MaxSeatedCadence                           *float64    `json:"maxSeatedCadence"`
	MaxStandingCadence                         *float64    `json:"maxStandingCadence"`
	AverageSeatedCadence                       *float64    `json:"averageSeatedCadence"`
	AverageStandingCadence                     *float64    `json:"averageStandingCadence"`
	LeftPowerPhaseStart                        *float64    `json:"leftPowerPhaseStart"`
	LeftPowerPhaseEnd                          *float64    `json:"leftPowerPhaseEnd"`
	LeftPowerPhaseArcLength                    *float64    `json:"leftPowerPhaseArcLength"`
	LeftPowerPhaseArcCenter                    *float64    `json:"leftPowerPhaseArcCenter"`
	LeftPowerPhasePeakStart                    *float64    `json:"leftPowerPhasePeakStart"`
	LeftPowerPhasePeakEnd                      *float64    `json:"leftPowerPhasePeakEnd"`
	LeftPowerPhasePeakArcLength                *float64    `json:"leftPowerPhasePeakArcLength"`
	LeftPowerPhasePeakArcCenter                *float64    `json:"leftPowerPhasePeakArcCenter"`
	LeftPlatformCenterOffset                   *float64    `json:"leftPlatformCenterOffset"`
	RightPowerPhaseStart                       *float64    `json:"rightPowerPhaseStart"`
	RightPowerPhaseEnd                         *float64    `json:"rightPowerPhaseEnd"`
	RightPowerPhaseArcLength                   *float64    `json:"rightPowerPhaseArcLength"`
	RightPowerPhaseArcCenter                   *float64    `json:"rightPowerPhaseArcCenter"`
	RightPowerPhasePeakStart                   *float64    `json:"rightPowerPhasePeakStart"`
	RightPowerPhasePeakEnd                     *float64    `json:"rightPowerPhasePeakEnd"`
	RightPowerPhasePeakArcLength               *float64    `json:"rightPowerPhasePeakArcLength"`
	RightPowerPhasePeakArcCenter               *float64    `json:"rightPowerPhasePeakArcCenter"`
	RightPlatformCenterOffset                  *float64    `json:"rightPlatformCenterOffset"`
	LactateThresholdHeartRate                  *float64    `json:"lactateThresholdHeartRate"`
	AverageGforce                              *float64    `json:"averageGforce"`
	MaxGforce                                  *float64    `json:"maxGforce"`
	VerticalRatio                              *float64    `json:"verticalRatio"`
	LactateThresholdSpeed                      *float64    `json:"lactateThresholdSpeed"`
	DirectFunctionalThresholdPower             *float64    `json:"directFunctionalThresholdPower"`
	DistancePerStroke                          *float64    `json:"distancePerStroke"`
	StrokeCadence                              *float64    `json:"strokeCadence"`
	AverageStrokeDistance                      *float64    `json:"averageStrokeDistance"`
	AverageStrokeCadence                       *float64    `json:"averageStrokeCadence"`
	MaxStrokeCadence                           *float64    `json:"maxStrokeCadence"`
	RiderPosition                              *float64    `json:"riderPosition"`
	StartTimeGMTDoubleValue                    *float64    `json:"startTimeGMTDoubleValue"`
	TotalExerciseReps                          *float64    `json:"totalExerciseReps"`
	TotalReps                                  *float64    `json:"totalReps"`
	TotalSets                                  *float64    `json:"totalSets"`
	ActiveSets                                 *float64    `json:"activeSets"`
	MaxLapRepCount                             *float64    `json:"maxLapRepCount"`
	MaxDepth                                   *float64    `json:"maxDepth"`
	AverageDepth                               *float64    `json:"averageDepth"`
	SurfaceInterval                            *float64    `json:"surfaceInterval"`
	StartCns                                   *float64    `json:"startCns"`
	EndCns                                     *float64    `json:"endCns"`
	StartN2                                    *float64    `json:"startN2"`
	EndN2                                      *float64    `json:"endN2"`
	BottomTime                                 *float64    `json:"bottomTime"`
	MaxBottomTime                              *float64    `json:"maxBottomTime"`
	DiveAlert                                  string      `json:"diveAlert"`
	EndLatitude                                *float64    `json:"endLatitude"`
	EndLongitude                               *float64    `json:"endLongitude"`
	IsDecoDive                                 *bool       `json:"isDecoDive"`
	FloorsClimbed                              *float64    `json:"floorsClimbed"`
	FloorsDescended                            *float64    `json:"floorsDescended"`
	AvgVerticalSpeed                           *float64    `json:"avgVerticalSpeed"`
	MaxVerticalSpeed                           *float64    `json:"maxVerticalSpeed"`
	PerceivedWorkoutEffort                     *float64    `json:"perceivedWorkoutEffort"`
	Flow                                       *float64    `json:"flow"`
	Grit                                       *float64    `json:"grit"`
	JumpCount                                  *float64    `json:"jumpCount"`
	CaloriesEstimated                          *float64    `json:"caloriesEstimated"`
	CaloriesConsumed                           *float64    `json:"caloriesConsumed"`
	WaterEstimated                             *float64    `json:"waterEstimated"`
	WaterConsumed                              *float64    `json:"waterConsumed"`
	MinRespirationRate                         *float64    `json:"minRespirationRate"`
	MaxRespirationRate                         *float64    `json:"maxRespirationRate"`
	AvgRespirationRate                         *float64    `json:"avgRespirationRate"`
	TrainingEffectLabel                        string      `json:"trainingEffectLabel"`
	ActivityTrainingLoad                       *float64    `json:"activityTrainingLoad"`
	AvgFlow                                    *float64    `json:"avgFlow"`
	AvgGrit                                    *float64    `json:"avgGrit"`
	MinActivityLapDuration                     *float64    `json:"minActivityLapDuration"`
	StartStress                                *float64    `json:"startStress"`
	EndStress                                  *float64    `json:"endStress"`
	DifferenceStress                           *float64    `json:"differenceStress"`
	DirectWorkoutFeel                          *float64    `json:"directWorkoutFeel"`
	DirectWorkoutRpe                           *float64    `json:"directWorkoutRpe"`
	DirectWorkoutComplianceScore               *float64    `json:"directWorkoutComplianceScore"`
	TargetDuration                             *float64    `json:"targetDuration"`
	TargetDistance                             *float64    `json:"targetDistance"`
	TargetAverageSpeed                         *float64    `json:"targetAverageSpeed"`
	ModerateIntensityMinutes                   *float64    `json:"moderateIntensityMinutes"`
	VigorousIntensityMinutes                   *float64    `json:"vigorousIntensityMinutes"`
	Steps                                      *float64    `json:"steps"`
	AvgStress                                  *float64    `json:"avgStress"`
	MaxStress                                  *float64    `json:"maxStress"`
	RecoveryHeartRate                          *float64    `json:"recoveryHeartRate"`
	BeginPotentialStamina                      *float64    `json:"beginPotentialStamina"`
	EndPotentialStamina                        *float64    `json:"endPotentialStamina"`
	MinAvailableStamina                        *float64    `json:"minAvailableStamina"`
	GainSolarActivityTime                      *float64    `json:"gainSolarActivityTime"`
	AvgSolarChargePercent                      *float64    `json:"avgSolarChargePercent"`
	AvgEbikeAssistLevelPercent                 *float64    `json:"avgEbikeAssistLevelPercent"`
	AvgGradeAdjustedSpeed                      *float64    `json:"avgGradeAdjustedSpeed"`
	AvgWheelchairCadence                       *float64    `json:"avgWheelchairCadence"`
	MaxWheelchairCadence                       *float64    `json:"maxWheelchairCadence"`
	AvgJumpRopeCadence                         *float64    `json:"avgJumpRopeCadence"`
	MaxJumpRopeCadence                         *float64    `json:"maxJumpRopeCadence"`
	AvgElapsedDurationVerticalSpeed            *float64    `json:"avgElapsedDurationVerticalSpeed"`
	SurfaceTypeUnpavedPercentage               *float64    `json:"surfaceTypeUnpavedPercentage"`
	DifferenceBodyBattery                      *float64    `json:"differenceBodyBattery"`
	BeginPackWeight                            *float64    `json:"beginPackWeight"`
	ImpactLoad                                 *float64    `json:"impactLoad"`
	StepSpeedLoss                              *float64    `json:"stepSpeedLoss"`
	StepSpeedLossPercent                       *float64    `json:"stepSpeedLossPercent"`
	DiveCount                                  *float64    `json:"diveCount"`
	LongestPoolApneaInterval                   *float64    `json:"longestPoolApneaInterval"`
	AvgForce                                   *float64    `json:"avgForce"`
	MaxForce                                   *float64    `json:"maxForce"`
	NormalizedForce                            *float64    `json:"normalizedForce"`
	PoolApneaBreathHoldDuration                *float64    `json:"poolApneaBreathHoldDuration"`
	AvgSpo2                                    *float64    `json:"avgSpo2"`
	MinSpo2                                    *float64    `json:"minSpo2"`
	MaxSpo2                                    *float64    `json:"maxSpo2"`
	CarbonOffset                               *float64    `json:"carbonOffset"`
	PackWeightCalories                         *float64    `json:"packWeightCalories"`
	MessageIndex                               *float64    `json:"messageIndex"`
	SplitType                                  string      `json:"splitType"`
	NoOfSplits                                 *float64    `json:"noOfSplits"`
	AveragePowerTarget                         *float64    `json:"averagePowerTarget"`
	NumFalls                                   *float64    `json:"numFalls"`
	NumClimbSends                              *float64    `json:"numClimbSends"`
	NumClimbsAttempted                         *float64    `json:"numClimbsAttempted"`
	NumClimbsCompleted                         *float64    `json:"numClimbsCompleted"`
	MaxElevationGain                           *float64    `json:"maxElevationGain"`
	AverageElevationGain                       *float64    `json:"averageElevationGain"`
	MaxDistance                                *float64    `json:"maxDistance"`
	MaxDistanceWithPrecision                   *float64    `json:"maxDistanceWithPrecision"`
	MaxGradeValue                              *GradeValue `json:"maxGradeValue"`
	Mode                                       string      `json:"mode"`
	GamesWon                                   *float64    `json:"gamesWon"`
	SwimStraightnessScore                      *float64    `json:"swimStraightnessScore"`
	SwimStraightnessExtraDistance              *float64    `json:"swimStraightnessExtraDistance"`
	WeightedMeanBestFiveMaxSpeedOverTenSeconds *float64    `json:"weightedMeanBestFiveMaxSpeedOverTenSeconds"`
	MaxPisteDifficulty                         string      `json:"maxPisteDifficulty"`
	AvgReactionTime                            *float64    `json:"avgReactionTime"`
	MinReactionTime                            *float64    `json:"minReactionTime"`
	AvgStepFrequency                           *float64    `json:"avgStepFrequency"`
	MaxStepFrequency                           *float64    `json:"maxStepFrequency"`
	GctAirTimeRatio                            *float64    `json:"gctAirTimeRatio"`
	MaxAcceleration                            *float64    `json:"maxAcceleration"`
	AvgMaxAcceleration                         *float64    `json:"avgMaxAcceleration"`
	AvgMaxSpeed                                *float64    `json:"avgMaxSpeed"`
	MinStanceTime                              *float64    `json:"minStanceTime"`
	AvgStanceTime                              *float64    `json:"avgStanceTime"`
	AvgStanceTimePercent                       *float64    `json:"avgStanceTimePercent"`
	AvgStepLength                              *float64    `json:"avgStepLength"`
	MaxStepLength                              *float64    `json:"maxStepLength"`
	AvgDistanceToMaxSpeed                      *float64    `json:"avgDistanceToMaxSpeed"`
	AvgPackWeight                              *float64    `json:"avgPackWeight"`
	MaxPackWeight                              *float64    `json:"maxPackWeight"`
	MaxDuration                                *float64    `json:"maxDuration"`
	DecoDive                                   *bool       `json:"decoDive"`
}

type GradeValue struct {
	ValueKey string `json:"valueKey"`
	Scale    string `json:"scale"`
}

type VideoGameInfo struct {
	Name string `json:"name"`
	Type string `json:"type"`
}

type DeviceDisplayUnits struct {
	DistanceDisplayMeasure      string `json:"distanceDisplayMeasure"`
	ElevationDisplayMeasure     string `json:"elevationDisplayMeasure"`
	SpeedDisplayMeasure         string `json:"speedDisplayMeasure"`
	VerticalSpeedDisplayMeasure string `json:"verticalSpeedDisplayMeasure"`
}

type ActivityWorkout struct {
	Index         *float64      `json:"index"`
	WorkoutName   string        `json:"workoutName"`
	TimeCreated   string        `json:"timeCreated"`
	Sport         string        `json:"sport"`
	Manufacturer  string        `json:"manufacturer"`
	MultisportSet *float64      `json:"multisportSet"`
	Steps         []WorkoutStep `json:"steps"`
	WorkoutPhrase string        `json:"workoutPhrase"`
}

type WorkoutStep struct {
	StepIndex           *float64 `json:"stepIndex"`
	Name                string   `json:"name"`
	Intensity           string   `json:"intensity"`
	DurationType        string   `json:"durationType"`
	DurationValue       *float64 `json:"durationValue"`
	TargetType          string   `json:"targetType"`
	TargetValue         *float64 `json:"targetValue"`
	TargetValueLow      *float64 `json:"targetValueLow"`
	TargetValueHigh     *float64 `json:"targetValueHigh"`
	Notes               string   `json:"notes"`
	EquipmentType       string   `json:"equipmentType"`
	ExerciseCategory    string   `json:"exerciseCategory"`
	ExerciseName        string   `json:"exerciseName"`
	ExerciseWeightValue *float64 `json:"exerciseWeightValue"`
	WeightDisplayUnit   string   `json:"weightDisplayUnit"`
}

type Activity struct {
	ActivityID                            *int64                  `json:"activityId"`
	ActivityName                          string                  `json:"activityName"`
	Description                           string                  `json:"description"`
	StartTimeLocal                        string                  `json:"startTimeLocal"`
	StartTimeGMT                          string                  `json:"startTimeGMT"`
	ActivityType                          *ActivityType           `json:"activityType"`
	EventType                             *EventType              `json:"eventType"`
	Comments                              []ActivityComment       `json:"comments"`
	IsFavorite                            *bool                   `json:"isFavorite"`
	IsPR                                  *bool                   `json:"isPR"`
	IsAutoCalcCalories                    *bool                   `json:"isAutoCalcCalories"`
	IsParent                              *bool                   `json:"isParent"`
	ParentID                              *int64                  `json:"parentId"`
	Distance                              *float64                `json:"distance"`
	Duration                              *float64                `json:"duration"`
	ElapsedDuration                       *float64                `json:"elapsedDuration"`
	MovingDuration                        *float64                `json:"movingDuration"`
	ElevationGain                         *float64                `json:"elevationGain"`
	ElevationLoss                         *float64                `json:"elevationLoss"`
	AverageSpeed                          *float64                `json:"averageSpeed"`
	MaxSpeed                              *float64                `json:"maxSpeed"`
	StartLatitude                         *float64                `json:"startLatitude"`
	StartLongitude                        *float64                `json:"startLongitude"`
	HasPolyline                           *bool                   `json:"hasPolyline"`
	HasImages                             *bool                   `json:"hasImages"`
	OwnerID                               *int64                  `json:"ownerId"`
	OwnerDisplayName                      string                  `json:"ownerDisplayName"`
	OwnerFullName                         string                  `json:"ownerFullName"`
	OwnerProfileImageURLSmall             string                  `json:"ownerProfileImageUrlSmall"`
	OwnerProfileImageURLMedium            string                  `json:"ownerProfileImageUrlMedium"`
	OwnerProfileImageURLLarge             string                  `json:"ownerProfileImageUrlLarge"`
	Calories                              *float64                `json:"calories"`
	BmrCalories                           *float64                `json:"bmrCalories"`
	AverageHR                             *float64                `json:"averageHR"`
	MaxHR                                 *float64                `json:"maxHR"`
	AverageRunningCadenceInStepsPerMinute *float64                `json:"averageRunningCadenceInStepsPerMinute"`
	MaxRunningCadenceInStepsPerMinute     *float64                `json:"maxRunningCadenceInStepsPerMinute"`
	MaxLapAvgRunCadence                   *float64                `json:"maxLapAvgRunCadence"`
	AverageBikingCadenceInRevPerMinute    *float64                `json:"averageBikingCadenceInRevPerMinute"`
	MaxBikingCadenceInRevPerMinute        *float64                `json:"maxBikingCadenceInRevPerMinute"`
	AverageSwimCadenceInStrokesPerMinute  *float64                `json:"averageSwimCadenceInStrokesPerMinute"`
	MaxSwimCadenceInStrokesPerMinute      *float64                `json:"maxSwimCadenceInStrokesPerMinute"`
	AverageSwolf                          *float64                `json:"averageSwolf"`
	ActiveLengths                         *int64                  `json:"activeLengths"`
	Steps                                 *int64                  `json:"steps"`
	NumberOfActivityLikes                 *float64                `json:"numberOfActivityLikes"`
	NumberOfActivityComments              *float64                `json:"numberOfActivityComments"`
	LikedByUser                           *bool                   `json:"likedByUser"`
	CommentedByUser                       *bool                   `json:"commentedByUser"`
	ActivityLikeDisplayNames              []string                `json:"activityLikeDisplayNames"`
	ActivityLikeFullNames                 []string                `json:"activityLikeFullNames"`
	ActivityLikeProfileImageUrls          []string                `json:"activityLikeProfileImageUrls"`
	RequestorRelationship                 string                  `json:"requestorRelationship"`
	Privacy                               *AccessControlRule      `json:"privacy"`
	PoolLength                            *float64                `json:"poolLength"`
	UnitOfPoolLength                      *Unit                   `json:"unitOfPoolLength"`
	HasVideo                              *bool                   `json:"hasVideo"`
	VideoURL                              string                  `json:"videoUrl"`
	BeginTimestamp                        *int64                  `json:"beginTimestamp"`
	SportTypeID                           *float64                `json:"sportTypeId"`
	AvgPower                              *float64                `json:"avgPower"`
	MaxPower                              *float64                `json:"maxPower"`
	AerobicTrainingEffect                 *float64                `json:"aerobicTrainingEffect"`
	AnaerobicTrainingEffect               *float64                `json:"anaerobicTrainingEffect"`
	Strokes                               *float64                `json:"strokes"`
	NormPower                             *float64                `json:"normPower"`
	LeftBalance                           *float64                `json:"leftBalance"`
	RightBalance                          *float64                `json:"rightBalance"`
	AvgLeftBalance                        *float64                `json:"avgLeftBalance"`
	Max20MinPower                         *float64                `json:"max20MinPower"`
	AvgVerticalOscillation                *float64                `json:"avgVerticalOscillation"`
	AvgGroundContactTime                  *float64                `json:"avgGroundContactTime"`
	AvgStrideLength                       *float64                `json:"avgStrideLength"`
	AvgFractionalCadence                  *float64                `json:"avgFractionalCadence"`
	MaxFractionalCadence                  *float64                `json:"maxFractionalCadence"`
	TrainingStressScore                   *float64                `json:"trainingStressScore"`
	IntensityFactor                       *float64                `json:"intensityFactor"`
	VO2MaxValue                           *float64                `json:"vO2MaxValue"`
	AvgVerticalRatio                      *float64                `json:"avgVerticalRatio"`
	AvgGroundContactBalance               *float64                `json:"avgGroundContactBalance"`
	LactateThresholdBpm                   *float64                `json:"lactateThresholdBpm"`
	GetlactateThresholdSpeed              *float64                `json:"getlactateThresholdSpeed"`
	MaxFtp                                *float64                `json:"maxFtp"`
	AvgStrokeDistance                     *float64                `json:"avgStrokeDistance"`
	AvgStrokeCadence                      *float64                `json:"avgStrokeCadence"`
	MaxStrokeCadence                      *float64                `json:"maxStrokeCadence"`
	AvgStrokes                            *float64                `json:"avgStrokes"`
	MinStrokes                            *float64                `json:"minStrokes"`
	MinTemperature                        *float64                `json:"minTemperature"`
	MaxTemperature                        *float64                `json:"maxTemperature"`
	MinElevation                          *float64                `json:"minElevation"`
	MaxElevation                          *float64                `json:"maxElevation"`
	AvgElevation                          *float64                `json:"avgElevation"`
	AvgDoubleCadence                      *float64                `json:"avgDoubleCadence"`
	MaxDoubleCadence                      *float64                `json:"maxDoubleCadence"`
	IsElevationCorrected                  *bool                   `json:"isElevationCorrected"`
	SummarizedExerciseSets                []SummarizedExerciseSet `json:"summarizedExerciseSets"`
	MaxDepth                              *float64                `json:"maxDepth"`
	AvgDepth                              *float64                `json:"avgDepth"`
	SurfaceInterval                       *float64                `json:"surfaceInterval"`
	StartN2                               *float64                `json:"startN2"`
	EndN2                                 *float64                `json:"endN2"`
	StartCns                              *float64                `json:"startCns"`
	EndCns                                *float64                `json:"endCns"`
	IsDecoDive                            *bool                   `json:"isDecoDive"`
	SummarizedDiveInfo                    *SummarizedDiveInfo     `json:"summarizedDiveInfo"`
	DiveCount                             *float64                `json:"diveCount"`
	ActivityLikeAuthors                   []UserInfo              `json:"activityLikeAuthors"`
	AvgVerticalSpeed                      *float64                `json:"avgVerticalSpeed"`
	MaxVerticalSpeed                      *float64                `json:"maxVerticalSpeed"`
	FloorsClimbed                         *float64                `json:"floorsClimbed"`
	FloorsDescended                       *float64                `json:"floorsDescended"`
	Manufacturer                          string                  `json:"manufacturer"`
	DiveNumber                            *int64                  `json:"diveNumber"`
	LocationName                          string                  `json:"locationName"`
	BottomTime                            *float64                `json:"bottomTime"`
	LapCount                              *float64                `json:"lapCount"`
	EndLatitude                           *float64                `json:"endLatitude"`
	EndLongitude                          *float64                `json:"endLongitude"`
	Flow                                  *float64                `json:"flow"`
	Grit                                  *float64                `json:"grit"`
	JumpCount                             *float64                `json:"jumpCount"`
	CaloriesEstimated                     *float64                `json:"caloriesEstimated"`
	CaloriesConsumed                      *float64                `json:"caloriesConsumed"`
	WaterEstimated                        *float64                `json:"waterEstimated"`
	WaterConsumed                         *float64                `json:"waterConsumed"`
	MaxAvgPower_1                         *float64                `json:"maxAvgPower_1"`
	MaxAvgPower_2                         *float64                `json:"maxAvgPower_2"`
	MaxAvgPower_5                         *float64                `json:"maxAvgPower_5"`
	MaxAvgPower_10                        *float64                `json:"maxAvgPower_10"`
	MaxAvgPower_20                        *float64                `json:"maxAvgPower_20"`
	MaxAvgPower_30                        *float64                `json:"maxAvgPower_30"`
	MaxAvgPower_60                        *float64                `json:"maxAvgPower_60"`
	MaxAvgPower_120                       *float64                `json:"maxAvgPower_120"`
	MaxAvgPower_300                       *float64                `json:"maxAvgPower_300"`
	MaxAvgPower_600                       *float64                `json:"maxAvgPower_600"`
	MaxAvgPower_1200                      *float64                `json:"maxAvgPower_1200"`
	MaxAvgPower_1800                      *float64                `json:"maxAvgPower_1800"`
	MaxAvgPower_3600                      *float64                `json:"maxAvgPower_3600"`
	MaxAvgPower_7200                      *float64                `json:"maxAvgPower_7200"`
	MaxAvgPower_18000                     *float64                `json:"maxAvgPower_18000"`
	ExcludeFromPowerCurveReports          *bool                   `json:"excludeFromPowerCurveReports"`
	TotalSets                             *float64                `json:"totalSets"`
	ActiveSets                            *float64                `json:"activeSets"`
	TotalReps                             *float64                `json:"totalReps"`
	MinRespirationRate                    *float64                `json:"minRespirationRate"`
	MaxRespirationRate                    *float64                `json:"maxRespirationRate"`
	AvgRespirationRate                    *float64                `json:"avgRespirationRate"`
	TrainingEffectLabel                   string                  `json:"trainingEffectLabel"`
	ActivityTrainingLoad                  *float64                `json:"activityTrainingLoad"`
	AvgFlow                               *float64                `json:"avgFlow"`
	AvgGrit                               *float64                `json:"avgGrit"`
	MinActivityLapDuration                *float64                `json:"minActivityLapDuration"`
	AvgStress                             *float64                `json:"avgStress"`
	StartStress                           *float64                `json:"startStress"`
	EndStress                             *float64                `json:"endStress"`
	DifferenceStress                      *float64                `json:"differenceStress"`
	MaxStress                             *float64                `json:"maxStress"`
	AerobicTrainingEffectMessage          string                  `json:"aerobicTrainingEffectMessage"`
	AnaerobicTrainingEffectMessage        string                  `json:"anaerobicTrainingEffectMessage"`
	SplitSummaries                        []MinimalSplitSummary   `json:"splitSummaries"`
	IsManualActivity                      *bool                   `json:"isManualActivity"`
	ModerateIntensityMinutes              *float64                `json:"moderateIntensityMinutes"`
	VigorousIntensityMinutes              *float64                `json:"vigorousIntensityMinutes"`
	MaxBottomTime                         *float64                `json:"maxBottomTime"`
	HasSeedFirstbeatProfile               *bool                   `json:"hasSeedFirstbeatProfile"`
	AvgGradeAdjustedSpeed                 *float64                `json:"avgGradeAdjustedSpeed"`
	AvgWheelchairCadence                  *float64                `json:"avgWheelchairCadence"`
	MaxWheelchairCadence                  *float64                `json:"maxWheelchairCadence"`
	AvgJumpRopeCadence                    *float64                `json:"avgJumpRopeCadence"`
	MaxJumpRopeCadence                    *float64                `json:"maxJumpRopeCadence"`
	GameName                              string                  `json:"gameName"`
	DifferenceBodyBattery                 *float64                `json:"differenceBodyBattery"`
	GameType                              string                  `json:"gameType"`
	BeginPackWeight                       *float64                `json:"beginPackWeight"`
	FastestSplit_1000                     *float64                `json:"fastestSplit_1000"`
	FastestSplit_1609                     *float64                `json:"fastestSplit_1609"`
	FastestSplit_5000                     *float64                `json:"fastestSplit_5000"`
	FastestSplit_10000                    *float64                `json:"fastestSplit_10000"`
	FastestSplit_21098                    *float64                `json:"fastestSplit_21098"`
	FastestSplit_42195                    *float64                `json:"fastestSplit_42195"`
	FastestSplit_40000                    *float64                `json:"fastestSplit_40000"`
	FastestSplit_100                      *float64                `json:"fastestSplit_100"`
	FastestSplit_400                      *float64                `json:"fastestSplit_400"`
	FastestSplit_750                      *float64                `json:"fastestSplit_750"`
	FastestSplit_1500                     *float64                `json:"fastestSplit_1500"`
	FastestSplit_91                       *float64                `json:"fastestSplit_91"`
	FastestSplit_457                      *float64                `json:"fastestSplit_457"`
	FastestSplit_914                      *float64                `json:"fastestSplit_914"`
	FastestSplit_1508                     *float64                `json:"fastestSplit_1508"`
	ImpactLoad                            *float64                `json:"impactLoad"`
	AvgStepSpeedLoss                      *float64                `json:"avgStepSpeedLoss"`
	AvgStepSpeedLossPercent               *float64                `json:"avgStepSpeedLossPercent"`
	HrTimeInZone_1                        *float64                `json:"hrTimeInZone_1"`
	HrTimeInZone_2                        *float64                `json:"hrTimeInZone_2"`
	HrTimeInZone_3                        *float64                `json:"hrTimeInZone_3"`
	HrTimeInZone_4                        *float64                `json:"hrTimeInZone_4"`
	HrTimeInZone_5                        *float64                `json:"hrTimeInZone_5"`
	PowerTimeInZone_1                     *float64                `json:"powerTimeInZone_1"`
	PowerTimeInZone_2                     *float64                `json:"powerTimeInZone_2"`
	PowerTimeInZone_3                     *float64                `json:"powerTimeInZone_3"`
	PowerTimeInZone_4                     *float64                `json:"powerTimeInZone_4"`
	PowerTimeInZone_5                     *float64                `json:"powerTimeInZone_5"`
	PowerTimeInZone_6                     *float64                `json:"powerTimeInZone_6"`
	PowerTimeInZone_7                     *float64                `json:"powerTimeInZone_7"`
	LongestPoolApneaInterval              *float64                `json:"longestPoolApneaInterval"`
	AvgForce                              *float64                `json:"avgForce"`
	MaxForce                              *float64                `json:"maxForce"`
	NormalizedForce                       *float64                `json:"normalizedForce"`
	PoolApneaBreathHoldDuration           *float64                `json:"poolApneaBreathHoldDuration"`
	DeviceDisplayUnits                    *DeviceDisplayUnits     `json:"deviceDisplayUnitsDTO"`
	EndTimeGMT                            string                  `json:"endTimeGMT"`
	QualifyingDive                        *bool                   `json:"qualifyingDive"`
	MultiDayActivityUUIDs                 []string                `json:"multiDayActivityUUIDs"`
	ActivityUUID                          string                  `json:"activityUUID"`
	CarbonOffset                          *float64                `json:"carbonOffset"`
	PackWeightCalories                    *float64                `json:"packWeightCalories"`
	StandingTime                          *float64                `json:"standingTime"`
	SeatedTime                            *float64                `json:"seatedTime"`
	MaxStandingPower                      *float64                `json:"maxStandingPower"`
	MaxSeatedPower                        *float64                `json:"maxSeatedPower"`
	AvgStandingPower                      *float64                `json:"avgStandingPower"`
	AvgSeatedPower                        *float64                `json:"avgSeatedPower"`
	Parent                                *bool                   `json:"parent"`
	DecoDive                              *bool                   `json:"decoDive"`
	ElevationCorrected                    *bool                   `json:"elevationCorrected"`
	Pr                                    *bool                   `json:"pr"`
	ManualActivity                        *bool                   `json:"manualActivity"`
	Favorite                              *bool                   `json:"favorite"`
	AutoCalcCalories                      *bool                   `json:"autoCalcCalories"`
}

type ActivityComment struct {
	ConversationCommentUUID         string     `json:"conversationCommentUuid"`
	ConversationCommentPk           *int64     `json:"conversationCommentPk"`
	ConversationUUID                string     `json:"conversationUuid"`
	ActivityCommentPk               *int64     `json:"activityCommentPk"`
	AuthorSocProfilePk              *int64     `json:"authorSocProfilePk"`
	AuthorDisplayName               string     `json:"authorDisplayName"`
	AuthorFullName                  string     `json:"authorFullName"`
	AuthorUserProfilePk             *int64     `json:"authorUserProfilePk"`
	AuthorImageURL                  string     `json:"authorImageUrl"`
	Body                            string     `json:"body"`
	ActivityID                      *int64     `json:"activityId"`
	ActivityCommentLikeCount        *float64   `json:"activityCommentLikeCount"`
	RequestorCanEdit                *bool      `json:"requestorCanEdit"`
	RequestorCanDelete              *bool      `json:"requestorCanDelete"`
	AuthorPro                       *bool      `json:"authorPro"`
	CreateDate                      string     `json:"createDate"`
	LastUpdatedDate                 string     `json:"lastUpdatedDate"`
	ActivityCommentLikedByUser      *bool      `json:"activityCommentLikedByUser"`
	ActivityCommentLikeDisplayNames []string   `json:"activityCommentLikeDisplayNames"`
	ActivityCommentLikeFullNames    []string   `json:"activityCommentLikeFullNames"`
	GroupPk                         *int64     `json:"groupPk"`
	ActivityCommentLikeAuthors      []UserInfo `json:"activityCommentLikeAuthors"`
}

type SummarizedExerciseSet struct {
	Category               string   `json:"category"`
	SubCategory            string   `json:"subCategory"`
	Reps                   *float64 `json:"reps"`
	Volume                 *float64 `json:"volume"`
	Duration               *float64 `json:"duration"`
	Sets                   *float64 `json:"sets"`
	MaxWeight              *float64 `json:"maxWeight"`
	PeakPower              *float64 `json:"peakPower"`
	ConcentricMeanVelocity *float64 `json:"concentricMeanVelocity"`
}

type SummarizedDiveInfo struct {
	Weight              *float64            `json:"weight"`
	WeightUnit          *Unit               `json:"weightUnit"`
	Visibility          *float64            `json:"visibility"`
	VisibilityUnit      *Unit               `json:"visibilityUnit"`
	SurfaceCondition    string              `json:"surfaceCondition"`
	Current             string              `json:"current"`
	WaterType           *float64            `json:"waterType"`
	WaterDensity        *float64            `json:"waterDensity"`
	SummarizedDiveGases []SummarizedDiveGas `json:"summarizedDiveGases"`
	TotalSurfaceTime    *int64              `json:"totalSurfaceTime"`
}

type SummarizedDiveGas struct {
	HeliumContent *float64 `json:"heliumContent"`
	OxygenContent *float64 `json:"oxygenContent"`
	GasIndex      *float64 `json:"gasIndex"`
	GasMode       *float64 `json:"gasMode"`
}

type MinimalSplitSummary struct {
	NoOfSplits                  *float64    `json:"noOfSplits"`
	MaxGradeValue               *GradeValue `json:"maxGradeValue"`
	TotalAscent                 *float64    `json:"totalAscent"`
	Duration                    *float64    `json:"duration"`
	SplitType                   string      `json:"splitType"`
	NumClimbSends               *float64    `json:"numClimbSends"`
	MaxElevationGain            *float64    `json:"maxElevationGain"`
	AverageElevationGain        *float64    `json:"averageElevationGain"`
	MaxDistance                 *float64    `json:"maxDistance"`
	MaxDistanceWithPrecision    *float64    `json:"maxDistanceWithPrecision"`
	Distance                    *float64    `json:"distance"`
	AverageSpeed                *float64    `json:"averageSpeed"`
	MaxSpeed                    *float64    `json:"maxSpeed"`
	Mode                        string      `json:"mode"`
	NumFalls                    *float64    `json:"numFalls"`
	AvgStress                   *float64    `json:"avgStress"`
	AvgStressWin                *float64    `json:"avgStressWin"`
	AvgStressLoss               *float64    `json:"avgStressLoss"`
	AvgStressDraw               *float64    `json:"avgStressDraw"`
	GamesWon                    *float64    `json:"gamesWon"`
	GamesNotWon                 *float64    `json:"gamesNotWon"`
	GamesAverageWon             *float64    `json:"gamesAverageWon"`
	ElevationLoss               *float64    `json:"elevationLoss"`
	MaxPackWeight               *float64    `json:"maxPackWeight"`
	AvgPackWeight               *float64    `json:"avgPackWeight"`
	MaxDuration                 *float64    `json:"maxDuration"`
	AvgReactionTime             *float64    `json:"avgReactionTime"`
	MinReactionTime             *float64    `json:"minReactionTime"`
	AvgDistanceToMaxSpeed       *float64    `json:"avgDistanceToMaxSpeed"`
	AvgStepFrequency            *float64    `json:"avgStepFrequency"`
	MaxStepFrequency            *float64    `json:"maxStepFrequency"`
	AvgStepLength               *float64    `json:"avgStepLength"`
	VerticalRatio               *float64    `json:"verticalRatio"`
	VerticalOscillation         *float64    `json:"verticalOscillation"`
	AvgGroundContactBalanceLeft *float64    `json:"avgGroundContactBalanceLeft"`
	AvgGroundContactTime        *float64    `json:"avgGroundContactTime"`
	AvgStanceTimePercent        *float64    `json:"avgStanceTimePercent"`
}

type WellnessActivitySummary struct {
	UserProfilePk        *int64            `json:"userProfilePk"`
	ActivityUUID         *GarminUUID       `json:"activityUuid"`
	CalendarDate         Date              `json:"calendarDate"`
	RulePK               *int64            `json:"rulePK"`
	ActivityName         string            `json:"activityName"`
	Notes                string            `json:"notes"`
	WellnessActivityType string            `json:"wellnessActivityType"`
	StartTimestampGMT    Time              `json:"startTimestampGMT"`
	EndTimestampGMT      Time              `json:"endTimestampGMT"`
	StartTimestampLocal  Time              `json:"startTimestampLocal"`
	EndTimestampLocal    Time              `json:"endTimestampLocal"`
	SummaryTypeDataList  []SummaryTypeData `json:"summaryTypeDataList"`
	TimeInZoneList       []TimeInZone      `json:"timeInZoneList"`
	DeviceMetaData       *DeviceMetaData   `json:"deviceMetaData"`
}

type GarminUUID struct {
	LeastSignificantBits *int64 `json:"leastSignificantBits"`
	MostSignificantBits  *int64 `json:"mostSignificantBits"`
	BaseUUID             string `json:"baseUUID"`
}

type SummaryTypeData struct {
	SummaryType string   `json:"summaryType"`
	MinValue    *float64 `json:"minValue"`
	MaxValue    *float64 `json:"maxValue"`
	AvgValue    *float64 `json:"avgValue"`
}

type TimeInZone struct {
	ZoneNumber      *float64 `json:"zoneNumber"`
	MillisInZone    *float64 `json:"millisInZone"`
	ZoneLowBoundary *float64 `json:"zoneLowBoundary"`
}

type DeviceMetaData struct {
	DeviceID        *int64 `json:"deviceId"`
	DeviceTypeID    *int64 `json:"deviceTypeId"`
	DeviceVersionID *int64 `json:"deviceVersionId"`
	DeviceVersion   string `json:"deviceVersion"`
	DeviceName      string `json:"deviceName"`
}
