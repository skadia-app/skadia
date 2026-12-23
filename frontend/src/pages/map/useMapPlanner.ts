import { useRef, useEffect, useState, useCallback, useMemo } from 'react'
import { useTranslation } from 'react-i18next'
import { useNavigate, useLocation } from 'react-router-dom'
import type { RoutePlannerMapHandle } from '@/components/route-planner/RoutePlannerMap'
import { getRoute, type PlannedRoute, type RouteSuggestion } from '@/api/routes'
import { useRoutePlanner } from '@/hooks/useRoutePlanner'
import { appendCoordinates, segmentsInWaypointOrder } from '@/hooks/routePlanner/geometry'
import { ROUTE_TOASTS } from '@/hooks/routePlanner/useRouteSaving'
import { segmentCoordinates } from '@/hooks/routePlanner/routeAxis'
import {
  bboxForProfileDistRange,
  buildFallbackProfileToCoordMap,
  buildProfileToCoordMap,
  hoverPointAtFraction,
} from '@/hooks/profileToCoordMap'
import { useRouteEditor } from '@/components/route-planner/useRouteEditor'
import { featureAvailable } from '@/lib/deploymentCapabilities'
import { useToast } from '@/lib/toast'
import { useStickyHighlight } from '@/hooks/useStickyHighlight'
import type { UseBaseMapStyleResult } from '@/hooks/useBaseMapStyle'
import type { MapRef } from './mapRef'
import { useRouteDescriptorLayers } from './useRouteDescriptorLayers'
import { useSuggestionLayers } from './useSuggestionLayers'

