import { gpxSaveMessage } from '@/components/route-planner/gpxSaveMessage'
import { useId, useMemo, useState } from 'react'
import { useTranslation } from 'react-i18next'
import ConfirmModal from '@/components/ConfirmModal'
import { ModalShell } from '@/components/ui/ModalShell'
import RoutePlannerPanel from '@/components/route-planner/RoutePlannerPanel'
import RouteSuggestionDialog from '@/components/route-planner/RouteSuggestionDialog'
import RouteSaveDialog from '@/components/route-planner/RouteSaveDialog'
import RouteProfileChart from '@/components/route-planner/RouteProfileChart'
import RouteSurfacesBar from '@/components/route-planner/RouteSurfacesBar'
import RouteComparisonPanel from '@/components/route-planner/RouteComparisonPanel'
import { estimatedRouteMinutes } from '@/lib/routeSurfaceAggregation'
import { useToast } from '@/lib/toast'
import { isInteractiveDescriptorKey } from '@/lib/descriptorFilter'
import { useUnitFormatters } from '@/lib/useUnitFormatters'
import type { ViewMode } from '@/lib/mapFilterState'
import type { useMapPlanner } from './useMapPlanner'

type Planner = ReturnType<typeof useMapPlanner>
type SidebarProps = Planner['sidebar'] & { viewMode: ViewMode; setViewMode: (mode: ViewMode) => void }

function usePlannerMinutes(planner: SidebarProps['planner'], active: boolean) {
  const { segments, loadedRoute, isCalculating, calculationError, routingEngine } = planner
  const profile =
    active &&
    !loadedRoute?.time_override &&
    !isCalculating &&
    !calculationError &&
    planner.use.profile &&
    routingEngine === 'badrouter'
      ? planner.profile.config.profile
      : undefined
  const estimate = useMemo(() => (profile ? estimatedRouteMinutes(segments, profile) : undefined), [segments, profile])
  return loadedRoute?.time_override ? loadedRoute.estimated_time_min : estimate
}

