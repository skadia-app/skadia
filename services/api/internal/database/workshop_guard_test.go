package database

import (
	"testing"

	"github.com/google/uuid"
)

func (f takeoverFixture) suggestGearWithPart(t *testing.T) (gear, part string) {
	t.Helper()
	gear, part = uuid.NewString(), uuid.NewString()
	f.exec(t, `INSERT INTO gear(id,user_id,name,type,scope,review_status) VALUES($1,$2,'Found','bike','bike','pending_review')`, gear, f.owner)
	f.exec(t, `INSERT INTO gear_components(id,user_id,gear_id,name,type,status,review_status) VALUES($1,$2,$3,'Chain','bike.chain','stored','pending_review')`, part, f.owner, gear)
	return gear, part
}
