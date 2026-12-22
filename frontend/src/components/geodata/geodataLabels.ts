// Localized labels and formatting for the geodata areas of the Daten tab.
import { i18n } from '@/i18n/i18n'
import { ApiError } from '@/api/client'
import {
  GEO_ERROR_CODES,
  type GeoArea,
  type GeoAreaNaming,
  type GeoBRouterMode,
  type GeoErrorInfo,
  type GeoFeature,
  type GeoPlanOffline,
  type GeoPlanWarning,
  geodataApiErrorCode,
  geodataApiErrorDetails,
  geodataApiStatus,
} from '@/api/geodata'
import { browserTimeZone, isValidTimeZone, zonedDate } from '@/lib/taskSchedule'

function locale(): string {
  return i18n.language || 'de'
}

function textOr(key: string, fallback: string, params?: Record<string, unknown>): string {
  return i18n.exists(key) ? i18n.t(key, params ?? {}) : fallback
}

// ── Numbers, sizes, dates, durations ─────────────────────────────────────────

const BYTE_UNITS = ['B', 'KB', 'MB', 'GB', 'TB'] as const

/** Size with a localized decimal separator, e.g. "4,4 GB". */
export function formatBytes(bytes: number | null | undefined): string {
  if (bytes == null || !Number.isFinite(bytes) || bytes <= 0) return i18n.t('geodata.none')
  const i = Math.min(BYTE_UNITS.length - 1, Math.floor(Math.log(bytes) / Math.log(1024)))
  const value = bytes / 1024 ** i
  const formatted = new Intl.NumberFormat(locale(), { maximumFractionDigits: i === 0 ? 0 : 1 }).format(value)
  return `${formatted} ${BYTE_UNITS[i]}`
}

/** An explicit zero for measured sizes. Other callers use zero for an unknown estimate. */
export function formatKnownBytes(bytes: number): string {
  return bytes === 0 ? `0 ${BYTE_UNITS[0]}` : formatBytes(bytes)
}

/** Rounded duration for estimates: minutes, hours or days. */
export function formatApproxDuration(seconds: number | null | undefined): string {
  if (seconds == null || !Number.isFinite(seconds) || seconds < 0) return i18n.t('geodata.none')
  const minutes = Math.max(1, Math.round(seconds / 60))
  if (minutes < 90) return i18n.t('geodata.duration.minutes', { count: minutes })
  const hours = Math.round(seconds / 3600)
  if (hours < 48) return i18n.t('geodata.duration.hours', { count: hours })
  return i18n.t('geodata.duration.days', { count: Math.round(seconds / 86400) })
}

/** Date without time, e.g. "21.04.2026". */
export function formatDate(iso: string | null | undefined): string {
  if (!iso) return i18n.t('geodata.none')
  const d = new Date(iso)
  if (Number.isNaN(d.getTime())) return i18n.t('geodata.none')
  return new Intl.DateTimeFormat(locale(), { day: '2-digit', month: '2-digit', year: 'numeric' }).format(d)
}

/** Date and time, e.g. "Mo., 14.12., 04:00". */
export function formatDateTime(iso: string | null | undefined, now: Date = new Date()): string {
  if (!iso) return i18n.t('geodata.none')
  const d = new Date(iso)
  if (Number.isNaN(d.getTime())) return i18n.t('geodata.none')
  return new Intl.DateTimeFormat(locale(), {
    weekday: 'short',
    day: '2-digit',
    month: '2-digit',
    year: d.getFullYear() !== now.getFullYear() ? 'numeric' : undefined,
    hour: '2-digit',
    minute: '2-digit',
  }).format(d)
}

const DAY_MS = 86_400_000

// ── Days of planned changes ──────────────────────────────────────────────────

/** A time zone the browser knows, else undefined (the browser's own zone). */
function knownZone(timeZone: string | null | undefined): string | undefined {
  return timeZone && isValidTimeZone(timeZone) ? timeZone : undefined
}

/** Calendar day `YYYY-MM-DD` of `at` in `timeZone` (the browser's zone when absent or unknown). */
export function dayIn(at: Date, timeZone?: string | null): string {
  return zonedDate(at, knownZone(timeZone) ?? browserTimeZone())
}

/** The day `days` after `day` (`YYYY-MM-DD`). */
export function addDays(day: string, days: number): string {
  const [y, m, d] = day.split('-').map(Number)
  return new Date(Date.UTC(y, m - 1, d + days)).toISOString().slice(0, 10)
}

/** Earliest day a change can be planned for: tomorrow in the zone of the tasks. */
export function earliestPlanDay(now: Date = new Date(), timeZone?: string | null): string {
  return addDays(dayIn(now, timeZone), 1)
}

/** A calendar day as text, without the year when `withYear` is false (no zone shift). */
function formatCalendarDay(y: number, m: number, d: number, withYear: boolean): string {
  return new Intl.DateTimeFormat(locale(), {
    day: '2-digit',
    month: '2-digit',
    year: withYear ? 'numeric' : undefined,
    timeZone: 'UTC',
  }).format(new Date(Date.UTC(y, m - 1, d)))
}

