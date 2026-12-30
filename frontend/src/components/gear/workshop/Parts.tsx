import { useDeferredValue, useEffect, useState, type ReactNode } from 'react'
import { createPortal } from 'react-dom'
import { useTranslation } from 'react-i18next'
import type { WorkshopMetric, WorkshopFilters, WorkshopRow, WorkshopView } from '@/api/workshop'
import { ModalShell } from '@/components/ui/ModalShell'
import { supportedLanguageFrom } from '@/i18n/localizedString'
import { useGearSchema } from '@/lib/gearSchema'
import { useCurrentUserId } from '@/providers/UserProvider'
import { PartDetail, type PartDetailProps } from './PartDetail'
import { PartGroups, PartTable, type PartSort } from './PartRows'
import type { PartPlace } from './partPlace'
import {
  partPositionLabel,
  preferredPartMetrics,
  type WorkshopPartChange,
  type WorkshopPartMaintenance,
} from './partPresentation'
import { secondaryClass } from './controls'
import { mostUrgentPart } from './partTree'
import type { useWorkshopSelection } from './selection'
import { stickyBars, stickyHeaderOffset } from './stickyOffset'
import { LoadFailed, Loading, LoadMore } from './readState'
import { usePartPreferences } from './partListPreferences'
import { usePartFilters, usePartList, type PartListData } from './usePartList'
import { AddPartButton, PartsToolbar } from './PartsToolbar'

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

const asideGap = 12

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

