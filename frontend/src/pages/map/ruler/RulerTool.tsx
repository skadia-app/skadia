import { useMemo, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { Ruler } from 'lucide-react'
import type { Map as MapLibreMap } from '@/lib/maplibre'
import { useUnitFormatters } from '@/lib/useUnitFormatters'
import type { useRoutePlanner } from '@/hooks/useRoutePlanner'
import { RulerMap } from './RulerMap'
import { RulerActions, RulerControls } from './RulerControls'
import { TerrainPanel } from './TerrainPanel'
import { useWayChoices } from './WayPicker'
import { direction, previewOf, selectedLeg } from './editing'
import { formatArea, legRange, pointerTotal, rangeBounds, rangePath, shownTotal, totals } from './readings'
import type { Leg, Point, Sample, Selection, Span } from './types'
import type { RulerEditor } from './useRulerEditor'
import { useRulerLegs } from './useRulerLegs'
import { useTerrain } from './useTerrain'

interface Props {
  editor: RulerEditor
  planner: ReturnType<typeof useRoutePlanner>
  plannerActive: boolean
  map: MapLibreMap | null
  styleVersion: number
}

const compass = ['n', 'ne', 'e', 'se', 's', 'sw', 'w', 'nw'] as const
const noPaths: Point[][] = []
type RangeSelection = { samples: Sample[]; selection: Selection | null; span: Span | null }

export function RulerTool(props: Props) {
  const { value } = props.editor
  const { closed } = value
  const choices = useWayChoices(props.planner, props.plannerActive, value.profile)
  const { legs, retry } = useRulerLegs(value, choices.available, choices.pickerProps.pending)
  const summary = useMemo(() => totals(legs, closed), [legs, closed])
  return (
    <RulerView
      editor={props.editor}
      map={props.map}
      styleVersion={props.styleVersion}
      choices={choices}
      legs={legs}
      retry={retry}
      summary={summary}
    />
  )
}

type RouteData = ReturnType<typeof useRulerLegs> & {
  choices: ReturnType<typeof useWayChoices>
  summary: ReturnType<typeof totals>
}
type Preview = ReturnType<typeof previewOf> | null

function RulerView({
  editor,
  map,
  styleVersion,
  choices,
  legs,
  retry,
  summary,
}: Pick<Props, 'editor' | 'map' | 'styleVersion'> & RouteData) {
  const { t } = useTranslation()
  const { formatDistanceCompact } = useUnitFormatters()
  const { value, selection, placement, active } = editor
  const { points, mode } = value
  const showProfile = active && value.elevation && summary.complete
  const terrain = useTerrain(legs, showProfile)
  const { samples } = terrain
  const [range, setRange] = useState<RangeSelection | null>(null)
  const [cursor, setCursor] = useState<{ samples: Sample[]; index: number } | null>(null)
  // Drop references to the previous terrain samples once their geometry changes.
  if (range && (range.samples !== samples || range.selection !== selection)) setRange(null)
  if (cursor && cursor.samples !== samples) setCursor(null)
  const [target, setTarget] = useState<Point | null>(null)
  const [pointer, setPointer] = useState<{ x: number; y: number } | null>(null)
  const [crosshair, setCrosshair] = useState(() => window.matchMedia?.('(pointer: coarse)').matches ?? false)
  const preview = useMemo(
    () => (placement && target ? previewOf(value, placement, target) : null),
    [value, placement, target],
  )
  const span = useMemo(() => {
    if (range?.samples === samples && range.selection === selection) return range.span
    return selection?.kind === 'leg' ? legRange(legs, samples, selection.index) : null
  }, [range, selection, samples, legs])
  const highlight = useMemo(() => rangePath(legs, samples, span), [legs, samples, span])
  const hover = cursor?.samples === samples ? (samples[cursor.index]?.point ?? null) : null
  const pointerLength = pointerTotal(value, summary.length, preview)
  return (
    <>
      <RulerMap
        map={map}
        styleVersion={styleVersion}
        active={active}
        points={points}
        legs={legs}
        ring={summary.region?.ring ?? null}
        selection={selection}
        placement={placement}
        preview={preview?.paths ?? noPaths}
        highlight={highlight}
        hover={hover}
        crosshair={crosshair}
        readout={pointerLength === null ? null : formatDistanceCompact(pointerLength, 2)}
        onCrosshair={setCrosshair}
        pointer={pointer}
        onPointer={setPointer}
        onTarget={point => {
          editor.targetChanged(point)
          setTarget(point)
        }}
        onPlace={editor.place}
        onSelect={editor.select}
        cancelGesture={editor.cancelGesture}
        onDragStart={editor.dragStart}
        onDragEnd={editor.dragEnd}
      />
      <section
        aria-label={t('map.ruler.title')}
        className="shrink-0 overflow-y-auto overscroll-contain max-h-[50%] border-t border-neutral-200 dark:border-neutral-700 bg-white dark:bg-neutral-900 text-neutral-800 dark:text-neutral-100 text-xs"
      >
        <RulerReadout editor={editor} legs={legs} choices={choices} summary={summary} retry={retry} preview={preview} />
        {active && (
          <div className="flex flex-wrap gap-x-4 gap-y-1.5 items-center px-3 pb-2">
            <RulerHints editor={editor} legs={legs} preview={preview} crosshair={crosshair} />
            <RulerControls editor={editor} legs={legs} choices={choices} target={target} crosshair={crosshair} />
          </div>
        )}
        {showProfile && (
          <TerrainPanel
            {...terrain}
            span={span}
            air={mode === 'air'}
            onSpan={next => setRange({ samples, selection, span: next })}
            onHover={i => setCursor(i === null ? null : { samples, index: i })}
            onFit={() => {
              if (map && highlight.length > 1)
                map.fitBounds(rangeBounds(highlight, map.getCenter().lng), { padding: 32, maxZoom: 17 })
            }}
          />
        )}
      </section>
    </>
  )
}

function AreaValue({ region }: { region: ReturnType<typeof totals>['region'] }) {
  const { t } = useTranslation()
  const { options } = useUnitFormatters()
  if (!region) return null
  if (region.reason) return <span>{t('map.ruler.noArea.' + region.reason)}</span>
  return (
    <span>
      {t('map.ruler.area')} <strong>{formatArea(region.area, options)}</strong>
    </span>
  )
}

function RouteStatus({
  summary,
  active,
  available,
  retry,
}: Pick<RouteData, 'summary' | 'retry'> & { active: boolean; available: boolean }) {
  const { t } = useTranslation()
  return (
    <>
      {summary.pending && <span>{t('map.ruler.computing')}</span>}
      {summary.error && (
        <span>
          {t(
            summary.error === 'outside'
              ? 'map.ruler.problem.outside'
              : !available
                ? 'map.ruler.unavailable'
                : 'map.ruler.gap',
          )}
        </span>
      )}
      {active && summary.error && available && (
        <button type="button" className="underline cursor-pointer" onClick={retry}>
          {t('common.retry')}
        </button>
      )}
    </>
  )
}

function Direction({ angle, air }: { angle: number | null; air: boolean }) {
  const { t } = useTranslation()
  if (angle === null) return null
  return (
    <span>
      {t(air ? 'map.ruler.bearing' : 'map.ruler.directBearing')}{' '}
      <strong>
        {String(angle).padStart(3, '0')}° · {t('map.ruler.directions.' + compass[Math.floor((angle + 22.5) / 45) % 8])}
      </strong>
    </span>
  )
}

function confirmedLength(leg: Leg | undefined) {
  return leg && !leg.pending && !leg.error ? leg.length : null
}

function RulerReadout({
  editor,
  legs,
  choices,
  summary,
  retry,
  preview,
}: RouteData & { editor: RulerEditor; preview: Preview }) {
  const { t } = useTranslation()
  const { formatDistanceCompact } = useUnitFormatters()
  const { active, value, selection } = editor
  const { closed, mode } = value
  const index = selectedLeg(value, selection)
  const current = legs[index]
  const confirmed = confirmedLength(current)
  const provisional = preview?.reading
  const air = mode === 'air'
  const length = provisional?.length ?? confirmed
  const angle = provisional?.bearing ?? direction(value, index)
  const displayed = shownTotal(value, summary.length, provisional)
  const distance = (m: number | null) => formatDistanceCompact(m, 2)
  const legText = provisional && !air ? t('map.ruler.direct') : t('map.ruler.length')
  const totalText = t(displayed.closed ? 'map.ruler.perimeter' : 'map.ruler.total')
  return (
    <>
      <div className="[@media(height>=30rem)]:sticky top-0 z-[1] flex items-center justify-between gap-2 px-3 py-1 bg-white dark:bg-neutral-900">
        <div className="flex items-center flex-wrap gap-x-4 gap-y-1 tabular-nums">
          <h2 className="inline-flex items-center gap-1 font-semibold">
            <Ruler aria-hidden="true" className="size-4 text-accent-DEFAULT" />
            {t('map.ruler.title')}
          </h2>
          {provisional && <span className="font-medium text-accent-DEFAULT">{t('map.ruler.preview')}</span>}
          {displayed.length !== null && (
            <span>
              {totalText} <strong className="text-sm">{distance(displayed.length)}</strong>
            </span>
          )}
          {active && length !== null && (
            <span>
              {legText} <strong>{distance(length)}</strong>
            </span>
          )}
          {active && <Direction angle={angle} air={air} />}
          {closed && summary.complete && !provisional && <AreaValue region={summary.region} />}
          <RouteStatus summary={summary} active={active} retry={retry} available={choices.available} />
          {editor.volatile && value.points.length > 0 && <span role="alert">{t('map.ruler.storage')}</span>}
        </div>
        <RulerActions editor={editor} />
      </div>
      <ConfirmedStatus editor={editor} total={summary.length} length={confirmed} />
    </>
  )
}

function RulerHints({
  editor,
  legs,
  preview,
  crosshair,
}: {
  editor: RulerEditor
  legs: Leg[]
  preview: Preview
  crosshair: boolean
}) {
  const { t } = useTranslation()
  const {
    placement,
    value: { points },
  } = editor
  // The crosshair stays at the last confirmed point until the map moves.
  const problem = editor.problem ?? (preview?.problem === 'duplicate' ? null : preview?.problem)
  const hint =
    placement?.kind === 'move'
      ? t('map.ruler.moveHint')
      : placement?.kind === 'insert'
        ? t('map.ruler.insertHint')
        : points.length
          ? t('map.ruler.next')
          : t('map.ruler.first')
  return (
    <>
      {placement && (
        <span>
          {hint} {crosshair && t('map.ruler.aim')}
        </span>
      )}
      {problem && <span className="text-amber-800 dark:text-amber-300">{t('map.ruler.problem.' + problem)}</span>}
      {legs.some(leg => leg.approaches.length > 0) && <span>{t('map.ruler.approach')}</span>}
    </>
  )
}

function ConfirmedStatus({
  editor,
  total,
  length,
}: {
  editor: RulerEditor
  total: number | null
  length: number | null
}) {
  const { t } = useTranslation()
  const { formatDistanceCompact } = useUnitFormatters()
  const {
    value: { closed },
    selection,
  } = editor
  return (
    <span className="sr-only" role="status">
      {selection && t(selection.kind === 'leg' ? 'map.ruler.leg' : 'map.ruler.point', { n: selection.index + 1 })}{' '}
      {t(closed ? 'map.ruler.perimeter' : 'map.ruler.total')} {formatDistanceCompact(total, 2)} {t('map.ruler.length')}{' '}
      {formatDistanceCompact(length, 2)}
    </span>
  )
}
