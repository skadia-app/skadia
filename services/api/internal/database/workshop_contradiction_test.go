package database

import (
	"github.com/google/uuid"
)

func (x workshopSwapTest) request(changes ...WorkshopChange) WorkshopRequest {
	x.t.Helper()
	for i := range changes {
		changes[i].Order = int64(i)
	}
	return WorkshopRequest{RequestID: uuid.NewString(), Revision: x.revision(), Changes: changes}
}
