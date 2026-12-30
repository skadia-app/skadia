import { type ReactNode, useEffect, useLayoutEffect, useRef, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { Circle, Frame, LocateFixed, RectangleHorizontal, RefreshCw, SlidersHorizontal, X } from 'lucide-react'
import { ModalShell } from '@/components/ui/ModalShell'
import { hasOwnUndo } from '@/hooks/useUndoShortcuts'
import type { Map as MapLibreMap } from '@/lib/maplibre'
import type { DrawingControls } from './drawing'
import { blocked } from './pointers'
import { TourSearchDrawing, type DrawingLabels, type DrawingStatus } from './TourSearchDrawing'
import { TourSearchResults, type ResultsControls, type TourSearchResultsProps } from './results/TourSearchResults'
import { handles, type Selection } from './selection'
import { type SearchSettings, useSearchFilters } from './searchFilters'

interface Props
  extends Pick<
    TourSearchResultsProps,
    'filters' | 'userId' | 'teleportThresholdM' | 'styleVersion' | 'restore' | 'getSportColor' | 'onOpenActivity'
  > {
  map: MapLibreMap
  selection: Selection
  settings: SearchSettings
  commit: (next: Selection) => void
  close: () => void
  filterPanel: ReactNode
}

const action =
  'inline-flex items-center justify-center gap-1.5 rounded-lg px-2 py-1.5 min-h-8 pointer-coarse:min-h-11 cursor-pointer hover:bg-neutral-100 dark:hover:bg-neutral-800 focus-visible:ring-2 focus-visible:ring-inset focus-visible:ring-accent-DEFAULT'

function useDrawingLabels(): DrawingLabels {
  const { t } = useTranslation()
  const corner = (number: number) => t('map.tourSearch.corner', { number })
  return {
    handles: {
      center: t('map.tourSearch.center'),
      radius: t('map.tourSearch.resize'),
      0: corner(1),
      1: corner(2),
      2: corner(3),
      3: corner(4),
    },
    radius: distance => t('map.tourSearch.radius', { distance }),
    sides: (a, b, c, d) => t('map.tourSearch.sides', { a, b, c, d }),
  }
}

const modes = [
  { kind: 'viewport', icon: Frame },
  { kind: 'circle', icon: Circle },
  { kind: 'rectangle', icon: RectangleHorizontal },
] as const

function ShapePicker({ mode, choose }: { mode: Selection['kind']; choose: (kind: Selection['kind']) => void }) {
  const { t } = useTranslation()
  return (
    <div className="flex flex-wrap gap-1 rounded-lg bg-neutral-100 dark:bg-neutral-800 p-0.5">
      {modes.map(({ kind, icon: Icon }) => (
        <button
          key={kind}
          type="button"
          aria-pressed={mode === kind}
          className={`${action} flex-1 aria-pressed:bg-accent-DEFAULT/15 aria-pressed:text-accent-DEFAULT`}
          onClick={() => choose(kind)}
        >
          <Icon size={15} aria-hidden />
          {t('map.tourSearch.' + kind)}
        </button>
      ))}
    </div>
  )
}

function FilterSummary({ active, invalid }: ReturnType<typeof useSearchFilters>) {
  const { t } = useTranslation()
  if (!active && !invalid) return null
  return (
    <p role="status" className="px-1 text-neutral-600 dark:text-neutral-300 break-words">
      {invalid && (
        <strong className="block text-red-700 dark:text-red-300">
          {t('map.tourSearch.invalidFilters', { values: invalid })}
        </strong>
      )}
      {active}
    </p>
  )
}

export function TourSearch({ map, selection, settings, close, commit, filterPanel, ...reader }: Props) {
  const { t } = useTranslation()
  const [filtersOpen, setFiltersOpen] = useState(false)
  const closeFilters = () => setFiltersOpen(false)
  const drawing = useRef<DrawingControls>(null)
  const results = useRef<ResultsControls>(null)
  const labels = useDrawingLabels()
  const [areaRevision, setAreaRevision] = useState(0)
  const [draft, setDraft] = useState<DrawingStatus>(null)
  const [error, setError] = useState<Selection['kind'] | null>(null)
  const filters = useSearchFilters(reader.filters, settings)
  const mode = draft?.kind === 'draw' ? draft.mode : selection.kind

  useLayoutEffect(() => results.current?.focus(), [])
  useEffect(() => {
    // The drawing takes Escape in capture and nested menus on document.
    function handleEscape(event: KeyboardEvent) {
      if (event.key !== 'Escape' || event.defaultPrevented || event.repeat || blocked() || hasOwnUndo(event.target))
        return
      event.preventDefault()
      if (!results.current?.dismissPreview()) close()
    }
    window.addEventListener('keydown', handleEscape)
    return () => window.removeEventListener('keydown', handleEscape)
  }, [close])

  function choose(kind: Selection['kind']) {
    setError(null)
    if (kind === 'viewport') drawing.current?.capture()
    else drawing.current?.start(kind)
  }

  const headerActions = (
    <>
      <button type="button" className={action} aria-haspopup="dialog" onClick={() => setFiltersOpen(true)}>
        <SlidersHorizontal size={15} aria-hidden />
        {t('map.filters.title')}
      </button>
      <button type="button" className={action} aria-label={t('map.tourSearch.close')} onClick={close}>
        <X size={18} aria-hidden />
      </button>
    </>
  )
  const toolbar = (
    <div className="p-2 text-xs font-medium space-y-1">
      <FilterSummary {...filters} />
      <ShapePicker mode={mode} choose={choose} />
      {error && (
        <p role="alert" className="px-1 text-red-700 dark:text-red-300">
          {t(error === 'viewport' ? 'map.tourSearch.invalidView' : 'map.tourSearch.invalidShape')}
        </p>
      )}
      {draft ? (
        <>
          <p role="status" className="px-1 font-normal">
            {draft.kind === 'edit'
              ? labels.handles[draft.handle]
              : t(draft.anchored ? 'map.tourSearch.finish' : 'map.tourSearch.start')}{' '}
            {t('map.tourSearch.keyboard')}
          </p>
          <div className="flex flex-wrap justify-between">
            <button type="button" className={action} onClick={() => drawing.current?.confirmCenter()}>
              {t('map.tourSearch.confirm')}
            </button>
            <button
              type="button"
              className={action}
              onClick={() => {
                setError(null)
                drawing.current?.cancel()
              }}
            >
              {t('common.cancel')}
            </button>
          </div>
        </>
      ) : (
        <div className="flex flex-wrap items-center justify-between gap-1">
          {selection.kind === 'viewport' ? (
            <button type="button" className={`${action} text-accent-DEFAULT`} onClick={() => choose('viewport')}>
              <RefreshCw size={14} aria-hidden />
              {t('map.tourSearch.refresh')}
            </button>
          ) : (
            <details className="max-w-full">
              <summary className="cursor-pointer p-2 text-accent-DEFAULT">{t('map.tourSearch.adjust')}</summary>
              {handles(selection).map(({ id }) => (
                <button type="button" key={id} className={action} onClick={() => drawing.current?.edit(id)}>
                  {labels.handles[id]}
                </button>
              ))}
            </details>
          )}
          <button type="button" className={action} onClick={() => drawing.current?.fit(results.current?.padding())}>
            <LocateFixed size={15} aria-hidden />
            {t('map.tourSearch.showArea')}
          </button>
        </div>
      )}
    </div>
  )
  const { area } = selection
  return (
    <>
      {filtersOpen && (
        <ModalShell
          onClose={closeFilters}
          ariaLabel={t('map.filters.title')}
          maxWidth="max-w-sm"
          className="w-[95vw] p-0 overflow-hidden"
        >
          <div className="h-[min(70dvh,40rem)]">{filterPanel}</div>
          <div className="flex justify-end border-t border-neutral-200 dark:border-neutral-700 p-2">
            <button
              type="button"
              className="min-h-10 rounded-lg bg-accent-DEFAULT px-4 text-sm font-medium text-white hover:bg-accent-600 cursor-pointer"
              onClick={closeFilters}
            >
              {t('map.compare.done')}
            </button>
          </div>
        </ModalShell>
      )}
      <TourSearchDrawing
        ref={drawing}
        map={map}
        initialSelection={selection}
        labels={labels}
        onCommit={next => {
          setError(null)
          setAreaRevision(n => n + 1)
          commit(next)
        }}
        onInvalid={setError}
        onStatus={setDraft}
      />
      <TourSearchResults
        {...reader}
        ref={results}
        map={map}
        revision={settings.revision}
        area={area.kind === 'circle' ? { center: area.center, radius_m: area.radiusM } : { polygon: area.points }}
        drawing={!!draft}
        areaRevision={areaRevision}
        headerActions={headerActions}
        status={filters.status}
        retryFilters={filters.retry}
        toolbar={toolbar}
      />
    </>
  )
}
