import { useDeferredValue, useEffect, useId, useMemo, useState, type ReactNode } from 'react'
import { createPortal } from 'react-dom'
import { Columns2, ListTree, Plus, Search, SlidersHorizontal, Table2, X } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import {
  useWorkshopPages,
  type WorkshopMetric,
  type WorkshopMount,
  type WorkshopFilters,
  type WorkshopQuery,
  type WorkshopRow,
  type WorkshopStatusFilter,
  type WorkshopView,
} from '@/api/workshop'
import { ModalShell } from '@/components/ui/ModalShell'
import { supportedLanguageFrom } from '@/i18n/localizedString'
import { useGearSchema } from '@/lib/gearSchema'
import { gearSchemaLabel, componentTypeMap } from '@/lib/gearSchemaHelpers'
import { cn } from '@/lib/utils'
import { useCurrentUserId } from '@/providers/UserProvider'
import { gearTemplate } from './editor/catalog'
import { PartDetail, type PartDetailProps } from './PartDetail'
import { PartGroups, PartTable, type PartSort } from './PartRows'
import { freePlaces, type PartPlace, partPlace, placeChips, placeLabels } from './partPlace'
import {
  partPositionLabel,
  preferredPartMetrics,
  type WorkshopPartChange,
  type WorkshopPartMaintenance,
} from './partPresentation'
import { secondaryClass, inlineLinkClass, partSegment, partSegmentItem, primaryClass } from './controls'
import { readingMetrics, usageMetricLabels } from '@/lib/gearUsageMetrics'
import { useCompactScreen } from './compactScreen'
import { title } from './catalog/model'
import { comparePartGroups, type PartUsage, partGroup, partGroupNamer, partUsage, partUsages } from './partGroups'
import { includePartRows, mostUrgentPart, partSearchTypes, type PartMaintenanceFilter } from './partTree'
import type { useWorkshopSelection } from './selection'
import { stickyBars, stickyHeaderOffset } from './stickyOffset'
import { LoadFailed, Loading, LoadMore } from './readState'
import { useAllPages } from './useRecords'
import { useMediaQuery } from '@/hooks/useMediaQuery'
import { ScrollFade } from './ScrollFade'

export interface PartsProps {
  query: WorkshopFilters
  view?: WorkshopView
  /** All inventory rows for the detail, independent of filters or the visible page. */
  parts?: readonly WorkshopRow[]
  selection: ReturnType<typeof useWorkshopSelection>
  selectedPartId?: string | null
  onSelect: (id: string | null) => void
  onChange?: WorkshopPartChange
  onCare?: PartDetailProps['onCare']
  retryParts?: () => void
  maintenanceFor?: (loaded: readonly WorkshopRow[]) => ReadonlyMap<string, WorkshopPartMaintenance>
  equipmentNames?: ReadonlyMap<string, string>
  renderDetail?: (
    partId: string,
    close: () => void,
    beside: boolean,
    /** Shows another part instead. */
    select: (partId: string) => void,
    maintenance: WorkshopPartMaintenance | undefined,
  ) => ReactNode
  renderImage?: (part: WorkshopRow) => ReactNode
  /** Offers the choice where parts are, with counts (account inventory); equipment pages leave it out. */
  place?: PartPlace
  onPlaceChange?: (place: PartPlace) => void
  /** Opens the list of an equipment on its parts without a position, e.g. from the review. */
  unplaced?: boolean
  /** Reports turning the filter for parts without a position on or off, e.g. to keep it in the address. */
  onUnplacedChange?: (unplaced: boolean) => void
  /** Reports whether a part's detail is open beside the list; it then names what is due itself. */
  onBesideChange?: (open: boolean) => void
  /** Ways to get the first parts, shown where there are none yet. */
  firstParts?: ReactNode
}

/** The position filter's choice for parts without a position; a position key never starts with a space. */
const unplacedChoice = ' unplaced'

const layouts = { groups: ListTree, table: Table2, split: Columns2 }
type Layout = keyof typeof layouts

