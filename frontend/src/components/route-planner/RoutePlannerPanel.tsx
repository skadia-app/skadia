import { bikeProfile } from '@/hooks/routePlanner/pathBans'
import { PathBanResult } from './PathBanResult'
import { gpxSaveMessage } from './gpxSaveMessage'
import { memo, useMemo, useState, useCallback, useLayoutEffect, useRef } from 'react'
import { AlertTriangle } from 'lucide-react'
import { useMutation, useQueryClient } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import type { RouteWaypoint, RouteSegment, PlannedRoute } from '@/api/routes'
import { useToast } from '@/lib/toast'
import { useModal } from '@/lib/modal'
import type { ProfileConfig } from '@/lib/routingProfiles'
import {
  effectiveProfile,
  routingValues,
  sameProfile,
  SNAP_DISTANCE_LIMITS,
  withProfileValue,
} from '@/lib/routingProfiles'
import { useRoutingProfileDefaults } from '@/hooks/useRoutingProfileDefaults'
import { extractElevationProfile, isDrawn } from '@/hooks/routePlanner/geometry'
import { isGpxOriginal, segmentLengthM } from '@/hooks/routePlanner/routeAxis'
import { fmtDurationMin } from '@/lib/format'
import { useUnitFormatters } from '@/lib/useUnitFormatters'
import { ferryMeters } from '@/lib/routeSurfaceAggregation'
import type { RouteCalculationError, SegmentKey } from '@/hooks/useRoutePlanner'
import type { GpxSaveBlockReason } from '@/hooks/routePlanner/routePayload'
import ProfileEditor from './ProfileEditor'
import RouteFailureNotice from './RouteFailureNotice'
import { useSliderValue } from './useSliderValue'
import {
  profileConfigForEntry,
  ROUTING_PROFILES_QUERY_KEY,
  systemProfileFor,
  usePlannerProfileChoices,
} from './usePlannerProfileChoices'
import { UndoRedoButtons, type UndoControls } from '@/components/shared/UndoRedoButtons'
import {
  createProfile,
  deleteProfile,
  importProfiles,
  exportProfileUrl,
  type RoutingProfileEntry,
} from '@/api/routingProfiles'
import { apiDownload } from '@/api/client'
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuTrigger } from '@/components/ui/dropdown-menu'

function GripIcon({ dragging }: { dragging?: boolean }) {
  return (
    <svg
      className={`w-4 h-4 text-neutral-400 dark:text-neutral-500 flex-shrink-0 ${dragging ? 'cursor-grabbing' : 'cursor-grab'}`}
      viewBox="0 0 24 24"
      fill="currentColor"
    >
      <circle cx="9" cy="6" r="1.5" />
      <circle cx="15" cy="6" r="1.5" />
      <circle cx="9" cy="12" r="1.5" />
      <circle cx="15" cy="12" r="1.5" />
      <circle cx="9" cy="18" r="1.5" />
      <circle cx="15" cy="18" r="1.5" />
    </svg>
  )
}

function WaypointIcon({ type }: { type: RouteWaypoint['type'] }) {
  if (type === 'start') {
    return (
      <span className="inline-flex items-center justify-center w-5 h-5 rounded-full bg-green-500 text-white text-[9px] font-bold flex-shrink-0">
        S
      </span>
    )
  }
  if (type === 'end') {
    return (
      <span className="inline-flex items-center justify-center w-5 h-5 rounded-full bg-red-500 text-white text-[9px] font-bold flex-shrink-0">
        Z
      </span>
    )
  }
  return (
    <span className="inline-flex items-center justify-center w-5 h-5 rounded-full bg-accent-DEFAULT text-white text-[9px] font-bold flex-shrink-0">
      •
    </span>
  )
}

interface WaypointItemProps {
  waypoint: RouteWaypoint
  index: number
  total: number
  isDragging: boolean
  isDragOver: boolean
  onRemove: (id: string) => void
  /** Stable handler — receives (event, itemIndex). WaypointItem creates its own closure. */
  onDragStartAt: (e: React.DragEvent, index: number) => void
  /** Stable handler — receives (event, itemIndex). */
  onDragOverAt: (e: React.DragEvent, index: number) => void
  onDragLeave: () => void
  /** Stable handler — receives (event, itemIndex). */
  onDropAt: (e: React.DragEvent, index: number) => void
  onDragEnd: () => void
  segmentAfter?: RouteSegment
  /** The waypoint lies where the server has no routing data. */
  noRoutingData?: boolean
  formatDistanceCompact: (meters: number | null | undefined) => string
  formatElevation: (meters: number | null | undefined) => string
}

