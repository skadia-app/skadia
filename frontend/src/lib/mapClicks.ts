/** Clicks and taps on a map that place or choose something. */
import { useEffect, type RefObject } from 'react'
import type * as maplibregl from '@/lib/maplibre'

/** Compatibility mouse events after a touch arrive within this time. */
const AFTER_TOUCH_MS = 1000

/** Two taps within this time and distance are a double tap. */
export const DOUBLE_TAP_MS = 300
const DOUBLE_TAP_PX = 25

/** Two presses of the mouse within this time and distance are a double click, unless the browser says otherwise. */
const DOUBLE_CLICK_MS = 500
const DOUBLE_CLICK_PX = 5

export interface MapClicks {
  /** Whether a mouse event only stands for a touch. */
  isFromTouch: (event: maplibregl.MapMouseEvent) => boolean
  /** What was clicked or dragged so far does not count: the next click is the first one, whatever the browser counts. */
  startOver: () => void
  detach: () => void
}

/** Reports clicks and taps, but not the second one of a double click or double tap. */
export function attachClicks(
  map: maplibregl.Map,
  onClick: (event: maplibregl.MapMouseEvent, touch: boolean) => void,
  onDoubleClick?: (event: maplibregl.MapMouseEvent, touch: boolean) => void,
): MapClicks {
  let lastTouch = -Infinity
  let lastTap: { time: number; point: maplibregl.Point } | null = null
  // The browser counts presses that follow each other quickly at one place, also those that become a drag.
  let press: { count: number; time: number; point: maplibregl.Point } | null = null
  // From its count to ours, which starts over earlier.
  let offset = 0

  const onMouseDown = (e: maplibregl.MapMouseEvent) => {
    const { detail, timeStamp: time } = e.originalEvent
    // Some browsers count only to three. A new count there may still go on with ours.
    const goesOn =
      press !== null && offset < 0 && time - press.time < DOUBLE_CLICK_MS && e.point.dist(press.point) < DOUBLE_CLICK_PX
    if (detail <= 1) offset = goesOn ? press!.count + offset : 0
    press = { count: detail, time, point: e.point }
  }

  const onTouchEnd = (e: maplibregl.MapTouchEvent) => {
    lastTouch = e.originalEvent.timeStamp
  }
  const isFromTouch = (e: maplibregl.MapMouseEvent) => e.originalEvent.timeStamp - lastTouch < AFTER_TOUCH_MS

  const handleClick = (e: maplibregl.MapMouseEvent) => {
    const { detail, timeStamp: time } = e.originalEvent
    const count = detail + offset
    const touch = isFromTouch(e)
    // Not every browser counts taps like clicks, so for them time and distance decide as well.
    const repeated =
      count > 1 ||
      (touch && lastTap !== null && time - lastTap.time < DOUBLE_TAP_MS && e.point.dist(lastTap.point) < DOUBLE_TAP_PX)
    // The next tap after a double tap is a new one.
    lastTap = touch && !repeated ? { time, point: e.point } : null
    if (!repeated) onClick(e, touch)
    else if (touch || count === 2) onDoubleClick?.(e, touch)
  }

  map.on('mousedown', onMouseDown)
  map.on('touchend', onTouchEnd)
  map.on('click', handleClick)
  return {
    isFromTouch,
    startOver: () => {
      offset = -(press?.count ?? 0)
      lastTap = null
    },
    detach: () => {
      map.off('mousedown', onMouseDown)
      map.off('touchend', onTouchEnd)
      map.off('click', handleClick)
    },
  }
}

/** Keeps the map from zooming with a double tap while taps place something. */
export function useNoDoubleTapZoom(mapRef: RefObject<maplibregl.Map | null>, active: boolean) {
  useEffect(() => {
    const map = mapRef.current
    if (!active || !map) return
    // The map zooms before any event of the second tap could be stopped.
    map.doubleClickZoom.disable()
    return () => map.doubleClickZoom.enable()
  }, [mapRef, active])
}