const maintenanceFilters: PartMaintenanceFilter[] = ['all', 'due', 'warning', 'measurement', 'unknown', 'none']
const mountFilters: WorkshopMount[] = ['current', 'period', 'former', 'asOf']
const splitScreen = '(min-width: 64rem)'
type PurchaseCondition = NonNullable<WorkshopRow['condition']>
const purchaseConditions: PurchaseCondition[] = ['new', 'used']

// Without a stored layout, wide screens open parts next to the list.
type PartPreferences = { layout?: Layout; collapsed: string[]; metrics?: WorkshopMetric[]; mount?: WorkshopMount }

function readPartPreferences(key: string): PartPreferences {
  try {
    const stored = JSON.parse(localStorage.getItem(key) ?? '{}') as Partial<PartPreferences> | null
    const layout = stored?.layout
    const mount = stored?.mount
    return {
      layout: layout && Object.hasOwn(layouts, layout) ? layout : undefined,
      collapsed: Array.isArray(stored?.collapsed) ? stored.collapsed.filter(key => typeof key === 'string') : [],
      metrics: Array.isArray(stored?.metrics)
        ? stored.metrics.filter(metric => readingMetrics.includes(metric))
        : undefined,
      mount: mount && (mount === 'all' || mountFilters.includes(mount)) ? mount : undefined,
    }
  } catch {
    return { collapsed: [] }
  }
}

const asideGap = 12

/** From this many parts on, the groups of the account's list start closed on a phone. */
const foldFrom = 20

function useStickyHeaderOffset(enabled: boolean) {
  const [offset, setOffset] = useState(0)
  useEffect(() => {
    if (!enabled) return
    const measure = () => setOffset(stickyHeaderOffset(document))
    measure()
    const observer = typeof ResizeObserver === 'function' ? new ResizeObserver(measure) : undefined
    for (const header of document.querySelectorAll(stickyBars)) observer?.observe(header)
    window.addEventListener('resize', measure)
    return () => {
      observer?.disconnect()
      window.removeEventListener('resize', measure)
    }
  }, [enabled])
  return offset
}

export function Parts(props: PartsProps) {
  const user = useCurrentUserId()
  const storageKey = `skadia-workshop-parts:${user}:${props.query.gear ?? 'inventory'}`
  return <ScopedParts key={storageKey} {...props} storageKey={storageKey} />
}

