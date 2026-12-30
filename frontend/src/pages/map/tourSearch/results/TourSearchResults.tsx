import { useImperativeHandle, useLayoutEffect, useRef, useState, type ReactNode, type Ref, type RefObject } from 'react'
import { useTranslation } from 'react-i18next'
import { ChevronDown, ChevronUp, ListFilter } from 'lucide-react'
import type { MapSearch, MapSearchArea } from '@/api/mapSearch'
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
  area: MapSearchArea | null
  status: 'waiting' | 'ready' | 'invalid'
  userId: string
  filters: MapFilterState
  teleportThresholdM: number
  revision: number
  drawing?: boolean
  headerActions?: ReactNode
  areaRevision?: number
  retryFilters?: () => void
  toolbar: ReactNode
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

function ResultsPanel(props: TourSearchResultsProps & { sessionRevision: number }) {
  const { t } = useTranslation()
  const { ref, map, userId, toolbar } = props
  const { sessionRevision } = props
  const narrow = useMediaQuery('(max-width: 899px)')
  const [folded, setFolded] = useState(false)
  const collapsed = narrow && folded
  const panel = useRef<HTMLElement>(null)
  const preview = useRef<HTMLDivElement>(null)
  const dismiss = useRef<(() => boolean) | null>(null)
  const padding = () => (map && panel.current ? panelPadding(map, panel.current, preview.current, narrow) : undefined)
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
    open: (id, position) =>
      props.onOpenActivity(id, { ...position, userId, sessionRevision, teleportThresholdM: props.teleportThresholdM }),
  }

  return (
    <section
      ref={panel}
      data-search-sheet={narrow && !collapsed ? 'expanded' : undefined}
      tabIndex={-1}
      aria-label={t('map.tourSearch.results.title')}
      className={`absolute z-30 flex flex-col border border-neutral-200 bg-white text-neutral-900 shadow-xl dark:border-neutral-700 dark:bg-neutral-900 dark:text-neutral-100 focus-visible:ring-2 focus-visible:ring-accent-DEFAULT ${narrow ? 'inset-x-0 bottom-0 rounded-t-xl pb-[env(safe-area-inset-bottom)]' : 'right-3 top-3 bottom-10 w-[22rem] rounded-xl'} ${narrow && !collapsed ? 'h-[48%]' : ''}`}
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
            {t('map.tourSearch.results.title')}
            {collapsed ? <ChevronUp className="size-4 ml-auto" /> : <ChevronDown className="size-4 ml-auto" />}
          </button>
        ) : (
          <h2 className="flex-1 pl-1 text-sm font-semibold">{t('map.tourSearch.title')}</h2>
        )}
        {props.headerActions}
      </div>
      <div
        hidden={collapsed}
        className="max-h-[45%] shrink-0 overflow-y-auto overscroll-contain border-b border-neutral-200 dark:border-neutral-700"
      >
        {toolbar}
      </div>
      <div hidden={collapsed} className="relative min-h-0 flex-1 flex flex-col">
        <SearchBody props={props} view={view} />
      </div>
    </section>
  )
}

function SearchBody({
  props,
  view,
}: {
  props: TourSearchResultsProps & { sessionRevision: number }
  view: ResultView
}) {
  const { userId, filters, area, teleportThresholdM, restore, sessionRevision, status } = props
  function searchForLimit(limit: number) {
    const search = area && { area, filters: Object.fromEntries(heatmapFilterParams(filters, limit)) }
    return { search, key: JSON.stringify([userId, sessionRevision, search, props.areaRevision]) }
  }

  // The settings cache can expire during an activity visit. Keep the bookmark
  // keyed by the original predicates until the new limit has been checked.
  const [bookmark, setBookmark] = useState(() =>
    restore?.userId === userId && restore.sessionRevision === sessionRevision
      ? { position: restore, key: searchForLimit(restore.teleportThresholdM).key }
      : undefined,
  )
  const { search, key } = searchForLimit(
    bookmark && status !== 'ready' ? bookmark.position.teleportThresholdM : teleportThresholdM,
  )
  useLayoutEffect(() => {
    if (bookmark && (status === 'ready' || key !== bookmark.key)) setBookmark(undefined)
  }, [bookmark, key, status])
  const initial = bookmark?.key === key ? bookmark.position : undefined
  return <SearchSession key={key} search={search} props={props} initial={initial} view={view} />
}

interface SessionProps {
  search: MapSearch | null
  props: TourSearchResultsProps
  initial?: ResultsReturn
  view: ResultView
}

function SearchSession({ search, props, initial, view }: SessionProps) {
  const { t } = useTranslation()
  const { userId, status, revision, retryFilters } = props
  // Keep only the bookmark across validation. A changed predicate or area
  // replaces this session, while a revision only replaces its checked pages.
  const position = useRef<ResultPosition>({ anchor: initial?.anchor ?? null, selectedId: initial?.selectedId ?? null })
  const [generation, setGeneration] = useState(0)
  const reload = () => setGeneration(n => n + 1)
  if (search?.filters.sport_type === '') return <EmptyResults />
  if (status === 'waiting') return <ResultProgress />
  if (retryFilters) return <ResultProgress retry={retryFilters} />
  if (!userId || status !== 'ready' || !search)
    return (
      <p role="status" className="p-3 text-sm">
        {t('map.tourSearch.results.invalid')}
      </p>
    )
  return (
    <CheckedResults key={`${revision}:${generation}`} search={search} position={position} reload={reload} view={view} />
  )
}

function CheckedResults(props: {
  search: MapSearch
  position: RefObject<ResultPosition>
  reload: () => void
  view: ResultView
}) {
  const { position, reload, view } = props
  const [search] = useState(props.search)
  const pages = useSearchPages(search, position, reload)
  if (!pages.result)
    return (
      <div hidden={view.collapsed}>
        <ResultProgress retry={pages.error ? reload : undefined} />
      </div>
    )
  return <ResultsList {...pages} {...pages.result} view={view} search={search} position={position} reload={reload} />
}
