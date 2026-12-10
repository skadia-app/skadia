// Admin sub-tab "Daten": the geodata areas of this server with their
// features and state, the row actions (each checked against its plan), the
// next scheduled update, free space, and the collapsible sections
// Statistik, Dienste, Server-Standard, Daten ohne Gebiet, Höhendaten-Details and
// Experten-Aktionen.
import { useEffect, useId, useMemo, useState, type ReactNode } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { useSearchParams } from 'react-router-dom'
import { useTranslation } from 'react-i18next'
import { AlertTriangle, ChevronDown, ChevronRight, Plus } from 'lucide-react'
import { SettingsSection } from '@/components/ui/SettingsSection'
import { ModalShell } from '@/components/ui/ModalShell'
import ConfirmModal from '@/components/ConfirmModal'
import AreaDialog, {
  type AddTab,
  type AreaDialogRequest,
  fitPrefillRectangle,
  type PrefillOrigin,
  type PresetKey,
} from '@/components/geodata/AreaDialog'
import AreaRequestsAdmin, { requestRegionArea, requesterName } from '@/components/geodata/AreaRequestsAdmin'
import AreaTable, { type AreaRowAction } from '@/components/geodata/AreaTable'
import PlanChangeDialog from '@/components/geodata/PlanChangeDialog'
import PlanPreview, { planHasOffline } from '@/components/geodata/PlanPreview'
import LandmarksStatus from '@/components/geodata/LandmarksStatus'
import StorageSummary from '@/components/geodata/StorageSummary'
import SuggestionsPanel from '@/components/geodata/SuggestionsPanel'
import UnassignedDataPanel from '@/components/geodata/UnassignedDataPanel'
import DerivedSettingsEditor from '@/components/geodata/DerivedSettingsEditor'
import { ElevationDetailsPanel } from '@/components/geodata/ElevationDetailsPanel'
import { ExpertActionsPanel } from '@/components/geodata/ExpertActionsPanel'
import { OSMStatisticsPanel } from '@/components/geodata/OSMStatisticsPanel'
import OfflineMapSection from '@/components/geodata/OfflineMapSection'
import { RoutingServicesPanel } from '@/components/geodata/RoutingServicesPanel'
import { TileServerPanel } from '@/components/geodata/TileServerPanel'
import {
  DECISION_PLAN_WARNINGS,
  FALLBACK_CATEGORY_IDS,
  areaActionErrorText,
  areaDeleteMessage,
  areaName,
  featureLabel,
  formatBytes,
  formatDateTime,
  discardPlannedChangeErrorText,
  geodataApiErrorText,
  regionName,
} from '@/components/geodata/geodataLabels'
import {
  GEODATA_AREAS_KEY,
  GEODATA_CATALOG_KEY,
  GEODATA_DEFAULTS_KEY,
  DEFAULT_MAX_BBOX_SQ_DEG,
  GEODATA_STORAGE_KEY,
  GEODATA_SUGGESTIONS_KEY,
  GEO_FEATURE_CAPABILITY,
  GEO_FEATURES,
  type GeoAdminAreaRequest,
  type GeoArea,
  type GeoBBox,
  type GeoDefaults,
  type GeoFeature,
  type GeoPlan,
  type GeoPlanChange,
  type GeoPlanOp,
  type GeoPlannedChange,
  deleteGeoArea,
  dependentsOf,
  discardGeoPlannedChange,
  geodataApiErrorCode,
  maxBBoxSqDegFrom,
  fetchGeoAreas,
  fetchGeodataDefaults,
  fetchGeodataStorage,
  planGeodataChanges,
  putGeodataDefaults,
  requestGeoAreaAction,
  updateGeoArea,
  withRequirements,
} from '@/api/geodata'
import { getAdminSettings, putAdminSettings } from '@/api/adminSettings'
import { fetchOSMStatus } from '@/api/osm'
import { cancelTaskRun, fetchTaskSchedules, fetchTaskSettings } from '@/api/tasks'
import { useCapabilities } from '@/hooks/useCapabilities'
import { featureConfigured } from '@/lib/deploymentCapabilities'
import { describeTiming } from '@/lib/taskLabels'
import { useActiveJobs } from '@/lib/useActiveJobs'
import { useToast } from '@/lib/toast'

/** Task keys of the geodata engine tasks. */
export const RECONCILE_TASK = 'geodata.reconcile'
export const REFRESH_TASK = 'geodata.refresh'

/** Poll interval while an area is being applied or waits for its run. */
const ACTIVE_POLL_MS = 15_000

const primaryButtonClass =
  'inline-flex items-center gap-1.5 px-3 py-1.5 rounded-lg text-sm font-medium text-white bg-accent-DEFAULT hover:bg-accent-600 cursor-pointer disabled:opacity-50 disabled:cursor-not-allowed'
const linkButtonClass = 'underline underline-offset-2 cursor-pointer hover:text-neutral-800 dark:hover:text-neutral-200'

// ── Collapsible section ──────────────────────────────────────────────────────