function ScopedParts(props: PartsProps & { storageKey: string }) {
  const { query, selection, selectedPartId: chosenPartId, onSelect, onChange, onBesideChange, storageKey } = props
  const { t, i18n } = useTranslation()
  const language = supportedLanguageFrom(i18n.language)
  const schema = useGearSchema()
  const display = usePartPreferences(storageKey)
  const { prefs, setPrefs, layout, compact, wide } = display
  const filters = usePartFilters(props)
  const [sort, setSort] = useState<PartSort>()
  const data = usePartList(props, filters, schema, prefs.mount, layout === 'table' && !!sort)
  const suggestedMetrics = preferredPartMetrics(data.template?.metrics)
  // A phone's list shows one key figure per part until others are chosen; the part itself has them all.
  const metrics = prefs.metrics ?? (compact && layout === 'groups' ? suggestedMetrics.slice(0, 1) : suggestedMetrics)
  function toggleMetric(metric: WorkshopMetric) {
    setPrefs(previous => {
      const current = previous.metrics ?? metrics
      return {
        ...previous,
        metrics: current.includes(metric) ? current.filter(item => item !== metric) : [...current, metric],
      }
    })
  }
  const onAdd = onChange && !selection.historical ? () => onChange('create') : undefined

  // The address follows a click only once the whole page is ready for it. Until then the part clicked is shown already,
  // so no action can meet the part shown before.
  const [detailClosed, setDetailClosed] = useState(false)
  const [picked, setPicked] = useState<{ before: string | null; id: string | null }>()
  const inAddress = chosenPartId ?? null
  if (picked && picked.before !== inAddress) setPicked(undefined)
  const chosen = picked?.before === inAddress ? picked.id : inAddress
  // Beside the list, equipment opens on the part that needs attention first until the panel is closed.
  const suggested = layout === 'split' && wide && !!query.gear && !detailClosed && !chosen
  const selectedPartId = chosen ?? (suggested ? mostUrgentPart(data.rows, data.maintenance) : undefined)
  const showSplit = layout === 'split' && wide && !!selectedPartId
  const headerOffset = useStickyHeaderOffset(showSplit)
  useEffect(() => {
    if (!showSplit) return
    onBesideChange?.(true)
    return () => onBesideChange?.(false)
  }, [showSplit, onBesideChange])
  function select(id: string | null) {
    setDetailClosed(!id)
    if (id !== inAddress) setPicked({ before: inAddress, id })
    onSelect(id)
  }
  const openPart = (id: string) => select(id)
  const closePart = () => select(null)
  const detail = selectedPartId
    ? (props.renderDetail?.(selectedPartId, closePart, showSplit, openPart, data.maintenance?.get(selectedPartId)) ?? (
        <PartDetail
          key={selectedPartId}
          partId={selectedPartId}
          query={query}
          selection={selection}
          parts={props.parts}
          mountedSnapshot={data.mountedSnapshot}
          retryParts={props.retryParts}
          onSelectPart={openPart}
          onClose={closePart}
          beside={showSplit}
          onChange={onChange}
          onCare={props.onCare}
          maintenance={data.maintenance?.get(selectedPartId)}
          equipmentNames={props.equipmentNames}
          positionLabel={value => partPositionLabel(value, data.template, language, schema)}
        />
      ))
    : null

  return (
    <section className="min-w-0 space-y-3" aria-label={t('workshop.parts.title')}>
      <PartsToolbar
        data={data}
        filters={filters}
        schema={schema}
        gear={!!query.gear}
        compact={compact}
        layout={layout}
        onLayoutChange={value => setPrefs(previous => ({ ...previous, layout: value }))}
        onMountChange={value => setPrefs(previous => ({ ...previous, mount: value }))}
        metrics={metrics}
        onToggleMetric={toggleMetric}
        onAdd={onAdd}
        initialPanelOpen={!!query.gear && !!props.unplaced}
      />
      <div className={showSplit ? 'grid min-w-0 gap-4 lg:grid-cols-[minmax(0,1.7fr)_minmax(0,1fr)]' : 'min-w-0'}>
        <PartList
          source={props}
          data={data}
          display={display}
          metrics={metrics}
          selectedPartId={selectedPartId}
          onSelect={openPart}
          sort={sort}
          onSort={setSort}
          place={filters.place}
          onClear={filters.clear}
          onAdd={onAdd}
        />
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

/** From this many parts on, the groups of the account's list start closed on a phone. */
const foldFrom = 20

interface PartListProps {
  source: Pick<PartsProps, 'query' | 'selection' | 'equipmentNames' | 'renderImage' | 'onChange' | 'firstParts'>
  data: PartListData
  display: ReturnType<typeof usePartPreferences>
  metrics: readonly WorkshopMetric[]
  selectedPartId?: string | null
  onSelect: (id: string) => void
  sort?: PartSort
  onSort: (sort: PartSort) => void
  place?: PartPlace
  onClear: () => void
  onAdd?: () => void
}

function PartList({
  source,
  data,
  display,
  metrics,
  selectedPartId,
  onSelect,
  sort,
  onSort,
  place,
  onClear,
  onAdd,
}: PartListProps) {
  const { query, selection, equipmentNames, renderImage, onChange, firstParts } = source
  const { prefs, setPrefs, compact, layout } = display
  const { rows, count, hasFilters } = data
  // A phone starts with the group names of a long account list; ten screens of parts hide what is where.
  const [openedGroups, setOpenedGroups] = useState<readonly string[]>([])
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
  const rowProps = {
    rows,
    selectedPartId,
    onSelect,
    metrics,
    maintenance: data.maintenance,
    equipmentNames,
    gearId: query.gear,
    types: data.types,
    renderImage,
    zone: data.zone,
    template: data.template,
    mount: data.effectiveMount,
    onChange: selection.historical ? undefined : onChange,
    compact,
  }
  // Typing in the search field does not wait until a long list is drawn again.
  const list = useDeferredValue(
    !!rows.length &&
      (layout === 'table' ? (
        <PartTable {...rowProps} sort={sort} onSort={onSort} />
      ) : (
        <PartGroups {...rowProps} isCollapsed={isCollapsed} onToggle={toggleGroup} expandResults={hasFilters} />
      )),
  )
  // Drawing a long list follows a moment after its parts are there.
  const loading = data.enabled && (data.loading || (!!rows.length && !list))
  return (
    <div className="min-w-0 space-y-2">
      {loading && <Loading rows={list ? undefined : 6} />}
      {data.empty && (
        <PartEmptyState data={data} place={place} firstParts={firstParts} onClear={onClear} onAdd={onAdd} />
      )}
      {list}
      {data.failed ? <LoadFailed onRetry={data.retry} /> : data.more && <LoadMore query={data.more} />}
    </div>
  )
}

function PartEmptyState({
  data,
  place,
  firstParts,
  onClear,
  onAdd,
}: {
  data: PartListData
  place?: PartPlace
  firstParts?: ReactNode
  onClear: () => void
  onAdd?: () => void
}) {
  const { t } = useTranslation()
  const { emptyPlace, statusCounts, bare, hasFilters } = data
  return (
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
      {bare && <AddPartButton onAdd={onAdd} />}
      {!hasFilters && !place && firstParts}
      {hasFilters && (
        <button type="button" className={secondaryClass} onClick={onClear}>
          {emptyPlace && statusCounts?.all
            ? t('workshop.parts.places.showAll', { count: statusCounts.all })
            : t('workshop.parts.clearFilters')}
        </button>
      )}
    </div>
  )
}
