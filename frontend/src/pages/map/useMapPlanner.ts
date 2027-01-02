import { useRef, useEffect, useLayoutEffect, useState, useCallback, useMemo } from 'react'
import { useIsMutating } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import type { RoutePlannerMapHandle } from '@/components/route-planner/RoutePlannerMap'
import { getRoute, type PlannedRoute, type RouteSuggestion, type RouteSuggestionResponse } from '@/api/routes'
import { useDiscardQuestion } from '@/hooks/useDiscardQuestion'
import { useIsMounted } from '@/hooks/useIsMounted'
import { useRouteClosures } from '@/hooks/useRouteClosures'
import { useMediaQuery } from '@/hooks/useMediaQuery'
import { useRoutePlanner } from '@/hooks/useRoutePlanner'
import { appendCoordinates, segmentsInWaypointOrder } from '@/hooks/routePlanner/geometry'
import { ROUTE_TOASTS } from '@/hooks/routePlanner/useRouteSaving'
import { segmentCoordinates } from '@/hooks/routePlanner/routeAxis'
import type { ClosureOnRoute } from '@/hooks/routePlanner/routeClosures'
import { boundsOfRange, positionAtDistance, routeLineOf, routePartsOf } from '@/hooks/routePlanner/routeLine'
import { ROUTING_PROFILES_QUERY_KEY } from '@/components/route-planner/usePlannerProfileChoices'
import { useRouteEditor } from '@/components/route-planner/useRouteEditor'
import { featureAvailable } from '@/lib/deploymentCapabilities'
import { authSession } from '@/lib/authSession'
import { useToast } from '@/lib/toast'
import { useStickyHighlight } from '@/hooks/useStickyHighlight'
import type { UseBaseMapStyleResult } from '@/hooks/useBaseMapStyle'
import { useMapEntry } from './mapEntry'
import { useClosureStrip } from './useClosureStrip'
import { useClosureDetails, useRouteClosureMarks } from './useRouteClosureMarks'
import type { MapRef } from './mapRef'
import { useOriginalProtection } from './useOriginalProtection'
import { usePlannerUndo } from './usePlannerUndo'
import { useRouteDescriptorLayers } from './useRouteDescriptorLayers'
import { useSuggestionLayers } from './useSuggestionLayers'

