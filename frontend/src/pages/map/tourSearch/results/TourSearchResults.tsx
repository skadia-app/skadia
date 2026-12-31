import { useImperativeHandle, useLayoutEffect, useRef, useState, type ReactNode, type Ref, type RefObject } from 'react'
import { useTranslation } from 'react-i18next'
import { ChevronDown, ChevronUp, ListFilter } from 'lucide-react'
import type { MapSearch, MapSearchTarget, PassageCounts } from '@/api/mapSearch'
import { useMediaQuery } from '@/hooks/useMediaQuery'
import { useAuthSessionRevision } from '@/lib/authSession'
import type { MapFilterState } from '@/lib/mapFilterState'
import { heatmapFilterParams } from '@/lib/mapHeatmap'
import type { Map as MapLibreMap, PaddingOptions } from '@/lib/maplibre'
import type { SportRef } from '@/lib/sportColors'
import { ResultsList } from './ResultsList'
import { EmptyResults, ResultProgress } from './ResultSummary'
import { panelPadding, type ZoomToResult } from './resultTrack'
import { useSearchPages, type ResultPosition } from './useSearchPages'

export interface ResultsReturn extends ResultPosition {
  teleportThresholdM: number
  userId: string
  sessionRevision: number
}

export interface ResultsControls {
  /** Call after cancelling an unfinished drawing, before closing the tool. */
  dismissPreview: () => boolean
  focus: () => void
  padding: () => PaddingOptions | undefined
}

export interface TourSearchResultsProps {
  ref?: Ref<ResultsControls>
  map: MapLibreMap | null
  styleVersion: number
  target: MapSearchTarget
  status: 'waiting' | 'ready' | 'invalid'
  userId: string
  filters: MapFilterState
  teleportThresholdM: number
  revision: number
  drawing?: boolean
  headerActions?: ReactNode
  areaRevision?: number
  retryFilters?: () => void
  toolbar: (counts?: PassageCounts) => ReactNode
  restore?: ResultsReturn
  getSportColor?: (sport: SportRef) => string
  onOpenActivity: (id: string, position: ResultsReturn) => void
  onZoom?: ZoomToResult
}

export interface ResultView extends Pick<TourSearchResultsProps, 'map' | 'styleVersion' | 'getSportColor' | 'onZoom'> {
  narrow: boolean
  collapsed: boolean
  preview: RefObject<HTMLDivElement | null>
  dismiss: RefObject<(() => boolean) | null>
  padding: ResultsControls['padding']
  setCounts: (counts?: PassageCounts) => void
  open: (id: string, position: ResultPosition) => void
}

// The toolbar stays mounted through page changes, retries and revalidation.
export function TourSearchResults(props: TourSearchResultsProps) {
  const sessionRevision = useAuthSessionRevision()
  const [owner, setOwner] = useState(props.userId)
  const [session] = useState(sessionRevision)
  const [discarded, setDiscarded] = useState(false)
  const changed = session !== sessionRevision || (!!owner && owner !== props.userId)
  useLayoutEffect(() => {
    if (changed) setDiscarded(true)
    else if (!owner) setOwner(props.userId)
  }, [changed, owner, props.userId])
  if (changed || discarded) return null
  return <ResultsPanel {...props} sessionRevision={sessionRevision} />
}

function usePanelLayout({ target, drawing }: TourSearchResultsProps, folded: boolean) {
  const narrow = useMediaQuery('(max-width: 899px)')
  const landscape = useMediaQuery('(min-width: 640px) and (orientation: landscape)')
  if (!narrow) return { narrow, bottom: false, placement: 'right-3 top-3 bottom-10 w-[22rem] rounded-xl' }
  const sheet = 'inset-x-0 bottom-0 rounded-t-xl pb-[env(safe-area-inset-bottom)]'
  if (folded) return { narrow, bottom: true, placement: sheet }
  if (target.mode === 'area') return { narrow, bottom: true, placement: sheet + ' h-[48%]' }
  if (landscape)
    return {
      narrow,
      bottom: false,
      placement: 'inset-y-0 right-0 w-[23rem] max-w-[48%] rounded-l-xl pb-[env(safe-area-inset-bottom)]',
    }
  // The keyboard places points at the canvas center.
  const height = drawing || target.controls.length < 2 ? ' h-[48%]' : ' h-[max(54%,min(64%,21rem))]'
  return { narrow, bottom: true, placement: sheet + height }
}

