import { useEffectEvent, useLayoutEffect, useRef, useState, type MouseEvent, type Ref } from 'react'
import { useTranslation } from 'react-i18next'
import {
  ArrowDown,
  ArrowUp,
  Check,
  ChevronDown,
  Eraser,
  MapPinPlus,
  Move,
  Radius,
  Trash2,
  type LucideIcon,
} from 'lucide-react'
import type { Map as MapLibreMap } from '@/lib/maplibre'
import { isKeyboardActivation } from '../activation'
import { attachPassages, type PassageActions, type PassageFrame } from './passageDrawing'
import { label, maxControls, minRadius, maxRadius, type PassageControl } from './controls'
import { PassageOverlay } from './PassageOverlay'

export type { PassageControl } from './controls'

interface Props {
  map: MapLibreMap
  initialControls: PassageControl[]
  onCommit: (controls: PassageControl[]) => void
  onDraftChange: (editing: boolean) => void
}

const action =
  'inline-flex min-h-8 pointer-coarse:min-h-11 cursor-pointer items-center justify-center gap-1 rounded-lg px-1 hover:bg-neutral-100 dark:hover:bg-neutral-800 focus-visible:ring-2 focus-visible:ring-inset focus-visible:ring-accent-DEFAULT disabled:opacity-40 disabled:cursor-not-allowed'

function Tool({
  ref,
  icon: Icon,
  name,
  disabled,
  run,
}: {
  ref?: Ref<HTMLButtonElement>
  icon: LucideIcon
  name: string
  disabled?: boolean
  run: (event: MouseEvent<HTMLButtonElement>) => void
}) {
  return (
    <button
      ref={ref}
      type="button"
      className={`${action} min-w-8 pointer-coarse:min-w-10`}
      aria-label={name}
      title={name}
      onClick={run}
      disabled={disabled}
    >
      <Icon size={16} aria-hidden />
    </button>
  )
}

function PointList({ frame, actions }: { frame: PassageFrame; actions: PassageActions }) {
  const { t } = useTranslation()
  const { points, overlaps, radius, error } = frame
  const last = points.length - 1
  const canMoveTo = (index: number) => !radius && index > 0 && index < last
  const removeButtons = useRef<(HTMLButtonElement | null)[]>([])
  const finishRadius = useRef<HTMLInputElement>(null)
  const pendingFocus = useRef<HTMLButtonElement | HTMLInputElement | null>(null)
  useLayoutEffect(() => {
    const button = pendingFocus.current
    pendingFocus.current = null
    if (!button) return
    // At either end the move button becomes disabled. Keep focus in
    // the same row without turning another Enter into the reverse move.
    const target = button.disabled ? button.closest('li')?.querySelector('input') : button
    target?.focus()
  }, [points])
  function changeVia(event: MouseEvent<HTMLButtonElement>, index: number, delta: -1 | 0 | 1) {
    if (isKeyboardActivation(event)) {
      const buttons = removeButtons.current
      pendingFocus.current = delta
        ? event.currentTarget
        : (buttons[index + 1] ?? buttons[index - 1] ?? finishRadius.current)
    }
    actions.changeVia(index, delta)
  }
  return (
    <ol className="max-h-36 overflow-y-auto overscroll-contain">
      {points.map(({ area, rowId }, i) => {
        const point = label(i, points.length)
        const active = radius?.index === i
        const invalid = overlaps.has(i) || (active && !!error)
        return (
          <li
            key={rowId}
            className={`flex flex-wrap items-center gap-0.5 tabular-nums ${invalid ? 'text-red-700 dark:text-red-300' : ''}`}
          >
            <strong className={`w-5 text-center ${invalid ? 'underline decoration-2' : ''}`}>{point}</strong>
            <label className="inline-flex items-center gap-1">
              <input
                ref={i === last ? finishRadius : undefined}
                type="number"
                inputMode="decimal"
                step="any"
                min={minRadius}
                max={maxRadius}
                value={active ? radius.value : area.radiusM}
                disabled={!!radius && !active}
                aria-label={t('map.tourSearch.controls.radius', { point })}
                aria-invalid={invalid}
                className="min-h-7 w-16 rounded border border-neutral-300 px-1 pointer-coarse:min-h-10 pointer-coarse:text-base dark:border-neutral-600 aria-invalid:border-red-600"
                onChange={e => actions.setRadius(i, e.target.value)}
                onKeyDown={e => {
                  if (e.repeat) return
                  if (e.key === 'Escape' && frame.editing) {
                    e.preventDefault()
                    actions.cancel()
                  }
                  if (active && e.key === 'Enter') {
                    e.preventDefault()
                    actions.applyRadius()
                  }
                }}
              />
              {t('map.tourSearch.controls.meters')}
            </label>
            {active ? (
              <Tool
                icon={Check}
                name={t('map.tourSearch.controls.apply')}
                disabled={!!error}
                run={actions.applyRadius}
              />
            ) : (
              <>
                <Tool
                  icon={Move}
                  name={t('map.tourSearch.controls.move', { point })}
                  disabled={!!radius}
                  run={() => actions.start(i, 'center')}
                />
                <Tool
                  icon={Radius}
                  name={t('map.tourSearch.controls.resize', { point })}
                  disabled={!!radius}
                  run={() => actions.start(i, 'radius')}
                />
                {i > 0 && i < last && (
                  <>
                    <Tool
                      icon={ArrowUp}
                      name={t('map.tourSearch.controls.up', { point })}
                      disabled={!canMoveTo(i - 1)}
                      run={e => changeVia(e, i, -1)}
                    />
                    <Tool
                      icon={ArrowDown}
                      name={t('map.tourSearch.controls.down', { point })}
                      disabled={!canMoveTo(i + 1)}
                      run={e => changeVia(e, i, 1)}
                    />
                    <Tool
                      ref={button => {
                        removeButtons.current[i] = button
                      }}
                      icon={Trash2}
                      name={t('map.tourSearch.controls.remove', { point })}
                      disabled={!!radius}
                      run={e => changeVia(e, i, 0)}
                    />
                  </>
                )}
              </>
            )}
          </li>
        )
      })}
    </ol>
  )
}

