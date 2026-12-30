// "Region hinzufügen" and, prefilled, "Funktionen ändern": region choice
// (several catalogue regions at once, or a rectangle drawn on a map),
// features with presets and requirements, automatic updates, categories as
// an expert option, and the plan of the change ("Was passiert").
import { useId, useState } from 'react'
import { useAreaDialogOptions } from './useAreaDialogOptions'
import { useAreaDialogPlan } from './useAreaDialogPlan'
import { AreaFeatureFields, AreaCategoryFields } from './AreaFeatureFields'
import { AreaRegionFields } from './AreaRegionFields'
import { AreaRemovalFields } from './AreaRemovalFields'
import { AreaPlanSection } from './AreaPlanSection'
import { rectangleAwareErrorText } from './areaDialogHelpers'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { ModalShell } from '@/components/ui/ModalShell'
import { ModalHeader } from '@/components/ui/ModalHeader'
import ConfirmModal from '@/components/ConfirmModal'
import { formatList } from '@/lib/format'
import { useToast } from '@/lib/toast'
import {
  GEODATA_ADMIN_REQUESTS_KEY,
  GEODATA_AREAS_KEY,
  GEODATA_CATALOG_KEY,
  GEODATA_STORAGE_KEY,
  GEODATA_SUGGESTIONS_KEY,
  GEO_OFFLINE_API_ERRORS,
  GEO_OFFLINE_PLAN_WARNINGS,
  GEO_REQUEST_API_ERRORS,
  GEO_REQUEST_NOTE_MAX,
  type GeoArea,
  type GeoBBox,
  type GeoDefaults,
  type GeoFeature,
  approveGeoAreaRequest,
  createGeoArea,
  geodataApiErrorCode,
  fetchGeodataCatalog,
  maxBBoxSqDegFrom,
  planGeoAreaChange,
  updateGeoArea,
} from '@/api/geodata'
import { getAdminSettings } from '@/api/adminSettings'
import { ADMIN_SETTINGS_KEY } from '@/lib/queryKeys'
import { TASK_SCHEDULES_KEY } from '@/api/tasks'
import { areaUpdateAction } from './AreaTable'
import { type RegionTab } from './RegionTabList'
import { areaRequestErrorText } from './areaRequestLabels'
import {
  areaName,
  earliestPlanDay,
  featureList,
  formatDay,
  geodataApiErrorText,
  planWarningText,
  regionName,
} from './geodataLabels'

/** Plan entry id of the rectangle the dialog adds (the first rectangle add of the plan). */
const NEW_RECTANGLE_PLAN_ID = 'new-1'

export { FeatureList, OfflineDetailSelect } from './AreaFeatureFields'
export { offlineDetailChange, rectangleAwareErrorText, fitPrefillRectangle } from './areaDialogHelpers'

export type AddTab = RegionTab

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

  const [tab, setTab] = useState<AddTab>(() => initialTab ?? (initialBBox ? 'bbox' : 'catalog'))
  const [regionIds, setRegionIds] = useState<string[]>(() => [...(initialRegionIds ?? [])])
  const [bbox, setBBox] = useState<GeoBBox | null>(initialBBox ?? null)
  const [rectLabel, setRectLabel] = useState(initialRectLabel)
  const options = useAreaDialogOptions({
    area,
    offered,
    defaults,
    allCategories,
    request,
    initialPreset,
    initialFeatures,
  })
  const { features, hasOSM, hasOffline, explicitCategories } = options
  const [ignoreDisk, setIgnoreDisk] = useState(false)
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
  const removesOSM = mode === 'edit' && !!area?.features.includes('osm_data') && !hasOSM
  const preview = useAreaDialogPlan({
    mode,
    area,
    allCategories,
    request,
    options,
    tab,
    regionIds,
    bbox,
    rectLabel,
    maxSqDeg,
    ignoreDisk,
  })
  const {
    createBodyFor,
    rectangleBody,
    rectangleReady,
    rectName,
    addReady,
    patchBody,
    hasChanges,
    planNeeded,
    plan,
    planBlocks,
    planPending,
    planRefused,
    planWarnings,
  } = preview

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
          labels: formatList(err.created.map(regionLabel)),
        }),
      )
    },
  })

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
  const addedNames = () => (tab === 'bbox' ? rectName : formatList(regionIds.map(regionLabel)))

  const errorText = (err: unknown) => rectangleAwareErrorText(err, bbox, i18n.language || 'de')
  const areaLabel = (id: string) => {
    if (mode === 'add' && tab === 'bbox' && id === NEW_RECTANGLE_PLAN_ID) return rectName
    const existing = areas.find(a => a.id === id)
    return existing ? areaName(existing, catalogEntry(existing.region_id ?? '')) : regionLabel(id)
  }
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
            <AreaRegionFields
              {...{
                request,
                initialBBoxClamped,
                initialBBoxOrigin,
                initialBBox,
                tab,
                setTab,
                regionIds,
                setRegionIds,
                bbox,
                setBBox,
                rectLabel,
                setRectLabel,
                catalog,
                catalogLoading,
                areas,
                maxSqDeg,
                regionLabel,
                areaLabel,
              }}
            />
          )}
          <AreaFeatureFields options={options} offered={offered} sizes={preview.sizes} removesOSM={removesOSM} />
          {offersRemoval && (
            <AreaRemovalFields
              {...{ removeLater, setRemoveLater, removeDate, setRemoveDate, earliestRemoval, removeDateValid }}
            />
          )}
          <AreaCategoryFields options={options} allCategories={allCategories} />
          <AreaPlanSection
            {...{
              preview,
              titleId,
              mode,
              tab,
              area,
              hasOSM,
              errorText,
              areaLabel,
              catalogEntry,
              ignoreDisk,
              setIgnoreDisk,
              requiresUpdate,
              updateAction,
              needsLegacyConfirm,
              confirmLegacy,
              setConfirmLegacy,
              offlineUnavailable,
              unavailableWarning,
            }}
          />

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