/** A day `YYYY-MM-DD` as text, e.g. "15.07.2027". */
export function formatDay(day: string): string {
  const [y, m, d] = day.split('-').map(Number)
  if (![y, m, d].every(Number.isFinite)) return i18n.t('geodata.none')
  return formatCalendarDay(y, m, d, true)
}

/** Build of the offline map (`YYYYMMDD`) as a date; "–" when it is missing or malformed. */
export function formatBuild(build: string | null | undefined): string {
  if (!build || !/^\d{8}$/.test(build)) return i18n.t('geodata.none')
  return formatDay(`${build.slice(0, 4)}-${build.slice(4, 6)}-${build.slice(6, 8)}`)
}

/**
 * Day of a planned change in the zone of the tasks, short within the current
 * year ("15.07.") and with the year otherwise.
 */
export function formatPlannedDay(iso: string, timeZone?: string | null, now: Date = new Date()): string {
  const at = new Date(iso)
  if (Number.isNaN(at.getTime())) return i18n.t('geodata.none')
  const zone = knownZone(timeZone)
  const sameYear = dayIn(at, zone).slice(0, 4) === dayIn(now, zone).slice(0, 4)
  return new Intl.DateTimeFormat(locale(), {
    day: '2-digit',
    month: '2-digit',
    year: sameYear ? undefined : 'numeric',
    timeZone: zone,
  }).format(at)
}

/** What a planned change carries about its day. */
export interface PlannedChangeDay {
  run_at: string
  date?: string | null
  timezone?: string | null
}

/**
 * Day of a planned change as text: its planned `date`, else `run_at` in its
 * own zone or the zone of the tasks; short within the current year. When
 * no zone is known, the time is shown with the zone it is given in, so the
 * browser's zone never stands silently for the day.
 */
export function formatPlannedChangeDay(
  change: PlannedChangeDay,
  tasksZone?: string | null,
  now: Date = new Date(),
): string {
  const zone = knownZone(change.timezone) ?? knownZone(tasksZone)
  if (change.date && /^\d{4}-\d{2}-\d{2}$/.test(change.date)) {
    const [y, m, d] = change.date.split('-').map(Number)
    return formatCalendarDay(y, m, d, String(y) !== dayIn(now, zone).slice(0, 4))
  }
  if (zone) return formatPlannedDay(change.run_at, zone, now)
  const at = new Date(change.run_at)
  if (Number.isNaN(at.getTime())) return i18n.t('geodata.none')
  return new Intl.DateTimeFormat(locale(), {
    day: '2-digit',
    month: '2-digit',
    year: 'numeric',
    hour: '2-digit',
    minute: '2-digit',
    timeZoneName: 'short',
  }).format(at)
}

/** Planned changes in the order they run (by instant, not by the text of `run_at`). */
export function sortPlannedChanges<T extends { run_at: string }>(changes: readonly T[]): T[] {
  const at = (c: T) => {
    const t = Date.parse(c.run_at)
    return Number.isNaN(t) ? Number.POSITIVE_INFINITY : t
  }
  return [...changes].sort((a, b) => at(a) - at(b))
}

/** Data older than this many days can no longer be patched and gets the age hint. */
export const SOURCE_AGE_HINT_DAYS = 90

/** Whole days between `iso` and `now`; null for a missing or invalid time. */
export function ageInDays(iso: string | null | undefined, now: Date = new Date()): number | null {
  if (!iso) return null
  const t = Date.parse(iso)
  if (Number.isNaN(t)) return null
  return Math.floor((now.getTime() - t) / DAY_MS)
}

/** Age as text: days below two months, else months. */
export function formatAge(days: number): string {
  if (days < 60) return i18n.t('geodata.age.days', { count: days })
  return i18n.t('geodata.age.months', { count: Math.floor(days / 30) })
}

// ── Region and area names ────────────────────────────────────────────────────

/**
 * Catalogue ids named by `geodata.regions.<id>`: continents, the two top-level
 * countries, collections, territories, entries with several ISO codes, and
 * selected subdivisions and ids kept for renamed upstream entries. Other entries with exactly one
 * ISO code are named by the browser's region names, the rest by their
 * upstream name.
 */