function Collapsible({ title, children }: { title: string; children: ReactNode }) {
  const [open, setOpen] = useState(false)
  const contentId = useId()
  return (
    <section className="rounded-xl border border-neutral-200 dark:border-neutral-800">
      <button
        type="button"
        className="flex w-full items-center gap-1.5 px-4 py-3 text-left text-sm font-medium text-neutral-800 dark:text-neutral-200 cursor-pointer"
        aria-expanded={open}
        aria-controls={contentId}
        onClick={() => setOpen(o => !o)}
      >
        {open ? <ChevronDown size={15} aria-hidden="true" /> : <ChevronRight size={15} aria-hidden="true" />}
        {title}
      </button>
      <div id={contentId} hidden={!open} className="space-y-3 px-4 pb-4">
        {open && children}
      </div>
    </section>
  )
}

function StatisticsContent() {
  const { t } = useTranslation()
  const { data, isLoading } = useQuery({ queryKey: ['osm-status'], queryFn: fetchOSMStatus })
  if (isLoading) return <p className="text-xs text-neutral-500">{t('common.loading')}</p>
  return data ? <OSMStatisticsPanel status={data} /> : null
}

// ── Server standard ──────────────────────────────────────────────────────────

function DefaultsEditor({ offered, defaults }: { offered: GeoFeature[]; defaults: GeoDefaults | undefined }) {
  const { t } = useTranslation()
  const { addToast } = useToast()
  const queryClient = useQueryClient()
  const [draft, setDraft] = useState<GeoDefaults | null>(null)
  const value = draft ?? defaults
  const save = useMutation({
    mutationFn: putGeodataDefaults,
    onSuccess: saved => {
      queryClient.setQueryData(GEODATA_DEFAULTS_KEY, saved)
      setDraft(null)
      addToast({ type: 'success', title: t('geodata.defaults.saved') })
    },
    onError: err =>
      addToast({
        type: 'error',
        title: t('geodata.defaults.saveFailed'),
        message: geodataApiErrorText(err),
        duration: 0,
      }),
  })
  if (!value) return <p className="text-xs text-neutral-500">{t('common.loading')}</p>

  const toggle = (f: GeoFeature, checked: boolean) =>
    setDraft({
      ...value,
      features: checked
        ? withRequirements([...value.features, f], value.brouter_mode)
        : value.features.filter(x => x !== f),
    })

  return (
    <div className="space-y-3">
      <p className="text-xs text-neutral-500 dark:text-neutral-400">{t('geodata.defaults.description')}</p>
      <ul className="space-y-1">
        {offered.map(f => {
          const locked = value.features.includes(f) && dependentsOf(f, value.features, value.brouter_mode).length > 0
          return (
            <li key={f}>
              <label className="flex items-center gap-2 text-sm">
                <input
                  type="checkbox"
                  checked={value.features.includes(f)}
                  disabled={locked}
                  onChange={e => toggle(f, e.target.checked)}
                />
                {featureLabel(f)}
              </label>
            </li>
          )
        })}
      </ul>
      <label className="flex items-center gap-2 text-sm">
        <input
          type="checkbox"
          checked={value.auto_update}
          onChange={e => setDraft({ ...value, auto_update: e.target.checked })}
        />
        {t('geodata.dialog.autoUpdate')}
      </label>
      <button
        type="button"
        className={primaryButtonClass}
        disabled={draft === null || save.isPending || value.features.length === 0}
        // Only this editor's fields: the derived-data settings save on their own.
        onClick={() => save.mutate({ features: value.features, auto_update: value.auto_update })}
      >
        {t('common.save')}
      </button>
    </div>
  )
}

// ── Largest rectangle area ───────────────────────────────────────────────────

const MAX_BBOX_KEY = 'geodata.max_bbox_sq_deg'
/** Bounds the server accepts for the setting (square degrees). */
export const MAX_BBOX_SQ_DEG_MIN = 0.0025
export const MAX_BBOX_SQ_DEG_MAX = 400

