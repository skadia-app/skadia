import type { PlannedRoute, RoutePatch } from '@/api/routes'
import { OPEN_SPORT_TYPE } from '@/lib/sportTaxonomy'
import { canonicalUuid } from '@/lib/uuid'
import { combinedCoordinates, segmentTotals, segmentsInWaypointOrder } from './geometry'
import { hasGpxOriginals, originalsPreserved, usesGpxPath } from './gpxOriginal'
import { gpxPath, type GpxPathError } from './gpxPath'
import { confirmedGpxMetadata, gpxMetadataError, type GpxMetadata, type GpxRoute } from './gpxRoute'
import { isGpxOriginal, routeElevationProfile } from './legElevations'
import { hasUnresolvedLine } from './legWork'
import { plannerProfile, type RoutePlannerState } from './state'
import { pathBanSettings } from './pathBans'
import { serializeRouteStats } from './stats'

function plannerFields(state: RoutePlannerState) {
  const { routing_profile: raw, ...fields } = state.lineProfile ?? plannerProfile(state)
  const routing_profile = pathBanSettings(state, fields.profile, raw)
  const stats = state.routeStats && serializeRouteStats(state.routeStats)
  return {
    ...fields,
    enrichment:
      stats || routing_profile !== undefined
        ? { enrichment_version: 1, ...stats, ...(routing_profile !== undefined && { routing_profile }) }
        : null,
  }
}

function plannerSport(state: RoutePlannerState) {
  return {
    // The server refuses an open sport once the route has got one elsewhere, instead of reporting the conflict.
    ...(state.sportType !== OPEN_SPORT_TYPE && { sport_type: state.sportType, sub_type: state.subType }),
    is_electric: state.isElectric,
    is_indoor: state.isIndoor,
    is_virtual: state.isVirtual,
    is_commute: state.isCommute,
  }
}

function plannerGpxPath(state: RoutePlannerState) {
  // Dismissing a failed calculation does not make the old line current.
  if (hasUnresolvedLine(state)) {
    return { error: 'incomplete' as const }
  }
  return gpxPath(state.waypoints, state.segments)
}

export type GpxSaveMetadata = GpxMetadata &
  Partial<Pick<PlannedRoute, 'description' | 'difficulty' | 'estimated_time_min' | 'time_override' | 'auto_tag'>> & {
    tag_ids?: string[]
  }

/** Build the first save without issuing a request, binding a version or accepting replacement. */
export function prepareGpxRouteSave(state: RoutePlannerState, values: GpxSaveMetadata) {
  const error = gpxMetadataError(values)
  if (error) return { error }
  const result = plannerGpxPath(state)
  if (result.error) return { error: result.error }
  const { description, difficulty, estimated_time_min, time_override, auto_tag, tag_ids } = values
  const route: GpxRoute = {
    ...confirmedGpxMetadata({ ...plannerSport(state), ...values, sub_type: values.sub_type }),
    ...result.path,
    ...(state.segments.every(isGpxOriginal) ? {} : plannerFields(state)),
    description: description?.trim() || (description === undefined ? undefined : null),
    difficulty: difficulty?.trim() || (difficulty === undefined ? undefined : null),
    estimated_time_min,
    time_override,
    auto_tag,
  }
  if (
    !route.profile.trim() ||
    (estimated_time_min != null && (!Number.isSafeInteger(estimated_time_min) || estimated_time_min < 0))
  ) {
    return { error: 'metadata' as const }
  }
  return { route, tag_ids: tag_ids?.length ? [...new Set(tag_ids.map(canonicalUuid))].sort() : undefined }
}

export type GpxSaveBlockReason = GpxPathError | 'incomplete' | 'original'

/** Why a GPX route cannot be saved yet, or null when the geometry and original contract are valid. */
export function plannerGpxSaveError(state: RoutePlannerState): GpxSaveBlockReason | null {
  if (!usesGpxPath(state)) return null
  const result = plannerGpxPath(state)
  if (result.error) return result.error
  if (state.loadedRoute) {
    if (!state.loadedRoute.segments.some(isGpxOriginal)) return 'original'
    if (originalsPreserved(state.loadedRoute.segments, state.segments) === 'invalid') return 'original'
  }
  return null
}

export interface RoutePayloadOptions {
  replaceOriginal?: boolean
}

export function routePayload(state: RoutePlannerState, options?: RoutePayloadOptions): RoutePatch | null {
  if (state.gpxDraft) return null
  if (hasGpxOriginals(state)) return originalRoutePatch(state, options)
  const coordinates = combinedCoordinates(segmentsInWaypointOrder(state.segments, state.waypoints))
  if (coordinates.length < 2) return null
  const totals = segmentTotals(state.segments)
  return {
    ...plannerFields(state),
    ...plannerSport(state),
    waypoints: state.waypoints,
    segments: state.segments,
    geometry_geojson: JSON.stringify({ type: 'LineString', coordinates }),
    total_distance_m: totals.distance_m,
    total_elevation_gain: totals.elevation_gain,
    total_elevation_loss: totals.elevation_loss,
    elevation_profile: routeElevationProfile(state),
  }
}

function originalRoutePatch(state: RoutePlannerState, options?: RoutePayloadOptions): RoutePatch | null {
  // The ordinary create endpoint cannot take originals. Only an explicit GPX save may create them.
  if (!state.loadedRoute?.segments.some(isGpxOriginal)) return null
  const result = plannerGpxPath(state)
  if (result.error) return null
  const preserved = originalsPreserved(state.loadedRoute.segments, state.segments)
  if (preserved === 'invalid') return null
  if (preserved === 'replaced' && !options?.replaceOriginal) return null
  const consent =
    preserved === 'replaced'
      ? ({ gpx_edit_version: 1, replace_gpx_original: true } as const)
      : ({ gpx_edit_version: 1 } as const)
  const fields = state.segments.every(isGpxOriginal)
    ? {
        profile: state.loadedRoute.profile,
        routing_engine: null,
        // A rename keeps the file's metadata. Removing a routed extension drops its settings.
        enrichment: state.loadedRoute.segments.every(isGpxOriginal) ? state.loadedRoute.enrichment : null,
      }
    : plannerFields(state)
  return {
    ...result.path,
    total_elevation_gain: result.path.total_elevation_gain ?? null,
    total_elevation_loss: result.path.total_elevation_loss ?? null,
    ...plannerSport(state),
    ...fields,
    ...consent,
  }
}
