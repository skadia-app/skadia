import {
  memo,
  useCallback,
  useMemo,
  useImperativeHandle,
  useLayoutEffect,
  useRef,
  useState,
  type RefObject,
} from 'react'
import { useTranslation } from 'react-i18next'
import { ChevronDown, ChevronUp } from 'lucide-react'
import type { MapSearch, MapSearchItem, MapSearchPage } from '@/api/mapSearch'
import { TrackPreviewRow } from '@/components/map/TrackPreviewRow'
import { Spinner } from '@/components/ui/Spinner'
import { defaultSportColor, type SportRef } from '@/lib/sportColors'
import { isKeyboardActivation } from '../activation'
import { ResultPreview } from './ResultPreview'
import {
  EmptyResults,
  Incomplete,
  MatchSport,
  PassageMeasurements,
  ResultProgress,
  ResultSummary,
} from './ResultSummary'
import type { ResultView } from './TourSearchResults'
import { readAnchor, restoreAnchor, outingRow } from './listPosition'
import { zoomToResult } from './resultTrack'
import type { ResultPosition, useSearchPages } from './useSearchPages'

interface Props extends Pick<ReturnType<typeof useSearchPages>, 'load' | 'loading' | 'error'> {
  view: ResultView
  search: MapSearch
  position: RefObject<ResultPosition & { rechecking?: string }>
  page: MapSearchPage
  selected: MapSearchItem | null
  reload: () => void
}

function LoadPage({
  direction,
  passages,
  load,
  loading,
  error,
}: Pick<Props, 'load' | 'loading' | 'error'> & { direction: 'before' | 'after'; passages: boolean }) {
  const { t } = useTranslation()
  const Icon = direction === 'before' ? ChevronUp : ChevronDown
  if (error?.direction === direction)
    return <ResultProgress reason={error.reason} passages={passages} retry={() => load(direction)} />
  return (
    <button
      type="button"
      disabled={!!loading}
      onClick={() => load(direction)}
      className="w-full flex items-center justify-center gap-1 py-2.5 text-xs font-medium text-accent-DEFAULT cursor-pointer disabled:opacity-50 hover:bg-accent-DEFAULT/10 focus-visible:ring-inset focus-visible:ring-2 focus-visible:ring-accent-DEFAULT"
    >
      {loading === direction ? <Spinner /> : <Icon className="size-4" />}
      {passages
        ? t(direction === 'before' ? 'map.tourSearch.passages.previous' : 'map.tourSearch.passages.next')
        : direction === 'before'
          ? t('map.tourSearch.results.newer')
          : t('map.tourSearch.results.older')}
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
  getSportColor,
  pinned,
  hovered,
  actions,
}: {
  item: MapSearchItem
  getSportColor: (sport: SportRef) => string
  pinned: boolean
  hovered: boolean
  actions: RowActions
}) {
  return (
    <TrackPreviewRow
      data-outing={item.id}
      item={item}
      color={getSportColor(item)}
      measurements={'duration_s' in item ? <PassageMeasurements item={item} /> : undefined}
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

// Wait for the pointer or focus to settle before measuring a passage.
// An explicit pin bypasses this delay and cancels both pending previews.
function useTemporaryRow(passages: boolean) {
  const [row, setRow] = useState<MapSearchItem | null>(null)
  const timer = useRef<number | undefined>(undefined)
  const cancel = useCallback(() => window.clearTimeout(timer.current), [])
  useLayoutEffect(() => cancel, [cancel])
  const show = useCallback(
    (item: MapSearchItem | null, grace = 0) => {
      cancel()
      const delay = item && passages ? 150 : grace
      if (item && delay) setRow(null)
      if (delay) timer.current = window.setTimeout(() => setRow(item), delay)
      else setRow(item)
    },
    [cancel, passages],
  )
  return [row, show, cancel] as const
}

export function ResultsList({ view, search, position, page, selected, reload, ...paging }: Props) {
  const { narrow, collapsed, preview, dismiss, map, styleVersion, getSportColor = defaultSportColor } = view
  const passages = search.mode === 'passages'
  const list = useRef<HTMLDivElement>(null)
  const [pinned, setPinned] = useState(selected)
  const [hover, setHover, keepHover] = useTemporaryRow(passages)
  const [focused, setFocused] = useTemporaryRow(passages)
  const active = hover ?? focused ?? pinned
  const inline = narrow && !!pinned
  const restoringFocus = useRef<string | null>(null)
  const focusPreview = useRef(false)

  function anchor() {
    return (list.current && readAnchor(list.current)) ?? position.current.anchor
  }

  useLayoutEffect(() => {
    // Keep the anchor as pages arrive or the inline preview resizes the list.
    const element = list.current
    if (!element || collapsed) return
    const saved = position.current.anchor
    const found = page.items.some(item => item.id === saved?.id)
    restoreAnchor(element, found ? saved : null)
    position.current.anchor = readAnchor(element) ?? (found ? saved : null)
  }, [page.offset, page.next_offset, collapsed, inline, position])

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
        setHover(item)
      },
      leave() {
        setHover(null, 100)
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
        position.current.rechecking = undefined
        setFocused(null)
        setHover(null)
        focusPreview.current = keyboard || narrow
        setPinned(item)
        if (pinned === item && focusPreview.current) preview.current?.focus({ preventScroll: true })
      },
    }),
    [position, preview, narrow, pinned, setHover, setFocused],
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

  function revalidate(id: string) {
    const saved = position.current
    if (saved.selectedId === id) {
      // Re-read the pinned row once. A second conflict must not start a
      // list/detail loop, even if the server still lists the same passage.
      if (passages && saved.rechecking !== id) saved.rechecking = id
      else saved.selectedId = null
    }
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
        {page.incomplete && <Incomplete passages={passages} />}
        {page.total === 0 ? (
          <EmptyResults passages={passages} />
        ) : (
          <>
            <ResultSummary page={page} />
            {page.offset > 0 && <LoadPage passages={passages} {...paging} direction="before" />}
            <div data-outings className="divide-y divide-neutral-100 dark:divide-neutral-800">
              {page.items.map(item => (
                <ResultRow
                  key={item.id}
                  item={item}
                  getSportColor={getSportColor}
                  pinned={pinned?.id === item.id}
                  hovered={active?.id === item.id}
                  actions={actions}
                />
              ))}
            </div>
            {page.next_offset != null && <LoadPage passages={passages} {...paging} direction="after" />}
          </>
        )}
      </div>
      {active && (
        <div
          ref={preview}
          data-inline-preview={inline ? '' : undefined}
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
              key={'outing_id' in active ? [active.id, active.outing_id, active.passage_revision].join(':') : active.id}
              item={active}
              search={search}
              map={map}
              styleVersion={styleVersion}
              getSportColor={getSportColor}
              onChanged={() => revalidate(active.id)}
              onVerified={() => {
                if (position.current.rechecking === active.id) position.current.rechecking = undefined
              }}
              onClose={close}
              onOpen={() =>
                view.open('outing_id' in active ? active.outing_id : active.id, {
                  selectedId: pinned?.id ?? null,
                  anchor: anchor(),
                })
              }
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
