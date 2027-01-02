// The area table of the Daten tab: one row per area with its features and
// their cells, the data date, the state with its reason and hints, the
// primary row action and the [⋯] menu.
import { useEffect, useRef, useState, type ReactNode } from 'react'
import { useTranslation } from 'react-i18next'
import { AlertTriangle, CalendarClock, Check, CircleDot, Clock, Loader2, MoreHorizontal, X } from 'lucide-react'
import {
  GEO_DERIVED_FEATURES,
  GEO_ERROR_CODES,
  type GeoArea,
  type GeoAreaAction,
  type GeoFeature,
  type GeoFeatureStatus,
  type GeoPlannedChange,
  outdatedCells,
  sortFeatures,
} from '@/api/geodata'
import type { ActiveJob } from '@/api/jobs'
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuTrigger } from '@/components/ui/dropdown-menu'
import { i18n } from '@/i18n/i18n'
import {
  SOURCE_AGE_HINT_DAYS,
  ageInDays,
  areaErrorText,
  areaName,
  featureLabel,
  featureShortLabel,
  formatAge,
  formatApproxDuration,
  formatDate,
  formatDateTime,
  formatPlannedChangeDay,
  importReadHints,
  offlineCellErrorText,
  plannedChangeText,
  sortPlannedChanges,
  redownloadBytes,
  stepLabel,
} from './geodataLabels'
import { fmtBytes } from '@/lib/format'

const thClass =
  'px-3 py-2 text-left text-xs font-medium uppercase tracking-wide text-neutral-500 dark:text-neutral-400 whitespace-nowrap'
const tdClass =
  'px-3 py-2.5 align-top text-sm text-neutral-800 dark:text-neutral-200 max-sm:px-0 max-sm:py-0.5 max-sm:wrap-anywhere'
const buttonClass =
  'px-2.5 py-1 rounded-md text-xs font-medium border border-neutral-300 dark:border-neutral-700 text-neutral-700 dark:text-neutral-200 hover:bg-neutral-100 dark:hover:bg-neutral-800 cursor-pointer disabled:opacity-50 disabled:cursor-not-allowed whitespace-nowrap'
const linkButtonClass =
  'text-xs underline underline-offset-2 text-neutral-600 dark:text-neutral-300 hover:text-neutral-900 dark:hover:text-neutral-100 cursor-pointer disabled:opacity-50 disabled:cursor-not-allowed'

/**
 * Row actions: work requests, the category reset of the categories hint,
 * and cancelling the run that applies the area.
 */
export type AreaRowAction = GeoAreaAction | 'all_categories' | 'cancel'

export interface AreaTableProps {
  areas: GeoArea[]
  /** The refresh schedule is enabled: automatic updates can happen at all. */
  refreshEnabled: boolean
  /** Running `geodata.reconcile` run, for the progress of the area it works on. */
  activeRun?: ActiveJob
  /** Waiting for the result of an action on this area. */
  busyAreaId?: string | null
  onAction: (area: GeoArea, action: AreaRowAction) => void
  onEdit: (area: GeoArea) => void
  onToggleAutoUpdate: (area: GeoArea) => void
  onDelete: (area: GeoArea) => void
  /** Opens the Aufgaben tab (schedules and the time limit live there). */
  onOpenTasks?: () => void
  /** Row actions are blocked, e.g. until the existing geodata is taken over. */
  actionsDisabled?: boolean
  /** Opens the dialog that plans a change for a later day; without it the menu does not offer one. */
  onPlanChange?: (area: GeoArea) => void
  /** Discards a planned change; without it the planned changes are listed without the action. */
  onDiscardPlannedChange?: (area: GeoArea, change: GeoPlannedChange) => void
  /** Planned change being discarded right now. */
  discardingId?: string | null
  /** Zone of the tasks (`tasks.timezone`): planned changes run at the start of their day there. */
  timeZone?: string | null
  now?: Date
}