const WaypointItem = memo(function WaypointItem({
  waypoint,
  index,
  total,
  isDragging,
  isDragOver,
  onRemove,
  onDragStartAt,
  onDragOverAt,
  onDragLeave,
  onDropAt,
  onDragEnd,
  segmentAfter,
  noRoutingData = false,
  formatDistanceCompact,
  formatElevation,
}: WaypointItemProps) {
  const { t } = useTranslation()
  const partialClimb = useMemo(
    () =>
      segmentAfter &&
      isGpxOriginal(segmentAfter) &&
      (segmentAfter.elevation_gain > 0 || segmentAfter.elevation_loss > 0) &&
      extractElevationProfile(segmentAfter.elevation_profile)?.some(p => p.ele_m === null),
    [segmentAfter],
  )
  const label = waypoint.poi_name ?? `${waypoint.latlng[0].toFixed(4)}, ${waypoint.latlng[1].toFixed(4)}`

  // Per-item closures built inside the component — stable across parent re-renders
  // because the index-aware parent handlers are stable useCallback references.
  const handleDragStart = useCallback((e: React.DragEvent) => onDragStartAt(e, index), [onDragStartAt, index])
  const handleDragOver = useCallback((e: React.DragEvent) => onDragOverAt(e, index), [onDragOverAt, index])
  const handleDrop = useCallback((e: React.DragEvent) => onDropAt(e, index), [onDropAt, index])

  return (
    <div
      onDragOver={handleDragOver}
      onDragLeave={onDragLeave}
      onDrop={handleDrop}
      className={[
        'flex items-start gap-1.5 py-1 rounded transition-colors',
        isDragging ? 'opacity-40' : '',
        isDragOver ? 'bg-accent-100/40 dark:bg-accent-DEFAULT/10 ring-1 ring-accent-DEFAULT/30' : '',
      ]
        .filter(Boolean)
        .join(' ')}
    >
      {/* Grip handle for drag-to-reorder — always visible */}
      <div
        draggable
        onDragStart={handleDragStart}
        onDragEnd={onDragEnd}
        className="flex-shrink-0 pt-1"
        title={t('routePlanner.panel.moveWaypoint')}
      >
        <GripIcon dragging={isDragging} />
      </div>

      {/* Waypoint type indicator + connector line */}
      <div className="flex flex-col items-center gap-0.5">
        <WaypointIcon type={waypoint.type} />
        {index < total - 1 && <div className="w-px flex-1 min-h-[12px] bg-neutral-200 dark:bg-neutral-700 my-0.5" />}
      </div>

      {/* Content */}
      <div className="flex-1 min-w-0">
        <div className="flex items-center gap-1">
          <span className="text-xs text-neutral-700 dark:text-neutral-300 truncate flex-1" title={label}>
            {label}
          </span>
          {/* Remove button, always visible but visually quiet. */}
          {total > 2 && (
            <button
              onClick={() => onRemove(waypoint.id)}
              className="w-5 h-5 flex items-center justify-center text-neutral-300 hover:text-red-500 dark:text-neutral-600 dark:hover:text-red-400 transition-colors cursor-pointer flex-shrink-0"
              title={t('routePlanner.panel.removeWaypoint')}
            >
              <svg className="w-4 h-4" viewBox="0 0 20 20" fill="currentColor">
                <path d="M6.28 5.22a.75.75 0 00-1.06 1.06L8.94 10l-3.72 3.72a.75.75 0 101.06 1.06L10 11.06l3.72 3.72a.75.75 0 101.06-1.06L11.06 10l3.72-3.72a.75.75 0 00-1.06-1.06L10 8.94 6.28 5.22z" />
              </svg>
            </button>
          )}
        </div>

        {noRoutingData && (
          <div className="flex items-center gap-1 mt-0.5 text-[10px] text-amber-700 dark:text-amber-400">
            <AlertTriangle className="w-3 h-3 shrink-0" aria-hidden="true" />
            <span>{t('routePlanner.panel.waypointNoRoutingData')}</span>
          </div>
        )}

        {/* Segment info between waypoints */}
        {segmentAfter && (
          <div className="flex items-center gap-2 mt-0.5 text-[10px] text-neutral-400 dark:text-neutral-500">
            <span>{formatDistanceCompact(segmentLengthM(segmentAfter))}</span>
            {partialClimb && <span>{t('counting.partial')}</span>}
            {segmentAfter.elevation_gain > 0 && (
              <span className="text-green-600 dark:text-green-500">
                ↑{segmentAfter.elevation_estimated ? '~' : ''}
                {formatElevation(segmentAfter.elevation_gain)}
              </span>
            )}
            {segmentAfter.elevation_loss > 0 && (
              <span className="text-red-500 dark:text-red-400">
                ↓{segmentAfter.elevation_estimated ? '~' : ''}
                {formatElevation(segmentAfter.elevation_loss)}
              </span>
            )}
            <span
              className={`px-1 rounded text-[9px] font-medium ${
                isDrawn(segmentAfter)
                  ? 'bg-amber-100 dark:bg-amber-900/30 text-amber-700 dark:text-amber-400'
                  : 'bg-blue-100 dark:bg-blue-900/30 text-blue-700 dark:text-blue-400'
              }`}
            >
              {isDrawn(segmentAfter) ? t('routePlanner.panel.offroad') : t('routePlanner.panel.route')}
            </span>
          </div>
        )}
      </div>
    </div>
  )
})

export function buildCreateProfilePayload(
  name: string,
  profileConfig: ProfileConfig,
  currentBadRouterEntry?: RoutingProfileEntry,
) {
  const config = { ...routingValues(profileConfig) }
  const baseProfile = profileConfig.profile
  const predicates = profileConfig.predicates?.length ? profileConfig.predicates : currentBadRouterEntry?.predicates
  const modifierFilters = profileConfig.modifier_filters ?? currentBadRouterEntry?.modifier_filters ?? {}

  if (predicates?.length) {
    return {
      name,
      base_profile: baseProfile,
      predicates,
      modifier_filters: modifierFilters,
      config,
    }
  }

  return {
    name,
    base_profile: baseProfile,
    sport_types: profileConfig.sport_types ?? currentBadRouterEntry?.sport_types ?? [],
    config,
  }
}

export interface RoutePlannerPanelProps {
  // Current planning state (controlled from parent / MapPage)
  waypoints: RouteWaypoint[]
  segments: RouteSegment[]
  profileConfig: ProfileConfig
  substituteProfile?: boolean
  ignorePathBans?: boolean
  ignoredPathBansM?: number
  onTogglePathBans?: () => void
  showHeatmap: boolean
  // Routing engine
  routingEngine: 'badrouter' | 'brouter'
  brouterProfile: string
  badRouterAvailable: boolean
  routeSuggestionAvailable?: boolean
  onRoutingEngineChange: (engine: 'badrouter' | 'brouter') => void
  onBrouterProfileChange: (profile: string) => void
  // Stats (computed by parent from segments)
  totalDistanceM: number
  totalElevationGain: number
  totalElevationLoss: number
  estimatedTimeMin?: number
  // Callbacks
  onProfileChange: (config: ProfileConfig) => void
  onProfileDialogChange?: (open: boolean) => void
  onRemoveWaypoint: (id: string) => void
  onReorderWaypoints: (waypoints: RouteWaypoint[]) => void
  /** Draws the segment between two neighbouring waypoints offroad (also when routing it failed). */
  onMakeSegmentOffroad: (key: SegmentKey) => void
  onToggleHeatmap: (enabled: boolean) => void
  onClearRoute: () => void
  /** Left out while the panel is folded away. */
  undoControls?: UndoControls
  onSaveAsNew?: () => void
  onSave: () => void // opens RouteSaveDialog in parent
  onSuggest: () => void // opens RouteSuggestionDialog in parent
  onClose: () => void
  // Error state
  calculationError?: RouteCalculationError | null
  onClearError?: () => void
  onRetryFailedLegs: () => void
  // Optional: existing route being edited
  editingRoute?: PlannedRoute | null
  isSaving?: boolean
  /** False while lines or elevations are still to come: a saved gap would never be filled. */
  canSave: boolean
  gpxSaveError?: GpxSaveBlockReason | null
  lazyFillPendingSave?: boolean
}

function useSaveHints({
  hasRoute,
  canSave,
  isSaving,
  gpxSaveError,
  lazyFillPendingSave,
}: {
  hasRoute: boolean
  canSave: boolean
  isSaving: boolean
  gpxSaveError: GpxSaveBlockReason | null
  lazyFillPendingSave: boolean
}) {
  const { t } = useTranslation()
  const reason = gpxSaveMessage(gpxSaveError)
  const gpxBlockMessage = reason && hasRoute && !isSaving ? t(reason) : undefined
  const saveHint =
    hasRoute && !canSave && !isSaving
      ? (gpxBlockMessage ?? t('routePlanner.panel.saveWaits'))
      : lazyFillPendingSave
        ? t('routePlanner.panel.lazyFillSaveHint')
        : undefined

  return { gpxBlockMessage, saveHint }
}

