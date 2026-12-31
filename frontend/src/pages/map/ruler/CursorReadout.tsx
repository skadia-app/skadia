import { useLayoutEffect, useRef } from 'react'
import { createPortal } from 'react-dom'

// Clear of the pointer itself.
const GAP = 14

/** A value beside the mouse pointer, in canvas pixels. The panel carries the same value for screen readers. */
export function CursorReadout({
  canvas,
  at,
  text,
}: {
  canvas: HTMLCanvasElement
  at: { x: number; y: number } | null
  text: string | null
}) {
  const node = useRef<HTMLDivElement>(null)
  useLayoutEffect(() => {
    const label = node.current
    if (!label || !at) return
    const box = canvas.getBoundingClientRect()
    let x = at.x + GAP
    let y = at.y + GAP
    // Switch sides at the right and bottom edges of the map.
    if (x + label.offsetWidth > box.width) x -= label.offsetWidth + 2 * GAP
    if (y + label.offsetHeight > box.height) y -= label.offsetHeight + 2 * GAP
    label.style.transform = `translate(${x}px, ${y}px)`
  })

  const container = canvas.parentElement
  if (!container || !at || !text) return null
  return createPortal(
    <div
      ref={node}
      aria-hidden="true"
      data-testid="ruler-cursor-readout"
      className="pointer-events-none absolute left-0 top-0 z-[3] whitespace-nowrap rounded-md border border-neutral-300 dark:border-neutral-600 bg-white/95 dark:bg-neutral-900/95 px-1.5 py-0.5 text-xs font-semibold tabular-nums text-neutral-800 dark:text-neutral-100 shadow"
    >
      {text}
    </div>,
    container,
  )
}
