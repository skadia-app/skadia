import { useRef, useEffect, useState, useCallback, useMemo } from 'react'
import { useTranslation } from 'react-i18next'
import { useQuery, useMutation, useQueryClient } from '@tanstack/react-query'
import { useNavigate, useLocation } from 'react-router-dom'
import * as maplibregl from '@/lib/maplibre'
import 'maplibre-gl/dist/maplibre-gl.css'
import MapFilters from '@/components/MapFilters'
import CustomMapsPanel from '@/components/CustomMapsPanel'
import IndoorAssignPanel from '@/components/IndoorAssignPanel'
import ColorPicker from '@/components/ColorPicker'
import { RoutePlannerMap, type RoutePlannerMapHandle } from '@/components/route-planner/RoutePlannerMap'
import RoutePlannerPanel from '@/components/route-planner/RoutePlannerPanel'
import RouteSuggestionDialog from '@/components/route-planner/RouteSuggestionDialog'
import RouteSaveDialog from '@/components/route-planner/RouteSaveDialog'
import RouteProfileChart from '@/components/route-planner/RouteProfileChart'
import RouteSurfacesBar from '@/components/route-planner/RouteSurfacesBar'
import ScaleLegend from '@/components/route-planner/ScaleLegend'
import RouteComparisonPanel, { SUGGESTION_COLORS } from '@/components/route-planner/RouteComparisonPanel'
import { getRoute } from '@/api/routes'
import type { PlannedRoute, RouteSuggestion } from '@/api/routes'
import { useRoutePlanner } from '@/hooks/useRoutePlanner'
import {
  bboxForProfileDistRange,
  buildFallbackProfileToCoordMap,
  buildProfileToCoordMap,
  hoverPointAtFraction,
} from '@/hooks/profileToCoordMap'
import { getTagTextColor, getTagBadgeStyle } from '@/lib/tagUtils'
import { displayMapLayerName } from '@/lib/i18nDisplay'
import { fmtDateCompact } from '@/lib/format'
import { displayActivityTitle } from '@/lib/activityTitle'
import { useRouteEditor } from '@/components/route-planner/useRouteEditor'
import { getAllSportKeys, DEFAULT_SPORT_COLORS } from '@/lib/sportOptions'
import { buildMapLineColor } from '@/lib/mapSportColors'
import { buildLayerStyle, expandSwitch, opacityPercentToFloat, type BaseStyle } from '@/lib/mapStyles'
import { featureAvailable } from '@/lib/deploymentCapabilities'
import { mapLayerStackDiff } from '@/lib/mapLayerStackDiff'
import { useMapLayersMerged } from '@/hooks/useMapLayers'
import { useCapabilities } from '@/hooks/useCapabilities'
import { useUserMapLayers, useUserMapLayersMutations } from '@/hooks/useUserMapLayers'
import { LayerPanel } from '@/components/LayerPanel'
import { useLayerOrder } from '@/hooks/useLayerOrder'
import type { MapLayer, UserMapLayer } from '@/api/mapLayers'
import { useCurrentUserId } from '@/providers/UserProvider'
import { HEATMAP_SOURCE_ID, addHeatmapLayers as addHeatmapGlowLayers, removeHeatmapLayers } from '@/lib/mapHeatmap'
import { useTheme } from '@/lib/theme'
import { useAuthImage } from '@/hooks/useAuthImage'
import { useCoverageOverlays, findFirstVectorOverlayLayer } from '@/hooks/useCoverageOverlays'
import { useModal } from '@/lib/modal'
import { getHeatmapSettings } from '@/api/settings'
import { applyMapModifierParams } from '@/lib/mapFilterUrl'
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
import {
  SegmentsOverlay,
  DEFAULT_SEGMENT_FILTERS,
  type SegmentColorConfig,
  type SegmentsOverlayFilters,
} from '@/components/map/SegmentsOverlay'
import { fetchTerraIncognita, type TerraIncognitaCoverage } from '@/api/terraIncognita'
import { useToast } from '@/lib/toast'
import { findNearbyLocationTag, pickMaxZoomForBounds } from '@/lib/geoUtils'
import { removeTerraIncognitaLayers, addTerraIncognitaLayers } from '@/lib/mapTerraIncognita'
import { enforceRouteLayersOnTop } from '@/lib/mapRouteLayers'
import GeoSearch from '@/components/map/GeoSearch'
import { useStickyHighlight } from '@/hooks/useStickyHighlight'
import { isInteractiveDescriptorKey } from '@/lib/descriptorFilter'
import { SAC_COLORS, MTB_COLORS, HIGHLIGHT_COLORS, VF_COLORS, VF_UNKNOWN_COLOR } from '@/lib/scaleColors'
import type { CoordRange } from '@/api/routes'
import { useGlobalSportSettings } from '@/lib/globalSportSettings'
import { isSupportedLanguage, localeForLanguage } from '@/i18n/languages'
import { useUnitFormatters } from '@/lib/useUnitFormatters'
import { fetchTrackPreviews, type TrackPreviewItem } from '@/api/heatmap'
import {
  extractUniqueHitActivityIds,
  hasInspectableTrackFeature,
  isClickWithinDragThreshold,
} from '@/components/map/trackInspectorGeometry'
import { TrackInspectorPopover } from '@/components/map/TrackInspectorPopover'

// Re-export so existing consumers (if any) of the old MapPage exports still compile.
export type { SportOption } from '@/lib/sportOptions'
export { SPORT_OPTIONS, getAllSportKeys } from '@/lib/sportOptions'

// ── Descriptor overlay layer / source IDs ────────────────────────────────────
// Z-order (bottom→top):
//   LAYER_ROUTED < LAYER_VF_UNKNOWN < LAYER_SCALE_BASE < LAYER_RANGE_HIGHLIGHT < LAYER_SUMMIT_MARKERS < LAYER_HIGHLIGHT
const LAYER_VF_UNKNOWN = 'route-vf-unknown-layer'
const SOURCE_VF_UNKNOWN = 'route-vf-unknown-source'
const LAYER_SCALE_BASE = 'route-scale-base-layer'
const SOURCE_SCALE_BASE = 'route-scale-base-source'
const LAYER_RANGE_HIGHLIGHT = 'route-highlight-layer'
const SOURCE_RANGE_HIGHLIGHT = 'route-highlight-source'
// String constant matching useRouteEditor.ts LAYER_HIGHLIGHT (not exported from there).
const LAYER_ROUTE_HIGHLIGHT = 'route-planner-highlight'
const LAYER_SUMMIT_MARKERS = 'route-summit-markers-layer'
const SOURCE_SUMMIT_MARKERS = 'route-summit-markers-source'

type ViewMode = 'off' | 'tracks' | 'heatmap' | 'terra_incognita'
const VALID_VIEW_MODES: readonly ViewMode[] = ['off', 'tracks', 'heatmap', 'terra_incognita']

const ALL_SPORT_KEYS = getAllSportKeys()

export interface SportColorConfig {
  mode: 'uniform' | 'per-type'
  uniformColor: string
  colors: Record<string, string>
}

export interface MapFilterState {
  sportTypes: Set<string> | null
  dateFrom: string
  dateTo: string
  opacity: number
  colorConfig: SportColorConfig
  showLocationTags: boolean
  heatmapColor: string
  tagFilters: import('@/components/TagFilterInput').TagFilter[]
  gearFilters: import('@/components/GearFilterInput').GearFilter[]
  countryCodes: string[]
  isElectric: boolean | null // null=neutral, true=only electric drive, false=exclude electric drive
  isCommute: boolean | null // null=neutral, true=only commute, false=exclude commute
}

export interface MapOverlayState {
  showSummits: boolean
  summitsOnlyVisited: boolean
  showWaters: boolean
  showForests: boolean
  showVisitedPois: boolean
  showAmenities: boolean
  showSegmentsOverlay: boolean
}

const defaultOverlayState: MapOverlayState = {
  showSummits: false,
  summitsOnlyVisited: false,
  showWaters: false,
  showForests: false,
  showVisitedPois: false,
  showAmenities: false,
  showSegmentsOverlay: false,
}

const SUMMIT_ICON_VISITED = `data:image/svg+xml,${encodeURIComponent(
  '<svg xmlns="http://www.w3.org/2000/svg" width="24" height="24" viewBox="0 0 24 24">' +
    '<path d="M2 20 L8 8 L12 14 L16 8 L22 20 Z" fill="#f97316" stroke="white" stroke-width="1.5"/>' +
    '</svg>',
)}`
const SUMMIT_ICON_UNVISITED = `data:image/svg+xml,${encodeURIComponent(
  '<svg xmlns="http://www.w3.org/2000/svg" width="24" height="24" viewBox="0 0 24 24">' +
    '<path d="M2 20 L8 8 L12 14 L16 8 L22 20 Z" fill="#9ca3af" stroke="white" stroke-width="1.5"/>' +
    '</svg>',
)}`

const PASS_ICON_VISITED = `data:image/svg+xml,${encodeURIComponent(
  '<svg xmlns="http://www.w3.org/2000/svg" width="24" height="24" viewBox="0 0 24 24">' +
    '<path d="M12 2 L22 12 L12 22 L2 12 Z" fill="#f97316" stroke="white" stroke-width="1.5"/>' +
    '<path d="M6.5 9.5 Q12 16 17.5 9.5" fill="none" stroke="white" stroke-width="1.8" stroke-linecap="round"/>' +
    '</svg>',
)}`
const PASS_ICON_UNVISITED = `data:image/svg+xml,${encodeURIComponent(
  '<svg xmlns="http://www.w3.org/2000/svg" width="24" height="24" viewBox="0 0 24 24">' +
    '<path d="M12 2 L22 12 L12 22 L2 12 Z" fill="#9ca3af" stroke="white" stroke-width="1.5"/>' +
    '<path d="M6.5 9.5 Q12 16 17.5 9.5" fill="none" stroke="white" stroke-width="1.8" stroke-linecap="round"/>' +
    '</svg>',
)}`

const defaultFilters: MapFilterState = {
  sportTypes: null,
  dateFrom: '',
  dateTo: '',
  opacity: 70,
  colorConfig: {
    mode: 'uniform',
    uniformColor: '#F97316',
    colors: { ...DEFAULT_SPORT_COLORS },
  },
  showLocationTags: true,
  heatmapColor: '#F97316',
  tagFilters: [],
  gearFilters: [],
  countryCodes: [],
  isElectric: null,
  isCommute: null,
}

function loadColorConfig(): SportColorConfig {
  try {
    const saved = localStorage.getItem('skadia-sport-colors')
    if (saved) return { ...defaultFilters.colorConfig, ...JSON.parse(saved) }
  } catch {
    /* ignore */
  }
  return defaultFilters.colorConfig
}

function loadHeatmapColor(): string {
  try {
    const saved = localStorage.getItem('skadia-sport-colors')
    if (saved) {
      const parsed = JSON.parse(saved)
      if (typeof parsed.heatmapColor === 'string') return parsed.heatmapColor
    }
  } catch {
    /* ignore */
  }
  return defaultFilters.heatmapColor
}

// ── Viewport persistence ─────────────────────────────────────────────────
const VIEWPORT_KEY = 'skadia-map-viewport'
const MAP_DEFAULTS_KEY = 'skadia-map-defaults'

interface StoredViewport {
  center: [number, number]
  zoom: number
  viewMode: ViewMode
  baseStyle: BaseStyle
}

function loadViewport(): StoredViewport | null {
  try {
    const s = localStorage.getItem(VIEWPORT_KEY)
    return s ? JSON.parse(s) : null
  } catch {
    return null
  }
}

function saveViewport(v: StoredViewport) {
  try {
    localStorage.setItem(VIEWPORT_KEY, JSON.stringify(v))
  } catch {
    /* ignore */
  }
}

function loadDefaultBaseStyle(): BaseStyle {
  try {
    const s = localStorage.getItem(MAP_DEFAULTS_KEY)
    if (s) {
      const p = JSON.parse(s)
      // Key validity is checked at render time via selectedBaseLayer; return as-is.
      if (p.defaultBaseStyle) return p.defaultBaseStyle as BaseStyle
    }
  } catch {
    /* ignore */
  }
  return 'osm'
}

function buildTileUrl(
  source: 'heatmap_lines' | 'heatmap_points',
  filters: MapFilterState,
  teleportThresholdM: number, // 0 = no filter
  samplingIntervalM?: number, // undefined = no filter (default value from DB)
  userId?: string, // privacy: filter by current user
): string {
  // Heatmap tiles are routed through the Go API for authentication + per-user isolation.
  // MapLibre v5 loads tiles in a web worker. Workers cannot resolve relative URLs
  // → always force an absolute URL.
  const martinBase = import.meta.env.VITE_MARTIN_URL ?? `${window.location.origin}/api/v1/tiles`
  const base = `${martinBase}/${source}/{z}/{x}/{y}`
  const params = new URLSearchParams()

  if (userId) params.set('user_id', userId)

  const allSelected = filters.sportTypes === null || filters.sportTypes.size === ALL_SPORT_KEYS.length
  if (!allSelected && filters.sportTypes !== null && filters.sportTypes.size > 0) {
    params.set('sport_type', Array.from(filters.sportTypes).join(','))
  }
  if (filters.dateFrom) params.set('date_from', filters.dateFrom)
  if (filters.dateTo) params.set('date_to', filters.dateTo)
  if (teleportThresholdM > 0) {
    params.set('teleport_threshold_m', String(teleportThresholdM))
  }
  if (samplingIntervalM != null && samplingIntervalM > 0) {
    params.set('sample_interval_m', String(samplingIntervalM))
  }
  const effectiveIncludeTags = new Set((filters.tagFilters ?? []).filter(f => f.state === 'include').map(f => f.id))
  const effectiveExcludeTags = new Set((filters.tagFilters ?? []).filter(f => f.state === 'exclude').map(f => f.id))
  applyMapModifierParams(params, filters)
  const includeGear = (filters.gearFilters ?? []).filter(f => f.state === 'include').map(f => f.id)
  const excludeGear = (filters.gearFilters ?? []).filter(f => f.state === 'exclude').map(f => f.id)
  if (effectiveIncludeTags.size) params.set('include_tags', Array.from(effectiveIncludeTags).join(','))
  if (effectiveExcludeTags.size) params.set('exclude_tags', Array.from(effectiveExcludeTags).join(','))
  if (includeGear.length) params.set('include_gear', includeGear.join(','))
  if (excludeGear.length) params.set('exclude_gear', excludeGear.join(','))
  if (filters.countryCodes.length) params.set('country_codes', filters.countryCodes.join(','))

  // Cache buster: forces fresh tiles after MVT function changes.
  // Bump after every heatmap_lines_mvt / heatmap_points_mvt migration.
  params.set('_v', '000387-1')

  const qs = params.toString()
  return qs ? `${base}?${qs}` : base
}