function useProfileSelection(
  profileConfig: ProfileConfig,
  routingEngine: RoutePlannerPanelProps['routingEngine'],
  badRouterAvailable: boolean,
) {
  const { badRouterProfiles, customBadRouterProfiles, brouterOptions } = usePlannerProfileChoices()

  const selectedEntry = customBadRouterProfiles.find(p => p.id === profileConfig.profile_id)
  const currentBadRouterEntry = selectedEntry ?? systemProfileFor(badRouterProfiles, profileConfig.profile)

  const { data: profileDefaults } = useRoutingProfileDefaults(profileConfig.profile, badRouterAvailable)
  const adjusted =
    selectedEntry &&
    !sameProfile(routingValues(profileConfig), routingValues(profileConfigForEntry(selectedEntry)), profileDefaults)
  const canSaveProfile = Boolean(
    profileDefaults && (currentBadRouterEntry || profileConfig.predicates?.length || profileConfig.sport_types?.length),
  )
  return {
    showProfileEditor: routingEngine === 'badrouter' && badRouterAvailable,
    customBadRouterProfiles,
    brouterOptions,
    selectedEntry,
    currentBadRouterEntry,
    profileDefaults,
    adjusted,
    canSaveProfile,
  }
}

function CustomProfileButton({
  entry,
  selected,
  adjusted,
  onSelect,
}: {
  entry: RoutingProfileEntry
  selected: boolean
  adjusted?: boolean
  onSelect: (entry: RoutingProfileEntry) => void
}) {
  const { t } = useTranslation()
  return (
    <button
      aria-pressed={selected}
      onClick={() => onSelect(entry)}
      className={`flex-1 text-left px-2 py-1 rounded text-xs transition-colors cursor-pointer truncate ${
        selected
          ? 'bg-accent-DEFAULT/10 text-accent-DEFAULT font-medium'
          : 'text-neutral-700 dark:text-neutral-300 hover:bg-neutral-100 dark:hover:bg-neutral-800'
      }`}
      title={entry.name}
    >
      {entry.name}
      {selected && adjusted && <span className="ml-1">({t('routePlanner.panel.adjustedProfile')})</span>}
      {entry.source === 'filesystem' && (
        <span className="ml-1 text-[9px] text-neutral-400 dark:text-neutral-500">(fs)</span>
      )}
    </button>
  )
}