/** Codes after which no work is pending, so "Erneut versuchen" would find nothing. */
const NO_RETRY_CODES = new Set<string>([
  GEO_ERROR_CODES.noData,
  GEO_ERROR_CODES.failedBeforeAdoption,
  // The area must be recreated; a retry fails the same way.
  GEO_ERROR_CODES.sourcesInvalid,
  // The upstream region is gone; the admin replaces the area.
  GEO_ERROR_CODES.sourceGone,
])

interface PrimaryAction {
  action: AreaRowAction
  label: string
}

/** Steps whose failure concerns the map data itself. */
const OSM_STEPS = new Set<string>(['source_fetch', 'osm_extract', 'osm_import', 'osm_enrich'])

function primaryAction(area: GeoArea): PrimaryAction | null {
  const t = i18n.t.bind(i18n)
  if (area.state === 'working') {
    return area.working_job_id ? { action: 'cancel', label: t('geodata.actions.cancelRun') } : null
  }
  const code = area.last_error?.code
  if (area.state === 'deleting') {
    // A failed removal stays pending; retrying it is the way out.
    return code ? { action: 'retry', label: t('geodata.actions.retry') } : null
  }
  if (code === GEO_ERROR_CODES.sourceTooOld) {
    const bytes = redownloadBytes(area)
    return {
      action: 'redownload',
      label: bytes ? t('geodata.actions.redownloadSize', { size: fmtBytes(bytes) }) : t('geodata.actions.redownload'),
    }
  }
  if (code === GEO_ERROR_CODES.failedBeforeAdoption) return { action: 'reimport', label: t('geodata.actions.reimport') }
  if (code && !NO_RETRY_CODES.has(code)) return { action: 'retry', label: t('geodata.actions.retry') }
  if (area.features.includes('osm_data') && area.osm.generation > 0) {
    return { action: 'refresh', label: t('geodata.actions.refresh') }
  }
  // A map-only area has no map data to update: the action refreshes its offline map alone.
  if (area.features.includes('offline_map') && !area.features.includes('osm_data')) {
    return { action: 'refresh', label: t('geodata.actions.refresh') }
  }
  return null
}

// A retry, reimport or pending first import can take the primary button.
// Keep the independent update available in the menu in those cases.
export function areaUpdateAction(area: GeoArea) {
  if (
    !area.features.includes('osm_data') ||
    area.state === 'working' ||
    area.state === 'deleting' ||
    area.last_error?.code === GEO_ERROR_CODES.sourcesInvalid ||
    area.last_error?.code === GEO_ERROR_CODES.sourceGone
  )
    return null
  const primary = primaryAction(area)
  if (primary?.action === 'refresh' || primary?.action === 'redownload') return { label: primary.label, inMenu: false }
  return { label: i18n.t('geodata.actions.refresh'), inMenu: true }
}

function hasDerived(area: GeoArea): boolean {
  return area.features.includes('coverage') || area.features.includes('routing_badrouter')
}

/** Oldest map data date that an outdated derived feature was built from. */
function outdatedBuiltFrom(area: GeoArea): { outdated: boolean; date: string | null } {
  let outdated = false
  let date: string | null = null
  for (const f of ['coverage', 'routing_badrouter'] as const) {
    const st = area.features_status[f]
    if (st?.state !== 'outdated') continue
    outdated = true
    if (st.built_from_timestamp && (!date || st.built_from_timestamp < date)) date = st.built_from_timestamp
  }
  return { outdated, date }
}

function StateIcon({ state }: { state: GeoArea['state'] }) {
  switch (state) {
    case 'ok':
      return <Check size={14} className="text-emerald-600 dark:text-emerald-400 shrink-0" aria-hidden="true" />
    case 'working':
      return <Loader2 size={14} className="animate-spin text-accent-DEFAULT shrink-0" aria-hidden="true" />
    case 'pending':
      return <Clock size={14} className="text-neutral-500 shrink-0" aria-hidden="true" />
    case 'attention':
      return <AlertTriangle size={14} className="text-amber-600 dark:text-amber-400 shrink-0" aria-hidden="true" />
    case 'failed':
      return <X size={14} className="text-red-600 dark:text-red-400 shrink-0" aria-hidden="true" />
    case 'deleting':
      return <CircleDot size={14} className="text-neutral-500 shrink-0" aria-hidden="true" />
  }
}

