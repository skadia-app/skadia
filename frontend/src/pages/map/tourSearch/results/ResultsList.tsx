import { memo, useMemo, useImperativeHandle, useLayoutEffect, useRef, useState, type RefObject } from 'react'
import { useTranslation } from 'react-i18next'
import { ChevronDown, ChevronUp } from 'lucide-react'
import type { MapSearch, MapSearchItem, MapSearchPage } from '@/api/mapSearch'
import { TrackPreviewRow } from '@/components/map/TrackPreviewRow'
import { Spinner } from '@/components/ui/Spinner'
import { defaultSportColor } from '@/lib/sportColors'
import { isKeyboardActivation } from '../activation'
import { ResultPreview } from './ResultPreview'
import { EmptyResults, Incomplete, MatchSport, ResultProgress, ResultSummary } from './ResultSummary'
import type { ResultView } from './TourSearchResults'
import { readAnchor, restoreAnchor, outingRow } from './listPosition'
import { zoomToResult } from './resultTrack'
import type { ResultPosition, useSearchPages } from './useSearchPages'

interface Props extends Pick<ReturnType<typeof useSearchPages>, 'load' | 'loading' | 'error'> {
  view: ResultView
  search: MapSearch
  position: RefObject<ResultPosition>
  page: MapSearchPage
  selected: MapSearchItem | null
  reload: () => void
}

function LoadPage({
  direction,
  load,
  loading,
  error,
}: Pick<Props, 'load' | 'loading' | 'error'> & { direction: 'before' | 'after' }) {
  const { t } = useTranslation()
  const Icon = direction === 'before' ? ChevronUp : ChevronDown
  if (error === direction) return <ResultProgress retry={() => load(direction)} />
  return (
    <button
      type="button"
      disabled={!!loading}
      onClick={() => load(direction)}
      className="w-full flex items-center justify-center gap-1 py-2.5 text-xs font-medium text-accent-DEFAULT cursor-pointer disabled:opacity-50 hover:bg-accent-DEFAULT/10 focus-visible:ring-inset focus-visible:ring-2 focus-visible:ring-accent-DEFAULT"
    >
      {loading === direction ? <Spinner /> : <Icon className="size-4" />}
      {direction === 'before' ? t('map.tourSearch.results.newer') : t('map.tourSearch.results.older')}
    </button>
  )
}

interface RowActions {
  hover: (item: MapSearchItem) => void
  leave: () => void
  focus: (item: MapSearchItem) => void
  blur: (target: EventTarget | null) => void
  pin: (item: MapSearchItem, keyboard: boolean) => void
}

// Moving between two rows should not reformat every trip on every loaded page.
const ResultRow = memo(function ResultRow({
  item,
  color,
  pinned,
  hovered,
  actions,
}: {
  item: MapSearchItem
  color: string
  pinned: boolean
  hovered: boolean
  actions: RowActions
}) {
  return (
    <TrackPreviewRow
      data-outing={item.id}
      item={item}
      color={color}
      subtitle={<MatchSport item={item} />}
      pinned={pinned}
      hovered={hovered}
      onPointerEnter={event => {
        if (event.pointerType !== 'touch') actions.hover(item)
      }}
      onPointerLeave={actions.leave}
      onFocus={() => actions.focus(item)}
      onBlur={event => actions.blur(event.relatedTarget)}
      onClick={event => actions.pin(item, isKeyboardActivation(event))}
    />
  )
})

