import { useEffect, useMemo } from 'react'
import { useQuery } from '@tanstack/react-query'
import { getElevationProfile, legacyToRouteProfile, type RouteElevationPoint } from '@/api/routes'
import { segmentsInWaypointOrder } from './geometry'
import { joinProfiles, placeSegments, routeLengthM, segmentCoordinates } from './routeAxis'
import type { RoutePlannerState, usePlannerState } from './state'

function syncProfile(
  state: RoutePlannerState,
  next: RouteElevationPoint[] | null,
  source: RoutePlannerState['profileSource'],
): RoutePlannerState {
  const prev = state.effectiveProfile
  if (prev === next) return state
  if (prev && next) {
    // Keep the existing constant-time check for large, frequently updated profiles.
    if (
      prev.length === next.length &&
      prev[0]?.dist_m === next[0]?.dist_m &&
      prev[0]?.ele_m === next[0]?.ele_m &&
      prev.at(-1)?.dist_m === next.at(-1)?.dist_m &&
      prev.at(-1)?.ele_m === next.at(-1)?.ele_m
    )
      return state

    // A shorter fallback must never truncate a full segment profile. Saved
    // routes also keep their profile while only some segments have been routed.
    const replacingSegments = state.profileSource === 'segments' && source === 'dem-fallback'
    if (prev.length > next.length && (state.editingRouteId !== null || replacingSegments)) return state
  }
  return { ...state, effectiveProfile: next, profileSource: source }
}

export function useRouteElevation({ state, updateState }: ReturnType<typeof usePlannerState>) {
  const { segments, waypoints, editingRouteId } = state
  const { coordinates, profile, distance } = useMemo(() => {
    const ordered = segmentsInWaypointOrder(segments, waypoints)
    return {
      coordinates: ordered.flatMap(segmentCoordinates),
      profile: joinProfiles(placeSegments(ordered)),
      distance: routeLengthM(segments),
    }
  }, [segments, waypoints])

  const needsFallback = profile === null && coordinates.length >= 2
  const { data, isLoading } = useQuery({
    queryKey: [
      'route-elevation-profile',
      editingRouteId,
      coordinates.length,
      coordinates[0]?.toString(),
      coordinates.at(-1)?.toString(),
    ],
    queryFn: () => getElevationProfile({ type: 'LineString', coordinates }, { numPoints: 200 }),
    enabled: needsFallback,
    staleTime: 60 * 1000,
  })

  useEffect(() => {
    const next = profile ?? (data ? legacyToRouteProfile(data.profile, distance) : null)
    const source = profile ? 'segments' : data ? 'dem-fallback' : 'none'
    updateState(s => syncProfile(s, next, source))
  }, [segments, waypoints, profile, data, distance, updateState])

  return { elevationProfile: state.effectiveProfile, elevationProfileLoading: needsFallback && isLoading }
}
