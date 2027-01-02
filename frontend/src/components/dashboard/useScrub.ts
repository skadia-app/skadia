import { useState, type FocusEvent, type KeyboardEvent, type PointerEvent } from 'react'

/** The point closest to a position; the points are in the order of their position. */
export function pointAt<T>(points: readonly T[], position: (point: T) => number, wanted: number): T | undefined {
  let low = 0
  let high = points.length - 1
  while (low < high) {
    const middle = (low + high) >> 1
    if (position(points[middle]) < wanted) low = middle + 1
    else high = middle
  }
  const before = points[low - 1]
  return before !== undefined && wanted - position(before) < position(points[low]) - wanted ? before : points[low]
}

/**
 * A point that a pointer, a finger or the arrow keys move along a curve from 0 to
 * total. `frame` belongs on the whole picture and `slider` on the part with the
 * curve. No point is chosen until then, and none afterwards. With `first`, that
 * point is chosen from the start, and the last one chosen stays.
 */
export function useScrub<T>(points: readonly T[], position: (point: T) => number, total: number, first?: T) {
  const [chosen, setChosen] = useState<{ of: readonly T[]; point: T } | null>(null)
  // A point of an earlier curve is not on this one.
  const point = chosen?.of === points ? chosen.point : first
  const leave = () => first === undefined && setChosen(null)
  const choose = (next: T | undefined) => {
    if (next === undefined) return
    setChosen(current => (current?.of === points && current.point === next ? current : { of: points, point: next }))
  }

  function follow(event: PointerEvent<HTMLElement>) {
    const { left, width } = event.currentTarget.getBoundingClientRect()
    if (width > 0) choose(pointAt(points, position, ((event.clientX - left) / width) * total))
  }

  function step(event: KeyboardEvent) {
    const from = point ?? points[0]
    if (from === undefined) return
    const change = {
      ArrowRight: total / 100,
      ArrowUp: total / 100,
      ArrowLeft: -total / 100,
      ArrowDown: -total / 100,
      PageUp: total / 10,
      PageDown: -total / 10,
      Home: -total,
      End: total,
    }[event.key]
    if (change === undefined) return
    event.preventDefault()
    const next = pointAt(points, position, position(from) + change)
    // Where points are far apart, the closest one can be the same again.
    choose((next === from ? points[points.indexOf(from) + Math.sign(change)] : next) ?? from)
  }

  return {
    point,
    frame: {
      onPointerMove: follow,
      // After a finger is lifted the point stays where it was.
      onPointerLeave: (event: PointerEvent) => event.pointerType !== 'touch' && leave(),
    },
    slider: {
      role: 'slider',
      tabIndex: 0,
      'aria-valuemin': 0,
      'aria-valuemax': Math.round(total),
      'aria-valuenow': Math.round(points.length > 0 ? position(point ?? points[0]) : 0),
      onKeyDown: step,
      onPointerDown: follow,
      onFocus: (event: FocusEvent) => event.currentTarget.matches(':focus-visible') && !point && choose(points[0]),
      onBlur: leave,
    },
  } as const
}