export const REGION_NAME_KEY_IDS: readonly string[] = [
  // continents and top-level countries
  'africa',
  'antarctica',
  'asia',
  'australia-oceania',
  'central-america',
  'europe',
  'north-america',
  'russia',
  'south-america',
  // collections (including those no longer available upstream)
  'alps',
  'britain-and-ireland',
  'central-asia',
  'dach',
  'east-africa',
  'great-britain',
  'north-africa',
  'southeast-asia',
  'us-midwest',
  'us-northeast',
  'us-pacific',
  'us-south',
  'us-west',
  // territories
  'american-oceania',
  'azores',
  'canary-islands',
  'comores',
  'guernsey-jersey',
  'ile-de-clipperton',
  'isle-of-man',
  'kosovo',
  // several ISO codes
  'gcc-states',
  'haiti-and-domrep',
  'israel-and-palestine',
  'malaysia-singapore-brunei',
  'senegal-and-gambia',
  // ids kept for renamed or re-scoped upstream entries
  'ireland',
  'north-macedonia',
  'south-africa',
  // subdivisions with localized names or alternative upstream spellings
  'nord-norge',
  'ostlandet',
  'sorlandet',
  'vestlandet',
  'trondelag',
  'svalbard-janmayen',
  'alsace',
  'andalucia',
  'aquitaine',
  'aragon',
  'asturias',
  'bayern',
  'bourgogne',
  'brandenburg',
  'bretagne',
  'cataluna',
  'champagne-ardenne',
  'corse',
  'england',
  'franche-comte',
  'ile-de-france',
  'islas-baleares',
  'lorraine',
  'midi-pyrenees',
  'niedersachsen',
  'nordrhein-westfalen',
  'pais-vasco',
  'praha',
  'provence-alpes-cote-d-azur',
  'reunion',
  'rheinland-pfalz',
  'rhone-alpes',
  'sachsen',
  'sachsen-anhalt',
  'scotland',
  'stredocesky',
  'thueringen',
  'wales',
  'beijing',
  'chubu',
  'chugoku',
  'inner-mongolia',
  'kansai',
  'kanto',
  'tohoku',
  'british-columbia',
  'quebec',
  'norcal',
  'socal',
  'us-california',
  'tasmania',
  'dolnoslaskie',
  'kujawsko-pomorskie',
  'lodzkie',
  'lubelskie',
  'lubuskie',
  'malopolskie',
  'mazowieckie',
  'opolskie',
  'podkarpackie',
  'podlaskie',
  'pomorskie',
  'slaskie',
  'swietokrzyskie',
  'warminsko-mazurskie',
  'wielkopolskie',
  'zachodniopomorskie',
]

const regionDisplayNames = new Map<string, Intl.DisplayNames | null>()

function displayNamesFor(loc: string): Intl.DisplayNames | null {
  let names = regionDisplayNames.get(loc)
  if (names === undefined) {
    try {
      names = new Intl.DisplayNames([loc], { type: 'region', fallback: 'none' })
    } catch {
      names = null
    }
    regionDisplayNames.set(loc, names)
  }
  return names
}

/** What names a catalogue entry: its id, ISO codes, upstream name and server label. */
export interface RegionNameInput {
  id: string
  iso?: readonly string[] | null
  name?: string | null
  label?: string | null
}

/**
 * Name of a catalogue entry in the UI language: the `geodata.regions.<id>`
 * text, else the region name of its single ISO code, else the upstream name,
 * else the server label.
 */
export function regionName(r: RegionNameInput): string {
  const key = `geodata.regions.${r.id}`
  if (i18n.exists(key)) return i18n.t(key)
  if (r.iso?.length === 1) {
    const name = displayNamesFor(locale())?.of(r.iso[0].toUpperCase())
    if (name) return name
  }
  // Older catalogues and saved default labels can still contain line breaks.
  return (r.name || r.label || r.id)
    .replace(/<br\s*\/?>/gi, ' ')
    .replace(/\s+/g, ' ')
    .trim()
}

/**
 * Name of an area: a catalogue area whose label is the catalogue default
 * shows the catalogue name in the UI language; a label an admin changed and
 * the label of a rectangle are shown as they are. `entry` supplies the ISO
 * codes and the upstream name when the area itself does not report them.
 */
export function areaName(area: GeoAreaNaming, entry?: Pick<RegionNameInput, 'iso' | 'name'> | null): string {
  if (area.kind !== 'catalog' || !area.region_id || area.label_default === false) return area.label
  return regionName({
    id: area.region_id,
    iso: area.iso && area.iso.length > 0 ? area.iso : entry?.iso,
    name: entry?.name,
    label: area.label,
  })
}

// ── Features, steps, volumes, categories ─────────────────────────────────────

export function featureLabel(feature: GeoFeature | string): string {
  return textOr(`geodata.features.${feature}.label`, feature)
}

/** Short label for the Funktionen column. */
export function featureShortLabel(feature: GeoFeature | string): string {
  return textOr(`geodata.features.${feature}.short`, feature)
}

/**
 * Help of a feature. With the segment mode `build`, BRouter routing says
 * that its segments are built here from the area's map data.
 */
export function featureHelp(feature: GeoFeature | string, brouterMode?: GeoBRouterMode): string | null {
  const buildKey = `geodata.features.${feature}.helpBuild`
  if (brouterMode === 'build' && i18n.exists(buildKey)) return i18n.t(buildKey)
  const key = `geodata.features.${feature}.help`
  return i18n.exists(key) ? i18n.t(key) : null
}

/** What a planned change does; the fields as the area view and the notifications carry them. */
export interface PlannedChangeContent {
  add_features?: readonly string[] | null
  remove_features?: readonly string[] | null
  auto_update?: boolean | null
  offline_detail?: number | null
  delete?: boolean | null
}