function Toolbar({ frame, actions }: { frame: PassageFrame; actions: PassageActions }) {
  const { t } = useTranslation()
  const [expanded, setExpanded] = useState(false)
  const { points, overlaps, error, target, editing } = frame
  const count = points.length
  const conflict = overlaps.size > 0
  const visible = expanded || conflict || !!frame.radius
  const point = target && label(target.index, count + Number(target.handle === 'insert'))
  return (
    <div className="text-xs font-medium">
      {error && (
        <p role="alert" className="text-red-700 dark:text-red-300">
          {error === 'range'
            ? t('map.tourSearch.controls.range', { min: minRadius, max: maxRadius })
            : t('map.tourSearch.controls.outside')}
        </p>
      )}
      {conflict && (
        <p role="alert" className="text-red-700 dark:text-red-300">
          {t('map.tourSearch.controls.overlap', { points: Array.from(overlaps, i => label(i, count)).join(', ') })}
        </p>
      )}
      {target && (
        <p role="status" className="font-normal">
          {target.handle === 'radius'
            ? t('map.tourSearch.controls.resize', { point })
            : t('map.tourSearch.controls.place', { point })}{' '}
          {t('map.tourSearch.keyboard')}
        </p>
      )}
      <div className="flex flex-wrap items-center justify-between gap-1">
        {target ? (
          <button type="button" className={`${action} text-accent-DEFAULT`} onClick={actions.confirmCenter}>
            {t('map.tourSearch.confirm')}
          </button>
        ) : (
          <>
            <button
              type="button"
              className={action}
              aria-expanded={visible}
              disabled={conflict || !!frame.radius}
              onClick={() => setExpanded(!expanded)}
            >
              <ChevronDown size={14} aria-hidden className={visible ? 'rotate-180' : ''} />
              {t('map.tourSearch.controls.points', { number: count, max: maxControls })}
            </button>
            {!editing && (
              <>
                <button
                  type="button"
                  className={`${action} text-accent-DEFAULT`}
                  disabled={count >= maxControls}
                  onClick={() => actions.start(count - 1, 'insert')}
                >
                  <MapPinPlus size={15} aria-hidden />
                  {t('map.tourSearch.controls.add')}
                </button>
                <Tool icon={Eraser} name={t('map.tourSearch.controls.clear')} run={actions.clear} />
              </>
            )}
          </>
        )}
        {editing && (
          <button type="button" className={action} onClick={actions.cancel}>
            {t('common.cancel')}
          </button>
        )}
      </div>
      {!target && visible && <PointList frame={frame} actions={actions} />}
    </div>
  )
}

// Keep the editor mounted while results or filters change. Switching tools
// remounts it with only the last confirmed controls.
export function PassageEditor({ map, initialControls, onCommit, onDraftChange }: Props) {
  const saved = useRef(initialControls)
  const [frame, setFrame] = useState<PassageFrame | null>(null)
  const [actions, setActions] = useState<PassageActions | null>(null)
  const commit = useEffectEvent((next: PassageControl[]) => {
    saved.current = next
    onCommit(next)
  })
  const report = useEffectEvent(onDraftChange)
  useLayoutEffect(() => {
    let editing: boolean | undefined
    const input = attachPassages(
      map,
      saved.current,
      next => {
        if (next.editing !== editing) report(next.editing)
        editing = next.editing
        setFrame(next)
      },
      commit,
    )
    setActions(input)
    return () => {
      input.detach()
      if (editing) report(false)
    }
  }, [map])
  if (!frame || !actions) return null
  return (
    <>
      <PassageOverlay container={map.getCanvasContainer()} frame={frame} />
      <Toolbar frame={frame} actions={actions} />
    </>
  )
}
