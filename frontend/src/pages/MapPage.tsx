import { Activity, type ReactNode, useLayoutEffect, useRef, useState, useCallback, useEffect, useMemo } from 'react'
import { flushSync } from 'react-dom'
import { useNavigate } from 'react-router-dom'
import { authSession, useAuthSessionRevision } from '@/lib/authSession'
import {
  consumeGpxPlannerHandoff,
  hasGpxPlannerHandoff,
  peekGpxPlannerHandoff,
  stageGpxReturnSelection,
} from '@/lib/gpx/handoff'
import { useModal } from '@/lib/modal'
import { useToast } from '@/lib/toast'
import type { PlannedRoute } from '@/api/routes'
import { RulerTool } from './map/ruler/RulerTool'
import { useRulerEditor } from './map/ruler/useRulerEditor'
import { MapBottomReadout } from './map/MapBottomReadout'
import { useMouseCoordinatesPreference } from './map/useMouseCoordinatesPreference'
import { LocationMenu, useLocationMenu } from './map/LocationMenu'
import { useAccountMapViewport } from '@/hooks/useAccountMapViewport'
import { useCurrentUserId, ANONYMOUS_USER_ID } from '@/providers/UserProvider'
import { Spinner } from '@/components/ui/Spinner'
import { useTranslation } from 'react-i18next'
import { useQuery } from '@tanstack/react-query'
import type { MeData } from '@/api/auth'
import { apiClient } from '@/api/client'
import type * as maplibregl from '@/lib/maplibre'
import { createViewportWriter, INITIAL_MAP_CENTER, INITIAL_MAP_ZOOM } from '@/lib/mapViewport'
import MapFilters from '@/components/MapFilters'
import CustomMapsPanel from '@/components/CustomMapsPanel'
import IndoorAssignPanel from '@/components/IndoorAssignPanel'
import { RoutePlannerMap } from '@/components/route-planner/RoutePlannerMap'
import { UndoRedoButtons } from '@/components/shared/UndoRedoButtons'
import ScaleLegend from '@/components/route-planner/ScaleLegend'
import { SegmentsOverlay } from '@/components/map/SegmentsOverlay'
import { registerSummitMarkerImages } from '@/lib/summitMarkers'
import GeoSearch from '@/components/map/GeoSearch'
import { applySportColorPatch, type SportColorPatch } from '@/lib/sportColors'
import { useGlobalSportSettings } from '@/lib/globalSportSettings'
import { TrackInspectorPopover } from '@/components/map/TrackInspectorPopover'
import { useMapViewport, useMapStyle } from './map/useMapViewport'
import { useMapFilters } from './map/useMapFilters'
import { useMapLayout } from './map/useMapLayout'
import { GpxInput } from '@/components/GpxPreview'
import { otherDialogOpen, useGpxPreview } from '@/hooks/useGpxPreview'
import { useTourSearch, type SearchStart } from './map/tourSearch/useTourSearch'
import { TourSearch } from './map/tourSearch/TourSearch'
import { MapComparison } from './map/compare/MapComparison'
import { SummitCollectionCover } from './map/SummitCollectionCover'
import { cameraOf, type Camera } from './map/compare/comparison'
import { FileUp, Ruler, Columns2, MapPinSearch } from 'lucide-react'
import { MapToolPicker } from './map/MapToolPicker'
import { GpxMapPanel } from './map/GpxMapPanel'
import { useGpxMap, useGpxLayout } from './map/useGpxMap'
import { useMapPlanner } from './map/useMapPlanner'
import { useLayerPanel, useRestoreLayerOrder } from './map/useLayerPanel'
import { useActivityLayers } from './map/useActivityLayers'
import { useCustomMapMarkers } from './map/useCustomMapMarkers'
import { usePhotoMarkers, PhotoLightbox } from './map/MapPhotos'
import { useLocationTags } from './map/useLocationTags'
import { useTrackInspector } from './map/useTrackInspector'
import { AvalancheReportCard } from './map/AvalancheReportCard'
import { RouteClosureStrip } from './map/RouteClosureStrip'
import { TrailClosureCard } from './map/TrailClosureCard'
import { useAvalancheReports } from './map/useAvalancheReports'
import { useTrailClosures } from './map/useTrailClosures'
import { useSegmentLayer } from './map/useSegmentLayer'
import { useGeographicOverlays } from './map/useGeographicOverlays'
import { PlannerSidebar, PlannerDialogs, PlannerProfile } from './map/PlannerPanels'
import { MapLayerPicker } from './map/MapLayerPicker'
import { OverlayTimes } from './map/OverlayTimes'
import { SharedMapCover } from './map/SharedMapCover'
import { useMapNotice } from './map/useMapNotice'
import { focusView, ViewModeMenu, ViewModePicker, type MapView } from './map/ViewModePicker'
import { LocationDialogs } from './map/LocationDialogs'
import { LocationTagPopup } from './map/LocationTagPopup'