function MaxBBoxEditor() {
  const { t } = useTranslation()
  const { addToast } = useToast()
  const queryClient = useQueryClient()
  const fieldId = useId()
  const { data: settings } = useQuery({ queryKey: ['admin-settings'], queryFn: getAdminSettings, staleTime: 60_000 })
  const field = settings?.geodata?.max_bbox_sq_deg
  const [draft, setDraft] = useState<string | null>(null)
  const current = field && field.source !== 'default' ? field.value : ''
  const value = draft ?? current
  const save = useMutation({
    mutationFn: (v: string) => putAdminSettings({ [MAX_BBOX_KEY]: v === '' ? null : v }),
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: ['admin-settings'] })
      setDraft(null)
      addToast({ type: 'success', title: t('geodata.defaults.maxBBoxSaved') })
    },
    onError: () => addToast({ type: 'error', title: t('geodata.defaults.maxBBoxSaveFailed'), duration: 0 }),
  })

  const trimmed = value.trim()
  const parsed = trimmed === '' ? null : Number(trimmed)
  const invalid =
    parsed !== null && (!Number.isFinite(parsed) || parsed < MAX_BBOX_SQ_DEG_MIN || parsed > MAX_BBOX_SQ_DEG_MAX)
  const standard = field ? field.value : String(DEFAULT_MAX_BBOX_SQ_DEG)

  return (
    <div className="space-y-1">
      <label htmlFor={fieldId} className="block text-sm font-medium text-neutral-800 dark:text-neutral-200">
        {t('geodata.defaults.maxBBoxLabel')}
      </label>
      <p className="text-xs text-neutral-500 dark:text-neutral-400">{t('geodata.defaults.maxBBoxHint')}</p>
      <div className="flex items-center gap-2 pt-1">
        <input
          id={fieldId}
          type="number"
          min={MAX_BBOX_SQ_DEG_MIN}
          max={MAX_BBOX_SQ_DEG_MAX}
          step="any"
          value={value}
          placeholder={field?.source === 'default' ? standard : String(DEFAULT_MAX_BBOX_SQ_DEG)}
          disabled={field?.locked ?? false}
          aria-invalid={invalid}
          onChange={e => setDraft(e.target.value)}
          className="w-36 rounded-md border border-neutral-300 dark:border-neutral-600 bg-white dark:bg-neutral-800 text-neutral-900 dark:text-neutral-100 px-3 py-1.5 text-sm focus:outline-none focus:ring-1 focus:ring-accent-DEFAULT disabled:opacity-50 disabled:cursor-not-allowed"
        />
        <span className="text-sm text-neutral-500 dark:text-neutral-400">{t('geodata.defaults.maxBBoxUnit')}</span>
        <button
          type="button"
          className={primaryButtonClass}
          disabled={draft === null || invalid || save.isPending}
          onClick={() => save.mutate(trimmed)}
        >
          {t('common.save')}
        </button>
      </div>
      {invalid && (
        <p role="alert" className="text-xs text-red-600 dark:text-red-400">
          {t('geodata.defaults.maxBBoxInvalid', { min: MAX_BBOX_SQ_DEG_MIN, max: MAX_BBOX_SQ_DEG_MAX })}
        </p>
      )}
    </div>
  )
}

// ── Action confirmation with its plan ────────────────────────────────────────

/** Row actions that request work (all but cancelling a run). */
type WorkAction = Exclude<AreaRowAction, 'cancel'>

interface PendingAction {
  area: GeoArea
  action: WorkAction
  plan: GeoPlan | undefined
  planFailed: boolean
  /** Error of the failed plan request; a refused change names its reason. */
  planError?: unknown
  ignoreDisk: boolean
}

function hasWarning(plan: GeoPlan | undefined, code: string, areaId: string): boolean {
  return (plan?.warnings ?? []).some(w => w.code === code && w.params?.area === areaId)
}

/** The plan needs a decision: it does not fit, or it carries a warning that asks for one. */
function planNeedsDecision(plan: GeoPlan): boolean {
  return !plan.ok || plan.warnings.some(w => DECISION_PLAN_WARNINGS.has(w.code))
}

function redownloadSize(plan: GeoPlan | undefined, area: GeoArea): number | null {
  const w = (plan?.warnings ?? []).find(x => x.code === 'redownload_needed')
  const fromWarning = w?.params?.download_bytes
  if (typeof fromWarning === 'number') return fromWarning
  const total = plan?.totals.download_bytes
  if (total) return total
  const sizes = area.sources.map(s => s.size_bytes ?? 0)
  const sum = sizes.reduce((a, b) => a + b, 0)
  return sum > 0 ? sum : null
}

function planChangeFor(area: GeoArea, action: WorkAction): GeoPlanChange {
  if (action === 'all_categories') return { op: 'update', id: area.id, area: { categories: [] } }
  return { op: action as GeoPlanOp, id: area.id }
}

// ── Prefill from the address ─────────────────────────────────────────────────

/**
 * Address parameters that open the add dialog on a rectangle:
 * `add=bbox&bbox=w,s,e,n`, optionally `&features=a,b` for features selected
 * in addition to the server standard (e.g. the routing feature a route
 * needs).
 */
export const PREFILL_ADD_PARAM = 'add'
export const PREFILL_BBOX_PARAM = 'bbox'
export const PREFILL_FEATURES_PARAM = 'features'

/** Known features of a `features=a,b` parameter, in canonical order; unknown names are ignored. */
export function parseFeaturesParam(raw: string | null): GeoFeature[] {
  const names = (raw ?? '').split(',').map(f => f.trim())
  return GEO_FEATURES.filter(f => names.includes(f))
}

/** Rectangle of a `bbox=w,s,e,n` parameter; null when it is not four numbers. */
export function parseBBoxParam(raw: string | null): GeoBBox | null {
  const parts = (raw ?? '').split(',')
  if (parts.length !== 4 || parts.some(p => p.trim() === '')) return null
  const [min_lon, min_lat, max_lon, max_lat] = parts.map(Number)
  if (![min_lon, min_lat, max_lon, max_lat].every(Number.isFinite)) return null
  return { min_lon, min_lat, max_lon, max_lat }
}

// ── Main component ───────────────────────────────────────────────────────────

