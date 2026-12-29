import { useLayoutEffect, useRef, useState, useCallback, useMemo } from 'react'
import { useAuthSessionRevision } from '@/lib/authSession'
import { useModal } from '@/lib/modal'
import { RulerTool } from './map/ruler/RulerTool'
import { RulerButton } from './map/ruler/RulerControls'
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
import { INITIAL_MAP_CENTER, INITIAL_MAP_ZOOM } from '@/lib/mapViewport'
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
import { useMapPlanner } from './map/useMapPlanner'
import { useLayerPanel, useRestoreLayerOrder } from './map/useLayerPanel'
import { useActivityLayers } from './map/useActivityLayers'
import { useCustomMapMarkers } from './map/useCustomMapMarkers'
import { usePhotoMarkers, PhotoLightbox } from './map/MapPhotos'
import { useLocationTags } from './map/useLocationTags'
import { useTrackInspector } from './map/useTrackInspector'
import { useSegmentLayer } from './map/useSegmentLayer'
import { useGeographicOverlays } from './map/useGeographicOverlays'
import { PlannerSidebar, PlannerDialogs, PlannerProfile } from './map/PlannerPanels'
import { MapLayerPicker } from './map/MapLayerPicker'
import { OverlayTimes } from './map/OverlayTimes'
import { ViewModePicker } from './map/ViewModePicker'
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