export default function RoutePlannerPanel({
  waypoints,
  segments,
  profileConfig,
  substituteProfile,
  ignorePathBans,
  ignoredPathBansM,
  onTogglePathBans,
  showHeatmap,
  routingEngine,
  brouterProfile,
  badRouterAvailable,
  routeSuggestionAvailable = badRouterAvailable,
  onRoutingEngineChange,
  onBrouterProfileChange,
  totalDistanceM,
  totalElevationGain,
  totalElevationLoss,
  estimatedTimeMin,
  onProfileChange,
  onProfileDialogChange,
  onRemoveWaypoint,
  onReorderWaypoints,
  onMakeSegmentOffroad,
  onToggleHeatmap,
  onClearRoute,
  undoControls,
  onSave,
  onSaveAsNew,
  onSuggest,
  onClose,
  calculationError,
  onClearError,
  onRetryFailedLegs,
  editingRoute,
  isSaving = false,
  canSave,
  gpxSaveError = null,
  lazyFillPendingSave = false,
}: RoutePlannerPanelProps) {
  const { t } = useTranslation()
  const { addToast } = useToast()
  const { openModal } = useModal()
  const { formatDistance, formatDistanceCompact, formatElevation } = useUnitFormatters()
  const queryClient = useQueryClient()
  const dragIndexRef = useRef<number | null>(null)
  const [draggingIndex, setDraggingIndex] = useState<number | null>(null)
  const [dragOverIndex, setDragOverIndex] = useState<number | null>(null)

  // ── Profile management state ───────────────────────────────────────────
  const [showSaveDialog, setShowSaveDialog] = useState(false)
  const [saveProfileName, setSaveProfileName] = useState('')
  const importInputRef = useRef<HTMLInputElement | null>(null)

  const {
    showProfileEditor,
    customBadRouterProfiles,
    brouterOptions,
    selectedEntry,
    currentBadRouterEntry,
    profileDefaults,
    adjusted,
    canSaveProfile,
  } = useProfileSelection(profileConfig, routingEngine, badRouterAvailable)
  useLayoutEffect(() => {
    if (!showProfileEditor || !showSaveDialog) return
    onProfileDialogChange?.(true)
    return () => onProfileDialogChange?.(false)
  }, [showProfileEditor, showSaveDialog, onProfileDialogChange])

  const snapThreshold = useSliderValue(effectiveProfile(profileConfig, profileDefaults).snap_threshold_m!, value =>
    onProfileChange(withProfileValue(profileConfig, 'snap_threshold_m', value, profileDefaults)),
  )

  // Mutations
  const createMutation = useMutation({
    mutationKey: ROUTING_PROFILES_QUERY_KEY,
    mutationFn: createProfile,
    onSuccess: () => {
      void queryClient.invalidateQueries({ queryKey: ROUTING_PROFILES_QUERY_KEY })
      setShowSaveDialog(false)
      setSaveProfileName('')
      addToast({ type: 'success', title: t('routePlanner.panel.profileSaved') })
    },
    onError: (err: Error) => {
      addToast({
        type: 'error',
        title: t('routePlanner.panel.profileSaveFailed'),
        message: err.message,
        duration: 0,
      })
    },
  })

  const deleteMutation = useMutation({
    mutationKey: ROUTING_PROFILES_QUERY_KEY,
    mutationFn: deleteProfile,
    onSuccess: () => {
      void queryClient.invalidateQueries({ queryKey: ROUTING_PROFILES_QUERY_KEY })
      addToast({ type: 'success', title: t('routePlanner.panel.profileDeleted') })
    },
    onError: (err: Error) => {
      addToast({
        type: 'error',
        title: t('routePlanner.panel.profileDeleteFailed'),
        message: err.message,
        duration: 0,
      })
    },
  })

  function handleSaveProfile() {
    const name = saveProfileName.trim()
    if (!badRouterAvailable || !name || !canSaveProfile) return
    // A saved profile holds all values, so later changes of the defaults do not affect it.
    const config = effectiveProfile(profileConfig, profileDefaults)
    createMutation.mutate(buildCreateProfilePayload(name, config, currentBadRouterEntry))
  }

  function handleSelectProfile(p: RoutingProfileEntry) {
    if (!badRouterAvailable) return
    onProfileChange(profileConfigForEntry(p))
  }

  async function handleExportProfile(id: string, name: string) {
    if (!badRouterAvailable) return
    try {
      const { blob, filename } = await apiDownload(exportProfileUrl(id))
      const url = URL.createObjectURL(blob)
      const a = document.createElement('a')
      a.href = url
      a.download = filename ?? `${name}.json`
      a.click()
      URL.revokeObjectURL(url)
    } catch (err) {
      addToast({
        type: 'error',
        title: t('routePlanner.panel.exportFailed'),
        message: String(err),
        duration: 0,
      })
    }
  }

  const importMutation = useMutation({ mutationKey: ROUTING_PROFILES_QUERY_KEY, mutationFn: importProfiles })

  async function handleImportFiles(files: FileList | null) {
    if (!badRouterAvailable) return
    if (!files || files.length === 0) return
    const fileArr = Array.from(files)
    try {
      const res = await importMutation.mutateAsync(fileArr)
      const failed = res.results.filter(r => !r.success)
      const succeeded = res.results.filter(r => r.success)
      if (succeeded.length > 0) {
        void queryClient.invalidateQueries({ queryKey: ROUTING_PROFILES_QUERY_KEY })
        addToast({
          type: 'success',
          title: t('routePlanner.panel.profilesImported', { count: succeeded.length }),
        })
      }
      if (failed.length > 0) {
        addToast({
          type: 'error',
          title: t('routePlanner.panel.profilesNotImported', { count: failed.length }),
          message: failed.map(f => `${f.name}: ${f.error ?? t('auth.errors.unknown_error')}`).join('\n'),
          duration: 0,
        })
      }
    } catch (err) {
      addToast({
        type: 'error',
        title: t('routePlanner.panel.importFailed'),
        message: String(err),
        duration: 0,
      })
    }
  }

  // The buttons of the notice disappear with it. Without a new place for the
  // focus, the keyboard would start over at the top of the page.
  const failureAreaRef = useRef<HTMLDivElement>(null)
  const keepFocusInPanel = () => failureAreaRef.current?.focus({ preventScroll: true })

  const hasRoute = waypoints.length >= 2
  const { gpxBlockMessage, saveHint } = useSaveHints({ hasRoute, canSave, isSaving, gpxSaveError, lazyFillPendingSave })

  const handleDragStart = useCallback((e: React.DragEvent, index: number) => {
    dragIndexRef.current = index
    setDraggingIndex(index)
    e.dataTransfer.effectAllowed = 'move'
    e.dataTransfer.setData('text/plain', String(index))
  }, [])

  const handleDragOver = useCallback((e: React.DragEvent, index: number) => {
    e.preventDefault()
    e.dataTransfer.dropEffect = 'move'
    if (dragIndexRef.current !== index) setDragOverIndex(index)
  }, [])

  const handleDragLeave = useCallback(() => {
    setDragOverIndex(null)
  }, [])

  const handleDrop = useCallback(
    (_e: React.DragEvent, dropIndex: number) => {
      const from = dragIndexRef.current
      if (from === null || from === dropIndex) {
        setDragOverIndex(null)
        return
      }
      const reordered = [...waypoints]
      const [moved] = reordered.splice(from, 1)
      reordered.splice(dropIndex, 0, moved)
      const reassigned = reordered.map((wp, i) => ({
        ...wp,
        type: i === 0 ? ('start' as const) : i === reordered.length - 1 ? ('end' as const) : ('via' as const),
      }))
      onReorderWaypoints(reassigned)
      setDragOverIndex(null)
    },
    [waypoints, onReorderWaypoints],
  )

  const handleDragEnd = useCallback(() => {
    dragIndexRef.current = null
    setDraggingIndex(null)
    setDragOverIndex(null)
  }, [])

  const handleClear = useCallback(() => {
    if (waypoints.length > 0) {
      onClearRoute()
    }
  }, [waypoints.length, onClearRoute])

  // A time the user entered may well include the crossing.
  const ferryM = editingRoute?.time_override ? 0 : ferryMeters(segments)
  const anyElevationEstimated = segments.some(s => s.elevation_estimated === true)

  // Waypoints in a place without routing data, marked in the list.
  const noRoutingDataIds = new Set(
    calculationError?.kind === 'routing' && calculationError.status === 'no_data'
      ? calculationError.noDataWaypointIds
      : [],
  )

  // Find the segment between waypoint[i] and waypoint[i+1]
  function segmentAfterWaypoint(waypoint: RouteWaypoint, index: number): RouteSegment | undefined {
    if (index >= waypoints.length - 1) return undefined
    const nextWaypoint = waypoints[index + 1]
    return segments.find(s => s.from_waypoint === waypoint.id && s.to_waypoint === nextWaypoint.id)
  }

  return (
    <div className="h-full flex flex-col border-r border-neutral-200 dark:border-neutral-800 bg-white dark:bg-neutral-900">
      <div className="flex flex-col overflow-hidden flex-1 min-h-0">
        {/* Header */}
        <div className="flex items-center justify-between px-4 py-2.5 border-b border-neutral-100 dark:border-neutral-800 flex-shrink-0">
          <div className="flex items-center gap-2 flex-1 min-w-0">
            {/* Route icon */}
            <svg className="w-4 h-4 text-accent-DEFAULT flex-shrink-0" viewBox="0 0 20 20" fill="currentColor">
              <path
                fillRule="evenodd"
                d="M12.207 2.232a.75.75 0 00.025 1.06l4.146 3.958H6.375a5.375 5.375 0 000 10.75H9.75a.75.75 0 000-1.5H6.375a3.875 3.875 0 010-7.75h10.003l-4.146 3.957a.75.75 0 001.036 1.085l5.5-5.25a.75.75 0 000-1.085l-5.5-5.25a.75.75 0 00-1.061.025z"
                clipRule="evenodd"
              />
            </svg>
            <span
              className="text-sm font-medium text-neutral-900 dark:text-neutral-100 truncate"
              title={editingRoute?.name}
            >
              {editingRoute
                ? t('routePlanner.panel.editingRoute', { name: editingRoute.name })
                : t('routePlanner.panel.planRoute')}
            </span>
          </div>
          {/* Next to the open panel, a narrow map has no room for them. */}
          {undoControls && (
            <UndoRedoButtons
              {...undoControls}
              className="ml-2 flex-shrink-0 border-0 [@media(width>=40rem)_and_(height>=30rem)]:hidden"
            />
          )}
          <button
            onClick={onClose}
            className="ml-2 text-neutral-400 hover:text-neutral-600 dark:hover:text-neutral-200 cursor-pointer flex-shrink-0"
            title={t('routePlanner.panel.close')}
          >
            <svg className="w-4 h-4" viewBox="0 0 20 20" fill="currentColor">
              <path d="M6.28 5.22a.75.75 0 00-1.06 1.06L8.94 10l-3.72 3.72a.75.75 0 101.06 1.06L10 11.06l3.72 3.72a.75.75 0 101.06-1.06L11.06 10l3.72-3.72a.75.75 0 00-1.06-1.06L10 8.94 6.28 5.22z" />
            </svg>
          </button>
        </div>

        <div className="flex flex-col overflow-y-auto min-h-0">
          {/* Routing engine toggle */}
          <div className="px-3 pt-2.5 pb-1.5 border-b border-neutral-100 dark:border-neutral-800">
            <div className="flex items-center gap-1 p-0.5 rounded-lg bg-neutral-100 dark:bg-neutral-800">
              {badRouterAvailable && (
                <button
                  onClick={() => onRoutingEngineChange('badrouter')}
                  className={`flex-1 px-2 py-1 rounded-md text-xs font-medium transition-colors cursor-pointer ${
                    routingEngine === 'badrouter'
                      ? 'bg-accent-DEFAULT text-white shadow-sm'
                      : 'bg-transparent text-neutral-600 dark:text-neutral-400 hover:text-neutral-800 dark:hover:text-neutral-200'
                  }`}
                >
                  BadRouter
                </button>
              )}
              <button
                onClick={() => onRoutingEngineChange('brouter')}
                className={`flex-1 px-2 py-1 rounded-md text-xs font-medium transition-colors cursor-pointer ${
                  routingEngine === 'brouter'
                    ? 'bg-accent-DEFAULT text-white shadow-sm'
                    : 'bg-transparent text-neutral-600 dark:text-neutral-400 hover:text-neutral-800 dark:hover:text-neutral-200'
                }`}
              >
                BRouter
              </button>
            </div>
          </div>

          {substituteProfile && (
            <p role="status" className="px-3 py-2 text-xs text-amber-800 dark:text-amber-200">
              {t('routePlanner.panel.substituteProfile')}
            </p>
          )}
          {/* Profile editor (BadRouter) or BRouter profile selector */}
          {showProfileEditor ? (
            <>
              {/* Hidden file input for import */}
              <input
                ref={importInputRef}
                type="file"
                accept=".json,application/json"
                multiple
                className="hidden"
                onChange={e => {
                  void handleImportFiles(e.target.files)
                  e.target.value = ''
                }}
              />

              {/* Gear menu for profile management actions */}
              <div className="px-3 py-1.5 border-b border-neutral-100 dark:border-neutral-800 flex items-center justify-end">
                <DropdownMenu>
                  <DropdownMenuTrigger asChild>
                    <button
                      title={t('routePlanner.panel.profileManagement')}
                      className="p-1 rounded text-neutral-400 dark:text-neutral-500 hover:bg-neutral-100 dark:hover:bg-neutral-800 hover:text-neutral-600 dark:hover:text-neutral-300 transition-colors cursor-pointer"
                    >
                      <svg
                        className="w-4 h-4"
                        viewBox="0 0 24 24"
                        fill="none"
                        stroke="currentColor"
                        strokeWidth="2"
                        strokeLinecap="round"
                        strokeLinejoin="round"
                      >
                        <path d="M12.22 2h-.44a2 2 0 0 0-2 2v.18a2 2 0 0 1-1 1.73l-.43.25a2 2 0 0 1-2 0l-.15-.08a2 2 0 0 0-2.73.73l-.22.38a2 2 0 0 0 .73 2.73l.15.1a2 2 0 0 1 1 1.72v.51a2 2 0 0 1-1 1.74l-.15.09a2 2 0 0 0-.73 2.73l.22.38a2 2 0 0 0 2.73.73l.15-.08a2 2 0 0 1 2 0l.43.25a2 2 0 0 1 1 1.73V20a2 2 0 0 0 2 2h.44a2 2 0 0 0 2-2v-.18a2 2 0 0 1 1-1.73l.43-.25a2 2 0 0 1 2 0l.15.08a2 2 0 0 0 2.73-.73l.22-.39a2 2 0 0 0-.73-2.73l-.15-.08a2 2 0 0 1-1-1.74v-.5a2 2 0 0 1 1-1.74l.15-.09a2 2 0 0 0 .73-2.73l-.22-.38a2 2 0 0 0-2.73-.73l-.15.08a2 2 0 0 1-2 0l-.43-.25a2 2 0 0 1-1-1.73V4a2 2 0 0 0-2-2z" />
                        <circle cx="12" cy="12" r="3" />
                      </svg>
                    </button>
                  </DropdownMenuTrigger>
                  <DropdownMenuContent align="end">
                    <DropdownMenuItem onClick={() => onProfileChange({ profile: profileConfig.profile })}>
                      <svg className="w-3.5 h-3.5 flex-shrink-0" viewBox="0 0 20 20" fill="currentColor">
                        <path
                          fillRule="evenodd"
                          d="M15.312 11.424a5.5 5.5 0 01-9.201 2.466l-.312-.311h2.433a.75.75 0 000-1.5H4.28a.75.75 0 00-.75.75v3.955a.75.75 0 001.5 0v-2.146l.312.31a7 7 0 0011.712-3.138.75.75 0 00-1.449-.386zm-10.624-2.85a5.5 5.5 0 019.201-2.466l.312.311h-2.433a.75.75 0 000 1.5h3.952a.75.75 0 00.75-.75V3.214a.75.75 0 00-1.5 0v2.146l-.312-.31A7 7 0 003.244 8.188a.75.75 0 001.449.386z"
                          clipRule="evenodd"
                        />
                      </svg>
                      {t('routePlanner.panel.resetToDefault')}
                    </DropdownMenuItem>
                    <DropdownMenuItem
                      disabled={!canSaveProfile}
                      onClick={() => {
                        setSaveProfileName('')
                        setShowSaveDialog(true)
                      }}
                    >
                      <svg className="w-3.5 h-3.5 flex-shrink-0" viewBox="0 0 20 20" fill="currentColor">
                        <path d="M3.75 3A1.75 1.75 0 002 4.75v10.5c0 .966.784 1.75 1.75 1.75h12.5A1.75 1.75 0 0018 15.25v-8.5A1.75 1.75 0 0016.25 5H15V3.75A1.75 1.75 0 0013.25 2h-3.5A1.75 1.75 0 008 3.75V5H4.75A1.75 1.75 0 003.75 3zm4.75.75A.25.25 0 018.75 4h2.5a.25.25 0 01.25.25V5h-3.5V3.75z" />
                      </svg>
                      {t('routePlanner.panel.saveProfileAction')}
                    </DropdownMenuItem>
                    <DropdownMenuItem onClick={() => importInputRef.current?.click()}>
                      <svg className="w-3.5 h-3.5 flex-shrink-0" viewBox="0 0 20 20" fill="currentColor">
                        <path
                          fillRule="evenodd"
                          d="M3 17a1 1 0 011-1h12a1 1 0 110 2H4a1 1 0 01-1-1zm3.293-7.707a1 1 0 011.414 0L9 10.586V3a1 1 0 112 0v7.586l1.293-1.293a1 1 0 111.414 1.414l-3 3a1 1 0 01-1.414 0l-3-3a1 1 0 010-1.414z"
                          clipRule="evenodd"
                        />
                      </svg>
                      {t('routePlanner.panel.importProfileAction')}
                    </DropdownMenuItem>
                    {currentBadRouterEntry && (
                      <DropdownMenuItem
                        onClick={() => void handleExportProfile(currentBadRouterEntry.id, currentBadRouterEntry.name)}
                      >
                        <svg className="w-3.5 h-3.5 flex-shrink-0" viewBox="0 0 20 20" fill="currentColor">
                          <path
                            fillRule="evenodd"
                            d="M3 17a1 1 0 011-1h12a1 1 0 110 2H4a1 1 0 01-1-1zm3.293-9.707a1 1 0 000 1.414L9 11.414V3a1 1 0 112 0v8.414l2.707-2.707a1 1 0 111.414 1.414l-4.414 4.414a1 1 0 01-1.414 0L4.293 8.707a1 1 0 010-1.414z"
                            clipRule="evenodd"
                          />
                        </svg>
                        {t('routePlanner.panel.exportProfileAction')}
                      </DropdownMenuItem>
                    )}
                  </DropdownMenuContent>
                </DropdownMenu>
              </div>

              {/* BadRouter: user/filesystem profiles list (editable entries) */}
              {customBadRouterProfiles.length > 0 && (
                <div className="px-3 py-2 border-b border-neutral-100 dark:border-neutral-800">
                  <div className="text-[10px] text-neutral-400 dark:text-neutral-500 uppercase tracking-wide mb-1.5">
                    {t('routePlanner.panel.customProfiles')}
                  </div>
                  <div className="space-y-1">
                    {customBadRouterProfiles.map(p => (
                      <div key={p.id} className="flex items-center gap-1.5">
                        <CustomProfileButton
                          entry={p}
                          selected={selectedEntry === p}
                          adjusted={adjusted}
                          onSelect={handleSelectProfile}
                        />
                        {/* Export */}
                        <button
                          onClick={() => void handleExportProfile(p.id, p.name)}
                          title={t('routePlanner.panel.exportProfileAction')}
                          className="text-neutral-300 dark:text-neutral-600 hover:text-accent-DEFAULT dark:hover:text-accent-DEFAULT transition-colors cursor-pointer flex-shrink-0"
                        >
                          <svg className="w-3.5 h-3.5" viewBox="0 0 20 20" fill="currentColor">
                            <path
                              fillRule="evenodd"
                              d="M3 17a1 1 0 011-1h12a1 1 0 110 2H4a1 1 0 01-1-1zm3.293-9.707a1 1 0 000 1.414L9 11.414V3a1 1 0 112 0v8.414l2.707-2.707a1 1 0 111.414 1.414l-4.414 4.414a1 1 0 01-1.414 0L4.293 8.707a1 1 0 010-1.414z"
                              clipRule="evenodd"
                            />
                          </svg>
                        </button>
                        {/* Delete — editable profiles only (not system or filesystem) */}
                        {p.editable && (
                          <button
                            onClick={() => {
                              openModal({
                                title: t('routePlanner.panel.deleteProfileConfirmTitle'),
                                message: t('routePlanner.panel.deleteProfileConfirmMessage', { name: p.name }),
                                buttons: [
                                  {
                                    label: t('routePlanner.panel.cancel'),
                                    variant: 'default',
                                    onClick: () => {},
                                  },
                                  {
                                    label: t('routePlanner.panel.delete'),
                                    variant: 'destructive',
                                    onClick: () => deleteMutation.mutate(p.id),
                                  },
                                ],
                              })
                            }}
                            title={t('routePlanner.panel.deleteProfileAction')}
                            className="text-neutral-300 dark:text-neutral-600 hover:text-red-500 dark:hover:text-red-400 transition-colors cursor-pointer flex-shrink-0"
                          >
                            <svg className="w-3.5 h-3.5" viewBox="0 0 20 20" fill="currentColor">
                              <path
                                fillRule="evenodd"
                                d="M8.75 1A2.75 2.75 0 006 3.75v.443c-.795.077-1.584.176-2.365.298a.75.75 0 10.23 1.482l.149-.022.841 10.518A2.75 2.75 0 007.596 19h4.807a2.75 2.75 0 002.742-2.53l.841-10.519.149.023a.75.75 0 00.23-1.482A41.03 41.03 0 0014 4.193V3.75A2.75 2.75 0 0011.25 1h-2.5zM10 11.25a.75.75 0 01.75.75v2a.75.75 0 01-1.5 0v-2a.75.75 0 01.75-.75zM7.75 12a.75.75 0 00-1.5 0v2a.75.75 0 001.5 0v-2zm4 .75a.75.75 0 01.75-.75.75.75 0 01.75.75v2a.75.75 0 01-1.5 0v-2z"
                                clipRule="evenodd"
                              />
                            </svg>
                          </button>
                        )}
                      </div>
                    ))}
                  </div>
                </div>
              )}

              <ProfileEditor config={profileConfig} onChange={onProfileChange} />

              {/* Save-as dialog (inline, below profile tabs) */}
              {showSaveDialog && (
                <div className="px-3 py-2.5 border-b border-neutral-100 dark:border-neutral-800 bg-neutral-50 dark:bg-neutral-800/50">
                  <div className="text-[10px] text-neutral-500 dark:text-neutral-400 uppercase tracking-wide mb-1.5">
                    {t('routePlanner.panel.saveProfileTitle')}
                  </div>
                  <div className="flex gap-1.5">
                    <input
                      type="text"
                      placeholder={t('routePlanner.panel.profileNamePlaceholder')}
                      value={saveProfileName}
                      onChange={e => setSaveProfileName(e.target.value)}
                      onKeyDown={e => {
                        if (e.key === 'Enter') handleSaveProfile()
                        else if (e.key === 'Escape') setShowSaveDialog(false)
                      }}
                      autoFocus
                      className="flex-1 text-xs rounded-md border border-neutral-200 dark:border-neutral-700 bg-white dark:bg-neutral-900 text-neutral-800 dark:text-neutral-200 px-2 py-1.5 focus:outline-none focus:ring-1 focus:ring-accent-DEFAULT"
                    />
                    <button
                      onClick={handleSaveProfile}
                      disabled={!saveProfileName.trim() || !canSaveProfile || createMutation.isPending}
                      className="px-2.5 py-1.5 rounded-md bg-accent-DEFAULT text-white text-xs font-medium hover:bg-accent-600 disabled:opacity-50 disabled:cursor-not-allowed cursor-pointer transition-colors"
                    >
                      OK
                    </button>
                    <button
                      onClick={() => setShowSaveDialog(false)}
                      className="px-2.5 py-1.5 rounded-md border border-neutral-200 dark:border-neutral-700 text-neutral-500 text-xs hover:bg-neutral-100 dark:hover:bg-neutral-700 cursor-pointer transition-colors"
                    >
                      {t('routePlanner.panel.cancelShort')}
                    </button>
                  </div>
                </div>
              )}
              {!substituteProfile && bikeProfile(profileConfig.profile) && onTogglePathBans && (
                <div className="border-t border-neutral-100 px-3 dark:border-neutral-800">
                  <label className="flex min-h-11 items-center gap-2 text-xs text-neutral-700 dark:text-neutral-300 cursor-pointer">
                    <input
                      type="checkbox"
                      className="size-4 shrink-0 accent-accent-DEFAULT focus-visible:ring-2 focus-visible:ring-accent-DEFAULT"
                      checked={!!ignorePathBans}
                      onChange={onTogglePathBans}
                    />
                    {t('routePlanner.pathBans.label')}
                  </label>
                </div>
              )}
              {/* Offroad snap threshold (BadRouter only) */}
              <div className="px-3 py-2 border-t border-neutral-100 dark:border-neutral-800">
                <div className="space-y-1">
                  <div className="flex items-center justify-between">
                    <span className="text-xs text-neutral-700 dark:text-neutral-300">
                      {t('routePlanner.panel.offroadThreshold')}
                    </span>
                    <span className="text-xs font-mono text-neutral-500 dark:text-neutral-400 tabular-nums">
                      {formatDistanceCompact(snapThreshold.value)}
                    </span>
                  </div>
                  <input
                    type="range"
                    {...SNAP_DISTANCE_LIMITS}
                    step={10}
                    value={snapThreshold.value}
                    {...snapThreshold.handlers}
                    className="w-full h-1.5 rounded-full appearance-none cursor-pointer accent-[var(--color-accent-DEFAULT,#F97316)] bg-neutral-200 dark:bg-neutral-700"
                  />
                  <p className="text-[10px] text-neutral-400 dark:text-neutral-500 leading-snug">
                    {t('routePlanner.panel.offroadThresholdDescription')}
                  </p>
                </div>
              </div>
            </>
          ) : (
            <div className="px-3 py-2 border-b border-neutral-100 dark:border-neutral-800">
              <label className="block text-[10px] text-neutral-400 dark:text-neutral-500 uppercase tracking-wide mb-1">
                {t('routePlanner.panel.profile')}
              </label>
              <select
                value={brouterProfile}
                onChange={e => onBrouterProfileChange(e.target.value)}
                className="w-full text-xs rounded-md border border-neutral-200 dark:border-neutral-700 bg-white dark:bg-neutral-800 text-neutral-800 dark:text-neutral-200 px-2 py-1.5 focus:outline-none focus:ring-1 focus:ring-accent-DEFAULT cursor-pointer"
              >
                {brouterOptions.map(p => (
                  <option key={p.value} value={p.value}>
                    {p.label}
                  </option>
                ))}
              </select>
            </div>
          )}

          {/* Waypoint list */}
          <div className="px-3 pt-2 pb-1">
            {waypoints.length === 0 ? (
              <div className="text-xs text-neutral-400 dark:text-neutral-500 text-center py-4">
                {t('routePlanner.panel.setWaypointsHint')}
              </div>
            ) : (
              <div className="space-y-0">
                {waypoints.map((wp, i) => (
                  <WaypointItem
                    key={wp.id}
                    waypoint={wp}
                    index={i}
                    total={waypoints.length}
                    isDragging={draggingIndex === i}
                    isDragOver={dragOverIndex === i}
                    onRemove={onRemoveWaypoint}
                    onDragStartAt={handleDragStart}
                    onDragOverAt={handleDragOver}
                    onDragLeave={handleDragLeave}
                    onDropAt={handleDrop}
                    onDragEnd={handleDragEnd}
                    segmentAfter={segmentAfterWaypoint(wp, i)}
                    noRoutingData={noRoutingDataIds.has(wp.id)}
                    formatDistanceCompact={formatDistanceCompact}
                    formatElevation={formatElevation}
                  />
                ))}
              </div>
            )}
          </div>

          {/* Why the last route calculation failed */}
          <div ref={failureAreaRef} tabIndex={-1} className="outline-none">
            {calculationError && (
              <RouteFailureNotice
                error={calculationError}
                waypoints={waypoints}
                segments={segments}
                onMakeSegmentOffroad={key => {
                  keepFocusInPanel()
                  onMakeSegmentOffroad(key)
                }}
                onRetry={() => {
                  keepFocusInPanel()
                  onRetryFailedLegs()
                }}
                onDismiss={() => {
                  keepFocusInPanel()
                  onClearError?.()
                }}
                badRouterAvailable={badRouterAvailable}
              />
            )}
          </div>
        </div>

        {/* ── Fixed lower area (stats + buttons) ────────────────────────── */}
        <div className="flex-shrink-0 border-t border-neutral-100 dark:border-neutral-800">
          {ignorePathBans && (
            <div role="status" className="mx-3 mt-2">
              <PathBanResult metres={ignoredPathBansM} />
            </div>
          )}
          {/* Route statistics */}
          {hasRoute && (
            <div className="mx-3 mt-2 mb-2 rounded-lg bg-neutral-50 dark:bg-neutral-800/60 px-3 py-2 grid grid-cols-2 gap-x-4 gap-y-1">
              <div>
                <div className="text-[10px] text-neutral-400 dark:text-neutral-500 uppercase tracking-wide">
                  {t('routePlanner.panel.distance')}
                </div>
                <div className="text-sm font-semibold text-neutral-800 dark:text-neutral-100">
                  {formatDistance(totalDistanceM)}
                </div>
              </div>
              <div>
                <div className="text-[10px] text-neutral-400 dark:text-neutral-500 uppercase tracking-wide">
                  {t('routePlanner.panel.estimatedTime')}
                </div>
                <div className="text-sm font-semibold text-neutral-800 dark:text-neutral-100">
                  {estimatedTimeMin != null ? fmtDurationMin(estimatedTimeMin) : '—'}
                </div>
              </div>
              {ferryM > 0 && (
                <p className="col-span-2 text-xs text-neutral-600 dark:text-neutral-300">
                  {t('routePlanner.panel.ferryNote', { distance: formatDistanceCompact(ferryM) })}
                </p>
              )}
              <div>
                <div className="text-[10px] text-green-600 dark:text-green-500 uppercase tracking-wide">
                  {t('routePlanner.panel.ascent')}
                </div>
                <div className="text-sm font-semibold text-green-700 dark:text-green-400">
                  {totalElevationGain > 0
                    ? `↑ ${anyElevationEstimated ? '~' : ''}${formatElevation(totalElevationGain)}`
                    : '—'}
                </div>
              </div>
              <div>
                <div className="text-[10px] text-red-500 dark:text-red-400 uppercase tracking-wide">
                  {t('routePlanner.panel.descent')}
                </div>
                <div className="text-sm font-semibold text-red-600 dark:text-red-400">
                  {totalElevationLoss > 0
                    ? `↓ ${anyElevationEstimated ? '~' : ''}${formatElevation(totalElevationLoss)}`
                    : '—'}
                </div>
              </div>
            </div>
          )}

          {/* Heatmap toggle */}
          <div className="px-3 py-2 flex items-center justify-between">
            <label className="flex items-center gap-2 cursor-pointer select-none">
              <button
                role="switch"
                aria-checked={showHeatmap}
                onClick={() => onToggleHeatmap(!showHeatmap)}
                className={`relative inline-flex h-5 w-9 flex-shrink-0 cursor-pointer rounded-full border-2 border-transparent transition-colors duration-200 focus:outline-none ${
                  showHeatmap ? 'bg-accent-DEFAULT' : 'bg-neutral-300 dark:bg-neutral-600'
                }`}
              >
                <span
                  className={`pointer-events-none inline-block h-4 w-4 transform rounded-full bg-white shadow ring-0 transition duration-200 ${
                    showHeatmap ? 'translate-x-4' : 'translate-x-0'
                  }`}
                />
              </button>
              <span className="text-xs text-neutral-600 dark:text-neutral-400">
                {t('routePlanner.panel.showHeatmap')}
              </span>
            </label>
          </div>

          {/* Action buttons */}
          <div className="px-3 pb-3 pt-1 space-y-2">
            {gpxBlockMessage && (
              <div
                role="alert"
                className="flex items-start gap-2 rounded-lg border border-amber-200 dark:border-amber-800 bg-amber-50 dark:bg-amber-950/30 px-2.5 py-2 text-xs text-amber-800 dark:text-amber-200"
              >
                <AlertTriangle className="h-4 w-4 shrink-0 mt-0.5" aria-hidden="true" />
                <span>{gpxBlockMessage}</span>
              </div>
            )}
            {/* Suggest route button */}
            {routeSuggestionAvailable && (
              <button
                onClick={onSuggest}
                className="w-full flex items-center justify-center gap-1.5 px-3 py-2 rounded-lg border border-accent-DEFAULT text-accent-DEFAULT hover:bg-accent-100 dark:hover:bg-accent-DEFAULT/10 text-xs font-medium transition-colors cursor-pointer"
              >
                <svg className="w-4 h-4" viewBox="0 0 20 20" fill="currentColor">
                  <path d="M10.75 4.75a.75.75 0 00-1.5 0v4.5h-4.5a.75.75 0 000 1.5h4.5v4.5a.75.75 0 001.5 0v-4.5h4.5a.75.75 0 000-1.5h-4.5v-4.5z" />
                </svg>
                {t('routePlanner.suggestion.submit')}
              </button>
            )}

            {onSaveAsNew && (
              <button
                type="button"
                onClick={onSaveAsNew}
                disabled={isSaving}
                className="w-full cursor-pointer rounded-lg border border-accent-DEFAULT px-3 py-2 text-xs font-medium text-accent-DEFAULT hover:bg-accent-100 disabled:opacity-50 dark:hover:bg-accent-DEFAULT/10"
              >
                {t('routePlanner.originalProtection.saveAsNew')}
              </button>
            )}
            {/* Save / Clear row */}
            <div className="flex gap-2">
              <button
                onClick={onSave}
                disabled={!canSave}
                className={[
                  'flex-1 flex items-center justify-center gap-1.5 px-3 py-2 rounded-lg bg-accent-DEFAULT text-white hover:bg-accent-600 disabled:opacity-40 disabled:cursor-not-allowed text-xs font-medium transition-colors cursor-pointer',
                  lazyFillPendingSave && !isSaving ? 'ring-2 ring-amber-400 animate-pulse' : '',
                ].join(' ')}
                title={saveHint}
              >
                {isSaving ? (
                  <>
                    <svg className="w-3.5 h-3.5 animate-spin" viewBox="0 0 24 24" fill="none">
                      <circle className="opacity-25" cx="12" cy="12" r="10" stroke="currentColor" strokeWidth="4" />
                      <path
                        className="opacity-75"
                        fill="currentColor"
                        d="M4 12a8 8 0 018-8V0C5.373 0 0 5.373 0 12h4z"
                      />
                    </svg>
                    {t('routePlanner.panel.saving')}
                  </>
                ) : (
                  <>
                    <svg className="w-3.5 h-3.5" viewBox="0 0 20 20" fill="currentColor">
                      <path d="M3.75 3A1.75 1.75 0 002 4.75v10.5c0 .966.784 1.75 1.75 1.75h12.5A1.75 1.75 0 0018 15.25v-8.5A1.75 1.75 0 0016.25 5H15V3.75A1.75 1.75 0 0013.25 2h-3.5A1.75 1.75 0 008 3.75V5H4.75A1.75 1.75 0 003.75 3H3.75zm4.75.75A.25.25 0 018.75 4h2.5a.25.25 0 01.25.25V5h-3.5V3.75zm3.25 7.5a.75.75 0 01-.75.75H9.75a.75.75 0 010-1.5H11v-1.25a.75.75 0 011.5 0v1.5z" />
                    </svg>
                    {editingRoute ? t('routePlanner.panel.update') : t('routePlanner.panel.save')}
                    {lazyFillPendingSave && (
                      <span className="ml-0.5 w-1.5 h-1.5 rounded-full bg-amber-300 shrink-0" aria-hidden="true" />
                    )}
                  </>
                )}
              </button>

              <button
                onClick={handleClear}
                disabled={waypoints.length === 0}
                className="px-3 py-2 rounded-lg border border-neutral-200 dark:border-neutral-700 text-neutral-500 dark:text-neutral-400 hover:border-red-300 hover:text-red-500 dark:hover:border-red-700 dark:hover:text-red-400 disabled:opacity-40 disabled:cursor-not-allowed text-xs font-medium transition-colors cursor-pointer"
                title={t('routePlanner.panel.clearRoute')}
              >
                <svg className="w-3.5 h-3.5" viewBox="0 0 20 20" fill="currentColor">
                  <path
                    fillRule="evenodd"
                    d="M8.75 1A2.75 2.75 0 006 3.75v.443c-.795.077-1.584.176-2.365.298a.75.75 0 10.23 1.482l.149-.022.841 10.518A2.75 2.75 0 007.596 19h4.807a2.75 2.75 0 002.742-2.53l.841-10.519.149.023a.75.75 0 00.23-1.482A41.03 41.03 0 0014 4.193V3.75A2.75 2.75 0 0011.25 1h-2.5zM10 11.25a.75.75 0 01.75.75v2a.75.75 0 01-1.5 0v-2a.75.75 0 01.75-.75zM7.75 12a.75.75 0 00-1.5 0v2a.75.75 0 001.5 0v-2zm4 .75a.75.75 0 01.75-.75.75.75 0 01.75.75v2a.75.75 0 01-1.5 0v-2z"
                    clipRule="evenodd"
                  />
                </svg>
              </button>
            </div>

            {/* Hint text when no waypoints */}
            {!hasRoute && waypoints.length === 0 && (
              <p className="text-[10px] text-neutral-400 dark:text-neutral-500 text-center leading-snug">
                {t('routePlanner.panel.emptyHint')}
              </p>
            )}
          </div>
        </div>
      </div>
    </div>
  )
}
