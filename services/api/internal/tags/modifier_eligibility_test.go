package tags

import "testing"

func TestModifierTagActionAllowed(t *testing.T) {
	tests := []struct {
		name       string
		action     string
		isSystem   bool
		systemCode string
		state      ModifierActivityState
		wantOK     bool
		wantReason string
	}{
		{
			name:       "custom tag add always allowed",
			action:     "add_tag",
			isSystem:   false,
			systemCode: "",
			state:      ModifierActivityState{SportType: "running", IsVirtual: true},
			wantOK:     true,
		},
		{
			name:       "non-modifier system tag add allowed",
			action:     "add_tag",
			isSystem:   true,
			systemCode: "frost",
			state:      ModifierActivityState{SportType: "running"},
			wantOK:     true,
		},
		{
			name:       "is_electric add allowed on cycling",
			action:     "add_tag",
			isSystem:   true,
			systemCode: "is_electric",
			state:      ModifierActivityState{SportType: "cycling"},
			wantOK:     true,
		},
		{
			name:       "is_electric add rejected on running",
			action:     "add_tag",
			isSystem:   true,
			systemCode: "is_electric",
			state:      ModifierActivityState{SportType: "running"},
			wantOK:     false,
			wantReason: "ineligible_sport",
		},
		{
			name:       "is_virtual remove rejected on virtual activity",
			action:     "remove_tag",
			isSystem:   true,
			systemCode: "is_virtual",
			state:      ModifierActivityState{SportType: "cycling", IsVirtual: true},
			wantOK:     false,
			wantReason: "protected_modifier",
		},
		{
			name:       "is_virtual retract rejected on virtual activity",
			action:     "remove_tag_retract",
			isSystem:   true,
			systemCode: "is_virtual",
			state:      ModifierActivityState{SportType: "running", IsVirtual: true},
			wantOK:     false,
			wantReason: "protected_modifier",
		},
		{
			name:       "is_virtual remove allowed on non-virtual activity",
			action:     "remove_tag",
			isSystem:   true,
			systemCode: "is_virtual",
			state:      ModifierActivityState{SportType: "cycling", IsVirtual: false},
			wantOK:     true,
		},
		{
			name:       "is_virtual add allowed on any sport",
			action:     "add_tag",
			isSystem:   true,
			systemCode: "is_virtual",
			state:      ModifierActivityState{SportType: "running", IsVirtual: false},
			wantOK:     true,
		},
		{
			name:       "is_indoor remove allowed",
			action:     "remove_tag",
			isSystem:   true,
			systemCode: "is_indoor",
			state:      ModifierActivityState{SportType: "running", IsVirtual: true},
			wantOK:     true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			gotOK, gotReason := ModifierTagActionAllowed(tc.action, tc.isSystem, tc.systemCode, tc.state)
			if gotOK != tc.wantOK || gotReason != tc.wantReason {
				t.Fatalf("ModifierTagActionAllowed(%q, %v, %q, %+v) = (%v, %q), want (%v, %q)",
					tc.action, tc.isSystem, tc.systemCode, tc.state, gotOK, gotReason, tc.wantOK, tc.wantReason)
			}
		})
	}
}
