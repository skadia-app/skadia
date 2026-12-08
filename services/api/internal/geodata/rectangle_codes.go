package geodata

// Names shared by rectangle areas: the source choice, the change preview
// and the steps that import an area from several sources.

// StepOSMExtract cuts the rectangle out of each source and merges the parts
// into the area's own file; it runs between source_fetch and osm_import.
const StepOSMExtract StepID = "osm_extract"

// Error codes of rectangle areas.
const (
	// CodeNoSource: no catalogue source intersects the rectangle (422 on add).
	CodeNoSource = "no_source"
	// CodeSourcesInvalid: the area's stored sources no longer fit its kind
	// (a catalogue area with other than one source, or a source the catalogue
	// does not know). Waits for an admin decision.
	CodeSourcesInvalid = "sources_invalid"
	// CodeBBoxInvalid: the rectangle breaks a constraint (422), params
	// {rule: "range"|"side"|"area", max_sq_deg}.
	CodeBBoxInvalid = "bbox_invalid"
)

// Warnings of the change preview for rectangle areas.
const (
	// WarnOutsideCoverage: part of the rectangle lies outside every chosen
	// source (open sea is the normal case).
	WarnOutsideCoverage = "outside_coverage"
	// WarnSourceMissing: a candidate source no longer exists upstream and was
	// skipped; params {source}.
	WarnSourceMissing = "source_missing"
	// WarnApproximateBorder: two neighbouring countries both come from
	// subdivision files, so their border is the catalogue shape; params
	// {a, b} (ISO codes).
	WarnApproximateBorder = "approximate_border"
	// WarnInsideArea: the rectangle lies completely inside an installed
	// area; params {area}.
	WarnInsideArea = "inside_area"
)