function FeatureStatusText({
  feature,
  status,
  detail,
}: {
  feature: GeoFeature
  status: GeoFeatureStatus | undefined
  /** Detail level of the offline map. */
  detail?: number | null
}) {
  const { t } = useTranslation()
  const label =
    feature === 'offline_map' && detail != null
      ? t('geodata.offline.featureWithDetail', { label: featureLabel(feature), zoom: detail })
      : featureLabel(feature)
  if (!status) return <span>{label}</span>
  const parts: string[] = []
  if (status.cells_total > 0) {
    const unknown = status.cells_total - status.cells_present - status.cells_empty - status.cells_failed
    if (status.state === 'ok' && unknown > 0) {
      parts.push(t('geodata.cells.partial', { present: status.cells_present, total: status.cells_total }))
    } else {
      parts.push(t('geodata.cells.count', { present: status.cells_present, total: status.cells_total }))
      if (status.cells_empty > 0) parts.push(t('geodata.cells.empty', { count: status.cells_empty }))
      if (status.cells_failed > 0) parts.push(t('geodata.cells.failed', { count: status.cells_failed }))
    }
  }
  // Outdated cells name how much of the feature a rebuild redoes; the count
  // replaces the bare "veraltet" of the state.
  const outdatedCells = status.cells_outdated ?? 0
  if (outdatedCells > 0) parts.push(t('geodata.cells.outdated', { count: outdatedCells }))
  const stateText =
    status.state === 'outdated' && outdatedCells > 0
      ? null
      : status.state === 'ok'
        ? status.cells_total > 0
          ? null
          : t('geodata.featureState.ok')
        : t(`geodata.featureState.${status.state}`)
  return (
    <span className={status.state === 'failed' ? 'text-red-700 dark:text-red-400' : undefined}>
      {label}
      {parts.length > 0 && ` ${parts.join(' ')}`}
      {stateText && ` ${stateText}`}
    </span>
  )
}

