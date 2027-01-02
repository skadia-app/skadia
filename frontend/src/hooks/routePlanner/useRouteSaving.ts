import { useCallback, useEffect, useLayoutEffect, useRef, useState } from 'react'
import { useMutation, useQueryClient } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { refusalDetail, storeETagForPath } from '@/api/client'
import { bindRouteVersion, createRoute, updateRoute, type PlannedRoute, type RoutePatch } from '@/api/routes'
import { useToast } from '@/lib/toast'
import { migrateRoute } from '../migrateRoute'
import { useGpxRouteSaves, type GpxSaveEntry, type GpxSaveResult } from '../useGpxRouteSaves'
import { useIsMounted } from '../useIsMounted'
import { geometryAfterSave, restoredGeometry } from './gpxUndoCopy'
import { originalsPreserved, usesGpxPath } from './gpxOriginal'
import { isGpxOriginal, routeElevationProfile } from './legElevations'
import { hasPendingLegs, legKeysWithoutLine, withReplacedSegments } from './legWork'
import { savedRouteState, type Planner, type RoutePlannerState } from './state'
import { prepareGpxRouteSave, routePayload, type GpxSaveMetadata } from './routePayload'

const GPX_DRAFT_SAVE_ID = 0

type PreparedGpxError = Extract<ReturnType<typeof prepareGpxRouteSave>, { error: string }>['error']

export type GpxDraftSaveOutcome = GpxSaveResult | { kind: 'invalid'; error: PreparedGpxError } | { kind: 'ignored' }

export interface GpxDraftSaveController {
  /** True while the unsaved draft must use the atomic GPX creation endpoint. */
  active: boolean
  pending: boolean
  result: GpxSaveResult | undefined
  lastMetadata: GpxSaveMetadata | null
  save: (metadata: GpxSaveMetadata) => Promise<GpxDraftSaveOutcome>
  saveCopy: (metadata: GpxSaveMetadata) => Promise<GpxDraftSaveOutcome>
  retry: () => Promise<GpxDraftSaveOutcome>
  revise: () => void
  reloadServerRoute: (route: PlannedRoute & { version: number }) => void
}

/** Messages about the latest attempt to save. The next one, and planning another route, remove them. */
export const SAVE_TOASTS = 'route-planner-save'
/** Messages about the planned route itself. Planning another one removes them. */
export const ROUTE_TOASTS = 'route-planner-route'

class MissingLineError extends Error {}
class StaleConfirmationError extends Error {}
class OriginalReplacementRequiredError extends Error {}

export interface SaveRouteOptions {
  /** Explicitly confirms replacing or removing original GPX sections on a saved route. */
  replaceOriginal?: boolean
  /** Guards against saving a different history revision than the one confirmed. */
  expectedRevision?: number
  /** Guards against saving against a newer server version than the one confirmed. */
  expectedServerVersion?: number
}

interface SaveRequest {
  state: RoutePlannerState
  revision: number
  overrides: Partial<PlannedRoute>
  options?: SaveRouteOptions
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
  const isGpxDraftCreate = state.loadedRoute === null && usesGpxPath(state)
  const gpxSaves = useGpxRouteSaves(state.gpxSaveScope)
  const canSaveRestored = !!restoredGeometry(state, currentRevision)
  const gpxAttemptRef = useRef<{
    editSession: symbol
    revision: number
    metadata: GpxSaveMetadata
  } | null>(null)
  useLayoutEffect(() => {
    return () => {
      gpxAttemptRef.current = null
    }
  }, [state.gpxSaveScope])

  useLayoutEffect(() => {
    if (gpxAttemptRef.current?.editSession === editSession && gpxAttemptRef.current.revision !== currentRevision) {
      gpxSaves.revise([GPX_DRAFT_SAVE_ID])
    }
  }, [currentRevision, editSession, gpxSaves.revise])

  const bindDraft = useCallback(
    (route: PlannedRoute, expectedSession: symbol, expectedRevision: number) => {
      // A later copy of restored geometry is independent of this creation.
      const gpxSaveScope = Symbol()
      patch((s, rev) => {
        if (s.editSession !== expectedSession) return { ...s, gpxSaveScope }
        const next = {
          ...s,
          ...geometryAfterSave(s, rev, route),
          gpxSaveScope,
          ...savedRouteState(route, rev === expectedRevision),
          savedRevision: expectedRevision,
        }
        if (rev !== expectedRevision) return next
        return {
          ...next,
          routeSchemaVersion: route.route_schema_version ?? 1,
          lazyFillPendingSave: false,
        }
      })
    },
    [patch],
  )

