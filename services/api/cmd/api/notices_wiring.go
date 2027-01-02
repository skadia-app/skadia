package main

import (
	"slices"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/geonotice"
	"github.com/skadia-app/skadia/services/api/internal/handler"
	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

// geoNoticeSources returns the sources of notices that Skadia knows.
func geoNoticeSources() []geonotice.Source {
	sources := append([]geonotice.Source{geonotice.DigitizeThePlanet(nil, "")}, geonotice.AvalancheReports()...)
	return append(sources, geonotice.WeatherWarnings()...)
}

// geoNoticeReader returns a reader of the notices of one layer of the map.
func geoNoticeReader(db *pgxpool.Pool, layer geonotice.Layer) geonotice.Reader {
	return geonotice.Reader{DB: db, Sources: slices.DeleteFunc(geoNoticeSources(), func(s geonotice.Source) bool { return s.Layer != layer })}
}

// geoNoticeTasks returns the tasks that load the sources with the
// connections for map work. A variable: tests of the whole program must not
// ask the services.
var geoNoticeTasks = func(maps *pgxpool.Pool) []tasks.Definition {
	var defs []tasks.Definition
	for _, s := range geoNoticeSources() {
		defs = append(defs, s.Task(maps))
	}
	return defs
}

// registerGeoNotices registers the tasks that load the notices and lets the
// handler read them. Only the tasks get the connections for map data: requests
// read with the rights of the signed-in user.
func registerGeoNotices(register func(tasks.Definition), h *handler.Handler, db *database.DB) {
	for _, def := range geoNoticeTasks(db.MapPool()) {
		register(def)
	}
	h.GeoNotices = geoNoticeReader(db.Pool, geonotice.LayerClosures)
	h.WeatherWarnings = geoNoticeReader(db.Pool, geonotice.LayerWeather)
	h.AvalancheReports = geoNoticeReader(db.Pool, geonotice.LayerAvalanche)
}