export default function MapPage() {
  const { t, i18n } = useTranslation()
  const { formatDistanceCompact } = useUnitFormatters()
  const mapRelativeRef = useRef<HTMLDivElement>(null)
  const mapRef = useRef<maplibregl.Map | null>(null)
  const routePlannerMapRef = useRef<RoutePlannerMapHandle>(null)
  const navigate = useNavigate()
  const location = useLocation()
  const activeLocale = localeForLanguage(isSupportedLanguage(i18n.language) ? i18n.language : 'de')
  const { theme: uiTheme, setTheme: setUiTheme } = useTheme()
  const themeBeforeDarkMap = useRef<'light' | 'dark'>('light')
  const [savedViewport] = useState<StoredViewport | null>(loadViewport)

  // DB-driven layer catalog, merged with user-owned custom layers.
  // base/overlay include user layers (appended after system layers by sort_order).
  // raw / systemBase / systemOverlay stay system-only for the overlay diff pipeline.
  const { base: baseLayers, systemOverlay: systemOverlayLayers, disabled: disabledLayers } = useMapLayersMerged()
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

  const [baseStyle, setBaseStyle] = useState<BaseStyle>(savedViewport?.baseStyle ?? loadDefaultBaseStyle())
  // Resolve the currently-selected base MapLayer from the DB catalog.
  // Falls back to null while loading (map init guard handles this).
  const selectedBaseLayer = baseLayers.find(l => l.key === baseStyle) ?? baseLayers[0] ?? null
  // Ref for accessing the current baseStyle in unmount cleanup (closure would be stale)
  const baseStyleRef = useRef<BaseStyle>(savedViewport?.baseStyle ?? loadDefaultBaseStyle())
  const [filters, setFilters] = useState<MapFilterState>({
    ...defaultFilters,
    colorConfig: loadColorConfig(),
    heatmapColor: loadHeatmapColor(),
  })
  const { customColors: globalSportColors, getSportColor } = useGlobalSportSettings()
  const [viewMode, setViewMode] = useState<ViewMode>(
    VALID_VIEW_MODES.includes(savedViewport?.viewMode as ViewMode) ? (savedViewport!.viewMode as ViewMode) : 'tracks',
  )
  // Dark map → UI dark mode: switching to the 'dark' map switches the full UI
  // to dark mode; switching away restores the previous state.
  useEffect(() => {
    baseStyleRef.current = baseStyle
    // SCOPE-GAP: hardcoded check on layer key 'dark' to trigger UI dark theme.
    // Spec §Future Considerations #9 (2026-04-26-map-layer-admin-design.md):
    // proper fix is a `triggers_dark_ui` column on map_layers — deferred to a
    // dedicated UX feature plan. If admin disables the 'dark' system layer,
    // this check silently no-ops; that is accepted Phase-1 behaviour.
    // User gate: map-layer-admin plan Task 28, 2026-04-26.
    if (selectedBaseLayer?.key === 'dark' || (!selectedBaseLayer && baseStyle === 'dark')) {
      themeBeforeDarkMap.current = uiTheme
      setUiTheme('dark')
    } else {
      setUiTheme(themeBeforeDarkMap.current)
    }
    // Intentionally omit uiTheme as a dependency — only baseStyle changes should trigger this.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [baseStyle])

  // On page exit: reset dark theme if the dark map was active.
  // The normal else branch in the effect above does not run on unmount, so use a dedicated cleanup.
  useEffect(() => {
    return () => {
      if (baseStyleRef.current === 'dark') {
        setUiTheme(themeBeforeDarkMap.current)
      }
    }
  }, []) // eslint-disable-line react-hooks/exhaustive-deps

  // Track which user_id was last used for each source so changes
  // (for example after loading the /me response) trigger a reload. The summit
  // source also tracks the tile version, see the summit layer effect.
  const lastSummitsSourceKey = useRef<string>('')
  const lastForestsUserId = useRef<string>('')
  const lastPoisUserId = useRef<string>('')

  // Custom Maps
  const [showCustomMaps, setShowCustomMaps] = useState(false)
  const [addMarkerModeMapID, setAddMarkerModeMapID] = useState<string | null>(null)

  // Photos
  const [showPhotos, setShowPhotos] = useState(false)
  const [selectedPhoto, setSelectedPhoto] = useState<MapPhotoEntry | null>(null)
  const photoMarkersRef = useRef<maplibregl.Marker[]>([])

  // Segments
  const [showSegments, setShowSegments] = useState(false)
  const [segmentBbox, setSegmentBbox] = useState<string>('')
  const segmentPopupRef = useRef<maplibregl.Popup | null>(null)
  const [segmentColors, setSegmentColors] = useState<Partial<SegmentColorConfig>>(() => {
    try {
      const saved = localStorage.getItem('skadia-segment-colors')
      return saved ? JSON.parse(saved) : {}
    } catch {
      return {}
    }
  })
  const [segmentFilters, setSegmentFilters] = useState<SegmentsOverlayFilters>(DEFAULT_SEGMENT_FILTERS)
  const handleSegmentFiltersChange = useCallback((f: SegmentsOverlayFilters) => setSegmentFilters(f), [])
  const handleSegmentColorsChange = useCallback((c: Partial<SegmentColorConfig>) => setSegmentColors(c), [])

  // Terra Incognita
  const terraIncognitaRef = useRef<TerraIncognitaCoverage | null>(null)
  const { data: terraIncognitaData, isFetching: terraIncognitaFetching } = useQuery({
    queryKey: ['terra-incognita'],
    queryFn: () => fetchTerraIncognita(),
    staleTime: Infinity, // server-side cache — no automatic refetch
  })

  const [isMapTilesLoading, setIsMapTilesLoading] = useState(false)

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

  // ── Track Inspector (Tracks mode) ─────────────────────────────────────────
  interface TrackInspectorState {
    inspectionKey: number
    anchorPoint: { x: number; y: number }
    activityIds: string[]
    truncated: boolean
    items: TrackPreviewItem[]
    total: number
    nextOffset: number
    hasMore: boolean
    loading: boolean
    loadingMore: boolean
    error: string | null
    initialHitCount: number
  }
  const [trackInspector, setTrackInspector] = useState<TrackInspectorState | null>(null)
  const trackInspectorRef = useRef<TrackInspectorState | null>(null)
  trackInspectorRef.current = trackInspector
  const [highlightedActivityId, setHighlightedActivityId] = useState<string | null>(null)
  const highlightedActivityIdRef = useRef<string | null>(null)
  highlightedActivityIdRef.current = highlightedActivityId
  const trackInspectorReqIdRef = useRef(0)
  const didMoveSinceDownRef = useRef(false)
  const pointerDownPointRef = useRef<{ x: number; y: number } | null>(null)
  const trackCursorActiveRef = useRef(false)

  // ── Route Planner ─────────────────────────────────────────────────────────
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
  const suggestionCountRef = useRef(0)
  const [hoveredSuggestion, setHoveredSuggestion] = useState<number | null>(null)
  const [bottomBarCollapsed, setBottomBarCollapsed] = useState(false)
  const highlight = useStickyHighlight()
  const [filterPanelVisible, setFilterPanelVisible] = useState(() => {
    try {
      const saved = localStorage.getItem('skadia-filter-panel-visible')
      return saved !== null ? saved === 'true' : true
    } catch {
      return true
    }
  })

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
  const preT0HoverToastRouteRef = useRef<string | null>(null)
  const [layerMenuOpen, setLayerMenuOpen] = useState(false)
  const [layerPanelOpen, setLayerPanelOpen] = useState(false)

  const topButtonsRef = useRef<HTMLDivElement>(null)
  const baseStylesFullRowRef = useRef<HTMLDivElement>(null)
  const viewModeGroupRef = useRef<HTMLDivElement>(null)
  const searchRef = useRef<HTMLDivElement>(null)
  const [topOverlap, setTopOverlap] = useState(false)
  const [baseStylesCollapsed, setBaseStylesCollapsedState] = useState(false)

  // Clear URL params after reading them (avoid re-activating on back-navigation)
  useEffect(() => {
    if (searchParams.get('planner') === '1' || searchParams.get('edit_route_id')) {
      navigate('/map', { replace: true })
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps -- mount-only: reads initial location.search, then clears it
  }, [])

  // Auto-open planner panel when routing becomes available
  useEffect(() => {
    if (plannerActive) setPlannerPanelOpen(true)
  }, [plannerActive])

  // Reset panel open state when layout switches between wide and collapsed variants
  useEffect(() => {
    setLayerPanelOpen(false)
  }, [baseStylesCollapsed])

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
    // eslint-disable-next-line react-hooks/exhaustive-deps -- mount-only: reads initial location.state, then clears it
  }, [])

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
    const out: [number, number][] = []
    const wpOrder = new Map(planner.waypoints.map((wp, idx) => [wp.id, idx]))
    const sortedSegments = [...planner.segments].sort(
      (a, b) => (wpOrder.get(a.from_waypoint) ?? Infinity) - (wpOrder.get(b.from_waypoint) ?? Infinity),
    )
    for (let segIdx = 0; segIdx < sortedSegments.length; segIdx++) {
      const coords = sortedSegments[segIdx].geometry?.coordinates ?? []
      const start = segIdx === 0 ? 0 : 1
      for (let coordIdx = start; coordIdx < coords.length; coordIdx++) {
        const coord = coords[coordIdx]
        if (typeof coord[0] === 'number' && typeof coord[1] === 'number') {
          out.push([coord[0], coord[1]])
        }
      }
    }
    return out
  }, [planner.segments, planner.waypoints])

  const profileCoordMap = useMemo(
    () =>
      buildProfileToCoordMap(planner.segments, planner.waypoints) ??
      buildFallbackProfileToCoordMap(planner.elevationProfile, plannerCombinedCoords),
    [planner.elevationProfile, planner.segments, planner.waypoints, plannerCombinedCoords],
  )

  const showPreT0HoverToast = useCallback(() => {
    const routeKey = planner.editingRouteId ?? 'unsaved'
    if (preT0HoverToastRouteRef.current === routeKey) return
    preT0HoverToastRouteRef.current = routeKey
    addToast({
      type: 'info',
      title: t('map.oldElevationProfileTitle'),
      message: t('map.oldElevationProfileMessage'),
      duration: 0,
      action: {
        label: t('map.remigrate'),
        onClick: () => {
          void planner.forceMigrateAndSave?.()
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

  // Style version counter for re-adding layers after style changes
  const [styleVersion, setStyleVersion] = useState(0)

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

  // ── Route Suggestion map layers ──────────────────────────────────────────
  const SUGGESTION_OFFSETS: [number, number][] = useMemo(
    () => [
      [0, 0],
      [-3, 0],
      [3, 0],
    ],
    [],
  )

  useEffect(() => {
    const map = mapRef.current
    if (!map) return

    const cleanup = () => {
      for (let i = 0; i < suggestionCountRef.current; i++) {
        const layerId = `suggestion-layer-${i}`
        const sourceId = `suggestion-source-${i}`
        if (map.getLayer(layerId)) {
          map.off('mouseenter', layerId, handleMouseEnter)
          map.off('mouseleave', layerId, handleMouseLeave)
          map.removeLayer(layerId)
        }
        if (map.getSource(sourceId)) map.removeSource(sourceId)
      }
    }

    function handleMouseEnter(e: maplibregl.MapLayerMouseEvent) {
      map!.getCanvas().style.cursor = 'pointer'
      const feature = e.features?.[0]
      if (feature?.layer?.id) {
        const idx = parseInt(feature.layer.id.replace('suggestion-layer-', ''), 10)
        if (!isNaN(idx)) setHoveredSuggestion(idx)
      }
    }

    function handleMouseLeave() {
      map!.getCanvas().style.cursor = ''
      setHoveredSuggestion(null)
    }

    // Clean up old layers first
    cleanup()

    if (!routeSuggestions) return

    // Track how many layers are active so cleanup can iterate the correct count
    suggestionCountRef.current = Math.min(routeSuggestions.length, 3)

    // Add layers for each suggestion (initial opacity/width, hover handled separately)
    routeSuggestions.forEach((s, i) => {
      if (i >= 3) return // max 3 suggestions
      const sourceId = `suggestion-source-${i}`
      const layerId = `suggestion-layer-${i}`

      map.addSource(sourceId, {
        type: 'geojson',
        data: s.geojson,
      })

      map.addLayer({
        id: layerId,
        type: 'line',
        source: sourceId,
        paint: {
          'line-color': SUGGESTION_COLORS[i % SUGGESTION_COLORS.length],
          'line-width': 4,
          'line-opacity': 0.4,
          'line-translate': SUGGESTION_OFFSETS[i % SUGGESTION_OFFSETS.length],
        },
        layout: {
          'line-cap': 'round',
          'line-join': 'round',
        },
      })

      map.on('mouseenter', layerId, handleMouseEnter)
      map.on('mouseleave', layerId, handleMouseLeave)
    })

    // Fit bounds to show all suggestions
    if (routeSuggestions.length > 0 && routeSuggestions[0]?.geojson?.features?.[0]?.geometry?.coordinates?.length) {
      const allCoords: [number, number][] = []
      routeSuggestions.forEach(s => {
        const coords = s.geojson?.features?.[0]?.geometry?.coordinates
        if (coords) {
          for (const c of coords) {
            allCoords.push([c[0], c[1]])
          }
        }
      })
      if (allCoords.length > 0) {
        const bounds = new maplibregl.LngLatBounds(allCoords[0], allCoords[0])
        allCoords.forEach(c => bounds.extend(c))
        const sw = bounds.getSouthWest()
        const ne = bounds.getNorthEast()
        map.fitBounds(bounds, { padding: 80, maxZoom: pickMaxZoomForBounds(sw.lat, sw.lng, ne.lat, ne.lng) })
      }
    }

    return cleanup
  }, [routeSuggestions, SUGGESTION_OFFSETS])

  // Update suggestion layer paint properties on hover without rebuilding layers
  useEffect(() => {
    const map = mapRef.current
    if (!map || !routeSuggestions) return

    for (let i = 0; i < routeSuggestions.length; i++) {
      const layerId = `suggestion-layer-${i}`
      if (!map.getLayer(layerId)) continue
      const isHovered = hoveredSuggestion === i
      map.setPaintProperty(layerId, 'line-opacity', isHovered ? 0.9 : 0.4)
      map.setPaintProperty(layerId, 'line-width', isHovered ? 6 : 4)
    }
  }, [hoveredSuggestion, routeSuggestions])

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
      toggleOffroad: planner.toggleOffroad,
      updateControlPoint: planner.updateControlPoint,
      insertControlPoint: planner.insertControlPoint,
      removeControlPoint: planner.removeControlPoint,
      highlightedType: highlight.effective,
      isCalculating: planner.isCalculating,
      // Perf (Wave 3, Fix 1): dependency list rewritten to concrete fields. Previously
      // the memo depended on the whole `planner` object (new identity on EVERY
      // setState in useRoutePlanner — for example routeStats updates), which constantly
      // invalidated it and triggered useRouteEditor effects (5× setData on MapLibre).
      // All planner.* callbacks are stable in useRoutePlanner via useCallback.
      // eslint-disable-next-line react-hooks/exhaustive-deps
    }),
    [
      planner.waypoints,
      planner.segments,
      planner.isCalculating,
      planner.addWaypoint,
      planner.moveWaypoint,
      planner.removeWaypoint,
      planner.insertViaWaypoint,
      planner.toggleOffroad,
      planner.updateControlPoint,
      planner.insertControlPoint,
      planner.removeControlPoint,
      highlight.effective,
    ],
  )

  // Register MapLibre click handlers for route editing
  useRouteEditor(mapRef, routeEditorState, plannerActive, styleVersion)

  // ── Descriptor overlay MapLibre layer init ────────────────────────────────
  // Initialise LAYER_RANGE_HIGHLIGHT + LAYER_SCALE_BASE sources/layers once the
  // MapLibre style is ready.  `layersReady` flips true after the first setup so
  // the setData-effects below re-run after sources exist.
  //
  // Add-order is intentionally inverted vs. Z-order (bindend, Critic-R3 #16):
  //   1. LAYER_RANGE_HIGHLIGHT first → guaranteed present as `beforeId` for step 2.
  //   2. LAYER_SCALE_BASE second, beforeId = LAYER_RANGE_HIGHLIGHT.
  const [layersReady, setLayersReady] = useState(false)
  const [summitPinned, setSummitPinned] = useState(false)
  const [summitHovered, setSummitHovered] = useState(false)
  const summitMarkersActive = summitPinned || summitHovered
  const toggleSummitPin = useCallback(() => setSummitPinned(p => !p), [])

  useEffect(() => {
    const map = mapRef.current
    // styleVersion === 0: map not initialized yet (matches the pattern used by all
    // other effects in MapPage). Setup only runs after the first style.load.
    if (!map || styleVersion === 0) return

    // Z-Order enforcement — run at the end of every setupLayers call (idempotent).
    // Desired order bottom→top: LAYER_VF_UNKNOWN < LAYER_SCALE_BASE < LAYER_RANGE_HIGHLIGHT
    // LAYER_ROUTE_HIGHLIGHT (from useRouteEditor) sits above all three.
    // If LAYER_ROUTE_HIGHLIGHT is not yet mounted (race on first load), we move
    // LAYER_SCALE_BASE and LAYER_RANGE_HIGHLIGHT below it via `undefined` (i.e. top of
    // stack) and rely on relative ordering between those two to stay correct.
    const enforceZOrder = () => {
      const anchor = map.getLayer(LAYER_ROUTE_HIGHLIGHT) ? LAYER_ROUTE_HIGHLIGHT : undefined
      // Move from bottom to top so each subsequent moveLayer ends up below the next.
      for (const id of [LAYER_VF_UNKNOWN, LAYER_SCALE_BASE, LAYER_RANGE_HIGHLIGHT, LAYER_SUMMIT_MARKERS] as const) {
        if (map.getLayer(id)) {
          try {
            map.moveLayer(id, anchor)
          } catch {
            // Best-effort — tolerate if layer was removed between check and move.
          }
        }
      }
    }

    const setupLayers = () => {
      // 1. Range-Highlight (forest/protected descriptor-hover overlay).
      if (!map.getSource(SOURCE_RANGE_HIGHLIGHT)) {
        map.addSource(SOURCE_RANGE_HIGHLIGHT, {
          type: 'geojson',
          data: { type: 'FeatureCollection', features: [] },
        })
      }
      if (!map.getLayer(LAYER_RANGE_HIGHLIGHT)) {
        const before = map.getLayer(LAYER_ROUTE_HIGHLIGHT) ? LAYER_ROUTE_HIGHLIGHT : undefined
        map.addLayer(
          {
            id: LAYER_RANGE_HIGHLIGHT,
            type: 'line',
            source: SOURCE_RANGE_HIGHLIGHT,
            paint: {
              'line-color': [
                'match',
                ['get', 'category'],
                'forest',
                HIGHLIGHT_COLORS.forest,
                'protected',
                HIGHLIGHT_COLORS.protected,
                '#f59e0b',
              ],
              'line-width': 8,
            },
            layout: {
              'line-cap': 'round',
              'line-join': 'round',
            },
          },
          before,
        )
      }

      // 2. VF K? layer (Invariant I9 — permanently active, not pin-dependent).
      //    Renders highway=via_ferrata segments without confirmed difficulty as
      //    dashed warning stripes, regardless of whether scalePin === 'vf'.
      if (!map.getSource(SOURCE_VF_UNKNOWN)) {
        map.addSource(SOURCE_VF_UNKNOWN, {
          type: 'geojson',
          data: { type: 'FeatureCollection', features: [] },
        })
      }
      if (!map.getLayer(LAYER_VF_UNKNOWN)) {
        const before = map.getLayer(LAYER_SCALE_BASE) ? LAYER_SCALE_BASE : undefined
        map.addLayer(
          {
            id: LAYER_VF_UNKNOWN,
            type: 'line',
            source: SOURCE_VF_UNKNOWN,
            paint: {
              'line-color': VF_UNKNOWN_COLOR,
              'line-width': 6,
              'line-dasharray': [2, 2],
            },
            layout: {
              'line-cap': 'butt',
              'line-join': 'round',
            },
          },
          before,
        )
      }

      // 3. Scale-Base (SAC/MTB/VF coloured segments when a scale-pin is active).
      if (!map.getSource(SOURCE_SCALE_BASE)) {
        map.addSource(SOURCE_SCALE_BASE, {
          type: 'geojson',
          data: { type: 'FeatureCollection', features: [] },
        })
      }
      if (!map.getLayer(LAYER_SCALE_BASE)) {
        const before = map.getLayer(LAYER_RANGE_HIGHLIGHT) ? LAYER_RANGE_HIGHLIGHT : undefined
        map.addLayer(
          {
            id: LAYER_SCALE_BASE,
            type: 'line',
            source: SOURCE_SCALE_BASE,
            paint: {
              'line-color': [
                'match',
                ['get', 'level'],
                'T1',
                SAC_COLORS.T1,
                'T2',
                SAC_COLORS.T2,
                'T3',
                SAC_COLORS.T3,
                'T4',
                SAC_COLORS.T4,
                'T5',
                SAC_COLORS.T5,
                'T6',
                SAC_COLORS.T6,
                'S0',
                MTB_COLORS.S0,
                'S1',
                MTB_COLORS.S1,
                'S2',
                MTB_COLORS.S2,
                'S3',
                MTB_COLORS.S3,
                'S4',
                MTB_COLORS.S4,
                'S5',
                MTB_COLORS.S5,
                'K1',
                VF_COLORS.K1,
                'K2',
                VF_COLORS.K2,
                'K3',
                VF_COLORS.K3,
                'K4',
                VF_COLORS.K4,
                'K5',
                VF_COLORS.K5,
                'K6',
                VF_COLORS.K6,
                '#71717a',
              ],
              'line-width': 6,
            },
            layout: {
              'line-cap': 'round',
              'line-join': 'round',
            },
          },
          before,
        )
      }

      // 4. Summit markers (symbol layer — hover on summit badge in stats row).
      if (!map.getSource(SOURCE_SUMMIT_MARKERS)) {
        map.addSource(SOURCE_SUMMIT_MARKERS, {
          type: 'geojson',
          data: { type: 'FeatureCollection', features: [] },
        })
      }
      if (!map.hasImage('summit-icon')) {
        // Mountain silhouette: triangle with snow cap — drawn synchronously on canvas.
        const sz = 32
        const cvs = document.createElement('canvas')
        cvs.width = sz
        cvs.height = sz
        const ctx = cvs.getContext('2d')!
        // Mountain body
        ctx.beginPath()
        ctx.moveTo(sz / 2, 2)
        ctx.lineTo(2, sz - 2)
        ctx.lineTo(sz - 2, sz - 2)
        ctx.closePath()
        ctx.fillStyle = '#475569'
        ctx.fill()
        ctx.strokeStyle = '#ffffff'
        ctx.lineWidth = 2.5
        ctx.lineJoin = 'round'
        ctx.stroke()
        // Snow cap (covers the inner part of the stroke — stays clean white)
        ctx.beginPath()
        ctx.moveTo(sz / 2, 2)
        ctx.lineTo(sz / 2 - 5, 12)
        ctx.lineTo(sz / 2 + 5, 12)
        ctx.closePath()
        ctx.fillStyle = '#f1f5f9'
        ctx.fill()
        map.addImage('summit-icon', ctx.getImageData(0, 0, sz, sz))
      }
      if (!map.getLayer(LAYER_SUMMIT_MARKERS)) {
        map.addLayer({
          id: LAYER_SUMMIT_MARKERS,
          type: 'symbol',
          source: SOURCE_SUMMIT_MARKERS,
          layout: {
            'icon-image': 'summit-icon',
            'icon-size': 1,
            'icon-allow-overlap': true,
            'icon-ignore-placement': true,
          },
        })
      }

      // Enforce Z-order explicitly after all addLayer calls (fixes race with useRouteEditor).
      enforceZOrder()

      setLayersReady(true)
    }

    // isStyleLoaded() is NOT checked — it returns false while tiles are still being
    // decoded by web workers, even though addSource/addLayer work fine.
    // styleVersion > 0 already guarantees that style.load has fired.
    // (Same pattern as the overlay effect around line ~1217.)
    setupLayers()
  }, [styleVersion])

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

  // ── parsedCoords: shared coordinate array for both overlay useMemos ───────
  //
  // V6 retrofit (regression case): coordinates now come from planner.routeStats.coordinates
  // instead of activeSuggestion.geojson. routeStats is populated by the hook in all modes
  // (BadRouter source 1, loadSuggestion source 2, recalculateAll source 3),
  // so the overlay also works for manually planned routes without activeSuggestion.
  //
  // Fallback to activeSuggestion GeoJSON: when routeStats is still null but
  // an activeSuggestion exists (for example directly after suggestion load, before
  // loadSuggestion sets routeStats — typically <100ms, but guarded defensively).
  const activeIdx = hoveredSuggestion ?? 0
  const activeSuggestion = routeSuggestions?.[activeIdx]
  const parsedCoords = useMemo<number[][]>(() => {
    if (planner.routeStats && planner.routeStats.coordinates.length >= 2) {
      return planner.routeStats.coordinates
    }
    // Fallback: activeSuggestion.geojson (suggestion flow before routeStats is set)
    return (activeSuggestion?.geojson?.features?.[0]?.geometry?.coordinates ?? []) as number[][]
  }, [planner.routeStats, activeSuggestion?.geojson])

  // ── Scale-Base source content (SAC/MTB/VF coloured ranges) ─────────────────
  //
  // V6 retrofit (regression case): ranges now come from planner.routeStats instead
  // of activeSuggestion. This allows SAC/MTB/VF coloring for manually planned
  // routes (BadRouter source 1) without an active suggestion.
  // scaleEffective = scalePin ?? scaleHover — hover provides a transient
  // map preview (incl. ScaleLegend), click pins persistently. Both read
  // the same range selection from routeStats.
  const scaleBaseFeatures = useMemo(() => {
    if (!planner.scaleEffective || parsedCoords.length < 2) return []
    const stats = planner.routeStats
    if (!stats) return []
    const ranges =
      planner.scaleEffective === 'sac'
        ? stats.sac_ranges
        : planner.scaleEffective === 'mtb'
          ? stats.mtb_ranges
          : planner.scaleEffective === 'vf'
            ? stats.vf_ranges
            : undefined
    if (!ranges) return []
    const features: GeoJSON.Feature[] = []
    for (const [level, levelRanges] of Object.entries(ranges)) {
      for (const r of levelRanges as CoordRange[]) {
        const slice = parsedCoords.slice(r.from, Math.min(r.to, parsedCoords.length))
        if (slice.length >= 2) {
          features.push({
            type: 'Feature',
            geometry: { type: 'LineString', coordinates: slice },
            properties: { level, category: planner.scaleEffective },
          })
        }
      }
    }
    return features
  }, [planner.scaleEffective, planner.routeStats, parsedCoords])

  useEffect(() => {
    if (!layersReady) return
    const map = mapRef.current
    if (!map) return
    const src = map.getSource(SOURCE_SCALE_BASE) as maplibregl.GeoJSONSource | undefined
    src?.setData({ type: 'FeatureCollection', features: scaleBaseFeatures })
    if (scaleBaseFeatures.length > 0) {
      const routeLine = 'route-planner-line'
      const routeCasing = 'route-planner-line-casing'
      const belowId = map.getLayer(LAYER_VF_UNKNOWN) ? LAYER_VF_UNKNOWN : LAYER_SCALE_BASE
      for (const id of [routeCasing, routeLine] as const) {
        if (map.getLayer(id)) {
          try {
            map.moveLayer(id, belowId)
          } catch (_) {
            /* layer in transition */
          }
        }
      }
    }
  }, [scaleBaseFeatures, layersReady, planner.scaleEffective, styleVersion])

  // ── VF K? source content (Invariant I9 — permanently active, not pin-dependent) ──
  // This effect has NO dependency on scalePin. It fires as soon as
  // vf_unknown_ranges is non-empty, regardless of whether the user activated the VF pin.
  // Rationale: K? ranges are a safety warning (via ferrata without confirmed
  // difficulty) — the user must ALWAYS see them, not only after accidentally
  // clicking the VF pin.
  useEffect(() => {
    if (!layersReady) return
    const map = mapRef.current
    if (!map) return
    const src = map.getSource(SOURCE_VF_UNKNOWN) as maplibregl.GeoJSONSource | undefined
    if (!src) return
    // V6 retrofit (regression case): vf_unknown_ranges from planner.routeStats instead
    // of activeSuggestion — shows K? overlay for manually planned routes too.
    const unknown = planner.routeStats?.vf_unknown_ranges ?? []
    if (unknown.length === 0 || parsedCoords.length < 2) {
      src.setData({ type: 'FeatureCollection', features: [] })
      return
    }
    const features = unknown.map(r => ({
      type: 'Feature' as const,
      properties: {},
      geometry: {
        type: 'LineString' as const,
        coordinates: parsedCoords.slice(r.from, Math.min(r.to, parsedCoords.length)),
      },
    }))
    src.setData({ type: 'FeatureCollection', features })
  }, [planner.routeStats?.vf_unknown_ranges, parsedCoords, layersReady, styleVersion])

  // ── Summit markers source content (hover on summit badge) ─────────────────
  useEffect(() => {
    if (!layersReady) return
    const map = mapRef.current
    if (!map) return
    const src = map.getSource(SOURCE_SUMMIT_MARKERS) as maplibregl.GeoJSONSource | undefined
    const summits = summitMarkersActive ? (planner.routeStats?.summits_passed ?? []) : []
    src?.setData({
      type: 'FeatureCollection',
      features: summits.map(s => ({
        type: 'Feature' as const,
        geometry: { type: 'Point' as const, coordinates: [s.lng, s.lat] },
        properties: { name: s.name, ele_m: s.ele_m, category: s.category },
      })),
    })
    // Z-order: summit markers must sit above the route line (useRouteEditor adds
    // route-planner-line without beforeId → it lands above our layers from setupLayers).
    // On activation, explicitly move before LAYER_ROUTE_HIGHLIGHT (= above LAYER_ROUTED)
    // so summit points stay visible regardless of when useRouteEditor.addLayers ran.
    if (summits.length > 0 && map.getLayer(LAYER_SUMMIT_MARKERS)) {
      const before = map.getLayer(LAYER_ROUTE_HIGHLIGHT) ? LAYER_ROUTE_HIGHLIGHT : undefined
      try {
        map.moveLayer(LAYER_SUMMIT_MARKERS, before)
      } catch {
        /* layer in transition */
      }
    }
  }, [summitMarkersActive, planner.routeStats?.summits_passed, layersReady, styleVersion])

  // ── Highlight-Overlay source content (forest/protected descriptor-hover) ──
  //
  // V6 retrofit (regression case, complete): forest_ranges / protected_ranges now
  // come from planner.routeStats instead of activeSuggestion — the highlight overlay
  // therefore also works for manually planned routes. The Wave2 FE hook ensures
  // statsFromSuggestion includes both keys.
  const highlightFeatures = useMemo(() => {
    const hk = highlight.effective
    if (!hk || hk.kind !== 'descriptor') return []
    let ranges: CoordRange[] | null = null
    let category: string | undefined
    if (hk.descriptorKey === 'high_forest') {
      ranges = planner.routeStats?.forest_ranges ?? null
      category = 'forest'
    }
    if (hk.descriptorKey === 'high_protected') {
      ranges = planner.routeStats?.protected_ranges ?? null
      category = 'protected'
    }
    if (!ranges || !category) return []
    const features: GeoJSON.Feature[] = []
    for (const r of ranges) {
      const slice = parsedCoords.slice(r.from, Math.min(r.to, parsedCoords.length))
      if (slice.length >= 2) {
        features.push({
          type: 'Feature',
          geometry: { type: 'LineString', coordinates: slice },
          properties: { category },
        })
      }
    }
    return features
  }, [planner.routeStats, highlight.effective, parsedCoords])

  useEffect(() => {
    if (!layersReady) return
    const map = mapRef.current
    if (!map) return
    const src = map.getSource(SOURCE_RANGE_HIGHLIGHT) as maplibregl.GeoJSONSource | undefined
    src?.setData({ type: 'FeatureCollection', features: highlightFeatures })
  }, [highlightFeatures, layersReady, styleVersion])

  // Drag-to-merge: dialog state
  const [tagMergeDialog, setTagMergeDialog] = useState<{
    draggedTag: Tag
    nearbyTag: Tag
    marker: maplibregl.Marker
    originalLngLat: { lng: number; lat: number }
  } | null>(null)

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

  const queryClient = useQueryClient()
  const locationSyncTimersRef = useRef<Map<string, ReturnType<typeof setTimeout>>>(new Map())

  // Cleanup locationSyncTimers on unmount
  useEffect(
    () => () => {
      locationSyncTimersRef.current.forEach(t => clearTimeout(t))
    },
    [],
  )

  // Load heatmap settings (teleport filter)
  const { data: heatmapSettings } = useQuery({
    queryKey: ['heatmap-settings'],
    queryFn: getHeatmapSettings,
  })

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

  const { data: meData } = useQuery({
    queryKey: ['me'],
    queryFn: () => apiClient<{ user_id: string }>('/me'),
    staleTime: Infinity,
  })
  const currentUserId = meData?.user_id ?? ''

  // The summit tiles carry the user's visited state and are cached by URL, so the
  // URL includes a version that changes when the user's summit visits change.
  // The layer waits until the lookup has settled; a failed lookup only means
  // the URL has no version.
  const { data: summitTileVersion, isPending: summitTileVersionPending } = useQuery({
    queryKey: ['summit-tile-version', currentUserId],
    queryFn: fetchSummitTileVersion,
    enabled: overlayState.showSummits && currentUserId !== '',
    staleTime: 0,
    refetchOnMount: 'always',
    retry: false,
  })

  const { data: visitedPoisGeoJSON } = useQuery({
    queryKey: ['visited-pois'],
    queryFn: () => apiClient<GeoJSON.FeatureCollection>('/geo/visited-pois'),
    enabled: overlayState.showVisitedPois,
  })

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

  const teleportThresholdM = heatmapSettings?.teleport_filter_map ? (heatmapSettings.teleport_threshold_m ?? 2000) : 0

  const samplingIntervalM = heatmapSettings?.sampling_interval_m ?? 20

  // Refs so the style.load handler always sees current values without
  // needing to be registered again every time.
  const filtersRef = useRef(filters)
  const globalSportColorsRef = useRef(globalSportColors)
  const viewModeRef = useRef(viewMode)
  const teleportRef = useRef(teleportThresholdM)
  const samplingRef = useRef(samplingIntervalM)
  const prevBaseStyleRef = useRef<BaseStyle>(savedViewport?.baseStyle ?? loadDefaultBaseStyle())
  // Save camera state before setStyle() → persistent style.load handler restores it.
  const pendingCameraRestoreRef = useRef<{ center: maplibregl.LngLat; zoom: number } | null>(null)
  useEffect(() => {
    filtersRef.current = filters
  }, [filters])
  useEffect(() => {
    globalSportColorsRef.current = globalSportColors
  }, [globalSportColors])
  useEffect(() => {
    viewModeRef.current = viewMode
    const stored = loadViewport()
    if (stored) {
      saveViewport({ ...stored, viewMode })
    }
  }, [viewMode])
  const currentUserIdRef = useRef(currentUserId)
  useEffect(() => {
    currentUserIdRef.current = currentUserId
  }, [currentUserId])
  useEffect(() => {
    teleportRef.current = teleportThresholdM
  }, [teleportThresholdM])
  useEffect(() => {
    samplingRef.current = samplingIntervalM
  }, [samplingIntervalM])

  const initialMapStyle = useMemo(
    () =>
      selectedBaseLayer
        ? (buildLayerStyle(selectedBaseLayer, (caps ?? {}) as import('@/lib/mapStyles').Capabilities) as
            | import('maplibre-gl').StyleSpecification
            | string)
        : ({ version: 8, sources: {}, layers: [] } as import('maplibre-gl').StyleSpecification),
    // Initial style is consumed only by RoutePlannerMap's mount effect.
    // eslint-disable-next-line react-hooks/exhaustive-deps
    [],
  )

  const handleMapStyleLoad = useCallback((map: maplibregl.Map) => {
    // Restore camera position atomically after style changes (prevents the race condition
    // where map.once('style.load') is registered too late for synchronous setStyle()).
    if (pendingCameraRestoreRef.current) {
      map.jumpTo(pendingCameraRestoreRef.current)
      pendingCameraRestoreRef.current = null
    }
    map.resize()
    // Cleanup only — layers are built exclusively by the useEffect (styleVersion dep).
    // Prevents duplicate addSource→removeSource→addSource, which caused canceled
    // tile requests and gaps during client-side navigation.
    removeOverlayLayers(map)
    removeTerraIncognitaLayers(map)
    setStyleVersion(v => v + 1)
  }, [])

  const getViewportSnapshot = useCallback(
    () => ({
      center: savedViewport ? savedViewport.center : ([10.45, 51.16] as [number, number]),
      zoom: savedViewport ? savedViewport.zoom : 6,
      viewMode: viewModeRef.current,
      baseStyle: prevBaseStyleRef.current,
    }),
    [savedViewport],
  )

  useEffect(() => {
    let rafId = 0
    const measure = () => {
      const buttons = topButtonsRef.current?.getBoundingClientRect()
      const search = searchRef.current?.getBoundingClientRect()
      const base = baseStylesFullRowRef.current?.getBoundingClientRect()
      const view = viewModeGroupRef.current?.getBoundingClientRect()
      const gap = 8
      if (buttons && search && buttons.width > 0 && search.width > 0) {
        setTopOverlap(search.right + gap > buttons.left)
      }
      if (base && view && base.width > 0 && view.width > 0) {
        setBaseStylesCollapsedState(base.right + gap > view.left)
      }
    }
    const schedule = () => {
      cancelAnimationFrame(rafId)
      rafId = requestAnimationFrame(measure)
    }
    schedule()
    const ro = new ResizeObserver(schedule)
    if (mapRelativeRef.current) ro.observe(mapRelativeRef.current)
    if (topButtonsRef.current) ro.observe(topButtonsRef.current)
    if (baseStylesFullRowRef.current) ro.observe(baseStylesFullRowRef.current)
    if (viewModeGroupRef.current) ro.observe(viewModeGroupRef.current)
    window.addEventListener('resize', schedule)
    return () => {
      cancelAnimationFrame(rafId)
      ro.disconnect()
      window.removeEventListener('resize', schedule)
    }
  }, [])

  // ── Catalog-load: apply real base style once the DB catalog arrives ─────
  // When MapPage renders before the first fetch completes, the map is initialized
  // with a minimal placeholder style (see init effect above). This effect fires
  // once the catalog provides a valid selectedBaseLayer and swaps it in.
  const catalogAppliedRef = useRef(false)
  useEffect(() => {
    const map = mapRef.current
    if (!map || !selectedBaseLayer || catalogAppliedRef.current) return
    catalogAppliedRef.current = true
    const mapCaps = (caps ?? {}) as import('@/lib/mapStyles').Capabilities
    try {
      map.setStyle(buildLayerStyle(selectedBaseLayer, mapCaps) as import('maplibre-gl').StyleSpecification | string)
    } catch {
      /* capability mismatch during cold start — ignore, user can switch manually */
    }
  }, [baseLayers]) // eslint-disable-line react-hooks/exhaustive-deps

  // ── Switch map style ───────────────────────────────────────────────────────
  // prevBaseStyleRef prevents the redundant setStyle() call on the first render
  // (baseStyle='osm' == initial style of the map instance). Without this guard,
  // MapLibre would throw "Style is not done loading.. Rebuilding from scratch".
  useEffect(() => {
    const map = mapRef.current
    if (!map || !selectedBaseLayer || prevBaseStyleRef.current === baseStyle) return
    prevBaseStyleRef.current = baseStyle

    // Save camera before setStyle() — persistent style.load handler restores it.
    // map.once() would not solve the race condition: with inline StyleSpecification objects,
    // style.load can fire synchronously before map.once() is registered.
    pendingCameraRestoreRef.current = { center: map.getCenter(), zoom: map.getZoom() }

    const mapCaps = (caps ?? {}) as import('@/lib/mapStyles').Capabilities
    map.setStyle(buildLayerStyle(selectedBaseLayer, mapCaps) as import('maplibre-gl').StyleSpecification | string)

    // Persist baseStyle change to viewport
    const stored = loadViewport()
    if (stored) {
      saveViewport({ ...stored, baseStyle })
    }
  }, [baseStyle]) // eslint-disable-line react-hooks/exhaustive-deps

  // ── Update overlay on filter/mode/settings changes ────────────────────────
  // Intentionally do NOT include showLocationTags in deps — that flag affects only
  // MapLibre markers, not tile layers → no unnecessary layer rebuild.
  // styleVersion must be in deps: after setStyle(), all custom sources/layers are
  // deleted; the style.load handler adds them back and increments styleVersion
  // so this effect fires again and cleanly restores layer state.
  useEffect(() => {
    const map = mapRef.current
    // styleVersion === 0 means: style.load has never fired → map not initialized yet.
    // isStyleLoaded() is NOT checked: it returns false while tiles are still being
    // decoded by web workers, even though addSource/addLayer work fine.
    if (!map || styleVersion === 0) return
    if (viewMode === 'terra_incognita') {
      // When switching to Terra Incognita: remove overlay source completely (incl. tile cache),
      // because the source is no longer needed for Terra Incognita.
      removeOverlayLayers(map)
      removeTerraIncognitaLayers(map)
      // Immediate fog (when terraIncognitaData is missing: full-world coverage as fallback).
      const rings = terraIncognitaRef.current?.rings ?? []
      if (rings.length) addTerraIncognitaLayers(map, rings)
    } else if (viewMode === 'off') {
      removeOverlayLayers(map)
      removeTerraIncognitaLayers(map)
    } else {
      removeOverlayLayers(map)
      removeTerraIncognitaLayers(map)
      // Per-user tiles: wait for the user id so the source URL never lacks it.
      if (currentUserId && (filters.sportTypes === null || filters.sportTypes.size > 0)) {
        addOverlayLayers(
          map,
          filters,
          viewMode,
          teleportThresholdM,
          samplingIntervalM,
          currentUserId,
          globalSportColors,
          highlightedActivityIdRef.current,
        )
      }
    }
    reconcileMapLayerOrder(map, applyOrderRef.current)
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [
    filters.sportTypes,
    filters.dateFrom,
    filters.dateTo,
    filters.opacity,
    filters.colorConfig,
    filters.heatmapColor,
    filters.tagFilters,
    filters.gearFilters,
    filters.countryCodes,
    filters.isElectric,
    filters.isCommute,
    viewMode,
    heatmapSettings,
    teleportThresholdM,
    samplingIntervalM,
    styleVersion,
    currentUserId,
    globalSportColors,
  ])

  // ── Reactive highlight & dimming for Track Inspector ─────────────────────
  useEffect(() => {
    const map = mapRef.current
    if (!map || styleVersion === 0 || viewMode !== 'tracks') return

    const { lineOpacity, glowOpacity } = computeTracksOpacity(filters.opacity, Boolean(highlightedActivityId))
    const filterExpr: maplibregl.FilterSpecification = ['==', ['get', 'activity_id'], highlightedActivityId ?? '']
    const lineColor = buildMapLineColor(filters.colorConfig, globalSportColors)

    if (map.getLayer('heatmap-lines')) {
      map.setPaintProperty('heatmap-lines', 'line-opacity', lineOpacity)
    }
    if (map.getLayer('heatmap-tracks-glow')) {
      map.setPaintProperty('heatmap-tracks-glow', 'line-opacity', glowOpacity)
    }
    if (map.getLayer('heatmap-track-highlight-halo')) {
      map.setFilter('heatmap-track-highlight-halo', filterExpr)
    }
    if (map.getLayer('heatmap-track-highlight-line')) {
      map.setFilter('heatmap-track-highlight-line', filterExpr)
      map.setPaintProperty('heatmap-track-highlight-line', 'line-color', lineColor)
    }
  }, [
    highlightedActivityId,
    viewMode,
    filters.opacity,
    filters.colorConfig,
    globalSportColors,
    heatmapSettings,
    styleVersion,
  ])

  const closeTrackInspector = useCallback(() => {
    trackInspectorReqIdRef.current += 1
    setTrackInspector(null)
    setHighlightedActivityId(null)
  }, [])

  const loadTrackPreviewsPage = useCallback(
    async (ids: string[], offset: number, reqId: number) => {
      try {
        const resp = await fetchTrackPreviews(ids, { limit: 50, offset })
        if (trackInspectorReqIdRef.current !== reqId) return

        if (offset === 0) {
          if (resp.total === 0 || resp.items.length === 0) {
            closeTrackInspector()
            return
          }
          if (resp.total === 1 && resp.items.length === 1) {
            setHighlightedActivityId(resp.items[0].id)
          }
          const nextOffset = resp.items.length
          setTrackInspector(prev =>
            prev
              ? {
                  ...prev,
                  items: resp.items,
                  total: resp.total,
                  nextOffset,
                  hasMore: nextOffset > 0 && nextOffset < resp.total,
                  loading: false,
                  loadingMore: false,
                  error: null,
                }
              : null,
          )
        } else {
          setTrackInspector(prev => {
            if (!prev) return null
            const seen = new Set(prev.items.map(it => it.id))
            const merged = [...prev.items, ...resp.items.filter(it => !seen.has(it.id))]
            const nextOffset = offset + resp.items.length
            return {
              ...prev,
              items: merged,
              total: resp.total,
              nextOffset,
              hasMore: resp.items.length > 0 && nextOffset < resp.total,
              loading: false,
              loadingMore: false,
              error: null,
            }
          })
        }
      } catch (err) {
        if (trackInspectorReqIdRef.current !== reqId) return
        if (offset === 0) {
          setHighlightedActivityId(null)
        }
        const message = err instanceof Error ? err.message : 'Failed to load activities'
        setTrackInspector(prev =>
          prev
            ? {
                ...prev,
                loading: false,
                loadingMore: false,
                error: message,
              }
            : null,
        )
      }
    },
    [closeTrackInspector],
  )

  const handleTrackInspectorLoadMore = useCallback(() => {
    const current = trackInspectorRef.current
    if (!current || current.loadingMore || !current.hasMore) return
    const reqId = ++trackInspectorReqIdRef.current
    setTrackInspector(prev => (prev ? { ...prev, loadingMore: true, error: null } : null))
    void loadTrackPreviewsPage(current.activityIds, current.nextOffset, reqId)
  }, [loadTrackPreviewsPage])

  const handleTrackInspectorRetry = useCallback(() => {
    const current = trackInspectorRef.current
    if (!current) return
    const reqId = ++trackInspectorReqIdRef.current
    setTrackInspector(prev => (prev ? { ...prev, loading: true, error: null } : null))
    void loadTrackPreviewsPage(current.activityIds, 0, reqId)
  }, [loadTrackPreviewsPage])

  const handleZoomToTrack = useCallback((bbox: [number, number, number, number]) => {
    const map = mapRef.current
    if (!map) return
    const rect = map.getContainer().getBoundingClientRect()
    const maxPad = Math.max(0, Math.floor(Math.min(rect.width, rect.height) * 0.25))
    const padding = Math.min(80, maxPad)
    map.fitBounds(
      [
        [bbox[0], bbox[1]],
        [bbox[2], bbox[3]],
      ],
      {
        padding,
        maxZoom: 16,
        duration: 600,
      },
    )
  }, [])

  // ── Track Inspector click, drag-guard & rAF hover cursor (Tracks mode) ────
  useEffect(() => {
    const map = mapRef.current
    if (
      !map ||
      styleVersion === 0 ||
      viewMode !== 'tracks' ||
      plannerActive ||
      addMarkerModeMapID ||
      showIndoorAssign ||
      newLocationPick
    ) {
      return
    }

    let hoverRafId = 0

    const getExistingPriorityLayers = (): string[] =>
      TRACK_INSPECTOR_PRIORITY_LAYERS.filter(id => Boolean(map.getLayer(id)))

    const clearOwnedCursor = () => {
      if (trackCursorActiveRef.current) {
        if (map.getCanvas().style.cursor === 'pointer') {
          map.getCanvas().style.cursor = ''
        }
        trackCursorActiveRef.current = false
      }
    }

    const onMouseDown = (e: maplibregl.MapMouseEvent) => {
      if (e.originalEvent.button === 0) {
        didMoveSinceDownRef.current = false
        pointerDownPointRef.current = { x: e.point.x, y: e.point.y }
      } else {
        didMoveSinceDownRef.current = true
        pointerDownPointRef.current = null
      }
    }

    const onTouchStart = (e: maplibregl.MapTouchEvent) => {
      if (e.points && e.points.length === 1) {
        didMoveSinceDownRef.current = false
        pointerDownPointRef.current = { x: e.point.x, y: e.point.y }
      } else {
        didMoveSinceDownRef.current = true
        pointerDownPointRef.current = null
      }
    }

    const onMoveOrZoom = () => {
      didMoveSinceDownRef.current = true
      if (hoverRafId) {
        cancelAnimationFrame(hoverRafId)
        hoverRafId = 0
      }
      clearOwnedCursor()
    }

    const onMouseOut = () => {
      if (hoverRafId) {
        cancelAnimationFrame(hoverRafId)
        hoverRafId = 0
      }
      clearOwnedCursor()
    }

    const onMouseMove = (e: maplibregl.MapMouseEvent) => {
      if (e.originalEvent.buttons !== 0 || map.isMoving() || map.isZooming()) {
        clearOwnedCursor()
        return
      }
      const pt = { x: e.point.x, y: e.point.y }
      if (hoverRafId) cancelAnimationFrame(hoverRafId)
      hoverRafId = requestAnimationFrame(() => {
        hoverRafId = 0
        const existingPriority = getExistingPriorityLayers()
        if (
          existingPriority.length > 0 &&
          map.queryRenderedFeatures([pt.x, pt.y], { layers: existingPriority }).length > 0
        ) {
          // Yield cursor ownership to the priority layer without resetting its cursor style.
          trackCursorActiveRef.current = false
          return
        }
        if (!map.getLayer('heatmap-lines')) {
          clearOwnedCursor()
          return
        }
        const hitFeatures = map.queryRenderedFeatures(
          [
            [pt.x - 5, pt.y - 5],
            [pt.x + 5, pt.y + 5],
          ],
          { layers: ['heatmap-lines'] },
        )
        if (hasInspectableTrackFeature(hitFeatures)) {
          map.getCanvas().style.cursor = 'pointer'
          trackCursorActiveRef.current = true
        } else {
          clearOwnedCursor()
        }
      })
    }

    const onClick = (e: maplibregl.MapMouseEvent) => {
      const moved = didMoveSinceDownRef.current
      const downPt = pointerDownPointRef.current
      didMoveSinceDownRef.current = false
      pointerDownPointRef.current = null

      if (moved || !isClickWithinDragThreshold(downPt, { x: e.point.x, y: e.point.y }, 5)) {
        return
      }

      const existingPriority = getExistingPriorityLayers()
      if (existingPriority.length > 0 && map.queryRenderedFeatures(e.point, { layers: existingPriority }).length > 0) {
        return
      }

      if (!map.getLayer('heatmap-lines')) return

      const features = map.queryRenderedFeatures(
        [
          [e.point.x - 6, e.point.y - 6],
          [e.point.x + 6, e.point.y + 6],
        ],
        { layers: ['heatmap-lines'] },
      )
      const { ids, truncated } = extractUniqueHitActivityIds(features, 500)
      if (ids.length === 0) {
        closeTrackInspector()
        return
      }

      const reqId = ++trackInspectorReqIdRef.current
      setHighlightedActivityId(ids.length === 1 ? ids[0] : null)
      setTrackInspector({
        inspectionKey: reqId,
        anchorPoint: { x: e.point.x, y: e.point.y },
        activityIds: ids,
        truncated,
        items: [],
        total: 0,
        nextOffset: 0,
        hasMore: false,
        loading: true,
        loadingMore: false,
        error: null,
        initialHitCount: ids.length,
      })
      void loadTrackPreviewsPage(ids, 0, reqId)
    }

    map.on('mousedown', onMouseDown)
    map.on('touchstart', onTouchStart)
    map.on('dragstart', onMoveOrZoom)
    map.on('movestart', onMoveOrZoom)
    map.on('zoomstart', onMoveOrZoom)
    map.on('mousemove', onMouseMove)
    map.on('mouseout', onMouseOut)
    map.on('click', onClick)

    return () => {
      if (hoverRafId) cancelAnimationFrame(hoverRafId)
      map.off('mousedown', onMouseDown)
      map.off('touchstart', onTouchStart)
      map.off('dragstart', onMoveOrZoom)
      map.off('movestart', onMoveOrZoom)
      map.off('zoomstart', onMoveOrZoom)
      map.off('mousemove', onMouseMove)
      map.off('mouseout', onMouseOut)
      map.off('click', onClick)
      didMoveSinceDownRef.current = false
      pointerDownPointRef.current = null
      clearOwnedCursor()
    }
  }, [
    styleVersion,
    viewMode,
    plannerActive,
    addMarkerModeMapID,
    showIndoorAssign,
    newLocationPick,
    closeTrackInspector,
    loadTrackPreviewsPage,
  ])

  // ── Auto-close Track Inspector on mode/tool/data-filter changes ──────────
  useEffect(() => {
    if (viewMode !== 'tracks' || plannerActive || addMarkerModeMapID || showIndoorAssign || newLocationPick) {
      closeTrackInspector()
    }
  }, [viewMode, plannerActive, addMarkerModeMapID, showIndoorAssign, newLocationPick, closeTrackInspector])

  useEffect(() => {
    closeTrackInspector()
  }, [
    filters.sportTypes,
    filters.dateFrom,
    filters.dateTo,
    filters.tagFilters,
    filters.gearFilters,
    filters.countryCodes,
    filters.isElectric,
    filters.isCommute,
    teleportThresholdM,
    closeTrackInspector,
  ])

  // ── Terra Incognita Overlay Layer ────────────────────────────────────────
  // styleVersion in deps: after style changes, the overlay must be rebuilt because
  // setStyle() deletes all custom layers. This effect updates the ref and rebuilds
  // the layer. Note: the style.load handler reads terraIncognitaRef synchronously,
  // but may see a stale ref (not yet populated by this effect). styleVersion ensures
  // the layer is present by the next styleVersion trigger at the latest.
  useEffect(() => {
    const map = mapRef.current
    // styleVersion === 0: map not initialized yet — isStyleLoaded() would return false anyway.
    // After the first style.load (styleVersion >= 1), addSource/addLayer are safe even if
    // isStyleLoaded() still returns false because tile decoding is in progress.
    if (!map || styleVersion === 0) return
    terraIncognitaRef.current = terraIncognitaData ?? null
    removeTerraIncognitaLayers(map)
    if (viewMode === 'terra_incognita' && terraIncognitaData?.rings?.length) {
      addTerraIncognitaLayers(map, terraIncognitaData.rings)
    }
  }, [viewMode, terraIncognitaData, styleVersion])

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
          color: mk.color ?? mk.mapColor ?? '#F97316',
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
            color: mk.color ?? mk.mapColor ?? '#F97316',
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

      // el = MapLibre root (carries only the MapLibre transform, no own scale)
      const el = document.createElement('div')
      el.style.cssText = `width: 36px; cursor: pointer;`
      el.dataset.tagId = tag.id

      // inner = scalable child element (no MapLibre transform here)
      const inner = document.createElement('div')
      inner.style.cssText = `
        display: inline-flex;
        flex-direction: column;
        align-items: center;
        width: 36px;
        transform-origin: bottom center;
      `

      // Pin circle
      const circle = document.createElement('div')
      const hasZone = tag.zone != null
      circle.style.cssText = `
        width: 32px;
        height: 32px;
        border-radius: 50%;
        background: ${tag.color || '#6366F1'};
        border: ${hasZone ? '3px solid rgba(255,255,255,0.95)' : '2px solid rgba(255,255,255,0.9)'};
        box-shadow: ${hasZone ? `0 0 0 2px ${tag.color || '#6366F1'}, 0 2px 8px rgba(0,0,0,0.4)` : '0 2px 6px rgba(0,0,0,0.4)'};
        display: flex;
        align-items: center;
        justify-content: center;
        color: ${getTagTextColor(tag.color || '#6366F1')};
        font-size: 11px;
        font-weight: 700;
        flex-shrink: 0;
      `
      circle.textContent = tag.activity_count > 0 ? String(tag.activity_count) : tag.name.charAt(0).toUpperCase()

      // Pin tail
      const tail = document.createElement('div')
      tail.style.cssText = `
        width: 0;
        height: 0;
        border-left: 6px solid transparent;
        border-right: 6px solid transparent;
        border-top: 8px solid ${tag.color || '#6366F1'};
        flex-shrink: 0;
      `

      inner.appendChild(circle)
      inner.appendChild(tail)
      el.appendChild(inner)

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
        popup.setLngLat(coords).setHTML(`<span style="font-size:12px;font-weight:500">${name}</span>`).addTo(map)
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

  const handleFilterChange = useCallback((next: MapFilterState) => {
    setFilters(next)
    localStorage.setItem(
      'skadia-sport-colors',
      JSON.stringify({ ...next.colorConfig, heatmapColor: next.heatmapColor }),
    )
  }, [])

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

  // ── Summit layer ─────────────────────────────────────────────────────────
  useEffect(() => {
    const map = mapRef.current
    if (!map || styleVersion === 0) return
    const martinBase =
      (import.meta.env.VITE_MARTIN_URL as string | undefined) ?? `${window.location.origin}/api/v1/tiles`
    const summitTileUrl =
      `${martinBase}/summits/{z}/{x}/{y}?user_id=${encodeURIComponent(currentUserId)}` +
      (summitTileVersion ? `&v=${encodeURIComponent(summitTileVersion)}` : '')
    const summitsSourceKey = `${currentUserId}|${summitTileVersion ?? ''}`

    const addSummitsLayer = () => {
      // The tiles are per user: without a known user the source URL would be
      // identical for every user and a shared cache could serve one user's tiles
      // to another. The effect re-runs once the user is known.
      if (!currentUserId || summitTileVersionPending) return
      // Reload the source when the user or the tile version changed (render the visited flag correctly).
      if (map.getSource('summits-source') && lastSummitsSourceKey.current !== summitsSourceKey) {
        if (map.getLayer('summits-layer')) map.removeLayer('summits-layer')
        map.removeSource('summits-source')
      }
      if (!map.getSource('summits-source')) {
        map.addSource('summits-source', {
          type: 'vector',
          tiles: [summitTileUrl],
          minzoom: 0,
          maxzoom: 14,
        })
        lastSummitsSourceKey.current = summitsSourceKey
      }
      if (!map.getLayer('summits-layer')) {
        map.addLayer({
          id: 'summits-layer',
          type: 'symbol',
          source: 'summits-source',
          'source-layer': 'summits',
          minzoom: 10,
          layout: {
            'icon-image': [
              'case',
              ['==', ['get', 'kind'], 'pass'],
              ['case', ['get', 'visited'], 'pass-visited', 'pass-unvisited'],
              ['case', ['get', 'visited'], 'summit-visited', 'summit-unvisited'],
            ] as maplibregl.ExpressionSpecification,
            'icon-size': 0.8,
            'icon-allow-overlap': false,
            'text-field': ['get', 'name'] as maplibregl.ExpressionSpecification,
            'text-font': ['Noto Sans Regular'],
            'text-size': 11,
            'text-offset': [0, 1.2],
            'text-anchor': 'top',
            'text-optional': true,
          },
          paint: {
            'text-color': '#374151',
            'text-halo-color': 'white',
            'text-halo-width': 1,
          },
          filter: overlayState.summitsOnlyVisited ? ['==', ['get', 'visited'], true] : ['literal', true],
        })
      } else {
        map.setFilter(
          'summits-layer',
          overlayState.summitsOnlyVisited ? ['==', ['get', 'visited'], true] : ['literal', true],
        )
      }
      // Wave 3, Fix 5: bring route layers back to the top.
      enforceRouteLayersOnTop(map)
    }

    if (overlayState.showSummits) {
      const icons = [
        { name: 'summit-visited', src: SUMMIT_ICON_VISITED },
        { name: 'summit-unvisited', src: SUMMIT_ICON_UNVISITED },
        { name: 'pass-visited', src: PASS_ICON_VISITED },
        { name: 'pass-unvisited', src: PASS_ICON_UNVISITED },
      ]
      const missing = icons.filter(icon => !map.hasImage(icon.name))
      if (missing.length > 0) {
        let loaded = 0
        const onLoad = () => {
          if (++loaded === missing.length) addSummitsLayer()
        }
        for (const icon of missing) {
          const img = new Image(24, 24)
          img.onload = () => {
            if (!map.hasImage(icon.name)) map.addImage(icon.name, img)
            onLoad()
          }
          img.onerror = onLoad
          img.src = icon.src
        }
      } else {
        addSummitsLayer()
      }
    } else {
      if (map.getLayer('summits-layer')) map.removeLayer('summits-layer')
      if (map.getSource('summits-source')) map.removeSource('summits-source')
    }
  }, [
    overlayState.showSummits,
    overlayState.summitsOnlyVisited,
    styleVersion,
    currentUserId,
    summitTileVersion,
    summitTileVersionPending,
  ]) // eslint-disable-line react-hooks/exhaustive-deps

  // ── Water layer ──────────────────────────────────────────────────────────
  useEffect(() => {
    const map = mapRef.current
    if (!map || styleVersion === 0) return
    const martinBase =
      (import.meta.env.VITE_MARTIN_URL as string | undefined) ?? `${window.location.origin}/api/v1/tiles`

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
    const martinBase =
      (import.meta.env.VITE_MARTIN_URL as string | undefined) ?? `${window.location.origin}/api/v1/tiles`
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
    const martinBase =
      (import.meta.env.VITE_MARTIN_URL as string | undefined) ?? `${window.location.origin}/api/v1/tiles`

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

  const plannerAvailable = featureAvailable(planner.capabilities, 'routing')
  const badRouterAvailable = featureAvailable(planner.capabilities, 'badrouter')
  const routeSuggestionAvailable = featureAvailable(planner.capabilities, 'route_suggestion')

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

  return (
    <div className="fixed inset-0 z-40 flex flex-col" style={{ top: '3.5rem' }}>
      <div className="flex flex-row flex-1 min-h-0 relative overflow-hidden">
        {/* ── Planner panel (left, absolute overlay with tab) ────────────── */}
        {plannerAvailable && (
          <div
            className={`absolute left-0 top-0 bottom-0 z-10 w-72 flex flex-row-reverse transition-transform duration-200 ease-in-out ${plannerActive && plannerPanelOpen ? 'translate-x-0' : '-translate-x-[calc(100%-1.25rem)]'}`}
          >
            {/* Tab (right side of the panel, always visible while routing is available) */}
            <button
              onClick={() => {
                if (plannerActive) {
                  const next = !plannerPanelOpen
                  setPlannerPanelOpen(next)
                  try {
                    localStorage.setItem('skadia-planner-panel-visible', String(next))
                  } catch {
                    /* ignore */
                  }
                } else {
                  setPlannerActive(true)
                  setPlannerPanelOpen(true)
                  try {
                    localStorage.setItem('skadia-planner-panel-visible', 'true')
                  } catch {
                    /* ignore */
                  }
                }
              }}
              className="w-5 flex-shrink-0 flex flex-col items-center justify-center gap-1.5 bg-neutral-50 dark:bg-neutral-800 border-r border-neutral-200 dark:border-neutral-700 hover:bg-neutral-100 dark:hover:bg-neutral-700 cursor-pointer transition-colors overflow-hidden"
              title={plannerActive && plannerPanelOpen ? t('map.hideRoutePlanner') : t('map.showRoutePlanner')}
            >
              <svg
                className={`w-3 h-3 flex-shrink-0 transition-transform text-neutral-400 ${plannerActive && plannerPanelOpen ? 'rotate-180' : ''}`}
                viewBox="0 0 20 20"
                fill="currentColor"
              >
                <path
                  fillRule="evenodd"
                  d="M7.21 14.77a.75.75 0 01.02-1.06L11.168 10 7.23 6.29a.75.75 0 111.04-1.08l4.5 4.25a.75.75 0 010 1.08l-4.5 4.25a.75.75 0 01-1.06-.02z"
                  clipRule="evenodd"
                />
              </svg>
              <span
                className="text-[10px] text-neutral-300 select-none leading-none"
                style={{ writingMode: 'vertical-rl', transform: 'rotate(180deg)' }}
              >
                {plannerActive && plannerPanelOpen ? t('map.hideRoutePlanner') : t('map.showRoutePlanner')}
              </span>
            </button>
            {/* Panel content only while the planner is active. */}
            {plannerActive && (
              <div className="flex-1 border-r border-neutral-200 dark:border-neutral-800 bg-white dark:bg-neutral-900 overflow-y-auto">
                <RoutePlannerPanel
                  waypoints={planner.waypoints}
                  segments={planner.segments}
                  profileConfig={planner.profile.status === 'ready' ? planner.profile.config : null}
                  showHeatmap={viewMode === 'heatmap'}
                  routingEngine={planner.routingEngine}
                  brouterProfile={planner.brouterProfile}
                  badRouterAvailable={badRouterAvailable}
                  routeSuggestionAvailable={routeSuggestionAvailable}
                  onRoutingEngineChange={planner.setRoutingEngine}
                  onBrouterProfileChange={planner.setBrouterProfile}
                  totalDistanceM={planner.totals.distance_m}
                  totalElevationGain={planner.totals.elevation_gain}
                  totalElevationLoss={planner.totals.elevation_loss}
                  estimatedTimeMin={undefined}
                  onProfileChange={cfg => {
                    if (planner.profile.status === 'ready') void planner.profile.setAndRecalculate(cfg)
                  }}
                  onRemoveWaypoint={planner.removeWaypoint}
                  onReorderWaypoints={planner.reorderWaypoints}
                  onRecalculateAll={() => {
                    if (planner.profile.status === 'ready') void planner.profile.recalculate()
                  }}
                  onToggleSegmentMode={waypointId => {
                    const seg = planner.segments.find(s => s.from_waypoint === waypointId)
                    if (seg) planner.toggleOffroad({ from: seg.from_waypoint, to: seg.to_waypoint })
                  }}
                  onToggleHeatmap={enabled => {
                    const map = mapRef.current
                    if (!map) return
                    removeOverlayLayers(map)
                    removeTerraIncognitaLayers(map)
                    if (enabled) {
                      if (filtersRef.current.sportTypes === null || filtersRef.current.sportTypes.size > 0) {
                        addOverlayLayers(
                          map,
                          filtersRef.current,
                          'heatmap',
                          teleportRef.current,
                          samplingRef.current,
                          currentUserIdRef.current,
                          globalSportColorsRef.current,
                          highlightedActivityIdRef.current,
                        )
                      }
                      reconcileMapLayerOrder(map, applyOrderRef.current)
                      setViewMode('heatmap')
                    } else {
                      setViewMode('off')
                    }
                  }}
                  onClearRoute={planner.clear}
                  onSave={() => {
                    if (planner.editingRouteId) {
                      // Loaded route: always silent-PATCH, never open dialog (would create duplicate).
                      // If profileConfig isn't ready, saveRoute() shows an error toast itself.
                      if (planner.profile.status === 'ready') {
                        planner.profile.saveRoute()
                      }
                    } else {
                      setShowSaveDialog(true)
                    }
                  }}
                  onSuggest={() => {
                    if (routeSuggestionAvailable) setShowSuggestionDialog(true)
                  }}
                  onClose={handlePlannerClose}
                  calculationError={planner.calculationError}
                  onClearError={planner.clearError}
                  editingRouteId={planner.editingRouteId}
                  editingRouteVersion={planner.editingRouteVersion}
                  isSaving={planner.profile.status === 'ready' && planner.profile.isSaving}
                  lazyFillPendingSave={planner.lazyFillPendingSave}
                />
              </div>
            )}
          </div>
        )}

        {/* ── Middle column: map + bottom bar ────────────────────────────── */}
        <div
          className="flex flex-col flex-1 min-h-0 min-w-0"
          style={{
            paddingLeft: plannerAvailable ? (plannerActive && plannerPanelOpen ? '18rem' : '1.25rem') : '0',
            paddingRight: filterPanelVisible ? '16rem' : '1.25rem',
          }}
        >
          {/* ── Map area ───────────────────────────────────────────────────── */}
          <div ref={mapRelativeRef} className="relative flex-1 min-h-0 overflow-hidden">
            <RoutePlannerMap
              ref={routePlannerMapRef}
              className="w-full h-full"
              initialStyle={initialMapStyle}
              initialCenter={savedViewport ? savedViewport.center : [10.45, 51.16]}
              initialZoom={savedViewport ? savedViewport.zoom : 6}
              onMapReady={map => {
                mapRef.current = map
              }}
              onMapDispose={() => {
                mapRef.current = null
              }}
              onStyleLoad={handleMapStyleLoad}
              onTilesLoadingChange={setIsMapTilesLoading}
              fullRouteCoords={plannerCombinedCoords}
              getViewportSnapshot={getViewportSnapshot}
            />

            {/* Scale legend: appears on hover OR click on a scale badge
            (scaleEffective = scalePin ?? scaleHover). Explains the 6 rainbow
            colors of the map overlay; badge dots use the 3-color DAV
            convention (see ScaleBadge.tsx). */}
            <ScaleLegend
              kind={planner.scaleEffective}
              hasUnknownVf={(planner.routeStats?.vf_unknown_ranges?.length ?? 0) > 0}
            />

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
                          baseStyle === layer.key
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
                              baseStyle === layer.key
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

            {/* ── View mode + badges — bottom center ────────────────────────── */}
            <div className="absolute bottom-4 left-1/2 -translate-x-1/2 z-10 flex flex-col items-center gap-1.5">
              {/* Loading indicator */}
              {(isMapTilesLoading || (viewMode === 'terra_incognita' && terraIncognitaFetching)) && (
                <div className="flex items-center justify-center gap-2 px-3 py-1.5 rounded-lg bg-white/90 dark:bg-neutral-800/90 backdrop-blur-sm border border-neutral-300 dark:border-neutral-600 shadow-md pointer-events-none">
                  <div className="w-3 h-3 rounded-full border-2 border-neutral-300 dark:border-neutral-600 border-t-orange-500 animate-spin flex-shrink-0" />
                  <span className="text-xs font-medium text-neutral-700 dark:text-neutral-200 whitespace-nowrap">
                    {viewMode === 'tracks' && t('map.loading.tracks')}
                    {viewMode === 'heatmap' && t('map.loading.heatmap')}
                    {viewMode === 'terra_incognita' && t('map.loading.terraIncognita')}
                    <span className="inline-flex gap-px ml-0.5">
                      <span className="animate-[bounce_1.2s_ease-in-out_0s_infinite]">.</span>
                      <span className="animate-[bounce_1.2s_ease-in-out_0.2s_infinite]">.</span>
                      <span className="animate-[bounce_1.2s_ease-in-out_0.4s_infinite]">.</span>
                    </span>
                  </span>
                </div>
              )}

              {/* Terra Incognita area badge */}
              {viewMode === 'terra_incognita' &&
                terraIncognitaData &&
                !isMapTilesLoading &&
                !terraIncognitaFetching && (
                  <div className="flex justify-center px-3 py-1.5 rounded-lg bg-white/90 dark:bg-neutral-800/90 backdrop-blur-sm border border-neutral-300 dark:border-neutral-600 shadow-md">
                    <span className="text-xs font-medium text-neutral-700 dark:text-neutral-200 whitespace-nowrap">
                      {t('map.terraIncognitaDiscovered', { area: terraIncognitaData.area_km2.toFixed(1) })}
                    </span>
                  </div>
                )}

              {/* View mode group */}
              <div
                ref={viewModeGroupRef}
                className="flex rounded-lg overflow-hidden border border-neutral-300 dark:border-neutral-600 bg-white/90 dark:bg-neutral-800/90 backdrop-blur-sm shadow-md"
              >
                <button
                  onClick={() => {
                    const map = mapRef.current
                    if (map) {
                      removeOverlayLayers(map)
                      removeTerraIncognitaLayers(map)
                    }
                    setViewMode('off')
                  }}
                  className={`px-2.5 py-1 text-xs font-medium transition-colors cursor-pointer ${
                    viewMode === 'off'
                      ? 'bg-neutral-500 text-white'
                      : 'text-neutral-600 dark:text-neutral-300 hover:bg-neutral-100 dark:hover:bg-neutral-700'
                  }`}
                >
                  {t('map.viewModes.off')}
                </button>
                <button
                  onClick={() => {
                    if (viewMode === 'tracks') return
                    const map = mapRef.current
                    if (map) {
                      removeOverlayLayers(map)
                      removeTerraIncognitaLayers(map)
                      if (filtersRef.current.sportTypes === null || filtersRef.current.sportTypes.size > 0) {
                        addOverlayLayers(
                          map,
                          filtersRef.current,
                          'tracks',
                          teleportRef.current,
                          samplingRef.current,
                          currentUserIdRef.current,
                          globalSportColorsRef.current,
                          highlightedActivityIdRef.current,
                        )
                      }
                      reconcileMapLayerOrder(map, applyOrderRef.current)
                    }
                    setViewMode('tracks')
                  }}
                  className={`px-2.5 py-1 text-xs font-medium transition-colors cursor-pointer ${
                    viewMode === 'tracks'
                      ? 'bg-accent-DEFAULT text-white'
                      : 'text-neutral-600 dark:text-neutral-300 hover:bg-neutral-100 dark:hover:bg-neutral-700'
                  }`}
                >
                  {t('map.viewModes.tracks')}
                </button>
                <button
                  onClick={() => {
                    const map = mapRef.current
                    if (map) {
                      removeOverlayLayers(map)
                      removeTerraIncognitaLayers(map)
                      if (filtersRef.current.sportTypes === null || filtersRef.current.sportTypes.size > 0) {
                        addOverlayLayers(
                          map,
                          filtersRef.current,
                          'heatmap',
                          teleportRef.current,
                          samplingRef.current,
                          currentUserIdRef.current,
                          globalSportColorsRef.current,
                          highlightedActivityIdRef.current,
                        )
                      }
                      reconcileMapLayerOrder(map, applyOrderRef.current)
                    }
                    setViewMode('heatmap')
                  }}
                  className={`px-2.5 py-1 text-xs font-medium transition-colors cursor-pointer ${
                    viewMode === 'heatmap'
                      ? 'bg-accent-DEFAULT text-white'
                      : 'text-neutral-600 dark:text-neutral-300 hover:bg-neutral-100 dark:hover:bg-neutral-700'
                  }`}
                >
                  {t('map.viewModes.heatmap')}
                </button>
                <button
                  onClick={() => {
                    const map = mapRef.current
                    if (map) {
                      removeOverlayLayers(map)
                      removeTerraIncognitaLayers(map)
                      const rings = terraIncognitaRef.current?.rings ?? []
                      if (rings.length) addTerraIncognitaLayers(map, rings)
                    }
                    setViewMode('terra_incognita')
                  }}
                  className={`px-2.5 py-1 text-xs font-medium transition-colors cursor-pointer ${
                    viewMode === 'terra_incognita'
                      ? 'bg-accent-DEFAULT text-white'
                      : 'text-neutral-600 dark:text-neutral-300 hover:bg-neutral-100 dark:hover:bg-neutral-700'
                  }`}
                >
                  {t('map.viewModes.terraIncognitaShort')}
                </button>
              </div>
            </div>

            {/* Geocoding search — centered, drops below buttons on narrow widths */}
            <div
              ref={searchRef}
              className={`absolute ${topOverlap ? 'top-12' : 'top-3'} left-1/2 -translate-x-1/2 z-[9]`}
            >
              <GeoSearch mapRef={mapRef} embedded />
            </div>

            {/* Toggle buttons — top-right, above search (z-10 > z-[9]) */}
            <div ref={topButtonsRef} className="absolute top-3 right-4 z-10 flex gap-1.5 flex-wrap justify-end">
              {/* Route Planner toggle button */}
              <button
                onClick={() => {
                  if (!plannerAvailable) {
                    addToast({
                      type: 'info',
                      title: t('map.plannerUnavailableTitle'),
                      message: t('map.plannerUnavailableMessage'),
                    })
                    return
                  }
                  if (plannerActive) {
                    const next = !plannerPanelOpen
                    setPlannerPanelOpen(next)
                    try {
                      localStorage.setItem('skadia-planner-panel-visible', String(next))
                    } catch {
                      /* ignore */
                    }
                  } else {
                    setPlannerActive(true)
                    setPlannerPanelOpen(true)
                    try {
                      localStorage.setItem('skadia-planner-panel-visible', 'true')
                    } catch {
                      /* ignore */
                    }
                  }
                }}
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
              <button
                onClick={() => setShowIndoorAssign(!showIndoorAssign)}
                className={`px-3 py-1.5 text-xs font-medium rounded-lg border shadow-md backdrop-blur-sm transition-colors cursor-pointer ${
                  showIndoorAssign
                    ? 'bg-accent-DEFAULT text-white border-accent-DEFAULT'
                    : 'bg-white/90 dark:bg-neutral-800/90 text-neutral-600 dark:text-neutral-300 border-neutral-300 dark:border-neutral-600 hover:bg-neutral-100 dark:hover:bg-neutral-700'
                }`}
              >
                {t('map.assignment')}
              </button>
              <button
                onClick={() => setShowSegments(!showSegments)}
                className={`px-3 py-1.5 text-xs font-medium rounded-lg border shadow-md backdrop-blur-sm transition-colors cursor-pointer ${
                  showSegments
                    ? 'bg-accent-DEFAULT text-white border-accent-DEFAULT'
                    : 'bg-white/90 dark:bg-neutral-800/90 text-neutral-600 dark:text-neutral-300 border-neutral-300 dark:border-neutral-600 hover:bg-neutral-100 dark:hover:bg-neutral-700'
                }`}
              >
                {t('map.segments')}
              </button>
              <button
                onClick={() => setShowPhotos(!showPhotos)}
                className={`px-3 py-1.5 text-xs font-medium rounded-lg border shadow-md backdrop-blur-sm transition-colors cursor-pointer ${
                  showPhotos
                    ? 'bg-accent-DEFAULT text-white border-accent-DEFAULT'
                    : 'bg-white/90 dark:bg-neutral-800/90 text-neutral-600 dark:text-neutral-300 border-neutral-300 dark:border-neutral-600 hover:bg-neutral-100 dark:hover:bg-neutral-700'
                }`}
              >
                {t('map.images')}
              </button>
              <button
                onClick={() => setShowCustomMaps(!showCustomMaps)}
                className={`px-3 py-1.5 text-xs font-medium rounded-lg border shadow-md backdrop-blur-sm transition-colors cursor-pointer ${
                  showCustomMaps
                    ? 'bg-accent-DEFAULT text-white border-accent-DEFAULT'
                    : 'bg-white/90 dark:bg-neutral-800/90 text-neutral-600 dark:text-neutral-300 border-neutral-300 dark:border-neutral-600 hover:bg-neutral-100 dark:hover:bg-neutral-700'
                }`}
              >
                {t('map.customMaps.title')}
              </button>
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

            {/* Route Suggestion Dialog */}
            {showSuggestionDialog &&
              routeSuggestionAvailable &&
              (() => {
                const map = mapRef.current
                const center = map ? map.getCenter() : { lat: 47.5, lng: 11.0 }
                const firstWaypoint = planner.waypoints[0]
                // Prefer user-placed start waypoint over map center. latlng is [lat, lng],
                // but the API / dialog expect [lng, lat].
                const start: [number, number] = firstWaypoint
                  ? [firstWaypoint.latlng[1], firstWaypoint.latlng[0]]
                  : [center.lng, center.lat]
                const startLabel = firstWaypoint
                  ? (firstWaypoint.poi_name ??
                    `${firstWaypoint.latlng[0].toFixed(4)}, ${firstWaypoint.latlng[1].toFixed(4)}`)
                  : undefined
                return (
                  <RouteSuggestionDialog
                    start={start}
                    startLabel={startLabel}
                    onClose={() => setShowSuggestionDialog(false)}
                    onResult={response => {
                      if (response.suggestions.length === 0) {
                        addToast({
                          type: 'info',
                          title: t('map.noRouteFoundTitle'),
                          message: t('map.noRouteFoundMessage'),
                          duration: 4000,
                        })
                        return
                      }
                      setRouteSuggestions(response.suggestions)
                      setSuggestionPartialSearch(response.partial_search)
                      setShowSuggestionDialog(false)
                    }}
                  />
                )
              })()}

            {/* Route Comparison Panel — multi-route overlay */}
            {routeSuggestions && (
              <RouteComparisonPanel
                suggestions={routeSuggestions}
                partialSearch={suggestionPartialSearch}
                hoveredIndex={hoveredSuggestion}
                onHover={setHoveredSuggestion}
                onSelect={index => {
                  planner.loadSuggestion(routeSuggestions[index])
                  setRouteSuggestions(null)
                }}
                onCancel={() => setRouteSuggestions(null)}
                onHoverDescriptor={key => {
                  if (key == null) {
                    highlight.setHover(null)
                    return
                  }
                  if (!isInteractiveDescriptorKey(key)) return // unknown key — no-op (defensive)
                  highlight.setHover({ kind: 'descriptor', descriptorKey: key })
                }}
                onClickDescriptor={key => {
                  if (!isInteractiveDescriptorKey(key)) return
                  highlight.handleClick({ kind: 'descriptor', descriptorKey: key })
                }}
              />
            )}

            {/* Route Save Dialog */}
            {showSaveDialog && (
              <RouteSaveDialog
                waypoints={planner.waypoints}
                segments={planner.segments}
                currentProfile={planner.profile.status === 'ready' ? planner.profile.name : 'hiking'}
                currentSportType={planner.sportType}
                currentSubType={planner.subType}
                currentIsElectric={planner.isElectric}
                currentIsIndoor={planner.isIndoor}
                currentIsVirtual={planner.isVirtual}
                currentIsCommute={planner.isCommute}
                editingRouteId={planner.editingRouteId}
                onClose={() => setShowSaveDialog(false)}
                onSaved={saved => {
                  planner.loadRoute(saved)
                  setShowSaveDialog(false)
                }}
              />
            )}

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
                      value={selectedLocationTag.color}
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

            {trackInspector && (
              <TrackInspectorPopover
                anchorPoint={trackInspector.anchorPoint}
                inspectionKey={trackInspector.inspectionKey}
                containerRef={mapRelativeRef}
                items={trackInspector.items}
                total={trackInspector.total}
                hasMore={trackInspector.hasMore}
                initialHitCount={trackInspector.initialHitCount}
                truncated={trackInspector.truncated}
                loading={trackInspector.loading}
                loadingMore={trackInspector.loadingMore}
                error={trackInspector.error}
                suspendKeyboard={Boolean(
                  selectedPhoto ||
                    selectedLocationTag ||
                    tagLightboxPhoto ||
                    tagMergeDialog ||
                    showSuggestionDialog ||
                    showSaveDialog ||
                    isDropMode,
                )}
                getSportColor={getSportColor}
                onActiveActivityChange={setHighlightedActivityId}
                onZoomToTrack={handleZoomToTrack}
                onLoadMore={handleTrackInspectorLoadMore}
                onRetry={handleTrackInspectorRetry}
                onClose={closeTrackInspector}
              />
            )}
          </div>
          {/* End: map area (relative flex-1 min-h-0) */}

          {/* ── Bottom bar: elevation profile (docked, collapsible) ────────── */}
          {plannerActive && planner.elevationProfile && planner.elevationProfile.length > 0 && (
            <div className="flex-shrink-0 border-t border-neutral-200 dark:border-neutral-800 bg-white dark:bg-neutral-900">
              {/* Toggle tab */}
              <button
                onClick={() => setBottomBarCollapsed(c => !c)}
                className="w-full flex items-center justify-center gap-2 px-4 py-1 bg-neutral-50 dark:bg-neutral-800 border-b border-neutral-100 dark:border-neutral-700 hover:bg-neutral-100 dark:hover:bg-neutral-700 cursor-pointer transition-colors"
                aria-label={bottomBarCollapsed ? t('map.showElevationProfile') : t('map.hideElevationProfile')}
              >
                <svg
                  className={`w-3 h-3 transition-transform text-neutral-400 ${bottomBarCollapsed ? 'rotate-180' : ''}`}
                  viewBox="0 0 20 20"
                  fill="currentColor"
                >
                  <path
                    fillRule="evenodd"
                    d="M5.23 7.21a.75.75 0 011.06.02L10 11.168l3.71-3.938a.75.75 0 111.08 1.04l-4.25 4.5a.75.75 0 01-1.08 0l-4.25-4.5a.75.75 0 01.02-1.06z"
                    clipRule="evenodd"
                  />
                </svg>
                <span className="text-[10px] text-neutral-400">
                  {bottomBarCollapsed ? t('map.showElevationProfile') : t('map.hideElevationProfile')}
                </span>
              </button>
              {!bottomBarCollapsed && (
                <div className="px-3 py-2">
                  <RouteProfileChart
                    profile={planner.elevationProfile}
                    totalDistanceM={planner.totals.distance_m}
                    segments={planner.segments}
                    height={140}
                    routeStats={planner.routeStats}
                    scalePin={planner.scalePin}
                    onTogglePin={planner.togglePin}
                    onScaleHover={planner.setScaleHover}
                    onSummitHover={setSummitHovered}
                    onHoverFraction={handleProfileHover}
                    onBrushZoom={handleProfileBrushZoom}
                    onBrushReset={handleProfileBrushReset}
                    summitPinned={summitPinned}
                    onToggleSummitPin={toggleSummitPin}
                    isCalculating={planner.isCalculating}
                  />
                  <RouteSurfacesBar
                    segments={planner.segments}
                    onHighlight={highlight.setHover}
                    pinnedType={
                      highlight.sticky?.kind === 'highway' || highlight.sticky?.kind === 'surface'
                        ? highlight.sticky
                        : null
                    }
                    onPin={highlight.handleClick}
                  />
                </div>
              )}
            </div>
          )}
        </div>
        {/* End: middle column (flex flex-col flex-1 min-h-0 min-w-0) */}

        {/* ── Filter panel (right, absolute overlay, no layout impact) ───── */}
        {/* Overlay approach: map container never changes width → no WebGL flicker */}
        <div
          className={`absolute right-0 top-0 bottom-0 z-10 w-64 flex transition-transform duration-200 ease-in-out ${filterPanelVisible ? 'translate-x-0' : 'translate-x-[calc(100%-1.25rem)]'}`}
        >
          {/* Collapse toggle tab */}
          <button
            onClick={() => {
              const next = !filterPanelVisible
              setFilterPanelVisible(next)
              try {
                localStorage.setItem('skadia-filter-panel-visible', String(next))
              } catch {
                /* ignore */
              }
            }}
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
              onSegmentFiltersChange={handleSegmentFiltersChange}
              segmentColors={segmentColors}
              onSegmentColorsChange={handleSegmentColorsChange}
            />
          </div>
        </div>
      </div>
      {/* End: row wrapper (flex flex-row flex-1 min-h-0) */}
    </div>
  )
}

const TRACK_INSPECTOR_PRIORITY_LAYERS = [
  'custom-markers-circles',
  'segments-lines',
  'segments-overlay-favorites',
  'segments-overlay-trails',
  'segments-wintersport',
  'segments-wassersport',
  'segments-overlay-lines',
  'segments-overlay-dots',
  'segments-overlay-checkpoint-lines',
  'segments-overlay-checkpoint-points',
  'suggestion-layer-0',
  'suggestion-layer-1',
  'suggestion-layer-2',
] as const

const TRACKS_LAYER_IDS = [
  'heatmap-tracks-glow',
  'heatmap-lines',
  'heatmap-track-highlight-halo',
  'heatmap-track-highlight-line',
] as const

const INTERACTIVE_OVERLAY_LAYERS_ABOVE_TRACKS = [
  'segments-lines',
  'segment-direction-arrows',
  'segments-overlay-favorites',
  'segments-overlay-lines',
  'segments-overlay-checkpoint-lines',
  'segments-overlay-checkpoint-areas',
  'segments-overlay-checkpoint-area-outlines',
  'segments-overlay-checkpoint-points',
  'segments-overlay-checkpoint-labels',
  'segments-overlay-trails',
  'segments-wintersport',
  'segments-wassersport',
  'segments-overlay-dots',
  'custom-markers-circles',
  'custom-markers-labels',
  'suggestion-layer-0',
  'suggestion-layer-1',
  'suggestion-layer-2',
] as const

function reconcileMapLayerOrder(
  map: maplibregl.Map,
  applyOrder: (map: maplibregl.Map, belowAnchorId?: string) => void,
) {
  applyOrder(map, findFirstVectorOverlayLayer(map))
  for (const id of INTERACTIVE_OVERLAY_LAYERS_ABOVE_TRACKS) {
    if (map.getLayer(id)) {
      try {
        map.moveLayer(id)
      } catch {
        // tolerate concurrent layer removal
      }
    }
  }
  enforceRouteLayersOnTop(map)
}

function computeTracksOpacity(opacityPercent: number, dimmed: boolean): { lineOpacity: number; glowOpacity: number } {
  const baseOpacity = Math.pow(opacityPercentToFloat(opacityPercent), 2)
  const lineOpacity =
    dimmed && baseOpacity > 0
      ? baseOpacity <= 0.08
        ? baseOpacity * 0.22
        : Math.max(0.08, baseOpacity * 0.22)
      : baseOpacity
  return {
    lineOpacity,
    glowOpacity: lineOpacity * 0.35,
  }
}

function removeOverlayLayers(map: maplibregl.Map) {
  for (const id of TRACKS_LAYER_IDS) {
    if (map.getLayer(id)) map.removeLayer(id)
  }
  removeHeatmapLayers(map)
}

function addOverlayLayers(
  map: maplibregl.Map,
  filters: MapFilterState,
  viewMode: ViewMode,
  teleportThresholdM: number,
  samplingIntervalM?: number,
  userId?: string,
  globalSportColors: Record<string, string> = {},
  highlightedActivityId: string | null = null,
) {
  // Fully remove and rebuild layers and source.
  // removeOverlayLayers() ensures no "Source already exists" error occurs.
  removeOverlayLayers(map)

  const tileUrl = buildTileUrl('heatmap_lines', filters, teleportThresholdM, samplingIntervalM, userId)

  if (viewMode === 'tracks') {
    map.addSource(HEATMAP_SOURCE_ID, {
      type: 'vector',
      tiles: [tileUrl],
      minzoom: 0,
      maxzoom: 14,
    })

    const lineColor = buildMapLineColor(filters.colorConfig, globalSportColors)
    const { lineOpacity, glowOpacity } = computeTracksOpacity(filters.opacity, Boolean(highlightedActivityId))
    const highlightFilter: maplibregl.FilterSpecification = ['==', ['get', 'activity_id'], highlightedActivityId ?? '']

    // Subtle glow layer below the actual tracks
    map.addLayer({
      id: 'heatmap-tracks-glow',
      type: 'line',
      source: HEATMAP_SOURCE_ID,
      'source-layer': 'heatmap_lines',
      paint: {
        'line-color': '#F97316',
        'line-width': 5,
        'line-opacity': glowOpacity,
        'line-blur': 2,
      },
    })

    // Actual track lines with user-defined color
    map.addLayer({
      id: 'heatmap-lines',
      type: 'line',
      source: HEATMAP_SOURCE_ID,
      'source-layer': 'heatmap_lines',
      paint: {
        'line-color': lineColor,
        'line-width': 2,
        'line-opacity': lineOpacity,
      },
    })

    // Crisp white halo underneath the highlighted track
    map.addLayer({
      id: 'heatmap-track-highlight-halo',
      type: 'line',
      source: HEATMAP_SOURCE_ID,
      'source-layer': 'heatmap_lines',
      filter: highlightFilter,
      layout: {
        'line-cap': 'round',
        'line-join': 'round',
      },
      paint: {
        'line-color': '#FFFFFF',
        'line-width': 8,
        'line-blur': 2,
        'line-opacity': 0.9,
      },
    })

    // Full-opacity highlighted track line above all other tracks
    map.addLayer({
      id: 'heatmap-track-highlight-line',
      type: 'line',
      source: HEATMAP_SOURCE_ID,
      'source-layer': 'heatmap_lines',
      filter: highlightFilter,
      layout: {
        'line-cap': 'round',
        'line-join': 'round',
      },
      paint: {
        'line-color': lineColor,
        'line-width': 4,
        'line-opacity': 1,
      },
    })
  } else {
    // Heatmap: 5 stacked glow layers — alpha compositing creates natural
    // brightness differences: heavily used routes glow brighter/warmer.
    addHeatmapGlowLayers(
      map,
      tileUrl,
      filters.heatmapColor,
      undefined,
      Math.pow(opacityPercentToFloat(filters.opacity), 2),
    )
  }
}