function ResultsPanel(props: TourSearchResultsProps & { sessionRevision: number }) {
  const { t } = useTranslation()
  const { ref, map, userId, toolbar } = props
  const { sessionRevision } = props
  const title = t(props.target.mode === 'passages' ? 'map.tourSearch.passages.title' : 'map.tourSearch.results.title')
  const [folded, setFolded] = useState(false)
  const [counts, setCounts] = useState<PassageCounts>()
  const { narrow, bottom, placement } = usePanelLayout(props, folded)
  const collapsed = narrow && folded
  const panel = useRef<HTMLElement>(null)
  const preview = useRef<HTMLDivElement>(null)
  const dismiss = useRef<(() => boolean) | null>(null)
  const padding = () =>
    map && panel.current
      ? panelPadding(map, panel.current, preview.current, bottom, props.target.mode === 'passages')
      : undefined
  useImperativeHandle(ref, () => ({
    dismissPreview: () => dismiss.current?.() ?? false,
    focus: () => {
      setFolded(false)
      panel.current?.focus({ preventScroll: true })
    },
    padding,
  }))
  const view: ResultView = {
    map,
    styleVersion: props.styleVersion,
    getSportColor: props.getSportColor,
    onZoom: props.onZoom,
    narrow: narrow || !!props.drawing,
    collapsed,
    preview,
    dismiss,
    padding,
    setCounts,
    open: (id, position) =>
      props.onOpenActivity(id, { ...position, userId, sessionRevision, teleportThresholdM: props.teleportThresholdM }),
  }

  return (
    <section
      ref={panel}
      data-search-sheet={narrow && !collapsed ? 'expanded' : undefined}
      data-passage-sheet={narrow && props.target.mode === 'passages' && !props.drawing ? '' : undefined}
      tabIndex={-1}
      aria-label={title}
      className={`absolute z-30 flex flex-col border border-neutral-200 bg-white text-neutral-900 shadow-xl dark:border-neutral-700 dark:bg-neutral-900 dark:text-neutral-100 focus-visible:ring-2 focus-visible:ring-accent-DEFAULT ${placement}`}
    >
      <div className="shrink-0 flex items-center gap-1 px-2 pt-1 text-xs font-medium">
        {narrow ? (
          <button
            type="button"
            className="flex-1 flex gap-2 items-center text-left px-1 py-2.5 text-sm font-semibold cursor-pointer focus-visible:ring-2 focus-visible:ring-inset focus-visible:ring-accent-DEFAULT"
            aria-expanded={!collapsed}
            onClick={() => setFolded(!folded)}
          >
            <ListFilter className="size-4 text-accent-DEFAULT" />
            {title}
            {collapsed ? <ChevronUp className="size-4 ml-auto" /> : <ChevronDown className="size-4 ml-auto" />}
          </button>
        ) : (
          <h2 className="flex-1 pl-1 text-sm font-semibold">{t('map.tourSearch.title')}</h2>
        )}
        {props.headerActions}
      </div>
      <div
        hidden={collapsed}
        className="search-toolbar max-h-[45%] shrink-0 overflow-y-auto overscroll-contain border-b border-neutral-200 dark:border-neutral-700"
      >
        {toolbar(counts)}
      </div>
      <div hidden={collapsed} className="relative min-h-0 flex-1 flex flex-col">
        <SearchBody props={props} view={view} />
      </div>
    </section>
  )
}

function locallyEmpty(search: MapSearch) {
  return search.filters.sport_type === '' && (search.mode === 'area' || search.controls.length >= 2)
}

