import { useRef, useEffect, useLayoutEffect, useState, useCallback, useMemo } from 'react'
import { useIsMutating } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { useNavigate, useLocation } from 'react-router-dom'
import type { RoutePlannerMapHandle } from '@/components/route-planner/RoutePlannerMap'
import { getRoute, type PlannedRoute, type RouteSuggestion, type RouteSuggestionResponse } from '@/api/routes'
import { useDiscardQuestion } from '@/hooks/useDiscardQuestion'
import { useMediaQuery } from '@/hooks/useMediaQuery'
import { useRoutePlanner } from '@/hooks/useRoutePlanner'
import { appendCoordinates, segmentsInWaypointOrder } from '@/hooks/routePlanner/geometry'
import { ROUTE_TOASTS, SAVE_TOASTS } from '@/hooks/routePlanner/useRouteSaving'
import { segmentCoordinates } from '@/hooks/routePlanner/routeAxis'
import { boundsOfRange, positionAtDistance, routeLineOf } from '@/hooks/routePlanner/routeLine'
import { ROUTING_PROFILES_QUERY_KEY } from '@/components/route-planner/usePlannerProfileChoices'
import { useRouteEditor } from '@/components/route-planner/useRouteEditor'
import { featureAvailable } from '@/lib/deploymentCapabilities'
import { useToast } from '@/lib/toast'
import { useStickyHighlight } from '@/hooks/useStickyHighlight'
import type { UseBaseMapStyleResult } from '@/hooks/useBaseMapStyle'
import type { MapRef } from './mapRef'
import { usePlannerUndo } from './usePlannerUndo'
import { useRouteDescriptorLayers } from './useRouteDescriptorLayers'
import { useSuggestionLayers } from './useSuggestionLayers'

