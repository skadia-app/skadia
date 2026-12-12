// "Region hinzufügen" and, prefilled, "Funktionen ändern": region choice
// (several catalogue regions at once, or a rectangle drawn on a map),
// features with presets and requirements, automatic updates, categories as
// an expert option, and the plan of the change ("Was passiert").
import { useId, useMemo, useState } from 'react'
import { keepPreviousData, useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { ChevronDown, ChevronRight } from 'lucide-react'
import { ModalShell } from '@/components/ui/ModalShell'
import { ModalHeader } from '@/components/ui/ModalHeader'
import ConfirmModal from '@/components/ConfirmModal'
import { useDebounce } from '@/lib/useDebounce'
import { useToast } from '@/lib/toast'
import { i18n } from '@/i18n/i18n'
import {
  GEODATA_ADMIN_REQUESTS_KEY,
  GEODATA_AREAS_KEY,
  GEODATA_CATALOG_KEY,
  GEODATA_PLAN_KEY,
  GEODATA_STORAGE_KEY,
  GEODATA_SUGGESTIONS_KEY,
  type CreateGeoAreaRequest,
  type CreateGeoBBoxAreaRequest,
  GEO_BBOX_API_ERRORS,
  GEO_OFFLINE_API_ERRORS,
  GEO_OFFLINE_DETAILS,
  GEO_OFFLINE_DETAIL_DEFAULT,
  GEO_OFFLINE_PLAN_WARNINGS,
  GEO_REQUEST_API_ERRORS,
  GEO_REQUEST_NOTE_MAX,
  type GeoArea,
  type GeoBBox,
  type GeoBRouterMode,
  type GeoCatalogEntry,
  type GeoDefaults,
  type GeoFeature,
  type GeoPlan,
  type GeoPlanChange,
  type UpdateGeoAreaRequest,
  approveGeoAreaRequest,
  createGeoArea,
  dependentsOf,
  geodataApiErrorCode,
  geodataApiErrorDetails,
  geodataApiStatus,
  fetchGeodataCatalog,
  maxBBoxSqDegFrom,
  planGeoAreaChange,
  planGeodataChanges,
  sortFeatures,
  updateGeoArea,
  withRequirements,
} from '@/api/geodata'
import { getAdminSettings } from '@/api/adminSettings'
import { ADMIN_SETTINGS_KEY } from '@/lib/queryKeys'
import { TASK_SCHEDULES_KEY } from '@/api/tasks'
import BBoxPicker, {
  BBOX_MAX_LAT,
  BBOX_MAX_LON,
  BBOX_MIN_SIDE_DEG,
  bboxAreaSqDeg,
  clampBBox,
  sameBBox,
  validateBBox,
} from './BBoxPicker'
import CatalogRegionList from './CatalogRegionList'
import { areaUpdateAction } from './AreaTable'
import RegionTabList, { type RegionTab, regionPanelId, regionTabId } from './RegionTabList'
import { areaRequestErrorText } from './areaRequestLabels'
import PlanPreview from './PlanPreview'
import {
  type CategoryGroup,
  areaName,
  categoryGroup,
  categoryImpacts,
  categoryLabel,
  categoryUseLabel,
  earliestPlanDay,
  featureHelp,
  featureLabel,
  featureList,
  formatKnownBytes,
  formatDay,
  geodataApiErrorText,
  offlineUnavailableText,
  planWarningText,
  regionName,
} from './geodataLabels'

/** Plan entry id of the rectangle the dialog adds (the first rectangle add of the plan). */
const NEW_RECTANGLE_PLAN_ID = 'new-1'

export type AddTab = RegionTab

const inputClass =
  'rounded-md border border-neutral-300 dark:border-neutral-700 bg-white dark:bg-neutral-900 px-2 py-1 text-sm text-neutral-900 dark:text-neutral-100'

interface OfflineDetailSelectProps {
  value: number
  onChange: (zoom: number) => void
  /** Size per detail level in bytes; a level without a figure shows no size. */
  sizes?: Record<number, number> | null
}

/** Detail level of the offline map with the size of every level where it is known. */
export function OfflineDetailSelect({ value, onChange, sizes }: OfflineDetailSelectProps) {
  const { t } = useTranslation()
  const id = useId()
  const options = [...new Set([...GEO_OFFLINE_DETAILS, value])].sort((a, b) => a - b)
  return (
    <div className="ml-6 space-y-1">
      <label htmlFor={id} className="block text-sm font-medium text-neutral-800 dark:text-neutral-200">
        {t('geodata.offline.detail')}
      </label>
      <select
        id={id}
        value={value}
        onChange={e => onChange(Number(e.target.value))}
        className={`${inputClass} max-w-full`}
      >
        {options.map(zoom => {
          const bytes = sizes?.[zoom]
          return (
            <option key={zoom} value={zoom}>
              {bytes != null && bytes >= 0
                ? t('geodata.offline.detailOption', { zoom, size: formatKnownBytes(bytes) })
                : t('geodata.offline.detailOptionNoSize', { zoom })}
            </option>
          )
        })}
      </select>
      {sizes && <p className="text-xs text-neutral-600 dark:text-neutral-300">{t('geodata.offline.tileSizes')}</p>}
      <p className="text-xs text-neutral-500 dark:text-neutral-400">{t('geodata.offline.detailHelp')}</p>
    </div>
  )
}

/** Detail level to send for an area: with the feature when it is added, else only when it changes. */
export function offlineDetailChange(
  area: GeoArea,
  features: readonly GeoFeature[],
  detail: number,
): number | undefined {
  if (!features.includes('offline_map')) return undefined
  const changed = detail !== (area.offline_detail ?? GEO_OFFLINE_DETAIL_DEFAULT)
  return !area.features.includes('offline_map') || changed ? detail : undefined
}

/**
 * Text of an error of the geodata admin API; a refused rectangle names the
 * broken rule with the picker's texts.
 */
export function rectangleAwareErrorText(err: unknown, bbox: GeoBBox | null, locale: string): string {
  if (geodataApiErrorCode(err) !== GEO_BBOX_API_ERRORS.bboxInvalid) return geodataApiErrorText(err)
  const details = geodataApiErrorDetails(err) ?? {}
  const fmt = (n: number, digits = 2) => new Intl.NumberFormat(locale, { maximumFractionDigits: digits }).format(n)
  const max = typeof details.max_sq_deg === 'number' ? details.max_sq_deg : null
  switch (details.rule) {
    case 'range':
      return i18n.t('geodata.bboxPicker.errors.range', { lon: fmt(BBOX_MAX_LON), lat: fmt(BBOX_MAX_LAT) })
    case 'side':
      return i18n.t('geodata.bboxPicker.errors.side', { min: fmt(BBOX_MIN_SIDE_DEG) })
    case 'area':
      if (bbox && max !== null) {
        return i18n.t('geodata.bboxPicker.errors.area', { area: fmt(bboxAreaSqDeg(bbox), 1), max: fmt(max, 1) })
      }
      break
    default:
      break
  }
  return geodataApiErrorText(err)
}

/**
 * A rectangle the add dialog can open with: as it is when it keeps the
 * rules, else shrunk around its centre to the largest allowed size
 * (`clamped`). Null when no valid rectangle results.
 */
export function fitPrefillRectangle(b: GeoBBox, maxSqDeg: number): { bbox: GeoBBox; clamped: boolean } | null {
  if (validateBBox(b, maxSqDeg) === null) return { bbox: b, clamped: false }
  const clamped = clampBBox(b, maxSqDeg)
  if (!clamped || validateBBox(clamped, maxSqDeg) !== null) return null
  return { bbox: clamped, clamped: true }
}

/** Delay between the last change in the dialog and the plan request. */
export const PLAN_DEBOUNCE_MS = 500

const CATEGORY_GROUPS: CategoryGroup[] = ['pois', 'ways', 'areas']

const presetClass =
  'px-2.5 py-1 rounded-md text-xs font-medium border border-neutral-300 dark:border-neutral-700 text-neutral-700 dark:text-neutral-200 hover:bg-neutral-100 dark:hover:bg-neutral-800 cursor-pointer disabled:opacity-50 disabled:cursor-not-allowed'

export interface AreaDialogProps {
  mode: 'add' | 'edit'
  /** The area to edit (mode `edit`). */
  area?: GeoArea
  /** Existing areas: their names label plan lines. */
  areas: GeoArea[]
  /** Features this server offers, in canonical order. */
  offered: GeoFeature[]
  /** Server standard for new areas, already restricted to the offered features. */
  defaults: GeoDefaults | undefined
  /** Every import category of the running version. */
  allCategories: readonly string[]
  /** Tab the add dialog opens on; the rectangle tab when `initialBBox` is given. */
  initialTab?: AddTab
  /** Rectangle the add dialog starts with (e.g. the extent of data without an area). */
  initialBBox?: GeoBBox
  /** `initialBBox` was cut to the size limits: the dialog says so. */
  initialBBoxClamped?: boolean
  /**
   * What `initialBBox` was drawn around, for the note on a cut rectangle:
   * data without an area (default), the admin's own activities, or a link.
   */
  initialBBoxOrigin?: PrefillOrigin
  /** Name the rectangle starts with. */
  initialRectLabel?: string
  /**
   * The area request this dialog approves. Add mode: the region or
   * rectangle is fixed by the request, its functions are the start, and the
   * add carries the request id (and the note to the requester) so one
   * transaction creates the area and accepts the request; the caller
   * prefills `initialRegionIds` or `initialBBox` (origin `'request'`) and
   * sets `initialTab` to the kind. Edit mode (the requested region is an
   * area already): the functions asked for are added to the area's, and
   * after the save the request is linked to the area.
   */
  request?: AreaDialogRequest
  /** Catalogue regions the add dialog starts with selected. */
  initialRegionIds?: readonly string[]
  /**
   * Preset the features start from: in the add dialog instead of the server
   * standard; in the edit dialog its features are added to the area's.
   */
  initialPreset?: PresetKey
  /**
   * Features the add dialog selects in addition to its start (preset or
   * server standard), with their requirements; only offered ones count.
   */
  initialFeatures?: readonly GeoFeature[]
  /**
   * Zone of the tasks (`tasks.timezone`): a planned removal runs at the start
   * of its day there. Without it, the removal is not offered: the browser's
   * zone could name a day that has begun for the server already.
   */
  timeZone?: string | null
  now?: Date
  onClose: () => void
}

/** What a prefilled rectangle was drawn around. */
export type PrefillOrigin = 'data' | 'activities' | 'link' | 'request'

/** The part of an area request the dialog shows and uses. */
export interface AreaDialogRequest {
  id: string
  /** Functions the user asked for. */
  features: readonly GeoFeature[]
  /** Name of the requesting user. */
  requester: string
  /** Note of the requester; empty without one. */
  note: string
}

export type PresetKey = 'all' | 'analysis' | 'routing' | 'offlineOnly'

interface Preset {
  key: PresetKey
  features: GeoFeature[]
  autoUpdate?: boolean
}

function presetsFor(offered: GeoFeature[], defaults: GeoDefaults | undefined): Preset[] {
  const mode = defaults?.brouter_mode
  const restrict = (fs: GeoFeature[]) => sortFeatures(fs.filter(f => offered.includes(f)))
  const standard = restrict(withRequirements(defaults?.features ?? offered, mode))
  return [
    {
      key: 'all',
      // A standard without any offered feature falls back to everything offered.
      features: standard.length > 0 ? standard : sortFeatures(offered),
      autoUpdate: defaults?.auto_update ?? true,
    },
    { key: 'analysis', features: restrict(['osm_data', 'elevation']), autoUpdate: false },
    // In build mode the routing segments need the map data they are built from.
    { key: 'routing', features: restrict(withRequirements(['routing_brouter'], mode)) },
    { key: 'offlineOnly', features: restrict(['offline_map']) },
  ]
}

/** Sizes of the offline map's detail levels, summed over the areas of a plan; null without figures. */
function offlineSizes(plan: GeoPlan | undefined): Record<number, number> | null {
  if (!plan?.areas.length) return null
  // Only report a sum when every selected area has an estimate for that zoom.
  const sums: Record<number, number> = {}
  for (const zoom of GEO_OFFLINE_DETAILS) {
    const bytes = plan.areas.map(a => a.offline?.by_zoom?.[zoom])
    if (bytes.every((n): n is number => n !== undefined && Number.isFinite(n) && n >= 0)) {
      sums[zoom] = bytes.reduce((total, n) => total + n, 0)
    }
  }
  return Object.keys(sums).length ? sums : null
}

function sameSet(a: readonly string[], b: readonly string[]): boolean {
  return a.length === b.length && a.every(x => b.includes(x))
}

/** API errors of a plan that do not reject the change itself (it may work moments later). */
const TRANSIENT_PLAN_ERRORS = new Set(['area_working'])

/** A plan request the server rejected for the change itself (4xx other than transient codes). */
function planRejected(err: unknown): boolean {
  const status = geodataApiStatus(err)
  if (status == null || status < 400 || status >= 500) return false
  return !TRANSIENT_PLAN_ERRORS.has(geodataApiErrorCode(err) ?? '')
}

export interface FeatureListProps {
  /** Features shown, in canonical order. */
  listed: readonly GeoFeature[]
  selected: readonly GeoFeature[]
  /** Features this server offers; one not offered can be removed but not added. */
  offered: readonly GeoFeature[]
  brouterMode?: GeoBRouterMode
  onToggle: (feature: GeoFeature, checked: boolean) => void
}

/**
 * Checkboxes of the features with their help, the features that require a
 * selected one (it is locked while they are selected) and the note for
 * features this server does not offer.
 */
export function FeatureList({ listed, selected, offered, brouterMode, onToggle }: FeatureListProps) {
  const { t } = useTranslation()
  return (
    <ul className="space-y-1.5">
      {listed.map(f => {
        const dependents = dependentsOf(f, selected, brouterMode)
        const locked = selected.includes(f) && dependents.length > 0
        const notOffered = !offered.includes(f)
        const help = featureHelp(f, brouterMode)
        return (
          <li key={f}>
            <label className="flex items-start gap-2 text-sm text-neutral-800 dark:text-neutral-200">
              <input
                type="checkbox"
                className="mt-1 shrink-0 accent-accent-DEFAULT"
                checked={selected.includes(f)}
                disabled={locked || (notOffered && !selected.includes(f))}
                onChange={e => onToggle(f, e.target.checked)}
              />
              <span>
                {featureLabel(f)}
                {help && <span className="block text-xs text-neutral-500 dark:text-neutral-400">{help}</span>}
                {locked && (
                  <span className="block text-xs text-neutral-500 dark:text-neutral-400">
                    {t('geodata.dialog.requiredBy', {
                      features: dependents.map(featureLabel).join(', '),
                    })}
                  </span>
                )}
                {notOffered && (
                  <span className="block text-xs text-amber-700 dark:text-amber-400">
                    {t('geodata.dialog.notOffered')}
                  </span>
                )}
              </span>
            </label>
          </li>
        )
      })}
    </ul>
  )
}

/** Adding one of several regions failed; `created` were added before it. */
class AddRegionError extends Error {
  constructor(
    readonly regionId: string,
    readonly created: string[],
    readonly reason: unknown,
  ) {
    super(`adding region ${regionId} failed`)
  }
}

export default function AreaDialog({
  mode,
  area,
  areas,
  offered,
  defaults,
  allCategories,
  initialTab,
  initialBBox,
  initialBBoxClamped = false,
  initialBBoxOrigin = 'data',
  initialRectLabel = '',
  request,
  initialRegionIds,
  initialPreset,
  initialFeatures,
  timeZone,
  now,
  onClose,
}: AreaDialogProps) {
  const { t, i18n } = useTranslation()
  const { addToast } = useToast()
  const queryClient = useQueryClient()
  const titleId = useId()
  const tabsId = useId()
  const nameId = useId()
  const nameHintId = useId()
  const autoId = useId()
  const allCatsId = useId()
  const removeLaterId = useId()
  const removeDateId = useId()
  const removeHintId = useId()
  const legacyConfirmId = useId()

  const presets = useMemo(() => presetsFor(offered, defaults), [offered, defaults])
  const brouterMode = defaults?.brouter_mode
  const initialCategories = area && area.categories.length > 0 ? area.categories : null

  const [tab, setTab] = useState<AddTab>(() => initialTab ?? (initialBBox ? 'bbox' : 'catalog'))
  const [regionIds, setRegionIds] = useState<string[]>(() => [...(initialRegionIds ?? [])])
  const [bbox, setBBox] = useState<GeoBBox | null>(initialBBox ?? null)
  const [rectLabel, setRectLabel] = useState(initialRectLabel)
  // The preset to start from; an empty preset (nothing of it offered) falls back to the standard.
  const startPreset = presets.find(p => p.key === initialPreset && p.features.length > 0)
  const [features, setFeatures] = useState<GeoFeature[]>(() => {
    if (!area && request) {
      // The functions asked for (with what they require); the standard when none of them is offered.
      const asked = withRequirements(request.features, brouterMode).filter(f => offered.includes(f))
      return asked.length > 0 ? asked : presets[0].features
    }
    if (area && request) {
      // The area's functions plus the offered ones the request asks for.
      const asked = request.features.filter(f => offered.includes(f))
      return withRequirements([...area.features, ...asked], brouterMode)
    }
    if (!area) {
      const start = (startPreset ?? presets[0]).features
      const extra = (initialFeatures ?? []).filter(f => offered.includes(f))
      if (extra.length === 0) return start
      return withRequirements([...start, ...extra], brouterMode).filter(f => offered.includes(f))
    }
    if (!startPreset) return sortFeatures(area.features)
    return withRequirements([...area.features, ...startPreset.features], brouterMode)
  })
  const [autoUpdate, setAutoUpdate] = useState<boolean>(() => {
    if (!area) return (startPreset ?? presets[0]).autoUpdate ?? true
    // Automatic updates only refresh map data: an area that gains map data
    // takes the preset's choice, one that had map data keeps its own.
    if (startPreset?.autoUpdate !== undefined && !area.features.includes('osm_data')) return startPreset.autoUpdate
    return area.auto_update
  })
  const [explicitCategories, setExplicitCategories] = useState<string[] | null>(initialCategories)
  const [showCategories, setShowCategories] = useState(initialCategories !== null)
  const [ignoreDisk, setIgnoreDisk] = useState(false)
  // Detail level (zoom) of the offline map; sent only while the feature is selected.
  const [offlineDetail, setOfflineDetail] = useState<number>(area?.offline_detail ?? GEO_OFFLINE_DETAIL_DEFAULT)
  // The managed offline map replaces a manually placed archive: confirmed by the admin.
  const [confirmLegacy, setConfirmLegacy] = useState(false)
  // The server asked for the confirmation although the preview did not.
  const [legacyRequired, setLegacyRequired] = useState(false)
  const [confirmRemoveOSM, setConfirmRemoveOSM] = useState(false)
  const [submitError, setSubmitError] = useState<string | null>(null)
  // Note to the requester with the approval.
  const [requestNote, setRequestNote] = useState('')
  const requestNoteId = useId()
  // Functions the request asks for that this server does not offer (any more).
  const notOfferedAsked = request ? request.features.filter(f => !offered.includes(f)) : []
  // A trip in one step: the new areas are removed again on a later day.
  const earliestRemoval = earliestPlanDay(now ?? new Date(), timeZone)
  const [removeLater, setRemoveLater] = useState(false)
  // Null until the admin picks a day: the default follows the earliest day,
  // which moves when the zone of the tasks arrives after the dialog opened.
  const [pickedRemoveDate, setRemoveDate] = useState<string | null>(null)
  const removeDate = pickedRemoveDate ?? earliestRemoval
  const [confirmRemoval, setConfirmRemoval] = useState(false)

  const { data: catalog, isLoading: catalogLoading } = useQuery({
    queryKey: GEODATA_CATALOG_KEY,
    queryFn: fetchGeodataCatalog,
    enabled: mode === 'add',
  })

  const { data: adminSettings } = useQuery({
    queryKey: ADMIN_SETTINGS_KEY,
    queryFn: getAdminSettings,
    enabled: mode === 'add',
    staleTime: 60_000,
  })
  const maxSqDeg = maxBBoxSqDegFrom(adminSettings)

  const catalogEntry = (id: string) => catalog?.find(c => c.id === id)
  const selectedRegions: GeoCatalogEntry[] = regionIds
    .map(catalogEntry)
    .filter((c): c is GeoCatalogEntry => c !== undefined)

  const listedFeatures = sortFeatures([...offered, ...(area?.features ?? [])])
  const hasOSM = features.includes('osm_data')
  const hasOffline = features.includes('offline_map')
  const hadOffline = mode === 'edit' && !!area?.features.includes('offline_map')
  const offlineBody = hasOffline ? { offline_detail: offlineDetail } : {}
  const removesOSM = mode === 'edit' && !!area?.features.includes('osm_data') && !hasOSM

  // ── Request bodies and the plan of the change ──
  // A selection of every category is "all" (empty list): an explicit full
  // list would miss categories that later versions add.
  const allSelected = explicitCategories === null || sameSet(explicitCategories, allCategories)
  const categoriesValue = allSelected ? [] : (explicitCategories ?? [])
  const createBodyFor = (regionId: string): CreateGeoAreaRequest => ({
    kind: 'catalog',
    region_id: regionId,
    features,
    // Automatic updates only refresh map data.
    ...(hasOSM ? { auto_update: autoUpdate } : {}),
    ...(allSelected ? {} : { categories: categoriesValue }),
    ...offlineBody,
  })
  const rectName = rectLabel.trim()
  const rectangleReady =
    mode === 'add' && tab === 'bbox' && bbox !== null && validateBBox(bbox, maxSqDeg) === null && rectName !== ''
  const rectangleBody = (): CreateGeoBBoxAreaRequest => ({
    kind: 'bbox',
    label: rectName,
    bbox: bbox as GeoBBox,
    features,
    ...(hasOSM ? { auto_update: autoUpdate } : {}),
    ...(allSelected ? {} : { categories: categoriesValue }),
    ...offlineBody,
  })
  const addReady = tab === 'catalog' ? regionIds.length > 0 : rectangleReady
  const patchBody: UpdateGeoAreaRequest = {}
  if (mode === 'edit' && area) {
    if (!sameSet(features, area.features)) patchBody.features = features
    const storedAll = area.categories.length === 0 || sameSet(area.categories, allCategories)
    if (storedAll !== allSelected || (!allSelected && !sameSet(categoriesValue, area.categories))) {
      patchBody.categories = categoriesValue
    }
    if (hasOSM && autoUpdate !== area.auto_update) patchBody.auto_update = autoUpdate
    const detailChange = offlineDetailChange(area, features, offlineDetail)
    if (detailChange !== undefined) patchBody.offline_detail = detailChange
  }
  // Linking a request to an area is a change of its own, also without a change of the area.
  const hasChanges = mode === 'add' ? addReady : Object.keys(patchBody).length > 0 || !!request
  // Only feature and category changes cause work; automatic updates alone need no plan.
  const planNeeded =
    mode === 'add'
      ? addReady
      : patchBody.features !== undefined || patchBody.categories !== undefined || patchBody.offline_detail !== undefined
  const changes: GeoPlanChange[] = !planNeeded
    ? []
    : mode === 'add'
      ? tab === 'bbox'
        ? [{ op: 'add', area: rectangleBody() }]
        : regionIds.map(id => ({ op: 'add', id, area: createBodyFor(id) }))
      : area
        ? [{ op: 'update', id: area.id, area: patchBody }]
        : []
  const changesKey = JSON.stringify(changes)
  const debouncedKey = useDebounce(changesKey, PLAN_DEBOUNCE_MS)
  const planQuery = useQuery({
    queryKey: [...GEODATA_PLAN_KEY, debouncedKey],
    queryFn: () => planGeodataChanges(JSON.parse(debouncedKey) as GeoPlanChange[]),
    enabled: planNeeded && debouncedKey === changesKey,
    placeholderData: keepPreviousData,
    staleTime: 0,
    gcTime: 0,
  })
  const planCurrent = planNeeded && debouncedKey === changesKey && !planQuery.isFetching && !planQuery.isPlaceholderData
  const plan = planNeeded ? planQuery.data : undefined
  const planBlocks = planCurrent && plan !== undefined && !plan.ok && !ignoreDisk
  const planPending = planNeeded && !planCurrent && !planQuery.isError
  // A change the server rejects (unknown category, function not offered, …)
  // would fail the same way on submit.
  const planRefused = planNeeded && planQuery.isError && planRejected(planQuery.error)

  // An area that has the offline map already shows the sizes of the detail
  // levels before anything changes: a preview of a change to another level
  // carries the figures of every level. A failed request leaves the plain labels.
  const sizingArea = mode === 'edit' && hadOffline && hasOffline && !planNeeded ? area : undefined
  const sizingQuery = useQuery({
    queryKey: [...GEODATA_PLAN_KEY, 'offline-sizes', sizingArea?.id, sizingArea?.offline_detail],
    queryFn: () => {
      const stored = sizingArea?.offline_detail ?? GEO_OFFLINE_DETAIL_DEFAULT
      const other = stored === 15 ? 14 : 15
      return planGeodataChanges([{ op: 'update', id: sizingArea?.id, area: { offline_detail: other } }])
    },
    enabled: sizingArea !== undefined,
    staleTime: 5 * 60_000,
    retry: false,
  })
  const sizes = offlineSizes(planNeeded ? plan : sizingQuery.data)
  const planWarnings = planNeeded ? (plan?.warnings ?? []) : []
  // PATCH cannot authorize a full download. A pending refresh needs the
  // separate update action and its confirmation before this edit can run.
  const currentArea = area && (areas.find(a => a.id === area.id) ?? area)
  const update = currentArea && areaUpdateAction(currentArea)
  const updateAction = update?.inMenu ? t('geodata.plan.menuAction', { action: update.label }) : update?.label
  const requiresUpdate = mode === 'edit' && planWarnings.some(w => w.code === 'redownload_needed')
  const unavailableWarning = hasOffline
    ? planWarnings.find(w => w.code === GEO_OFFLINE_PLAN_WARNINGS.unavailable)
    : undefined
  const offlineUnavailable = unavailableWarning !== undefined
  const needsLegacyConfirm =
    hasOffline && (legacyRequired || planWarnings.some(w => w.code === GEO_OFFLINE_PLAN_WARNINGS.legacyArchive))

  const regionLabel = (id: string) => {
    const entry = catalogEntry(id)
    return entry ? regionName(entry) : regionName({ id })
  }
  const listFormat = new Intl.ListFormat(i18n.language || 'de', { style: 'long', type: 'conjunction' })

  const invalidateAreas = () => {
    queryClient.invalidateQueries({ queryKey: GEODATA_AREAS_KEY })
    queryClient.invalidateQueries({ queryKey: GEODATA_CATALOG_KEY })
    queryClient.invalidateQueries({ queryKey: GEODATA_STORAGE_KEY })
    queryClient.invalidateQueries({ queryKey: GEODATA_SUGGESTIONS_KEY })
    queryClient.invalidateQueries({ queryKey: GEODATA_ADMIN_REQUESTS_KEY })
    // A planned removal is a schedule of the tasks.
    queryClient.invalidateQueries({ queryKey: TASK_SCHEDULES_KEY })
  }

  const removeDateValid = /^\d{4}-\d{2}-\d{2}$/.test(removeDate) && removeDate >= earliestRemoval
  /** Day the new areas are removed again; null when none is chosen. */
  const offersRemoval = mode === 'add' && !!timeZone
  const removeOn = offersRemoval && removeLater && removeDateValid ? removeDate : null

  /**
   * Plans the removal of a new area; a refusal is reported, the area stays.
   * True when the removal is planned (or none was asked for).
   */
  const planRemoval = async (id: string, label: string): Promise<boolean> => {
    if (!removeOn) return true
    try {
      await planGeoAreaChange(id, { date: removeOn, delete: true })
      return true
    } catch (err) {
      addToast({
        type: 'warning',
        title: t('geodata.dialog.removalNotPlanned', { label }),
        message: geodataApiErrorText(err),
        duration: 0,
      })
      return false
    }
  }

  /**
   * Links the request to the saved area. The area stays saved when the link
   * fails: a request decided or withdrawn meanwhile, or another refusal, is
   * reported on its own.
   */
  const linkRequest = async (saved: GeoArea, note: string) => {
    if (!request) return
    try {
      await approveGeoAreaRequest(request.id, saved.id, note || undefined)
    } catch (err) {
      const code = geodataApiErrorCode(err)
      const gone = code === GEO_REQUEST_API_ERRORS.notPending || code === GEO_REQUEST_API_ERRORS.notFound
      addToast({
        type: 'warning',
        title: t(gone ? 'geodata.requests.admin.goneAreaSaved' : 'geodata.requests.admin.linkFailedAreaSaved'),
        ...(gone ? {} : { message: areaRequestErrorText(err, 0) }),
        duration: 0,
      })
    }
  }

  const saveMutation = useMutation({
    mutationFn: async (): Promise<{ count: number; warnings: string[]; removalsPlanned: boolean }> => {
      const override = plan && !plan.ok && ignoreDisk ? { ignore_disk_check: true } : {}
      // The plan never sees the request id: only the add itself accepts the request.
      const note = requestNote.trim()
      const accepting = request ? { request_id: request.id, ...(note ? { request_note: note } : {}) } : {}
      const legacy = hasOffline && confirmLegacy ? { confirm_legacy_replace: true } : {}
      if (mode === 'add' && tab === 'bbox') {
        if (!rectangleReady) throw new Error('no rectangle')
        const created = await createGeoArea({ ...rectangleBody(), ...override, ...legacy, ...accepting })
        const removalsPlanned = await planRemoval(created.id, rectName)
        const label = (id: string) => (id === created.id ? rectName : areaLabel(id))
        return { count: 1, warnings: (created.warnings ?? []).map(w => planWarningText(w, label)), removalsPlanned }
      }
      if (mode === 'add') {
        if (regionIds.length === 0) throw new Error('no region')
        // One request per region, in order; the first refusal stops the rest.
        const created: string[] = []
        let removalsPlanned = true
        for (const id of regionIds) {
          let createdArea: GeoArea
          try {
            createdArea = await createGeoArea({ ...createBodyFor(id), ...override, ...legacy, ...accepting })
          } catch (err) {
            throw new AddRegionError(id, created, err)
          }
          created.push(id)
          if (!(await planRemoval(createdArea.id, regionLabel(id)))) removalsPlanned = false
        }
        return { count: created.length, warnings: [], removalsPlanned }
      }
      if (!area) throw new Error('no area')
      if (Object.keys(patchBody).length > 0) {
        await updateGeoArea(area.id, { ...patchBody, ...legacy, ...(planNeeded ? override : {}) }, removesOSM)
      }
      if (request) await linkRequest(area, note)
      return { count: 1, warnings: [], removalsPlanned: true }
    },
    onSuccess: ({ count, warnings, removalsPlanned }) => {
      invalidateAreas()
      addToast({
        type: 'success',
        title:
          mode === 'add'
            ? request
              ? t('geodata.dialog.addedForRequest')
              : count > 1
                ? t('geodata.dialog.addedMany', { count })
                : t('geodata.dialog.added')
            : request
              ? t('geodata.dialog.savedForRequest')
              : t('geodata.dialog.saved'),
        // Only when every removal is planned; a refused one has its own warning.
        ...(removeOn && removalsPlanned
          ? { message: t('geodata.dialog.removalPlanned', { date: formatDay(removeOn) }) }
          : {}),
      })
      if (warnings.length > 0) {
        addToast({
          type: 'warning',
          title: t('geodata.dialog.createWarnings'),
          message: warnings.join(' '),
          duration: 0,
        })
      }
      onClose()
    },
    onError: err => {
      setConfirmRemoveOSM(false)
      setConfirmRemoval(false)
      const reason = err instanceof AddRegionError ? err.reason : err
      const reasonCode = geodataApiErrorCode(reason)
      if (reasonCode === GEO_OFFLINE_API_ERRORS.legacyConfirmRequired) setLegacyRequired(true)
      if (
        request &&
        (reasonCode === GEO_REQUEST_API_ERRORS.notPending || reasonCode === GEO_REQUEST_API_ERRORS.notFound)
      ) {
        // The request was decided or withdrawn meanwhile; nothing was created.
        queryClient.invalidateQueries({ queryKey: GEODATA_ADMIN_REQUESTS_KEY })
        addToast({ type: 'warning', title: t('geodata.requests.admin.goneNothingCreated'), duration: 0 })
        onClose()
        return
      }
      if (!(err instanceof AddRegionError)) {
        setSubmitError(errorText(err))
        return
      }
      const failed = { label: regionLabel(err.regionId), reason: geodataApiErrorText(err.reason) }
      if (err.created.length === 0) {
        setSubmitError(t('geodata.dialog.addFailed', failed))
        return
      }
      // Keep only the regions that were not added; the added ones are areas now.
      invalidateAreas()
      setRegionIds(prev => prev.filter(id => !err.created.includes(id)))
      setSubmitError(
        t('geodata.dialog.addFailedAfterOthers', {
          ...failed,
          labels: listFormat.format(err.created.map(regionLabel)),
        }),
      )
    },
  })

  function applyPreset(p: Preset) {
    setFeatures(p.features)
    if (p.autoUpdate !== undefined) setAutoUpdate(p.autoUpdate)
  }

  function toggleFeature(f: GeoFeature, checked: boolean) {
    setFeatures(prev => (checked ? withRequirements([...prev, f], brouterMode) : prev.filter(x => x !== f)))
  }

  function toggleCategory(id: string, checked: boolean) {
    setExplicitCategories(prev => {
      const base = prev ?? [...allCategories]
      const next = checked ? [...base, id] : base.filter(c => c !== id)
      return allCategories.filter(c => next.includes(c))
    })
  }

  function submit() {
    setSubmitError(null)
    if (removesOSM && !confirmRemoveOSM) {
      setConfirmRemoveOSM(true)
      return
    }
    if (removeOn && !confirmRemoval) {
      setConfirmRemoval(true)
      return
    }
    saveMutation.mutate()
  }
  /** Names of the areas the dialog adds, for the removal confirmation. */
  const addedNames = () => (tab === 'bbox' ? rectName : listFormat.format(regionIds.map(regionLabel)))

  const errorText = (err: unknown) => rectangleAwareErrorText(err, bbox, i18n.language || 'de')
  const areaLabel = (id: string) => {
    if (mode === 'add' && tab === 'bbox' && id === NEW_RECTANGLE_PLAN_ID) return rectName
    const existing = areas.find(a => a.id === id)
    return existing ? areaName(existing, catalogEntry(existing.region_id ?? '')) : regionLabel(id)
  }
  const selectedCats = explicitCategories ?? [...allCategories]
  const impacts = explicitCategories ? categoryImpacts(selectedCats, features, allCategories) : []
  const canSubmit =
    hasChanges &&
    features.length > 0 &&
    (mode === 'edit' || addReady) &&
    !(hasOSM && explicitCategories !== null && explicitCategories.length === 0) &&
    !planBlocks &&
    !planPending &&
    !planRefused &&
    !requiresUpdate &&
    !offlineUnavailable &&
    !(needsLegacyConfirm && !confirmLegacy) &&
    !(offersRemoval && removeLater && !removeDateValid) &&
    !saveMutation.isPending

  return (
    <ModalShell onClose={onClose} maxWidth="max-w-2xl" ariaLabelledBy={titleId} className="w-[95vw]">
      <div className="flex max-h-[85vh] flex-col gap-4">
        <ModalHeader titleId={titleId} onClose={onClose}>
          {request
            ? t('geodata.dialog.requestTitle')
            : mode === 'add'
              ? t('geodata.dialog.addTitle')
              : t('geodata.dialog.editTitle', { label: area ? areaName(area) : '' })}
        </ModalHeader>

        <div className="-mx-1 min-w-0 space-y-5 overflow-y-auto p-1 [overflow-wrap:anywhere]">
          {request && (
            <div className="rounded-lg border border-neutral-200 dark:border-neutral-700 bg-neutral-50 dark:bg-neutral-800/50 px-3 py-2 text-sm text-neutral-800 dark:text-neutral-200">
              <p>{t('geodata.dialog.requestFrom', { user: request.requester })}</p>
              {mode === 'edit' && area && (
                <p className="mt-1">{t('geodata.dialog.requestExtends', { label: areaName(area) })}</p>
              )}
              {request.note && (
                <p className="mt-1 whitespace-pre-line text-neutral-600 dark:text-neutral-300">
                  {t('geodata.dialog.requestNote', { note: request.note })}
                </p>
              )}
              {notOfferedAsked.length > 0 && (
                <p className="mt-1 text-amber-700 dark:text-amber-400">
                  {t('geodata.dialog.requestNotOffered', { features: featureList(notOfferedAsked) })}
                </p>
              )}
              <div className="mt-2 space-y-1">
                <label htmlFor={requestNoteId} className="block font-medium">
                  {t('geodata.dialog.requestReply', { user: request.requester })}
                </label>
                <textarea
                  id={requestNoteId}
                  rows={2}
                  maxLength={GEO_REQUEST_NOTE_MAX}
                  value={requestNote}
                  onChange={e => setRequestNote(e.target.value)}
                  className="w-full rounded-md border border-neutral-300 dark:border-neutral-700 bg-white dark:bg-neutral-900 px-2 py-1.5 text-sm text-neutral-900 dark:text-neutral-100"
                />
              </div>
            </div>
          )}
          {mode === 'add' && (
            <div className="space-y-3">
              {!request && <RegionTabList tab={tab} tabsId={tabsId} onChange={setTab} />}
              {tab === 'catalog' && request ? (
                // The request names the region: it is not chosen again.
                <p className="text-sm text-neutral-800 dark:text-neutral-200">
                  {t('geodata.dialog.requestedRegion', { label: listFormat.format(regionIds.map(regionLabel)) })}
                </p>
              ) : tab === 'catalog' ? (
                <fieldset
                  id={regionPanelId(tabsId, 'catalog')}
                  role="tabpanel"
                  aria-labelledby={regionTabId(tabsId, 'catalog')}
                  className="min-w-0 space-y-2"
                >
                  <legend className="sr-only">{t('geodata.dialog.region')}</legend>
                  <CatalogRegionList
                    catalog={catalog}
                    loading={catalogLoading}
                    selected={regionIds}
                    onChange={setRegionIds}
                  />
                  {selectedRegions.length > 0 && (
                    <p className="text-xs text-neutral-600 dark:text-neutral-400">
                      {t('geodata.dialog.selected', {
                        label: listFormat.format(selectedRegions.map(r => regionName(r))),
                      })}
                    </p>
                  )}
                </fieldset>
              ) : (
                <div
                  id={regionPanelId(tabsId, 'bbox')}
                  role={request ? undefined : 'tabpanel'}
                  aria-labelledby={request ? undefined : regionTabId(tabsId, 'bbox')}
                  className="space-y-3"
                >
                  {initialBBoxClamped && sameBBox(bbox, initialBBox) && (
                    <p role="note" className="text-xs text-amber-700 dark:text-amber-400">
                      {initialBBoxOrigin === 'activities'
                        ? t('geodata.dialog.prefillClampedActivities')
                        : initialBBoxOrigin === 'link'
                          ? t('geodata.dialog.prefillClampedLink')
                          : initialBBoxOrigin === 'request'
                            ? t('geodata.dialog.prefillClampedRequest')
                            : t('geodata.dialog.prefillClamped')}
                    </p>
                  )}
                  <BBoxPicker
                    value={bbox}
                    onChange={setBBox}
                    areas={areas.map(a => ({ id: a.id, label: areaLabel(a.id), bbox: a.bbox }))}
                    maxSqDeg={maxSqDeg}
                  />
                  <div className="space-y-1">
                    <label
                      htmlFor={nameId}
                      className="block text-sm font-medium text-neutral-800 dark:text-neutral-200"
                    >
                      {t('geodata.dialog.rectName')}
                    </label>
                    <input
                      id={nameId}
                      type="text"
                      value={rectLabel}
                      onChange={e => setRectLabel(e.target.value)}
                      aria-describedby={nameHintId}
                      placeholder={t('geodata.dialog.rectNamePlaceholder')}
                      className={`${inputClass} w-full`}
                    />
                    <p id={nameHintId} className="text-xs text-neutral-500 dark:text-neutral-400">
                      {t('geodata.dialog.rectNameHint')}
                    </p>
                  </div>
                  <p className="text-xs text-neutral-500 dark:text-neutral-400">
                    {t('geodata.dialog.rectOverlapNote')}
                  </p>
                </div>
              )}
            </div>
          )}

          <fieldset className="min-w-0 space-y-2">
            <legend className="text-sm font-medium text-neutral-800 dark:text-neutral-200 mb-2">
              {t('geodata.dialog.features')}
            </legend>
            <div className="flex flex-wrap gap-2">
              {presets.map(p => (
                <button
                  key={p.key}
                  type="button"
                  className={presetClass}
                  disabled={p.features.length === 0}
                  onClick={() => applyPreset(p)}
                >
                  {t(`geodata.presets.${p.key}`)}
                </button>
              ))}
            </div>
            {offered.length === 0 && <p className="text-xs text-amber-700">{t('geodata.dialog.noFeatureOffered')}</p>}
            <FeatureList
              listed={listedFeatures}
              selected={features}
              offered={offered}
              brouterMode={brouterMode}
              onToggle={toggleFeature}
            />
            {hasOffline && <OfflineDetailSelect value={offlineDetail} onChange={setOfflineDetail} sizes={sizes} />}
            {removesOSM && (
              <p role="alert" className="text-xs text-red-700 dark:text-red-400">
                {t('geodata.dialog.removesMapData')}
              </p>
            )}
          </fieldset>

          {hasOSM ? (
            <div className="flex items-center gap-2 text-sm text-neutral-800 dark:text-neutral-200">
              <input
                id={autoId}
                type="checkbox"
                className="shrink-0 accent-accent-DEFAULT"
                checked={autoUpdate}
                onChange={e => setAutoUpdate(e.target.checked)}
              />
              <label htmlFor={autoId}>{t('geodata.dialog.autoUpdate')}</label>
            </div>
          ) : (
            <p className="text-xs text-neutral-500 dark:text-neutral-400">
              {t('geodata.dialog.autoUpdateNeedsMapData')}
            </p>
          )}

          {offersRemoval && (
            <div className="space-y-1.5">
              <div className="flex items-center gap-2 text-sm text-neutral-800 dark:text-neutral-200">
                <input
                  id={removeLaterId}
                  type="checkbox"
                  className="shrink-0 accent-accent-DEFAULT"
                  checked={removeLater}
                  onChange={e => setRemoveLater(e.target.checked)}
                />
                <label htmlFor={removeLaterId}>{t('geodata.dialog.removeLater')}</label>
              </div>
              {removeLater && (
                <div className="space-y-1 pl-6">
                  <div className="flex items-center gap-2">
                    <label htmlFor={removeDateId} className="text-sm text-neutral-800 dark:text-neutral-200">
                      {t('geodata.dialog.removeOn')}
                    </label>
                    <input
                      id={removeDateId}
                      type="date"
                      min={earliestRemoval}
                      value={removeDate}
                      aria-invalid={!removeDateValid}
                      aria-describedby={removeHintId}
                      onChange={e => setRemoveDate(e.target.value)}
                      className={inputClass}
                    />
                  </div>
                  <p id={removeHintId} className="text-xs text-neutral-500 dark:text-neutral-400">
                    {t('geodata.dialog.removeLaterHint')}
                  </p>
                  {!removeDateValid && (
                    <p role="alert" className="text-xs text-red-700 dark:text-red-400">
                      {t('geodata.planned.dateInvalid', { date: formatDay(earliestRemoval) })}
                    </p>
                  )}
                </div>
              )}
            </div>
          )}

          {hasOSM && (
            <div>
              <button
                type="button"
                className="flex items-center gap-1 text-sm font-medium text-neutral-700 dark:text-neutral-300 cursor-pointer"
                aria-expanded={showCategories}
                onClick={() => setShowCategories(s => !s)}
              >
                {showCategories ? (
                  <ChevronDown size={14} aria-hidden="true" />
                ) : (
                  <ChevronRight size={14} aria-hidden="true" />
                )}
                {t('geodata.dialog.advancedCategories')}
              </button>
              {showCategories && (
                <div className="mt-2 space-y-3 pl-5">
                  <div className="flex items-center gap-2 text-sm">
                    <input
                      id={allCatsId}
                      type="checkbox"
                      className="shrink-0 accent-accent-DEFAULT"
                      checked={explicitCategories === null}
                      onChange={e => setExplicitCategories(e.target.checked ? null : [...allCategories])}
                    />
                    <label htmlFor={allCatsId}>{t('geodata.dialog.allCategories')}</label>
                  </div>
                  {explicitCategories !== null && (
                    <>
                      {!allSelected && (
                        <p className="text-xs text-neutral-500 dark:text-neutral-400">
                          {t('geodata.categoriesCount', {
                            count: explicitCategories.length,
                            total: allCategories.length,
                          })}
                        </p>
                      )}
                      {CATEGORY_GROUPS.map(g => {
                        const ids = allCategories.filter(c => categoryGroup(c) === g)
                        if (ids.length === 0) return null
                        return (
                          <fieldset key={g}>
                            <legend className="text-xs font-semibold uppercase tracking-wide text-neutral-500 dark:text-neutral-400">
                              {t(`geodata.categoryGroups.${g}`)}
                            </legend>
                            <div className="mt-1 grid grid-cols-2 sm:grid-cols-3 gap-x-3 gap-y-1">
                              {ids.map(c => (
                                <label key={c} className="flex items-center gap-1.5 text-sm">
                                  <input
                                    type="checkbox"
                                    className="shrink-0 accent-accent-DEFAULT"
                                    checked={selectedCats.includes(c)}
                                    onChange={e => toggleCategory(c, e.target.checked)}
                                  />
                                  {categoryLabel(c)}
                                </label>
                              ))}
                            </div>
                          </fieldset>
                        )
                      })}
                      {explicitCategories.length === 0 && (
                        <p role="alert" className="text-xs text-red-700 dark:text-red-400">
                          {t('geodata.dialog.noCategory')}
                        </p>
                      )}
                      {impacts.map(i => (
                        <p key={i.use} className="text-xs text-amber-700 dark:text-amber-400">
                          {t('geodata.dialog.categoryImpact', {
                            use: categoryUseLabel(i.use),
                            categories: i.missing.map(categoryLabel).join(', '),
                          })}
                        </p>
                      ))}
                    </>
                  )}
                </div>
              )}
            </div>
          )}

          <section aria-labelledby={`${titleId}-plan`} className="rounded-lg bg-neutral-50 dark:bg-neutral-800/40 p-3">
            <h3 id={`${titleId}-plan`} className="text-sm font-medium text-neutral-800 dark:text-neutral-200 mb-1.5">
              {t('geodata.plan.title')}
            </h3>
            {planNeeded ? (
              <PlanPreview
                plan={plan}
                loading={planPending}
                error={planQuery.isError ? planQuery.error : undefined}
                errorText={errorText}
                areaLabel={areaLabel}
                sourceName={src => regionName(catalogEntry(src.id) ?? { id: src.id, label: src.label })}
                ignoreDisk={ignoreDisk}
                onIgnoreDiskChange={setIgnoreDisk}
              />
            ) : (
              <p className="text-xs text-neutral-500 dark:text-neutral-400">
                {mode === 'add'
                  ? tab === 'bbox'
                    ? t('geodata.dialog.chooseSection')
                    : t('geodata.dialog.chooseRegion')
                  : t('geodata.plan.noWork')}
              </p>
            )}
            {requiresUpdate && (
              <p role="alert" className="mt-2 text-xs text-amber-700 dark:text-amber-400">
                {updateAction
                  ? t('geodata.plan.pendingUpdate', { action: updateAction })
                  : t('geodata.plan.updateUnavailable')}
              </p>
            )}
            {mode === 'edit' &&
              updateAction &&
              hasOSM &&
              area?.features.includes('osm_data') &&
              planCurrent &&
              plan?.areas.some(
                a =>
                  a.sources?.some(src => src.state === 'present') &&
                  !a.steps.some(step => step.step === 'source_fetch'),
              ) && (
                <p className="mt-1 text-xs text-neutral-600 dark:text-neutral-300">
                  {t('geodata.plan.separateUpdate', {
                    action: updateAction,
                  })}
                </p>
              )}
            {needsLegacyConfirm && (
              <div className="flex items-start gap-2 pt-2">
                <input
                  id={legacyConfirmId}
                  type="checkbox"
                  className="mt-0.5 accent-accent-DEFAULT"
                  checked={confirmLegacy}
                  disabled={offlineUnavailable}
                  onChange={e => setConfirmLegacy(e.target.checked)}
                />
                <label htmlFor={legacyConfirmId} className="text-xs text-neutral-700 dark:text-neutral-300">
                  {t('geodata.offline.legacyConfirm')}
                  {offlineUnavailable && (
                    <span className="block text-neutral-500 dark:text-neutral-400">
                      {t('geodata.offline.legacyConfirmBlocked', {
                        reason: offlineUnavailableText(unavailableWarning?.params?.reason),
                      })}
                    </span>
                  )}
                </label>
              </div>
            )}
          </section>

          {submitError && (
            <p role="alert" className="text-sm text-red-700 dark:text-red-400">
              {submitError}
            </p>
          )}
        </div>

        <div className="flex shrink-0 flex-wrap justify-end gap-2 border-t border-neutral-200 dark:border-neutral-800 pt-3">
          <button
            type="button"
            onClick={onClose}
            className="cursor-pointer rounded-lg border border-neutral-300 dark:border-neutral-600 px-4 py-2 text-sm text-neutral-600 dark:text-neutral-300 hover:bg-neutral-100 dark:hover:bg-neutral-800"
          >
            {t('common.cancel')}
          </button>
          <button
            type="button"
            onClick={submit}
            disabled={!canSubmit}
            className="cursor-pointer rounded-lg bg-accent-DEFAULT px-4 py-2 text-sm font-medium text-white hover:bg-accent-600 disabled:cursor-not-allowed disabled:opacity-50"
          >
            {mode === 'add'
              ? request
                ? t('geodata.dialog.addForRequest')
                : t('geodata.dialog.add')
              : request
                ? t('geodata.dialog.saveForRequest')
                : t('geodata.dialog.save')}
          </button>
        </div>
      </div>

      {confirmRemoval && removeOn && (
        <ConfirmModal
          title={t('geodata.planned.deleteConfirm.title', { label: addedNames(), date: formatDay(removeOn) })}
          message={[t('geodata.delete.message'), t('geodata.delete.gridsKept')]}
          confirmLabel={t('geodata.planned.addAndRemoveConfirm', { date: formatDay(removeOn) })}
          isPending={saveMutation.isPending}
          onConfirm={() => saveMutation.mutate()}
          onClose={() => setConfirmRemoval(false)}
        />
      )}
      {confirmRemoveOSM && area && (
        <ConfirmModal
          title={t('geodata.removeOSM.title', { label: areaName(area) })}
          message={t('geodata.removeOSM.message')}
          confirmLabel={t('geodata.removeOSM.confirm')}
          isPending={saveMutation.isPending}
          onConfirm={() => saveMutation.mutate()}
          onClose={() => setConfirmRemoveOSM(false)}
        />
      )}
    </ModalShell>
  )
}