export function useMapPlanner(mapRef: MapRef, styleVersion: number, catalog: UseBaseMapStyleResult) {
  const { t } = useTranslation()

  const routePlannerMapRef = useRef<RoutePlannerMapHandle>(null)
  const navigate = useNavigate()
  const location = useLocation()
  // Activated via toolbar button or URL param ?planner=1 (e.g. from RoutesPage)
  const searchParams = new URLSearchParams(location.search)
  const editRouteIDFromURL = searchParams.get('edit_route_id')?.trim() ?? ''
  const [plannerActive, setPlannerActive] = useState(
    () => searchParams.get('planner') === '1' || editRouteIDFromURL !== '',
  )
  const [showSuggestionDialog, setShowSuggestionDialog] = useState(false)
  const [showSaveDialog, setShowSaveDialog] = useState(false)
  const [routeSuggestions, setRouteSuggestions] = useState<RouteSuggestion[] | null>(null)
  const [suggestionPartialSearch, setSuggestionPartialSearch] = useState(false)
  const [plannerDraftFitKey, setPlannerDraftFitKey] = useState<string | null>(null)
  const highlight = useStickyHighlight()
  const [plannerPanelOpen, setPlannerPanelOpen] = useState(() => {
    try {
      const saved = localStorage.getItem('skadia-planner-panel-visible')
      return saved !== null ? saved === 'true' : true
    } catch {
      return true
    }
  })

  const planner = useRoutePlanner()
  const { addToast } = useToast()
  const preT0HoverToastRef = useRef<symbol | null>(null)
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
      getRoute(editRouteId)
        .then(route => planner.loadRoute(route))
        .catch(() => addToast({ type: 'error', title: t('map.routeLoadFailed'), duration: 0 }))
    }

    const draft = state?.plannerRouteDraft
    if (draft && draft.waypoints.length >= 2 && draft.segments.length > 0) {
      setPlannerActive(true)
      didActivate = true
      planner.loadRouteDraft(draft)
      setPlannerDraftFitKey(draft.id || draft.name || 'activity-draft')
    }

    if (didActivate) {
      // Clear location state so back-navigation doesn't re-trigger loading
      navigate('/map', { replace: true, state: null })
    }
  }, [])

  const { editSession } = planner
  // The dialog was opened for the route planned until now.
  useEffect(() => setShowSaveDialog(false), [editSession])

  // When planner is deactivated: clear route state and hide sub-panels
  const handlePlannerClose = useCallback(() => {
    setPlannerActive(false)
    setPlannerPanelOpen(false)
    setShowSuggestionDialog(false)
    setShowSaveDialog(false)
    setRouteSuggestions(null)
    setSuggestionPartialSearch(false)
    planner.clear()
  }, [planner])

  const plannerCombinedCoords = useMemo<[number, number][]>(() => {
    const out: GeoJSON.Position[] = []
    for (const segment of segmentsInWaypointOrder(planner.segments, planner.waypoints)) {
      appendCoordinates(out, segmentCoordinates(segment))
    }
    return out as [number, number][]
  }, [planner.segments, planner.waypoints])

  const profileCoordMap = useMemo(
    () =>
      buildProfileToCoordMap(planner.segments, planner.waypoints) ??
      buildFallbackProfileToCoordMap(planner.elevationProfile, plannerCombinedCoords),
    [planner.elevationProfile, planner.segments, planner.waypoints, plannerCombinedCoords],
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
      if (fraction === null) {
        routePlannerMapRef.current?.setHoverPoint(null)
        return
      }
      if (!profileCoordMap) {
        routePlannerMapRef.current?.setHoverPoint(null)
        if (planner.routeSchemaVersion === 0) showPreT0HoverToast()
        return
      }
      const point = hoverPointAtFraction(
        fraction,
        planner.totals.distance_m,
        profileCoordMap.profile,
        profileCoordMap.map,
        profileCoordMap.coords,
      )
      routePlannerMapRef.current?.setHoverPoint(point)
    },
    [planner.routeSchemaVersion, planner.totals.distance_m, profileCoordMap, showPreT0HoverToast],
  )

  const handleProfileBrushZoom = useCallback(
    (startDistM: number, endDistM: number) => {
      if (!profileCoordMap) {
        if (planner.routeSchemaVersion === 0) showPreT0HoverToast()
        return
      }
      const bbox = bboxForProfileDistRange(
        startDistM,
        endDistM,
        profileCoordMap.profile,
        profileCoordMap.map,
        profileCoordMap.coords,
      )
      if (!bbox) return
      routePlannerMapRef.current?.fitBoundsToBBox(bbox, { padding: 48, animate: true, maxZoom: 15 })
    },
    [planner.routeSchemaVersion, profileCoordMap, showPreT0HoverToast],
  )

  const handleProfileBrushReset = useCallback(() => {
    routePlannerMapRef.current?.fitBoundsToFullRoute()
  }, [])
  // Fit map bounds when a saved route is loaded into the planner.
  // The ref tracks which editingRouteId has already been fitted so that
  // subsequent segment updates (waypoint edits, per-segment recomputes) do
  // not re-fit and cause visual jank.  Only the first time a non-null
  // editingRouteId is seen AND segments have geometry triggers fitBounds.
  const lastFittedRouteIdRef = useRef<string | null>(null)
  useEffect(() => {
    if (!planner.editingRouteId) return
    if (planner.editingRouteId === lastFittedRouteIdRef.current) return
    if (!routePlannerMapRef.current) return
    if (plannerCombinedCoords.length === 0) return
    routePlannerMapRef.current.fitBoundsToFullRoute()
    lastFittedRouteIdRef.current = planner.editingRouteId
  }, [planner.editingRouteId, plannerCombinedCoords.length, styleVersion])

  useEffect(() => {
    if (!plannerDraftFitKey) return
    if (!routePlannerMapRef.current) return
    if (plannerCombinedCoords.length === 0) return
    routePlannerMapRef.current.fitBoundsToFullRoute()
    setPlannerDraftFitKey(null)
  }, [plannerDraftFitKey, plannerCombinedCoords.length, styleVersion])
  const { hoveredSuggestion, setHoveredSuggestion } = useSuggestionLayers(mapRef, routeSuggestions, styleVersion)

  // Build RoutePlannerState for useRouteEditor
  const routeEditorState = useMemo(
    () => ({
      waypoints: planner.waypoints,
      segments: planner.segments,
      addWaypoint: (latlng: [number, number]) => void planner.addWaypoint(latlng),
      moveWaypoint: planner.moveWaypoint,
      removeWaypoint: planner.removeWaypoint,
      insertWaypoint: (afterId: string, latlng: [number, number]): string | null => {
        // Find the waypoint after which we insert
        const idx = planner.waypoints.findIndex(w => w.id === afterId)
        if (idx >= 0 && idx < planner.waypoints.length - 1) {
          const newWp: import('@/api/routes').RouteWaypoint = {
            id: crypto.randomUUID(),
            latlng,
            type: 'via',
          }
          // Insert waypoint into the list and remove only the affected segment.
          // Do NOT start calculation here — the point enters drag mode immediately.
          // moveWaypoint (on mouseup) will calculate the 2 flanking segments.
          planner.insertViaWaypoint(afterId, newWp)
          return newWp.id
        } else {
          void planner.addWaypoint(latlng)
          return null
        }
      },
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
  useRouteEditor(mapRef, routeEditorState, plannerActive, styleVersion)
  const summit = useRouteDescriptorLayers({
    mapRef,
    styleVersion,
    catalog,
    planner,
    highlight,
    activeSuggestion: routeSuggestions?.[hoveredSuggestion ?? 0],
  })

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
    plannerPanelOpen,
    togglePlanner,
    scale: planner.scaleEffective,
    hasUnknownVf: Boolean(planner.routeStats?.vf_unknown_ranges?.length),
    dialogOpen: showSaveDialog || showSuggestionDialog,
    sidebar: {
      planner,
      plannerActive,
      plannerPanelOpen,
      togglePlanner,
      badRouterAvailable,
      routeSuggestionAvailable,
      setShowSuggestionDialog,
      setShowSaveDialog,
      handlePlannerClose,
    },
    dialogs: {
      mapRef,
      planner,
      showSuggestionDialog,
      routeSuggestionAvailable,
      setShowSuggestionDialog,
      routeSuggestions,
      setRouteSuggestions,
      suggestionPartialSearch,
      setSuggestionPartialSearch,
      hoveredSuggestion,
      setHoveredSuggestion,
      highlight,
      showSaveDialog,
      setShowSaveDialog,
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