function RowMenu({
  area,
  disabled,
  onEdit,
  onToggleAutoUpdate,
  onAction,
  onDelete,
  onPlanChange,
}: {
  area: GeoArea
  disabled: boolean
  onEdit: () => void
  onToggleAutoUpdate: () => void
  onAction: (action: GeoAreaAction) => void
  onDelete: () => void
  onPlanChange?: () => void
}) {
  const { t } = useTranslation()
  const busy = area.state === 'working' || area.state === 'deleting'

  const items: { key: string; label: string; run: () => void; danger?: boolean; disabled?: boolean }[] = [
    { key: 'edit', label: t('geodata.actions.editFeatures'), run: onEdit, disabled: area.state === 'deleting' },
    {
      key: 'auto',
      label: area.auto_update ? t('geodata.actions.autoUpdateOff') : t('geodata.actions.autoUpdateOn'),
      run: onToggleAutoUpdate,
      disabled: area.state === 'deleting',
    },
  ]
  const update = areaUpdateAction(area)
  if (update?.inMenu) {
    items.push({ key: 'refresh', label: update.label, run: () => onAction('refresh'), disabled: busy })
  }
  if (onPlanChange) {
    items.push({
      key: 'plan',
      label: t('geodata.actions.planChange'),
      run: onPlanChange,
      disabled: area.state === 'deleting',
    })
  }
  // Two rebuilds that must not be mixed up: only the outdated cells (shown
  // only while there are any), or every derived cell of the area.
  const outdated = outdatedCells(area)
  if (outdated.outdated) {
    items.push({
      key: 'rebuild_outdated',
      label:
        outdated.count > 0
          ? t('geodata.actions.rebuildOutdatedCount', { count: outdated.count })
          : t('geodata.actions.rebuildOutdated'),
      run: () => onAction('rebuild_outdated'),
      disabled: busy || area.requested_ops.includes('rebuild_outdated'),
    })
  }
  if (hasDerived(area)) {
    items.push({ key: 'rebuild', label: t('geodata.actions.rebuild'), run: () => onAction('rebuild'), disabled: busy })
  }
  if (area.features.includes('osm_data')) {
    items.push({
      key: 'reimport',
      label: t('geodata.actions.reimport'),
      run: () => onAction('reimport'),
      disabled: busy,
    })
  }
  items.push({
    key: 'delete',
    label: t('geodata.actions.delete'),
    run: onDelete,
    danger: true,
    disabled: area.state === 'deleting',
  })

  return (
    <DropdownMenu modal={false}>
      <DropdownMenuTrigger asChild disabled={disabled}>
        <button type="button" className={buttonClass} aria-label={t('geodata.actions.more', { label: areaName(area) })}>
          <MoreHorizontal size={14} aria-hidden="true" />
        </button>
      </DropdownMenuTrigger>
      <DropdownMenuContent align="end" className="min-w-56">
        {items.map(item => (
          <DropdownMenuItem
            key={item.key}
            disabled={item.disabled}
            onSelect={item.run}
            className={`text-sm data-[disabled]:opacity-50 data-[disabled]:cursor-not-allowed ${
              item.danger ? 'text-red-600 dark:text-red-400' : 'text-neutral-800 dark:text-neutral-200'
            }`}
          >
            {item.label}
          </DropdownMenuItem>
        ))}
      </DropdownMenuContent>
    </DropdownMenu>
  )
}

function areaImportHints(
  area: GeoArea,
  primary: PrimaryAction | null,
  disabled: boolean,
  onAction: AreaTableProps['onAction'],
): ReactNode[] {
  const t = i18n.t.bind(i18n)
  const hints: ReactNode[] = importReadHints(area.osm)
  if (area.osm.older_content && area.state !== 'working' && area.state !== 'deleting') {
    hints.push(
      <span key="older-content">
        {t('geodata.hints.olderContent')}{' '}
        {primary?.action !== 'reimport' && (
          <button
            type="button"
            className={linkButtonClass}
            disabled={disabled || area.requested_ops.includes('reimport')}
            onClick={() => onAction(area, 'reimport')}
          >
            {t('geodata.actions.reimport')}
          </button>
        )}
      </span>,
    )
  } else if (
    // A new import builds the routing data again anyway.
    GEO_DERIVED_FEATURES.some(f => (area.features_status[f]?.cells_older_content ?? 0) > 0) &&
    area.state !== 'working' &&
    area.state !== 'deleting'
  ) {
    hints.push(
      <span key="older-routing-data">
        {t('geodata.hints.olderRoutingData')}{' '}
        <button
          type="button"
          className={linkButtonClass}
          disabled={disabled || area.requested_ops.includes('rebuild')}
          onClick={() => onAction(area, 'rebuild')}
        >
          {t('geodata.actions.rebuild')}
        </button>
      </span>,
    )
  }
  return hints
}

interface RowProps extends Omit<AreaTableProps, 'areas'> {
  area: GeoArea
  now: Date
}