import 'maplibre-gl/dist/maplibre-gl.css'

export type { MapFilterState, MapOverlayState } from '@/lib/mapFilterState'
export type { MapSportColorConfig as SportColorConfig } from '@/lib/mapSportColors'

export type { SportOption } from '@/lib/sportOptions'
export { getAllSportKeys } from '@/lib/sportOptions'

export default function MapPage() {
  const userId = useCurrentUserId()
  const revision = useAuthSessionRevision()
  const ready = useAccountMapViewport(userId === ANONYMOUS_USER_ID ? undefined : userId)
  return ready ? <LoadedMapPage key={[revision, userId].join('/')} /> : <Spinner className="mx-auto mt-8 h-8 w-8" />
}

interface Cover {
  view: 'maps' | 'periods' | 'summits' | 'shared'
  camera: Camera
}

// The temporary views keep the original map owner and return camera.
// A cover hides the map entirely. Area search only pauses editors.
function useMapTools(mapInstance: maplibregl.Map | null, userId: string, measuring: boolean, previewing: boolean) {
  const [cover, setCover] = useState<Cover | null>(null)
  const [returnCamera, setReturnCamera] = useState<(Camera & { padding?: maplibregl.PaddingOptions }) | null>(null)
  const closeCover = useCallback(() => setCover(null), [])
  useEffect(() => {
    if (!cover) return
    const hide = () => flushSync(closeCover)
    window.addEventListener('pagehide', hide)
    return () => window.removeEventListener('pagehide', hide)
  }, [cover, closeCover])
  const [styleVersion, setStyleVersion] = useState(0)
  const { data: me } = useQuery({ queryKey: ['me'], queryFn: () => apiClient<MeData>('/me'), staleTime: Infinity })
  const currentUserId = me?.user_id ?? ''
  const search = useTourSearch(
    mapInstance,
    !!styleVersion && userId !== ANONYMOUS_USER_ID && currentUserId === userId,
    map => {
      setReturnCamera({ ...cameraOf(map), padding: map.getPadding() })
      setStyleVersion(0)
    },
  )
  const searching = search.active
  const fullCanvas = measuring || searching
  const pauseTags = previewing || !!cover || searching
  const paused = measuring || pauseTags
  return {
    cover,
    setCover,
    closeCover,
    returnCamera,
    setReturnCamera,
    styleVersion,
    setStyleVersion,
    currentUserId,
    search,
    searching,
    fullCanvas,
    paused,
    pauseTags,
  }
}

