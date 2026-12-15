import { useRef, useEffect, useState, useCallback, useMemo } from 'react'
import { useTranslation } from 'react-i18next'
import { useQuery, useMutation, useQueryClient } from '@tanstack/react-query'
import { useNavigate, useLocation } from 'react-router-dom'
import * as maplibregl from '@/lib/maplibre'
import MapFilters from '@/components/MapFilters'
import CustomMapsPanel from '@/components/CustomMapsPanel'
import IndoorAssignPanel from '@/components/IndoorAssignPanel'
import ColorPicker from '@/components/ColorPicker'
import { RoutePlannerMap } from '@/components/route-planner/RoutePlannerMap'
import ScaleLegend from '@/components/route-planner/ScaleLegend'
import { getTagBadgeStyle } from '@/lib/tagUtils'
import { displayMapLayerName } from '@/lib/i18nDisplay'
import { fmtDateCompact } from '@/lib/format'
import { displayActivityTitle } from '@/lib/activityTitle'
import { expandSwitch, opacityPercentToFloat } from '@/lib/mapStyles'
import { getTileBaseUrl } from '@/lib/mapRequestTransform'
import { featureAvailable } from '@/lib/deploymentCapabilities'
import { mapLayerStackDiff } from '@/lib/mapLayerStackDiff'
import { useCapabilities } from '@/hooks/useCapabilities'
import { useUserMapLayers, useUserMapLayersMutations } from '@/hooks/useUserMapLayers'
import { LayerPanel } from '@/components/LayerPanel'
import { useLayerOrder } from '@/hooks/useLayerOrder'
import type { MapLayer, UserMapLayer } from '@/api/mapLayers'
import { useCurrentUserId } from '@/providers/UserProvider'
import { useAuthImage } from '@/hooks/useAuthImage'
import { useCoverageOverlays } from '@/hooks/useCoverageOverlays'
import { useModal } from '@/lib/modal'
import { listCustomMaps, listCustomMapMarkers, createCustomMapMarker, updateCustomMapMarker } from '@/api/customMaps'
import { listMapPhotos, type MapPhotoEntry } from '@/api/activityPhotos'
import { apiClient, apiDownload } from '@/api/client'
import AuthenticatedImage from '@/components/AuthenticatedImage'
import { fetchSegments, type Segment } from '@/api/segments'
import { fetchSummitTileVersion } from '@/api/summits'
import {
  fetchTags,
  updateTag,
  mergeTags,
  fetchTagActivities,
  syncTagLocation,
  clearTagCoverImage,
  assignActivitiesToTag,
  type Tag,
  type TagActivity,
} from '@/api/tags'
import { fetchActivity, updateActivity } from '@/api/activities'
import { SegmentsOverlay, segmentNamePopupHtml } from '@/components/map/SegmentsOverlay'
import { findNearbyLocationTag } from '@/lib/geoUtils'
import { enforceRouteLayersOnTop } from '@/lib/mapRouteLayers'
import {
  SUMMITS_LAYER,
  SUMMITS_VISITED_LAYER,
  summitOverlayActive,
  summitOverlayEnabled,
  syncSummitOverlay,
} from '@/lib/summitOverlay'
import { useSystemLayerVisibility } from '@/hooks/useSystemLayerVisibility'
import { registerSummitMarkerImages } from '@/lib/summitMarkers'
import {
  applyOfflinePeakVisibility,
  applySummitLabelStyle,
  shouldHideOfflinePeaks,
  summitLabelColors,
  summitLabelMode,
  summitTextField,
} from '@/lib/summitLabels'
import GeoSearch from '@/components/map/GeoSearch'
import { useGlobalSportSettings } from '@/lib/globalSportSettings'
import { isSupportedLanguage, localeForLanguage, FALLBACK_LANGUAGE } from '@/i18n/languages'
import { useUnitFormatters } from '@/lib/useUnitFormatters'
import { TrackInspectorPopover } from '@/components/map/TrackInspectorPopover'
import { createLocationTagPinElement } from '@/components/map/locationTagPin'
import { DEFAULT_CUSTOM_MAP_COLOR, DEFAULT_TAG_COLOR, safeCssColor } from '@/lib/cssColor'
import { useMapViewport, useMapStyle } from './map/useMapViewport'
import { useMapFilters } from './map/useMapFilters'
import { useMapLayout } from './map/useMapLayout'
import { useMapPlanner } from './map/useMapPlanner'
import { useActivityLayers } from './map/useActivityLayers'
import { useTrackInspector } from './map/useTrackInspector'
import { PlannerSidebar, PlannerDialogs, PlannerProfile } from './map/PlannerPanels'
import { ViewModePicker } from './map/ViewModePicker'
import type { MeData } from '@/api/auth'
import type { MapOverlayState } from '@/lib/mapFilterState'
import { reconcileMapLayerOrder } from './map/mapLayerOrder'

import 'maplibre-gl/dist/maplibre-gl.css'

export type { MapFilterState, MapOverlayState } from '@/lib/mapFilterState'
export type { MapSportColorConfig as SportColorConfig } from '@/lib/mapSportColors'

export type { SportOption } from '@/lib/sportOptions'
export { getAllSportKeys } from '@/lib/sportOptions'

const defaultOverlayState: MapOverlayState = {
  showSummits: false,
  summitsOnlyVisited: false,
  showWaters: false,
  showForests: false,
  showVisitedPois: false,
  showAmenities: false,
  showSegmentsOverlay: false,
}

