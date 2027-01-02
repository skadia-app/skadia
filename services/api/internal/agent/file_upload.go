package agent

import (
	"github.com/skadia-app/skadia/services/api/internal/agentimport"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/routing"
)

// UploadFormats gives the largest unpacked file the access can use, by format.
// A GPX usable as a recording can be larger than one usable as a route.
func UploadFormats(rights AccessRights) map[string]int {
	limits := map[string]int{}
	if rights.CanChange(ScopeRoutes) {
		limits["gpx"] = routing.MaxGPXFileBytes
	}
	if rights.CanChange(ScopeActivities) {
		limits["gpx"], limits["tcx"], limits["fit"] = agentimport.MaxUnpacked, agentimport.MaxUnpacked, agentimport.MaxUnpackedFIT
	}
	if CanRecordReceipts(rights) {
		limits["pdf"] = model.MaxGearDocumentBytes
	}
	return limits
}

// CanRecordReceipts reports whether the access can hand over receipts: they
// become documents and workshop entries.
func CanRecordReceipts(rights AccessRights) bool {
	return rights.CanChange(ScopeGear) && rights.CanRead(ScopeDocuments)
}

func ExternalRights(access *database.ExternalAccess) AccessRights {
	return NewAccessRights(externalAccessSettings(access))
}