function LoadedMapPage() {
  const { t } = useTranslation()
  const userId = useCurrentUserId()
  const { modals, prompts } = useModal()
  const [mapInstance, setMapInstance] = useState<maplibregl.Map | null>(null)
  const mapRef = useRef<maplibregl.Map | null>(null)
  // Cleanup of the shared summit marker images (missing-image resolver).
  const summitImagesCleanupRef = useRef<(() => void) | null>(null)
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
  const modalOpen = modals.length > 0 || prompts.length > 0
  const ruler = useRulerEditor(userId, modalOpen)
  const measuring = ruler.active
  const gpx = useGpxPreview(canStartMapTool)
  const {
    cover,
    setCover,
    closeCover,
    returnCamera,
    setReturnCamera,
    styleVersion,
    setStyleVersion,
    currentUserId,
    search,
    searching,
    fullCanvas,
    paused,
    pauseTags,
  } = useMapTools(mapInstance, userId, measuring, gpx.open)
  const route = useMapPlanner(mapRef, styleVersion, catalog, paused, gpx.selection?.selected)
  const draggingInsidePage = useRef(false)
  const mouseCoordinates = useMouseCoordinatesPreference()
  const {
    mapScaleRef,
    mouseCoordinatesRef,
    difficultyLegendRef,
    readoutLeftPx,
    showMapScale,
    showMouseCoordinates,
    difficultyLegendOffsetPx,
    mapRelativeRef,
    topButtonsRef,
    toolsCollapsed,
    toolRowRef,
    baseStylesFullRowRef,
    collapsedRowRef,
    viewModeGroupRef,
    topAreaRef,
    searchRef,
    searchTopPx,
    searchShiftPx,
    panelsTopPx,
    searchFits,
    topButtonsFit,
    baseStylesCollapsed,
    viewModesCollapsed,
  } = useMapLayout({
    suspended: !!cover,
    mouseCoordinatesEnabled: mouseCoordinates.enabled,
    hasDifficultyLegend: !paused && !!route.scale,
  })

  const { customColors: globalSportColors, getSportColor } = useGlobalSportSettings()
  const [previewColors, setPreviewColors] = useState<SportColorPatch['colors'] | null>(null)
  const trackColors = useMemo(
    () => (previewColors ? applySportColorPatch(globalSportColors, { colors: previewColors }) : globalSportColors),
    [globalSportColors, previewColors],
  )
  const [showCustomMaps, setShowCustomMaps] = useState(false)
  const [showPhotos, setShowPhotos] = useState(false)
  const [showSegments, setShowSegments] = useState(false)
  const { plannerActive, plannerAvailable, plannerPanelOpen, routePlannerMapRef, plannerCombinedCoords } = route
  const { gpxButton, hideFilters, hideProfile, panelHidesProfile, padding, showUndo, reserveUndo, panels, showSearch } =
    useGpxLayout({
      map: mapInstance,
      open: gpx.open,
      paused,
      plannerActive,
      plannerAvailable,
      plannerPanelOpen,
      filterPanelVisible,
      topButtonsFit,
      searchFits,
    })
  const { panel, times, applyOrderRef, applyOrder, registerIds } = useLayerPanel(mapRef, styleVersion)
  const { overlayState } = panel

  const onStyleReady = useCallback(() => setStyleVersion(v => v + 1), [])
  const { initialMapStyle, handleMapStyleLoad, awaitingCamera, markStyleApplied } = useMapStyle(
    mapRef,
    catalog,
    onStyleReady,
  )

  const [highlightedTrackIds, setHighlightedTrackIds] = useState<readonly string[]>([])
  const { teleportThresholdM, searchSettings, waitingForTiles, terraIncognitaData, terraIncognitaFetching } =
    useActivityLayers({
      mapRef,
      styleVersion,
      applyOrderRef,
      currentUserId,
      filters,
      viewMode,
      highlightedTrackIds,
      searching,
      globalSportColors: trackColors,
    })
  const { selectedPhoto, setSelectedPhoto } = usePhotoMarkers(mapRef, styleVersion, showPhotos, searching)
  const tags = useLocationTags(mapRef, styleVersion, filters.showLocationTags, pauseTags)
  const { showIndoorAssign, setShowIndoorAssign } = tags
  const { markerDrag, addMarkerModeMapID, setAddMarkerModeMapID, mapFree, canMeasure, openRuler, location, busy } =
    useMapInteractions({
      mapRef,
      mapInstance,
      styleVersion,
      showCustomMaps,
      modalOpen,
      tags,
      route,
      gpx,
      ruler,
      searching,
      photoOpen: Boolean(selectedPhoto),
      styleKey: catalog.styleKey,
      viewMode,
    })
  const inspector = useTrackInspector({
    mapRef,
    styleVersion,
    filters,
    teleportThresholdM,
    setHighlightedTrackIds,
    enabled: !cover && viewMode === 'tracks' && mapFree && !location.selection,
  })
  const closures = useTrailClosures({
    mapRef,
    styleVersion,
    overlayState,
    applyOrderRef,
    clickable: !cover && mapFree && !location.selection,
  })
  const avalanches = useAvalancheReports({
    mapRef,
    styleVersion,
    overlayState,
    applyOrderRef,
    clickable: !cover && mapFree && !location.selection,
    tracks: viewMode === 'tracks',
    cardOpen: Boolean(closures.selection || inspector || tags.selectedLocationTag || selectedPhoto),
  })
  useSegmentLayer(mapRef, styleVersion, showSegments, !paused)
  useGeographicOverlays({ mapRef, styleVersion, catalog, currentUserId, overlayState, registerIds })
  useRestoreLayerOrder(mapRef, styleVersion, applyOrder)
  const gpxMap = useGpxMap(mapInstance, styleVersion, gpx.selection, gpx.open, routePlannerMapRef)
  function canStartMapTool(): boolean {
    return !busy && mapReadyForTool()
  }
  function mapReadyForTool(): boolean {
    return Boolean(
      !cover &&
        mapInstance &&
        styleVersion &&
        !awaitingCamera() &&
        !draggingInsidePage.current &&
        !markerDrag.current?.isPressed() &&
        !mapInstance.dragPan?.isActive() &&
        !mapInstance.dragRotate?.isActive() &&
        !mapInstance.touchZoomRotate?.isActive(),
    )
  }

  const handleGpxEditInPlanner = useGpxPlannerHandoff(userId, route, gpx)

  // The location menu blocks the toolbar while it is open, but not the tools it starts itself.
  const canCover =
    canMeasure &&
    !measuring &&
    !!mapInstance &&
    !!styleVersion &&
    !!catalog.layer &&
    !!currentUserId &&
    !tags.selectedLocationTag &&
    !inspector
  const canCompare = canCover && !location.selection
  function openCover(view: Cover['view']) {
    if (!canCover || !mapInstance || !mapReadyForTool() || mapInstance.isMoving()) return
    const camera = cameraOf(mapInstance)
    setReturnCamera(camera)
    setCover({ view, camera })
    setStyleVersion(0)
  }
  const [notice, showNotice] = useMapNotice()
  const viewMenuRef = useRef<HTMLButtonElement>(null)
  const focusViewOnReturn = useRef(false)
  function openToolName(): string | null {
    if (searching) return t('map.tourSearch.title')
    if (showIndoorAssign) return t('map.assignment')
    return gpx.open ? 'GPX' : null
  }
  /** Why the map cannot show right now what others see, null when it can. */
  function sharedViewBlocked(): string | null {
    const tool = openToolName()
    if (tool) return t('map.sharedView.blockedBy', { tool })
    if (!canMeasure || measuring) return t('map.sharedView.blocked')
    if (!catalog.layer || !currentUserId || !mapReadyForTool()) return t('map.sharedView.notReady')
    return null
  }
  function selectView(view: MapView) {
    if (view !== 'shared') {
      setViewMode(view)
      showNotice(view === 'heatmap' ? t('map.sharedView.own') : null)
      return
    }
    const blocked = sharedViewBlocked()
    showNotice(blocked)
    if (blocked || !mapInstance) return
    setViewMode('heatmap')
    inspector?.onClose()
    tags.closePopup()
    location.close()
    closureCard.close()
    mapInstance.stop()
    const camera = cameraOf(mapInstance)
    setReturnCamera(camera)
    setCover({ view, camera })
    setStyleVersion(0)
  }
  const [saveViewport] = useState(createViewportWriter)
  function keepSharedCamera(camera: Camera) {
    setReturnCamera(camera)
    saveViewport({ ...getViewportSnapshot(), center: camera.center, zoom: camera.zoom })
  }
  function leaveSharedView(view: Exclude<MapView, 'shared'>, camera: Camera) {
    focusViewOnReturn.current = true
    setReturnCamera(camera)
    closeCover()
    selectView(view)
  }
  const canOpenSearch = search.available && canMeasure && !paused
  function openSearch(start?: SearchStart) {
    if (!canOpenSearch || !mapReadyForTool() || mapInstance?.isMoving() || otherDialogOpen()) return
    if (search.open(start)) {
      location.close()
      location.setSearchPoint(null)
      inspector?.onClose()
      closures.close()
      avalanches.close()
    }
  }
  const filterPanel = (
    <MapFilters
      mouseCoordinates={mouseCoordinates}
      filters={filters}
      onChange={handleFilterChange}
      panelVisible={filterPanelVisible}
      previewColors={previewColors}
      onColorPreview={setPreviewColors}
      forceDark={(selectedBaseLayer?.key ?? baseStyle) === 'dark'}
      viewMode={viewMode}
      areaSearch={searching}
      docked
      showSegmentsOverlay={overlayState.showSegmentsOverlay}
      segmentFilters={segmentFilters}
      onSegmentFiltersChange={setSegmentFilters}
      segmentColors={segmentColors}
      onSegmentColorsChange={setSegmentColors}
    />
  )
  // Only one of them can be open: the planner takes the clicks on the map.
  const closureCard = closures.selection ? closures : route.closures
  const closureStrip = plannerActive && <RouteClosureStrip {...route.closures.strip} />
  const normalMap = (
    <div
      className="fixed inset-0 z-40 flex flex-col"
      style={{ top: '3.5rem' }}
      onDragStartCapture={() => {
        draggingInsidePage.current = true
      }}
      onDragEndCapture={() => {
        draggingInsidePage.current = false
      }}
    >
      <GpxInput controls={gpx} />
      {!topButtonsFit && !paused && <div className="h-11 shrink-0 bg-white dark:bg-neutral-900" />}
      <div className="flex flex-col md:flex-row flex-1 min-h-0 relative overflow-hidden">
        {gpx.open && gpx.selection && (
          <GpxMapPanel
            controls={gpx}
            selection={gpx.selection}
            planning={plannerActive}
            locked={route.resolvingSwitch}
            blocked={busy}
            onEditInPlanner={handleGpxEditInPlanner}
            {...gpxMap}
          />
        )}
        <div hidden={paused}>
          {plannerAvailable && <PlannerSidebar {...route.sidebar} viewMode={viewMode} setViewMode={selectView} />}
        </div>
        <div className="flex flex-col flex-1 min-h-0 min-w-0" style={fullCanvas ? undefined : padding}>
          {/* --map-controls-left: room for the zoom and undo buttons. In a low window they are side by side. */}
          <div
            ref={mapRelativeRef}
            data-map-area
            className={`relative flex-1 min-h-0 overflow-hidden [--map-controls-left:3rem] pointer-coarse:[--map-controls-left:4rem] ${reserveUndo ? '[@media(height<30rem)]:[--map-controls-left:7.5rem] pointer-coarse:[@media(height<30rem)]:[--map-controls-left:9rem]' : ''}`}
          >
            <RoutePlannerMap
              ref={routePlannerMapRef}
              className="w-full h-full"
              initialStyle={initialMapStyle}
              initialCenter={returnCamera?.center ?? savedViewport?.center ?? INITIAL_MAP_CENTER}
              initialZoom={returnCamera?.zoom ?? savedViewport?.zoom ?? INITIAL_MAP_ZOOM}
              onMapReady={map => {
                if (returnCamera) {
                  map.jumpTo(returnCamera)
                  setReturnCamera(null)
                  if (focusViewOnReturn.current) focusView(viewModeGroupRef, viewMenuRef)
                  else map.getCanvas().focus({ preventScroll: true })
                  focusViewOnReturn.current = false
                }
                markStyleApplied()
                setMapInstance(map)
                mapRef.current = map
                summitImagesCleanupRef.current?.()
                summitImagesCleanupRef.current = registerSummitMarkerImages(map)
              }}
              onMapDispose={() => {
                summitImagesCleanupRef.current?.()
                summitImagesCleanupRef.current = null
                setMapInstance(null)
                mapRef.current = null
              }}
              onStyleLoad={handleMapStyleLoad}
              onTilesLoadingChange={setIsMapTilesLoading}
              fullRouteCoords={plannerCombinedCoords}
              getViewportSnapshot={getViewportSnapshot}
            />

            {search.overlay && (
              <TourSearch
                {...search.overlay}
                filters={filters}
                filterPanel={filterPanel}
                userId={userId}
                styleVersion={styleVersion}
                settings={searchSettings}
                teleportThresholdM={teleportThresholdM}
                getSportColor={getSportColor}
              />
            )}
            {/* Below the zoom buttons, or beside them in a low window. Where the open panel leaves little of the map, it has the buttons. */}
            {showUndo && (
              <UndoRedoButtons
                {...route.undoControls}
                className={`absolute top-27 left-2.5 z-[9] flex-col shadow-md [@media(height<30rem)]:top-2.5 [@media(height<30rem)]:left-12 [@media(height<30rem)]:flex-row ${plannerPanelOpen ? 'max-sm:hidden [@media(height<30rem)]:hidden' : ''}`}
              />
            )}
            <ScaleLegend
              kind={paused ? null : route.scale}
              hasUnknownVf={route.hasUnknownVf}
              legendRef={difficultyLegendRef}
              bottomOffsetPx={difficultyLegendOffsetPx}
            />
            <MapBottomReadout
              map={mapInstance}
              menuOpen={!!location.selection}
              mouseCoordinatesEnabled={mouseCoordinates.enabled}
              mapScaleRef={mapScaleRef}
              mouseCoordinatesRef={mouseCoordinatesRef}
              readoutLeftPx={readoutLeftPx}
              showMapScale={showMapScale}
              showMouseCoordinates={showMouseCoordinates}
            />
            <div hidden={measuring} data-tour-search={searching}>
              <MapLayerPicker
                catalog={catalog}
                setBaseStyle={setBaseStyle}
                panel={panel}
                baseStylesCollapsed={baseStylesCollapsed}
                baseStylesFullRowRef={baseStylesFullRowRef}
                collapsedRowRef={collapsedRowRef}
              >
                {viewModesCollapsed && <ViewModeMenu view={viewMode} onSelect={selectView} buttonRef={viewMenuRef} />}
              </MapLayerPicker>
              <ViewModePicker
                viewModeGroupRef={viewModeGroupRef}
                collapsed={viewModesCollapsed}
                view={viewMode}
                onSelect={selectView}
                notice={notice}
                isMapTilesLoading={isMapTilesLoading || waitingForTiles}
                terraIncognitaFetching={terraIncognitaFetching}
                terraIncognitaData={terraIncognitaData}
              >
                <OverlayTimes {...times} />
              </ViewModePicker>

              {/* Geocoding search — centered beside the zoom and undo buttons, below the toggle buttons on narrow maps.
                Next to an open side panel there may be no room for it. */}
              <div
                ref={topAreaRef}
                className={`absolute left-[var(--map-controls-left)] right-4 z-[9] flex justify-center pointer-events-none ${showSearch ? '' : 'invisible'}`}
                style={{ top: searchTopPx }}
              >
                <div
                  ref={searchRef}
                  style={{ transform: `translateX(-${searchShiftPx}px)` }}
                  className="min-w-0 pointer-events-auto"
                >
                  {!searching && (
                    <GeoSearch mapRef={mapRef} embedded settingsLink onCoordinateChange={location.setSearchPoint} />
                  )}
                </div>
              </div>

              <MapToolPicker
                containerRef={topButtonsRef}
                rowRef={toolRowRef}
                hidden={paused}
                collapsed={toolsCollapsed}
                inHeader={!topButtonsFit}
                tools={[
                  {
                    key: 'planner',
                    label: t('map.planner'),
                    run: route.togglePlanner,
                    title: plannerAvailable ? t('map.routePlanner') : t('map.plannerUnavailableTooltip'),
                    active: plannerActive && plannerPanelOpen,
                    unavailable: !plannerAvailable,
                    icon: (
                      <svg className="w-3.5 h-3.5" viewBox="0 0 20 20" fill="currentColor">
                        <path
                          fillRule="evenodd"
                          d="M12.207 2.232a.75.75 0 00.025 1.06l4.146 3.958H6.375a5.375 5.375 0 000 10.75H9.75a.75.75 0 000-1.5H6.375a3.875 3.875 0 010-7.75h10.003l-4.146 3.957a.75.75 0 001.036 1.085l5.5-5.25a.75.75 0 000-1.085l-5.5-5.25a.75.75 0 00-1.061.025z"
                          clipRule="evenodd"
                        />
                      </svg>
                    ),
                  },
                  {
                    key: 'gpx',
                    trigger: gpxButton,
                    label: t('gpx.open'),
                    icon: <FileUp size={15} aria-hidden />,
                    run: gpx.selection ? gpx.reopen : gpx.choose,
                  },
                  {
                    key: 'ruler',
                    label: t('map.ruler.title'),
                    title: t('map.ruler.title'),
                    icon: <Ruler size={16} aria-hidden />,
                    run: openRuler,
                    disabled: !canMeasure,
                  },
                  {
                    key: 'tourSearch',
                    trigger: search.button,
                    label: t('map.tourSearch.title'),
                    title: search.unavailableReason,
                    icon: <MapPinSearch size={16} aria-hidden />,
                    run: () => openSearch(),
                    disabled: !canOpenSearch,
                  },
                  {
                    key: 'compare',
                    label: t('map.compare.title'),
                    icon: <Columns2 size={16} />,
                    run: () => openCover('maps'),
                    disabled: !canCompare,
                  },
                  {
                    key: 'assignment',
                    label: t('map.assignment'),
                    active: showIndoorAssign,
                    run: () => setShowIndoorAssign(!showIndoorAssign),
                  },
                  {
                    key: 'segments',
                    label: t('map.segments'),
                    active: showSegments,
                    run: () => setShowSegments(!showSegments),
                  },
                  { key: 'images', label: t('map.images'), active: showPhotos, run: () => setShowPhotos(!showPhotos) },
                  {
                    key: 'customMaps',
                    label: t('map.customMaps.title'),
                    active: showCustomMaps,
                    run: () => setShowCustomMaps(!showCustomMaps),
                  },
                ]}
              />
            </div>
            {measuring && <ReturnToPlanner route={route} close={ruler.close} />}
            {/* Segments overlay — segment lines as a map layer */}
            <SegmentsOverlay
              map={mapRef.current}
              enabled={overlayState.showSegmentsOverlay}
              interactive={!paused}
              clickable={mapFree}
              filters={segmentFilters}
              colorConfig={segmentColors}
              styleVersion={styleVersion}
            />

            {/* Panels of the toggle buttons: below them, above the pickers at the bottom, each scrolling on its own.
                Side by side, or one below the other where the map is narrow. */}
            <div
              hidden={paused}
              className={`@container pointer-events-none bottom-[calc(var(--map-controls-bottom,1rem)+var(--map-picker-height,2rem)+8px)] ${panels}`}
              style={{ top: topButtonsFit ? panelsTopPx : '6.25rem' }}
            >
              <div className="flex h-full flex-col items-end gap-2 @min-[35rem]:flex-row-reverse @min-[35rem]:items-start">
                {showCustomMaps && (
                  <CustomMapsPanel
                    onAddMarkerMode={setAddMarkerModeMapID}
                    addMarkerModeMapID={addMarkerModeMapID}
                    onClose={() => setShowCustomMaps(false)}
                  />
                )}
                {showIndoorAssign && <IndoorAssignPanel {...tags.indoor} />}
              </div>
            </div>
            {location.selection && (
              <LocationMenu
                key={JSON.stringify(location.selection)}
                selection={location.selection}
                menu={location.menu}
                close={location.close}
                openNewTag={tags.openNewTag}
                ruler={
                  canMeasure
                    ? { hasPoints: ruler.value.points.length > 0, closed: ruler.value.closed, measure: ruler.fromMenu }
                    : undefined
                }
                tools={{
                  compare: { available: canCover, start: openCover },
                  summits: { available: canCover, open: () => openCover('summits') },
                  search: { available: canOpenSearch, hint: search.unavailableReason, start: openSearch },
                }}
              />
            )}
            <PlannerDialogs {...route.dialogs} />
            <LocationDialogs {...tags.dialogs} />
            {tags.selectedLocationTag && (
              <LocationTagPopup
                key={tags.selectedLocationTag.id}
                selectedLocationTag={tags.selectedLocationTag}
                onClose={tags.closePopup}
              />
            )}
            {selectedPhoto && <PhotoLightbox selectedPhoto={selectedPhoto} onClose={() => setSelectedPhoto(null)} />}

            {closureCard.selection && (
              <TrailClosureCard
                key={closureCard.selection.ids.join()}
                selection={closureCard.selection}
                containerRef={mapRelativeRef}
                onClose={closureCard.close}
              />
            )}
            {avalanches.selection && (
              <AvalancheReportCard
                key={avalanches.selection.region}
                selection={avalanches.selection}
                tileState={avalanches.tileState}
                now={avalanches.now}
                containerRef={mapRelativeRef}
                onClose={avalanches.close}
              />
            )}
            {inspector && (
              <TrackInspectorPopover
                {...inspector}
                containerRef={mapRelativeRef}
                suspendKeyboard={Boolean(gpx.open || selectedPhoto || tags.dialogOpen || route.dialogOpen)}
                getSportColor={getSportColor}
              />
            )}
          </div>
          <div className={hideProfile ? 'hidden' : 'contents'}>
            {!panelHidesProfile && closureStrip}
            <PlannerProfile {...route.profile} />
          </div>
          {(measuring || ruler.value.points.length > 0) && (
            <RulerTool
              editor={ruler}
              planner={route.sidebar.planner}
              plannerActive={plannerActive}
              map={mapInstance}
              styleVersion={styleVersion}
            />
          )}
        </div>
        {!searching && (
          <FilterDrawer
            hidden={measuring || hideFilters}
            filterPanelVisible={filterPanelVisible}
            toggleFilters={toggleFilters}
          >
            {filterPanel}
          </FilterDrawer>
        )}
      </div>
      <div role="status" className="sr-only">
        {plannerActive && route.closures.announcement}
      </div>
      {/* Where the open panel hides the profile, the warning goes below both. */}
      {panelHidesProfile && <div hidden={paused}>{closureStrip}</div>}
    </div>
  )
  // Pausing effects releases the map while keeping drafts and panel state.
  return (
    <>
      <Activity mode={cover ? 'hidden' : 'visible'}>{normalMap}</Activity>
      {cover?.view === 'summits' && (
        <SummitCollectionCover camera={cover.camera} baseLayer={catalog.selectedKey} close={closeCover} />
      )}
      {cover?.view === 'shared' && (
        <SharedMapCover
          camera={cover.camera}
          userId={currentUserId}
          catalog={catalog}
          setBaseStyle={setBaseStyle}
          filters={filters}
          filterPanel={
            <FilterDrawer hidden={false} filterPanelVisible={filterPanelVisible} toggleFilters={toggleFilters}>
              <p className="px-3 pt-3 text-xs text-neutral-600 dark:text-neutral-300">{t('map.sharedView.filters')}</p>
              <div inert className="opacity-60">
                {filterPanel}
              </div>
            </FilterDrawer>
          }
          padding={padding}
          onMoved={keepSharedCamera}
          leave={leaveSharedView}
        />
      )}
      {(cover?.view === 'maps' || cover?.view === 'periods') && (
        <div className="fixed inset-x-0 bottom-0 top-14 z-40">
          <MapComparison
            camera={cover.camera}
            userId={currentUserId}
            catalog={catalog}
            mode={viewMode}
            filters={filters}
            startWithPeriods={cover.view === 'periods'}
            close={closeCover}
          />
        </div>
      )}
    </>
  )
}

