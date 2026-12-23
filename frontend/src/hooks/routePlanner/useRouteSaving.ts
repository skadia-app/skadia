import { useCallback, useEffect } from 'react'
import { useMutation, useQueryClient } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { refusalDetail, storeETagForPath } from '@/api/client'
import { createRoute, updateRoute, type PlannedRoute } from '@/api/routes'
import { OPEN_SPORT_TYPE } from '@/lib/sportTaxonomy'
import { useToast } from '@/lib/toast'
import { migrateRoute } from '../migrateRoute'
import { useIsMounted } from '../useIsMounted'
import { combinedCoordinates, segmentsInWaypointOrder, segmentTotals } from './geometry'
import { routeElevationProfile } from './legElevations'
import { withReplacedSegments } from './legWork'
import { savedRouteState, type RoutePlannerState, type usePlannerState } from './state'
import { serializeRouteStats } from './stats'

/** Messages about the latest attempt to save. The next one, and planning another route, remove them. */
export const SAVE_TOASTS = 'route-planner-save'
/** Messages about the planned route itself. Planning another one removes them. */
export const ROUTE_TOASTS = 'route-planner-route'

class MissingLineError extends Error {}

function routePayload(state: RoutePlannerState): Partial<PlannedRoute> | null {
  const coordinates = combinedCoordinates(segmentsInWaypointOrder(state.segments, state.waypoints))
  if (coordinates.length < 2) return null
  const totals = segmentTotals(state.segments)
  return {
    waypoints: state.waypoints,
    segments: state.segments,
    geometry_geojson: JSON.stringify({ type: 'LineString', coordinates }),
    profile: state.routingEngine === 'brouter' ? state.brouterProfile : state.profileConfig.profile,
    // The server refuses an open sport once the route has got one elsewhere, instead of reporting the conflict.
    ...(state.sportType !== OPEN_SPORT_TYPE && { sport_type: state.sportType, sub_type: state.subType }),
    is_electric: state.isElectric,
    is_indoor: state.isIndoor,
    is_virtual: state.isVirtual,
    is_commute: state.isCommute,
    total_distance_m: totals.distance_m,
    total_elevation_gain: totals.elevation_gain,
    total_elevation_loss: totals.elevation_loss,
    elevation_profile: routeElevationProfile(state),
    enrichment: state.routeStats ? { enrichment_version: 1, ...serializeRouteStats(state.routeStats) } : null,
    routing_engine: state.routingEngine,
  }
}

interface SaveRequest {
  state: RoutePlannerState
  overrides: Partial<PlannedRoute>
}