/** Features as a readable list, e.g. "Kartendaten und Höhendaten". */
export function featureList(features: readonly string[] | null | undefined): string {
  const fs = (features ?? []).filter(f => typeof f === 'string')
  return new Intl.ListFormat(locale(), { style: 'long', type: 'conjunction' }).format(fs.map(featureLabel))
}

/**
 * A planned change as text, e.g. "Höhendaten hinzufügen und Routenplanung
 * (BRouter) entfernen"; empty when it changes nothing.
 */
export function plannedChangeText(change: PlannedChangeContent): string {
  if (change.delete) return i18n.t('geodata.planned.change.delete')
  const parts: string[] = []
  const add = Array.isArray(change.add_features) ? change.add_features : []
  const remove = Array.isArray(change.remove_features) ? change.remove_features : []
  if (add.length > 0) parts.push(i18n.t('geodata.planned.change.add', { features: featureList(add) }))
  if (remove.length > 0) parts.push(i18n.t('geodata.planned.change.remove', { features: featureList(remove) }))
  if (change.auto_update === true) parts.push(i18n.t('geodata.planned.change.autoUpdateOn'))
  if (change.auto_update === false) parts.push(i18n.t('geodata.planned.change.autoUpdateOff'))
  if (typeof change.offline_detail === 'number') {
    parts.push(i18n.t('geodata.planned.change.offlineDetail', { zoom: change.offline_detail }))
  }
  return new Intl.ListFormat(locale(), { style: 'long', type: 'conjunction' }).format(parts)
}

/** Notification keys of a planned change that ran, was skipped or was refused. */
export const PLANNED_CHANGE_NOTIFICATIONS = {
  applied: 'notifications.geodata.plannedChangeApplied',
  skipped: 'notifications.geodata.plannedChangeSkipped',
  failed: 'notifications.geodata.plannedChangeFailed',
} as const

const PLANNED_CHANGE_KEYS: ReadonlySet<string> = new Set(Object.values(PLANNED_CHANGE_NOTIFICATIONS))

/**
 * Name of the area a stored message names, from its params `{label, kind,
 * region_id, label_default?, iso?}`: a catalogue area in the UI language,
 * as the Daten tab shows it (areaName); the stored label otherwise.
 */
export function messageAreaName(params: Record<string, unknown>): string {
  const label = typeof params.label === 'string' ? params.label : ''
  if (params.kind !== 'catalog' || typeof params.region_id !== 'string' || params.region_id === '') return label
  const iso = Array.isArray(params.iso) ? params.iso.filter((x): x is string => typeof x === 'string') : null
  return areaName({
    kind: 'catalog',
    label,
    region_id: params.region_id,
    label_default: typeof params.label_default === 'boolean' ? params.label_default : null,
    iso,
  })
}

/**
 * Why the server refused a change of an area, from the error code and the
 * feature it names (`feature`, `requires`): the text of the geodata API
 * error, naming the features where it can.
 */
export function geodataErrorCodeText(
  code: string | null | undefined,
  details?: Record<string, unknown> | null,
): string {
  const feature = typeof details?.feature === 'string' && details.feature !== '' ? details.feature : null
  const requires = typeof details?.requires === 'string' && details.requires !== '' ? details.requires : null
  if (code === 'requirement_missing' && feature && requires) {
    // E.g. BRouter routing that needs map data while segments are built here.
    return i18n.t('geodata.apiErrors.requirement_missingNamed', {
      feature: featureLabel(feature),
      requires: featureLabel(requires),
    })
  }
  if (code === 'feature_not_offered' && feature) {
    return i18n.t('geodata.apiErrors.feature_not_offeredNamed', { feature: featureLabel(feature) })
  }
  switch (code) {
    case 'offline_detail_invalid':
      return i18n.t('geodata.apiErrors.offline_detail_invalid', {
        min: num(details?.min) ?? 7,
        max: num(details?.max) ?? 15,
      })
    case 'offline_unavailable':
      return i18n.t('geodata.apiErrors.offline_unavailable', { reason: offlineUnavailableText(details?.reason) })
    case 'offline_upstream_unavailable':
      return i18n.t('geodata.apiErrors.offline_upstream_unavailable', {
        reason: offlineUpstreamReasonText(details?.reason),
      })
    case 'offline_schema_mismatch':
      return i18n.t('geodata.apiErrors.offline_schema_mismatch', {
        schema: typeof details?.schema === 'string' ? details.schema : '?',
        supported: num(details?.supported_major) ?? '?',
      })
    default:
      break
  }
  if (code && i18n.exists(`geodata.apiErrors.${code}`)) return i18n.t(`geodata.apiErrors.${code}`)
  return i18n.t('geodata.apiErrors.unexpected')
}

/**
 * Why the server refused a planned change of an area (`reason`, an API
 * error code, with `feature` and `requires`); a code this version does not
 * know gets a text of its own instead of a general "try again".
 */
export function plannedChangeRefusalText(params: Record<string, unknown>): string {
  const code = typeof params.reason === 'string' ? params.reason : null
  const known =
    code !== null && (i18n.exists(`geodata.apiErrors.${code}`) || i18n.exists(`geodata.apiErrors.${code}Named`))
  return known ? geodataErrorCodeText(code, params) : i18n.t('geodata.errors.plannedChangeRefusedUnknown')
}