function LoadedMapPage() {
  const { t } = useTranslation()

  const { modals, prompts } = useModal()
  const [mapInstance, setMapInstance] = useState<maplibregl.Map | null>(null)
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
  const modalOpen = modals.length > 0 || prompts.length > 0
  const ruler = useRulerEditor(useCurrentUserId(), modalOpen)
  const measuring = ruler.active
  const route = useMapPlanner(mapRef, styleVersion, catalog, measuring)
  const wasMeasuring = useRef(false)
  useLayoutEffect(() => {
    if (wasMeasuring.current !== measuring) mapRef.current?.getCanvas().focus({ preventScroll: true })
    wasMeasuring.current = measuring
  }, [measuring])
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
    baseStylesFullRowRef,
    collapsedRowRef,
    viewModeGroupRef,
    topAreaRef,
    searchRef,
    searchTopPx,
    panelsTopPx,
    searchFits,
    topButtonsFit,
    baseStylesCollapsed,
    viewModesRaised,
  } = useMapLayout({ mouseCoordinatesEnabled: mouseCoordinates.enabled, hasDifficultyLegend: !!route.scale })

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
  const { panel, times, applyOrderRef, applyOrder, registerIds } = useLayerPanel(mapRef, styleVersion)
  const { overlayState } = panel

  const { data: me } = useQuery({ queryKey: ['me'], queryFn: () => apiClient<MeData>('/me'), staleTime: Infinity })
  const currentUserId = me?.user_id ?? ''
  const onStyleReady = useCallback(() => setStyleVersion(v => v + 1), [])
  const { initialMapStyle, handleMapStyleLoad } = useMapStyle(mapRef, catalog, onStyleReady)

  const [highlightedTrackIds, setHighlightedTrackIds] = useState<readonly string[]>([])
  const { teleportThresholdM, waitingForTiles, terraIncognitaData, terraIncognitaFetching } = useActivityLayers({
    mapRef,
    styleVersion,
    applyOrderRef,
    currentUserId,
    filters,
    viewMode,
    highlightedTrackIds,
    globalSportColors: trackColors,
  })
  const { selectedPhoto, setSelectedPhoto } = usePhotoMarkers(mapRef, styleVersion, showPhotos)
  const tags = useLocationTags(mapRef, styleVersion, filters.showLocationTags)
  const { showIndoorAssign, setShowIndoorAssign } = tags
  const toolsIdle = !measuring && !plannerActive && !showIndoorAssign && !tags.picking
  const { addMarkerModeMapID, setAddMarkerModeMapID, markerDrag } = useCustomMapMarkers(
    mapRef,
    styleVersion,
    showCustomMaps,
    toolsIdle,
  )
  const mapFree = toolsIdle && !addMarkerModeMapID
  const canMeasure =
    route.canPause &&
    !showIndoorAssign &&
    !tags.picking &&
    !tags.dragging &&
    !addMarkerModeMapID &&
    !selectedPhoto &&
    !tags.dialogOpen &&
    !modalOpen
  const openRuler = () => {
    if (canMeasure && !markerDrag.current?.isPressed()) ruler.open()
  }
  const location = useLocationMenu(
    mapInstance,
    markerDrag,
    mapFree && !selectedPhoto && !tags.dialogOpen && !route.dialogOpen && !modalOpen,
    catalog.styleKey,
    viewMode,
  )
  const inspector = useTrackInspector({
    mapRef,
    styleVersion,
    filters,
    teleportThresholdM,
    setHighlightedTrackIds,
    enabled: viewMode === 'tracks' && mapFree && !location.selection,
  })
  useSegmentLayer(mapRef, styleVersion, showSegments, !measuring)
  useGeographicOverlays({ mapRef, styleVersion, catalog, currentUserId, overlayState, registerIds })
  useRestoreLayerOrder(mapRef, styleVersion, applyOrder)

  return (
    <div className="fixed inset-0 z-40 flex flex-col" style={{ top: '3.5rem' }}>
      <div className="flex flex-row flex-1 min-h-0 relative overflow-hidden">
        <div hidden={measuring}>
          {plannerAvailable && <PlannerSidebar {...route.sidebar} viewMode={viewMode} setViewMode={setViewMode} />}
        </div>
        <div className="flex flex-col flex-1 min-h-0 min-w-0" style={mapInsets(measuring, route, filterPanelVisible)}>
          {/* --map-controls-left: room for the zoom and undo buttons. In a low window they are side by side. */}
          <div
            ref={mapRelativeRef}
            className={`relative flex-1 min-h-0 overflow-hidden [--map-controls-left:3rem] pointer-coarse:[--map-controls-left:4rem] ${plannerActive && !plannerPanelOpen ? '[@media(height<30rem)]:[--map-controls-left:7.5rem] pointer-coarse:[@media(height<30rem)]:[--map-controls-left:9rem]' : ''}`}
          >
            <RoutePlannerMap
              ref={routePlannerMapRef}
              className="w-full h-full"
              initialStyle={initialMapStyle}
              initialCenter={savedViewport ? savedViewport.center : INITIAL_MAP_CENTER}
              initialZoom={savedViewport ? savedViewport.zoom : INITIAL_MAP_ZOOM}
              onMapReady={map => {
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

            {/* Below the zoom buttons, or beside them in a low window. Where the open panel leaves little of the map, it has the buttons. */}
            {plannerActive && !measuring && (
              <UndoRedoButtons
                {...route.undoControls}
                className={`absolute top-27 left-2.5 z-[9] flex-col shadow-md [@media(height<30rem)]:top-2.5 [@media(height<30rem)]:left-12 [@media(height<30rem)]:flex-row ${plannerPanelOpen ? 'max-sm:hidden [@media(height<30rem)]:hidden' : ''}`}
              />
            )}
            <ScaleLegend
              kind={measuring ? null : route.scale}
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
            <div hidden={measuring}>
              <MapLayerPicker
                catalog={catalog}
                setBaseStyle={setBaseStyle}
                panel={panel}
                baseStylesCollapsed={baseStylesCollapsed}
                baseStylesFullRowRef={baseStylesFullRowRef}
                collapsedRowRef={collapsedRowRef}
              />
              <ViewModePicker
                viewModeGroupRef={viewModeGroupRef}
                raised={viewModesRaised}
                viewMode={viewMode}
                setViewMode={setViewMode}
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
                className={`absolute left-[var(--map-controls-left)] right-4 z-[9] flex justify-center pointer-events-none ${searchFits ? '' : 'invisible'}`}
                style={{ top: searchTopPx }}
              >
                <div ref={searchRef} className="min-w-0 pointer-events-auto">
                  <GeoSearch mapRef={mapRef} embedded settingsLink onCoordinateChange={location.setSearchPoint} />
                </div>
              </div>

              {/* Toggle buttons — top-right, above search (z-10 > z-[9]), beside the zoom and undo buttons */}
              <div
                ref={topButtonsRef}
                className={`absolute top-3 right-4 z-10 flex max-w-[calc(100%-1rem-var(--map-controls-left))] gap-1.5 flex-wrap justify-end ${topButtonsFit ? '' : 'invisible'}`}
              >
                <RulerButton open={openRuler} disabled={!canMeasure} />
                <PlannerButton route={route} />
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
            </div>
            <ToolSwitch
              route={route}
              measuring={measuring}
              topButtonsFit={topButtonsFit}
              open={openRuler}
              close={ruler.close}
              disabled={!canMeasure}
            />
            {/* Segments overlay — segment lines as a map layer */}
            <SegmentsOverlay
              map={mapRef.current}
              enabled={overlayState.showSegmentsOverlay}
              interactive={!measuring}
              filters={segmentFilters}
              colorConfig={segmentColors}
              styleVersion={styleVersion}
            />

            {/* Panels of the toggle buttons: below them, above the pickers at the bottom, each scrolling on its own.
                Side by side, or one below the other where the map is narrow. */}
            <div
              className={`@container absolute right-4 z-10 w-[calc(100%-1rem-var(--map-controls-left))] pointer-events-none bottom-[calc(var(--map-controls-bottom,1rem)+var(--map-picker-height,2rem)+8px)] ${topButtonsFit ? '' : 'invisible'}`}
              hidden={measuring}
              style={{ top: panelsTopPx }}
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

            {inspector && (
              <TrackInspectorPopover
                {...inspector}
                containerRef={mapRelativeRef}
                suspendKeyboard={Boolean(selectedPhoto || tags.dialogOpen || route.dialogOpen)}
                getSportColor={getSportColor}
              />
            )}
          </div>
          <div className={measuring ? 'hidden' : 'contents'}>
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
        {/* Overlay approach: map container never changes width → no WebGL flicker */}
        <div
          className={`absolute right-0 top-0 bottom-0 z-10 w-64 ${measuring ? 'hidden' : 'flex'} transition-transform duration-200 ease-in-out ${filterPanelVisible ? 'translate-x-0' : 'translate-x-[calc(100%-1.25rem)]'}`}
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
          <div
            inert={!filterPanelVisible}
            className="flex-1 border-l border-neutral-200 dark:border-neutral-800 bg-white/95 dark:bg-neutral-900/95 overflow-y-auto"
          >
            <MapFilters
              mouseCoordinates={mouseCoordinates}
              filters={filters}
              onChange={handleFilterChange}
              panelVisible={filterPanelVisible}
              previewColors={previewColors}
              onColorPreview={setPreviewColors}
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

function PlannerButton({ route }: { route: ReturnType<typeof useMapPlanner> }) {
  const { t } = useTranslation()
  const { plannerAvailable, plannerActive, plannerPanelOpen } = route
  return (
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
  )
}

function mapInsets(
  measuring: boolean,
  { plannerAvailable, plannerActive, plannerPanelOpen }: ReturnType<typeof useMapPlanner>,
  filters: boolean,
) {
  if (measuring) return {}
  const sidebar = plannerActive && plannerPanelOpen ? '18rem' : '1.25rem'
  return { paddingLeft: plannerAvailable ? sidebar : 0, paddingRight: filters ? '16rem' : '1.25rem' }
}

function ToolSwitch({
  route,
  measuring,
  topButtonsFit,
  open,
  close,
  disabled,
}: {
  route: ReturnType<typeof useMapPlanner>
  measuring: boolean
  topButtonsFit: boolean
  open: () => void
  close: () => void
  disabled: boolean
}) {
  const { t } = useTranslation()
  if (!measuring)
    return topButtonsFit ? null : (
      <div className="absolute right-2 top-2 z-10">
        <RulerButton open={open} disabled={disabled} />
      </div>
    )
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
