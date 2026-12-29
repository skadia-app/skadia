import { Maximize, Mountain } from 'lucide-react'
import { type KeyboardEvent, type PointerEvent, useId, useMemo, useRef, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { Spinner } from '@/components/ui/Spinner'
import { formatPercent } from '@/lib/units'
import { useUnitFormatters } from '@/lib/useUnitFormatters'
import { localGrade, terrainStats } from './terrain'
import { orderedSpan, PLOT_HEIGHT, PLOT_WIDTH, terrainPlot } from './terrainPlot'
import type { Sample, Span } from './types'

interface TerrainPanelProps {
  samples: Sample[]
  pending: boolean
  error: boolean
  retry: () => void
  span: Span | null
  onSpan: (span: Span | null) => void
  onHover: (index: number | null) => void
  onFit: () => void
  air: boolean
}

type Boundary = { end: 0 | 1; index: number }
type Gesture = { samples: Sample[]; pointerId: number; index: number; x: number; moved: boolean }
type Interaction = {
  samples: Sample[]
  hadSelection: boolean
  cursor: number | null
  boundary: Boundary | null
  preview: Span | null
}

const buttonClass =
  'inline-flex min-h-8 items-center justify-center gap-1.5 rounded-md border border-neutral-300 px-2.5 py-1 text-xs font-medium text-neutral-700 hover:bg-neutral-100 focus-visible:outline-2 focus-visible:outline-accent-DEFAULT disabled:opacity-50 dark:border-neutral-700 dark:text-neutral-200 dark:hover:bg-neutral-800 pointer-coarse:min-h-11'

function Metric({ label, value }: { label: string; value: string }) {
  return (
    <div className="min-w-0 text-xs tabular-nums">
      <dt className="text-neutral-600 dark:text-neutral-400">{label}</dt>
      <dd className="font-semibold text-neutral-900 dark:text-neutral-100">{value}</dd>
    </div>
  )
}

export function TerrainPanel({ samples, pending, error, retry, span, onSpan, onHover, onFit, air }: TerrainPanelProps) {
  const { t } = useTranslation()
  const units = useUnitFormatters()
  const titleId = useId()
  return (
    <section
      aria-labelledby={titleId}
      className="max-h-[55dvh] min-w-0 shrink-0 overflow-y-auto border-t border-neutral-200 bg-white px-3 py-2 text-sm dark:border-neutral-800 dark:bg-neutral-900 sm:px-4"
    >
      <h2
        id={titleId}
        className="mb-1.5 flex items-center gap-1.5 font-semibold text-neutral-900 dark:text-neutral-100"
      >
        <Mountain className="size-4 text-accent-DEFAULT" aria-hidden="true" />
        {t('routePlanner.profileEditor.sections.elevation')}
      </h2>
      {pending ? (
        <p role="status" className="flex items-center gap-2 py-2 text-neutral-600 dark:text-neutral-400">
          <Spinner /> {t('map.ruler.terrain.loading')}
        </p>
      ) : (
        <>
          {error && (
            <div className="mb-2 flex flex-wrap items-center gap-2">
              <p role="status" className="text-sm text-red-700 dark:text-red-300">
                {t('map.ruler.terrain.loadFailed')}
              </p>
              <button type="button" className={buttonClass} onClick={retry}>
                {t('common.retry')}
              </button>
            </div>
          )}
          {samples.length >= 2 ? (
            <TerrainChart samples={samples} error={error} span={span} onSpan={onSpan} onHover={onHover} onFit={onFit} />
          ) : (
            !error && <p role="status">{t('routePlanner.profileChart.unavailable')}</p>
          )}
        </>
      )}
      <p className="mt-1.5 text-xs leading-snug text-neutral-600 dark:text-neutral-400">
        {air && <span className="block">{t('map.ruler.terrain.airHint')}</span>}
        {t('map.ruler.terrain.modelHint', { resolution: units.formatDistanceCompact(30) })}
      </p>
    </section>
  )
}

function useTerrainInput(
  samples: Sample[],
  span: Span | null,
  plot: ReturnType<typeof terrainPlot>,
  slider: React.RefObject<HTMLInputElement | null>,
  drag: React.RefObject<Gesture | null>,
  onSpan: TerrainPanelProps['onSpan'],
  onHover: TerrainPanelProps['onHover'],
) {
  const last = samples.length - 1
  const selected = span && span[0] !== span[1] && samples[span[0]] && samples[span[1]] ? orderedSpan(...span) : null
  const hadSelection = selected !== null
  const [interaction, setInteraction] = useState<Interaction>({
    samples,
    hadSelection,
    cursor: null,
    boundary: null,
    preview: null,
  })
  if (interaction.samples !== samples) {
    setInteraction({ samples, hadSelection, cursor: null, boundary: null, preview: null })
  } else if (interaction.hadSelection !== hadSelection) {
    setInteraction({ ...interaction, hadSelection, boundary: null })
  }
  const { cursor, boundary, preview } = interaction
  const range = preview ?? selected
  function moveCursor(index: number | null) {
    if (cursor === index) return
    setInteraction(previous => ({ ...previous, cursor: index }))
    onHover(index)
  }

  function commit(first: number, second: number) {
    setInteraction(previous => ({ ...previous, boundary: null, preview: null }))
    onSpan(first === second ? null : orderedSpan(first, second))
  }

  function clearSelection() {
    slider.current?.focus({ preventScroll: true })
    setInteraction(previous => ({ ...previous, boundary: null }))
    onSpan(null)
  }

  function setBoundary(end: 0 | 1) {
    if (cursor === null) return
    const other = selected?.[end === 0 ? 1 : 0] ?? (boundary && boundary.end !== end ? boundary.index : null)
    if (other === null) setInteraction(previous => ({ ...previous, boundary: { end, index: cursor } }))
    else commit(cursor, other)
  }

  function pointAt(event: PointerEvent<HTMLInputElement>) {
    const { left, width } = event.currentTarget.getBoundingClientRect()
    const fraction = Math.max(0, Math.min(1, (event.clientX - left) / (width || 1)))
    return plot.nearest(fraction)
  }

  function currentDrag(event: PointerEvent<HTMLInputElement>) {
    const active = drag.current
    return active?.samples === samples && active.pointerId === event.pointerId ? active : null
  }

  function startDrag(event: PointerEvent<HTMLInputElement>) {
    if (!event.isPrimary || event.button !== 0 || drag.current?.samples === samples) return
    event.preventDefault()
    event.currentTarget.setPointerCapture(event.pointerId)
    const index = pointAt(event)
    drag.current = { samples, pointerId: event.pointerId, index, x: event.clientX, moved: false }
    // Mouse and touch expose the same focused slider to the keyboard and assistive technology.
    event.currentTarget.focus({ preventScroll: true })
    moveCursor(index)
  }

  function movePointer(event: PointerEvent<HTMLInputElement>) {
    if (!event.isPrimary) return
    const active = currentDrag(event)
    if (!active && event.pointerType === 'touch') return
    const index = pointAt(event)
    moveCursor(index)
    if (active && (active.moved || Math.abs(event.clientX - active.x) >= 4)) {
      active.moved = true
      const next = orderedSpan(active.index, index)
      if (preview?.[0] !== next[0] || preview[1] !== next[1]) {
        setInteraction(previous => ({ ...previous, preview: next }))
      }
    }
  }

  function finishDrag(event: PointerEvent<HTMLInputElement>) {
    const active = currentDrag(event)
    if (!active) return
    drag.current = null
    const index = pointAt(event)
    moveCursor(index)
    if (active.moved || Math.abs(event.clientX - active.x) >= 4) commit(active.index, index)
  }

  function cancelDrag(event: PointerEvent<HTMLInputElement>) {
    if (!currentDrag(event)) return
    drag.current = null
    setInteraction(previous => ({ ...previous, preview: null }))
    moveCursor(null)
  }

  function moveByKey(event: KeyboardEvent<HTMLInputElement>) {
    const index = cursor ?? 0
    let target: number
    switch (event.key) {
      case 'ArrowLeft':
      case 'ArrowDown':
        target = index - 1
        break
      case 'ArrowRight':
      case 'ArrowUp':
        target = index + 1
        break
      case 'Home':
        target = 0
        break
      case 'End':
        target = last
        break
      default:
        return
    }
    event.preventDefault()
    event.stopPropagation()
    moveCursor(Math.max(0, Math.min(last, target)))
  }

  return {
    last,
    selected,
    cursor,
    boundary,
    range,
    moveCursor,
    setBoundary,
    clearSelection,
    startDrag,
    movePointer,
    finishDrag,
    cancelDrag,
    moveByKey,
  }
}

function TerrainChart({
  samples,
  error,
  span,
  onSpan,
  onHover,
  onFit,
}: Pick<TerrainPanelProps, 'samples' | 'error' | 'span' | 'onSpan' | 'onHover' | 'onFit'>) {
  const { t } = useTranslation()
  const { formatDistanceCompact, formatElevation, options } = useUnitFormatters()
  const hintId = useId()
  const areaId = useId()
  const drag = useRef<Gesture | null>(null)
  const slider = useRef<HTMLInputElement>(null)
  const plot = useMemo(() => terrainPlot(samples), [samples])
  const input = useTerrainInput(samples, span, plot, slider, drag, onSpan, onHover)
  const {
    last,
    selected,
    cursor,
    boundary,
    range,
    moveCursor,
    startDrag,
    movePointer,
    finishDrag,
    cancelDrag,
    moveByKey,
  } = input
  const [rangeStart, rangeEnd] = selected ?? [0, last]
  const start = samples[rangeStart]
  const end = samples[rangeEnd]
  const stats = useMemo(
    () => terrainStats(samples, rangeStart === 0 && rangeEnd === last ? null : [rangeStart, rangeEnd]),
    [samples, rangeStart, rangeEnd, last],
  )
  const unknown = t('common.unknown')
  const elevation = (value: number | null) => (value === null ? unknown : formatElevation(value))
  const grade = (value: number | null) =>
    value === null ? unknown : `${value > 0 ? '+' : ''}${formatPercent(value, options)}`
  const delta = stats.delta !== null && stats.delta > 0 ? `+${formatElevation(stats.delta)}` : elevation(stats.delta)
  const probe = samples[cursor ?? 0]
  const probeDistance = formatDistanceCompact(probe.distance, 2)
  const probeHeight = elevation(probe.height)
  const probeGrade = grade(localGrade(samples, cursor ?? 0))
  const xPercent = (index: number) => (plot.x(samples[index].distance) / PLOT_WIDTH) * 100

  return (
    <div
      onPointerLeave={event => {
        if (event.pointerType !== 'touch' && drag.current?.samples !== samples) moveCursor(null)
      }}
      onBlur={event => {
        if (!event.currentTarget.contains(event.relatedTarget) && drag.current?.samples !== samples) moveCursor(null)
      }}
    >
      {!error && plot.missing && (
        <p className="mb-1 text-xs text-neutral-600 dark:text-neutral-400" role="status">
          {plot.ticks.length ? t('map.ruler.terrain.gaps') : t('map.ruler.terrain.noCoverage')}
        </p>
      )}
      <dl className="mb-2 grid grid-cols-3 gap-x-3 gap-y-1 rounded-lg bg-neutral-50 px-2.5 py-1.5 sm:grid-cols-5 dark:bg-neutral-800/60">
        <Metric
          label={t('routePlanner.panel.distance')}
          value={formatDistanceCompact(end.distance - start.distance, 2)}
        />
        <Metric label={t('map.ruler.terrain.difference')} value={delta} />
        <Metric label={t('routePlanner.panel.ascent')} value={elevation(stats.gain)} />
        <Metric label={t('routePlanner.panel.descent')} value={elevation(stats.loss)} />
        <Metric label={t('map.ruler.terrain.meanGrade')} value={grade(stats.grade)} />
      </dl>
      <div className="flex items-start gap-2" dir="ltr">
        {plot.ticks.length > 0 && (
          <div
            aria-hidden="true"
            className="flex h-24 shrink-0 flex-col justify-between text-right text-[11px] tabular-nums text-neutral-600 dark:text-neutral-400"
          >
            {plot.ticks.map(tick => (
              <span key={tick} className="first:-translate-y-1/2 last:translate-y-1/2">
                {formatElevation(tick)}
              </span>
            ))}
          </div>
        )}
        <div className="min-w-0 flex-1 px-1">
          <div className="relative h-24 rounded-sm border-y border-neutral-200 bg-neutral-50/50 focus-within:outline-2 focus-within:outline-offset-2 focus-within:outline-accent-DEFAULT dark:border-neutral-700 dark:bg-neutral-800/40">
            <div className="pointer-events-none absolute inset-x-0 top-1/2 border-t border-dashed border-neutral-300 dark:border-neutral-700" />
            {range && (
              <div
                aria-hidden="true"
                className="pointer-events-none absolute inset-y-0 border-x border-accent-DEFAULT bg-accent-DEFAULT/15"
                style={{ left: `${xPercent(range[0])}%`, right: `${100 - xPercent(range[1])}%` }}
              />
            )}
            {boundary && !range && (
              <span
                aria-hidden="true"
                className="pointer-events-none absolute inset-y-0 border-l-2 border-dashed border-accent-DEFAULT"
                style={{ left: `${xPercent(boundary.index)}%` }}
              />
            )}
            <svg
              aria-hidden="true"
              className="pointer-events-none absolute inset-0 size-full text-accent-DEFAULT"
              viewBox={`0 0 ${PLOT_WIDTH} ${PLOT_HEIGHT}`}
              preserveAspectRatio="none"
            >
              <defs>
                <linearGradient id={areaId} x1="0" x2="0" y1="0" y2="1" gradientUnits="objectBoundingBox">
                  <stop stopColor="currentColor" stopOpacity="0.24" />
                  <stop offset="1" stopColor="currentColor" stopOpacity="0.04" />
                </linearGradient>
              </defs>
              <path d={plot.area} fill={`url(#${areaId})`} />
              <path
                d={plot.line}
                fill="none"
                stroke="currentColor"
                strokeWidth="1.75"
                strokeLinecap="round"
                strokeLinejoin="round"
                vectorEffect="non-scaling-stroke"
              />
            </svg>
            {cursor !== null && (
              <div
                aria-hidden="true"
                className="pointer-events-none absolute inset-y-0 w-0 border-l border-neutral-600 dark:border-neutral-300"
                style={{ left: `${xPercent(cursor)}%` }}
              >
                {probe.height !== null && (
                  <div
                    className="absolute -left-px size-2 -translate-x-1/2 -translate-y-1/2 rounded-full bg-accent-DEFAULT ring-2 ring-white dark:ring-neutral-900"
                    style={{ top: `${(plot.y(probe.height) / PLOT_HEIGHT) * 100}%` }}
                  />
                )}
              </div>
            )}
            <input
              ref={slider}
              type="range"
              min={0}
              max={last}
              step={1}
              value={cursor ?? 0}
              aria-label={t('map.ruler.terrain.cursor')}
              aria-describedby={hintId}
              aria-valuetext={t('map.ruler.terrain.cursorValue', {
                distance: probeDistance,
                elevation: probeHeight,
                grade: probeGrade,
              })}
              className="absolute inset-0 size-full touch-none cursor-crosshair opacity-0"
              onChange={event => moveCursor(event.currentTarget.valueAsNumber)}
              onFocus={() => {
                if (drag.current?.samples !== samples && cursor === null) moveCursor(0)
              }}
              onKeyDown={moveByKey}
              onPointerDown={startDrag}
              onPointerMove={movePointer}
              onPointerUp={finishDrag}
              onPointerCancel={cancelDrag}
              onLostPointerCapture={cancelDrag}
            />
          </div>
          <div
            aria-hidden="true"
            className="flex justify-between pt-0.5 text-[11px] tabular-nums text-neutral-600 dark:text-neutral-400"
          >
            <span>{formatDistanceCompact(0)}</span>
            <span>{formatDistanceCompact(plot.distance, 2)}</span>
          </div>
        </div>
      </div>
      <TerrainReadout
        input={input}
        samples={samples}
        values={{ probeDistance, probeHeight, probeGrade }}
        onFit={onFit}
      />
      <p id={hintId} className="mt-1 text-xs text-neutral-600 dark:text-neutral-400">
        {t('map.ruler.terrain.controlsHint')}
      </p>
    </div>
  )
}

function TerrainReadout({
  input,
  samples,
  values,
  onFit,
}: {
  input: ReturnType<typeof useTerrainInput>
  samples: Sample[]
  values: { probeDistance: string; probeHeight: string; probeGrade: string }
  onFit: () => void
}) {
  const { t } = useTranslation()
  const { formatDistanceCompact } = useUnitFormatters()
  const { cursor, selected, boundary, setBoundary, clearSelection } = input
  const { probeDistance, probeHeight, probeGrade } = values
  const boundaryDistance = boundary ? formatDistanceCompact(samples[boundary.index].distance, 2) : null
  return (
    <>
      <div className="flex flex-wrap items-center justify-between gap-x-4 gap-y-1">
        <dl className="flex flex-wrap gap-x-3 gap-y-1">
          <Metric label={t('map.ruler.terrain.distanceFromStart')} value={cursor === null ? '—' : probeDistance} />
          <Metric
            label={t('routePlanner.profileChart.tooltip.elevation')}
            value={cursor === null ? '—' : probeHeight}
          />
          <Metric label={t('routePlanner.profileChart.tooltip.grade')} value={cursor === null ? '—' : probeGrade} />
        </dl>
        <div className="flex flex-wrap gap-1.5">
          <button type="button" className={buttonClass} disabled={cursor === null} onClick={() => setBoundary(0)}>
            {t('map.ruler.terrain.setStart')}
          </button>
          <button type="button" className={buttonClass} disabled={cursor === null} onClick={() => setBoundary(1)}>
            {t('map.ruler.terrain.setEnd')}
          </button>
          {(selected || boundary) && (
            <button type="button" className={buttonClass} onClick={clearSelection}>
              {t('map.ruler.terrain.wholeMeasurement')}
            </button>
          )}
          {selected && (
            <button type="button" className={buttonClass} onClick={onFit}>
              <Maximize className="size-3.5 shrink-0" aria-hidden="true" /> {t('map.ruler.terrain.fitSelection')}
            </button>
          )}
        </div>
      </div>
      <p role="status" className="text-xs tabular-nums text-neutral-700 dark:text-neutral-300">
        {selected
          ? t('map.ruler.terrain.selectedRange', {
              start: formatDistanceCompact(samples[selected[0]].distance, 2),
              end: formatDistanceCompact(samples[selected[1]].distance, 2),
            })
          : boundary?.end === 0
            ? t('map.ruler.terrain.startAt', { distance: boundaryDistance })
            : boundary && t('map.ruler.terrain.endAt', { distance: boundaryDistance })}
      </p>
    </>
  )
}