/**
 * Title and body of a planned-change notification from its params
 * `{label, area_id, kind, region_id, add_features, remove_features,
 * auto_update, offline_detail, delete}` plus `run_requested` (applied), `reason` (skipped:
 * a skip reason; failed: an API error code with `feature`, `requires`);
 * null for other keys. An applied change carries the effective change.
 */
export function plannedChangeNotification(
  key: string,
  params: Record<string, unknown>,
): { title: string; body: string } | null {
  if (!PLANNED_CHANGE_KEYS.has(key)) return null
  const strings = (v: unknown) => (Array.isArray(v) ? v.filter((x): x is string => typeof x === 'string') : [])
  const change = plannedChangeText({
    add_features: strings(params.add_features),
    remove_features: strings(params.remove_features),
    auto_update: typeof params.auto_update === 'boolean' ? params.auto_update : null,
    offline_detail: typeof params.offline_detail === 'number' ? params.offline_detail : null,
    delete: params.delete === true,
  })
  const title = i18n.t(`${key}.title`, { label: messageAreaName(params) })
  if (key === PLANNED_CHANGE_NOTIFICATIONS.applied) {
    if (!change) return { title, body: i18n.t(`${key}.bodyUnchanged`) }
    return {
      title,
      body: i18n.t(params.run_requested === true ? `${key}.bodyRunRequested` : `${key}.body`, { change }),
    }
  }
  let reason: string
  if (key === PLANNED_CHANGE_NOTIFICATIONS.failed) {
    reason = plannedChangeRefusalText(params)
  } else {
    const reasonKey = `${key}.reasons.${typeof params.reason === 'string' ? params.reason : 'unknown'}`
    reason = i18n.exists(reasonKey) ? i18n.t(reasonKey) : i18n.t(`${key}.reasons.unknown`)
  }
  return { title, body: change ? i18n.t(`${key}.body`, { reason, change }) : reason }
}

/**
 * Text of the removal confirmation of `area`: what is deleted, which map
 * file is freed or kept for another area, and that grids stay; one
 * paragraph each.
 */
export function areaDeleteMessage(area: GeoArea, areas: readonly GeoArea[]): string[] {
  const parts = [i18n.t('geodata.delete.message')]
  for (const src of area.sources) {
    const user = areas.find(a => a.id !== area.id && a.sources.some(s => s.id === src.id))
    if (user) parts.push(i18n.t('geodata.delete.sourceShared', { label: areaName(user) }))
    else if (src.state === 'present' && src.size_bytes) {
      parts.push(i18n.t('geodata.delete.sourceFreed', { size: formatBytes(src.size_bytes) }))
    }
  }
  parts.push(i18n.t('geodata.delete.gridsKept'))
  return parts
}

export function stepLabel(step: string | null | undefined): string {
  if (!step) return i18n.t('geodata.steps.unknown')
  return textOr(`geodata.steps.${step}`, step)
}

/** Step line of a plan, with its cell count where the step has one. */
export function planStepLabel(step: string, cells?: number | null): string {
  const key = `geodata.planSteps.${step}`
  const options = { count: cells ?? 0 }
  if (!i18n.exists(key, options)) return stepLabel(step)
  return i18n.t(key, options)
}

/** The offline line of an area: cells, local cells, download and the build they come from. */
export function offlinePlanText(o: GeoPlanOffline): string {
  if (o.max_zoom === 0) return i18n.t('geodata.plan.offlineRemoved', { count: o.cells })
  const parts = [i18n.t('geodata.plan.offlineCells', { count: o.cells })]
  if (o.local_cells > 0) parts.push(i18n.t('geodata.plan.offlineLocal', { count: o.local_cells }))
  if (o.download_bytes > 0) {
    parts.push(i18n.t('geodata.plan.download', { size: formatBytes(o.download_bytes) }))
    if (o.overview_download_bytes && o.overview_download_bytes > 0) {
      parts.push(i18n.t('geodata.plan.offlineOverview', { size: formatBytes(o.overview_download_bytes) }))
    }
  } else if (o.by_zoom != null) {
    parts.push(i18n.t('geodata.plan.offlineNoDownload'))
  }
  if (o.build) parts.push(i18n.t('geodata.plan.offlineBuild', { date: formatBuild(o.build) }))
  return i18n.t('geodata.plan.offlineLine', { parts: parts.join(' · ') })
}

export function volumeLabel(volume: string): string {
  return textOr(`geodata.volumes.${volume}`, volume)
}

/** Volume names of one file system as a readable list. */
export function volumeList(volumes: readonly string[]): string {
  return new Intl.ListFormat(locale(), { style: 'long', type: 'conjunction' }).format(volumes.map(volumeLabel))
}

export function categoryLabel(id: string): string {
  return textOr(`geodata.categories.${id}`, id)
}