function ScopedParts({
  query,
  view,
  parts,
  retryParts,
  selection,
  selectedPartId: chosenPartId,
  onSelect,
  onChange,
  onCare,
  maintenanceFor,
  equipmentNames,
  renderDetail,
  renderImage,
  place,
  onPlaceChange,
  unplaced: initialUnplaced = false,
  onUnplacedChange,
  onBesideChange,
  firstParts,
  storageKey,
}: PartsProps & { storageKey: string }) {
  const { t, i18n } = useTranslation()
  const language = supportedLanguageFrom(i18n.language)
  const schema = useGearSchema()
  const [prefs, setPrefs] = useState(() => readPartPreferences(storageKey))
  const [search, setSearch] = useState(query.search ?? '')
  const [position, setPosition] = useState(query.position ?? '')
  const [unplaced, setUnplacedState] = useState(!!query.gear && initialUnplaced)
  function setUnplaced(value: boolean) {
    setUnplacedState(value)
    if (value !== unplaced) onUnplacedChange?.(value)
  }
  const [filter, setFilter] = useState<PartMaintenanceFilter>('all')
  const [typeGroup, setTypeGroup] = useState('')
  const [usage, setUsage] = useState<PartUsage | ''>('')
  const [condition, setCondition] = useState<PurchaseCondition | ''>('')
  const setPlace = (next: PartPlace) => next !== place && onPlaceChange?.(next)
  const [detailClosed, setDetailClosed] = useState(false)
  const [filtersOpen, setFiltersOpen] = useState(false)
  // Equipment opened on its parts without a position shows the filter that is set.
  const [panelOpen, setPanelOpen] = useState(!!query.gear && initialUnplaced)
  const filtersId = useId()
  const [sort, setSort] = useState<PartSort>()
  const deferredSearch = useDeferredValue(search.trim())
  const wide = useMediaQuery(splitScreen)
  const compact = useCompactScreen()
  const storedLayout = compact && prefs.layout === 'split' ? undefined : prefs.layout
  const layout = storedLayout ?? (wide ? 'split' : 'groups')
  // The choice of the place already says where parts are, so it has no mounting filter beside it.
  const mount =
    (place ? undefined : prefs.mount) ??
    query.mount ??
    (selection.historical ? 'asOf' : query.gear ? (selection.range.from ? 'period' : 'current') : 'all')
  const effectiveMount = (query.gear || position) && mount === 'all' ? 'period' : mount
  const types = componentTypeMap(schema)
  const matchingTypes = useMemo(() => partSearchTypes(types, deferredSearch), [types, deferredSearch])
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
  const enabled = selection.rangeValid && selection.asOfValid
  const page = useWorkshopPages(request, enabled)
  const aliasPages = useWorkshopPages({ ...request, search: undefined }, enabled && matchingTypes.size > 0)
  const first = page.data?.pages[0]
  const serverFilters = !!(
    position ||
    deferredSearch ||
    typeGroup ||
    request.status ||
    (!place && prefs.mount !== undefined)
  )
  const currentView = first ?? (enabled && !serverFilters ? view : undefined)
  // Keep the last choices while another selection loads, so the controls do not jump.
  const [openedGroups, setOpenedGroups] = useState<readonly string[]>([])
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
  const suggestedMetrics = preferredPartMetrics(template?.metrics)
  // A phone's list shows one key figure per part until others are chosen; the part itself has them all.
  const metrics = prefs.metrics ?? (compact && layout === 'groups' ? suggestedMetrics.slice(0, 1) : suggestedMetrics)
  const positions = first?.positions ?? view?.positions ?? []
  const groupOptions = [...new Set([...(typeGroups ?? []), ...(typeGroup ? [typeGroup] : [])])]
    .map(key => {
      const type = types.get(key)
      const label = type ? gearSchemaLabel(type, language) : t('workshop.parts.otherGroup')
      return { key, label, group: partGroup(types, key) }
    })
    .sort((a, b) => comparePartGroups(a.group, b.group) || a.label.localeCompare(b.label, i18n.language))
  const groupName = partGroupNamer(
    groupOptions.map(option => option.group),
    { t, language, fallback: t('workshop.parts.otherGroup') },
  )
  const narrowed = !!(search || position || unplaced || filter !== 'all' || typeGroup || usage || condition)
  const hasFilters = narrowed || (!!place && place !== 'all')
  const completeList =
    filter !== 'all' || !!usage || !!condition || unplaced || (layout === 'table' && !!sort) || matchingTypes.size > 0
  const fullyPaged = !page.hasNextPage && (!matchingTypes.size || (aliasPages.isSuccess && !aliasPages.hasNextPage))
  // The first page may already contain the complete historical mounting list.
  const snapshot = selection.historical && effectiveMount === 'asOf' && !serverFilters && !page.isError
  const mountedSnapshot =
    snapshot && page.isPending
      ? 'pending'
      : snapshot &&
          fullyPaged &&
          first &&
          page.data?.pages.every(p => p.revision === first.revision && p.asOf === first.asOf)
        ? { items: loaded, asOf: first.asOf, revision: first.revision }
        : undefined
  // The address follows a click only once the whole page is ready for it. Until then the part clicked is shown already,
  // so no action can meet the part shown before.
  const [picked, setPicked] = useState<{ before: string | null; id: string | null }>()
  const inAddress = chosenPartId ?? null
  if (picked && picked.before !== inAddress) setPicked(undefined)
  const chosen = picked?.before === inAddress ? picked.id : inAddress
  // Beside the list, equipment opens on the part that needs attention first until the panel is closed.
  const suggested = layout === 'split' && wide && !!query.gear && !detailClosed && !chosen
  const selectedPartId = chosen ?? (suggested ? mostUrgentPart(rows, maintenance) : undefined)
  const showSplit = layout === 'split' && wide && !!selectedPartId
  const headerOffset = useStickyHeaderOffset(showSplit)
  useEffect(() => {
    if (!showSplit) return
    onBesideChange?.(true)
    return () => onBesideChange?.(false)
  }, [showSplit, onBesideChange])
  const count =
    filter !== 'all' || usage || condition || unplaced || matchingTypes.size
      ? fullyPaged
        ? rows.length
        : undefined
      : query.gear
        ? currentView?.counts.items
        : fullyPaged
          ? rows.length
          : undefined

  useEffect(() => {
    try {
      localStorage.setItem(storageKey, JSON.stringify(prefs))
    } catch {
      /* Preferences still work in memory. */
    }
  }, [storageKey, prefs])

  useAllPages(page, completeList)
  useAllPages(aliasPages, matchingTypes.size > 0)

  // A phone starts with the group names of a long account list; ten screens of parts hide what is where.
  const folded = compact && !query.gear && (count ?? rows.length) > foldFrom
  const startsClosed = (key: string) => folded && key.startsWith('group:')
  const isCollapsed = (key: string) => (startsClosed(key) ? !openedGroups.includes(key) : prefs.collapsed.includes(key))
  function toggleGroup(key: string) {
    if (startsClosed(key)) {
      setOpenedGroups(open => (open.includes(key) ? open.filter(item => item !== key) : [...open, key]))
      return
    }
    setPrefs(previous => ({
      ...previous,
      collapsed: previous.collapsed.includes(key)
        ? previous.collapsed.filter(item => item !== key)
        : [...previous.collapsed, key],
    }))
  }
  function toggleMetric(metric: WorkshopMetric) {
    setPrefs(previous => {
      const current = previous.metrics ?? metrics
      return {
        ...previous,
        metrics: current.includes(metric) ? current.filter(item => item !== metric) : [...current, metric],
      }
    })
  }
  function clearFilters() {
    setSearch('')
    setPosition('')
    setUnplaced(false)
    setFilter('all')
    setTypeGroup('')
    setUsage('')
    setCondition('')
    setPlace('all')
  }
  function select(id: string | null) {
    setDetailClosed(!id)
    if (id !== inAddress) setPicked({ before: inAddress, id })
    onSelect(id)
  }
  const openPart = (id: string) => select(id)
  const closePart = () => select(null)
  const detail = selectedPartId
    ? (renderDetail?.(selectedPartId, closePart, showSplit, openPart, maintenance?.get(selectedPartId)) ?? (
        <PartDetail
          key={selectedPartId}
          partId={selectedPartId}
          query={query}
          selection={selection}
          parts={parts}
          mountedSnapshot={mountedSnapshot}
          retryParts={retryParts}
          onSelectPart={openPart}
          onClose={closePart}
          beside={showSplit}
          onChange={onChange}
          onCare={onCare}
          maintenance={maintenance?.get(selectedPartId)}
          equipmentNames={equipmentNames}
          positionLabel={value => partPositionLabel(value, template, language, schema)}
        />
      ))
    : null

  const rowProps = {
    rows,
    selectedPartId,
    onSelect: openPart,
    metrics,
    maintenance,
    equipmentNames,
    gearId: query.gear,
    types,
    renderImage,
    zone: currentView?.zone ?? 'UTC',
    template,
    mount: effectiveMount,
    onChange: selection.historical ? undefined : onChange,
    compact,
  }

  // Typing in the search field does not wait until a long list is drawn again.
  const list = useDeferredValue(
    !!rows.length &&
      (layout === 'table' ? (
        <PartTable {...rowProps} sort={sort} onSort={setSort} />
      ) : (
        <PartGroups {...rowProps} isCollapsed={isCollapsed} onToggle={toggleGroup} expandResults={hasFilters} />
      )),
  )

  const freePlace = freePlaces.find(value => value === place)
  // A position of an assembly may share its name with one of the equipment, e.g. the cassette on a wheel and the
  // cassette of the bike; such a position is named with the layout it belongs to.
  const positionLabels = new Map(positions.map(item => [item, partPositionLabel(item, template, language, schema)]))
  const positionName = (item: string) => {
    const label = positionLabels.get(item) ?? item
    const shared = positions.some(other => other !== item && positionLabels.get(other) === label)
    const layout =
      !template?.slots.some(slot => slot.key === item) &&
      schema.templates?.find(entry => entry.slots?.some(slot => slot.key === item))
    const name = shared && layout ? title(layout, language) : ''
    return name ? t('workshop.parts.positionInLayout', { position: label, layout: name }) : label
  }
  const mounts: WorkshopMount[] =
    !query.gear && !position ? ['all', ...mountFilters.filter(mount => mount !== 'former')] : mountFilters
  const mountFilter: FilterChoice | false = !place && {
    label: t('workshop.parts.filterMount'),
    value: effectiveMount,
    onChange: value => setPrefs(previous => ({ ...previous, mount: value as WorkshopMount })),
    options: mounts.map(value => ({ value, label: t(`workshop.parts.mount.${value}`) })),
  }
  const filters: (FilterChoice | false)[] = [
    (groupOptions.length > 1 || !!typeGroup) && {
      label: t('workshop.parts.filterGroup'),
      value: typeGroup,
      onChange: setTypeGroup,
      options: [
        { value: '', label: t('workshop.parts.allGroups') },
        ...groupOptions.map(({ key, label, group }) => ({ value: key, label, group: groupName(group) })),
      ],
    },
    (!!positions.length || offerUnplaced) && {
      label: t('workshop.parts.filterPosition'),
      value: unplaced ? unplacedChoice : position,
      onChange: choice => {
        setUnplaced(choice === unplacedChoice)
        setPosition(choice === unplacedChoice ? '' : choice)
      },
      options: [
        { value: '', label: t('workshop.parts.allPositions') },
        ...(offerUnplaced ? [{ value: unplacedChoice, label: t('workshop.parts.withoutPosition') }] : []),
        ...positions.map(item => ({ value: item, label: positionName(item) })),
      ],
    },
    {
      label: t('workshop.partUsage.label'),
      value: usage,
      onChange: value => setUsage(value as PartUsage | ''),
      options: [
        { value: '', label: t('workshop.partUsage.any') },
        ...partUsages.map(value => ({ value, label: t(`workshop.partUsage.${value}`) })),
      ],
    },
    {
      label: t('workshop.parts.condition.label'),
      value: condition,
      onChange: value => setCondition(value as PurchaseCondition | ''),
      options: [
        { value: '', label: t('workshop.parts.condition.all') },
        ...purchaseConditions.map(value => ({ value, label: t(`workshop.parts.condition.${value}`) })),
      ],
    },
    !!place && {
      label: t('workshop.parts.places.free'),
      value: freePlace ?? '',
      onChange: value => setPlace(value ? partPlace(value) : 'available'),
      options: [
        { value: '', label: t('workshop.parts.places.freeAll') },
        ...freePlaces.map(value => ({ value, label: t(placeLabels[value]) })),
      ],
    },
    !!maintenance && {
      label: t('workshop.parts.filterMaintenance'),
      value: filter,
      onChange: value => setFilter(value as PartMaintenanceFilter),
      options: maintenanceFilters.map(value => ({ value, label: t(`workshop.parts.maintenanceFilter.${value}`) })),
    },
  ]
  const filterFields = (choices: typeof filters) =>
    choices.map(
      choice =>
        choice && (
          <div key={choice.label} className="grid gap-1 text-sm">
            <span className="font-medium">{choice.label}</span>
            <FilterSelect {...choice} />
          </div>
        ),
    )
  // Phones only switch between the list and the table; a part opens full screen there anyway.
  const layoutChoices = (Object.keys(layouts) as Layout[]).filter(id => !compact || id !== 'split')
  const layoutSwitch = (
    <div className={cn(partSegment, 'ms-auto')} role="group" aria-label={t('workshop.parts.layoutTitle')}>
      {layoutChoices.map(id => {
        const Icon = layouts[id]
        return (
          <button
            type="button"
            key={id}
            className={partSegmentItem(layout === id)}
            aria-pressed={layout === id}
            aria-label={compact ? t(`workshop.parts.layout.${id}`) : undefined}
            onClick={() => setPrefs(previous => ({ ...previous, layout: id }))}
          >
            <Icon className="size-4" aria-hidden="true" />
            {!compact && t(`workshop.parts.layout.${id}`)}
          </button>
        )
      })}
    </div>
  )
  const metricChoices = (
    <fieldset className="flex flex-wrap gap-x-3 gap-y-2 rounded-lg border border-neutral-200 px-3 py-2 text-sm dark:border-neutral-800">
      <legend className="px-1 font-medium">{t('workshop.parts.columns')}</legend>
      {readingMetrics.map(metric => (
        <label key={metric} className="inline-flex cursor-pointer items-center gap-1.5">
          <input
            type="checkbox"
            className="accent-accent-DEFAULT"
            checked={metrics.includes(metric)}
            onChange={() => toggleMetric(metric)}
          />
          {t(usageMetricLabels[metric])}
        </label>
      ))}
    </fieldset>
  )
  const activeFilters = [typeGroup, usage, condition, freePlace, position, unplaced, filter !== 'all'].filter(
    Boolean,
  ).length
  const canAdd = !!onChange && !selection.historical
  const addButton = canAdd && (
    <button type="button" className={`${primaryClass} shrink-0 whitespace-nowrap`} onClick={() => onChange('create')}>
      <Plus className="size-4" aria-hidden="true" />
      {t('workshop.parts.actions.create')}
    </button>
  )
  const searchField = (
    <label className={cn('relative min-w-0', compact ? 'flex-1' : 'w-full sm:w-56')}>
      <Search
        className="pointer-events-none absolute start-2 top-1/2 size-4 -translate-y-1/2 text-neutral-500"
        aria-hidden="true"
      />
      <input
        type="search"
        value={search}
        onChange={event => setSearch(event.target.value)}
        aria-label={t('workshop.parts.search')}
        placeholder={t('workshop.parts.searchPlaceholder')}
        className={`${secondaryClass} w-full min-w-0 cursor-text ps-8`}
      />
    </label>
  )
  const chips: PartPlace[] = [
    // Parts with an unclear mounting get their own choice, but only while there are any.
    ...placeChips.filter(value => value !== 'unknown' || place === value || !!statusCounts?.unknown),
    ...(freePlace ? [freePlace] : []),
  ]
  const placeChoice = place && (
    <ScrollFade className="min-w-0 max-w-full">
      <div className={cn(partSegment, 'w-max max-w-none')} role="group" aria-label={t('workshop.parts.filterStatus')}>
        {chips.map(value => {
          const label = t(placeLabels[value])
          const count = statusCounts?.[value]
          return (
            <button
              type="button"
              key={value}
              className={partSegmentItem(place === value)}
              aria-pressed={place === value}
              onClick={() => setPlace(value)}
            >
              {count === undefined ? label : t('workshop.parts.statusChip', { label, count })}
            </button>
          )
        })}
      </div>
    </ScrollFade>
  )

  // Neither mounted nor free: without them the places would not add up to all parts.
  const inAssemblies =
    place === 'all' || place === 'available'
      ? (statusCounts?.new ?? 0) + (statusCounts?.stored ?? 0) - (statusCounts?.available ?? 0)
      : 0

  // Only the chosen place is empty: say why, and lead to the parts there are.
  const emptyPlace = !narrowed && place && place !== 'all' ? place : undefined
  // An account without any part needs no search or filters; the empty note offers adding the first one.
  const bare = !!place && statusCounts?.all === 0 && !hasFilters

  return (
    <section className="min-w-0 space-y-3" aria-label={t('workshop.parts.title')}>
      {bare ? null : compact ? (
        <>
          <div className="flex min-w-0 items-center gap-2">
            {searchField}
            <button
              type="button"
              className={`${secondaryClass} shrink-0`}
              aria-haspopup="dialog"
              onClick={() => setFiltersOpen(true)}
            >
              <SlidersHorizontal className="size-4" aria-hidden="true" />
              {activeFilters
                ? t('workshop.parts.filtersActive', { count: activeFilters })
                : t('workshop.parts.filters')}
            </button>
            {addButton && (
              <button
                type="button"
                className="inline-flex shrink-0 cursor-pointer items-center justify-center rounded-lg bg-accent-DEFAULT p-2 text-white transition-colors hover:bg-accent-600 focus-visible:outline-2 focus-visible:outline-accent-DEFAULT"
                aria-label={t('workshop.parts.actions.create')}
                onClick={() => onChange?.('create')}
              >
                <Plus className="size-4" aria-hidden="true" />
              </button>
            )}
          </div>
          {placeChoice}
          {filtersOpen &&
            createPortal(
              <ModalShell
                onClose={() => setFiltersOpen(false)}
                ariaLabel={t('workshop.parts.filters')}
                maxWidth="max-w-none"
                className="mt-auto max-h-[85dvh] w-full self-end overflow-y-auto rounded-b-none p-4"
              >
                <div className="space-y-4">
                  <div className="flex items-center justify-between gap-2">
                    <h2 className="text-base font-semibold">{t('workshop.parts.filters')}</h2>
                    <button
                      type="button"
                      aria-label={t('common.close')}
                      className="inline-flex size-9 shrink-0 cursor-pointer items-center justify-center rounded-lg text-neutral-600 hover:bg-neutral-100 focus-visible:ring-2 focus-visible:ring-accent-DEFAULT dark:text-neutral-300 dark:hover:bg-neutral-800"
                      onClick={() => setFiltersOpen(false)}
                    >
                      <X aria-hidden className="size-5" />
                    </button>
                  </div>
                  <div className="grid gap-3 [&_select]:w-full">{filterFields([mountFilter, ...filters])}</div>
                  {metricChoices}
                  <div className="flex flex-wrap justify-end gap-2">
                    {activeFilters > 0 && (
                      <button type="button" className={`${secondaryClass} me-auto`} onClick={clearFilters}>
                        {t('workshop.parts.clearFilters')}
                      </button>
                    )}
                    <button type="button" className={primaryClass} onClick={() => setFiltersOpen(false)}>
                      {t('workshop.parts.showResults')}
                    </button>
                  </div>
                </div>
              </ModalShell>,
              document.body,
            )}
        </>
      ) : (
        <>
          <div className="flex min-w-0 flex-wrap items-center gap-2">
            {searchField}
            {mountFilter && <FilterSelect {...mountFilter} />}
            <button
              type="button"
              className={cn(secondaryClass, activeFilters > 0 && 'border-accent-DEFAULT dark:border-accent-DEFAULT')}
              aria-expanded={panelOpen}
              aria-controls={filtersId}
              onClick={() => setPanelOpen(value => !value)}
            >
              <SlidersHorizontal className="size-4" aria-hidden="true" />
              {activeFilters
                ? t('workshop.parts.filtersActive', { count: activeFilters })
                : t('workshop.parts.filters')}
            </button>
            {activeFilters > 0 && (
              <button type="button" className={`px-1 py-1.5 text-sm ${inlineLinkClass}`} onClick={clearFilters}>
                {t('workshop.parts.clearFilters')}
              </button>
            )}
            {layoutSwitch}
            {!place && addButton}
          </div>
          {place && (
            <div className="flex flex-wrap items-center justify-between gap-2">
              {placeChoice}
              {addButton}
            </div>
          )}
          {panelOpen && (
            <div
              id={filtersId}
              className="space-y-3 rounded-xl border border-neutral-200 bg-neutral-50 p-3 dark:border-neutral-800 dark:bg-neutral-900/60"
            >
              <div className="grid grid-cols-[repeat(auto-fill,minmax(12rem,1fr))] gap-3 [&_select]:w-full">
                {filterFields(filters)}
              </div>
              {metricChoices}
            </div>
          )}
        </>
      )}
      <div className={cn('flex min-w-0 items-center gap-2', !compact && 'empty:hidden')}>
        {(!!count || inAssemblies > 0) && (
          <div className="flex min-w-0 flex-wrap gap-x-2 text-xs text-neutral-500 dark:text-neutral-400">
            {!!count && <p role="status">{t('workshop.parts.matches', { count })}</p>}
            {inAssemblies > 0 && <p>{t('workshop.parts.inStoredAssemblies', { count: inAssemblies })}</p>}
          </div>
        )}
        {compact && !bare && layoutSwitch}
      </div>
      <div className={showSplit ? 'grid min-w-0 gap-4 lg:grid-cols-[minmax(0,1.7fr)_minmax(0,1fr)]' : 'min-w-0'}>
        <div className="min-w-0 space-y-2">
          {enabled &&
            ((page.isPending && (!currentView || (!rows.length && !!currentView.counts.items))) ||
              // Drawing a long list follows a moment after its parts are there.
              (!!rows.length && !list) ||
              (matchingTypes.size > 0 && aliasPages.isPending) ||
              (completeList && !fullyPaged && !page.isError && !aliasPages.isError)) && (
              <Loading rows={list ? undefined : 6} />
            )}
          {enabled && !rows.length && fullyPaged && !page.isPending && !page.isError && !aliasPages.isError && (
            <div className="space-y-2 rounded-lg border border-neutral-200 px-4 py-4 text-sm dark:border-neutral-800">
              <p>
                {emptyPlace
                  ? [
                      t(`workshop.parts.places.empty.${emptyPlace}`),
                      emptyPlace !== 'mounted' &&
                        !!statusCounts?.mounted &&
                        t('workshop.parts.places.mountedInstead', { count: statusCounts.mounted }),
                    ]
                      .filter(Boolean)
                      .join(' ')
                  : t(hasFilters ? 'workshop.parts.noMatches' : 'workshop.parts.empty')}
              </p>
              {bare && addButton}
              {!hasFilters && !place && firstParts}
              {hasFilters && (
                <button type="button" className={secondaryClass} onClick={clearFilters}>
                  {emptyPlace && statusCounts?.all
                    ? t('workshop.parts.places.showAll', { count: statusCounts.all })
                    : t('workshop.parts.clearFilters')}
                </button>
              )}
            </div>
          )}
          {list}
          {page.isError || aliasPages.isError ? (
            <LoadFailed
              onRetry={() => {
                void page.refetch()
                if (matchingTypes.size) void aliasPages.refetch()
              }}
            />
          ) : (
            !completeList && <LoadMore query={page} />
          )}
        </div>
        {showSplit && detail && (
          // The detail stays in view below the sticky headers while the list scrolls,
          // and scrolls on its own when it is taller than the space left.
          <aside
            className="sticky min-w-0 self-start overflow-y-auto overscroll-contain rounded-xl border border-neutral-200 p-3 dark:border-neutral-800 sm:p-4"
            style={{
              top: headerOffset + asideGap,
              maxHeight: `calc(100dvh - ${headerOffset + 2 * asideGap}px)`,
            }}
          >
            {detail}
          </aside>
        )}
      </div>
      {!showSplit &&
        detail &&
        createPortal(
          <ModalShell
            onClose={closePart}
            ariaLabel={t('workshop.parts.detailTitle')}
            maxWidth={wide ? 'max-w-3xl' : 'max-w-none'}
            className={
              wide
                ? 'mx-2 max-h-[92dvh] w-full overflow-y-auto p-4 sm:p-6'
                : 'h-dvh max-h-dvh w-full overflow-y-auto rounded-none border-0 p-4 sm:p-6'
            }
          >
            {detail}
          </ModalShell>,
          document.body,
        )}
    </section>
  )
}

interface FilterChoice {
  label: string
  value: string
  onChange: (value: string) => void
  /** Options of the same group stand next to each other. */
  options: readonly { value: string; label: string; group?: string }[]
}

function FilterSelect({ label, value, onChange, options }: FilterChoice) {
  const entries = (group?: string) =>
    options
      .filter(option => option.group === group)
      .map(option => (
        <option key={option.value} value={option.value}>
          {option.label}
        </option>
      ))
  return (
    <select
      aria-label={label}
      className={`${secondaryClass} max-w-full bg-white dark:bg-neutral-950`}
      value={value}
      onChange={event => onChange(event.target.value)}
    >
      {[...new Set(options.map(option => option.group))].map(group =>
        group === undefined ? (
          entries()
        ) : (
          <optgroup key={group} label={group}>
            {entries(group)}
          </optgroup>
        ),
      )}
    </select>
  )
}
