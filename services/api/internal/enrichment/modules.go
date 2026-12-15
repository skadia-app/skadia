package enrichment

import "slices"

// CanonicalModules lists the modules shared by ReEnrichActivities and
// RecomputeActivity. The latter validates scopes in handler/recompute_scope.go.
//
// When adding a module, update both handlers and the recompute scope flags.
var CanonicalModules = []string{
	"ascents",
	"stops",
	"intervals",
	"lifts",
	"summits",
	"settlements",
	"forests",
	"water",
	"borders",
	"surfaces",
}

// ReEnrichModules are the modules supported by the re-enrich endpoint.
var ReEnrichModules = CanonicalModules

// IsValidReEnrichModule reports whether name is a valid re-enrich module.
func IsValidReEnrichModule(name string) bool {
	return slices.Contains(ReEnrichModules, name)
}