  const acceptGpxCreation = useCallback(
    (
      result: Extract<GpxSaveResult, { kind: 'saved' | 'changed' }>,
      expectedSession: symbol,
      expectedRevision: number,
    ) => {
      void queryClient.invalidateQueries({ queryKey: ['routes'] })
      const revision = getRevision()
      if (result.kind === 'changed' || revision !== expectedRevision) {
        // The user can now decide about this revision. Further edits need a new check.
        if (gpxAttemptRef.current) gpxAttemptRef.current.revision = revision
        return result.kind === 'changed' ? result : gpxSaves.reviewSaved(GPX_DRAFT_SAVE_ID, result)
      }
      bindRouteVersion(result.route)
      gpxAttemptRef.current = null
      if (getState().loadedRoute) loadRoute(result.route)
      else bindDraft(result.route, expectedSession, expectedRevision)
      return result
    },
    [getState, getRevision, loadRoute, bindDraft, queryClient, gpxSaves.reviewSaved],
  )

  const settleGpxResult = useCallback(
    (result: GpxSaveResult | undefined, expectedSession: symbol, expectedRevision: number): GpxDraftSaveOutcome => {
      if (!result || !mounted.current) return { kind: 'ignored' }
      if (getState().editSession !== expectedSession) {
        // A successful creation may belong to a draft reachable only through Undo.
        if (result.kind === 'saved') gpxSaves.reviewSaved(GPX_DRAFT_SAVE_ID, result)
        return { kind: 'ignored' }
      }
      if (result.kind === 'saved' || result.kind === 'changed') {
        return acceptGpxCreation(result, expectedSession, expectedRevision)
      }
      if (getRevision() !== expectedRevision) gpxSaves.revise([GPX_DRAFT_SAVE_ID])
      return result
    },
    [mounted, getState, getRevision, acceptGpxCreation, gpxSaves.revise, gpxSaves.reviewSaved],
  )

  const gpxResult =
    gpxAttemptRef.current?.editSession === editSession ? gpxSaves.results.get(GPX_DRAFT_SAVE_ID) : undefined
  const saveGpx = useCallback(
    async (metadata: GpxSaveMetadata, copy = false): Promise<GpxDraftSaveOutcome> => {
      const startSession = getState().editSession
      const startRevision = getRevision()
      if (startSession !== editSession || (copy && startRevision !== currentRevision)) return { kind: 'ignored' }
      const current = getState()
      const restored = restoredGeometry(current, startRevision)
      if (current.loadedRoute && (!restored || startRevision !== currentRevision)) return { kind: 'ignored' }
      const prepared = prepareGpxRouteSave(restored ? { ...current, ...restored } : current, metadata)
      if ('error' in prepared && prepared.error) return { kind: 'invalid', error: prepared.error }
      const entry: GpxSaveEntry = { id: GPX_DRAFT_SAVE_ID, route: prepared.route, tag_ids: prepared.tag_ids }
      gpxAttemptRef.current = { editSession: startSession, revision: startRevision, metadata }
      const results = copy ? await gpxSaves.saveCopy(entry, gpxResult) : await gpxSaves.save([entry])
      return settleGpxResult(results.get(GPX_DRAFT_SAVE_ID), startSession, startRevision)
    },
    [getState, getRevision, editSession, currentRevision, gpxResult, gpxSaves.save, gpxSaves.saveCopy, settleGpxResult],
  )

  const retryGpx = useCallback(async (): Promise<GpxDraftSaveOutcome> => {
    const attempt = gpxAttemptRef.current
    if (!attempt || attempt.editSession !== getState().editSession) return { kind: 'ignored' }
    const results = await gpxSaves.retry(GPX_DRAFT_SAVE_ID)
    return settleGpxResult(results.get(GPX_DRAFT_SAVE_ID), attempt.editSession, attempt.revision)
  }, [getState, gpxSaves.retry, settleGpxResult])