export default function MapPage() {
  const { t, i18n } = useTranslation()

  const mapRef = useRef<maplibregl.Map | null>(null)
  // Cleanup of the shared summit marker images (missing-image resolver).
  const summitImagesCleanupRef = useRef<(() => void) | null>(null)
  const [styleVersion, setStyleVersion] = useState(0)
  const [isMapTilesLoading, setIsMapTilesLoading] = useState(false)
  const { catalog, baseStyle, setBaseStyle, viewMode, setViewMode, getViewportSnapshot, savedViewport } =
    useMapViewport()
  const { layer: selectedBaseLayer } = catalog
  const {
    filters,
    handleFilterChange,
    segmentFilters,
    setSegmentFilters,
    segmentColors,
    setSegmentColors,
    filterPanelVisible,
    toggleFilters,
  } = useMapFilters()
  const {
    mapRelativeRef,
    topButtonsRef,
    baseStylesFullRowRef,
    viewModeGroupRef,
    searchRef,
    topOverlap,
    baseStylesCollapsed,
  } = useMapLayout()

  const { customColors: globalSportColors, getSportColor } = useGlobalSportSettings()
  const [showCustomMaps, setShowCustomMaps] = useState(false)
  const [showPhotos, setShowPhotos] = useState(false)
  const [showSegments, setShowSegments] = useState(false)
  const navigate = useNavigate()
  const queryClient = useQueryClient()
  const { formatDistanceCompact, options: unitOptions } = useUnitFormatters()
  const activeLocale = localeForLanguage(isSupportedLanguage(i18n.language) ? i18n.language : FALLBACK_LANGUAGE)
  const location = useLocation()
  const {
    baseLayers,
    disabledLayers,
    systemOverlay: systemOverlayLayers,
    style: resolvedBaseStyle,
    flavor: baseFlavor,
  } = catalog
  // Summit label colours follow the resolved base, not the UI theme.
  const summitLabelPaint = useMemo(
    () => summitLabelColors(selectedBaseLayer, baseFlavor),
    [selectedBaseLayer, baseFlavor],
  )
  const { data: caps } = useCapabilities()
  // Overlay re-apply: track the previous stack to compute minimal diffs.
  const prevOverlayStackRef = useRef<MapLayer[]>([])
  // User-custom layers (personal raster overlays) — still fetched separately
  // for the overlay diff pipeline (mapLayerStackDiff) which keeps its own logic.
  const { data: userLayersData } = useUserMapLayers()

  const {
    layerEntries,
    registerIds,
    addUserEntry,
    removeUserEntry,
    moveTo: moveLayerTo,
    changeZone: changeLayerZone,
    applyOrder,
  } = useLayerOrder()

  // Ref-stable handle on applyOrder so effects can call it without taking
  // applyOrder into their dep array (which would cause re-fire loops).
  const applyOrderRef = useRef(applyOrder)
  applyOrderRef.current = applyOrder
  // Track which user_id was last used for each source so changes
  // (for example after loading the /me response) trigger a reload. The summit
  // source also tracks the tile version, see the summit layer effect.
  const lastSummitsSourceKey = useRef<string>('')
  const lastForestsUserId = useRef<string>('')
  const lastPoisUserId = useRef<string>('')
  const [layerMenuOpen, setLayerMenuOpen] = useState(false)
  const [layerPanelOpen, setLayerPanelOpen] = useState(false)
  // Reset panel open state when layout switches between wide and collapsed variants
  useEffect(() => {
    setLayerPanelOpen(false)
  }, [baseStylesCollapsed])
  const route = useMapPlanner(mapRef, styleVersion, catalog)
  const { plannerActive, plannerAvailable, plannerPanelOpen, routePlannerMapRef, plannerCombinedCoords } = route
  // ── System-overlay + user-custom stack re-apply ───────────────────────────
  //
  // Runs whenever the capability-passing system overlay list or user layers change.
  // Uses mapLayerStackDiff to compute minimal add/remove/replace operations so
  // MapLibre only re-fetches tiles for layers that actually changed.
  //
  // applyStackOp is defined inline here to keep this self-contained in MapPage
  // until Task 37 factors it out. Placement: before 'gps-track-line-casing' so
  // system overlays render below GPS tracks.
  useEffect(() => {
    const map = mapRef.current
    if (!map || styleVersion === 0) return

    const BEFORE_ID = map.getLayer('gps-track-line-casing') ? 'gps-track-line-casing' : undefined

    function applyStackOp(op: import('@/lib/mapLayerStackDiff').StackDiffOp) {
      if (!map) return
      const l = op.layer
      if (op.op === 'paint-update') {
        if (map.getLayer(l.key)) {
          try {
            map.setPaintProperty(l.key, 'raster-opacity', opacityPercentToFloat(l.default_opacity ?? 100))
          } catch {
            /* layer might be transient */
          }
        }
        return
      }
      if (op.op === 'remove' || op.op === 'replace') {
        if (map.getLayer(l.key)) map.removeLayer(l.key)
        if (map.getSource(l.key)) map.removeSource(l.key)
      }
      if (op.op === 'add' || op.op === 'replace') {
        if (!map.getSource(l.key)) {
          map.addSource(l.key, {
            type: 'raster',
            tiles: expandSwitch(l.url_template!),
            tileSize: 256,
            attribution: l.attribution ?? '',
            ...(l.min_zoom != null && { minzoom: l.min_zoom }),
            ...(l.max_zoom != null && { maxzoom: l.max_zoom }),
          })
        }
        if (!map.getLayer(l.key)) {
          map.addLayer(
            {
              id: l.key,
              type: 'raster',
              source: l.key,
              paint: { 'raster-opacity': opacityPercentToFloat(l.default_opacity ?? 100) },
            },
            BEFORE_ID,
          )
        }
      }
    }

    // System overlays: role='overlay', enabled=true, capability-passing.
    const sysOverlays = systemOverlayLayers.filter(l => l.enabled && l.source_kind === 'raster_tiles')

    // User-custom raster overlays only: role='overlay', source_kind='raster_tiles'.
    // vector_style user overlays are out of scope — MapLibre style-composition would be
    // needed and is not yet implemented. Base-role user layers are excluded here because
    // they switch the whole map style (handled in the base-style selector, not the diff stack).
    const userOverlays: MapLayer[] = (userLayersData ?? [])
      .filter(ul => ul.enabled && ul.role === 'overlay' && ul.source_kind === 'raster_tiles')
      .map(ul => ({
        id: ul.id,
        key: `user-overlay-${ul.id}`,
        role: 'overlay' as const,
        name: ul.name,
        source_kind: 'raster_tiles' as const,
        url_template: ul.url_template,
        attribution: ul.attribution,
        min_zoom: ul.min_zoom,
        max_zoom: ul.max_zoom,
        default_opacity: ul.default_opacity,
        is_system: false,
        enabled: ul.enabled,
        sort_order: ul.sort_order,
        proxy_through_backend: false,
        created_at: ul.created_at,
        updated_at: ul.updated_at,
      }))

    const next = [...sysOverlays, ...userOverlays]
    const ops = mapLayerStackDiff(prevOverlayStackRef.current, next)
    for (const op of ops) {
      applyStackOp(op)
    }
    prevOverlayStackRef.current = next

    // Re-apply layer ordering whenever overlays were added or replaced.
    // Without this, addLayer's BEFORE_ID anchor (gps-track-line-casing or top-of-stack)
    // wins over the user-controlled order in layerEntries, and overlay positions
    // drift to the top whenever userLayersData refetches (toggles, opacity, etc.).
    // paint-update keeps the layer in place, so no reorder needed.
    if (ops.some(op => op.op === 'add' || op.op === 'replace')) {
      requestAnimationFrame(() => {
        const m = mapRef.current
        if (!m) return
        reconcileMapLayerOrder(m, applyOrderRef.current)
      })
    }
  }, [mapRef, styleVersion, systemOverlayLayers, userLayersData]) // eslint-disable-line react-hooks/exhaustive-deps
  const coverageTilesAvailable = featureAvailable(caps, 'coverage_tiles')
  const {
    coverageState,
    updateComposite,
    toggleLayer: toggleCoverageLayer,
  } = useCoverageOverlays(mapRef.current, styleVersion, coverageTilesAvailable)

  useEffect(() => {
    if (styleVersion === 0 || !coverageTilesAvailable) return
    registerIds('coverage-nature', [
      'coverage-landuse-layer',
      'coverage-forest-layer',
      'coverage-water-layer',
      'coverage-river_proximity-layer',
      'coverage-protected-layer',
    ])
    registerIds('coverage-noise', ['coverage-noise-layer'])
    registerIds('coverage-traffic', ['coverage-urbanization-layer', 'coverage-traffic-layer'])
  }, [styleVersion, coverageTilesAvailable, registerIds])
  const [overlayState, setOverlayState] = useState<MapOverlayState>(() => {
    try {
      const saved = localStorage.getItem('skadia-map-overlays')
      return saved ? { ...defaultOverlayState, ...JSON.parse(saved) } : defaultOverlayState
    } catch {
      return defaultOverlayState
    }
  })

  const updateOverlay = useCallback((key: keyof MapOverlayState, value: boolean) => {
    setOverlayState(prev => {
      const next = { ...prev, [key]: value }
      localStorage.setItem('skadia-map-overlays', JSON.stringify(next))
      return next
    })
  }, [])

  // ── Overlay Picker: per-session enabled + opacity for system overlay layers ──
  // These states shadow what's in the MapLibre GL layer stack (added by the diff
  // pipeline). Callbacks patch the live map directly via setPaintProperty /
  // setLayoutProperty — no re-run of the stack diff is needed.
  const [sysOverlayEnabled, setSysOverlayEnabled] = useState<Record<string, boolean>>({})
  const [sysOverlayOpacity, setSysOverlayOpacity] = useState<Record<string, number>>({})

  const handleToggleSystemOverlay = useCallback((key: string, enabled: boolean) => {
    setSysOverlayEnabled(prev => ({ ...prev, [key]: enabled }))
    const map = mapRef.current
    if (map && map.getLayer(key)) {
      map.setLayoutProperty(key, 'visibility', enabled ? 'visible' : 'none')
    }
  }, [])

  const handleSetSystemOverlayOpacity = useCallback((key: string, opacity: number) => {
    setSysOverlayOpacity(prev => ({ ...prev, [key]: opacity }))
    const map = mapRef.current
    if (map && map.getLayer(key)) {
      map.setPaintProperty(key, 'raster-opacity', opacityPercentToFloat(opacity))
    }
  }, [])

  // User layer mutations for the overlay picker
  const userLayerMutations = useUserMapLayersMutations()
  const userMapLayersUserId = useCurrentUserId()

  const handlePatchUserLayerFromPicker = useCallback(
    (id: number, patch: Partial<{ enabled: boolean; default_opacity: number }>) => {
      const queryKey = ['user-map-layers', userMapLayersUserId] as const
      void queryClient.cancelQueries({ queryKey })
      const optimisticPrev = queryClient.getQueryData<UserMapLayer[]>(queryKey)
      queryClient.setQueryData<UserMapLayer[]>(queryKey, old =>
        (old ?? []).map(l => (l.id === id ? { ...l, ...patch } : l)),
      )
      userLayerMutations.update.mutate({ id, body: patch, optimisticPrev })
    },
    [userLayerMutations.update, queryClient, userMapLayersUserId],
  )

  // Live preview during drag — cache-only, NO network PATCH. The slider's
  // pointer-up handler triggers the single committing PATCH via
  // handlePatchUserLayerFromPicker. At step=5 a 0→100 drag fires 21 onChange
  // events; one PATCH per step trips the backend rate limiter (HTTP 429),
  // and each failed PATCH rolls the cache back to the pre-mutation value,
  // which the controlled slider then visibly snaps to.
  const handleLiveOpacityFromPicker = useCallback(
    (id: number, opacity: number) => {
      queryClient.setQueryData<UserMapLayer[]>(['user-map-layers', userMapLayersUserId], old =>
        (old ?? []).map(l => (l.id === id ? { ...l, default_opacity: opacity } : l)),
      )
    },
    [queryClient, userMapLayersUserId],
  )

  // location.state: activateSegmentsOverlay — for example from SegmentsPage
  useEffect(() => {
    if (location.state?.activateSegmentsOverlay) {
      updateOverlay('showSegmentsOverlay', true)
      // Clear state so back-navigation does not activate it again.
      navigate(location.pathname, { replace: true, state: null })
    }
  }, []) // eslint-disable-line react-hooks/exhaustive-deps
  // System overlay layers from the catalog (raster or vector_style, enabled).
  const sysOverlaysForPicker = systemOverlayLayers.filter(l => l.enabled && l.is_system)
  // User raster overlays only — vector_style overlays are out of scope for overlay use.
  const userOverlaysForPicker = useMemo(
    () => (userLayersData ?? []).filter(ul => ul.role === 'overlay' && ul.source_kind === 'raster_tiles'),
    [userLayersData],
  )

  // Sync user overlay entries into layerOrder
  const layerEntriesRef = useRef(layerEntries)
  layerEntriesRef.current = layerEntries

  useEffect(() => {
    const activeKeys = new Set(userOverlaysForPicker.map(ul => `user-${ul.id}`))
    // Add new (idempotent — addUserEntry is no-op if key exists)
    userOverlaysForPicker.forEach(ul => {
      addUserEntry(`user-${ul.id}`, 'below', [`user-overlay-${ul.id}`])
    })
    // Remove stale entries
    layerEntriesRef.current
      .filter(e => e.key.startsWith('user-') && !activeKeys.has(e.key))
      .forEach(e => removeUserEntry(e.key))
  }, [userOverlaysForPicker, addUserEntry, removeUserEntry])

  const { data: me } = useQuery({ queryKey: ['me'], queryFn: () => apiClient<MeData>('/me'), staleTime: Infinity })
  const currentUserId = me?.user_id ?? ''
  const onStyleReady = useCallback(() => setStyleVersion(v => v + 1), [])
  const { initialMapStyle, handleMapStyleLoad } = useMapStyle(mapRef, catalog, onStyleReady)

  const [highlightedActivityId, setHighlightedActivityId] = useState<string | null>(null)
  const { teleportThresholdM, terraIncognitaData, terraIncognitaFetching } = useActivityLayers({
    mapRef,
    styleVersion,
    applyOrderRef,
    currentUserId,
    filters,
    viewMode,
    highlightedActivityId,
    globalSportColors,
  })
  const [addMarkerModeMapID, setAddMarkerModeMapID] = useState<string | null>(null)
  const [selectedPhoto, setSelectedPhoto] = useState<MapPhotoEntry | null>(null)
  const photoMarkersRef = useRef<maplibregl.Marker[]>([])
  const [segmentBbox, setSegmentBbox] = useState<string>('')
  const segmentPopupRef = useRef<maplibregl.Popup | null>(null)
  // Load custom map data
  const { data: customMaps = [] } = useQuery({
    queryKey: ['custom-maps'],
    queryFn: listCustomMaps,
  })

  // Load all markers for visible maps
  const { data: allMarkers = [] } = useQuery({
    queryKey: [
      'all-custom-map-markers',
      customMaps
        .filter(m => m.is_visible)
        .map(m => m.id)
        .join(','),
    ],
    queryFn: async () => {
      const results = await Promise.all(
        customMaps
          .filter(m => m.is_visible)
          .map(m =>
            listCustomMapMarkers(m.id).then(markers =>
              markers.map(mk => ({
                ...mk,
                mapColor: m.color,
              })),
            ),
          ),
      )
      return results.flat()
    },
    enabled: customMaps.length > 0,
  })

  // Map Photos
  const { data: mapPhotos = [] } = useQuery({
    queryKey: ['map-photos'],
    queryFn: listMapPhotos,
    enabled: showPhotos,
  })

  // Segments
  const { data: segmentRaw } = useQuery({
    queryKey: ['map-segments', segmentBbox],
    queryFn: () => fetchSegments({ ...(segmentBbox ? { bbox: segmentBbox } : {}), include_geojson: true, limit: -1 }),
    enabled: showSegments,
  })
  const segmentData = segmentRaw?.segments ?? []
  // Create marker mutation
  const createMarkerMutation = useMutation({
    mutationFn: ({ mapID, lat, lng, name }: { mapID: string; lat: number; lng: number; name: string }) =>
      createCustomMapMarker(mapID, { name, lat, lng }),
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: ['all-custom-map-markers'] })
      queryClient.invalidateQueries({ queryKey: ['custom-maps'] })
      queryClient.invalidateQueries({ queryKey: ['custom-map-markers'] })
    },
  })
  // ── Custom Map Marker-Layer ──────────────────────────────────────────────
  useEffect(() => {
    const map = mapRef.current
    if (!map || styleVersion === 0) return

    // Remove old marker layers
    if (map.getLayer('custom-markers-labels')) map.removeLayer('custom-markers-labels')
    if (map.getLayer('custom-markers-circles')) map.removeLayer('custom-markers-circles')
    if (map.getSource('custom-markers')) map.removeSource('custom-markers')

    if (!showCustomMaps || allMarkers.length === 0) return

    const geojson: GeoJSON.FeatureCollection = {
      type: 'FeatureCollection',
      features: allMarkers.map(mk => ({
        type: 'Feature',
        geometry: { type: 'Point', coordinates: [mk.lng, mk.lat] },
        properties: {
          id: mk.id,
          name: mk.name,
          color: safeCssColor(mk.color, safeCssColor(mk.mapColor, DEFAULT_CUSTOM_MAP_COLOR)),
          map_id: mk.map_id,
        },
      })),
    }

    map.addSource('custom-markers', { type: 'geojson', data: geojson })

    map.addLayer({
      id: 'custom-markers-circles',
      type: 'circle',
      source: 'custom-markers',
      paint: {
        'circle-radius': 8,
        'circle-color': ['get', 'color'],
        'circle-stroke-width': 2,
        'circle-stroke-color': '#ffffff',
      },
    })

    map.addLayer({
      id: 'custom-markers-labels',
      type: 'symbol',
      source: 'custom-markers',
      layout: {
        'text-field': ['get', 'name'],
        'text-font': ['Noto Sans Regular'],
        'text-size': 11,
        'text-offset': [0, 1.5],
        'text-anchor': 'top',
      },
      paint: {
        'text-color': '#1a1a1a',
        'text-halo-color': '#ffffff',
        'text-halo-width': 2,
      },
    })
  }, [showCustomMaps, allMarkers, styleVersion]) // eslint-disable-line react-hooks/exhaustive-deps

  // ── Custom Map Marker Drag ────────────────────────────────────────────
  useEffect(() => {
    const map = mapRef.current
    if (!map || !showCustomMaps) return

    let dragging: { id: string; mapId: string } | null = null

    function onMouseDown(e: maplibregl.MapLayerMouseEvent) {
      const f = e.features?.[0]
      if (!f) return
      e.preventDefault()
      dragging = { id: f.properties?.id as string, mapId: f.properties?.map_id as string }
      map!.getCanvas().style.cursor = 'grabbing'
      map!.dragPan.disable()
    }

    function onMouseMove(e: maplibregl.MapMouseEvent) {
      if (!dragging) return
      const src = map!.getSource('custom-markers') as maplibregl.GeoJSONSource | undefined
      if (!src) return
      const { lng, lat } = e.lngLat
      // Update GeoJSON feature position in real-time
      const geojson: GeoJSON.FeatureCollection = {
        type: 'FeatureCollection',
        features: allMarkers.map(mk => ({
          type: 'Feature' as const,
          geometry: {
            type: 'Point' as const,
            coordinates: mk.id === dragging!.id ? [lng, lat] : [mk.lng, mk.lat],
          },
          properties: {
            id: mk.id,
            name: mk.name,
            color: safeCssColor(mk.color, safeCssColor(mk.mapColor, DEFAULT_CUSTOM_MAP_COLOR)),
            map_id: mk.map_id,
          },
        })),
      }
      src.setData(geojson)
    }

    function onMouseUp(e: maplibregl.MapMouseEvent) {
      if (!dragging) return
      const { lng, lat } = e.lngLat
      const d = dragging
      dragging = null
      map!.getCanvas().style.cursor = ''
      map!.dragPan.enable()
      updateCustomMapMarker(d.mapId, d.id, { lat, lng })
        .then(() => {
          queryClient.invalidateQueries({ queryKey: ['all-custom-map-markers'] })
          queryClient.invalidateQueries({ queryKey: ['custom-map-markers', d.mapId] })
        })
        .catch(() => {
          /* silent */
        })
    }

    map.on('mousedown', 'custom-markers-circles', onMouseDown)
    map.on('mousemove', onMouseMove)
    map.on('mouseup', onMouseUp)
    map.on('mouseenter', 'custom-markers-circles', () => {
      if (!dragging) map.getCanvas().style.cursor = 'grab'
    })
    map.on('mouseleave', 'custom-markers-circles', () => {
      if (!dragging) map.getCanvas().style.cursor = ''
    })

    return () => {
      map.off('mousedown', 'custom-markers-circles', onMouseDown)
      map.off('mousemove', onMouseMove)
      map.off('mouseup', onMouseUp)
    }
  }, [showCustomMaps, allMarkers, styleVersion]) // eslint-disable-line react-hooks/exhaustive-deps

  // ── Click handler for adding markers ─────────────────────────────────────
  const { openPromptModal } = useModal()

  useEffect(() => {
    const map = mapRef.current
    if (!map) return
    if (!addMarkerModeMapID) {
      map.getCanvas().style.cursor = ''
      return
    }
    map.getCanvas().style.cursor = 'crosshair'

    function handleClick(e: maplibregl.MapMouseEvent) {
      if (!addMarkerModeMapID) return
      const { lng, lat } = e.lngLat

      openPromptModal({
        title: t('map.markerPrompt.title'),
        placeholder: t('map.markerPrompt.placeholder'),
        onConfirm: async name => {
          if (name.trim()) {
            createMarkerMutation.mutate({ mapID: addMarkerModeMapID, lat, lng, name })
          }
          setAddMarkerModeMapID(null)
          map!.getCanvas().style.cursor = ''
        },
        onCancel: () => {
          setAddMarkerModeMapID(null)
          map!.getCanvas().style.cursor = ''
        },
      })
    }

    map.on('click', handleClick)
    return () => {
      map.off('click', handleClick)
      map.getCanvas().style.cursor = ''
    }
  }, [addMarkerModeMapID, openPromptModal]) // eslint-disable-line react-hooks/exhaustive-deps

  // ── Photo Markers ──────────────────────────────────────────────────────
  useEffect(() => {
    const map = mapRef.current
    if (!map) return

    // Remove old photo markers
    photoMarkersRef.current.forEach(m => m.remove())
    photoMarkersRef.current = []

    if (!showPhotos || mapPhotos.length === 0) return

    mapPhotos.forEach(photo => {
      const el = document.createElement('div')
      el.style.cssText = `
        width: 48px; height: 48px;
        border-radius: 4px;
        border: 2px solid white;
        box-shadow: 0 2px 4px rgba(0,0,0,0.3);
        overflow: hidden;
        cursor: pointer;
        background: #333;
      `
      const img = document.createElement('img')
      img.style.cssText = 'width: 100%; height: 100%; object-fit: cover;'
      apiDownload(photo.thumb_url)
        .then(({ blob }) => {
          const blobUrl = URL.createObjectURL(blob)
          img.src = blobUrl
          img.addEventListener('load', () => URL.revokeObjectURL(blobUrl), { once: true })
        })
        .catch(() => {
          /* thumbnail load failed — marker shows background color */
        })
      el.appendChild(img)

      el.addEventListener('click', e => {
        e.stopPropagation()
        setSelectedPhoto(photo)
      })

      const marker = new maplibregl.Marker({ element: el }).setLngLat([photo.lng, photo.lat]).addTo(map)

      photoMarkersRef.current.push(marker)
    })

    return () => {
      photoMarkersRef.current.forEach(m => m.remove())
      photoMarkersRef.current = []
    }
  }, [showPhotos, mapPhotos, styleVersion]) // eslint-disable-line react-hooks/exhaustive-deps

  // Location Tags
  const locationTagMarkersRef = useRef<maplibregl.Marker[]>([])
  const snapMarkerRef = useRef<{ marker: maplibregl.Marker; el: HTMLElement } | null>(null)
  const snapClearTimerRef = useRef<ReturnType<typeof setTimeout> | null>(null)
  const [selectedLocationTagId, setSelectedLocationTagId] = useState<string | null>(null)
  const [tagActivitiesLoading, setTagActivitiesLoading] = useState(false)
  const [tagActivities, setTagActivities] = useState<TagActivity[]>([])
  const [tagActivitiesVersion, setTagActivitiesVersion] = useState(0)
  const [newLocationPick, setNewLocationPick] = useState<{
    name: string
    color: string
    activityIDs: string[]
    dropLngLat?: { lng: number; lat: number }
  } | null>(null)
  const [showIndoorAssign, setShowIndoorAssign] = useState(false)
  const locationTagsRef = useRef<Tag[]>([])
  // Drag-to-merge: dialog state
  const [tagMergeDialog, setTagMergeDialog] = useState<{
    draggedTag: Tag
    nearbyTag: Tag
    marker: maplibregl.Marker
    originalLngLat: { lng: number; lat: number }
  } | null>(null)
  const locationSyncTimersRef = useRef<Map<string, ReturnType<typeof setTimeout>>>(new Map())

  // Cleanup locationSyncTimers on unmount
  useEffect(
    () => () => {
      locationSyncTimersRef.current.forEach(t => clearTimeout(t))
    },
    [],
  )
  // Location Tags
  const { data: allTags = [] } = useQuery({
    queryKey: ['tags'],
    queryFn: fetchTags,
    enabled: true,
  })
  const locationTags = useMemo(() => allTags.filter(t => t.lat != null && t.lng != null), [allTags])
  locationTagsRef.current = locationTags

  // Derive selected tag from fresh query data to avoid stale state
  const selectedLocationTag = selectedLocationTagId
    ? (locationTags.find(t => t.id === selectedLocationTagId) ?? null)
    : null
  const coverImageBlobUrl = useAuthImage(
    selectedLocationTag?.cover_file_id ? `/api/v1/tags/${selectedLocationTag.id}/cover` : undefined,
  )

  const updateTagLocationMutation = useMutation({
    mutationFn: ({ id, lat, lng }: { id: string; lat: number; lng: number }) => updateTag(id, { lat, lng }),
    onSuccess: updatedTag => {
      // Optimistic update already done on dragend; sync with server response
      queryClient.setQueryData<Tag[]>(['tags'], prev =>
        prev ? prev.map(t => (t.id === updatedTag.id ? updatedTag : t)) : prev,
      )
    },
  })

  const mergeTagMutation = useMutation({
    mutationFn: ({ targetId, sourceId }: { targetId: string; sourceId: string }) => mergeTags(targetId, sourceId),
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: ['tags'] })
      setTagMergeDialog(null)
    },
  })
  // ── Location Tag Markers ────────────────────────────────────────────────
  useEffect(() => {
    const map = mapRef.current
    if (!map) return

    // Remove old location markers
    locationTagMarkersRef.current.forEach(m => m.remove())
    locationTagMarkersRef.current = []

    if (!filters.showLocationTags || locationTags.length === 0) return

    locationTags.forEach(tag => {
      if (tag.lat == null || tag.lng == null) return

      const { el, inner } = createLocationTagPinElement({
        id: tag.id,
        name: tag.name,
        color: tag.color,
        activity_count: tag.activity_count,
        hasZone: tag.zone != null,
      })

      el.addEventListener('click', e => {
        e.stopPropagation()
        setSelectedLocationTagId(tag.id)
      })

      const marker = new maplibregl.Marker({ element: el, draggable: true, anchor: 'bottom' })
        .setLngLat([tag.lng, tag.lat])
        .addTo(map)

      // Remember the position at drag start so we can roll back on merge-cancel
      let originalLngLat = { lng: tag.lng, lat: tag.lat }
      marker.on('dragstart', () => {
        const pos = marker.getLngLat()
        originalLngLat = { lng: pos.lng, lat: pos.lat }
      })

      marker.on('dragend', () => {
        const { lat, lng } = marker.getLngLat()

        // Check for a nearby location tag within 60 m (excluding self)
        const others = locationTagsRef.current.filter(t => t.id !== tag.id)
        const nearby = findNearbyLocationTag(lat, lng, others, 60)

        if (nearby) {
          // Show merge-confirmation dialog; do NOT save new position yet
          setTagMergeDialog({ draggedTag: tag, nearbyTag: nearby, marker, originalLngLat })
        } else {
          // Normal position update
          queryClient.setQueryData<Tag[]>(['tags'], prev =>
            prev ? prev.map(t => (t.id === tag.id ? { ...t, lat, lng } : t)) : prev,
          )
          updateTagLocationMutation.mutate({ id: tag.id, lat, lng })
          // Debounced sync (3s): transfer location_lat/location_lng to linked activities
          const existing = locationSyncTimersRef.current.get(tag.id)
          if (existing) clearTimeout(existing)
          const timer = setTimeout(() => {
            locationSyncTimersRef.current.delete(tag.id)
            syncTagLocation(tag.id).catch(() => {})
          }, 3000)
          locationSyncTimersRef.current.set(tag.id, timer)
        }
      })

      // Drop activities directly on the marker (marker sits in the DOM above the canvas,
      // so the canvas drop handler is not reached when the cursor is exactly on the pin).
      el.addEventListener('dragover', e => {
        if (!e.dataTransfer?.types.includes('application/skadia-activities')) return
        e.preventDefault()
        e.stopPropagation()
        if (e.dataTransfer) e.dataTransfer.dropEffect = 'copy'
        // Cancel debounce timer (prevents flicker when the cursor moves between canvas and marker)
        if (snapClearTimerRef.current) {
          clearTimeout(snapClearTimerRef.current)
          snapClearTimerRef.current = null
        }
        if (!snapMarkerRef.current || snapMarkerRef.current.el !== el) {
          if (snapMarkerRef.current) {
            const prev = snapMarkerRef.current.el.firstElementChild as HTMLElement | null
            if (prev) {
              prev.style.scale = ''
              prev.style.transition = ''
            }
          }
          inner.style.transition = 'scale 0.15s ease'
          inner.style.scale = '1.35'
          snapMarkerRef.current = { marker, el }
        }
      })
      el.addEventListener('dragleave', _e => {
        // Only clear with debounce — canvas-dragover may follow immediately.
        if (snapClearTimerRef.current) clearTimeout(snapClearTimerRef.current)
        snapClearTimerRef.current = setTimeout(() => {
          if (snapMarkerRef.current?.el === el) {
            inner.style.scale = ''
            inner.style.transition = ''
            snapMarkerRef.current = null
          }
          snapClearTimerRef.current = null
        }, 120)
      })
      el.addEventListener('drop', async e => {
        e.preventDefault()
        e.stopPropagation()
        inner.style.scale = ''
        inner.style.transition = ''
        const raw = e.dataTransfer?.getData('application/skadia-activities')
        if (!raw) return
        let activityIDs: string[]
        try {
          activityIDs = JSON.parse(raw)
        } catch {
          return
        }
        try {
          await assignActivitiesToTag(tag.id, activityIDs)
          queryClient.invalidateQueries({ queryKey: ['activities'] })
          queryClient.invalidateQueries({ queryKey: ['unlocated-activities'] })
          queryClient.invalidateQueries({ queryKey: ['tags'] })
          syncTagLocation(tag.id).catch(() => {})
          setTagActivitiesVersion(v => v + 1)
        } catch (err) {
          console.error('assignActivitiesToTag fehlgeschlagen:', err)
        }
        setShowIndoorAssign(false)
        // Pulse
        inner.style.transition = 'scale 0.15s ease'
        inner.style.scale = '1.5'
        setTimeout(() => {
          inner.style.scale = '1.0'
        }, 150)
        setTimeout(() => {
          inner.style.transition = ''
          inner.style.scale = ''
        }, 400)
      })

      locationTagMarkersRef.current.push(marker)
    })

    return () => {
      locationTagMarkersRef.current.forEach(m => m.remove())
      locationTagMarkersRef.current = []
    }
  }, [filters.showLocationTags, locationTags, styleVersion]) // eslint-disable-line react-hooks/exhaustive-deps

  // ── Drop location: name dialog + direct creation ─────────────────────────
  const [dropNameInput, setDropNameInput] = useState('')
  const [dropColorInput, setDropColorInput] = useState('#f97316')
  const isDropMode = !!newLocationPick?.dropLngLat

  async function handleDropConfirm() {
    if (!newLocationPick?.dropLngLat || !dropNameInput.trim()) return
    const { lng, lat } = newLocationPick.dropLngLat
    const { createTag } = await import('@/api/tags')
    try {
      const newTag = await createTag({
        name: dropNameInput.trim(),
        color: dropColorInput,
        lat,
        lng,
      })
      if (newLocationPick.activityIDs.length > 0) {
        await Promise.all(
          newLocationPick.activityIDs.map(async actId => {
            try {
              const act = await fetchActivity(actId)
              const currentTags = act.tags ?? []
              if (!currentTags.includes(newTag.name)) {
                await updateActivity(actId, { tags: [...currentTags, newTag.name] })
              }
            } catch {
              /* ignore per-activity errors */
            }
          }),
        )
      }
      queryClient.invalidateQueries({ queryKey: ['tags'] })
      queryClient.invalidateQueries({ queryKey: ['activities'] })
      queryClient.invalidateQueries({ queryKey: ['unlocated-activities'] })
      syncTagLocation(newTag.id).catch(() => {})
      setSelectedLocationTagId(newTag.id) // auto-open popup
    } catch (err) {
      console.error('Failed to create location tag from drop:', err)
    }
    setNewLocationPick(null)
    setDropNameInput('')
    setDropColorInput('#f97316')
  }

  // ── Crosshair mode for new location tag ──────────────────────────────────
  useEffect(() => {
    const map = mapRef.current
    if (!map) return
    // Skip crosshair mode when in drop mode (coordinates already known)
    if (!newLocationPick || newLocationPick.dropLngLat) {
      map.getCanvas().style.cursor = ''
      return
    }
    map.getCanvas().style.cursor = 'crosshair'

    async function handleLocationClick(e: maplibregl.MapMouseEvent) {
      if (!newLocationPick) return
      const { lat, lng } = e.lngLat
      const { createTag } = await import('@/api/tags')

      try {
        // Create the new location tag with coordinates
        const newTag = await createTag({
          name: newLocationPick.name,
          color: newLocationPick.color,
          lat,
          lng,
        })

        // Tag all selected activities
        if (newLocationPick.activityIDs.length > 0) {
          await Promise.all(
            newLocationPick.activityIDs.map(async actId => {
              try {
                const act = await fetchActivity(actId)
                const currentTags = act.tags ?? []
                if (!currentTags.includes(newTag.name)) {
                  await updateActivity(actId, { tags: [...currentTags, newTag.name] })
                }
              } catch {
                /* ignore per-activity errors */
              }
            }),
          )
        }

        queryClient.invalidateQueries({ queryKey: ['tags'] })
        queryClient.invalidateQueries({ queryKey: ['activities'] })
        syncTagLocation(newTag.id).catch(() => {})
      } catch (err) {
        console.error('Failed to create location tag:', err)
      }

      setNewLocationPick(null)
      map!.getCanvas().style.cursor = ''
    }

    map.on('click', handleLocationClick)
    return () => {
      map.off('click', handleLocationClick)
      map.getCanvas().style.cursor = ''
    }
  }, [newLocationPick]) // eslint-disable-line react-hooks/exhaustive-deps

  // ── Canvas drag listener: drag activities onto the map (indoor tagging) ───
  // Bind directly to the MapLibre canvas because React onDrop on the container div
  // is blocked by the canvas (MapLibre catches pointer events).
  // locationTagsRef always holds the current state (no stale closure issue).
  useEffect(() => {
    const map = mapRef.current
    if (!map) return

    const canvas = map.getCanvas()

    function clearSnapNow() {
      if (snapClearTimerRef.current) {
        clearTimeout(snapClearTimerRef.current)
        snapClearTimerRef.current = null
      }
      if (snapMarkerRef.current) {
        const innerEl = snapMarkerRef.current.el.firstElementChild as HTMLElement | null
        if (innerEl) {
          innerEl.style.scale = ''
          innerEl.style.transition = ''
        }
        snapMarkerRef.current = null
      }
    }

    function scheduleSnapClear() {
      if (snapClearTimerRef.current) clearTimeout(snapClearTimerRef.current)
      snapClearTimerRef.current = setTimeout(clearSnapNow, 120)
    }

    function applySnap(markerEntry: maplibregl.Marker, markerEl: HTMLElement) {
      if (snapClearTimerRef.current) {
        clearTimeout(snapClearTimerRef.current)
        snapClearTimerRef.current = null
      }
      // Clear old snap if different marker
      if (snapMarkerRef.current && snapMarkerRef.current.el !== markerEl) {
        const prevInner = snapMarkerRef.current.el.firstElementChild as HTMLElement | null
        if (prevInner) {
          prevInner.style.scale = ''
          prevInner.style.transition = ''
        }
        snapMarkerRef.current = null
      }
      if (!snapMarkerRef.current) {
        const innerEl = markerEl.firstElementChild as HTMLElement | null
        if (innerEl) {
          innerEl.style.transition = 'scale 0.15s ease'
          innerEl.style.scale = '1.35'
        }
        snapMarkerRef.current = { marker: markerEntry, el: markerEl }
      }
    }

    // Pixel radius for snap (zoom-independent)
    const SNAP_PX = 60

    function findNearbyMarkerByPixel(cursorX: number, cursorY: number): maplibregl.Marker | null {
      const map = mapRef.current
      if (!map) return null
      let nearest: maplibregl.Marker | null = null
      let nearestDist = Infinity
      for (const m of locationTagMarkersRef.current) {
        const tagId = m.getElement().dataset.tagId
        const tag = locationTagsRef.current.find(t => t.id === tagId)
        if (!tag?.lat || !tag?.lng) continue
        const px = map.project([tag.lng, tag.lat])
        const d = Math.hypot(px.x - cursorX, px.y - cursorY)
        if (d < SNAP_PX && d < nearestDist) {
          nearest = m
          nearestDist = d
        }
      }
      return nearest
    }

    function onCanvasDragOver(e: DragEvent) {
      if (!e.dataTransfer?.types.includes('application/skadia-activities')) return
      e.preventDefault()
      if (e.dataTransfer) e.dataTransfer.dropEffect = 'copy'

      const rect = canvas.getBoundingClientRect()
      const cursorX = e.clientX - rect.left
      const cursorY = e.clientY - rect.top

      const markerEntry = findNearbyMarkerByPixel(cursorX, cursorY)
      if (markerEntry) {
        applySnap(markerEntry, markerEntry.getElement())
      } else {
        scheduleSnapClear()
      }
    }

    function onCanvasDragLeave() {
      scheduleSnapClear()
    }

    async function onCanvasDrop(e: DragEvent) {
      e.preventDefault()
      // Clear magnetic snap visual
      clearSnapNow()
      const raw = e.dataTransfer?.getData('application/skadia-activities')
      if (!raw) return
      let activityIDs: string[]
      try {
        activityIDs = JSON.parse(raw)
      } catch {
        return
      }
      const rect = canvas.getBoundingClientRect()
      const cursorX = e.clientX - rect.left
      const cursorY = e.clientY - rect.top

      // Pixel-based snap check (zoom-independent)
      const nearbyMarker = findNearbyMarkerByPixel(cursorX, cursorY)
      if (nearbyMarker) {
        const tagId = nearbyMarker.getElement().dataset.tagId!
        try {
          await assignActivitiesToTag(tagId, activityIDs)
          queryClient.invalidateQueries({ queryKey: ['activities'] })
          queryClient.invalidateQueries({ queryKey: ['unlocated-activities'] })
          queryClient.invalidateQueries({ queryKey: ['tags'] })
          syncTagLocation(tagId).catch(() => {})
          setTagActivitiesVersion(v => v + 1)
        } catch (err) {
          console.error('assignActivitiesToTag fehlgeschlagen:', err)
        }
        setShowIndoorAssign(false)
        // Pulse animation on successful drop
        const markerEl = nearbyMarker.getElement()
        const innerEl = markerEl.firstElementChild as HTMLElement | null
        if (innerEl) {
          innerEl.style.transition = 'scale 0.15s ease'
          innerEl.style.scale = '1.5'
          setTimeout(() => {
            innerEl.style.scale = '1.0'
          }, 150)
          setTimeout(() => {
            innerEl.style.transition = ''
            innerEl.style.scale = ''
          }, 400)
        }
      } else {
        // No nearby pin → create a new location
        const lngLat = mapRef.current?.unproject([cursorX, cursorY])
        if (!lngLat) return
        setShowIndoorAssign(false)
        setNewLocationPick({
          name: '',
          color: '#f97316',
          activityIDs,
          dropLngLat: { lng: lngLat.lng, lat: lngLat.lat },
        })
      }
    }

    canvas.addEventListener('dragover', onCanvasDragOver)
    canvas.addEventListener('dragleave', onCanvasDragLeave)
    canvas.addEventListener('drop', onCanvasDrop)
    return () => {
      canvas.removeEventListener('dragover', onCanvasDragOver)
      canvas.removeEventListener('dragleave', onCanvasDragLeave)
      canvas.removeEventListener('drop', onCanvasDrop)
    }
  }, []) // eslint-disable-line react-hooks/exhaustive-deps

  // Load activities for the selected location tag popup
  useEffect(() => {
    if (!selectedLocationTagId) {
      setTagActivities([])
      setTagActivitiesLoading(false)
      return
    }
    let cancelled = false
    setTagActivitiesLoading(true)
    fetchTagActivities(selectedLocationTagId)
      .then(acts => {
        if (!cancelled) setTagActivities(acts)
      })
      .catch(() => {
        if (!cancelled) setTagActivities([])
      })
      .finally(() => {
        if (!cancelled) setTagActivitiesLoading(false)
      })
    return () => {
      cancelled = true
    }
  }, [selectedLocationTagId, tagActivitiesVersion])

  // Location tag popup: gallery state + photo loading
  const [tagPhotos, setTagPhotos] = useState<import('@/api/activityPhotos').ActivityPhoto[]>([])
  const [tagGalleryOpen, setTagGalleryOpen] = useState(false)
  const [tagGallerySelectMode, setTagGallerySelectMode] = useState(false)
  const [tagLightboxPhoto, setTagLightboxPhoto] = useState<string | null>(null)

  useEffect(() => {
    if (!selectedLocationTagId || tagActivities.length === 0) {
      setTagPhotos([])
      return
    }
    Promise.all(
      tagActivities.map(act => import('@/api/activityPhotos').then(m => m.listActivityPhotos(act.id)).catch(() => [])),
    ).then(results => setTagPhotos(results.flat()))
  }, [selectedLocationTagId, tagActivities])

  const inspector = useTrackInspector({
    mapRef,
    styleVersion,
    filters,
    teleportThresholdM,
    setHighlightedActivityId,
    enabled: viewMode === 'tracks' && !plannerActive && !addMarkerModeMapID && !showIndoorAssign && !newLocationPick,
  })
  // ── Segment Layer ──────────────────────────────────────────────────────
  useEffect(() => {
    const map = mapRef.current
    if (!map || styleVersion === 0) return

    // Cleanup old segment layers
    if (map.getLayer('segment-direction-arrows')) map.removeLayer('segment-direction-arrows')
    if (map.getSource('segments-tracks')) map.removeSource('segments-tracks')
    if (map.getLayer('segments-lines')) map.removeLayer('segments-lines')
    if (map.getSource('segments-geojson')) map.removeSource('segments-geojson')
    if (segmentPopupRef.current) {
      segmentPopupRef.current.remove()
      segmentPopupRef.current = null
    }

    if (!showSegments || segmentData.length === 0) return

    // Build GeoJSON point features from segments that have coordinate data
    const features: GeoJSON.Feature[] = segmentData
      .filter((s: Segment) => {
        const meta = s.segment_type_meta as Record<string, unknown> | undefined
        return meta && typeof meta.start_lat === 'number' && typeof meta.start_lng === 'number'
      })
      .map((s: Segment) => {
        const meta = s.segment_type_meta as Record<string, unknown>
        return {
          type: 'Feature' as const,
          geometry: {
            type: 'Point' as const,
            coordinates: [meta.start_lng as number, meta.start_lat as number],
          },
          properties: {
            id: s.id,
            name: s.name,
            sport_group: s.sport_group,
            distance_m: s.distance_m ?? 0,
            effort_count: s.effort_count,
          },
        }
      })

    if (features.length === 0) return

    const SEGMENT_COLORS: Record<string, string> = {
      bike: '#F97316',
      foot: '#22C55E',
      swim: '#06B6D4',
      ski: '#3B82F6',
      paddle: '#3B82F6',
      generic: '#6B7280',
    }

    map.addSource('segments-geojson', {
      type: 'geojson',
      data: { type: 'FeatureCollection', features },
    })

    map.addLayer({
      id: 'segments-lines',
      type: 'circle',
      source: 'segments-geojson',
      paint: {
        'circle-radius': 7,
        'circle-color': [
          'match',
          ['get', 'sport_group'],
          'bike',
          SEGMENT_COLORS.bike,
          'foot',
          SEGMENT_COLORS.foot,
          'swim',
          SEGMENT_COLORS.swim,
          'ski',
          SEGMENT_COLORS.ski,
          'paddle',
          SEGMENT_COLORS.paddle,
          SEGMENT_COLORS.generic,
        ] as maplibregl.ExpressionSpecification,
        'circle-stroke-width': 2,
        'circle-stroke-color': '#ffffff',
        'circle-opacity': 0.9,
      },
    })
    // Wave 3, Fix 5: bring route layers back to the top.
    enforceRouteLayersOnTop(map)

    // Build LineString features for direction arrows (segments with track_geojson)
    const trackFeatures: GeoJSON.Feature[] = segmentData
      .filter((s: Segment) => !!s.track_geojson)
      .reduce<GeoJSON.Feature[]>((acc, s: Segment) => {
        let geometry: GeoJSON.Geometry
        try {
          geometry = JSON.parse(s.track_geojson!) as GeoJSON.Geometry
        } catch {
          return acc
        }
        acc.push({
          type: 'Feature' as const,
          geometry,
          properties: {
            id: s.id,
            name: s.name,
            sport_group: s.sport_group,
          },
        })
        return acc
      }, [])

    if (trackFeatures.length > 0) {
      map.addSource('segments-tracks', {
        type: 'geojson',
        data: { type: 'FeatureCollection', features: trackFeatures },
      })

      // Register arrow icon and add symbol layer for direction arrows.
      const arrowSVG = `<svg xmlns="http://www.w3.org/2000/svg" width="20" height="20" viewBox="0 0 20 20"><path d="M10 3 L16 17 L10 13 L4 17 Z" fill="white" opacity="0.9"/></svg>`
      const arrowImg = new Image(20, 20)
      arrowImg.src = 'data:image/svg+xml,' + encodeURIComponent(arrowSVG)
      arrowImg.onload = () => {
        if (!map.hasImage('segment-arrow')) {
          map.addImage('segment-arrow', arrowImg)
        }
        if (!map.getLayer('segment-direction-arrows')) {
          map.addLayer({
            id: 'segment-direction-arrows',
            type: 'symbol',
            source: 'segments-tracks',
            layout: {
              'symbol-placement': 'line',
              'symbol-spacing': 120,
              'icon-image': 'segment-arrow',
              'icon-size': 0.7,
              'icon-allow-overlap': true,
              'icon-rotation-alignment': 'map',
            },
            paint: {
              'icon-opacity': 0.75,
            },
          })
          // Wave 3, Fix 5: bring route layers back to the top.
          enforceRouteLayersOnTop(map)
        }
      }
    }

    // Hover tooltip
    const popup = new maplibregl.Popup({
      closeButton: false,
      closeOnClick: false,
      offset: 12,
    })
    segmentPopupRef.current = popup

    map.on('mouseenter', 'segments-lines', e => {
      map.getCanvas().style.cursor = 'pointer'
      if (e.features?.[0]) {
        const coords = (e.features[0].geometry as GeoJSON.Point).coordinates.slice() as [number, number]
        const name = e.features[0].properties?.name ?? ''
        popup.setLngLat(coords).setHTML(segmentNamePopupHtml(name)).addTo(map)
      }
    })

    map.on('mouseleave', 'segments-lines', () => {
      map.getCanvas().style.cursor = ''
      popup.remove()
    })
  }, [showSegments, segmentData, styleVersion]) // eslint-disable-line react-hooks/exhaustive-deps

  // ── Update segment bbox on map move ────────────────────────────────────
  useEffect(() => {
    const map = mapRef.current
    if (!map || !showSegments) return

    function updateBbox() {
      const bounds = map!.getBounds()
      const bbox = `${bounds.getWest().toFixed(6)},${bounds.getSouth().toFixed(6)},${bounds.getEast().toFixed(6)},${bounds.getNorth().toFixed(6)}`
      setSegmentBbox(bbox)
    }

    updateBbox()
    map.on('moveend', updateBbox)
    return () => {
      map.off('moveend', updateBbox)
    }
  }, [showSegments]) // eslint-disable-line react-hooks/exhaustive-deps
  // The summit tiles carry the user's visited state and are cached by URL, so the
  // URL includes a version that changes when the user's summit visits change.
  // The layer waits until the lookup has settled; a failed lookup only means
  // the URL has no version.
  const { visibility: systemLayerVisibility } = useSystemLayerVisibility()
  // The admin can disable the summits layer (layer visibility config) while
  // the user's saved overlay state still has it switched on.
  const summitsAdminEnabled = systemLayerVisibility('summits').enabled
  const { data: summitTileVersion, isPending: summitTileVersionPending } = useQuery({
    queryKey: ['summit-tile-version', currentUserId],
    queryFn: fetchSummitTileVersion,
    enabled:
      summitOverlayEnabled({ showSummits: overlayState.showSummits, adminEnabled: summitsAdminEnabled }) &&
      currentUserId !== '',
    staleTime: 0,
    refetchOnMount: 'always',
    retry: false,
  })

  const { data: visitedPoisGeoJSON } = useQuery({
    queryKey: ['visited-pois'],
    queryFn: () => apiClient<GeoJSON.FeatureCollection>('/geo/visited-pois'),
    enabled: overlayState.showVisitedPois,
  })
  // ── Summit layer ─────────────────────────────────────────────────────────
  // Rule 3 of the summit labels: on the offline base, the overlay showing all
  // summits hides the offline map's own peaks and labels its markers instead.
  const summitOverlayGate = useMemo(
    () => ({
      showSummits: overlayState.showSummits,
      adminEnabled: summitsAdminEnabled,
      userId: currentUserId,
      tileVersionPending: summitTileVersionPending,
    }),
    [overlayState.showSummits, summitsAdminEnabled, currentUserId, summitTileVersionPending],
  )
  // Peaks are hidden only while the summit layers are actually drawn.
  const hideOfflinePeaks = shouldHideOfflinePeaks(selectedBaseLayer, {
    overlayVisible: summitOverlayActive(summitOverlayGate),
    onlyVisited: overlayState.summitsOnlyVisited,
  })
  const overlaySummitTextField = useMemo(
    () => summitTextField(summitLabelMode(selectedBaseLayer, hideOfflinePeaks), unitOptions),
    [selectedBaseLayer, hideOfflinePeaks, unitOptions],
  )

  // The saved layer order stores maplibre ids per entry: pick up both summit
  // layers (visited last, so it stays above the unvisited markers).
  useEffect(() => {
    registerIds('summits', [SUMMITS_LAYER, SUMMITS_VISITED_LAYER])
  }, [registerIds])

  useEffect(() => {
    const map = mapRef.current
    if (!map || styleVersion === 0) return
    syncSummitOverlay(map, {
      ...summitOverlayGate,
      onlyVisited: overlayState.summitsOnlyVisited,
      tileVersion: summitTileVersion,
      tileBaseUrl: getTileBaseUrl(),
      lastSourceKey: lastSummitsSourceKey,
      textField: overlaySummitTextField,
      labelColors: summitLabelPaint,
      applyLabelStyle: id => applySummitLabelStyle(map, id, overlaySummitTextField, summitLabelPaint),
      // Wave 3, Fix 5: bring route layers back to the top.
      onLayersReady: () => enforceRouteLayersOnTop(map),
    })
  }, [
    summitOverlayGate,
    overlayState.summitsOnlyVisited,
    styleVersion,
    summitTileVersion,
    overlaySummitTextField,
    summitLabelPaint,
  ])

  // Offline base: hide its own peaks while the overlay shows all summits, and
  // restore them otherwise. Built from the freshly built style object and
  // re-applied on every style reload, so it is idempotent.
  useEffect(() => {
    const map = mapRef.current
    if (!map || styleVersion === 0) return
    applyOfflinePeakVisibility(map, resolvedBaseStyle, hideOfflinePeaks)
  }, [styleVersion, resolvedBaseStyle, hideOfflinePeaks])

  // ── Water layer ──────────────────────────────────────────────────────────
  useEffect(() => {
    const map = mapRef.current
    if (!map || styleVersion === 0) return
    const martinBase = getTileBaseUrl()

    if (overlayState.showWaters) {
      if (!map.getSource('waters-source')) {
        map.addSource('waters-source', {
          type: 'vector',
          tiles: [`${martinBase}/waters/{z}/{x}/{y}`],
          minzoom: 0,
          maxzoom: 14,
        })
      }
      if (!map.getLayer('waters-layer')) {
        map.addLayer({
          id: 'waters-layer',
          type: 'line',
          source: 'waters-source',
          'source-layer': 'waters',
          minzoom: 8,
          paint: {
            'line-color': '#3b82f6',
            'line-width': ['interpolate', ['linear'], ['zoom'], 8, 1, 14, 2] as maplibregl.ExpressionSpecification,
            'line-opacity': 0.6,
          },
        })
      }
      // Wave 3, Fix 5: bring route layers back to the top.
      enforceRouteLayersOnTop(map)
    } else {
      if (map.getLayer('waters-layer')) map.removeLayer('waters-layer')
      if (map.getSource('waters-source')) map.removeSource('waters-source')
    }
  }, [overlayState.showWaters, styleVersion]) // eslint-disable-line react-hooks/exhaustive-deps

  // ── Forest layer ─────────────────────────────────────────────────────────
  useEffect(() => {
    const map = mapRef.current
    if (!map || styleVersion === 0) return
    const martinBase = getTileBaseUrl()
    const forestTileUrl = `${martinBase}/forests/{z}/{x}/{y}?user_id=${encodeURIComponent(currentUserId)}`

    if (overlayState.showForests) {
      // Per-user tiles: wait for the user id (see the summit layer).
      if (!currentUserId) return
      // Reload source when user_id changed.
      if (map.getSource('forests-source') && lastForestsUserId.current !== currentUserId) {
        if (map.getLayer('forests-layer')) map.removeLayer('forests-layer')
        map.removeSource('forests-source')
      }
      if (!map.getSource('forests-source')) {
        map.addSource('forests-source', {
          type: 'vector',
          tiles: [forestTileUrl],
          minzoom: 0,
          maxzoom: 14,
        })
        lastForestsUserId.current = currentUserId
      }
      if (!map.getLayer('forests-layer')) {
        map.addLayer({
          id: 'forests-layer',
          type: 'line',
          source: 'forests-source',
          'source-layer': 'forests',
          minzoom: 9,
          paint: {
            'line-color': ['case', ['get', 'visited'], '#22c55e', '#9ca3af'] as maplibregl.ExpressionSpecification,
            'line-width': 1.5,
            'line-opacity': 0.8,
          },
        })
      }
      // Wave 3, Fix 5: bring route layers back to the top.
      enforceRouteLayersOnTop(map)
    } else {
      if (map.getLayer('forests-layer')) map.removeLayer('forests-layer')
      if (map.getSource('forests-source')) map.removeSource('forests-source')
    }
  }, [overlayState.showForests, styleVersion, currentUserId]) // eslint-disable-line react-hooks/exhaustive-deps

  // ── Visited refreshment stop layer ───────────────────────────────────────
  useEffect(() => {
    const map = mapRef.current
    if (!map || styleVersion === 0) return

    if (overlayState.showVisitedPois && visitedPoisGeoJSON) {
      if (map.getSource('visited-pois-source')) {
        ;(map.getSource('visited-pois-source') as maplibregl.GeoJSONSource).setData(visitedPoisGeoJSON)
      } else {
        map.addSource('visited-pois-source', { type: 'geojson', data: visitedPoisGeoJSON })
      }
      if (!map.getLayer('visited-pois-layer')) {
        map.addLayer({
          id: 'visited-pois-layer',
          type: 'circle',
          source: 'visited-pois-source',
          paint: {
            'circle-radius': 8,
            'circle-color': '#f97316',
            'circle-stroke-color': 'white',
            'circle-stroke-width': 2,
          },
        })
      }
      // Wave 3, Fix 5: bring route layers back to the top.
      enforceRouteLayersOnTop(map)
    } else {
      if (map.getLayer('visited-pois-layer')) map.removeLayer('visited-pois-layer')
      if (map.getSource('visited-pois-source')) map.removeSource('visited-pois-source')
    }
  }, [overlayState.showVisitedPois, visitedPoisGeoJSON, styleVersion]) // eslint-disable-line react-hooks/exhaustive-deps

  // ── POIs layer (Martin MVT) ──────────────────────────────────────────────
  useEffect(() => {
    const map = mapRef.current
    if (!map || styleVersion === 0) return
    const martinBase = getTileBaseUrl()

    if (overlayState.showAmenities) {
      const poisTileUrl = `${martinBase}/pois_mvt/{z}/{x}/{y}`

      // Reload source when user_id changes
      if (map.getSource('pois-source') && lastPoisUserId.current !== currentUserId) {
        if (map.getLayer('pois-layer')) map.removeLayer('pois-layer')
        map.removeSource('pois-source')
      }
      if (!map.getSource('pois-source')) {
        map.addSource('pois-source', {
          type: 'vector',
          tiles: [poisTileUrl],
          minzoom: 0,
          maxzoom: 14,
        })
        lastPoisUserId.current = currentUserId
      }
      if (!map.getLayer('pois-layer')) {
        map.addLayer({
          id: 'pois-layer',
          type: 'circle',
          source: 'pois-source',
          'source-layer': 'pois_mvt',
          minzoom: 10,
          paint: {
            'circle-color': '#f97316',
            'circle-radius': 6,
            'circle-stroke-width': 1.5,
            'circle-stroke-color': '#fff',
          },
        })
      }
      // Wave 3, Fix 5: bring route layers back to the top.
      enforceRouteLayersOnTop(map)
    } else {
      if (map.getLayer('pois-layer')) map.removeLayer('pois-layer')
      if (map.getSource('pois-source')) map.removeSource('pois-source')
    }
  }, [overlayState.showAmenities, styleVersion, currentUserId]) // eslint-disable-line react-hooks/exhaustive-deps

  // Re-apply layer ordering after every style reload.
  // rAF-defer ensures overlay-addition effects have run in the same tick.
  useEffect(() => {
    const map = mapRef.current
    if (!map || styleVersion === 0) return
    const id = requestAnimationFrame(() => {
      reconcileMapLayerOrder(map, applyOrder)
    })
    return () => cancelAnimationFrame(id)
  }, [styleVersion, layerEntries, applyOrder])

  return (
    <div className="fixed inset-0 z-40 flex flex-col" style={{ top: '3.5rem' }}>
      <div className="flex flex-row flex-1 min-h-0 relative overflow-hidden">
        {plannerAvailable && <PlannerSidebar {...route.sidebar} viewMode={viewMode} setViewMode={setViewMode} />}
        <div
          className="flex flex-col flex-1 min-h-0 min-w-0"
          style={{
            paddingLeft: plannerAvailable ? (plannerActive && plannerPanelOpen ? '18rem' : '1.25rem') : '0',
            paddingRight: filterPanelVisible ? '16rem' : '1.25rem',
          }}
        >
          <div ref={mapRelativeRef} className="relative flex-1 min-h-0 overflow-hidden">
            <RoutePlannerMap
              ref={routePlannerMapRef}
              className="w-full h-full"
              initialStyle={initialMapStyle}
              initialCenter={savedViewport ? savedViewport.center : [10.45, 51.16]}
              initialZoom={savedViewport ? savedViewport.zoom : 6}
              onMapReady={map => {
                mapRef.current = map
                summitImagesCleanupRef.current?.()
                summitImagesCleanupRef.current = registerSummitMarkerImages(map)
              }}
              onMapDispose={() => {
                summitImagesCleanupRef.current?.()
                summitImagesCleanupRef.current = null
                mapRef.current = null
              }}
              onStyleLoad={handleMapStyleLoad}
              onTilesLoadingChange={setIsMapTilesLoading}
              fullRouteCoords={plannerCombinedCoords}
              getViewportSnapshot={getViewportSnapshot}
            />

            <ScaleLegend kind={route.scale} hasUnknownVf={route.hasUnknownVf} />
            {/* Base style selector: full row when wide, dropdown when narrow */}
            {/* max-w + overflow-x-auto: prevents clipping in the parent overflow-hidden map container */}
            <div
              ref={baseStylesFullRowRef}
              aria-hidden={baseStylesCollapsed || undefined}
              className={`absolute bottom-4 left-4 z-10 max-w-[calc(100%-2rem)] flex items-stretch shadow-md ${baseStylesCollapsed ? 'invisible pointer-events-none' : ''}`}
            >
              {/* Scrollable base-layer area — overflow-hidden kept here so LayerPanel can overflow upward */}
              <div className="rounded-l-lg overflow-hidden border border-neutral-300 dark:border-neutral-600 bg-white/90 dark:bg-neutral-800/90 backdrop-blur-sm flex-shrink min-w-0">
                <div className="flex overflow-x-auto [scrollbar-width:none] [&::-webkit-scrollbar]:hidden">
                  {/* Active (capability-passing) base layers — includes user-owned base layers */}
                  {baseLayers.map(layer => {
                    const layerLabel = displayMapLayerName(layer, t)
                    return (
                      <button
                        key={layer.key}
                        onClick={() => setBaseStyle(layer.key)}
                        aria-label={layer.is_system ? layerLabel : t('map.ownMapAria', { name: layerLabel })}
                        className={`flex-shrink-0 flex items-center gap-1 px-2.5 py-1 text-xs font-medium transition-colors cursor-pointer ${
                          (selectedBaseLayer?.key ?? baseStyle) === layer.key
                            ? 'bg-accent-DEFAULT text-white'
                            : 'text-neutral-600 dark:text-neutral-300 hover:bg-neutral-100 dark:hover:bg-neutral-700'
                        }`}
                      >
                        {!layer.is_system && (
                          /* User-layer indicator: small person silhouette (Lucide User outline) */
                          <svg
                            className="w-3 h-3 flex-shrink-0 opacity-70"
                            viewBox="0 0 24 24"
                            fill="none"
                            stroke="currentColor"
                            strokeWidth="2"
                            strokeLinecap="round"
                            strokeLinejoin="round"
                            aria-hidden="true"
                          >
                            <circle cx="12" cy="8" r="4" />
                            <path d="M4 20c0-4 3.6-7 8-7s8 3 8 7" />
                          </svg>
                        )}
                        {layerLabel}
                      </button>
                    )
                  })}
                  {/* Capability-missing base layers: shown grayed-out so users know they exist */}
                  {disabledLayers
                    .filter(d => d.layer.role === 'base')
                    .map(({ layer, missingCapability }) => (
                      <button
                        key={layer.key}
                        disabled
                        title={t('map.requiresCapability', { capability: missingCapability })}
                        className="flex-shrink-0 px-2.5 py-1 text-xs font-medium opacity-40 cursor-not-allowed text-neutral-600 dark:text-neutral-300"
                      >
                        {displayMapLayerName(layer, t)}
                      </button>
                    ))}
                </div>
              </div>
              {/* LayerPanel — sibling outside overflow-hidden so its dropdown can overflow upward */}
              <div className="border border-l-0 border-neutral-300 dark:border-neutral-600 bg-white/90 dark:bg-neutral-800/90 backdrop-blur-sm rounded-r-lg flex-shrink-0">
                <LayerPanel
                  open={layerPanelOpen}
                  onOpenChange={setLayerPanelOpen}
                  overlayState={overlayState}
                  onOverlayChange={updateOverlay}
                  coverageState={coverageState}
                  onCoverageUpdate={updateComposite}
                  onCoverageToggleLayer={toggleCoverageLayer}
                  systemOverlays={sysOverlaysForPicker}
                  systemOverlayEnabled={sysOverlayEnabled}
                  systemOverlayOpacity={sysOverlayOpacity}
                  onToggleSystemOverlay={handleToggleSystemOverlay}
                  onSetSystemOverlayOpacity={handleSetSystemOverlayOpacity}
                  userOverlays={userOverlaysForPicker}
                  onPatchUserLayer={handlePatchUserLayerFromPicker}
                  onLiveOpacityPreview={handleLiveOpacityFromPicker}
                  layerEntries={layerEntries}
                  onMoveTo={moveLayerTo}
                  onChangeZone={changeLayerZone}
                />
              </div>
            </div>
            {baseStylesCollapsed && (
              <div className="absolute bottom-4 left-4 z-10 flex items-end gap-1">
                {layerMenuOpen && <div className="fixed inset-0 z-[9]" onClick={() => setLayerMenuOpen(false)} />}
                <div className="relative">
                  <button
                    onClick={() => setLayerMenuOpen(o => !o)}
                    className="flex items-center gap-1.5 px-2.5 py-1 text-xs font-medium rounded-lg border border-neutral-300 dark:border-neutral-600 bg-white/90 dark:bg-neutral-800/90 backdrop-blur-sm shadow-md text-neutral-600 dark:text-neutral-300 hover:bg-neutral-100 dark:hover:bg-neutral-700 cursor-pointer transition-colors"
                  >
                    {selectedBaseLayer ? displayMapLayerName(selectedBaseLayer, t) : baseStyle}
                    <svg
                      className={`w-3 h-3 transition-transform ${layerMenuOpen ? 'rotate-180' : ''}`}
                      viewBox="0 0 20 20"
                      fill="currentColor"
                    >
                      <path
                        fillRule="evenodd"
                        d="M5.23 7.21a.75.75 0 011.06.02L10 11.168l3.71-3.938a.75.75 0 111.08 1.04l-4.25 4.5a.75.75 0 01-1.08 0l-4.25-4.5a.75.75 0 01.02-1.06z"
                        clipRule="evenodd"
                      />
                    </svg>
                  </button>
                  {layerMenuOpen && (
                    <div className="absolute bottom-full mb-1 left-0 flex flex-col rounded-lg border border-neutral-300 dark:border-neutral-600 bg-white/95 dark:bg-neutral-800/95 backdrop-blur-sm shadow-lg overflow-hidden min-w-[6rem] z-10">
                      {/* Active (capability-passing) base layers — includes user-owned base layers */}
                      {baseLayers.map(layer => {
                        const layerLabel = displayMapLayerName(layer, t)
                        return (
                          <button
                            key={layer.key}
                            onClick={() => {
                              setBaseStyle(layer.key)
                              setLayerMenuOpen(false)
                            }}
                            aria-label={layer.is_system ? layerLabel : t('map.ownMapAria', { name: layerLabel })}
                            className={`flex items-center gap-1 px-3 py-1.5 text-xs font-medium text-left transition-colors cursor-pointer ${
                              (selectedBaseLayer?.key ?? baseStyle) === layer.key
                                ? 'bg-accent-DEFAULT text-white'
                                : 'text-neutral-600 dark:text-neutral-300 hover:bg-neutral-100 dark:hover:bg-neutral-700'
                            }`}
                          >
                            {!layer.is_system && (
                              <svg
                                className="w-3 h-3 flex-shrink-0 opacity-70"
                                viewBox="0 0 24 24"
                                fill="none"
                                stroke="currentColor"
                                strokeWidth="2"
                                strokeLinecap="round"
                                strokeLinejoin="round"
                                aria-hidden="true"
                              >
                                <circle cx="12" cy="8" r="4" />
                                <path d="M4 20c0-4 3.6-7 8-7s8 3 8 7" />
                              </svg>
                            )}
                            {layerLabel}
                          </button>
                        )
                      })}
                      {/* Capability-missing base layers: grayed-out with tooltip */}
                      {disabledLayers
                        .filter(d => d.layer.role === 'base')
                        .map(({ layer, missingCapability }) => (
                          <button
                            key={layer.key}
                            disabled
                            title={t('map.requiresCapability', { capability: missingCapability })}
                            className="px-3 py-1.5 text-xs font-medium text-left opacity-40 cursor-not-allowed text-neutral-600 dark:text-neutral-300"
                          >
                            {displayMapLayerName(layer, t)}
                          </button>
                        ))}
                    </div>
                  )}
                </div>
                <LayerPanel
                  panelAlign="left"
                  buttonRounded
                  open={layerPanelOpen}
                  onOpenChange={setLayerPanelOpen}
                  overlayState={overlayState}
                  onOverlayChange={updateOverlay}
                  coverageState={coverageState}
                  onCoverageUpdate={updateComposite}
                  onCoverageToggleLayer={toggleCoverageLayer}
                  systemOverlays={sysOverlaysForPicker}
                  systemOverlayEnabled={sysOverlayEnabled}
                  systemOverlayOpacity={sysOverlayOpacity}
                  onToggleSystemOverlay={handleToggleSystemOverlay}
                  onSetSystemOverlayOpacity={handleSetSystemOverlayOpacity}
                  userOverlays={userOverlaysForPicker}
                  onPatchUserLayer={handlePatchUserLayerFromPicker}
                  onLiveOpacityPreview={handleLiveOpacityFromPicker}
                  layerEntries={layerEntries}
                  onMoveTo={moveLayerTo}
                  onChangeZone={changeLayerZone}
                />
              </div>
            )}
            <ViewModePicker
              viewModeGroupRef={viewModeGroupRef}
              viewMode={viewMode}
              setViewMode={setViewMode}
              isMapTilesLoading={isMapTilesLoading}
              terraIncognitaFetching={terraIncognitaFetching}
              terraIncognitaData={terraIncognitaData}
            />

            {/* Geocoding search — centered, drops below buttons on narrow widths */}
            <div
              ref={searchRef}
              className={`absolute ${topOverlap ? 'top-12' : 'top-3'} left-1/2 -translate-x-1/2 z-[9]`}
            >
              <GeoSearch mapRef={mapRef} embedded settingsLink />
            </div>

            {/* Toggle buttons — top-right, above search (z-10 > z-[9]) */}
            <div ref={topButtonsRef} className="absolute top-3 right-4 z-10 flex gap-1.5 flex-wrap justify-end">
              {/* Route Planner toggle button */}
              <button
                onClick={route.togglePlanner}
                title={plannerAvailable ? t('map.routePlanner') : t('map.plannerUnavailableTooltip')}
                className={`flex items-center gap-1.5 px-3 py-1.5 text-xs font-medium rounded-lg border shadow-md backdrop-blur-sm transition-colors ${
                  !plannerAvailable
                    ? 'opacity-50 cursor-not-allowed bg-white/90 dark:bg-neutral-800/90 text-neutral-600 dark:text-neutral-300 border-neutral-300 dark:border-neutral-600'
                    : plannerActive && plannerPanelOpen
                      ? 'bg-accent-DEFAULT text-white border-accent-DEFAULT cursor-pointer'
                      : 'bg-white/90 dark:bg-neutral-800/90 text-neutral-600 dark:text-neutral-300 border-neutral-300 dark:border-neutral-600 hover:bg-neutral-100 dark:hover:bg-neutral-700 cursor-pointer'
                }`}
              >
                {/* Route icon (arrow path) */}
                <svg className="w-3.5 h-3.5" viewBox="0 0 20 20" fill="currentColor">
                  <path
                    fillRule="evenodd"
                    d="M12.207 2.232a.75.75 0 00.025 1.06l4.146 3.958H6.375a5.375 5.375 0 000 10.75H9.75a.75.75 0 000-1.5H6.375a3.875 3.875 0 010-7.75h10.003l-4.146 3.957a.75.75 0 001.036 1.085l5.5-5.25a.75.75 0 000-1.085l-5.5-5.25a.75.75 0 00-1.061.025z"
                    clipRule="evenodd"
                  />
                </svg>
                {t('map.planner')}
              </button>
              {[
                {
                  key: 'assignment',
                  label: t('map.assignment'),
                  active: showIndoorAssign,
                  toggle: setShowIndoorAssign,
                },
                { key: 'segments', label: t('map.segments'), active: showSegments, toggle: setShowSegments },
                { key: 'images', label: t('map.images'), active: showPhotos, toggle: setShowPhotos },
                {
                  key: 'customMaps',
                  label: t('map.customMaps.title'),
                  active: showCustomMaps,
                  toggle: setShowCustomMaps,
                },
              ].map(({ key, label, active, toggle }) => (
                <button
                  key={key}
                  onClick={() => toggle(!active)}
                  aria-pressed={active}
                  className={`px-3 py-1.5 text-xs font-medium rounded-lg border shadow-md backdrop-blur-sm transition-colors cursor-pointer ${
                    active
                      ? 'bg-accent-DEFAULT text-white border-accent-DEFAULT'
                      : 'bg-white/90 dark:bg-neutral-800/90 text-neutral-600 dark:text-neutral-300 border-neutral-300 dark:border-neutral-600 hover:bg-neutral-100 dark:hover:bg-neutral-700'
                  }`}
                >
                  {label}
                </button>
              ))}
            </div>

            {/* Segments overlay — segment lines as a map layer */}
            <SegmentsOverlay
              map={mapRef.current}
              enabled={overlayState.showSegmentsOverlay}
              filters={segmentFilters}
              colorConfig={segmentColors}
              styleVersion={styleVersion}
            />

            {/* Custom Maps Panel */}
            {showCustomMaps && (
              <CustomMapsPanel
                onAddMarkerMode={setAddMarkerModeMapID}
                addMarkerModeMapID={addMarkerModeMapID}
                onClose={() => setShowCustomMaps(false)}
              />
            )}

            {/* Indoor Assign Panel */}
            {showIndoorAssign && (
              <IndoorAssignPanel
                locationTags={locationTags}
                onClose={() => setShowIndoorAssign(false)}
                onPickLocation={(name, color, activityIDs) => {
                  setNewLocationPick({ name, color, activityIDs })
                  setShowIndoorAssign(false)
                }}
                onAssigned={() => {
                  queryClient.invalidateQueries({ queryKey: ['activities'] })
                  queryClient.invalidateQueries({ queryKey: ['tags'] })
                }}
              />
            )}
            <PlannerDialogs {...route.dialogs} />
            {/* Drop-Location Name Dialog */}
            {isDropMode && (
              <div className="absolute top-1/2 left-1/2 -translate-x-1/2 -translate-y-1/2 z-50 w-72 rounded-xl border border-neutral-200 dark:border-neutral-800 bg-white/95 dark:bg-neutral-900/95 backdrop-blur-sm shadow-xl p-4 space-y-3">
                <div className="flex items-center justify-between">
                  <span className="text-sm font-semibold text-neutral-900 dark:text-neutral-100">
                    {t('map.locationTags.newLocation')}
                  </span>
                  <button
                    onClick={() => {
                      setNewLocationPick(null)
                      setDropNameInput('')
                      setDropColorInput('#f97316')
                    }}
                    className="text-neutral-400 hover:text-neutral-600 dark:hover:text-neutral-200 cursor-pointer"
                  >
                    <svg className="w-4 h-4" viewBox="0 0 20 20" fill="currentColor">
                      <path d="M6.28 5.22a.75.75 0 00-1.06 1.06L8.94 10l-3.72 3.72a.75.75 0 101.06 1.06L10 11.06l3.72 3.72a.75.75 0 101.06-1.06L11.06 10l3.72-3.72a.75.75 0 00-1.06-1.06L10 8.94 6.28 5.22z" />
                    </svg>
                  </button>
                </div>
                <p className="text-xs text-neutral-500 dark:text-neutral-400">
                  {t('map.locationTags.assignmentCount', { count: newLocationPick!.activityIDs.length })}
                </p>
                <input
                  type="text"
                  value={dropNameInput}
                  onChange={e => setDropNameInput(e.target.value)}
                  onKeyDown={e => {
                    if (e.key === 'Enter') handleDropConfirm()
                  }}
                  placeholder={t('map.locationTags.locationNamePlaceholder')}
                  autoFocus
                  className="w-full px-2.5 py-1.5 text-xs rounded-lg border border-neutral-200 dark:border-neutral-700 bg-transparent text-neutral-900 dark:text-neutral-100 outline-none focus:border-accent-400"
                />
                <div className="space-y-1.5">
                  <div className="flex items-center gap-1.5 flex-wrap">
                    {['#f97316', '#3b82f6', '#10b981', '#8b5cf6', '#f43f5e', '#06b6d4', '#eab308', '#6b7280'].map(c => (
                      <button
                        key={c}
                        type="button"
                        onClick={() => setDropColorInput(c)}
                        className="w-5 h-5 rounded-full border-2 cursor-pointer"
                        style={{
                          backgroundColor: c,
                          borderColor: dropColorInput === c ? '#f97316' : 'transparent',
                          transform: dropColorInput === c ? 'scale(1.15)' : 'scale(1)',
                        }}
                      />
                    ))}
                  </div>
                  <ColorPicker value={dropColorInput} onChange={setDropColorInput} />
                </div>
                <button
                  onClick={handleDropConfirm}
                  disabled={!dropNameInput.trim()}
                  className="w-full py-1.5 text-xs font-medium rounded-lg bg-accent-DEFAULT text-white hover:bg-accent-600 disabled:opacity-40 disabled:cursor-not-allowed cursor-pointer transition-colors"
                >
                  {t('map.locationTags.createAndAssign')}
                </button>
              </div>
            )}

            {/* Drag-to-merge confirmation dialog */}
            {tagMergeDialog && (
              <div
                role="dialog"
                aria-modal="true"
                className="absolute top-1/2 left-1/2 -translate-x-1/2 -translate-y-1/2 z-50 w-80 rounded-xl border border-neutral-200 dark:border-neutral-800 bg-white/95 dark:bg-neutral-900/95 backdrop-blur-sm shadow-xl p-4 space-y-3"
              >
                <div className="flex items-center justify-between">
                  <span className="text-sm font-semibold text-neutral-900 dark:text-neutral-100">
                    {t('map.locationTags.mergeTitle')}
                  </span>
                  <button
                    onClick={() => {
                      // Roll back marker to original position
                      tagMergeDialog.marker.setLngLat([
                        tagMergeDialog.originalLngLat.lng,
                        tagMergeDialog.originalLngLat.lat,
                      ])
                      setTagMergeDialog(null)
                    }}
                    className="text-neutral-400 hover:text-neutral-600 dark:hover:text-neutral-200 cursor-pointer"
                  >
                    <svg className="w-4 h-4" viewBox="0 0 20 20" fill="currentColor">
                      <path d="M6.28 5.22a.75.75 0 00-1.06 1.06L8.94 10l-3.72 3.72a.75.75 0 101.06 1.06L10 11.06l3.72 3.72a.75.75 0 101.06-1.06L11.06 10l3.72-3.72a.75.75 0 00-1.06-1.06L10 8.94 6.28 5.22z" />
                    </svg>
                  </button>
                </div>
                <p className="text-xs text-neutral-600 dark:text-neutral-300 leading-relaxed">
                  {t('map.locationTags.tagLabel')}{' '}
                  <span className="font-semibold" style={{ color: tagMergeDialog.draggedTag.color }}>
                    {tagMergeDialog.draggedTag.name}
                  </span>{' '}
                  {t('map.locationTags.mergeWith')}{' '}
                  <span className="font-semibold" style={{ color: tagMergeDialog.nearbyTag.color }}>
                    {tagMergeDialog.nearbyTag.name}
                  </span>{' '}
                  {t('map.locationTags.mergeQuestion')}{' '}
                  <span className="font-semibold" style={{ color: tagMergeDialog.nearbyTag.color }}>
                    {tagMergeDialog.nearbyTag.name}
                  </span>{' '}
                  {t('map.locationTags.mergeAssigned')}{' '}
                  <span className="font-semibold" style={{ color: tagMergeDialog.draggedTag.color }}>
                    {tagMergeDialog.draggedTag.name}
                  </span>{' '}
                  {t('map.locationTags.mergeDeleted')}
                </p>
                <div className="flex gap-2">
                  <button
                    onClick={() => {
                      mergeTagMutation.mutate({
                        targetId: tagMergeDialog.nearbyTag.id,
                        sourceId: tagMergeDialog.draggedTag.id,
                      })
                    }}
                    disabled={mergeTagMutation.isPending}
                    className="flex-1 py-1.5 text-xs font-medium rounded-lg bg-accent-DEFAULT text-white hover:bg-accent-600 disabled:opacity-50 disabled:cursor-not-allowed cursor-pointer transition-colors"
                  >
                    {mergeTagMutation.isPending ? t('map.locationTags.merging') : t('map.locationTags.merge')}
                  </button>
                  <button
                    onClick={() => {
                      tagMergeDialog.marker.setLngLat([
                        tagMergeDialog.originalLngLat.lng,
                        tagMergeDialog.originalLngLat.lat,
                      ])
                      setTagMergeDialog(null)
                    }}
                    className="flex-1 py-1.5 text-xs font-medium rounded-lg border border-neutral-200 dark:border-neutral-700 text-neutral-600 dark:text-neutral-300 hover:bg-neutral-100 dark:hover:bg-neutral-800 cursor-pointer transition-colors"
                  >
                    {t('account.actions.cancel')}
                  </button>
                </div>
              </div>
            )}

            {/* Location Tag Info Popup */}
            {selectedLocationTag && (
              <div
                className="fixed inset-0 z-50 flex items-center justify-center bg-black/50"
                onClick={() => {
                  setSelectedLocationTagId(null)
                  setTagGalleryOpen(false)
                  setTagGallerySelectMode(false)
                }}
              >
                <div
                  className="bg-white dark:bg-neutral-900 rounded-xl shadow-2xl w-full max-w-sm mx-4 overflow-hidden flex flex-col max-h-[85vh]"
                  onClick={e => e.stopPropagation()}
                >
                  {/* GPS Coordinates */}
                  <div className="px-4 pt-3 pb-0 flex items-center justify-between flex-shrink-0">
                    <span className="text-xs text-neutral-400 font-mono">
                      {selectedLocationTag.lat?.toFixed(5)}, {selectedLocationTag.lng?.toFixed(5)}
                    </span>
                    <button
                      onClick={() => {
                        setSelectedLocationTagId(null)
                        setTagGalleryOpen(false)
                        setTagGallerySelectMode(false)
                      }}
                      className="text-neutral-400 hover:text-neutral-600 dark:hover:text-neutral-300 cursor-pointer"
                    >
                      <svg className="w-4 h-4" viewBox="0 0 20 20" fill="currentColor">
                        <path d="M6.28 5.22a.75.75 0 00-1.06 1.06L8.94 10l-3.72 3.72a.75.75 0 101.06 1.06L10 11.06l3.72 3.72a.75.75 0 101.06-1.06L11.06 10l3.72-3.72a.75.75 0 00-1.06-1.06L10 8.94 6.28 5.22z" />
                      </svg>
                    </button>
                  </div>

                  {/* Cover Image */}
                  {selectedLocationTag.cover_file_id ? (
                    <div className="relative flex-shrink-0 mt-2">
                      {coverImageBlobUrl ? (
                        <img src={coverImageBlobUrl} alt="" className="w-full h-36 object-cover" />
                      ) : (
                        <div className="w-full h-36 bg-neutral-100 dark:bg-neutral-800 animate-pulse" />
                      )}
                      <button
                        onClick={async () => {
                          const clearedTag = await clearTagCoverImage(selectedLocationTag.id)
                          queryClient.setQueryData<Tag[]>(
                            ['tags'],
                            old => old?.map(t => (t.id === selectedLocationTag.id ? clearedTag : t)) ?? [],
                          )
                        }}
                        className="absolute top-1.5 right-1.5 bg-black/50 hover:bg-black/70 text-white rounded-full w-5 h-5 flex items-center justify-center text-xs cursor-pointer"
                        title={t('map.locationTags.removeCoverImage')}
                      >
                        <svg className="w-3 h-3" viewBox="0 0 20 20" fill="currentColor">
                          <path d="M6.28 5.22a.75.75 0 00-1.06 1.06L8.94 10l-3.72 3.72a.75.75 0 101.06 1.06L10 11.06l3.72 3.72a.75.75 0 101.06-1.06L11.06 10l3.72-3.72a.75.75 0 00-1.06-1.06L10 8.94 6.28 5.22z" />
                        </svg>
                      </button>
                    </div>
                  ) : null}

                  {/* Cover image buttons */}
                  <div className="px-4 pt-2 pb-0 flex gap-2 flex-shrink-0">
                    <label className="flex items-center gap-1 text-xs text-neutral-500 dark:text-neutral-400 hover:text-accent-DEFAULT cursor-pointer">
                      <input
                        type="file"
                        accept="image/*"
                        className="hidden"
                        onChange={async e => {
                          const file = e.target.files?.[0]
                          if (!file) return
                          const { uploadTagCoverImage } = await import('@/api/tags')
                          try {
                            const updatedTag = await uploadTagCoverImage(selectedLocationTag.id, file)
                            // Update cache immediately → live without refetch delay
                            queryClient.setQueryData<Tag[]>(
                              ['tags'],
                              old => old?.map(t => (t.id === selectedLocationTag.id ? updatedTag : t)) ?? [],
                            )
                          } catch (err) {
                            console.error('Cover image upload failed:', err)
                          }
                        }}
                      />
                      <svg className="w-3.5 h-3.5" viewBox="0 0 20 20" fill="currentColor">
                        <path
                          fillRule="evenodd"
                          d="M1 8a2 2 0 012-2h.93a2 2 0 001.664-.89l.812-1.22A2 2 0 018.07 3h3.86a2 2 0 011.664.89l.812 1.22A2 2 0 0016.07 6H17a2 2 0 012 2v7a2 2 0 01-2 2H3a2 2 0 01-2-2V8zm13.5 3a4.5 4.5 0 11-9 0 4.5 4.5 0 019 0zM10 14a2.5 2.5 0 100-5 2.5 2.5 0 000 5z"
                          clipRule="evenodd"
                        />
                      </svg>
                      {selectedLocationTag.cover_file_id
                        ? t('map.locationTags.replaceCoverImage')
                        : t('map.locationTags.addCoverImage')}
                    </label>
                    {tagPhotos.length > 0 && (
                      <button
                        onClick={() => {
                          setTagGalleryOpen(true)
                          setTagGallerySelectMode(true)
                        }}
                        className="flex items-center gap-1 text-xs text-neutral-500 dark:text-neutral-400 hover:text-accent-DEFAULT cursor-pointer"
                      >
                        <svg className="w-3.5 h-3.5" viewBox="0 0 20 20" fill="currentColor">
                          <path
                            fillRule="evenodd"
                            d="M4 3a2 2 0 00-2 2v10a2 2 0 002 2h12a2 2 0 002-2V5a2 2 0 00-2-2H4zm12 12H4l4-8 3 6 2-4 3 6z"
                            clipRule="evenodd"
                          />
                        </svg>
                        {t('map.locationTags.fromActivities')}
                      </button>
                    )}
                  </div>

                  {/* Tag name + color */}
                  <div className="px-4 pt-3 pb-2 flex items-center gap-3 flex-shrink-0 border-b border-neutral-100 dark:border-neutral-800">
                    <span
                      className="inline-block px-3 py-1 rounded-full text-sm font-semibold cursor-pointer hover:opacity-80 transition-opacity"
                      style={getTagBadgeStyle(selectedLocationTag.color)}
                      onClick={() => {
                        navigate(`/workshop/tags?edit=${selectedLocationTag.id}`)
                        setSelectedLocationTagId(null)
                      }}
                    >
                      {selectedLocationTag.name}
                    </span>
                    <ColorPicker
                      value={safeCssColor(selectedLocationTag.color, DEFAULT_TAG_COLOR)}
                      onChange={async hex => {
                        await updateTag(selectedLocationTag.id, { color: hex })
                        queryClient.invalidateQueries({ queryKey: ['tags'] })
                      }}
                    />
                  </div>

                  {/* Activity list */}
                  <div className="flex-shrink-0">
                    <div className="px-4 pt-2 pb-1">
                      <span className="text-xs font-medium text-neutral-500 dark:text-neutral-400">
                        {t('map.locationTags.activityCount', { count: tagActivities.length })}
                      </span>
                    </div>
                    {tagActivitiesLoading ? (
                      <div className="flex items-center justify-center py-4 text-sm text-neutral-400">
                        {t('common.loading')}
                      </div>
                    ) : tagActivities.length === 0 ? (
                      <div className="px-4 py-3 text-sm text-neutral-400 text-center">
                        {selectedLocationTag.description && (
                          <p className="mb-1 text-xs">{selectedLocationTag.description}</p>
                        )}
                        {t('map.locationTags.noActivities')}
                      </div>
                    ) : (
                      <ul className="divide-y divide-neutral-100 dark:divide-neutral-800 max-h-[200px] overflow-y-auto">
                        {tagActivities.map(act => {
                          const displayTitle = displayActivityTitle(act, t('activities.row.noTitle'))
                          const date = fmtDateCompact(act.started_at, act.timezone)
                          const dist = act.distance_m != null ? formatDistanceCompact(act.distance_m) : null
                          return (
                            <li key={act.id}>
                              <a
                                href={`/activities/${act.id}`}
                                target="_blank"
                                rel="noopener noreferrer"
                                className="flex items-center justify-between px-4 py-2 hover:bg-neutral-50 dark:hover:bg-neutral-800/50 transition-colors"
                                onClick={() => setSelectedLocationTagId(null)}
                              >
                                <div>
                                  <p className="text-sm font-medium text-neutral-800 dark:text-neutral-200 truncate max-w-[180px]">
                                    {displayTitle}
                                  </p>
                                  <p className="text-xs text-neutral-400">{date}</p>
                                </div>
                                {dist && <span className="text-xs text-neutral-400 ml-2 flex-shrink-0">{dist}</span>}
                              </a>
                            </li>
                          )
                        })}
                      </ul>
                    )}
                  </div>

                  {/* Gallery section */}
                  {tagPhotos.length > 0 && (
                    <div className="border-t border-neutral-100 dark:border-neutral-800 flex-shrink-0">
                      <button
                        onClick={() => setTagGalleryOpen(!tagGalleryOpen)}
                        className="w-full flex items-center justify-between px-4 py-2 text-xs text-neutral-500 dark:text-neutral-400 hover:bg-neutral-50 dark:hover:bg-neutral-800/50 cursor-pointer"
                      >
                        <span>{t('map.locationTags.galleryCount', { count: tagPhotos.length })}</span>
                        <svg
                          className={`w-3.5 h-3.5 transition-transform ${tagGalleryOpen ? 'rotate-180' : ''}`}
                          viewBox="0 0 20 20"
                          fill="currentColor"
                        >
                          <path
                            fillRule="evenodd"
                            d="M5.23 7.21a.75.75 0 011.06.02L10 11.168l3.71-3.938a.75.75 0 111.08 1.04l-4.25 4.5a.75.75 0 01-1.08 0l-4.25-4.5a.75.75 0 01.02-1.06z"
                            clipRule="evenodd"
                          />
                        </svg>
                      </button>
                      {tagGalleryOpen && (
                        <div className="px-3 pb-3 max-h-48 overflow-y-auto">
                          {tagGallerySelectMode && (
                            <p className="text-xs text-accent-DEFAULT mb-2 text-center">
                              {t('map.locationTags.chooseCoverPhoto')}
                            </p>
                          )}
                          <div className="grid grid-cols-3 gap-1.5">
                            {tagPhotos.map(photo => (
                              <div
                                key={photo.id}
                                className={`relative aspect-square rounded overflow-hidden cursor-pointer ${tagGallerySelectMode ? 'hover:ring-2 hover:ring-accent-DEFAULT' : ''}`}
                                onClick={async () => {
                                  if (tagGallerySelectMode) {
                                    const { setTagCoverImageFromPhoto } = await import('@/api/tags')
                                    const updatedTag = await setTagCoverImageFromPhoto(
                                      selectedLocationTag.id,
                                      photo.full_url,
                                      photo.id,
                                    )
                                    queryClient.setQueryData<Tag[]>(
                                      ['tags'],
                                      old => old?.map(t => (t.id === selectedLocationTag.id ? updatedTag : t)) ?? [],
                                    )
                                    setTagGallerySelectMode(false)
                                  } else {
                                    setTagLightboxPhoto(photo.full_url)
                                  }
                                }}
                              >
                                <AuthenticatedImage
                                  src={photo.thumb_url}
                                  alt=""
                                  className="w-full h-full object-cover"
                                />
                              </div>
                            ))}
                          </div>
                        </div>
                      )}
                    </div>
                  )}
                </div>
              </div>
            )}

            {/* Tag photo lightbox */}
            {tagLightboxPhoto && (
              <div
                className="fixed inset-0 z-[60] flex items-center justify-center bg-black/80"
                onClick={() => setTagLightboxPhoto(null)}
              >
                <img
                  src={tagLightboxPhoto}
                  alt=""
                  className="max-w-full max-h-full object-contain rounded shadow-2xl"
                />
              </div>
            )}

            {/* Photo Lightbox */}
            {selectedPhoto && (
              <div
                className="fixed inset-0 z-50 flex items-center justify-center bg-black/70"
                onClick={() => setSelectedPhoto(null)}
              >
                <div
                  className="bg-white dark:bg-neutral-900 rounded-xl shadow-2xl max-w-lg w-full mx-4 overflow-hidden"
                  onClick={e => e.stopPropagation()}
                >
                  <AuthenticatedImage
                    src={selectedPhoto.thumb_url.replace('/thumb', '/full')}
                    alt={selectedPhoto.activity_title ?? t('map.locationTags.photoAlt')}
                    className="w-full object-contain max-h-96"
                  />
                  <div className="p-4">
                    {selectedPhoto.activity_id && selectedPhoto.activity_title && (
                      <a
                        href={`/activities/${selectedPhoto.activity_id}`}
                        className="text-sm font-medium text-accent-DEFAULT hover:underline"
                      >
                        {selectedPhoto.activity_title}
                      </a>
                    )}
                    {selectedPhoto.taken_at && (
                      <p className="text-xs text-neutral-500 mt-1">
                        {new Date(selectedPhoto.taken_at).toLocaleString(activeLocale)}
                      </p>
                    )}
                    <button
                      onClick={() => setSelectedPhoto(null)}
                      className="mt-3 w-full text-xs text-neutral-400 hover:text-neutral-600 cursor-pointer"
                    >
                      {t('common.close')}
                    </button>
                  </div>
                </div>
              </div>
            )}

            {inspector && (
              <TrackInspectorPopover
                {...inspector}
                containerRef={mapRelativeRef}
                suspendKeyboard={Boolean(
                  selectedPhoto ||
                    selectedLocationTag ||
                    tagLightboxPhoto ||
                    tagMergeDialog ||
                    isDropMode ||
                    route.dialogOpen,
                )}
                getSportColor={getSportColor}
              />
            )}
          </div>
          <PlannerProfile {...route.profile} />
        </div>
        {/* Overlay approach: map container never changes width → no WebGL flicker */}
        <div
          className={`absolute right-0 top-0 bottom-0 z-10 w-64 flex transition-transform duration-200 ease-in-out ${filterPanelVisible ? 'translate-x-0' : 'translate-x-[calc(100%-1.25rem)]'}`}
        >
          {/* Collapse toggle tab */}
          <button
            onClick={toggleFilters}
            className="w-5 flex-shrink-0 flex flex-col items-center justify-center gap-1.5 bg-neutral-50 dark:bg-neutral-800 border-l border-neutral-200 dark:border-neutral-700 hover:bg-neutral-100 dark:hover:bg-neutral-700 cursor-pointer transition-colors overflow-hidden"
            title={filterPanelVisible ? t('map.hideFilters') : t('map.showFilters')}
          >
            <svg
              className={`w-3 h-3 flex-shrink-0 transition-transform text-neutral-400 ${filterPanelVisible ? '' : 'rotate-180'}`}
              viewBox="0 0 20 20"
              fill="currentColor"
            >
              <path
                fillRule="evenodd"
                d="M12.79 5.23a.75.75 0 01-.02 1.06L8.832 10l3.938 3.71a.75.75 0 11-1.04 1.08l-4.5-4.25a.75.75 0 010-1.08l4.5-4.25a.75.75 0 011.06.02z"
                clipRule="evenodd"
              />
            </svg>
            <span
              className="text-[10px] text-neutral-300 select-none leading-none"
              style={{ writingMode: 'vertical-rl' }}
            >
              {filterPanelVisible ? t('map.hideFilters') : t('map.showFilters')}
            </span>
          </button>
          {/* Panel content — always rendered so transform animation works in both directions */}
          <div className="flex-1 border-l border-neutral-200 dark:border-neutral-800 bg-white/95 dark:bg-neutral-900/95 overflow-y-auto">
            <MapFilters
              filters={filters}
              onChange={handleFilterChange}
              forceDark={selectedBaseLayer?.key === 'dark' || (!selectedBaseLayer && baseStyle === 'dark')}
              viewMode={viewMode}
              docked
              showSegmentsOverlay={overlayState.showSegmentsOverlay}
              segmentFilters={segmentFilters}
              onSegmentFiltersChange={setSegmentFilters}
              segmentColors={segmentColors}
              onSegmentColorsChange={setSegmentColors}
            />
          </div>
        </div>
      </div>
    </div>
  )
}