/** Import categories of this version, used until an area reports `categories_all`. */
export const FALLBACK_CATEGORY_IDS: readonly string[] = [
  'summits',
  'passes',
  'settlements',
  'gastronomy',
  'accommodation',
  'infrastructure',
  'transport',
  'viewpoints',
  'shops',
  'sport',
  'camping',
  'information',
  'landmarks',
  'religion',
  'ways',
  'waterways',
  'forests',
  'glaciers',
  'wetlands',
  'boundaries',
  'pistes',
  'lifts',
  'ferries',
  'climbing',
  'routes',
  'landuse',
  'railways',
  'wind_turbines',
]

export type CategoryGroup = 'pois' | 'ways' | 'areas'

const CATEGORY_GROUP: Record<string, CategoryGroup> = {
  ways: 'ways',
  lifts: 'ways',
  pistes: 'ways',
  climbing: 'ways',
  ferries: 'ways',
  routes: 'ways',
  railways: 'ways',
  waterways: 'areas',
  forests: 'areas',
  glaciers: 'areas',
  wetlands: 'areas',
  boundaries: 'areas',
  landuse: 'areas',
}

export function categoryGroup(id: string): CategoryGroup {
  return CATEGORY_GROUP[id] ?? 'pois'
}

/**
 * What reads which categories: a deselected category leaves these uses
 * without some of their data. Mirrors the server's mapping table.
 */
export const CATEGORY_USES: readonly { use: string; feature?: GeoFeature; categories: readonly string[] }[] = [
  { use: 'routing_badrouter', feature: 'routing_badrouter', categories: ['ways', 'routes'] },
  {
    use: 'coverage',
    feature: 'coverage',
    categories: [
      'ways',
      'waterways',
      'forests',
      'landuse',
      'boundaries',
      'settlements',
      'railways',
      'transport',
      'sport',
      'wind_turbines',
    ],
  },
  { use: 'summit_collection', categories: ['summits', 'passes'] },
]

export interface CategoryImpact {
  use: string
  missing: string[]
}

/** Uses whose categories are not all in `selected` (feature uses only when the feature is chosen). */
export function categoryImpacts(
  selected: readonly string[],
  features: readonly GeoFeature[],
  all: readonly string[],
): CategoryImpact[] {
  const out: CategoryImpact[] = []
  for (const u of CATEGORY_USES) {
    if (u.feature && !features.includes(u.feature)) continue
    const missing = all.filter(c => u.categories.includes(c) && !selected.includes(c))
    if (missing.length > 0) out.push({ use: u.use, missing })
  }
  return out
}

export function categoryUseLabel(use: string): string {
  return textOr(`geodata.categoryUses.${use}`, use)
}

// ── Errors and warnings ──────────────────────────────────────────────────────

function num(v: unknown): number | null {
  return typeof v === 'number' && Number.isFinite(v) ? v : null
}

function offlineReasonText(group: 'unavailableReasons' | 'upstreamReasons', reason: unknown): string {
  const base = `geodata.offline.${group}`
  return textOr(`${base}.${typeof reason === 'string' ? reason : ''}`, i18n.t(`${base}.unknown`))
}

/** Why no worker builds the offline map (`no_worker`, `store_unwritable`). */
export function offlineUnavailableText(reason: unknown): string {
  return offlineReasonText('unavailableReasons', reason)
}

/** Why the source of the offline map tiles gave no figures. */
export function offlineUpstreamReasonText(reason: unknown): string {
  return offlineReasonText('upstreamReasons', reason)
}

/**
 * Readable text of the error of an offline map cell (`overview` or `6/x/y`);
 * the code decides, its params add figures where the cell recorded them.
 */
export function offlineCellErrorText(err: Pick<GeoErrorInfo, 'code' | 'params' | 'message'>): string {
  const params = err.params ?? {}
  const base = `geodata.offline.cellErrors.${err.code}`
  switch (err.code) {
    case 'insufficient_disk': {
      const bytes = num(params.bytes)
      return bytes != null && bytes > 0 ? i18n.t(base, { size: formatBytes(bytes) }) : i18n.t(`${base}NoAmount`)
    }
    case 'disk_low': {
      const free = num(params.free_bytes)
      return free != null ? i18n.t(base, { free: formatBytes(free) }) : i18n.t(`${base}NoAmount`)
    }
    case 'timeout': {
      const seconds = num(params.limit_seconds)
      return seconds != null && seconds > 0
        ? i18n.t(base, { duration: formatApproxDuration(seconds) })
        : i18n.t(`${base}NoLimit`)
    }
    case 'schema_mismatch': {
      const version = typeof params.version === 'string' ? params.version : null
      const supported = num(params.supported)
      return version && supported != null ? i18n.t(base, { version, supported }) : i18n.t(`${base}NoDetail`)
    }
    default:
      break
  }
  if (i18n.exists(base)) return i18n.t(base)
  if (err.message) return i18n.t('geodata.errors.withMessage', { message: err.message })
  return i18n.t('geodata.errors.unknown', { code: err.code })
}