/** How the area dialog opens: adding (optionally prefilled) or editing an area. */
type DialogState =
  | {
      mode: 'add'
      bbox?: GeoBBox
      clamped?: boolean
      origin?: PrefillOrigin
      /** Features selected in addition to the server standard. */
      features?: GeoFeature[]
      rectLabel?: string
      regionIds?: string[]
      preset?: PresetKey
      /** Tab the dialog opens on. */
      tab?: AddTab
      /** The request this add approves. */
      request?: AreaDialogRequest
    }
  | {
      mode: 'edit'
      area: GeoArea
      preset?: PresetKey
      /** The request whose functions this edit adds; the save links it to the area. */
      request?: AreaDialogRequest
    }

export default function AdminDataSubTab() {
  const { t } = useTranslation()
  const { addToast } = useToast()
  const queryClient = useQueryClient()
  const [searchParams, setSearchParams] = useSearchParams()
  const { data: caps } = useCapabilities()
  const { jobs } = useActiveJobs()

  const offered = useMemo(() => GEO_FEATURES.filter(f => featureConfigured(caps, GEO_FEATURE_CAPABILITY[f])), [caps])

  const areasQuery = useQuery({
    queryKey: GEODATA_AREAS_KEY,
    queryFn: fetchGeoAreas,
    refetchInterval: query =>
      (query.state.data ?? []).some(a => a.state === 'working' || a.state === 'pending' || a.state === 'deleting')
        ? ACTIVE_POLL_MS
        : false,
  })
  const areas = areasQuery.data ?? []
  const { data: storage, isPending: storagePending } = useQuery({
    queryKey: GEODATA_STORAGE_KEY,
    queryFn: fetchGeodataStorage,
    // Watch for the takeover of the existing geodata to finish.
    refetchInterval: query => (query.state.data?.adopted === false ? ACTIVE_POLL_MS : false),
  })
  // Until the existing geodata is taken over, the server refuses area writes
  // (409 adoption_pending); an older server without the field counts as adopted.
  const adoptionPending = storage?.adopted === false
  const { data: defaults, isPending: defaultsPending } = useQuery({
    queryKey: GEODATA_DEFAULTS_KEY,
    queryFn: fetchGeodataDefaults,
  })
  const { data: adminSettings, isPending: settingsPending } = useQuery({
    queryKey: ['admin-settings'],
    queryFn: getAdminSettings,
    staleTime: 60_000,
  })
  const maxSqDeg = maxBBoxSqDegFrom(adminSettings)
  const { data: schedules } = useQuery({
    queryKey: ['admin-task-schedules'],
    queryFn: () => fetchTaskSchedules('system'),
  })
  // Planned changes run at the start of their day in the zone of the tasks.
  const { data: taskSettings } = useQuery({
    queryKey: ['admin-task-settings'],
    queryFn: fetchTaskSettings,
    staleTime: 60_000,
  })
  const tasksTimeZone = taskSettings?.['tasks.timezone'] ?? null

  const refreshSchedules = (schedules ?? []).filter(s => s.task_key === REFRESH_TASK && !s.retired)
  const enabledRefresh = refreshSchedules.filter(s => s.enabled)
  const refreshEnabled = schedules === undefined || enabledRefresh.length > 0
  const nextRefresh = enabledRefresh
    .filter(s => s.next_run_at)
    .sort((a, b) => (a.next_run_at ?? '').localeCompare(b.next_run_at ?? ''))[0]

  const activeRun = jobs.find(
    j => j.status === 'running' && (j.task_key === RECONCILE_TASK || j.job_type === RECONCILE_TASK),
  )
  const allCategories = areas.find(a => a.categories_all?.length > 0)?.categories_all ?? FALLBACK_CATEGORY_IDS
  const hasOsmData = areas.some(a => a.osm.has_data)

  const [dialog, setDialog] = useState<DialogState | null>(null)
  const [pending, setPending] = useState<PendingAction | null>(null)
  const [deleting, setDeleting] = useState<GeoArea | null>(null)
  const [cancelling, setCancelling] = useState<GeoArea | null>(null)
  const [planning, setPlanning] = useState<GeoArea | null>(null)
  const [busyAreaId, setBusyAreaId] = useState<string | null>(null)

  const invalidate = () => {
    queryClient.invalidateQueries({ queryKey: GEODATA_AREAS_KEY })
    queryClient.invalidateQueries({ queryKey: GEODATA_STORAGE_KEY })
    queryClient.invalidateQueries({ queryKey: GEODATA_CATALOG_KEY })
    queryClient.invalidateQueries({ queryKey: GEODATA_SUGGESTIONS_KEY })
  }
  const failed = (err: unknown) =>
    addToast({ type: 'error', title: t('geodata.toasts.actionFailed'), message: geodataApiErrorText(err), duration: 0 })

  const actionMutation = useMutation({
    mutationFn: async ({ area, action, ignoreDisk }: { area: GeoArea; action: WorkAction; ignoreDisk: boolean }) => {
      const options = ignoreDisk ? { ignore_disk_check: true } : {}
      if (action === 'all_categories') {
        await updateGeoArea(area.id, { categories: [], ...options })
        return
      }
      await requestGeoAreaAction(area.id, action, options)
    },
    onSuccess: () => {
      addToast({ type: 'info', title: t('geodata.toasts.requested') })
      setPending(null)
      invalidate()
    },
    onError: (err, { action }) =>
      addToast({
        type: 'error',
        title: t('geodata.toasts.actionFailed'),
        message: areaActionErrorText(action, err),
        duration: 0,
      }),
    onSettled: () => setBusyAreaId(null),
  })

  const autoMutation = useMutation({
    mutationFn: (area: GeoArea) => updateGeoArea(area.id, { auto_update: !area.auto_update }),
    onSuccess: invalidate,
    onError: failed,
  })

  const cancelMutation = useMutation({
    mutationFn: (jobId: string) => cancelTaskRun(jobId),
    onSuccess: () => {
      addToast({ type: 'info', title: t('geodata.cancelRun.requested') })
      setCancelling(null)
      invalidate()
    },
    onError: err => {
      setCancelling(null)
      failed(err)
    },
  })

  // The areas are reloaded inside the mutation, also after a refusal: the
  // button stays locked until the row shows the new state, so a second
  // click cannot hit a change that is gone.
  const reloadPlanned = () =>
    Promise.all([
      queryClient.invalidateQueries({ queryKey: GEODATA_AREAS_KEY }),
      queryClient.invalidateQueries({ queryKey: ['admin-task-schedules'] }),
    ])
  const discardMutation = useMutation({
    mutationFn: async (change: GeoPlannedChange) => {
      try {
        await discardGeoPlannedChange(change.id)
      } finally {
        await reloadPlanned()
      }
    },
    onSuccess: () => {
      addToast({ type: 'info', title: t('geodata.planned.discarded') })
      invalidate()
    },
    onError: err =>
      addToast({
        type: 'error',
        title: t('geodata.planned.discardFailed'),
        message: discardPlannedChangeErrorText(err),
        duration: 0,
      }),
  })

  const deleteMutation = useMutation({
    mutationFn: (area: GeoArea) => deleteGeoArea(area.id),
    onSuccess: () => {
      addToast({ type: 'info', title: t('geodata.toasts.deleteRequested') })
      setDeleting(null)
      invalidate()
    },
    onError: err => {
      setDeleting(null)
      failed(err)
    },
  })

  /** Runs a row action after checking its plan; asks first when the plan needs a decision. */
  async function startAction(area: GeoArea, action: AreaRowAction) {
    if (action === 'cancel') {
      setCancelling(area)
      return
    }
    if (action === 'rebuild_outdated') {
      // Rebuilds only what changed and waits for no decision; the plan
      // preview has no estimate for it.
      setBusyAreaId(area.id)
      actionMutation.mutate({ area, action, ignoreDisk: false })
      return
    }
    setBusyAreaId(area.id)
    let plan: GeoPlan | undefined
    let planFailed = false
    let planError: unknown
    try {
      plan = await planGeodataChanges([planChangeFor(area, action)])
    } catch (err) {
      planFailed = true
      planError = err
    }
    // Informational warnings (database_unchecked, size_unknown, …) alone do
    // not ask: updating an area stays one click.
    // An update that downloads offline map cells says which (and from which
    // build) first.
    const needsDecision =
      planFailed ||
      plan === undefined ||
      planNeedsDecision(plan) ||
      (action === 'refresh' && planHasOffline(plan, area.id)) ||
      action === 'reimport' ||
      action === 'redownload' ||
      action === 'all_categories'
    if (!needsDecision) {
      actionMutation.mutate({ area, action, ignoreDisk: false })
      return
    }
    setBusyAreaId(null)
    setPending({ area, action, plan, planFailed, planError, ignoreDisk: false })
  }

  const areaLabel = (id: string) => {
    const area = areas.find(a => a.id === id)
    // Ids that are no area name a source (a catalogue entry).
    return area ? areaName(area) : regionName({ id })
  }

  // ── The decision dialog of a pending action ──
  function renderPending(p: PendingAction) {
    const asksRedownload = p.action === 'refresh' && hasWarning(p.plan, 'redownload_needed', p.area.id)
    const effectiveAction: WorkAction = asksRedownload ? 'redownload' : p.action
    const size = asksRedownload || p.action === 'redownload' ? redownloadSize(p.plan, p.area) : null
    const blocked = p.plan !== undefined && !p.plan.ok && !p.ignoreDisk
    const title = asksRedownload
      ? t('geodata.confirm.tooOldTitle')
      : t(`geodata.confirm.titles.${p.action}`, { label: areaName(p.area) })
    return (
      <ModalShell onClose={() => setPending(null)} maxWidth="max-w-lg" ariaLabel={title}>
        <div className="space-y-4">
          <h2 className="text-lg font-semibold text-neutral-900 dark:text-neutral-100">{title}</h2>
          {asksRedownload && (
            <p className="text-sm text-neutral-700 dark:text-neutral-300">
              {size
                ? t('geodata.confirm.tooOldMessage', { size: formatBytes(size), label: areaName(p.area) })
                : t('geodata.confirm.tooOldMessageNoSize', { label: areaName(p.area) })}
            </p>
          )}
          {p.action === 'all_categories' && (
            <p className="text-sm text-neutral-700 dark:text-neutral-300">
              {t('geodata.confirm.allCategoriesMessage')}
            </p>
          )}
          {p.action === 'refresh' && planHasOffline(p.plan, p.area.id) && (
            <p className="text-sm text-neutral-700 dark:text-neutral-300">
              {t('geodata.confirm.offlineRestKeepsBuild')}
            </p>
          )}
          {p.planFailed ? (
            <p className="text-sm text-amber-700 dark:text-amber-400">
              {geodataApiErrorCode(p.planError)
                ? t('geodata.plan.rejected', { reason: geodataApiErrorText(p.planError) })
                : t('geodata.plan.loadError')}
            </p>
          ) : (
            <PlanPreview
              plan={p.plan}
              areaLabel={areaLabel}
              ignoreDisk={p.ignoreDisk}
              onIgnoreDiskChange={v => setPending({ ...p, ignoreDisk: v })}
            />
          )}
          <div className="flex justify-end gap-2 pt-2">
            <button
              type="button"
              onClick={() => setPending(null)}
              className="cursor-pointer rounded-lg border border-neutral-300 dark:border-neutral-600 px-4 py-2 text-sm text-neutral-600 dark:text-neutral-300 hover:bg-neutral-100 dark:hover:bg-neutral-800"
            >
              {t('common.cancel')}
            </button>
            <button
              type="button"
              disabled={blocked || actionMutation.isPending}
              onClick={() =>
                actionMutation.mutate({
                  area: p.area,
                  action: effectiveAction,
                  ignoreDisk: p.plan !== undefined && !p.plan.ok && p.ignoreDisk,
                })
              }
              className="cursor-pointer rounded-lg bg-accent-DEFAULT px-4 py-2 text-sm font-medium text-white hover:bg-accent-600 disabled:cursor-not-allowed disabled:opacity-50"
            >
              {asksRedownload && size
                ? t('geodata.actions.redownloadSize', { size: formatBytes(size) })
                : p.plan !== undefined && !p.plan.ok
                  ? t('geodata.confirm.startAnyway')
                  : t('geodata.confirm.start')}
            </button>
          </div>
        </div>
      </ModalShell>
    )
  }

  const canAdd = offered.length > 0
  // Areas can be added or changed right now: the dialog starts from the server standard.
  const canOpenDialog = canAdd && !defaultsPending && !adoptionPending
  // Changes can be planned once the zone of the tasks is known (the day
  // starts there). No offered feature is needed: removing an area or
  // features is possible without one.
  const canPlan = !defaultsPending && !adoptionPending && tasksTimeZone !== null
  const notOffered = caps ? GEO_FEATURES.filter(f => !offered.includes(f)) : []

  // A link (e.g. from the route planner) opens the add dialog on a rectangle
  // once it is known whether areas can be added and how large they may be;
  // the parameters are removed so that reloading does not open it again.
  const prefillRequested = searchParams.get(PREFILL_ADD_PARAM) === 'bbox'
  const prefillRaw = searchParams.get(PREFILL_BBOX_PARAM)
  const prefillFeaturesRaw = searchParams.get(PREFILL_FEATURES_PARAM)
  const prefillReady = caps !== undefined && !defaultsPending && !storagePending && !settingsPending
  useEffect(() => {
    if (!prefillRequested || !prefillReady) return
    const parsed = parseBBoxParam(prefillRaw)
    const fitted = parsed ? fitPrefillRectangle(parsed, maxSqDeg) : null
    const wanted = parseFeaturesParam(prefillFeaturesRaw)
    const missing = wanted.filter(f => !offered.includes(f))
    if (fitted && canOpenDialog) {
      setDialog({
        mode: 'add',
        bbox: fitted.bbox,
        clamped: fitted.clamped,
        origin: 'link',
        features: wanted.filter(f => offered.includes(f)),
      })
    } else if (!fitted) {
      addToast({ type: 'warning', title: t('geodata.prefillInvalid') })
    }
    if (missing.length > 0) {
      // An area without the feature would not give the link's purpose (e.g. a route) its data.
      addToast({
        type: 'warning',
        title: t('geodata.prefillFeatureNotOffered', {
          count: missing.length,
          features: missing.map(featureLabel).join(', '),
        }),
        duration: 0,
      })
    }
    setSearchParams(
      prev => {
        const next = new URLSearchParams(prev)
        next.delete(PREFILL_ADD_PARAM)
        next.delete(PREFILL_BBOX_PARAM)
        next.delete(PREFILL_FEATURES_PARAM)
        return next
      },
      { replace: true },
    )
  }, [
    prefillRequested,
    prefillReady,
    prefillRaw,
    prefillFeaturesRaw,
    offered,
    maxSqDeg,
    canOpenDialog,
    setSearchParams,
    addToast,
    t,
  ])

  // "Annehmen": the area dialog starts from the request; its add also accepts the request.
  // A requested region that is an area already opens that area with the
  // requested functions added; its save links the request.
  const openRequest = (r: GeoAdminAreaRequest) => {
    const request: AreaDialogRequest = {
      id: r.id,
      features: r.features,
      requester: requesterName(r),
      note: r.note,
    }
    const existing = requestRegionArea(r, areas)
    if (existing) {
      setDialog({ mode: 'edit', area: existing, request })
      return
    }
    if (r.kind === 'catalog' && r.region_id) {
      setDialog({ mode: 'add', tab: 'catalog', regionIds: [r.region_id], request })
      return
    }
    const fitted = r.bbox ? fitPrefillRectangle(r.bbox, maxSqDeg) : null
    if (!fitted) {
      addToast({ type: 'warning', title: t('geodata.requests.admin.rectangleInvalid'), duration: 0 })
      return
    }
    setDialog({ mode: 'add', tab: 'bbox', bbox: fitted.bbox, clamped: fitted.clamped, origin: 'request', request })
  }

  const openTasks = () =>
    setSearchParams(prev => {
      const next = new URLSearchParams(prev)
      next.set('section', 'tasks')
      return next
    })

  return (
    <div className="space-y-6">
      <SettingsSection title={t('geodata.title')} description={t('geodata.description')}>
        <div className="flex flex-wrap items-start justify-between gap-3">
          <button
            type="button"
            className={primaryButtonClass}
            // The dialog starts from the server standard: wait until it is known.
            disabled={!canOpenDialog}
            onClick={() => setDialog({ mode: 'add' })}
          >
            <Plus size={15} aria-hidden="true" />
            {t('geodata.addRegion')}
          </button>
          <StorageSummary storage={storage} />
        </div>

        {adoptionPending && (
          <div
            role="status"
            className="flex items-start gap-2 rounded-lg border border-amber-300 dark:border-amber-700 bg-amber-50 dark:bg-amber-950/30 px-3 py-2 text-sm text-amber-800 dark:text-amber-300"
          >
            <AlertTriangle size={15} className="mt-0.5 shrink-0" aria-hidden="true" />
            <div>
              <p className="font-medium">{t('geodata.adoption.title')}</p>
              <p className="text-xs">{t('geodata.adoption.message')}</p>
            </div>
          </div>
        )}

        {!canAdd && caps && (
          <p className="text-xs text-amber-700 dark:text-amber-400">{t('geodata.noFeatureOffered')}</p>
        )}
        {canAdd && notOffered.length > 0 && (
          <p className="text-xs text-neutral-500 dark:text-neutral-400">
            {t('geodata.someFeaturesNotOffered', { features: notOffered.map(featureLabel).join(', ') })}
          </p>
        )}

        {storage && storage.unassigned_osm_rows > 0 && (
          <p className="flex items-start gap-1.5 text-xs text-amber-700 dark:text-amber-400">
            <AlertTriangle size={13} className="mt-0.5 shrink-0" aria-hidden="true" />
            {t('geodata.unassignedRows', { count: storage.unassigned_osm_rows })}
          </p>
        )}

        {areasQuery.isError ? (
          <p role="alert" className="text-sm text-red-700 dark:text-red-400">
            {t('geodata.loadError')}
          </p>
        ) : areasQuery.isLoading ? (
          <p className="text-sm text-neutral-500">{t('common.loading')}</p>
        ) : areas.length === 0 ? (
          <p className="text-sm text-neutral-500 dark:text-neutral-400">{t('geodata.empty')}</p>
        ) : (
          <AreaTable
            areas={areas}
            refreshEnabled={refreshEnabled}
            activeRun={activeRun}
            busyAreaId={busyAreaId}
            onAction={(area, action) => void startAction(area, action)}
            onEdit={area => setDialog({ mode: 'edit', area })}
            onToggleAutoUpdate={area => autoMutation.mutate(area)}
            onDelete={area => setDeleting(area)}
            onOpenTasks={openTasks}
            actionsDisabled={adoptionPending}
            onPlanChange={canPlan ? area => setPlanning(area) : undefined}
            onDiscardPlannedChange={(_, change) => discardMutation.mutate(change)}
            discardingId={discardMutation.isPending ? discardMutation.variables?.id : null}
            timeZone={tasksTimeZone}
          />
        )}

        <LandmarksStatus landmarks={storage?.landmarks} />

        {schedules !== undefined && areas.some(a => a.features.includes('osm_data')) && (
          <p className="text-xs text-neutral-600 dark:text-neutral-400">
            {nextRefresh?.next_run_at
              ? t('geodata.nextUpdate', {
                  time: formatDateTime(nextRefresh.next_run_at),
                  schedule: describeTiming(nextRefresh.timing),
                })
              : enabledRefresh.length > 0
                ? t('geodata.nextUpdateUnknown')
                : t('geodata.autoUpdatesOff')}{' '}
            <button type="button" className={linkButtonClass} onClick={openTasks}>
              {t('geodata.changeInTasks')}
            </button>
          </p>
        )}
      </SettingsSection>

      <AreaRequestsAdmin areas={areas} canApprove={canOpenDialog} onApprove={openRequest} />

      <div className="space-y-3">
        {/* Suggestions are about areas with map data. */}
        {offered.includes('osm_data') && (
          <SuggestionsPanel
            canAdd={canOpenDialog}
            maxSqDeg={maxSqDeg}
            onAddCountry={s => setDialog({ mode: 'add', regionIds: [s.region_id], preset: 'analysis' })}
            onAddRectangle={(s, bbox, clamped) =>
              setDialog({
                mode: 'add',
                bbox,
                clamped,
                origin: 'activities',
                rectLabel: t('geodata.suggestions.rectName', {
                  region: regionName({ id: s.region_id, iso: s.iso, label: s.label }),
                }),
                preset: 'analysis',
              })
            }
            onEditArea={id => {
              const area = areas.find(a => a.id === id)
              if (area) setDialog({ mode: 'edit', area, preset: 'analysis' })
              else invalidate()
            }}
          />
        )}
        {featureConfigured(caps, 'osm_import') && (
          <Collapsible title={t('geodata.sections.statistics')}>
            <StatisticsContent />
          </Collapsible>
        )}
        <Collapsible title={t('geodata.sections.services')}>
          <p className="text-xs text-neutral-500 dark:text-neutral-400">
            {t('settings.adminMapTiles.routing.description')}
          </p>
          <RoutingServicesPanel />
          <TileServerPanel />
        </Collapsible>
        {storage?.offline && (
          <Collapsible title={t('geodata.offline.section.title')}>
            <OfflineMapSection offline={storage.offline} areas={areas} actionsDisabled={adoptionPending} />
          </Collapsible>
        )}
        {offered.length > 0 && (
          <Collapsible title={t('geodata.sections.defaults')}>
            <DefaultsEditor offered={offered} defaults={defaults} />
            <MaxBBoxEditor />
            <DerivedSettingsEditor defaults={defaults} areas={areasQuery.data} />
          </Collapsible>
        )}
        {storage && (
          <Collapsible title={t('geodata.sections.unassigned')}>
            <UnassignedDataPanel
              storage={storage}
              maxSqDeg={maxSqDeg}
              canCreateArea={canOpenDialog}
              actionsDisabled={adoptionPending}
              onCreateArea={(bbox, clamped) => setDialog({ mode: 'add', bbox, clamped })}
            />
          </Collapsible>
        )}
        {featureConfigured(caps, 'dem_correction') && (
          <Collapsible title={t('geodata.sections.elevation')}>
            <ElevationDetailsPanel />
          </Collapsible>
        )}
        <Collapsible title={t('geodata.sections.expert')}>
          <ExpertActionsPanel hasOsmData={hasOsmData} />
        </Collapsible>
      </div>

      {dialog && (
        <AreaDialog
          mode={dialog.mode}
          area={dialog.mode === 'edit' ? dialog.area : undefined}
          areas={areas}
          offered={offered}
          defaults={defaults}
          allCategories={allCategories}
          initialBBox={dialog.mode === 'add' ? dialog.bbox : undefined}
          initialBBoxClamped={dialog.mode === 'add' ? dialog.clamped : undefined}
          initialBBoxOrigin={dialog.mode === 'add' ? dialog.origin : undefined}
          initialFeatures={dialog.mode === 'add' ? dialog.features : undefined}
          initialRectLabel={dialog.mode === 'add' ? dialog.rectLabel : undefined}
          initialRegionIds={dialog.mode === 'add' ? dialog.regionIds : undefined}
          initialTab={dialog.mode === 'add' ? dialog.tab : undefined}
          request={dialog.request}
          initialPreset={dialog.preset}
          timeZone={tasksTimeZone}
          onClose={() => setDialog(null)}
        />
      )}
      {planning && tasksTimeZone && (
        <PlanChangeDialog
          area={planning}
          areas={areas}
          offered={offered}
          brouterMode={defaults?.brouter_mode}
          timeZone={tasksTimeZone}
          onClose={() => setPlanning(null)}
        />
      )}
      {pending && renderPending(pending)}
      {cancelling?.working_job_id && (
        <ConfirmModal
          title={t('geodata.cancelRun.title', { label: areaName(cancelling) })}
          message={t('geodata.cancelRun.message')}
          confirmLabel={t('geodata.cancelRun.confirm')}
          isPending={cancelMutation.isPending}
          onConfirm={() => cancelling.working_job_id && cancelMutation.mutate(cancelling.working_job_id)}
          onClose={() => setCancelling(null)}
        />
      )}
      {deleting && (
        <ConfirmModal
          title={t('geodata.delete.title', { label: areaName(deleting) })}
          message={areaDeleteMessage(deleting, areas)}
          confirmLabel={t('geodata.delete.confirm')}
          isPending={deleteMutation.isPending}
          onConfirm={() => deleteMutation.mutate(deleting)}
          onClose={() => setDeleting(null)}
        />
      )}
    </div>
  )
}
