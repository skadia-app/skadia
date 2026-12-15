import { useState } from 'react'
import { useTranslation } from 'react-i18next'
import RoutePlannerPanel from '@/components/route-planner/RoutePlannerPanel'
import RouteSuggestionDialog from '@/components/route-planner/RouteSuggestionDialog'
import RouteSaveDialog from '@/components/route-planner/RouteSaveDialog'
import RouteProfileChart from '@/components/route-planner/RouteProfileChart'
import RouteSurfacesBar from '@/components/route-planner/RouteSurfacesBar'
import RouteComparisonPanel from '@/components/route-planner/RouteComparisonPanel'
import { useToast } from '@/lib/toast'
import { isInteractiveDescriptorKey } from '@/lib/descriptorFilter'
import type { ViewMode } from '@/lib/mapFilterState'
import type { useMapPlanner } from './useMapPlanner'

type Planner = ReturnType<typeof useMapPlanner>
type SidebarProps = Planner['sidebar'] & { viewMode: ViewMode; setViewMode: (mode: ViewMode) => void }

export function PlannerSidebar({
  planner,
  plannerActive,
  plannerPanelOpen,
  togglePlanner,
  badRouterAvailable,
  routeSuggestionAvailable,
  setShowSuggestionDialog,
  setShowSaveDialog,
  handlePlannerClose,
  viewMode,
  setViewMode,
}: SidebarProps) {
  const { t } = useTranslation()
  return (
    <div
      className={`absolute left-0 top-0 bottom-0 z-10 w-72 flex flex-row-reverse transition-transform duration-200 ease-in-out ${plannerActive && plannerPanelOpen ? 'translate-x-0' : '-translate-x-[calc(100%-1.25rem)]'}`}
    >
      {/* Tab (right side of the panel, always visible while routing is available) */}
      <button
        onClick={togglePlanner}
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
            onMakeSegmentOffroad={planner.makeSegmentOffroad}
            onToggleHeatmap={enabled => setViewMode(enabled ? 'heatmap' : 'off')}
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
  )
}

export function PlannerDialogs({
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
}: Planner['dialogs']) {
  const { t } = useTranslation()
  const { addToast } = useToast()
  return (
    <>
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
            ? (firstWaypoint.poi_name ?? `${firstWaypoint.latlng[0].toFixed(4)}, ${firstWaypoint.latlng[1].toFixed(4)}`)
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
    </>
  )
}

export function PlannerProfile({
  planner,
  plannerActive,
  highlight,
  handleProfileHover,
  handleProfileBrushZoom,
  handleProfileBrushReset,
  summitPinned,
  setSummitHovered,
  toggleSummitPin,
}: Planner['profile']) {
  const { t } = useTranslation()

  const [bottomBarCollapsed, setBottomBarCollapsed] = useState(false)
  if (!plannerActive || !planner.elevationProfile?.length) return null
  return (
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
              highlight.sticky?.kind === 'highway' || highlight.sticky?.kind === 'surface' ? highlight.sticky : null
            }
            onPin={highlight.handleClick}
          />
        </div>
      )}
    </div>
  )
}
