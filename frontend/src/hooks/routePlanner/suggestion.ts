import type { RouteSegment, RouteSuggestion, RouteWaypoint } from '@/api/routes'
import { readProfileConfig, type ProfileConfig } from '@/lib/routingProfiles'
import { buildSegmentFromFeature, extractElevationProfile } from './geometry'
import { isRoutingProfile } from './profileNames'
import { segmentCoordinates, segmentLengthM } from './routeAxis'
import { newUuid } from '@/lib/uuid'

/**
 * A suggested route as one leg. It includes the approaches to a chosen place
 * that lies beside the ways. Null when the suggestion has no line.
 */
export function suggestedLeg(
  s: RouteSuggestion,
): { waypoints: [RouteWaypoint, RouteWaypoint]; segment: RouteSegment } | null {
  const feature = s.geojson?.features?.[0] as GeoJSON.Feature<GeoJSON.LineString> | undefined
  const line = feature?.geometry?.coordinates
  if (!line || line.length < 2) return null

  const waypoint = (type: RouteWaypoint['type'], [lng, lat]: GeoJSON.Position): RouteWaypoint => ({
    id: newUuid(),
    latlng: [lat, lng],
    type,
  })
  const start = waypoint('start', feature.properties?.approach_from?.[0] ?? line[0])
  const end = waypoint('end', feature.properties?.approach_to?.at(-1) ?? line[line.length - 1])
  const segment = buildSegmentFromFeature(start, end, feature)
  return {
    waypoints: [start, end],
    segment: {
      ...segment,
      smooth: false,
      distance_m: s.distance_m,
      elevation_gain: s.ascent_m,
      elevation_loss: s.descent_m,
      // The suggestion is one leg, so its profile is that of the leg.
      elevation_profile: segment.elevation_profile ?? extractElevationProfile(s.elevation_profile),
    },
  }
}

/**
 * The routing profile of a suggested route, so that further legs and the saved
 * route match it. Older servers only returned the base key.
 */
export function suggestedProfile(
  { profile, profile_config, profile_id }: Pick<RouteSuggestion, 'profile' | 'profile_config' | 'profile_id'>,
  { profileConfig }: { profileConfig: ProfileConfig },
): { profileConfig: ProfileConfig } {
  const settings = isRoutingProfile(profile) && readProfileConfig(profile_config, profile)
  if (settings) {
    return { profileConfig: { ...settings, ...(profile_id && { profile_id }) } }
  }
  return { profileConfig: isRoutingProfile(profile) && profile !== profileConfig.profile ? { profile } : profileConfig }
}

/** Length of a suggested route as the planner shows it once it is accepted. */
export function suggestedLengthM(s: RouteSuggestion): number {
  const leg = suggestedLeg(s)
  return leg ? segmentLengthM(leg.segment) : s.total_distance_m
}

/** The line of a suggested route with its approaches. */
export function suggestedLine(s: RouteSuggestion): GeoJSON.LineString {
  const leg = suggestedLeg(s)
  return { type: 'LineString', coordinates: leg ? segmentCoordinates(leg.segment) : [] }
}