/** Missing space per file system from `insufficient_disk` params, as text. */
export function missingSpaceText(params: Record<string, unknown> | null | undefined): string | null {
  const missing = params?.missing
  if (!Array.isArray(missing) || missing.length === 0) return null
  const parts = missing
    .map(m => {
      const entry = m as { volumes?: unknown; bytes?: unknown }
      const bytes = num(entry.bytes)
      const volumes = Array.isArray(entry.volumes) ? (entry.volumes as string[]) : []
      if (bytes == null) return null
      return volumes.length > 0
        ? i18n.t('geodata.space.missingOn', { amount: formatBytes(bytes), volumes: volumeList(volumes) })
        : formatBytes(bytes)
    })
    .filter((p): p is string => p !== null)
  return parts.length > 0 ? parts.join('; ') : null
}

/** Error codes whose text names the step; without a known step they use the `…NoStep` text. */
const STEP_TEXT_CODES = new Set<string>([
  GEO_ERROR_CODES.interrupted,
  GEO_ERROR_CODES.cancelled,
  'step_failed',
  'step_unavailable',
])

/** Readable text of an area's last error. */
export function areaErrorText(err: GeoErrorInfo): string {
  const params = err.params ?? {}
  const key = `geodata.errors.${err.code.replace(/\./g, '_')}`
  if (!err.step && STEP_TEXT_CODES.has(err.code) && i18n.exists(`${key}NoStep`)) {
    return i18n.t(`${key}NoStep`)
  }
  const step = stepLabel(err.step)
  switch (err.code) {
    case GEO_ERROR_CODES.timeout: {
      const seconds = num(params.limit_seconds)
      return seconds != null && seconds > 0
        ? i18n.t('geodata.errors.timeout', { duration: formatApproxDuration(seconds) })
        : i18n.t('geodata.errors.timeoutNoLimit')
    }
    case GEO_ERROR_CODES.diskLow: {
      const free = num(params.free_bytes)
      return free != null
        ? i18n.t('geodata.errors.disk_low', { free: formatBytes(free) })
        : i18n.t('geodata.errors.disk_lowNoAmount')
    }
    case GEO_ERROR_CODES.insufficientDisk: {
      const missing = missingSpaceText(params)
      return missing
        ? i18n.t('geodata.errors.insufficient_disk', { missing })
        : i18n.t('geodata.errors.insufficient_diskNoAmount')
    }
    case 'cells_failed': {
      const failed = num(params.failed)
      if (failed != null) return i18n.t('geodata.errors.cells_failed', { count: failed })
      break
    }
    case 'segment_format_mismatch': {
      const failed = num(params.failed)
      if (failed != null) {
        if (params.mixed_versions === true)
          return i18n.t('geodata.errors.segment_format_mismatch_mixed', { count: failed })
        return i18n.t('geodata.errors.segment_format_mismatch', { count: failed, got: params.got, want: params.want })
      }
      break
    }
    default:
      break
  }
  if (i18n.exists(key)) {
    const volume = typeof params.volume === 'string' ? volumeLabel(params.volume) : undefined
    return i18n.t(key, { ...params, step, ...(volume ? { volume } : {}) })
  }
  if (err.message) return i18n.t('geodata.errors.withMessage', { message: err.message })
  return i18n.t('geodata.errors.unknown', { code: err.code })
}

/** Download size named by a `source_too_old` error, else the area's known source sizes. */
export function redownloadBytes(area: GeoArea): number | null {
  const fromError = num(area.last_error?.params?.download_bytes)
  if (fromError != null) return fromError
  const sizes = area.sources.map(s => s.size_bytes).filter((b): b is number => b != null && b > 0)
  return sizes.length > 0 ? sizes.reduce((a, b) => a + b, 0) : null
}

/** Labels of the area ids in `value` as a readable list; empty when there are none. */
function areaList(value: unknown, areaLabel: (id: string) => string): string {
  if (!Array.isArray(value)) return ''
  const labels = value.filter((v): v is string => typeof v === 'string').map(areaLabel)
  return new Intl.ListFormat(locale(), { style: 'long', type: 'conjunction' }).format(labels)
}

/** Country name of an ISO 3166-1 alpha-2 code in the UI language; the code itself when unknown. */
export function countryName(code: string): string {
  return displayNamesFor(locale())?.of(code.toUpperCase()) ?? code
}