function ReturnToPlanner({ route, close }: { route: ReturnType<typeof useMapPlanner>; close: () => void }) {
  const { t } = useTranslation()
  if (!route.plannerAvailable) return null
  return (
    <button
      type="button"
      className="absolute top-3 right-3 z-10 rounded-lg border border-neutral-300 dark:border-neutral-700 bg-white dark:bg-neutral-900 px-3 py-1.5 text-xs font-medium shadow-md cursor-pointer pointer-coarse:min-h-11"
      onClick={() => {
        close()
        if (!route.plannerActive) route.togglePlanner()
      }}
    >
      {t('map.planner')}
    </button>
  )
}

function useGpxPlannerHandoff(
  userId: string,
  route: ReturnType<typeof useMapPlanner>,
  gpx: ReturnType<typeof useGpxPreview>,
) {
  const { t } = useTranslation()
  const navigate = useNavigate()
  const { addToast } = useToast()
  useEffect(() => {
    if (!userId || userId === ANONYMOUS_USER_ID || !route.capabilitiesSettled) return
    const pending = peekGpxPlannerHandoff(userId)
    if (!pending) return
    const consumed = consumeGpxPlannerHandoff(pending.id, userId)
    if (!consumed) return
    let returned = false
    const returnToRoutes = (reason: 'unavailable' | 'busy' | 'failed') => {
      if (returned) return
      returned = true
      stageGpxReturnSelection({ userId, selection: consumed.selection, reason })
      navigate('/routes', { replace: true })
    }
    if (!route.plannerAvailable) {
      returnToRoutes('unavailable')
      return
    }
    const started = route.requestGpxDraft(consumed.draft, {
      expectedSessionRevision: consumed.sessionRevision,
      onCancelled: () => returnToRoutes('failed'),
    })
    if (!started) returnToRoutes('busy')
  }, [userId, route.capabilitiesSettled, route.plannerAvailable, route.requestGpxDraft, navigate])

  return useCallback(
    (draft: PlannedRoute) => {
      const started = route.requestGpxDraft(draft, {
        expectedSessionRevision: authSession.revision,
        onAccepted: () => gpx.remove(),
      })
      if (!started) {
        addToast({
          type: 'warning',
          title: route.plannerAvailable ? t('gpx.error.busy') : t('gpx.error.plannerUnavailable'),
        })
      }
    },
    [route, gpx, addToast, t],
  )
}

