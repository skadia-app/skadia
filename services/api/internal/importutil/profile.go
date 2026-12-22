package importutil

import (
	"context"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

// SaveProfile keeps independent fields usable when a partial export is
// malformed. Only count a profile if all attempted writes succeeded.
func (params ImportParams[S]) SaveProfile(ctx context.Context, result *ImportResult, fields *model.UserProfileImport, birthDate string) {
	hasFields := *fields != (model.UserProfileImport{})
	if !hasFields && birthDate == "" {
		return
	}
	var failed bool
	if hasFields {
		if err := params.DB.SetUserProfileFieldsIfNull(ctx, params.UserID, fields); err != nil {
			failed = true
		}
	}
	if birthDate != "" {
		if err := params.DB.SetUserBirthDateIfNull(ctx, params.UserID, birthDate); err != nil {
			failed = true
		}
	}
	if failed {
		result.Errors = append(result.Errors, "profile 1: database error")
		return
	}
	result.Imported = 1
}