export function ResultsList({ view, search, position, page, selected, reload, ...paging }: Props) {
  const { narrow, collapsed, preview, dismiss, map, styleVersion, getSportColor = defaultSportColor } = view
  const list = useRef<HTMLDivElement>(null)
  const [pinned, setPinned] = useState(selected)
  const [hover, setHover] = useState<MapSearchItem | null>(null)
  const [focused, setFocused] = useState<MapSearchItem | null>(null)
  const active = hover ?? focused ?? pinned
  const inline = narrow && !!pinned
  const restoringFocus = useRef<string | null>(null)
  const hoverTimer = useRef<number | undefined>(undefined)
  function keepHover() {
    window.clearTimeout(hoverTimer.current)
  }
  useLayoutEffect(() => () => window.clearTimeout(hoverTimer.current), [])
  const focusPreview = useRef(false)

  function anchor() {
    return (list.current && readAnchor(list.current)) ?? position.current.anchor
  }

  useLayoutEffect(() => {
    // Restore after the anchored page arrives and after prepending newer rows.
    const element = list.current
    if (!element || collapsed) return
    const saved = position.current.anchor
    const found = page.items.some(item => item.id === saved?.id)
    restoreAnchor(element, found ? saved : null)
    position.current.anchor = readAnchor(element) ?? (found ? saved : null)
  }, [page.offset, page.next_offset, collapsed, position])

  useLayoutEffect(() => {
    position.current.selectedId = pinned?.id ?? null
    if (focusPreview.current && pinned) {
      preview.current?.focus({ preventScroll: true })
      focusPreview.current = false
    }
  }, [position, pinned, preview])

  const actions = useMemo<RowActions>(
    () => ({
      hover(item) {
        window.clearTimeout(hoverTimer.current)
        setHover(item)
      },
      leave() {
        window.clearTimeout(hoverTimer.current)
        hoverTimer.current = window.setTimeout(() => setHover(null), 100)
      },
      focus(item) {
        if (restoringFocus.current) return
        setHover(null)
        setFocused(item)
      },
      blur(target) {
        if (!(target instanceof Node && preview.current?.contains(target))) setFocused(null)
      },
      pin(item, keyboard) {
        position.current.anchor = anchor()
        setFocused(null)
        setHover(null)
        focusPreview.current = keyboard || narrow
        setPinned(item)
        if (pinned === item && focusPreview.current) preview.current?.focus({ preventScroll: true })
      },
    }),
    [position, preview, narrow, pinned],
  )

  useLayoutEffect(() => {
    const id = restoringFocus.current
    if (!id) return
    const row = outingRow(list.current, id)
    const target = row ?? list.current
    target?.focus({ preventScroll: true })
    restoringFocus.current = null
  }, [active])

  function close() {
    if (!active) return false
    setFocused(null)
    setHover(null)
    if (active.id === pinned?.id) {
      setPinned(null)
      position.current.selectedId = null
    }
    restoringFocus.current = active.id
    return true
  }
  useImperativeHandle(dismiss, () => close)

  function unavailable(id: string) {
    if (position.current.selectedId === id) position.current.selectedId = null
    reload()
  }

  return (
    <>
      <div
        ref={list}
        hidden={collapsed}
        tabIndex={-1}
        inert={inline}
        className="min-h-0 flex-1 overflow-y-auto overscroll-contain [overflow-anchor:none] rounded-b-xl inert:invisible"
        onScroll={() => {
          position.current.anchor = anchor()
        }}
      >
        {page.incomplete && <Incomplete />}
        {page.total === 0 ? (
          <EmptyResults />
        ) : (
          <>
            <ResultSummary page={page} />
            {page.offset > 0 && <LoadPage {...paging} direction="before" />}
            <div data-outings className="divide-y divide-neutral-100 dark:divide-neutral-800">
              {page.items.map(item => (
                <ResultRow
                  key={item.id}
                  item={item}
                  color={getSportColor(item)}
                  pinned={pinned?.id === item.id}
                  hovered={active?.id === item.id}
                  actions={actions}
                />
              ))}
            </div>
            {page.next_offset != null && <LoadPage {...paging} direction="after" />}
          </>
        )}
      </div>
      {active && (
        <div
          ref={preview}
          tabIndex={-1}
          hidden={collapsed}
          className={
            inline
              ? 'absolute inset-0 rounded-t-xl overflow-y-auto overscroll-contain'
              : narrow
                ? 'absolute bottom-full inset-x-0 max-h-[35dvh] overflow-y-auto bg-white dark:bg-neutral-900'
                : 'absolute top-0 right-full w-[20rem] max-h-full overflow-y-auto overscroll-contain pr-2'
          }
          onPointerEnter={keepHover}
          onPointerLeave={() => setHover(null)}
          onBlur={event => {
            if (!event.currentTarget.contains(event.relatedTarget)) setFocused(null)
          }}
        >
          <div className="rounded-xl shadow-lg border border-neutral-200 dark:border-neutral-700 bg-white dark:bg-neutral-900">
            <ResultPreview
              key={active.id}
              item={active}
              search={search}
              map={map}
              styleVersion={styleVersion}
              getSportColor={getSportColor}
              onMissing={() => unavailable(active.id)}
              onClose={close}
              onOpen={() => view.open(active.id, { selectedId: pinned?.id ?? null, anchor: anchor() })}
              onZoom={bounds => {
                const padding = view.padding()
                if (map && padding) zoomToResult(map, bounds, padding, view.onZoom)
              }}
              showCard={!collapsed}
            />
          </div>
        </div>
      )}
    </>
  )
}