export function PlannerSidebar({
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
  handlePlannerClose,
  viewMode,
  setViewMode,
}: SidebarProps) {
  const { t } = useTranslation()
  const minutes = usePlannerMinutes(planner, plannerActive)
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
            profileConfig={planner.profile.config}
            ignorePathBans={planner.ignorePathBans}
            ignoredPathBansM={planner.ignoredPathBansM}
            onTogglePathBans={planner.togglePathBans}
            substituteProfile={planner.use.profile === ''}
            showHeatmap={viewMode === 'heatmap'}
            routingEngine={planner.routingEngine}
            brouterProfile={planner.brouterProfile}
            badRouterAvailable={badRouterAvailable}
            routeSuggestionAvailable={routeSuggestionAvailable}
            onRoutingEngineChange={originalProtection.actions.setRoutingEngine}
            onBrouterProfileChange={originalProtection.actions.setBrouterProfile}
            totalDistanceM={planner.totals.distance_m}
            totalElevationGain={planner.totals.elevation_gain}
            totalElevationLoss={planner.totals.elevation_loss}
            estimatedTimeMin={minutes}
            onProfileDialogChange={setProfileDialogOpen}
            onProfileChange={cfg => void originalProtection.actions.setProfileAndRecalculate(cfg)}
            onRemoveWaypoint={originalProtection.actions.removeWaypoint}
            onReorderWaypoints={originalProtection.actions.reorderWaypoints}
            onMakeSegmentOffroad={originalProtection.actions.makeSegmentOffroad}
            onToggleHeatmap={enabled => setViewMode(enabled ? 'heatmap' : 'off')}
            onClearRoute={originalProtection.actions.clear}
            undoControls={plannerPanelOpen ? undoControls : undefined}
            onSaveAsNew={
              planner.editingRouteId && planner.profile.gpxSave.active ? () => setShowSaveDialog(true) : undefined
            }
            onSave={() => {
              if (planner.editingRouteId) {
                // Loaded route: update via PATCH (confirming first if original GPX sections are replaced).
                originalProtection.actions.saveExistingRoute()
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
            onRetryFailedLegs={() => void planner.retryFailedLegs()}
            editingRoute={planner.loadedRoute}
            isSaving={planner.profile.isSaving}
            canSave={planner.canSave}
            gpxSaveError={planner.gpxSaveError}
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
  handleSaveDialogSaved,
  handleSaveDialogClose,
  discardQuestion,
  switchSaveDisabledReason,
}: Planner['dialogs']) {
  const { t } = useTranslation()
  const { addToast } = useToast()
  const { formatDistance } = useUnitFormatters()
  const switchTitleId = useId()
  const originalPrompt = originalProtection.prompt
  const switchReasonText = (() => {
    switch (switchSaveDisabledReason) {
      case null:
        return null
      case 'empty':
        return t('routePlanner.discard.cannotSaveEmpty')
      case 'singlePoint':
        return t('routePlanner.discard.cannotSaveSinglePoint')
      case 'redoOnly':
        return t('routePlanner.discard.cannotSaveRedoOnly')
      default:
        return t(gpxSaveMessage(switchSaveDisabledReason) ?? 'routePlanner.discard.cannotSaveIncomplete')
    }
  })()
  return (
    <>
      {planner.pathBanPrompt && (
        <ConfirmModal
          title={t('routePlanner.pathBans.title')}
          message={[
            t('routePlanner.pathBans.warning'),
            t('routePlanner.pathBans.data'),
            t('routePlanner.pathBans.limits'),
          ]}
          confirmLabel={t('routePlanner.pathBans.confirm')}
          confirmClass="bg-accent-DEFAULT hover:bg-accent-600"
          onClose={planner.pathBanPrompt.cancel}
          onConfirm={planner.pathBanPrompt.confirm}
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
            ? (firstWaypoint.poi_name ?? `${firstWaypoint.latlng[0].toFixed(4)}, ${firstWaypoint.latlng[1].toFixed(4)}`)
            : undefined
          return (
            <RouteSuggestionDialog
              start={start}
              startLabel={startLabel}
              ignorePathBans={planner.ignorePathBans}
              plannerProfile={
                planner.routingEngine === 'badrouter' && planner.use.profile ? planner.profile.config : undefined
              }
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
                showSuggestions(response)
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
            originalProtection.actions.loadSuggestion(routeSuggestions[index], () => setRouteSuggestions(null))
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
          initialName={planner.loadedRoute?.name ?? planner.draftName}
          sportType={planner.sportType}
          subType={planner.subType}
          isElectric={planner.isElectric}
          onSave={planner.profile.saveRouteAsync}
          gpxSave={planner.profile.gpxSave}
          onSaved={handleSaveDialogSaved}
          onClose={handleSaveDialogClose}
        />
      )}

      {discardQuestion.isAsking && discardQuestion.mode === 'close' && (
        <ConfirmModal
          title={t('routePlanner.discard.title')}
          message={t('routePlanner.discard.message')}
          confirmLabel={t('routePlanner.discard.confirm')}
          cancelLabel={t('routePlanner.discard.keep')}
          onConfirm={discardQuestion.discard}
          onClose={discardQuestion.keep}
        />
      )}

      {discardQuestion.isAsking && discardQuestion.mode === 'switch' && (
        <ModalShell onClose={discardQuestion.keep} maxWidth="max-w-md" ariaLabelledBy={switchTitleId}>
          <div className="space-y-4">
            <h2 id={switchTitleId} className="text-lg font-semibold text-neutral-900 dark:text-neutral-100">
              {t('routePlanner.discard.switchTitle')}
            </h2>
            <p className="text-sm text-neutral-600 dark:text-neutral-400">{t('routePlanner.discard.switchMessage')}</p>
            {switchReasonText && (
              <p className="rounded-lg border border-neutral-200 dark:border-neutral-700 bg-neutral-50 dark:bg-neutral-800/50 px-3 py-2 text-xs text-neutral-700 dark:text-neutral-300">
                {switchReasonText}
              </p>
            )}
            <div className="flex flex-wrap justify-end gap-2 pt-2">
              <button
                type="button"
                onClick={discardQuestion.keep}
                className="cursor-pointer rounded-lg border border-neutral-300 dark:border-neutral-600 px-3 py-1.5 text-sm text-neutral-700 dark:text-neutral-300 hover:bg-neutral-100 dark:hover:bg-neutral-800 transition-colors"
              >
                {t('common.cancel')}
              </button>
              <button
                type="button"
                onClick={discardQuestion.discard}
                className="cursor-pointer rounded-lg border border-red-300 dark:border-red-800 px-3 py-1.5 text-sm font-medium text-red-700 dark:text-red-300 hover:bg-red-50 dark:hover:bg-red-950/40 transition-colors"
              >
                {t('routePlanner.discard.confirm')}
              </button>
              <button
                type="button"
                disabled={switchSaveDisabledReason !== null}
                onClick={() => void discardQuestion.saveAndSwitch()}
                className="cursor-pointer rounded-lg bg-accent-DEFAULT hover:bg-accent-600 px-3 py-1.5 text-sm font-medium text-white disabled:opacity-50 disabled:cursor-not-allowed transition-colors"
              >
                {t('routePlanner.save.save')}
              </button>
            </div>
          </div>
        </ModalShell>
      )}

      {originalPrompt?.kind === 'edit' && (
        <ConfirmModal
          title={
            originalPrompt.action === 'remove'
              ? t('routePlanner.originalProtection.removeTitle')
              : t('routePlanner.originalProtection.editTitle')
          }
          message={[
            originalPrompt.wholeRoute
              ? t('routePlanner.originalProtection.editWholeRoute')
              : t('routePlanner.originalProtection.editSections', {
                  count: originalPrompt.affectedCount,
                  distance: formatDistance(originalPrompt.affectedDistanceM),
                }),
            t('routePlanner.originalProtection.editCancelHint'),
          ]}
          confirmLabel={
            originalPrompt.action === 'remove'
              ? t('routePlanner.originalProtection.confirmRemove')
              : t('routePlanner.originalProtection.confirmReplace')
          }
          cancelLabel={t('common.cancel')}
          onConfirm={originalProtection.confirm}
          onClose={originalProtection.cancel}
        />
      )}

      {originalPrompt?.kind === 'save' && (
        <ConfirmModal
          title={t('routePlanner.originalProtection.saveTitle')}
          message={[
            originalPrompt.wholeRoute
              ? t('routePlanner.originalProtection.saveWholeRoute')
              : t('routePlanner.originalProtection.saveSections', { count: originalPrompt.affectedCount }),
            originalPrompt.beforeSwitch
              ? t('routePlanner.originalProtection.saveSwitchNotice')
              : t('routePlanner.originalProtection.saveUndoCopyNotice'),
          ]}
          confirmLabel={t('routePlanner.originalProtection.confirmSave')}
          cancelLabel={t('common.cancel')}
          onConfirm={originalProtection.confirm}
          onClose={originalProtection.cancel}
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
  // Surfaces and way types are worth showing without elevations too.
  if (!plannerActive || !planner.segments.some(segment => segment.geometry)) return null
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
