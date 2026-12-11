package geodata

// OfflineMapKey is the task key of geodata.offline_map: the task that builds
// the offline basemap's cells and overview from the offline areas. It is
// declared apart from the task itself so that the area store and planned
// changes can request a run.
const OfflineMapKey = "geodata.offline_map"