  const reviseGpx = useCallback(() => {
    gpxSaves.revise([GPX_DRAFT_SAVE_ID])
  }, [gpxSaves.revise])

  const reloadGpxServerRoute = useCallback(
    (route: PlannedRoute & { version: number }) => {
      if (!mounted.current || getState().editSession !== editSession) return
      gpxAttemptRef.current = null
      bindRouteVersion(route)
      loadRoute(route)
    },
    [mounted, getState, editSession, loadRoute],
  )

  const gpxSave: GpxDraftSaveController = {
    active: isGpxDraftCreate || canSaveRestored,
    pending: gpxSaves.pendingId !== null,
    result: gpxResult,
    lastMetadata: gpxAttemptRef.current?.editSession === editSession ? gpxAttemptRef.current.metadata : null,
    save: saveGpx,
    saveCopy: metadata => saveGpx(metadata, true),
    retry: retryGpx,
    revise: reviseGpx,
    reloadServerRoute: reloadGpxServerRoute,
  }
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
    mutationFn: async ({ state: requested, revision, overrides, options }: SaveRequest) => {
      if (options?.expectedRevision !== undefined && revision !== options.expectedRevision) {
        throw new StaleConfirmationError()
      }
      if (
        options?.expectedServerVersion !== undefined &&
        requested.loadedRoute?.version !== options.expectedServerVersion
      ) {
        throw new StaleConfirmationError()
      }
      conflict.current = null
      clearGroup(SAVE_TOASTS)
      if (
        requested.loadedRoute?.segments.some(isGpxOriginal) &&
        originalsPreserved(requested.loadedRoute.segments, requested.segments) === 'replaced' &&
        !options?.replaceOriginal
      ) {
        throw new OriginalReplacementRequiredError()
      }
      const route = routePayload(requested, { replaceOriginal: options?.replaceOriginal })
      if (!route) throw new MissingLineError()
      const payload = { ...route, ...overrides } as RoutePatch
      const routeId = savedIdOf(requested)
      return routeId !== null ? updateRoute(routeId, payload) : createRoute(payload as Partial<PlannedRoute>)
    },
    onSuccess: (saved, { state, revision: savedRevision }) => {
      void queryClient.invalidateQueries({ queryKey: ['routes'] })
      const routeId = savedIdOf(state)
      const hadOriginals = Boolean(state.loadedRoute?.segments.some(isGpxOriginal))
      // From now on, all states of this edit are states of the saved route.
      patch((s, revision) => {
        if (s.editSession !== state.editSession) return s
        // Without a step of the user, only a leg that was tried again gets another line.
        const hasNewLine = s.segments !== state.segments
        // Undo after saving a replacement must never re-invent removed original markings.
        const geometry = hadOriginals ? geometryAfterSave(s, revision, saved) : {}
        // The sport can be chosen while saving, and the server may complete it.
        const next = { ...s, ...geometry, ...savedRouteState(saved, revision === savedRevision), savedRevision }
        if (revision !== savedRevision) return next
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
      if (err instanceof StaleConfirmationError) return
      const report = (title: string, message: string) => reportError(state, title, message, overrides.name)
      if (err instanceof OriginalReplacementRequiredError) {
        report(t('routePlanner.save.saveFailed'), t('routePlanner.originalProtection.saveConfirmRequired'))
        return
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

  const prepareGpxSave = useCallback(
    (metadata: GpxSaveMetadata) => prepareGpxRouteSave(getState(), metadata),
    [getState],
  )
  const saveRoute = useCallback(
    (overrides: Partial<PlannedRoute> = {}, options?: SaveRouteOptions) =>
      mutate({ state: getState(), revision: getRevision(), overrides, options }),
    [getState, getRevision, mutate],
  )
  const saveRouteAsync = useCallback(
    (overrides: Partial<PlannedRoute>, options?: SaveRouteOptions) =>
      mutateAsync({ state: getState(), revision: getRevision(), overrides, options }),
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

  return {
    prepareGpxSave,
    gpxSave,
    saveRoute,
    saveRouteAsync,
    isSaving: isPending || migrations > 0 || gpxSaves.pendingId !== null,
    forceMigrateAndSave,
  }
}