// Keep the map width stable when the filters slide in and out.
function FilterDrawer({
  hidden,
  filterPanelVisible,
  toggleFilters,
  children,
}: {
  hidden: boolean
  filterPanelVisible: boolean
  toggleFilters: () => void
  children: ReactNode
}) {
  const { t } = useTranslation()
  return (
    <div
      className={`absolute right-0 top-0 bottom-0 z-10 w-64 ${hidden ? 'hidden' : 'flex'} transition-transform duration-200 ease-in-out ${filterPanelVisible ? 'translate-x-0' : 'translate-x-[calc(100%-1.25rem)]'}`}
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
        <span className="text-[10px] text-neutral-300 select-none leading-none" style={{ writingMode: 'vertical-rl' }}>
          {filterPanelVisible ? t('map.hideFilters') : t('map.showFilters')}
        </span>
      </button>
      {/* Panel content — always rendered so transform animation works in both directions */}
      <div
        inert={!filterPanelVisible}
        className="flex-1 border-l border-neutral-200 dark:border-neutral-800 bg-white/95 dark:bg-neutral-900/95 overflow-y-auto"
      >
        {children}
      </div>
    </div>
  )
}

function useMapInteractions({
  mapRef,
  mapInstance,
  styleVersion,
  showCustomMaps,
  modalOpen,
  tags,
  route,
  gpx,
  ruler,
  searching,
  photoOpen,
  styleKey,
  viewMode,
}: {
  mapRef: React.RefObject<maplibregl.Map | null>
  mapInstance: maplibregl.Map | null
  styleVersion: number
  showCustomMaps: boolean
  modalOpen: boolean
  tags: ReturnType<typeof useLocationTags>
  route: ReturnType<typeof useMapPlanner>
  gpx: ReturnType<typeof useGpxPreview>
  ruler: ReturnType<typeof useRulerEditor>
  searching: boolean
  photoOpen: boolean
  styleKey: ReturnType<typeof useMapViewport>['catalog']['styleKey']
  viewMode: ReturnType<typeof useMapViewport>['viewMode']
}) {
  const measuring = ruler.active
  const wasMeasuring = useRef(false)
  useLayoutEffect(() => {
    if (wasMeasuring.current !== measuring) mapRef.current?.getCanvas().focus({ preventScroll: true })
    wasMeasuring.current = measuring
  }, [measuring])
  const { showIndoorAssign } = tags
  const toolsIdle = !searching && !measuring && !gpx.open && !route.plannerActive && !showIndoorAssign && !tags.picking
  const { addMarkerModeMapID, setAddMarkerModeMapID, markerDrag } = useCustomMapMarkers(
    mapRef,
    styleVersion,
    showCustomMaps,
    toolsIdle,
  )
  const mapFree = toolsIdle && !addMarkerModeMapID
  const toolBusy = Boolean(
    searching ||
      !route.canPause ||
      tags.picking ||
      tags.dragging ||
      tags.dialogOpen ||
      addMarkerModeMapID ||
      photoOpen ||
      modalOpen ||
      hasGpxPlannerHandoff(),
  )
  const canMeasure = !toolBusy && !showIndoorAssign && !gpx.open && !gpx.reading
  const openRuler = () => {
    if (canMeasure && !markerDrag.current?.isPressed()) ruler.open()
  }
  const location = useLocationMenu(
    mapInstance,
    markerDrag,
    mapFree && !photoOpen && !tags.dialogOpen && !route.dialogOpen && !modalOpen,
    styleKey,
    viewMode,
  )

  const busy = toolBusy || measuring || !!location.selection
  return { markerDrag, addMarkerModeMapID, setAddMarkerModeMapID, mapFree, canMeasure, openRuler, location, busy }
}
