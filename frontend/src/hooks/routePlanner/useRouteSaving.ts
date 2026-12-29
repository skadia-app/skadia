import { useCallback, useEffect, useLayoutEffect, useRef, useState } from 'react'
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
import { hasPendingLegs, legKeysWithoutLine, withReplacedSegments } from './legWork'
import { savedRouteState, type Planner, type RoutePlannerState } from './state'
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
  revision: number
  overrides: Partial<PlannedRoute>
}

export function useRouteSaving(
  { state, getState, getRevision, revision: currentRevision, patch }: Planner,
  loadRoute: (route: PlannedRoute) => void,
  paused: boolean,
) {
  const { t } = useTranslation()
  const { addToast, clearGroup, removeToast } = useToast()
  const queryClient = useQueryClient()

  const { editSession } = state
  // A dismissed toast can still have a queued click. Withdraw the action as well.
  const conflict = useRef<{ revision: number; toast: ReturnType<typeof addToast> } | null>(null)
  useLayoutEffect(() => {
    const offer = conflict.current
    if (!offer || (!paused && offer.revision === currentRevision)) return
    conflict.current = null
    if (typeof offer.toast === 'string') removeToast(offer.toast)
    else offer.toast?.()
  }, [paused, currentRevision, removeToast])
  useEffect(
    () => () => {
      clearGroup(SAVE_TOASTS)
      clearGroup(ROUTE_TOASTS)
    },
    [editSession, clearGroup],
  )

  const mounted = useIsMounted()
  /** Whether the page still shows the route a request is about. */
  const isPlanned = useCallback(
    (requested: RoutePlannerState) => mounted.current && getState().editSession === requested.editSession,
    [mounted, getState],
  )
  const reportError = useCallback(
    (requested: RoutePlannerState, title: string, message: string, name = requested.loadedRoute?.name) => {
      addToast({
        type: 'error',
        title: isPlanned(requested) || !name ? title : t('routePlanner.save.notSaved', { name }),
        message,
        duration: 0,
        group: SAVE_TOASTS,
      })
    },
    [addToast, isPlanned, t],
  )

  const waiting = useRef<(() => void)[]>([])
  useEffect(() => {
    if (hasPendingLegs(state)) return
    for (const resume of waiting.current.splice(0)) resume()
  }, [state])

  // The route may have been created since the request to save it.
  const savedIdOf = (requested: RoutePlannerState) => {
    const latest = getState()
    const { loadedRoute } = latest.editSession === requested.editSession ? latest : requested
    return loadedRoute?.id ?? null
  }

  const { mutate, mutateAsync, isPending } = useMutation({
    // One after another: each saves on top of the version the one before has created.
    scope: { id: 'route-planner-save' },
    mutationFn: async ({ state: requested, overrides }: SaveRequest) => {
      conflict.current = null
      clearGroup(SAVE_TOASTS)
      const route = routePayload(requested)
      if (!route) throw new MissingLineError()
      const payload = { ...route, ...overrides }
      const routeId = savedIdOf(requested)
      return routeId !== null ? updateRoute(routeId, payload) : createRoute(payload)
    },
    onSuccess: (saved, { state, revision: savedRevision }) => {
      void queryClient.invalidateQueries({ queryKey: ['routes'] })
      const routeId = savedIdOf(state)
      // From now on, all states of this edit are states of the saved route.
      patch((s, revision) => {
        if (s.editSession !== state.editSession) return s
        // The sport can be chosen while saving, and the server may complete it.
        const next = { ...s, ...savedRouteState(saved), savedRevision }
        if (revision !== savedRevision) return next
        // Without a step of the user, only a leg that was tried again gets another line.
        const hasNewLine = s.segments !== state.segments
        return {
          ...next,
          savedRevision: hasNewLine ? null : savedRevision,
          routeSchemaVersion: saved.route_schema_version ?? 1,
          lazyFillPendingSave: s.lazyFillPendingSave && hasNewLine,
        }
      })
      if (routeId !== null) {
        addToast({ type: 'success', title: t('routePlanner.save.updated'), message: saved.name || undefined })
      }
    },
    onError: (err, { state, revision, overrides }) => {
      const report = (title: string, message: string) => reportError(state, title, message, overrides.name)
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
      const canReload = () => isPlanned(state) && getRevision() === revision
      if (paused || !canReload()) {
        report(t('routePlanner.save.saveFailed'), t('routePlanner.hook.routeChangedElsewhere'))
        return
      }
      // Only accept the conflict ETag when the user explicitly reloads.
      // Otherwise a retry could overwrite the other edit without warning.
      const { json: serverRoute, serverETag } = apiErr
      const routeId = savedIdOf(state)
      const toast = addToast({
        type: 'warning',
        title: t('routePlanner.hook.routeChangedElsewhere'),
        message: t('routePlanner.hook.routeChangedElsewhereMessage'),
        duration: 0,
        group: SAVE_TOASTS,
        action: {
          label: t('routePlanner.hook.reload'),
          onClick: () => {
            if (!conflict.current || conflict.current.toast !== toast || !canReload()) return
            conflict.current = null
            if (serverETag && routeId) storeETagForPath(`/routes/${routeId}`, serverETag)
            loadRoute(serverRoute)
          },
        },
      })
      conflict.current = { revision, toast }
    },
  })

  const saveRoute = useCallback(
    (overrides: Partial<PlannedRoute> = {}) => mutate({ state: getState(), revision: getRevision(), overrides }),
    [getState, getRevision, mutate],
  )
  const saveRouteAsync = useCallback(
    (overrides: Partial<PlannedRoute>) => mutateAsync({ state: getState(), revision: getRevision(), overrides }),
    [getState, getRevision, mutateAsync],
  )

  const migrateAndSave = useCallback(async (): Promise<PlannedRoute | null> => {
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
      reportError(start, t('routePlanner.hook.elevationMigrationFailed'), t('routePlanner.save.tryAgain'))
      return null
    }

    // Edits made in the meantime win: only segments that still exist get their elevations.
    const { pendingFill } = start
    patch(s => {
      const next = withReplacedSegments(s, segments, migratedSegments)
      return pendingFill && s.pendingFill === pendingFill ? { ...next, pendingFill: null } : next
    })

    while (hasPendingLegs(getState())) {
      await new Promise<void>(resolve => waiting.current.push(resolve))
      if (getState().editSession !== editSession) return null
    }
    // A leg that has failed meanwhile is a gap the user has not seen yet.
    const known = new Set(legKeysWithoutLine(start))
    const latest = getState()
    const hasFailed = Object.keys(latest.failedLegs).some(key => !(key in start.failedLegs))
    if (hasFailed || legKeysWithoutLine(latest).some(key => !known.has(key))) {
      reportError(start, t('routePlanner.save.saveFailed'), t('routePlanner.save.legFailed'))
      return null
    }
    // A failure has been reported by then.
    return saveRouteAsync({ route_schema_version: 1 }).catch(() => null)
  }, [getState, patch, saveRouteAsync, reportError, clearGroup, t])

  // The explicit save starts before the mutation, while elevations and open legs are still pending.
  const [migrations, setMigrations] = useState(0)
  const forceMigrateAndSave = useCallback(() => {
    setMigrations(count => count + 1)
    return migrateAndSave().finally(() => setMigrations(count => count - 1))
  }, [migrateAndSave])

  return { saveRoute, saveRouteAsync, isSaving: isPending || migrations > 0, forceMigrateAndSave }
}
