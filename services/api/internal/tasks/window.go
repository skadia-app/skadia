package tasks

import (
	"log/slog"
	"strconv"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/settings"
)

// Setting keys read by the engine (registered in internal/settings/keys.go).
const (
	SettingTimezone             = "tasks.timezone"
	SettingMaintenanceWindow    = "tasks.maintenance_window"
	SettingMinFreeDiskGB        = "tasks.min_free_disk_gb"
	SettingDatabaseOnDataVolume = "tasks.database_on_data_volume"
	SettingGeodataMaxRuntimeH   = "tasks.geodata_max_runtime_hours"
)

// SettingKeys lists the engine's settings in API order.
var SettingKeys = []string{SettingTimezone, SettingMaintenanceWindow, SettingMinFreeDiskGB, SettingDatabaseOnDataVolume, SettingGeodataMaxRuntimeH}

// SettingsSource reads settings; *settings.SettingsStore satisfies it.
type SettingsSource interface {
	Get(key string) settings.CachedSetting
}

// settingValue returns the effective value of key, falling back to the
// registered default when the source is nil or has no value.
func settingValue(src SettingsSource, key string) string {
	if src != nil {
		if v := src.Get(key).Value; v != "" {
			return v
		}
	}
	return settings.KeysByKey[key].Default
}

// EffectiveTimezone returns the tasks.timezone setting of src as a zone name
// and location: the registered default when src is nil or has no value, UTC
// (logged) for a value that is not a zone.
func EffectiveTimezone(src SettingsSource) (string, *time.Location) {
	name := settingValue(src, SettingTimezone)
	loc, err := settings.LoadZone(name)
	if err != nil {
		slog.Warn("tasks: invalid timezone setting, using UTC", "value", name)
		return "UTC", time.UTC
	}
	return name, loc
}

// effectiveWindow returns the maintenance window setting; an invalid stored
// value counts as disabled.
func effectiveWindow(src SettingsSource) settings.MaintenanceWindow {
	w, err := settings.ParseMaintenanceWindow(settingValue(src, SettingMaintenanceWindow))
	if err != nil {
		slog.Warn("tasks: invalid maintenance window setting, treating it as disabled", "error", err)
		return settings.MaintenanceWindow{}
	}
	return w
}

func effectiveReserveBytes(src SettingsSource) int64 {
	gb, err := strconv.ParseInt(settingValue(src, SettingMinFreeDiskGB), 10, 64)
	if err != nil || gb < 0 {
		gb = 10
	}
	return gb << 30
}

func effectiveDatabaseOnDataVolume(src SettingsSource) bool {
	return settingValue(src, SettingDatabaseOnDataVolume) != "false"
}

// GeodataMaxRuntime returns the lower bound of the per-area runtime limit of
// geodata work (tasks.geodata_max_runtime_hours); NoLimit when set to 0.
func GeodataMaxRuntime(src SettingsSource) time.Duration {
	h, err := strconv.Atoi(settingValue(src, SettingGeodataMaxRuntimeH))
	if err != nil || h < 0 {
		h = 24
	}
	if h == 0 {
		return NoLimit
	}
	return time.Duration(h) * time.Hour
}

// WindowOpenAt reports whether t lies inside the window, evaluated on the
// wall clock of loc. A disabled window is always open. start < end:
// start <= t < end; start > end (across midnight): t >= start or t < end.
func WindowOpenAt(w settings.MaintenanceWindow, loc *time.Location, t time.Time) bool {
	if !w.Enabled {
		return true
	}
	sh, sm, err1 := parseClock(w.Start)
	eh, em, err2 := parseClock(w.End)
	if err1 != nil || err2 != nil {
		return true
	}
	lt := t.In(loc)
	cur := lt.Hour()*60 + lt.Minute()
	start, end := sh*60+sm, eh*60+em
	switch {
	case start < end:
		return cur >= start && cur < end
	case start > end:
		return cur >= start || cur < end
	}
	return true
}

// NextWindowOpening returns the next instant after t at which the window
// opens. For a disabled or open window it returns t.
func NextWindowOpening(w settings.MaintenanceWindow, zone string, t time.Time) time.Time {
	loc, err := time.LoadLocation(zone)
	if err != nil {
		loc = time.UTC
		zone = "UTC"
	}
	if WindowOpenAt(w, loc, t) {
		return t
	}
	next, err := NextRun(Timing{Kind: KindCalendar, Frequency: FreqDaily, Every: 1, Time: w.Start, Timezone: zone}, t)
	if err != nil || next.IsZero() {
		return t.Add(time.Hour)
	}
	return next
}
