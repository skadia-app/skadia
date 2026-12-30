import { useDeferredValue, useMemo, useState } from 'react'
import {
  useWorkshopPages,
  type WorkshopMount,
  type WorkshopQuery,
  type WorkshopRow,
  type WorkshopStatusFilter,
} from '@/api/workshop'
import type { EffectiveGearSchema } from '@/lib/gearSchema'
import { componentTypeMap } from '@/lib/gearSchemaHelpers'
import { gearTemplate } from './editor/catalog'
import type { PartsProps } from './Parts'
import type { PartPlace } from './partPlace'
import { partUsage, type PartUsage } from './partGroups'
import { includePartRows, partSearchTypes, type PartMaintenanceFilter } from './partTree'
import type { AssemblySource } from './useAssemblyParts'
import { useAllPages } from './useRecords'

/** The position filter's choice for parts without a position; a position key never starts with a space. */
export const unplacedChoice = ' unplaced'
export type PurchaseCondition = NonNullable<WorkshopRow['condition']>

export function usePartFilters({
  query,
  place,
  onPlaceChange,
  unplaced: initialUnplaced = false,
  onUnplacedChange,
}: Pick<PartsProps, 'query' | 'place' | 'onPlaceChange' | 'unplaced' | 'onUnplacedChange'>) {
  const [search, setSearch] = useState(query.search ?? '')
  const [position, setPosition] = useState(query.position ?? '')
  const [unplaced, setUnplacedState] = useState(!!query.gear && initialUnplaced)
  const [filter, setFilter] = useState<PartMaintenanceFilter>('all')
  const [typeGroup, setTypeGroup] = useState('')
  const [usage, setUsage] = useState<PartUsage | ''>('')
  const [condition, setCondition] = useState<PurchaseCondition | ''>('')

  function setUnplaced(value: boolean) {
    setUnplacedState(value)
    if (value !== unplaced) onUnplacedChange?.(value)
  }
  function setPlace(next: PartPlace) {
    if (next !== place) onPlaceChange?.(next)
  }
  function setPositionChoice(choice: string) {
    setUnplaced(choice === unplacedChoice)
    setPosition(choice === unplacedChoice ? '' : choice)
  }
  function clear() {
    setSearch('')
    setPositionChoice('')
    setFilter('all')
    setTypeGroup('')
    setUsage('')
    setCondition('')
    setPlace('all')
  }

  return {
    search,
    setSearch,
    position,
    unplaced,
    setPositionChoice,
    filter,
    setFilter,
    typeGroup,
    setTypeGroup,
    usage,
    setUsage,
    condition,
    setCondition,
    place,
    setPlace,
    clear,
  }
}

export type PartFilters = ReturnType<typeof usePartFilters>

type ListPages = ReturnType<typeof useWorkshopPages>

function mountedSnapshot(page: ListPages, loaded: WorkshopRow[], eligible: boolean): AssemblySource['mountedSnapshot'] {
  if (!eligible || page.isError) return
  if (page.isPending) return 'pending'
  if (page.hasNextPage) return
  const pages = page.data?.pages
  const first = pages?.[0]
  if (!first || !pages?.every(p => p.revision === first.revision && p.asOf === first.asOf)) return
  return { items: loaded, asOf: first.asOf, revision: first.revision }
}

/** The visible and alias queries share paging policy, cached choices, failure state and row identity. */
function usePartPages(
  request: WorkshopQuery,
  enabled: boolean,
  fallback: PartsProps['view'],
  matchingTypes: Set<string>,
  completeList: boolean,
) {
  const hasAliases = matchingTypes.size > 0
  const page = useWorkshopPages(request, enabled)
  const aliasPages = useWorkshopPages({ ...request, search: undefined }, enabled && hasAliases)
  const first = page.data?.pages[0]
  const currentView = first ?? fallback
  // Keep the last choices while another selection loads, so the controls do not jump.
  const [lastPage, setLastPage] = useState(first)
  if (first && first !== lastPage) setLastPage(first)
  const { typeGroups, statusCounts } = first ?? lastPage ?? {}
  const headItems = currentView?.items
  const loaded = useMemo(() => {
    const searched = page.data?.pages.flatMap(page => page.items) ?? headItems ?? []
    const aliases =
      aliasPages.data?.pages.flatMap(page => page.items.filter(row => matchingTypes.has(row.typeKey))) ?? []
    return [...new Map([...searched, ...aliases].map(row => [row.target.id, row])).values()]
  }, [page.data, aliasPages.data, headItems, matchingTypes])
  const fullyPaged = !page.hasNextPage && (!hasAliases || (aliasPages.isSuccess && !aliasPages.hasNextPage))
  const failed = page.isError || (hasAliases && aliasPages.isError)
  useAllPages(page, completeList)
  useAllPages(aliasPages, hasAliases)
  function retry() {
    void page.refetch()
    if (hasAliases) void aliasPages.refetch()
  }

  return {
    loaded,
    currentView,
    first,
    typeGroups,
    statusCounts,
    fullyPaged,
    failed,
    retry,
    pending: page.isPending,
    paging: (hasAliases && aliasPages.isPending) || (completeList && !fullyPaged && !failed),
    more: !completeList ? page : undefined,
    page,
  }
}