function AreaRow({
  area,
  refreshEnabled,
  activeRun,
  busyAreaId,
  onAction,
  onEdit,
  onToggleAutoUpdate,
  onDelete,
  onOpenTasks,
  actionsDisabled = false,
  onPlanChange,
  onDiscardPlannedChange,
  discardingId,
  timeZone,
  now,
}: RowProps) {
  const { t } = useTranslation()
  const features = sortFeatures(area.features)
  const hasOSM = features.includes('osm_data')
  // Without an enabled refresh schedule the server reports no period.
  const scheduleOn = refreshEnabled && area.update.period_seconds != null
  const autoOn = area.auto_update && scheduleOn
  const age = hasOSM ? ageInDays(area.osm.source_timestamp, now) : null
  const old = age != null && age > SOURCE_AGE_HINT_DAYS
  const derived = outdatedBuiltFrom(area)
  const err = area.last_error
  // The newest failed cell of the offline map; it is not an error of the area's own runs.
  const offlineStatus = area.features_status.offline_map
  const offlineError = offlineStatus?.state === 'failed' ? offlineStatus.error : null

  // ── State line ──
  let stateText: string
  switch (area.state) {
    case 'working': {
      const step = activeRun?.phase ? stepLabel(activeRun.phase) : null
      const progress =
        activeRun && activeRun.progress_total > 0 ? ` ${activeRun.progress_current}/${activeRun.progress_total}` : ''
      stateText = step ? t('geodata.state.workingStep', { step: `${step}${progress}` }) : t('geodata.state.working')
      break
    }
    case 'deleting':
      stateText = err ? t('geodata.state.deleteFailed', { reason: areaErrorText(err) }) : t('geodata.state.deleting')
      break
    case 'failed': {
      const reason = err ? areaErrorText(err) : t('geodata.state.attention')
      stateText =
        err?.code === GEO_ERROR_CODES.failedBeforeAdoption
          ? reason
          : err?.step
            ? t('geodata.state.failed', { reason, step: stepLabel(err.step) })
            : t('geodata.state.failedNoStep', { reason })
      // "Daten vorhanden" only where the failure concerns the map data.
      if (area.osm.has_data && (area.osm.last_import_failed || OSM_STEPS.has(err?.step ?? ''))) {
        stateText = t('geodata.state.withData', { text: stateText })
      }
      break
    }
    case 'attention':
      if (err) stateText = areaErrorText(err)
      else if (old && age != null) stateText = t('geodata.state.oldData', { age: formatAge(age) })
      else if (derived.outdated) stateText = t('geodata.state.derivedOutdated')
      else stateText = t('geodata.state.attention')
      break
    case 'pending':
      stateText = area.continues_at
        ? t('geodata.state.continuesAt', { step: stepLabel(area.continues_at) })
        : area.manual_requested
          ? t('geodata.state.pendingManual')
          : t('geodata.state.pending')
      break
    default:
      stateText = t('geodata.state.ok')
  }

  // ── Hints ──
  const tasksLink = onOpenTasks ? (
    <>
      {' '}
      <button type="button" className={linkButtonClass} onClick={onOpenTasks}>
        {t('geodata.changeInTasks')}
      </button>
    </>
  ) : null
  const primary = primaryAction(area)
  const busy = busyAreaId === area.id
  const hints = hasOSM ? areaImportHints(area, primary, actionsDisabled || busy, onAction) : []
  if (hasOSM && !autoOn) {
    hints.push(
      old && age != null ? (
        t('geodata.hints.oldAutoOff', { age: formatAge(age) })
      ) : area.auto_update ? (
        <span key="schedule">
          {t('geodata.hints.scheduleOff')}
          {tasksLink}
        </span>
      ) : (
        t('geodata.hints.autoOff')
      ),
    )
  }
  if (err?.code === GEO_ERROR_CODES.timeout && tasksLink) {
    hints.push(
      <span key="timeout">
        {t('geodata.hints.timeLimit')}
        {tasksLink}
      </span>,
    )
  }
  if (derived.outdated && area.state !== 'working') {
    // A build date equal to the current map data date explains nothing: the inputs changed instead.
    const builtFrom = derived.date ? formatDate(derived.date) : null
    const derivedHint = !builtFrom
      ? t('geodata.hints.derivedOutdated')
      : area.osm.source_timestamp && formatDate(area.osm.source_timestamp) === builtFrom
        ? t('geodata.hints.derivedInputsChanged')
        : t('geodata.hints.derivedFrom', { date: builtFrom })
    hints.push(
      <span key="derived">
        {derivedHint}{' '}
        <button
          type="button"
          className={linkButtonClass}
          disabled={actionsDisabled || area.requested_ops.includes('rebuild_outdated')}
          onClick={() => onAction(area, 'rebuild_outdated')}
        >
          {t('geodata.actions.rebuildOutdated')}
        </button>
      </span>,
    )
  }
  const last = area.update.last_seconds
  const period = area.update.period_seconds
  if (hasOSM && autoOn && last && period && 2 * last > period / 2) {
    hints.push(
      t('geodata.hints.slowUpdate', {
        duration: formatApproxDuration(last),
        period: formatApproxDuration(period),
        every: formatApproxDuration(2 * last),
      }),
    )
  }
  if (area.next_attempt_at && area.state !== 'working') {
    hints.push(t('geodata.hints.nextAttempt', { time: formatDateTime(area.next_attempt_at, now) }))
  }
  if (err?.code === GEO_ERROR_CODES.insufficientDisk) {
    hints.push(t('geodata.hints.diskRechecked'))
  }
  // An explicit list that equals the full list is "all categories".
  if (hasOSM && area.categories.length > 0 && area.categories.length < area.categories_all.length) {
    hints.push(
      <span key="categories">
        {t('geodata.categoriesCount', { count: area.categories.length, total: area.categories_all.length })}{' '}
        <button
          type="button"
          className={linkButtonClass}
          disabled={actionsDisabled || area.state === 'working' || area.state === 'deleting'}
          onClick={() => onAction(area, 'all_categories')}
        >
          {t('geodata.actions.allCategories')}
        </button>
      </span>,
    )
  }

  const planned = sortPlannedChanges(area.planned_changes ?? [])

  return (
    <tr
      className="border-t border-neutral-200 dark:border-neutral-800 max-sm:grid max-sm:grid-cols-[minmax(0,1fr)_auto] max-sm:gap-x-2 max-sm:py-3"
      data-state={area.state}
    >
      <th scope="row" className={`${tdClass} font-medium text-left`}>
        {areaName(area)}
      </th>
      <td className={`${tdClass} max-sm:col-span-2`}>
        <div>{features.map(featureShortLabel).join(' · ')}</div>
        <div className="mt-1 text-xs text-neutral-500 dark:text-neutral-400">
          {features.map((f, i) => (
            <span key={f}>
              {i > 0 && ' · '}
              <FeatureStatusText feature={f} status={area.features_status[f]} detail={area.offline_detail} />
            </span>
          ))}
        </div>
        {offlineError && (
          <div className="mt-1 text-xs text-red-700 dark:text-red-400">
            {t('geodata.offline.areaError', { reason: offlineCellErrorText(offlineError) })}
          </div>
        )}
        {area.hires_dem_cells > 0 && (
          <div className="text-xs text-neutral-500 dark:text-neutral-400">
            {t('geodata.hiresDem', { count: area.hires_dem_cells })}
          </div>
        )}
      </td>
      <td
        className={`${tdClass} whitespace-nowrap tabular-nums max-sm:col-start-2 max-sm:row-start-1 max-sm:text-xs max-sm:text-right`}
      >
        {hasOSM && <span className="sm:hidden">{t('geodata.table.dataDate')} </span>}
        {hasOSM ? formatDate(area.osm.source_timestamp) : t('geodata.none')}
      </td>
      <td className={`${tdClass} max-sm:col-span-2`}>
        <div className="flex items-start gap-1.5">
          <StateIcon state={area.state} />
          <span>{stateText}</span>
        </div>
        {hints.length > 0 && (
          <ul className="mt-1 space-y-0.5 text-xs text-neutral-500 dark:text-neutral-400">
            {hints.map((h, i) => (
              <li key={i}>{h}</li>
            ))}
          </ul>
        )}
        {planned.length > 0 && (
          <ul
            aria-label={t('geodata.planned.listLabel')}
            className="mt-1 space-y-0.5 text-xs text-neutral-700 dark:text-neutral-300"
          >
            {planned.map(change => {
              const date = formatPlannedChangeDay(change, timeZone, now)
              // The day has begun, but the change has not run yet (engine off, area busy, takeover).
              const waiting = Date.parse(change.run_at) <= now.getTime()
              return (
                <li key={change.id} className="flex items-start gap-1">
                  <CalendarClock size={12} className="mt-0.5 shrink-0" aria-hidden="true" />
                  <span>
                    {t(waiting ? 'geodata.planned.lineWaiting' : 'geodata.planned.line', {
                      date,
                      change: plannedChangeText(change),
                    })}
                    {onDiscardPlannedChange && (
                      <>
                        {' '}
                        <button
                          type="button"
                          className={linkButtonClass}
                          aria-label={t('geodata.planned.discardLabel', { date })}
                          disabled={actionsDisabled || discardingId === change.id}
                          onClick={() => onDiscardPlannedChange(area, change)}
                        >
                          {t('geodata.planned.discard')}
                        </button>
                      </>
                    )}
                  </span>
                </li>
              )
            })}
          </ul>
        )}
      </td>
      <td className={`${tdClass} text-right whitespace-nowrap max-sm:col-span-2`}>
        <div className="inline-flex items-center gap-1.5">
          {primary && (
            <button
              type="button"
              className={buttonClass}
              disabled={busy || actionsDisabled}
              onClick={() => onAction(area, primary.action)}
            >
              {primary.label}
            </button>
          )}
          <RowMenu
            area={area}
            disabled={actionsDisabled}
            onEdit={() => onEdit(area)}
            onToggleAutoUpdate={() => onToggleAutoUpdate(area)}
            onAction={action => onAction(area, action)}
            onDelete={() => onDelete(area)}
            onPlanChange={onPlanChange ? () => onPlanChange(area) : undefined}
          />
        </div>
      </td>
    </tr>
  )
}

