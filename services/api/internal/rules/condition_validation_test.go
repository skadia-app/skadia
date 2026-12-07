package rules

import (
	"encoding/json"
	"errors"
	"math"
	"testing"
)

func TestValidateConditionValuesJSON(t *testing.T) {
	cond := func(field, op, value string) string {
		return `{"field":"` + field + `","op":"` + op + `","value":` + value + `}`
	}
	tests := []struct {
		name       string
		conditions string
		groups     string
		branches   string
		wantErr    bool
	}{
		{"gt number", `[` + cond("distance_m", "gt", `5000`) + `]`, ``, ``, false},
		{"gt numeric string", `[` + cond("distance_m", "gt", `"5000"`) + `]`, ``, ``, false},
		{"gt empty string", `[` + cond("distance_m", "gt", `""`) + `]`, ``, ``, true},
		{"lt blank string", `[` + cond("distance_m", "lt", `"   "`) + `]`, ``, ``, true},
		{"gte null", `[` + cond("distance_m", "gte", `null`) + `]`, ``, ``, true},
		{"lte abc", `[` + cond("distance_m", "lte", `"abc"`) + `]`, ``, ``, true},
		{"gt NaN", `[` + cond("distance_m", "gt", `"NaN"`) + `]`, ``, ``, true},
		{"gt Inf", `[` + cond("distance_m", "gt", `"Inf"`) + `]`, ``, ``, true},
		{"between ok", `[` + cond("distance_m", "between", `"5,10"`) + `]`, ``, ``, false},
		{"between spaces ok", `[` + cond("distance_m", "between", `" 5 , 10.5 "`) + `]`, ``, ``, false},
		{"between empty", `[` + cond("distance_m", "between", `""`) + `]`, ``, ``, true},
		{"between missing lo", `[` + cond("distance_m", "between", `",10"`) + `]`, ``, ``, true},
		{"between missing hi", `[` + cond("distance_m", "between", `"5,"`) + `]`, ``, ``, true},
		{"between three parts", `[` + cond("distance_m", "between", `"1,2,3"`) + `]`, ``, ``, true},
		{"between NaN", `[` + cond("distance_m", "between", `"NaN,5"`) + `]`, ``, ``, true},
		{"between Inf", `[` + cond("distance_m", "between", `"1,Inf"`) + `]`, ``, ``, true},
		{"between non-string", `[` + cond("distance_m", "between", `5`) + `]`, ``, ``, true},
		{"is_null unaffected", `[` + cond("distance_m", "is_null", `""`) + `]`, ``, ``, false},
		{"eq empty unaffected", `[` + cond("name", "eq", `""`) + `]`, ``, ``, false},
		{"group bad", ``, `[{"logic":"and","conditions":[` + cond("distance_m", "gt", `""`) + `]}]`, ``, true},
		{"group ok", ``, `[{"logic":"and","conditions":[` + cond("distance_m", "gt", `1`) + `]}]`, ``, false},
		{"branch bad", ``, ``, `[{"condition_groups":[{"conditions":[` + cond("distance_m", "lt", `""`) + `]}],"actions":[]}]`, true},
		{"branch ok", ``, ``, `[{"condition_groups":[{"conditions":[` + cond("distance_m", "lt", `3`) + `]}],"actions":[]}]`, false},
		{"geofence circle ok", `[` + cond("geofence", "eq", `{"check":"start","mode":"inside","shape":"circle","lat":51,"lon":10,"radius_m":1000}`) + `]`, ``, ``, false},
		{"geofence circle default shape ok", `[` + cond("geofence", "eq", `{"lat":"-90","lon":"180","radius_m":"5"}`) + `]`, ``, ``, false},
		{"geofence missing lon", `[` + cond("geofence", "gt", `{"lat":1}`) + `]`, ``, ``, true},
		{"geofence track no coords", `[` + cond("geofence", "eq", `{"check":"track","mode":"outside","shape":"circle"}`) + `]`, ``, ``, true},
		{"geofence lat out of range", `[` + cond("geofence", "eq", `{"lat":90.5,"lon":10,"radius_m":10}`) + `]`, ``, ``, true},
		{"geofence lon out of range", `[` + cond("geofence", "eq", `{"lat":1,"lon":-180.1,"radius_m":10}`) + `]`, ``, ``, true},
		{"geofence radius zero", `[` + cond("geofence", "eq", `{"lat":1,"lon":1,"radius_m":0}`) + `]`, ``, ``, true},
		{"geofence radius empty", `[` + cond("geofence", "eq", `{"lat":1,"lon":1,"radius_m":""}`) + `]`, ``, ``, true},
		{"geofence radius NaN", `[` + cond("geofence", "eq", `{"lat":1,"lon":1,"radius_m":"NaN"}`) + `]`, ``, ``, true},
		{"geofence not object", `[` + cond("geofence", "eq", `"51,10"`) + `]`, ``, ``, true},
		{"geofence polygon ok", `[` + cond("geofence", "eq", `{"check":"track","shape":"polygon","polygon":"{\"type\":\"Polygon\",\"coordinates\":[[[10,51],[11,51],[11,52],[10,51]]]}"}`) + `]`, ``, ``, false},
		{"geofence polygon without coords ok", `[` + cond("geofence", "eq", `{"check":"start","shape":"polygon","polygon":"x","lat":null}`) + `]`, ``, ``, false},
		{"geofence polygon empty", `[` + cond("geofence", "eq", `{"check":"start","shape":"polygon","polygon":"  "}`) + `]`, ``, ``, true},
		{"geofence dwell ok", `[` + cond("geofence", "eq", `{"check":"dwell","shape":"circle","lat":51,"lon":10,"radius_m":300,"min_dwell_s":1800}`) + `]`, ``, ``, false},
		{"geofence dwell negative min", `[` + cond("geofence", "eq", `{"check":"dwell","lat":51,"lon":10,"radius_m":300,"min_dwell_s":-1}`) + `]`, ``, ``, true},
		{"geofence dwell polygon needs circle", `[` + cond("geofence", "eq", `{"check":"dwell","shape":"polygon","polygon":"x"}`) + `]`, ``, ``, true},
		{"geofence branch bad", ``, ``, `[{"condition_groups":[{"conditions":[` + cond("geofence", "eq", `{"check":"track","lat":1,"lon":1}`) + `]}],"actions":[]}]`, true},
		{"segment rank ok", `[` + cond("segment_effort_rank", "lte", `{"segment_id":"s","rank":3}`) + `]`, ``, ``, false},
		{"segment rank empty", `[` + cond("segment_effort_rank", "lte", `{"segment_id":"s","rank":""}`) + `]`, ``, ``, true},
		{"segment time missing", `[` + cond("segment_effort_time_s", "lt", `{"segment_id":"s"}`) + `]`, ``, ``, true},
		{"null inputs", `null`, `null`, `null`, false},
		{"empty inputs", ``, ``, ``, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := ValidateConditionValuesJSON(json.RawMessage(tt.conditions), json.RawMessage(tt.groups), json.RawMessage(tt.branches))
			if tt.wantErr {
				if !errors.Is(err, ErrInvalidConditionValue) {
					t.Fatalf("err = %v, want ErrInvalidConditionValue", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected err: %v", err)
			}
		})
	}
}

func TestToFloatOK(t *testing.T) {
	tests := []struct {
		in     any
		want   float64
		wantOK bool
	}{
		{float64(1.5), 1.5, true},
		{float32(2), 2, true},
		{int(3), 3, true},
		{int32(4), 4, true},
		{int64(5), 5, true},
		{uint(6), 6, true},
		{uint32(7), 7, true},
		{uint64(8), 8, true},
		{json.Number("9.5"), 9.5, true},
		{json.Number("x"), 0, false},
		{" 10 ", 10, true},
		{"", 0, false},
		{"   ", 0, false},
		{"abc", 0, false},
		{"NaN", 0, false},
		{"Inf", 0, false},
		{"-Inf", 0, false},
		{math.NaN(), 0, false},
		{math.Inf(1), 0, false},
		{nil, 0, false},
		{true, 0, false},
		{map[string]any{}, 0, false},
	}
	for _, tt := range tests {
		got, ok := toFloatOK(tt.in)
		if ok != tt.wantOK || got != tt.want {
			t.Errorf("toFloatOK(%#v) = (%v,%v), want (%v,%v)", tt.in, got, ok, tt.want, tt.wantOK)
		}
	}
	if ToFloat("") != 0 || ToFloat(json.Number("2")) != 2 {
		t.Error("ToFloat wrapper mismatch")
	}
}
