import { useRef, useEffect, type RefObject } from 'react'
import { useTranslation } from 'react-i18next'
import type { IndexRange } from '@/hooks/useRangeBrush'
import { cn } from '@/lib/utils'

interface DualRangeSliderProps {
  /** The last value; the first one is 0. */
  max: number
  range: IndexRange
  /** While dragging, for the preview. Returns the range as it is afterwards, which may stop earlier. */
  onMove: (thumb: 'start' | 'end', to: number) => IndexRange
  /** Once at the end of a drag and for each key, for the map. */
  onCommit?: (range: IndexRange) => void
  metres?: {
    active: 'start' | 'end'
    format: (m: number) => string
    cancelDrag: RefObject<(() => boolean) | null>
  }
}

type Thumb = 'start' | 'end'

function nearestThumb(range: IndexRange, at: number, pressed: Thumb, active?: Thumb) {
  if (active && range[0] === range[1]) return active
  const middle = (range[0] + range[1]) / 2
  if (at === middle) return pressed
  return at < middle ? 'start' : 'end'
}

function keyStep({ key, shiftKey }: React.KeyboardEvent, metres: boolean) {
  const step = (metres ? 10 : 1) * (shiftKey ? 10 : 1)
  if (key === 'ArrowLeft' || (metres && key === 'ArrowDown')) return -step
  if (key === 'ArrowRight' || (metres && key === 'ArrowUp')) return step
  return 0
}

/**
 * Two thumbs on one track, each a `slider` of its own. A pressed thumb captures
 * the pointer, so it also follows outside of its own area.
 */
export function DualRangeSlider({ max, range, onMove, onCommit, metres }: DualRangeSliderProps) {
  const { t } = useTranslation()
  const trackRef = useRef<HTMLDivElement>(null)
  const dragging = useRef(false)
  const cancel = metres?.cancelDrag
  useEffect(
    () => () => {
      if (cancel) cancel.current = null
    },
    [cancel],
  )

  const percent = (value: number) => (value / (max || 1)) * 100
  const valueAt = (clientX: number) => {
    const { left, width } = trackRef.current!.getBoundingClientRect()
    return ((clientX - left) / width) * max
  }

  const onPointerDown = (pressed: 'start' | 'end') => (e: React.PointerEvent<HTMLDivElement>) => {
    e.preventDefault()
    // One finger at a time.
    if (dragging.current) return
    dragging.current = true
    const { currentTarget: el, pointerId } = e
    el.setPointerCapture(pointerId)
    // The areas of close thumbs overlap for a finger. The nearer one is meant.
    const at = valueAt(e.clientX)
    const thumb = nearestThumb(range, at, pressed, metres?.active)
    // Keeps the distance between finger and thumb, so that it does not jump.
    const offset = at - range[thumb === 'start' ? 0 : 1]
    let latest = range
    const follow = (ev: PointerEvent) => {
      if (ev.pointerId !== pointerId) return
      const value = valueAt(ev.clientX) - offset
      latest = onMove(thumb, metres ? value : Math.round(value))
    }
    const detach = () => {
      if (cancel) cancel.current = null
      dragging.current = false
      el.removeEventListener('pointermove', follow)
      el.removeEventListener('lostpointercapture', end)
    }
    if (cancel)
      cancel.current = () => {
        detach()
        onMove(thumb, range[thumb === 'start' ? 0 : 1])
        return true
      }
    // Also comes when the system interrupts the drag.
    const end = (ev: PointerEvent) => {
      if (ev.pointerId !== pointerId) return
      detach()
      onCommit?.(latest)
    }
    el.addEventListener('pointermove', follow)
    el.addEventListener('lostpointercapture', end)
  }

  const onKeyDown = (thumb: 'start' | 'end') => (e: React.KeyboardEvent) => {
    const step = keyStep(e, !!metres)
    if (!step) return
    e.preventDefault()
    const next = onMove(thumb, range[thumb === 'start' ? 0 : 1] + step)
    onCommit?.(next)
  }

  return (
    <div ref={trackRef} className="relative flex-1 h-5 pointer-coarse:h-11 select-none touch-none">
      {/* Track background */}
      <div className="absolute top-1/2 left-0 right-0 -translate-y-1/2 h-1.5 rounded-full bg-neutral-200 dark:bg-neutral-700" />
      {/* Selected fill */}
      <div
        className="absolute top-1/2 -translate-y-1/2 h-1.5 rounded-full bg-accent-DEFAULT"
        style={{ left: `${percent(range[0])}%`, right: `${100 - percent(range[1])}%` }}
      />
      {(['start', 'end'] as const).map(thumb => {
        const value = range[thumb === 'start' ? 0 : 1]
        return (
          <div
            key={thumb}
            role="slider"
            aria-label={
              metres
                ? t(`segmentEditor.course.${thumb}`)
                : thumb === 'start'
                  ? t('segmentEditor.track.startPoint')
                  : t('segmentEditor.track.endPoint')
            }
            aria-valuemin={0}
            aria-valuemax={max}
            aria-valuenow={value}
            aria-valuetext={metres?.format(value)}
            tabIndex={0}
            className={cn(
              'absolute top-1/2 -translate-y-1/2 -translate-x-1/2 size-4 pointer-coarse:size-6 z-10',
              'rounded-full bg-accent-DEFAULT border-2 border-white dark:border-neutral-900',
              'shadow-md cursor-grab active:cursor-grabbing',
              'focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent-DEFAULT focus-visible:ring-offset-1',
              'transition-shadow hover:shadow-lg',
              metres?.active === thumb && 'z-20 ring-2 ring-accent-DEFAULT ring-offset-1',
              // Touch area of 44 pixels around the visible 24, whose border does not count.
              "pointer-coarse:before:absolute pointer-coarse:before:-inset-3 pointer-coarse:before:content-['']",
            )}
            style={{ left: `${percent(value)}%` }}
            onPointerDown={onPointerDown(thumb)}
            onKeyDown={onKeyDown(thumb)}
          />
        )
      })}
    </div>
  )
}
