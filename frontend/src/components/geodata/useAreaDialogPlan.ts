import { keepPreviousData, useQuery } from '@tanstack/react-query'
import {
  GEO_OFFLINE_DETAILS,
  GEO_OFFLINE_DETAIL_DEFAULT,
  GEODATA_PLAN_KEY,
  geodataApiStatus,
  geodataApiErrorCode,
  planGeodataChanges,
  type GeoArea,
  type GeoBBox,
  type GeoPlan,
  type GeoPlanChange,
  type UpdateGeoAreaRequest,
  type CreateGeoAreaRequest,
  type CreateGeoBBoxAreaRequest,
} from '@/api/geodata'
import { useDebounce } from '@/lib/useDebounce'
import type { AreaDialogProps, AddTab } from './AreaDialog'
import type { AreaDialogOptions } from './useAreaDialogOptions'
import { offlineDetailChange, sameSet } from './areaDialogHelpers'
import { validateBBox } from './BBoxPicker'

/** Delay between the last change in the dialog and the plan request. */
const PLAN_DEBOUNCE_MS = 500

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

/** API errors of a plan that do not reject the change itself (it may work moments later). */
const TRANSIENT_PLAN_ERRORS = new Set(['area_working'])

/** A plan request the server rejected for the change itself (4xx other than transient codes). */
function planRejected(err: unknown): boolean {
  const status = geodataApiStatus(err)
  if (status == null || status < 400 || status >= 500) return false
  return !TRANSIENT_PLAN_ERRORS.has(geodataApiErrorCode(err) ?? '')
}

interface Props extends Pick<AreaDialogProps, 'mode' | 'area' | 'allCategories' | 'request'> {
  options: AreaDialogOptions
  tab: AddTab
  regionIds: string[]
  bbox: GeoBBox | null
  rectLabel: string
  maxSqDeg: number
  ignoreDisk: boolean
}

function areaPatch(
  area: GeoArea | undefined,
  options: AreaDialogOptions,
  allCategories: readonly string[],
): UpdateGeoAreaRequest {
  const { features, allSelected, categoriesValue, hasOSM, autoUpdate, offlineDetail } = options
  const patchBody: UpdateGeoAreaRequest = {}
  if (area) {
    if (!sameSet(features, area.features)) patchBody.features = features
    const storedAll = area.categories.length === 0 || sameSet(area.categories, allCategories)
    if (storedAll !== allSelected || (!allSelected && !sameSet(categoriesValue, area.categories))) {
      patchBody.categories = categoriesValue
    }
    if (hasOSM && autoUpdate !== area.auto_update) patchBody.auto_update = autoUpdate
    const detailChange = offlineDetailChange(area, features, offlineDetail)
    if (detailChange !== undefined) patchBody.offline_detail = detailChange
  }
  return patchBody
}

export function useAreaDialogPlan({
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
}: Props) {
  const { features, hasOSM, autoUpdate, allSelected, categoriesValue, hasOffline, offlineDetail } = options
  // Catalogue regions and rectangles use the same selected import options.
  const importOptions = {
    features,
    // Automatic updates only refresh map data.
    ...(hasOSM ? { auto_update: autoUpdate } : {}),
    ...(allSelected ? {} : { categories: categoriesValue }),
    ...(hasOffline ? { offline_detail: offlineDetail } : {}),
  }
  const createBodyFor = (regionId: string): CreateGeoAreaRequest => ({
    kind: 'catalog',
    region_id: regionId,
    ...importOptions,
  })
  const rectName = rectLabel.trim()
  const rectangleReady =
    mode === 'add' && tab === 'bbox' && bbox !== null && validateBBox(bbox, maxSqDeg) === null && rectName !== ''
  const rectangleBody = (): CreateGeoBBoxAreaRequest => ({
    kind: 'bbox',
    label: rectName,
    bbox: bbox as GeoBBox,
    ...importOptions,
  })
  const addReady = tab === 'catalog' ? regionIds.length > 0 : rectangleReady
  const patchBody = areaPatch(mode === 'edit' ? area : undefined, options, allCategories)
  // Linking a request to an area is a change of its own, also without a change of the area.
  const hasChanges = mode === 'add' ? addReady : Object.keys(patchBody).length > 0 || !!request
  // Only feature and category changes cause work; automatic updates alone need no plan.
  const planNeeded =
    mode === 'add'
      ? addReady
      : patchBody.features !== undefined || patchBody.categories !== undefined || patchBody.offline_detail !== undefined
  function changesForPlan(): GeoPlanChange[] {
    if (!planNeeded) return []
    if (mode === 'edit') return area ? [{ op: 'update', id: area.id, area: patchBody }] : []
    if (tab === 'bbox') return [{ op: 'add', area: rectangleBody() }]
    return regionIds.map(id => ({ op: 'add', id, area: createBodyFor(id) }))
  }
  const changesKey = JSON.stringify(changesForPlan())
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
  const hadOffline = mode === 'edit' && !!area?.features.includes('offline_map')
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

  return {
    createBodyFor,
    rectangleBody,
    rectangleReady,
    rectName,
    addReady,
    patchBody,
    hasChanges,
    planNeeded,
    planQuery,
    planCurrent,
    plan,
    planBlocks,
    planPending,
    planRefused,
    sizes,
    planWarnings,
  }
}