/** Text announced when an area changes its state (e.g. a run ends). */
function useStateAnnouncement(areas: readonly GeoArea[]): string {
  const { t } = useTranslation()
  const previous = useRef<Map<string, GeoArea['state']> | null>(null)
  const [message, setMessage] = useState('')
  useEffect(() => {
    const prev = previous.current
    const next = new Map(areas.map(a => [a.id, a.state] as const))
    previous.current = next
    if (!prev) return
    const changed = areas.filter(a => prev.has(a.id) && prev.get(a.id) !== a.state)
    if (changed.length === 0) return
    setMessage(
      changed
        .map(a => t('geodata.stateAnnouncement', { label: areaName(a), state: t(`geodata.stateNames.${a.state}`) }))
        .join(' '),
    )
  }, [areas, t])
  return message
}

export default function AreaTable({ areas, now, ...rest }: AreaTableProps) {
  const { t } = useTranslation()
  const at = now ?? new Date()
  const announcement = useStateAnnouncement(areas)
  return (
    <div className="overflow-x-auto">
      <div role="status" aria-live="polite" className="sr-only">
        {announcement}
      </div>
      <table className="w-full max-sm:block">
        <thead className="max-sm:sr-only">
          <tr>
            <th scope="col" className={thClass}>
              {t('geodata.table.area')}
            </th>
            <th scope="col" className={thClass}>
              {t('geodata.table.features')}
            </th>
            <th scope="col" className={thClass}>
              {t('geodata.table.dataDate')}
            </th>
            <th scope="col" className={thClass}>
              {t('geodata.table.state')}
            </th>
            <th scope="col" className={`${thClass} text-right`}>
              <span className="sr-only">{t('geodata.table.actions')}</span>
            </th>
          </tr>
        </thead>
        <tbody className="max-sm:block">
          {areas.map(area => (
            <AreaRow key={area.id} area={area} now={at} {...rest} />
          ))}
        </tbody>
      </table>
    </div>
  )
}
