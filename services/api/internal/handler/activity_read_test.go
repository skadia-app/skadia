package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"testing"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/sport"
)

func TestActivityReadHandlersRequireUser(t *testing.T) {
	h := &Handler{}
	for name, handler := range map[string]http.HandlerFunc{"list": h.ListActivities, "detail": h.GetActivity} {
		t.Run(name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			handler(rec, httptest.NewRequest(http.MethodGet, "/api/v1/activities", nil))
			if rec.Code != http.StatusUnauthorized {
				t.Fatalf("status = %d, want %d", rec.Code, http.StatusUnauthorized)
			}
		})
	}
}

func TestActivityListRejectsInvalidFiltersBeforeDatabaseAccess(t *testing.T) {
	for _, query := range []string{
		"lift_review=invalid", "value_review=invalid", "gear_id=invalid",
		"include_tags=00000000-0000-0000-0000-0000000000aa,invalid", "exclude_tags=invalid", "include_gear=invalid", "exclude_gear=invalid",
		"include_devices=invalid", "exclude_devices=invalid",
	} {
		t.Run(query, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/api/v1/activities?"+query, nil)
			req = req.WithContext(context.WithValue(req.Context(), middleware.UserIDKey, "00000000-0000-0000-0000-0000000000aa"))
			rec := httptest.NewRecorder()
			(&Handler{}).ListActivities(rec, req)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want %d", rec.Code, http.StatusBadRequest)
			}
		})
	}
}

func TestParseActivityListFilters(t *testing.T) {
	first, second := uuid.New(), uuid.New()
	query, err := url.ParseQuery("sport_type=running,cycling&sub_type=trail&date_from=2026-01-01&date_to=2026-02-01" +
		"&is_indoor=true&is_electric=false&is_virtual=true&is_commute=false&has_gps=true&has_location=false" +
		"&search=ridge&lift_review=pending&value_review=open&gear_id=" + first.String() +
		"&include_tags=" + first.String() + "," + second.String() + "&exclude_tags=" + second.String() +
		"&include_gear=" + second.String() + "&exclude_gear=" + first.String() +
		"&include_devices=" + first.String() + ",%20" + second.String() + "&exclude_devices=" + second.String() + "&country_codes=CH,IT")
	if err != nil {
		t.Fatal(err)
	}
	want := model.ActivityFilters{
		SportTypes: []string{"running", "cycling"}, SubTypes: []string{"trail"}, DateFrom: "2026-01-01", DateTo: "2026-02-01",
		IsIndoor: new(true), IsElectric: new(false), IsVirtual: new(true), IsCommute: new(false), HasGPS: new(true), HasLocation: new(false),
		Search: "ridge", LiftReview: "pending", ValueReview: "open", GearID: &first,
		IncludeTags: []uuid.UUID{first, second}, ExcludeTags: []uuid.UUID{second},
		IncludeGear: []uuid.UUID{second}, ExcludeGear: []uuid.UUID{first},
		IncludeDevices: []uuid.UUID{first, second}, ExcludeDevices: []uuid.UUID{second}, CountryCodes: []string{"CH", "IT"},
	}
	if got, err := parseActivityListFilters(query); err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("filters = %+v, %v; want %+v", got, err, want)
	}
	if got, err := parseActivityListFilters(url.Values{}); err != nil || !reflect.DeepEqual(got, model.ActivityFilters{}) {
		t.Errorf("filters without parameters = %+v, %v; want none", got, err)
	}
	got, err := parseActivityListFilters(url.Values{"sport_type": {"cycling:mountain,running"}})
	predicates := []sport.Predicate{{Sport: "cycling", SubType: new("mountain")}, {Sport: "running"}}
	if err != nil || !reflect.DeepEqual(got, model.ActivityFilters{SportPredicates: predicates}) {
		t.Errorf("sports with sub types = %+v, %v; want %+v", got, err, predicates)
	}
}