export function useRouteSaving(
  { state: { editSession }, getState, updateState }: ReturnType<typeof usePlannerState>,
  loadRoute: (route: PlannedRoute) => void,
) {
  const { t } = useTranslation()
  const { addToast, clearGroup } = useToast()
  const queryClient = useQueryClient()

  useEffect(
    () => () => {
      clearGroup(SAVE_TOASTS)
      clearGroup(ROUTE_TOASTS)
    },
    [editSession, clearGroup],
  )

  const mounted = useIsMounted()

  const { mutate, mutateAsync, isPending, error } = useMutation({
    mutationFn: async ({ state: latest, overrides }: SaveRequest) => {
      const route = routePayload(latest)
      if (!route) throw new MissingLineError()
      const payload = { ...route, ...overrides }
      return latest.editingRouteId !== null ? updateRoute(latest.editingRouteId, payload) : createRoute(payload)
    },
    onMutate: () => clearGroup(SAVE_TOASTS),
    onSuccess: (saved, { state, overrides }) => {
      void queryClient.invalidateQueries({ queryKey: ['routes'] })
      void queryClient.invalidateQueries({ queryKey: ['route', saved.id] })
      const routeId = state.editingRouteId
      updateState(s => {
        if (s.editSession !== state.editSession || s.editingRouteId !== routeId) return s
        const savedSegments = overrides.segments ?? state.segments
        return {
          ...s,
          // The sport can be chosen while saving, and the server may complete it.
          ...savedRouteState(saved),
          routeSchemaVersion: saved.route_schema_version ?? 1,
          lazyFillPendingSave: s.lazyFillPendingSave && s.segments !== savedSegments,
        }
      })
      if (routeId !== null) {
        addToast({ type: 'success', title: t('routePlanner.save.updated'), message: saved.name || undefined })
      }
    },
    onError: (err, { state, overrides }) => {
      const isPlanned = mounted.current && getState().editSession === state.editSession
      const report = (title: string, message: string) => {
        const name = overrides.name ?? state.loadedRoute?.name
        addToast({
          type: 'error',
          // The page no longer shows which route this is about.
          title: isPlanned || !name ? title : t('routePlanner.save.notSaved', { name }),
          message,
          duration: 0,
          group: SAVE_TOASTS,
        })
      }
      if (err instanceof MissingLineError) {
        report(t('routePlanner.hook.routeCannotBeSaved'), t('routePlanner.hook.routeMissingGeometry'))
        return
      }
      const apiErr = err as { status?: number; json?: PlannedRoute; serverETag?: string } | null
      if (apiErr?.status !== 412 || !apiErr.json) {
        report(t('routePlanner.save.saveFailed'), refusalDetail(err) ?? t('routePlanner.save.tryAgain'))
        return
      }
      // Reloading would replace the route that is planned by now.
      if (!isPlanned) {
        report(t('routePlanner.save.saveFailed'), t('routePlanner.hook.routeChangedElsewhere'))
        return
      }
      // Only accept the conflict ETag when the user explicitly reloads.
      // Otherwise a retry could overwrite the other edit without warning.
      const { json: serverRoute, serverETag } = apiErr
      const routeId = state.editingRouteId
      addToast({
        type: 'warning',
        title: t('routePlanner.hook.routeChangedElsewhere'),
        message: t('routePlanner.hook.routeChangedElsewhereMessage'),
        duration: 0,
        group: SAVE_TOASTS,
        action: {
          label: t('routePlanner.hook.reload'),
          onClick: () => {
            if (serverETag && routeId) storeETagForPath(`/routes/${routeId}`, serverETag)
            loadRoute(serverRoute)
          },
        },
      })
    },
  })

  const saveRoute = useCallback(
    (overrides: Partial<PlannedRoute> = {}) => mutate({ state: getState(), overrides }),
    [getState, mutate],
  )
  const saveRouteAsync = useCallback(
    (overrides: Partial<PlannedRoute>) => mutateAsync({ state: getState(), overrides }),
    [getState, mutateAsync],
  )

  const forceMigrateAndSave = useCallback(async (): Promise<PlannedRoute | null> => {
    const start = getState()
    const { editSession, loadedRoute, waypoints, segments } = start
    if (!loadedRoute) return null
    clearGroup(SAVE_TOASTS)

    const routeForMigration: PlannedRoute = {
      ...loadedRoute,
      waypoints,
      segments,
      elevation_profile: routeElevationProfile(start),
    }
    // The session cache belongs to the saved route, not to its edited segments.
    const migratedSegments = await migrateRoute(routeForMigration).catch(() => null)
    if (getState().editSession !== editSession) return null
    if (!migratedSegments) {
      addToast({
        type: 'error',
        title: t('routePlanner.hook.elevationMigrationFailed'),
        message: t('routePlanner.save.tryAgain'),
        duration: 0,
        group: SAVE_TOASTS,
      })
      return null
    }

    // Edits made in the meantime win: only segments that still exist get their elevations.
    updateState(s => ({
      ...withReplacedSegments(s, segments, migratedSegments),
      routeSchemaVersion: 1,
      pendingFill: null,
    }))

    // A failure has been reported by then.
    return saveRouteAsync({ route_schema_version: 1 }).catch(() => null)
  }, [getState, updateState, saveRouteAsync, addToast, clearGroup, t])

  return { saveRoute, saveRouteAsync, isSaving: isPending, saveError: error, forceMigrateAndSave }
}