export function useMapPlanner(
  mapRef: MapRef,
  styleVersion: number,
  catalog: UseBaseMapStyleResult,
  paused = false,
  selection?: ReadonlySet<number>,
) {
  const { t } = useTranslation()
  // Profile charts and notices can retain handlers from before the tool changed.
  const pausedRef = useRef(paused)
  useLayoutEffect(() => {
    pausedRef.current = paused
  }, [paused])

  const routePlannerMapRef = useRef<RoutePlannerMapHandle>(null)
  const entry = useMapEntry()
  const [plannerActive, setPlannerActive] = useState(entry.planner)
  // Only the dialog that requested a comparison may show it and move the camera.
  const [suggestionDialog, setSuggestionDialog] = useState<symbol | null>(null)
  const currentDialog = useRef<symbol | null>(null)
  const setShowSuggestionDialog = useCallback((show: boolean) => {
    currentDialog.current = show ? Symbol() : null
    setSuggestionDialog(currentDialog.current)
  }, [])
  const showSuggestionDialog = suggestionDialog !== null
  const [showSaveDialog, setShowSaveDialog] = useState(false)
  const [profileDialogOpen, setProfileDialogOpen] = useState(false)
  // A profile write can outlive the dialog or even the sidebar.
  const profileWrites = useIsMutating({ mutationKey: ROUTING_PROFILES_QUERY_KEY })
  const [routeSuggestions, setRouteSuggestions] = useState<RouteSuggestion[] | null>(null)
  const [suggestionPartialSearch, setSuggestionPartialSearch] = useState(false)
  // A route has been opened, and the map does not show it yet.
  const [fitPending, setFitPending] = useState(false)
  // A saved route is on its way. Closing the planner gives it up.
  const awaitsRoute = useRef<symbol | null>(null)
  const [loadingRoute, setLoadingRoute] = useState(false)
  const highlight = useStickyHighlight(!paused)
  const [plannerPanelOpen, setPlannerPanelOpen] = useState(() => {
    try {
      const saved = localStorage.getItem('skadia-planner-panel-visible')
      return saved !== null ? saved === 'true' : true
    } catch {
      return true
    }
  })

  // On a phone, upright or on its side, the open panel leaves little of the map.
  const roomBesidePanel = useMediaQuery('(min-width: 40rem) and (min-height: 30rem)', true)

  const planner = useRoutePlanner(paused)
  const previousBans = useRef(planner.ignorePathBans)
  useLayoutEffect(() => {
    if (previousBans.current === planner.ignorePathBans) return
    previousBans.current = planner.ignorePathBans
    // Also invalidate a response still in flight under the old rules.
    setShowSuggestionDialog(false)
    setRouteSuggestions(null)
    setSuggestionPartialSearch(false)
  }, [planner.ignorePathBans, setShowSuggestionDialog])
  const originalProtection = useOriginalProtection(planner, paused)
  const { addToast, removeToast, toasts } = useToast()
  const preT0HoverToastRef = useRef<symbol | null>(null)
  useLayoutEffect(() => {
    if (!paused) return
    // Drop migration actions, retaining unrelated notices and errors.
    for (const toast of toasts) {
      if (toast.action && toast.group === ROUTE_TOASTS) removeToast(toast.id)
    }
    preT0HoverToastRef.current = null
  }, [paused, removeToast, toasts])
  const plannerAvailable = featureAvailable(planner.capabilities, 'routing')
  const badRouterAvailable = featureAvailable(planner.capabilities, 'badrouter')
  const routeSuggestionAvailable = featureAvailable(planner.capabilities, 'route_suggestion')
  // Effects reconnect when returning from an activity. Only the original
  // entry may import a route or change the panel's initial visibility.
  const mounted = useIsMounted()
  const handledEntry = useRef(false)
  useEffect(() => {
    if (handledEntry.current) return
    handledEntry.current = true
    const { editRouteId, draft } = entry
    if (editRouteId) {
      const request = Symbol()
      awaitsRoute.current = request
      setLoadingRoute(true)
      getRoute(editRouteId)
        .then(route => {
          if (!mounted.current || awaitsRoute.current !== request) return
          planner.loadRoute(route)
          setFitPending(true)
        })
        .catch(() => {
          if (mounted.current && awaitsRoute.current === request)
            addToast({ type: 'error', title: t('map.routeLoadFailed'), duration: 0 })
        })
        .finally(() => {
          if (!mounted.current || awaitsRoute.current !== request) return
          awaitsRoute.current = null
          setLoadingRoute(false)
        })
    }

    if (draft) {
      planner.loadRouteDraft(draft)
      setFitPending(true)
    }

    if (entry.planner) setPlannerPanelOpen(true)
  }, [])

  const { editSession } = planner
  const switchSaveResolverRef = useRef<((saved: boolean) => void) | null>(null)
  const settleSwitchSave = useCallback((saved: boolean) => {
    const resolve = switchSaveResolverRef.current
    switchSaveResolverRef.current = null
    resolve?.(saved)
  }, [])
  // The dialog was opened for the route planned until now.
  useEffect(() => {
    setShowSaveDialog(false)
    settleSwitchSave(false)
  }, [editSession, settleSwitchSave])
  useEffect(() => () => settleSwitchSave(false), [settleSwitchSave])

  const handleSaveDialogSaved = useCallback(() => {
    setShowSaveDialog(false)
    settleSwitchSave(true)
  }, [settleSwitchSave])

  const handleSaveDialogClose = useCallback(() => {
    setShowSaveDialog(false)
    settleSwitchSave(false)
  }, [settleSwitchSave])

  // When planner is deactivated: clear route state and hide sub-panels
  const closePlanner = useCallback(() => {
    setPlannerActive(false)
    setPlannerPanelOpen(false)
    setShowSuggestionDialog(false)
    setShowSaveDialog(false)
    settleSwitchSave(false)
    setRouteSuggestions(null)
    setSuggestionPartialSearch(false)
    awaitsRoute.current = null
    setLoadingRoute(false)
    planner.close()
  }, [planner, setShowSuggestionDialog, settleSwitchSave])

  const canSaveBeforeSwitch = planner.canSave && !planner.hasUnresolvedLine
  const onSaveBeforeSwitch = useCallback(async (): Promise<boolean> => {
    if (!canSaveBeforeSwitch) return false
    const targetSession = planner.getEditSession()
    const targetRevision = planner.getRevision()
    const targetVersion = planner.loadedRoute?.version

    const stillCurrent = () => planner.getEditSession() === targetSession && planner.getRevision() === targetRevision
    if (planner.editingRouteId === null) {
      const saved = await new Promise<boolean>(resolve => {
        switchSaveResolverRef.current = resolve
        setShowSaveDialog(true)
      })
      return saved && stillCurrent()
    }

    if (planner.revision === planner.savedRevision) return false
    const replaceOriginal = planner.needsOriginalReplacementConfirmationOnSave
    if (replaceOriginal && !(await originalProtection.confirmSaveForSwitch())) return false
    if (!stillCurrent() || planner.loadedRoute?.version !== targetVersion) return false
    try {
      await planner.profile.saveRouteAsync(
        {},
        {
          replaceOriginal,
          expectedRevision: targetRevision,
          expectedServerVersion: targetVersion,
        },
      )
      return stillCurrent()
    } catch {
      return false
    }
  }, [canSaveBeforeSwitch, planner, originalProtection])

  const { requestClose, requestSwitch, cancelSwitch, ...discardQuestion } = useDiscardQuestion<PlannedRoute>(
    planner.hasUnsavedChanges,
    closePlanner,
    {
      hasProtectedSwitch: plannerActive && planner.hasProtectedWork,
      onSaveBeforeSwitch,
    },
  )

  const switchSaveDisabledReason = useMemo(() => {
    if (planner.waypoints.length === 0) return 'empty' as const
    if (planner.waypoints.length === 1) return 'singlePoint' as const
    if (planner.editingRouteId !== null && planner.revision === planner.savedRevision && planner.canRedo) {
      return 'redoOnly' as const
    }
    if (planner.gpxSaveError !== null) return planner.gpxSaveError
    if (!canSaveBeforeSwitch) return 'incomplete' as const
    return null
  }, [
    planner.waypoints.length,
    planner.editingRouteId,
    planner.revision,
    planner.savedRevision,
    planner.canRedo,
    planner.gpxSaveError,
    canSaveBeforeSwitch,
  ])

  const latestSwitchGuardRef = useRef({
    selection,
    paused,
    plannerAvailable,
    loadingRoute,
    isSaving: planner.profile.isSaving,
    profileWrites,
  })
  useLayoutEffect(() => {
    latestSwitchGuardRef.current = {
      selection,
      paused,
      plannerAvailable,
      loadingRoute,
      isSaving: planner.profile.isSaving,
      profileWrites,
    }
  }, [selection, paused, plannerAvailable, loadingRoute, planner.profile.isSaving, profileWrites])

  const requestGpxDraft = useCallback(
    (
      draft: PlannedRoute,
      options?: { onAccepted?: () => void; onCancelled?: () => void; expectedSessionRevision?: number },
    ): boolean => {
      const sessionRevision = options?.expectedSessionRevision ?? authSession.revision
      if (sessionRevision !== authSession.revision) {
        options?.onCancelled?.()
        return false
      }
      if (
        !plannerAvailable ||
        loadingRoute ||
        planner.profile.isSaving ||
        profileWrites > 0 ||
        showSaveDialog ||
        showSuggestionDialog ||
        profileDialogOpen ||
        routeSuggestions !== null ||
        originalProtection.prompt !== null ||
        draft.waypoints.length < 2 ||
        draft.segments.length === 0
      ) {
        options?.onCancelled?.()
        return false
      }
      return requestSwitch({
        target: draft,
        guard: phase => {
          const current = latestSwitchGuardRef.current
          return (
            authSession.revision === sessionRevision &&
            current.paused === paused &&
            current.selection === selection &&
            current.plannerAvailable &&
            !current.loadingRoute &&
            (phase === 'afterSave' || !current.isSaving) &&
            current.profileWrites === 0
          )
        },
        apply: acceptedDraft => {
          awaitsRoute.current = null
          setLoadingRoute(false)
          setShowSuggestionDialog(false)
          setShowSaveDialog(false)
          setRouteSuggestions(null)
          setSuggestionPartialSearch(false)
          setPlannerActive(true)
          setPlannerPanelOpen(true)
          planner.loadGpxDraft(acceptedDraft)
          setFitPending(true)
          options?.onAccepted?.()
        },
        onCancel: options?.onCancelled,
      })
    },
    [
      selection,
      paused,
      plannerAvailable,
      loadingRoute,
      planner,
      profileWrites,
      showSaveDialog,
      showSuggestionDialog,
      profileDialogOpen,
      routeSuggestions,
      originalProtection.prompt,
      requestSwitch,
      setShowSuggestionDialog,
    ],
  )

  const plannerCombinedCoords = useMemo<[number, number][]>(() => {
    const out: GeoJSON.Position[] = []
    for (const segment of segmentsInWaypointOrder(planner.segments, planner.waypoints)) {
      appendCoordinates(out, segmentCoordinates(segment))
    }
    return out as [number, number][]
  }, [planner.segments, planner.waypoints])

  const chartLine = useMemo(
    () => routeLineOf(planner.segments, planner.waypoints, planner.elevationProfile),
    [planner.elevationProfile, planner.segments, planner.waypoints],
  )

  const routeParts = useMemo(
    () => (plannerActive ? routePartsOf(planner.segments, planner.waypoints, planner.elevationProfile) : []),
    [plannerActive, planner.elevationProfile, planner.segments, planner.waypoints],
  )
  const routeClosures = useRouteClosures({
    parts: routeParts,
    use: planner.use,
    editSession,
    isCalculating: planner.isCalculating,
  })
  const { announcement, ...closureStrip } = useClosureStrip(routeClosures.closures, editSession)
  const closureDetails = useClosureDetails(mapRef, editSession, paused || !plannerActive)
  const openClosure = (found: ClosureOnRoute) => {
    if (pausedRef.current) return
    if (!roomBesidePanel) setPlannerPanelOpen(false)
    closureDetails.open(found)
  }

  const showPreT0HoverToast = useCallback(() => {
    if (preT0HoverToastRef.current === planner.editSession) return
    preT0HoverToastRef.current = planner.editSession
    addToast({
      type: 'info',
      title: t('map.oldElevationProfileTitle'),
      message: t('map.oldElevationProfileMessage'),
      duration: 0,
      group: ROUTE_TOASTS,
      action: {
        label: t('map.remigrate'),
        onClick: () => {
          if (pausedRef.current) return
          void planner.forceMigrateAndSave().then(saved => {
            // While the elevations are missing, the next hover offers it again.
            if (!saved) preT0HoverToastRef.current = null
          })
        },
      },
    })
  }, [addToast, planner, t])

  const handleProfileHover = useCallback(
    (fraction: number | null) => {
      if (pausedRef.current) return
      if (fraction === null) {
        routePlannerMapRef.current?.setHoverPoint(null)
        return
      }
      if (!chartLine) {
        routePlannerMapRef.current?.setHoverPoint(null)
        if (planner.routeSchemaVersion === 0) showPreT0HoverToast()
        return
      }
      const [lng, lat] = positionAtDistance(chartLine, fraction * planner.totals.distance_m)
      routePlannerMapRef.current?.setHoverPoint({ lat, lng })
    },
    [planner.routeSchemaVersion, planner.totals.distance_m, chartLine, showPreT0HoverToast],
  )

  const handleProfileBrushZoom = useCallback(
    (startDistM: number, endDistM: number) => {
      if (pausedRef.current) return
      if (!chartLine) {
        if (planner.routeSchemaVersion === 0) showPreT0HoverToast()
        return
      }
      const bbox = boundsOfRange(chartLine, startDistM, endDistM)
      if (!bbox) return
      routePlannerMapRef.current?.fitBoundsToBBox(bbox, { padding: 48, animate: true, maxZoom: 15 })
    },
    [planner.routeSchemaVersion, chartLine, showPreT0HoverToast],
  )

  const handleProfileBrushReset = useCallback(() => {
    if (!pausedRef.current) routePlannerMapRef.current?.fitBoundsToFullRoute()
  }, [])
  // The map moves to a route once, when it is opened, and not when it is saved or changed.
  useEffect(() => {
    if (!fitPending) return
    if (!paused && planner.waypoints.length > 0) {
      if (!routePlannerMapRef.current || plannerCombinedCoords.length === 0) return
      routePlannerMapRef.current.fitBoundsToFullRoute()
    }
    setFitPending(false)
  }, [paused, fitPending, planner.waypoints.length, plannerCombinedCoords.length, styleVersion])
  const showSuggestions = (response: RouteSuggestionResponse) => {
    if (pausedRef.current || !suggestionDialog || currentDialog.current !== suggestionDialog) return
    setRouteSuggestions(response.suggestions)
    setSuggestionPartialSearch(response.partial_search)
    setShowSuggestionDialog(false)
    if (!roomBesidePanel) setPlannerPanelOpen(false)
  }
  const { hoveredSuggestion, setHoveredSuggestion } = useSuggestionLayers(
    mapRef,
    routeSuggestions,
    styleVersion,
    paused,
  )

  // Build RoutePlannerState for useRouteEditor
  const routeEditorState = useMemo(
    () => ({
      waypoints: planner.waypoints,
      segments: planner.segments,
      addWaypoint: (latlng: [number, number]) => void planner.addWaypoint(latlng),
      moveWaypoint: originalProtection.actions.moveWaypoint,
      removeWaypoint: originalProtection.actions.removeWaypoint,
      insertWaypoint: originalProtection.actions.insertViaWaypoint,
      setWaypointType: (_id: string, _type: import('@/api/routes').RouteWaypoint['type']) => {
        // type assignment is managed automatically by useRoutePlanner
      },
      makeSegmentOffroad: originalProtection.actions.makeSegmentOffroad,
      putSegmentOnWays: planner.putSegmentOnWays,
      updateControlPoint: planner.updateControlPoint,
      insertControlPoint: planner.insertControlPoint,
      removeControlPoint: planner.removeControlPoint,
      highlightedType: highlight.effective,
      highlightedLines: originalProtection.highlightLines,
      isCalculating: planner.isCalculating,
      // Keep dependencies granular. Rebuilding the editor on every planner
      // update would republish all route sources during hover.
    }),
    [
      planner.waypoints,
      planner.segments,
      planner.isCalculating,
      planner.addWaypoint,
      originalProtection.actions.moveWaypoint,
      originalProtection.actions.removeWaypoint,
      originalProtection.actions.insertViaWaypoint,
      originalProtection.actions.makeSegmentOffroad,
      originalProtection.highlightLines,
      planner.putSegmentOnWays,
      planner.updateControlPoint,
      planner.insertControlPoint,
      planner.removeControlPoint,
      highlight.effective,
    ],
  )

  // Register MapLibre click handlers for route editing
  const drag = useRouteEditor(mapRef, routeEditorState, plannerActive, styleVersion, { paused })
  const dialogOpen =
    Boolean(planner.pathBanPrompt) ||
    showSaveDialog ||
    showSuggestionDialog ||
    profileDialogOpen ||
    discardQuestion.isAsking ||
    discardQuestion.isResolvingSwitch ||
    originalProtection.prompt !== null
  const canPause =
    !dialogOpen &&
    !routeSuggestions &&
    !loadingRoute &&
    !drag.isPressed &&
    !planner.profile.isSaving &&
    profileWrites === 0
  const undoControls = usePlannerUndo({ planner, drag, enabled: plannerActive && !dialogOpen, paused })
  const summit = useRouteDescriptorLayers({
    mapRef,
    styleVersion,
    catalog,
    planner,
    highlight,
    activeSuggestion: routeSuggestions?.[hoveredSuggestion ?? 0],
  })

  useRouteClosureMarks(mapRef, styleVersion, routeClosures.closures)

  // Stop a fit already in motion. Hiding the panel can also skip mouseleave.
  useEffect(() => {
    if (!paused || !plannerActive) return
    if (mapRef.current?.isMoving()) mapRef.current.stop()
    routePlannerMapRef.current?.setHoverPoint(null)
    highlight.setHover(null)
    planner.setScaleHover(null)
    summit.setSummitHovered(false)
  }, [paused, plannerActive, mapRef, highlight.setHover, planner.setScaleHover, summit.setSummitHovered])

  function togglePlanner() {
    if (!plannerAvailable) {
      addToast({
        type: 'info',
        title: t('map.plannerUnavailableTitle'),
        message: t('map.plannerUnavailableMessage'),
      })
      return
    }
    const next = !plannerActive || !plannerPanelOpen
    setPlannerActive(true)
    setPlannerPanelOpen(next)
    try {
      localStorage.setItem('skadia-planner-panel-visible', String(next))
    } catch {
      // The panel remains usable without storage.
    }
  }

  return {
    routePlannerMapRef,
    plannerCombinedCoords,
    plannerAvailable,
    capabilitiesSettled: planner.capabilitiesSettled,
    plannerActive,
    canPause,
    resolvingSwitch: discardQuestion.isResolvingSwitch,
    plannerPanelOpen,
    togglePlanner,
    requestGpxDraft,
    cancelSwitch,
    scale: planner.scaleEffective,
    hasUnknownVf: Boolean(planner.routeStats?.vf_unknown_ranges?.length),
    dialogOpen,
    undoControls,
    sidebar: {
      planner,
      originalProtection,
      undoControls,
      plannerActive,
      plannerPanelOpen,
      togglePlanner,
      badRouterAvailable,
      routeSuggestionAvailable,
      setShowSuggestionDialog,
      setShowSaveDialog,
      setProfileDialogOpen,
      handlePlannerClose: requestClose,
    },
    dialogs: {
      mapRef,
      planner,
      originalProtection,
      showSuggestionDialog,
      routeSuggestionAvailable,
      setShowSuggestionDialog,
      routeSuggestions,
      setRouteSuggestions,
      showSuggestions,
      suggestionPartialSearch,
      hoveredSuggestion,
      setHoveredSuggestion,
      highlight,
      showSaveDialog,
      setShowSaveDialog,
      handleSaveDialogSaved,
      handleSaveDialogClose,
      discardQuestion,
      switchSaveDisabledReason,
    },
    closures: {
      selection: closureDetails.selection,
      close: closureDetails.close,
      announcement,
      strip: {
        ...closureStrip,
        state: routeClosures,
        hasGaps: planner.hasGaps && !planner.isCalculating,
        compact: !roomBesidePanel,
        onOpen: openClosure,
      },
    },
    profile: {
      planner,
      plannerActive,
      highlight,
      handleProfileHover,
      handleProfileBrushZoom,
      handleProfileBrushReset,
      ...summit,
    },
  }
}
