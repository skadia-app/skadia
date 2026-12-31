import type { CreateGpxRouteRequest, PlannedRoute, RouteWaypoint } from '@/api/routes'
import { GPX_NAME_LIMIT, gpxLabel, type GpxLine } from '@/lib/gpx/preview'
import { isSelectableSportTuple, normalizeSportTuple, OPEN_SPORT_TYPE, routeSportOptions } from '@/lib/sportTaxonomy'
import { originalLeg } from './gpxOriginal'
import { gpxPath, type GpxPathError } from './gpxPath'
import { profileNameForRoute } from './profileNames'
import { newUuid } from '@/lib/uuid'

export type GpxMetadata = Pick<
  PlannedRoute,
  'name' | 'sport_type' | 'sub_type' | 'is_electric' | 'is_indoor' | 'is_virtual' | 'is_commute'
>
export type GpxRoute = CreateGpxRouteRequest['route']
type MetadataError = 'name' | 'sport'

/** Only the local taxonomy can suggest a sport. The caller supplies the localized fallback name. */
export function suggestGpxMetadata(line: GpxLine, metadataName: string, fallback: (source: number) => string) {
  const name = gpxLabel(
    line.name.trim() || metadataName.trim() || fallback(line.source),
    line.parts > 1 ? ` (${line.part})` : '',
  )
  const { sportType, subType, modifiers } = normalizeSportTuple(line.type.toLowerCase())
  const offered = routeSportOptions().some(
    option => option.sportType === sportType && (option.subType ?? '') === subType,
  )
  if (!offered || !isSelectableSportTuple(sportType, subType)) {
    return { name, sport_type: OPEN_SPORT_TYPE, sub_type: '', is_electric: false }
  }
  return { name, sport_type: sportType, sub_type: subType, is_electric: modifiers.isElectric ?? false }
}

export function gpxMetadataError(values: GpxMetadata): MetadataError | null {
  const name = values.name.trim()
  if (!name || Array.from(name).length > GPX_NAME_LIMIT) return 'name'
  return isSelectableSportTuple(values.sport_type, values.sub_type) ? null : 'sport'
}

export function confirmedGpxMetadata(values: GpxMetadata) {
  const { sportType, subType, modifiers } = normalizeSportTuple(
    values.sport_type.toLowerCase(),
    values.sub_type?.toLowerCase(),
  )
  const sport = { sport_type: sportType, sub_type: subType || null }
  return {
    name: values.name.trim(),
    ...sport,
    is_electric: values.is_electric ?? modifiers.isElectric ?? false,
    is_indoor: values.is_indoor ?? modifiers.isIndoor ?? false,
    is_virtual: values.is_virtual ?? modifiers.isVirtual ?? false,
    is_commute: values.is_commute ?? modifiers.isCommute ?? false,
    profile: profileNameForRoute({ ...sport, profile: '' }),
  }
}

// A preview line is immutable. Keep its two IDs across redraws, metadata changes and copy confirmation.
const originals = new WeakMap<GpxLine, ReturnType<typeof gpxPath>>()

function originalPath(line: GpxLine) {
  const previous = originals.get(line)
  if (previous) return previous
  const coordinates = line.coordinates.map(point => [...point])
  if (coordinates.length < 2) return { error: 'line' as const }
  const waypoint = (type: 'start' | 'end', [lng, lat]: number[]): RouteWaypoint => ({
    id: newUuid(),
    type,
    latlng: [lat, lng],
  })
  const from = waypoint('start', coordinates[0])
  const to = waypoint('end', coordinates.at(-1)!)
  const segment = originalLeg(
    from.id,
    to.id,
    coordinates,
    line.profile.map(p => ({ ...p })),
  )
  const result = gpxPath([from, to], [segment])
  originals.set(line, result)
  return result
}

/** Use route for creation and draft only with loadRouteDraft. Neither operation binds a saved version. */
export function buildGpxRoute(
  line: GpxLine,
  values: GpxMetadata,
): { error: MetadataError | GpxPathError } | { route: GpxRoute; draft: PlannedRoute } {
  const error = gpxMetadataError(values)
  if (error) return { error }
  const result = originalPath(line)
  if (!result.path) return { error: result.error }
  const route = { ...confirmedGpxMetadata(values), ...result.path }
  const draft: PlannedRoute = {
    ...route,
    id: '',
    created_at: '',
    updated_at: '',
    photos: [],
    tags: [],
    time_override: false,
    auto_tag: false,
  }
  return { route, draft }
}