export function useMapPlanner(mapRef: MapRef, styleVersion: number, catalog: UseBaseMapStyleResult, paused = false) {
  const { t } = useTranslation()
  // Profile charts and notices can retain handlers from before the tool changed.
  const pausedRef = useRef(paused)
  useLayoutEffect(() => {
    pausedRef.current = paused
  }, [paused])

  const routePlannerMapRef = useRef<RoutePlannerMapHandle>(null)
  const navigate = useNavigate()
  const location = useLocation()
  // Activated via toolbar button or URL param ?planner=1 (e.g. from RoutesPage)
  const searchParams = new URLSearchParams(location.search)
  const editRouteIDFromURL = searchParams.get('edit_route_id')?.trim() ?? ''
  const [plannerActive, setPlannerActive] = useState(
    () => searchParams.get('planner') === '1' || editRouteIDFromURL !== '',
  )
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

  const planner = useRoutePlanner()
  const { addToast, removeToast, toasts } = useToast()
  const preT0HoverToastRef = useRef<symbol | null>(null)
  useLayoutEffect(() => {
    if (!paused) return
    // Drop reload and migration actions, retaining unrelated notices and errors.
    for (const toast of toasts) {
      if (toast.action && (toast.group === SAVE_TOASTS || toast.group === ROUTE_TOASTS)) removeToast(toast.id)
    }
    preT0HoverToastRef.current = null
  }, [paused, removeToast, toasts])
  const plannerAvailable = featureAvailable(planner.capabilities, 'routing')
  const badRouterAvailable = featureAvailable(planner.capabilities, 'badrouter')
  const routeSuggestionAvailable = featureAvailable(planner.capabilities, 'route_suggestion')
  // Clear URL params after reading them (avoid re-activating on back-navigation)
  useEffect(() => {
    if (searchParams.get('planner') === '1' || searchParams.get('edit_route_id')) {
      navigate('/map', { replace: true })
    }
  }, [])

  // Auto-open planner panel when routing becomes available
  useEffect(() => {
    if (plannerActive) setPlannerPanelOpen(true)
  }, [plannerActive])
  // Load route planner state from navigation state (mount-only: reads initial location.state, then clears it)
  // Handles both editRouteId (from RoutesPage edit button) and plannerRouteDraft (from ActivityDetailPage).
  // Both paths are independent — if somehow both are present, both run before the single navigate clears state.
  useEffect(() => {
    const state = location.state as { editRouteId?: string; plannerRouteDraft?: PlannedRoute } | null
    const editRouteId = state?.editRouteId || editRouteIDFromURL
    let didActivate = false

    if (editRouteId) {
      setPlannerActive(true)
      didActivate = true
      const request = Symbol()
      awaitsRoute.current = request
      setLoadingRoute(true)
      getRoute(editRouteId)
        .then(route => {
          if (awaitsRoute.current !== request) return
          planner.loadRoute(route)
          setFitPending(true)
        })
        .catch(() => {
          if (awaitsRoute.current === request) addToast({ type: 'error', title: t('map.routeLoadFailed'), duration: 0 })
        })
        .finally(() => {
          if (awaitsRoute.current !== request) return
          awaitsRoute.current = null
          setLoadingRoute(false)
        })
    }

    const draft = state?.plannerRouteDraft
    if (draft && draft.waypoints.length >= 2 && draft.segments.length > 0) {
      setPlannerActive(true)
      didActivate = true
      planner.loadRouteDraft(draft)
      setFitPending(true)
    }

    if (didActivate) {
      // Clear location state so back-navigation doesn't re-trigger loading
      navigate('/map', { replace: true, state: null })
    }
    return () => {
      awaitsRoute.current = null
    }
  }, [])

  const { editSession } = planner
  // The dialog was opened for the route planned until now.
  useEffect(() => setShowSaveDialog(false), [editSession])

  // When planner is deactivated: clear route state and hide sub-panels
  const closePlanner = useCallback(() => {
    setPlannerActive(false)
    setPlannerPanelOpen(false)
    setShowSuggestionDialog(false)
    setShowSaveDialog(false)
    setRouteSuggestions(null)
    setSuggestionPartialSearch(false)
    awaitsRoute.current = null
    setLoadingRoute(false)
    planner.close()
  }, [planner, setShowSuggestionDialog])
  const { requestClose, ...discardQuestion } = useDiscardQuestion(planner.hasUnsavedChanges, closePlanner)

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
      moveWaypoint: planner.moveWaypoint,
      removeWaypoint: planner.removeWaypoint,
      insertWaypoint: planner.insertViaWaypoint,
      setWaypointType: (_id: string, _type: import('@/api/routes').RouteWaypoint['type']) => {
        // type assignment is managed automatically by useRoutePlanner
      },
      makeSegmentOffroad: planner.makeSegmentOffroad,
      putSegmentOnWays: planner.putSegmentOnWays,
      updateControlPoint: planner.updateControlPoint,
      insertControlPoint: planner.insertControlPoint,
      removeControlPoint: planner.removeControlPoint,
      highlightedType: highlight.effective,
      isCalculating: planner.isCalculating,
      // Keep dependencies granular. Rebuilding the editor on every planner
      // update would republish all route sources during hover.
    }),
    [
      planner.waypoints,
      planner.segments,
      planner.isCalculating,
      planner.addWaypoint,
      planner.moveWaypoint,
      planner.removeWaypoint,
      planner.insertViaWaypoint,
      planner.makeSegmentOffroad,
      planner.putSegmentOnWays,
      planner.updateControlPoint,
      planner.insertControlPoint,
      planner.removeControlPoint,
      highlight.effective,
    ],
  )

  // Register MapLibre click handlers for route editing
  const drag = useRouteEditor(mapRef, routeEditorState, plannerActive, styleVersion, { paused })
  const dialogOpen = showSaveDialog || showSuggestionDialog || profileDialogOpen || discardQuestion.isAsking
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
    plannerActive,
    canPause,
    plannerPanelOpen,
    togglePlanner,
    scale: planner.scaleEffective,
    hasUnknownVf: Boolean(planner.routeStats?.vf_unknown_ranges?.length),
    dialogOpen,
    undoControls,
    sidebar: {
      planner,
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
      discardQuestion,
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
