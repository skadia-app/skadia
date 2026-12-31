package garminapi

// Answers about nutrition.
//
// Names and units follow the published description of the API, corrected where
// real answers differ. A missing number or switch is nil, a missing text is
// empty. Times are text or milliseconds, as the field type shows.

type DailyNutrition struct {
	DailyNutritionContent       *ThinNutritionContent `json:"dailyNutritionContent"`
	DailyNutritionGoals         *NutritionGoals       `json:"dailyNutritionGoals"`
	DayEndTime                  *LocalTime            `json:"dayEndTime"`
	DayStartTime                *LocalTime            `json:"dayStartTime"`
	LoggedFoodsWithServingSizes []Food                `json:"loggedFoodsWithServingSizes"`
	MealDate                    string                `json:"mealDate"`
	MealDetails                 []MealDetails         `json:"mealDetails"`
}

type ThinNutritionContent struct {
	Calories           *float64 `json:"calories"`
	CaloriesPercentage *float64 `json:"caloriesPercentage"`
	Carbs              *float64 `json:"carbs"`
	Protein            *float64 `json:"protein"`
	Fat                *float64 `json:"fat"`
}

type NutritionGoals struct {
	AdjustedCalories *float64 `json:"adjustedCalories"`
	AdjustedCarbs    *float64 `json:"adjustedCarbs"`
	AdjustedFat      *float64 `json:"adjustedFat"`
	AdjustedProtein  *float64 `json:"adjustedProtein"`
	Calories         *float64 `json:"calories"`
	Carbs            *float64 `json:"carbs"`
	Fat              *float64 `json:"fat"`
	Protein          *float64 `json:"protein"`
}

type LocalTime struct {
	Hour   *float64 `json:"hour"`
	Minute *float64 `json:"minute"`
	Nano   *float64 `json:"nano"`
	Second *float64 `json:"second"`
}

type Food struct {
	FoodImages        []FoodImage        `json:"foodImages"`
	FoodMetaData      *FoodMetadata      `json:"foodMetaData"`
	IsFavorite        *bool              `json:"isFavorite"`
	NutritionContents []NutritionContent `json:"nutritionContents"`
}

type FoodImage struct {
	ImageType string `json:"imageType"`
	ImageURL  string `json:"imageUrl"`
}

type FoodMetadata struct {
	BrandName      string `json:"brandName"`
	CustomFoodType string `json:"customFoodType"`
	FoodID         string `json:"foodId"`
	FoodImageURL   string `json:"foodImageUrl"`
	FoodName       string `json:"foodName"`
	FoodType       string `json:"foodType"`
	ImageUUID      string `json:"imageUuid"`
	LanguageCode   string `json:"languageCode"`
	RegionCode     string `json:"regionCode"`
	Source         string `json:"source"`
}

type NutritionContent struct {
	AddedSugars        *float64 `json:"addedSugars"`
	Calcium            *float64 `json:"calcium"`
	Calories           *float64 `json:"calories"`
	Carbs              *float64 `json:"carbs"`
	Cholesterol        *float64 `json:"cholesterol"`
	Fat                *float64 `json:"fat"`
	Fiber              *float64 `json:"fiber"`
	Iron               *float64 `json:"iron"`
	MonounsaturatedFat *float64 `json:"monounsaturatedFat"`
	NumberOfUnits      *float64 `json:"numberOfUnits"`
	PolyunsaturatedFat *float64 `json:"polyunsaturatedFat"`
	Potassium          *float64 `json:"potassium"`
	Protein            *float64 `json:"protein"`
	SaturatedFat       *float64 `json:"saturatedFat"`
	ServingID          string   `json:"servingId"`
	ServingUnit        string   `json:"servingUnit"`
	Sodium             *float64 `json:"sodium"`
	Sugar              *float64 `json:"sugar"`
	TransFat           *float64 `json:"transFat"`
	UnitHasServing     *bool    `json:"unitHasServing"`
	VitaminA           *float64 `json:"vitaminA"`
	VitaminC           *float64 `json:"vitaminC"`
	VitaminD           *float64 `json:"vitaminD"`
}

type MealDetails struct {
	LoggedFoods          []LoggedFood          `json:"loggedFoods"`
	Meal                 *Meal                 `json:"meal"`
	MealNutritionContent *ThinNutritionContent `json:"mealNutritionContent"`
	MealNutritionGoals   *NutritionGoals       `json:"mealNutritionGoals"`
}

type LoggedFood struct {
	CustomMealID           *int64            `json:"customMealId"`
	FoodImages             []FoodImage       `json:"foodImages"`
	FoodInactive           *bool             `json:"foodInactive"`
	FoodMetaData           *FoodMetadata     `json:"foodMetaData"`
	ID                     string            `json:"id"`
	IsFavorite             *bool             `json:"isFavorite"`
	LogCategory            string            `json:"logCategory"`
	LogID                  string            `json:"logId"`
	LogSource              string            `json:"logSource"`
	LogTimestamp           string            `json:"logTimestamp"`
	MealDateTimeWithOffset string            `json:"mealDateTimeWithOffset"`
	MealID                 *int64            `json:"mealId"`
	MealTime               string            `json:"mealTime"`
	NutritionContent       *NutritionContent `json:"nutritionContent"`
	ServingQty             *float64          `json:"servingQty"`
	Type                   string            `json:"type"`
}

type Meal struct {
	DefaultMealName string          `json:"defaultMealName"`
	DisplayOrder    *float64        `json:"displayOrder"`
	EndTime         *LocalTime      `json:"endTime"`
	Goals           *NutritionGoals `json:"goals"`
	MealID          *int64          `json:"mealId"`
	MealIndex       *float64        `json:"mealIndex"`
	MealName        string          `json:"mealName"`
	StartTime       *LocalTime      `json:"startTime"`
	Translated      *bool           `json:"translated"`
}