/** Build the item query and decide when the unfiltered first view is a valid fallback. */
function partListRequest(
  { query, selection }: Pick<PartsProps, 'query' | 'selection'>,
  { place, position, typeGroup }: PartFilters,
  preferredMount: WorkshopMount | undefined,
  deferredSearch: string,
) {
  // The choice of the place already says where parts are, so it has no mounting filter beside it.
  const mount =
    (place ? undefined : preferredMount) ??
    query.mount ??
    (selection.historical ? 'asOf' : query.gear ? (selection.range.from ? 'period' : 'current') : 'all')
  const effectiveMount = (query.gear || position) && mount === 'all' ? 'period' : mount
  const request = {
    ...query,
    ...selection.range,
    part: undefined,
    interval: undefined,
    section: 'items',
    position: position || undefined,
    typeGroup: typeGroup || undefined,
    status: place && place !== 'all' ? (place satisfies WorkshopStatusFilter) : undefined,
    mount: effectiveMount,
    search: deferredSearch || undefined,
    limit: 100,
  } satisfies WorkshopQuery
  const serverFilters = !!(
    position ||
    deferredSearch ||
    typeGroup ||
    request.status ||
    (!place && preferredMount !== undefined)
  )
  return { request, serverFilters }
}

/** Collect the two searches and local filters into the same list, count and snapshot for all layouts. */
export function usePartList(
  source: Pick<PartsProps, 'query' | 'view' | 'selection' | 'maintenanceFor'>,
  filters: PartFilters,
  schema: EffectiveGearSchema,
  preferredMount: WorkshopMount | undefined,
  sortedTable: boolean,
) {
  const { query, view, selection, maintenanceFor } = source
  const { search, position, unplaced, filter, typeGroup, usage, condition, place } = filters
  const deferredSearch = useDeferredValue(search.trim())
  const types = useMemo(() => componentTypeMap(schema), [schema])
  const matchingTypes = useMemo(() => partSearchTypes(types, deferredSearch), [types, deferredSearch])
  const hasAliases = matchingTypes.size > 0
  const { request, serverFilters } = partListRequest(source, filters, preferredMount, deferredSearch)
  const effectiveMount = request.mount
  const enabled = selection.rangeValid && selection.asOfValid
  const localFilters = !!(unplaced || filter !== 'all' || usage || condition)
  const completeList = localFilters || sortedTable || hasAliases
  const pages = usePartPages(
    request,
    enabled,
    enabled && !serverFilters ? view : undefined,
    matchingTypes,
    completeList,
  )
  const { loaded, currentView, first, typeGroups, statusCounts, fullyPaged, failed } = pages
  // The summaries of a whole account are too much to repeat for every key typed into the search.
  const maintenance = useMemo(() => maintenanceFor?.(loaded), [maintenanceFor, loaded])
  const gearRow = currentView?.gear ?? view?.gear
  const template = gearRow && gearTemplate(schema, gearRow.typeKey)
  // Parts the takeover could not place: their holder's layout has a position for them, they have none.
  const needsPosition = (row: WorkshopRow) => !!(effectiveMount === 'asOf' ? row.at : row.today).needsPosition
  const offerUnplaced = !!query.gear && (unplaced || loaded.some(needsPosition))
  const rows = includePartRows(loaded, maintenance, filter).filter(
    row =>
      (!unplaced || needsPosition(row)) &&
      (!usage || partUsage(types, row.typeKey) === usage) &&
      (!condition || row.condition === condition),
  )
  const narrowed = !!(search || position || typeGroup || localFilters)
  const hasFilters = narrowed || (!!place && place !== 'all')

  const count =
    !localFilters && !hasAliases && query.gear ? currentView?.counts.items : fullyPaged ? rows.length : undefined
  const loading =
    enabled && ((pages.pending && (!currentView || (!rows.length && !!currentView.counts.items))) || pages.paging)
  const empty = enabled && !rows.length && fullyPaged && !pages.pending && !failed
  // Neither mounted nor free: without them the places would not add up to all parts.
  const inAssemblies =
    place === 'all' || place === 'available'
      ? (statusCounts?.new ?? 0) + (statusCounts?.stored ?? 0) - (statusCounts?.available ?? 0)
      : 0

  return {
    rows,
    maintenance,
    types,
    template,
    effectiveMount,
    zone: currentView?.zone ?? 'UTC',
    typeGroups,
    statusCounts,
    offerUnplaced,
    positions: first?.positions ?? view?.positions ?? [],
    hasFilters,
    count,
    inAssemblies,
    empty,
    emptyPlace: !narrowed && place && place !== 'all' ? place : undefined,
    // An account without any part needs no search or filters; the empty note offers adding the first one.
    bare: !!place && statusCounts?.all === 0 && !hasFilters,
    enabled,
    loading,
    failed,
    retry: pages.retry,
    more: pages.more,
    mountedSnapshot: mountedSnapshot(
      pages.page,
      loaded,
      selection.historical && effectiveMount === 'asOf' && !serverFilters,
    ),
  }
}

export type PartListData = ReturnType<typeof usePartList>