function SearchBody({
  props,
  view,
}: {
  props: TourSearchResultsProps & { sessionRevision: number }
  view: ResultView
}) {
  const { userId, filters, target, teleportThresholdM, restore, sessionRevision, status } = props
  function searchForLimit(limit: number) {
    const predicates = Object.fromEntries(heatmapFilterParams(filters, limit))
    // Both directions share counts. A pin belongs to only one direction.
    const scope = target.mode === 'area' ? target : target.controls
    const countKey = JSON.stringify([userId, sessionRevision, scope, predicates, props.areaRevision])
    return {
      search: { ...target, filters: predicates },
      countKey,
      key: target.mode === 'area' ? countKey : countKey + target.direction,
    }
  }

  // The settings cache can expire during an activity visit. Keep the bookmark
  // keyed by the original predicates until the new limit has been checked.
  const [bookmark, setBookmark] = useState(() =>
    restore?.userId === userId && restore.sessionRevision === sessionRevision
      ? { position: restore, key: searchForLimit(restore.teleportThresholdM).key }
      : undefined,
  )
  const { search, key, countKey } = searchForLimit(
    bookmark && status !== 'ready' ? bookmark.position.teleportThresholdM : teleportThresholdM,
  )
  useLayoutEffect(() => {
    if (bookmark && (status === 'ready' || key !== bookmark.key)) setBookmark(undefined)
  }, [bookmark, key, status])
  const { setCounts } = view
  const zeroCounts = search.mode === 'passages' && status === 'ready' && locallyEmpty(search)
  useLayoutEffect(() => {
    setCounts(zeroCounts ? { forward: 0, reverse: 0 } : undefined)
  }, [setCounts, countKey, props.revision, status, zeroCounts])
  const initial = bookmark?.key === key ? bookmark.position : undefined
  return <SearchSession key={key} search={search} props={props} initial={initial} view={view} />
}

interface SessionProps {
  search: MapSearch
  props: TourSearchResultsProps
  initial?: ResultsReturn
  view: ResultView
}

function SearchSession({ search, props, initial, view }: SessionProps) {
  const { t } = useTranslation()
  const { userId, status, revision, retryFilters } = props
  // Keep only the bookmark across validation. A changed predicate or area
  // replaces this session, while a revision only replaces its checked pages.
  const passages = search.mode === 'passages'
  const ordering = passages ? search.sort + search.order : ''
  const position = useRef({ anchor: initial?.anchor ?? null, selectedId: initial?.selectedId ?? null, ordering })
  const [generation, setGeneration] = useState(0)
  const reload = () => {
    view.setCounts(undefined)
    setGeneration(n => n + 1)
  }
  if (passages && search.controls.length < 2)
    return <p className="p-3 text-xs">{t('map.tourSearch.passages.timing')}</p>
  if (locallyEmpty(search)) return <EmptyResults passages={passages} />
  if (status === 'waiting') return <ResultProgress passages={passages} />
  if (retryFilters) return <ResultProgress retry={retryFilters} />
  if (!userId || status !== 'ready')
    return (
      <p role="status" className="p-3 text-sm">
        {t(passages ? 'map.tourSearch.passages.invalid' : 'map.tourSearch.results.invalid')}
      </p>
    )
  return (
    <CheckedResults
      key={`${revision}:${generation}:${ordering}`}
      ordering={ordering}
      search={search}
      position={position}
      reload={reload}
      view={view}
    />
  )
}

function CheckedResults(props: {
  search: MapSearch
  ordering: string
  position: RefObject<ResultPosition & { ordering: string }>
  reload: () => void
  view: ResultView
}) {
  const { position, ordering, reload, view } = props
  const [search] = useState(props.search)
  useLayoutEffect(() => {
    // A new sort starts at the top. The pin is rechecked independently.
    if (position.current.ordering !== ordering) {
      position.current.ordering = ordering
      position.current.anchor = null
    }
  }, [ordering, position])
  const pages = useSearchPages(search, position, reload)
  const { setCounts } = view
  useLayoutEffect(() => {
    // A failed adjacent page leaves the confirmed window and its counts intact.
    if (search.mode !== 'passages') return
    if (pages.result) setCounts(pages.result.page.counts)
    else if (pages.error) setCounts(undefined)
  }, [setCounts, search.mode, pages.error, pages.result])
  if (!pages.result)
    return (
      <div hidden={view.collapsed}>
        <ResultProgress
          passages={search.mode === 'passages'}
          reason={pages.error?.reason}
          retry={pages.error ? reload : undefined}
        />
      </div>
    )
  return <ResultsList {...pages} {...pages.result} view={view} search={search} position={position} reload={reload} />
}