/** Readable text of a plan warning. */
export function planWarningText(w: GeoPlanWarning, areaLabel: (id: string) => string): string {
  const params = w.params ?? {}
  const id = typeof params.area === 'string' ? params.area : null
  const area = id ? areaLabel(id) : ''
  const source = typeof params.source === 'string' ? areaLabel(params.source) : ''
  switch (w.code) {
    case 'approximate_border':
      return i18n.t('geodata.planWarnings.approximate_border', {
        a: typeof params.a === 'string' ? countryName(params.a) : '',
        b: typeof params.b === 'string' ? countryName(params.b) : '',
      })
    case 'source_gone':
      return i18n.t('geodata.planWarnings.source_gone', { area, source })
    case 'source_missing':
      return source
        ? i18n.t('geodata.planWarnings.source_missing', { area, source })
        : i18n.t('geodata.planWarnings.source_missingNoSource', { area })
    case 'long_run':
      return i18n.t('geodata.planWarnings.long_run', {
        area,
        duration: formatApproxDuration(num(params.seconds)),
      })
    case 'redownload_needed':
      return i18n.t('geodata.planWarnings.redownload_needed', {
        area,
        size:
          (num(params.download_bytes) ?? 0) > 0
            ? formatBytes(num(params.download_bytes))
            : i18n.t('geodata.plan.sourceSizeUnknown'),
      })
    case 'source_shared':
    case 'shared_cells':
      return i18n.t(`geodata.planWarnings.${w.code}`, { area, areas: areaList(params.areas, areaLabel) })
    case 'size_unknown':
      return i18n.t(
        params.replacement ? 'geodata.planWarnings.replacementUnknown' : 'geodata.planWarnings.size_unknown',
        { source },
      )
    case 'offline_upstream_unavailable':
      return i18n.t('geodata.planWarnings.offline_upstream_unavailable', {
        area,
        reason: offlineUpstreamReasonText(params.reason),
      })
    case 'offline_schema_mismatch':
      return i18n.t('geodata.planWarnings.offline_schema_mismatch', {
        area,
        schema: typeof params.schema === 'string' ? params.schema : '?',
        supported: num(params.supported_major) ?? '?',
      })
    case 'offline_legacy_archive':
      return i18n.t('geodata.planWarnings.offline_legacy_archive', {
        area,
        path: typeof params.path === 'string' ? params.path : '',
        size: formatBytes(num(params.bytes)),
        date: formatDate(typeof params.modified_at === 'string' ? params.modified_at : null),
      })
    case 'offline_unavailable':
      return i18n.t('geodata.planWarnings.offline_unavailable', { area, reason: offlineUnavailableText(params.reason) })
    case 'offline_seams': {
      const dates = Array.isArray(params.neighbour_dates)
        ? params.neighbour_dates.filter((d): d is string => typeof d === 'string').map(formatBuild)
        : []
      return i18n.t('geodata.planWarnings.offline_seams', {
        area,
        old: new Intl.ListFormat(locale(), { style: 'long', type: 'conjunction' }).format(dates),
      })
    }
    // `area` is the new rectangle (`new-<n>`), `inside` the area it lies in.
    case 'inside_area':
      return i18n.t('geodata.planWarnings.inside_area', {
        inside: typeof params.inside === 'string' ? areaLabel(params.inside) : '',
      })
    default: {
      const key = `geodata.planWarnings.${w.code}`
      return i18n.exists(key) ? i18n.t(key, { area }) : i18n.t('geodata.planWarnings.unknown', { code: w.code })
    }
  }
}

/**
 * Plan warnings that need a decision before the change starts; the others
 * are informational and never open a confirmation on their own.
 */
export const DECISION_PLAN_WARNINGS: ReadonlySet<string> = new Set([
  'redownload_needed',
  'long_run',
  'source_shared',
  'categories_unknown',
])

/** Localized text for an error of the geodata admin API (details `{feature, requires}` name the features). */
export function geodataApiErrorText(err: unknown): string {
  return geodataErrorCodeText(geodataApiErrorCode(err), geodataApiErrorDetails(err))
}

/**
 * Why discarding a planned change failed. A 404 means the change is gone (it
 * ran or was discarded), not the area: older servers answer it with the
 * general `not_found`.
 */
export function discardPlannedChangeErrorText(err: unknown): string {
  if (geodataApiStatus(err) === 404) return i18n.t('geodata.apiErrors.planned_change_not_found')
  return geodataApiErrorText(err)
}

/**
 * Localized reason why the server refused a row action: a text of its own
 * for the action where the generic one would mislead, else the generic text.
 */
export function areaActionErrorText(action: string, err: unknown): string {
  const code = geodataApiErrorCode(err)
  const key = code ? `geodata.actionErrors.${action}.${code}` : ''
  if (key && i18n.exists(key)) return i18n.t(key)
  return geodataApiErrorText(err)
}

/**
 * Localized reason of a failed expert action: the job message code of the
 * response (e.g. a job of this type already runs), a geodata API code, or
 * the server's diagnostic message.
 */
export function expertActionErrorText(err: unknown): string {
  if (err instanceof ApiError) {
    const json = err.json ?? {}
    const messageCode = json.message_code
    if (typeof messageCode === 'string' && i18n.exists(messageCode)) {
      const params = json.params && typeof json.params === 'object' ? (json.params as Record<string, unknown>) : {}
      return i18n.t(messageCode, params)
    }
    const code = geodataApiErrorCode(err)
    if (code && i18n.exists(`geodata.apiErrors.${code}`)) return i18n.t(`geodata.apiErrors.${code}`)
    const message = typeof json.message === 'string' ? json.message : typeof json.error === 'string' ? json.error : null
    if (message) return i18n.t('geodata.errors.withMessage', { message })
  }
  return i18n.t('geodata.apiErrors.unexpected')
}
